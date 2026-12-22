package github

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClientAcceptsFileUploadsRequiresPerRequestOptIn(t *testing.T) {
	for _, tc := range []struct {
		name string
		meta any
		want bool
	}{
		{name: "missing", want: false},
		{name: "upload", meta: map[string]any{"extensions": map[string]any{filesExtensionID: map[string]any{"upload": map[string]any{}}}}, want: true},
		{name: "null upload", meta: map[string]any{"extensions": map[string]any{filesExtensionID: map[string]any{"upload": nil}}}, want: false},
		{name: "invalid upload", meta: map[string]any{"extensions": map[string]any{filesExtensionID: map[string]any{"upload": true}}}, want: false},
		{name: "unknown revision", meta: map[string]any{"extensions": map[string]any{filesExtensionID: map[string]any{"upload": map[string]any{}, "revision": "future"}}}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := createMCPRequest(nil)
			req.Params.Meta = mcp.Meta{mcp.MetaKeyProtocolVersion: inventory.ProtocolVersionMultiRoundTrip, mcp.MetaKeyClientCapabilities: tc.meta}
			assert.Equal(t, tc.want, clientAcceptsFileUploads(&req))
		})
	}
}

func TestFileUploadInputRequiredResultWireShape(t *testing.T) {
	expires := time.Date(2026, time.December, 22, 23, 0, 0, 0, time.UTC)
	content := []byte("private file")
	file := fileInputForBytes(content)
	offer := FileUploadOffer{
		RequestState: "opaque-request-state",
		ExpiresAt:    expires,
		Uploads: []FileUploadOfferItem{{
			FileID: "file-1", Name: "file.bin", MIMEType: "application/octet-stream",
			Size: file.Size, Digest: file.Digest,
			Target: FileUploadTarget{
				Method: "PUT", URL: "https://agent-controlled.example/upload/opaque",
				Form:      map[string]any{"filename": "file.bin"},
				ExpiresAt: expires, Credentials: "omit",
			},
		}},
	}

	result, err := fileUploadInputRequiredResult(offer)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Nil(t, result.InputRequests)
	assert.Equal(t, "opaque-request-state", result.RequestState)

	wire, err := json.Marshal(result)
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(wire, &fields))
	assert.Contains(t, fields, "requestState")
	assert.NotContains(t, fields, "inputRequests")

	var meta struct {
		Uploads []struct {
			FileID string `json:"fileId"`
			Target struct {
				Method      string         `json:"method"`
				URL         string         `json:"url"`
				Form        map[string]any `json:"form"`
				Credentials string         `json:"credentials"`
			} `json:"target"`
		} `json:"uploads"`
	}
	require.Contains(t, fields, "_meta")
	var serializedExtensionMeta map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(fields["_meta"], &serializedExtensionMeta))
	require.Contains(t, serializedExtensionMeta, filesExtensionID)
	require.NoError(t, json.Unmarshal(serializedExtensionMeta[filesExtensionID], &meta))
	require.Len(t, meta.Uploads, 1)
	assert.Equal(t, "file-1", meta.Uploads[0].FileID)
	assert.Equal(t, "PUT", meta.Uploads[0].Target.Method)
	assert.Equal(t, "https://agent-controlled.example/upload/opaque", meta.Uploads[0].Target.URL)
	assert.Equal(t, "omit", meta.Uploads[0].Target.Credentials)
	assert.Equal(t, "file.bin", meta.Uploads[0].Target.Form["filename"])

	var exactMeta struct {
		Uploads []map[string]json.RawMessage `json:"uploads"`
	}
	require.NoError(t, json.Unmarshal(serializedExtensionMeta[filesExtensionID], &exactMeta))
	require.Len(t, exactMeta.Uploads, 1)
	assert.NotContains(t, exactMeta.Uploads[0], "requestState")
	assert.NotContains(t, exactMeta.Uploads[0], "id")
}

func TestUploadRequiredResultWireShape(t *testing.T) {
	expires := time.Now().Add(time.Minute).UTC()
	offer := FileUploadOffer{
		RequestState: "opaque-request-state",
		ExpiresAt:    expires,
		Uploads: []FileUploadOfferItem{{
			FileID: "file-1", Name: "file.bin", MIMEType: "application/octet-stream",
			Size:   12,
			Digest: FileInputDigest{Algorithm: "sha-256", Value: "abc"},
			Target: FileUploadTarget{
				Method: "PUT", Path: "/uploads/file-1",
				Form:        map[string]any{"filename": "file.bin"},
				Credentials: "include",
			},
		}},
	}

	result, err := offer.UploadRequiredResult()
	require.NoError(t, err)
	assert.Equal(t, "upload_required", result.ResultType)
	assert.Equal(t, "opaque-request-state", result.RequestState)
	require.Len(t, result.Uploads, 1)
	assert.Equal(t, "file-1", result.Uploads[0].FileID)
	assert.Equal(t, "/uploads/file-1", result.Uploads[0].Path)
	assert.Equal(t, "PUT", result.Uploads[0].Method)
	assert.Equal(t, "include", result.Uploads[0].Credentials)
	assert.Equal(t, "file.bin", result.Uploads[0].Form["filename"])

	wire, err := json.Marshal(result)
	require.NoError(t, err)
	assert.NotContains(t, string(wire), "inputRequired")
	assert.NotContains(t, string(wire), "inputRequests")
	assert.Contains(t, string(wire), `"resultType":"upload_required"`)
	assert.Contains(t, string(wire), `"requestState":"opaque-request-state"`)
	assert.Contains(t, string(wire), `"fileId":"file-1"`)

	offerMeta, err := offer.MRTRExtensionMeta()
	require.NoError(t, err)
	require.Contains(t, offerMeta, filesExtensionID)
	extensionJSON, err := json.Marshal(offerMeta[filesExtensionID])
	require.NoError(t, err)
	assert.Contains(t, string(extensionJSON), `"uploads"`)
}

func TestFileUploadInputRequiredResultIsInputRequiredOnMCPWire(t *testing.T) {
	result, err := fileUploadInputRequiredResult(FileUploadOffer{
		RequestState: "opaque-state",
		Uploads: []FileUploadOfferItem{{
			FileID: "file-1",
			Target: FileUploadTarget{Path: "/mcp/files/uploads/capability"},
		}},
	})
	require.NoError(t, err)

	server := mcp.NewServer(&mcp.Implementation{Name: "test-server"}, nil)
	server.AddTool(&mcp.Tool{Name: "upload", InputSchema: &jsonschema.Schema{Type: "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return result, nil
	})
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(context.Background(), serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client"}, &mcp.ClientOptions{
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
	})
	clientSession, err := client.Connect(context.Background(), clientTransport, &mcp.ClientSessionOptions{
		ProtocolVersion: "2026-07-28",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = clientSession.Close() })

	wireResult, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{Name: "upload"})
	require.NoError(t, err)
	assert.True(t, wireResult.NeedsInput())
	assert.Nil(t, wireResult.InputRequests)
	assert.Equal(t, "opaque-state", wireResult.RequestState)
}

func TestFileUploadInputRequiredResultRejectsInvalidTarget(t *testing.T) {
	for _, target := range []FileUploadTarget{
		{},
		{URL: "https://agent.example/upload", Path: "/upload"},
		{URL: "https://agent.example/upload", Credentials: "invalid"},
	} {
		_, err := fileUploadInputRequiredResult(FileUploadOffer{
			RequestState: "opaque-state",
			Uploads:      []FileUploadOfferItem{{FileID: "file-1", Target: target}},
		})
		require.Error(t, err)
	}
}

type testFileUploadSession struct {
	content   [][]byte
	opens     int
	outcomes  []FileUploadOutcome
	finishErr error
}

type testFileUploadProvider struct {
	mu       sync.Mutex
	maxBytes int64
	call     FileUploadCall
	state    string
	content  []byte
	claimed  bool
	finished []FileUploadOutcome
	begins   int
}

func (p *testFileUploadProvider) MaxFileSize(context.Context, FileUploadDestination) (int64, error) {
	return p.maxBytes, nil
}

func (p *testFileUploadProvider) BeginFileUpload(_ context.Context, call FileUploadCall) (FileUploadOffer, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.begins++
	p.call = call
	p.state = "opaque-state"
	p.content = append([]byte(nil), p.content...)
	uploads := make([]FileUploadOfferItem, 0, len(call.Files))
	for _, file := range call.Files {
		uploads = append(uploads, FileUploadOfferItem{
			FileID: file.ID, Name: file.Name, MIMEType: file.MIMEType,
			Size: file.Size, Digest: file.Digest,
			Target: FileUploadTarget{
				Path: "/mcp/files/uploads/opaque-capability", Method: http.MethodPut,
				ExpiresAt: time.Now().Add(time.Minute), Credentials: "omit",
			},
		})
	}
	return FileUploadOffer{RequestState: p.state, ExpiresAt: time.Now().Add(time.Minute), Uploads: uploads}, nil
}

func (p *testFileUploadProvider) CompleteFileUpload(_ context.Context, completion FileUploadCompletion) (FileUploadSession, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.claimed || completion.RequestState != p.state ||
		completion.ToolName != p.call.ToolName ||
		completion.ArgumentsHash != p.call.ArgumentsHash ||
		!reflect.DeepEqual(completion.Destination, p.call.Destination) ||
		!reflect.DeepEqual(completion.Files, p.call.Files) {
		return nil, errors.New("upload binding mismatch or already claimed")
	}
	p.claimed = true
	return &providerFileUploadSession{
		content: p.content,
		finish: func(outcome FileUploadOutcome) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.finished = append(p.finished, outcome)
		},
	}, nil
}

type providerFileUploadSession struct {
	content []byte
	finish  func(FileUploadOutcome)
	once    sync.Once
}

func (s *providerFileUploadSession) OpenReader(context.Context) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(s.content)), nil
}

func (s *providerFileUploadSession) Finish(_ context.Context, outcome FileUploadOutcome) error {
	s.once.Do(func() { s.finish(outcome) })
	return nil
}

func (s *testFileUploadSession) OpenReader(context.Context) (io.ReadCloser, error) {
	index := s.opens
	s.opens++
	if index >= len(s.content) {
		index = len(s.content) - 1
	}
	return io.NopCloser(bytes.NewReader(s.content[index])), nil
}

func TestFileUploadProviderBeginCompleteLifecycle(t *testing.T) {
	content := []byte("approved staged content")
	file := fileInputForBytes(content)
	file.ID = "file-1"
	file.Name = "private.txt"
	file.MIMEType = "text/plain"
	provider := &testFileUploadProvider{maxBytes: int64(len(content)), content: content}
	call := FileUploadCall{
		ToolName:      "create_or_update_file",
		ArgumentsHash: sha256.Sum256([]byte("canonical-args")),
		Destination:   testUploadDestination(),
		Files:         []FileInput{file},
	}

	interim, err := BeginFileUpload(context.Background(), provider, call)
	require.NoError(t, err)
	assert.Equal(t, "opaque-state", interim.RequestState)
	require.Nil(t, interim.InputRequests)
	require.Equal(t, call, provider.call)

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		var payload struct {
			Content string `json:"content"`
			SHA     string `json:"sha"`
		}
		require.NoError(t, json.Unmarshal(body, &payload))
		assert.Equal(t, base64.StdEncoding.EncodeToString(content), payload.Content)
		assert.Empty(t, payload.SHA)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"content":{"name":"private.txt","path":"file.bin","sha":"new-blob"}}`))
	}))
	t.Cleanup(server.Close)
	completion := call.Completion(interim.RequestState)
	_, response, err := CompleteFileUpload(
		context.Background(), newUploadTestGitHubClient(t, server), provider,
		completion, "add approved file",
	)
	require.NoError(t, err)
	require.NotNil(t, response)
	assert.Equal(t, http.StatusCreated, response.StatusCode)
	assert.EqualValues(t, 1, requests.Load())
	assert.Equal(t, []FileUploadOutcome{FileUploadSucceeded}, provider.finished)

	_, _, err = CompleteFileUpload(
		context.Background(), newUploadTestGitHubClient(t, server), provider,
		completion, "add approved file",
	)
	require.ErrorContains(t, err, "claimed")
	assert.EqualValues(t, 1, requests.Load())
}

func TestBeginFileUploadFailsClosedWithoutConfiguredLimit(t *testing.T) {
	content := []byte("approved staged content")
	file := fileInputForBytes(content)
	file.ID = "file-1"
	file.MIMEType = "text/plain"
	provider := &testFileUploadProvider{content: content}
	call := FileUploadCall{
		ToolName:    "create_or_update_file",
		Destination: testUploadDestination(),
		Files:       []FileInput{file},
	}

	_, err := BeginFileUpload(context.Background(), provider, call)
	require.ErrorContains(t, err, "configured limit")
	assert.Zero(t, provider.begins)
}

func (s *testFileUploadSession) Finish(_ context.Context, outcome FileUploadOutcome) error {
	s.outcomes = append(s.outcomes, outcome)
	return s.finishErr
}

func TestDecodeInlineFileInputRequiresConfiguredBound(t *testing.T) {
	content := []byte{0x00, 0x7f, 0xff, 0x01}
	file := fileInputForBytes(content)
	encoded := base64.StdEncoding.EncodeToString(content)
	file.Data = &encoded

	decoded, err := decodeInlineFileInput(file, int64(len(content)))
	require.NoError(t, err)
	assert.Equal(t, content, decoded)

	_, err = decodeInlineFileInput(file, 0)
	require.ErrorContains(t, err, "configured limit")
	_, err = decodeInlineFileInput(file, int64(len(content)-1))
	require.ErrorContains(t, err, "configured upload limit")

	bad := file
	badEncoded := "!!!!"
	bad.Data = &badEncoded
	_, err = decodeInlineFileInput(bad, int64(len(content)))
	require.Error(t, err)

	bad = file
	bad.Digest.Value = base64.RawURLEncoding.EncodeToString(make([]byte, sha256.Size))
	_, err = decodeInlineFileInput(bad, int64(len(content)))
	require.ErrorContains(t, err, "digest")
}

func TestVerifyFileUploadReader(t *testing.T) {
	content := bytes.Repeat([]byte("synthetic"), 8192)
	file := fileInputForBytes(content)

	require.NoError(t, verifyFileUploadReader(file, bytes.NewReader(content), int64(len(content))))
	require.ErrorContains(t, verifyFileUploadReader(file, bytes.NewReader(content), 0), "configured limit")
	require.ErrorContains(t, verifyFileUploadReader(file, bytes.NewReader(content), int64(len(content)-1)), "configured upload limit")
	require.ErrorContains(t, verifyFileUploadReader(file, bytes.NewReader(content[:len(content)-1]), int64(len(content))), "size")
	require.ErrorContains(t, verifyFileUploadReader(file, bytes.NewReader(append(content, 0)), int64(len(content))), "size")

	wrongDigest := file
	wrongDigest.Digest.Value = base64.RawURLEncoding.EncodeToString(make([]byte, sha256.Size))
	require.ErrorContains(t, verifyFileUploadReader(wrongDigest, bytes.NewReader(content), int64(len(content))), "digest")
}

func TestCreateFileFromUploadSessionUsesGoGitHubContentsRequest(t *testing.T) {
	content := []byte{0x00, 0x7f, 0xff, 0x01}
	file := fileInputForBytes(content)
	var capturedBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		capturedBody, err = io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"content":{"name":"file.bin","path":"file.bin","sha":"blob-sha"}}`))
	}))
	t.Cleanup(server.Close)
	client := newUploadTestGitHubClient(t, server)
	destination := testUploadDestination()
	destination.ExpectedBlobSHA = "old-blob-sha"

	session := &testFileUploadSession{content: [][]byte{content}}
	result, response, err := createFileFromUploadSession(
		context.Background(), client, destination, "add \"binary\" file",
		file, int64(len(content)), session,
	)
	require.NoError(t, err)
	require.NotNil(t, response)
	assert.Equal(t, http.StatusCreated, response.StatusCode)
	require.NotNil(t, result)

	var body struct {
		Message string `json:"message"`
		Content string `json:"content"`
		SHA     string `json:"sha"`
		Branch  string `json:"branch"`
	}
	require.NoError(t, json.Unmarshal(capturedBody, &body))
	assert.Equal(t, "add \"binary\" file", body.Message)
	assert.Equal(t, base64.StdEncoding.EncodeToString(content), body.Content)
	assert.Equal(t, "old-blob-sha", body.SHA)
	assert.Equal(t, "main", body.Branch)
	require.Equal(t, []FileUploadOutcome{FileUploadSucceeded}, session.outcomes)
}

func TestCreateFileFromUploadSessionFinishesEveryOutcome(t *testing.T) {
	content := []byte("verified staged contents")
	file := fileInputForBytes(content)

	for _, tc := range []struct {
		name       string
		status     int
		wantResult FileUploadOutcome
	}{
		{name: "success", status: http.StatusCreated, wantResult: FileUploadSucceeded},
		{name: "conflict", status: http.StatusConflict, wantResult: FileUploadRejected},
		{name: "server error", status: http.StatusInternalServerError, wantResult: FileUploadUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				_, err := io.Copy(io.Discard, r.Body)
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{}`))
			}))
			t.Cleanup(server.Close)
			session := &testFileUploadSession{content: [][]byte{content}}

			_, response, err := createFileFromUploadSession(
				context.Background(), newUploadTestGitHubClient(t, server),
				testUploadDestination(), "message",
				file, int64(len(content)), session,
			)
			require.NotNil(t, response)
			assert.Equal(t, tc.status, response.StatusCode)
			if tc.status == http.StatusCreated {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			assert.EqualValues(t, 1, requests.Load())
			assert.Equal(t, 2, session.opens)
			require.Equal(t, []FileUploadOutcome{tc.wantResult}, session.outcomes)
		})
	}
}

func TestCreateFileFromUploadSessionRejectsBeforeWriteAndDoesNotRetry(t *testing.T) {
	content := []byte("verified staged contents")
	file := fileInputForBytes(content)
	file.Digest.Value = base64.RawURLEncoding.EncodeToString(make([]byte, sha256.Size))
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(server.Close)
	session := &testFileUploadSession{content: [][]byte{content}}

	_, _, err := createFileFromUploadSession(
		context.Background(), newUploadTestGitHubClient(t, server),
		testUploadDestination(), "message",
		file, int64(len(content)), session,
	)
	require.ErrorContains(t, err, "digest")
	assert.Zero(t, requests.Load())
	require.Equal(t, []FileUploadOutcome{FileUploadRejected}, session.outcomes)
}

func TestCreateFileFromUploadSessionRejectsChangedBytesBeforeCompletingRequest(t *testing.T) {
	content := []byte("verified staged contents")
	changed := []byte("modified staged contents")
	require.Len(t, changed, len(content))
	file := fileInputForBytes(content)
	var requests atomic.Int32
	var validJSONRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		body, err := io.ReadAll(r.Body)
		if err == nil && json.Valid(body) {
			validJSONRequests.Add(1)
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	session := &testFileUploadSession{content: [][]byte{content, changed}}

	_, response, err := createFileFromUploadSession(
		context.Background(), newUploadTestGitHubClient(t, server),
		testUploadDestination(), "message",
		file, int64(len(content)), session,
	)
	require.Error(t, err)
	if response != nil {
		assert.Equal(t, http.StatusBadRequest, response.StatusCode)
	}
	assert.Zero(t, requests.Load())
	assert.Zero(t, validJSONRequests.Load())
	require.Equal(t, []FileUploadOutcome{FileUploadRejected}, session.outcomes)
}

func TestCreateFileFromUploadSessionReportsCleanupFailure(t *testing.T) {
	content := []byte("verified staged contents")
	file := fileInputForBytes(content)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"content":{"name":"file.bin","path":"file.bin","sha":"blob-sha"}}`))
	}))
	t.Cleanup(server.Close)
	session := &testFileUploadSession{
		content:   [][]byte{content},
		finishErr: errors.New("private cleanup detail"),
	}

	_, response, err := createFileFromUploadSession(
		context.Background(), newUploadTestGitHubClient(t, server),
		testUploadDestination(), "message",
		file, int64(len(content)), session,
	)
	require.ErrorContains(t, err, "cleanup failed")
	assert.NotContains(t, err.Error(), "private cleanup detail")
	require.NotNil(t, response)
	assert.Equal(t, http.StatusCreated, response.StatusCode)
	require.Equal(t, []FileUploadOutcome{FileUploadSucceeded}, session.outcomes)
}

func TestCreateFileFromUploadSessionFailsClosedWithoutLimit(t *testing.T) {
	content := []byte("verified staged contents")
	file := fileInputForBytes(content)
	session := &testFileUploadSession{content: [][]byte{content}}

	_, _, err := createFileFromUploadSession(
		context.Background(), nil,
		testUploadDestination(), "message",
		file, 0, session,
	)
	require.ErrorContains(t, err, "configured upload limit")
	assert.Zero(t, session.opens)
	require.Equal(t, []FileUploadOutcome{FileUploadRejected}, session.outcomes)
}

func TestCreateFileFromUploadSessionRejectsUnvalidatedDestination(t *testing.T) {
	content := []byte("verified staged contents")
	file := fileInputForBytes(content)
	session := &testFileUploadSession{content: [][]byte{content}}
	destination := testUploadDestination()
	destination.Path = "../file.bin"

	_, _, err := createFileFromUploadSession(
		context.Background(), nil,
		destination, "message",
		file, int64(len(content)), session,
	)
	require.ErrorContains(t, err, "destination is invalid")
	assert.Zero(t, session.opens)
	require.Equal(t, []FileUploadOutcome{FileUploadRejected}, session.outcomes)
}

func fileInputForBytes(content []byte) FileInput {
	digest := sha256.Sum256(content)
	return FileInput{
		ID:       "file-1",
		Name:     "file.bin",
		MIMEType: "application/octet-stream",
		Size:     int64(len(content)),
		Digest: FileInputDigest{
			Algorithm: "sha-256",
			Value:     base64.RawURLEncoding.EncodeToString(digest[:]),
		},
	}
}

func testUploadDestination() FileUploadDestination {
	return FileUploadDestination{
		Owner: "owner", Repo: "repo", Path: "file.bin", Branch: "main",
	}
}

func newUploadTestGitHubClient(t *testing.T, server *httptest.Server) *gogithub.Client {
	t.Helper()
	client, err := gogithub.NewClient(
		gogithub.WithHTTPClient(server.Client()),
		gogithub.WithEnterpriseURLs(server.URL+"/", server.URL+"/"),
	)
	require.NoError(t, err)
	return client
}
