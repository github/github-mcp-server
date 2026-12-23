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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
				Method: "POST", Path: "/uploads/file-1",
				Form:        &FileUploadForm{Fields: []FileUploadFormField{{Name: "key", Value: "staging/file-1"}}, FileField: "file"},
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
	assert.Equal(t, "POST", result.Uploads[0].Method)
	assert.Equal(t, "include", result.Uploads[0].Credentials)
	require.NotNil(t, result.Uploads[0].Form)
	assert.Equal(t, "file", result.Uploads[0].Form.FileField)
	assert.Equal(t, []FileUploadFormField{{Name: "key", Value: "staging/file-1"}}, result.Uploads[0].Form.Fields)

	wire, err := json.Marshal(result)
	require.NoError(t, err)
	var wireObject map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(wire, &wireObject))
	require.Len(t, wireObject, 3)
	assert.Contains(t, wireObject, "resultType")
	assert.Contains(t, wireObject, "requestState")
	assert.Contains(t, wireObject, "uploads")
	var uploads []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(wireObject["uploads"], &uploads))
	require.Len(t, uploads, 1)
	require.Len(t, uploads[0], 6)
	for _, field := range []string{"fileId", "method", "path", "form", "credentials", "expiresAt"} {
		assert.Contains(t, uploads[0], field)
	}
	assert.NotContains(t, string(wire), "inputRequests")
	assert.Contains(t, string(wire), `"resultType":"upload_required"`)
	assert.Contains(t, string(wire), `"requestState":"opaque-request-state"`)
	assert.Contains(t, string(wire), `"fileId":"file-1"`)
	assert.Contains(t, string(wire), `"fields":[{"name":"key","value":"staging/file-1"}]`)
}

func TestCanonicalFileUploadArgumentsHash(t *testing.T) {
	first, err := CanonicalFileUploadArgumentsHash([]byte(`{"z":9007199254740993,"a":[1,true]}`), 1024)
	require.NoError(t, err)
	reordered, err := CanonicalFileUploadArgumentsHash([]byte("{ \"a\" : [1,true], \"z\" : 9007199254740993 }"), 1024)
	require.NoError(t, err)
	assert.Equal(t, first, reordered)
	equivalentNumbers, err := CanonicalFileUploadArgumentsHash([]byte(`{"a":[1.0,true],"z":90071992547409930e-1}`), 1024)
	require.NoError(t, err)
	assert.Equal(t, first, equivalentNumbers)
	escapedUnicode, err := CanonicalFileUploadArgumentsHash([]byte(`{"name":"\uD83D\uDE00"}`), 1024)
	require.NoError(t, err)
	literalUnicode, err := CanonicalFileUploadArgumentsHash([]byte("{\"name\":\"\U0001F600\"}"), 1024)
	require.NoError(t, err)
	assert.Equal(t, escapedUnicode, literalUnicode)

	for _, changed := range []string{
		`{"a":[1,true],"z":9007199254740992}`,
		`{"a":[1,true],"z":"9007199254740993"}`,
		`{"a":[true,1],"z":9007199254740993}`,
	} {
		hash, err := CanonicalFileUploadArgumentsHash([]byte(changed), 1024)
		require.NoError(t, err)
		assert.NotEqual(t, first, hash)
	}

	for _, invalid := range [][]byte{
		[]byte(`{"path":"one","path":"two"}`),
		[]byte(`{"path":"one","\u0070ath":"two"}`),
		[]byte(`{"name":"\uD800"}`),
		[]byte(`{"name":"\uDC00"}`),
		[]byte(`[]`),
		[]byte(`{"path":1} {"path":2}`),
	} {
		_, err := CanonicalFileUploadArgumentsHash(invalid, 1024)
		require.Error(t, err)
	}

	_, err = CanonicalFileUploadArgumentsHash([]byte(`{"path":"too large"}`), 4)
	require.ErrorContains(t, err, "configured limit")
	deep := []byte(`{"nested":` + strings.Repeat("[", 64) + `0` + strings.Repeat("]", 64) + `}`)
	_, err = CanonicalFileUploadArgumentsHash(deep, len(deep))
	require.Error(t, err)
}

func TestUploadRequiredResultRequiresBoundedExpiry(t *testing.T) {
	now := time.Now()
	base := FileUploadOffer{
		RequestState: "opaque-state",
		ExpiresAt:    now.Add(time.Minute),
		Uploads: []FileUploadOfferItem{{
			FileID: "file-1",
			Size:   1,
			Target: FileUploadTarget{Path: "/uploads/file-1"},
		}},
	}

	for _, tc := range []struct {
		name  string
		offer FileUploadOffer
	}{
		{name: "missing request expiry", offer: FileUploadOffer{RequestState: "state", Uploads: base.Uploads}},
		{name: "expired request", offer: FileUploadOffer{RequestState: "state", ExpiresAt: now.Add(-time.Second), Uploads: base.Uploads}},
		{name: "target outlives request", offer: FileUploadOffer{
			RequestState: "state",
			ExpiresAt:    now.Add(time.Minute),
			Uploads: []FileUploadOfferItem{{
				FileID: "file-1",
				Size:   1,
				Target: FileUploadTarget{Path: "/uploads/file-1", ExpiresAt: now.Add(2 * time.Minute)},
			}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.offer.UploadRequiredResult()
			require.Error(t, err)
		})
	}
}

func TestUploadRequiredResultRejectsInvalidPaths(t *testing.T) {
	for _, path := range []string{
		"uploads/file",
		"/",
		"/uploads//file",
		"/uploads/.",
		"/uploads/../file",
		"/uploads/white space",
		"/uploads/%2e%2e",
		"/uploads/\u00fcmlaut",
	} {
		t.Run(path, func(t *testing.T) {
			_, err := (FileUploadOffer{
				RequestState: "state",
				ExpiresAt:    time.Now().Add(time.Minute),
				Uploads: []FileUploadOfferItem{{
					FileID: "file-1",
					Size:   1,
					Target: FileUploadTarget{Path: path, Credentials: "omit"},
				}},
			}).UploadRequiredResult()
			require.Error(t, err)
		})
	}

	_, err := (FileUploadOffer{
		RequestState: "state",
		ExpiresAt:    time.Now().Add(time.Minute),
		Uploads: []FileUploadOfferItem{{
			FileID: "file-1",
			Size:   1,
			Target: FileUploadTarget{Path: "/files/uploads/a_b-~.txt", Credentials: "omit"},
		}},
	}).UploadRequiredResult()
	require.NoError(t, err)
}

func TestUploadRequiredResultRejectsInvalidTargetFields(t *testing.T) {
	for _, target := range []FileUploadTarget{
		{URL: "http://uploads.example/file", Credentials: "omit"},
		{URL: "https://user:pass@uploads.example/file", Credentials: "omit"},
		{URL: "/relative/upload", Credentials: "omit"},
		{Path: "/uploads/file", Credentials: ""},
		{Path: "/uploads/file", Method: "PATCH", Credentials: "omit"},
		{Path: "/uploads/file", Method: "PUT", Form: &FileUploadForm{Fields: []FileUploadFormField{}, FileField: "file"}, Credentials: "omit"},
		{
			Path: "/uploads/file", Method: "POST", Credentials: "omit",
			Form: &FileUploadForm{Fields: []FileUploadFormField{{Name: "file", Value: "data"}}, FileField: "file"},
		},
		{
			Path: "/uploads/file", Method: "POST", Credentials: "omit",
			Form: &FileUploadForm{Fields: []FileUploadFormField{{Name: "token", Value: "bad\nvalue"}}, FileField: "file"},
		},
		{Path: "/uploads/file", Credentials: "omit", Headers: map[string]string{"Authorization": "placeholder"}},
		{Path: "/uploads/file", Credentials: "omit", Headers: map[string]string{"X-Forwarded-Host": "other.example"}},
		{
			Path: "/uploads/file", Method: "POST", Credentials: "omit",
			Form:    &FileUploadForm{Fields: []FileUploadFormField{}, FileField: "file"},
			Headers: map[string]string{"Content-Type": "multipart/form-data"},
		},
	} {
		t.Run(target.Path+target.URL+target.Method, func(t *testing.T) {
			_, err := (FileUploadOffer{
				RequestState: "state",
				ExpiresAt:    time.Now().Add(time.Minute),
				Uploads:      []FileUploadOfferItem{{FileID: "file-1", Size: 1, Target: target}},
			}).UploadRequiredResult()
			require.Error(t, err)
		})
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
	argumentsHash, err := CanonicalFileUploadArgumentsHash(
		[]byte(`{"owner":"owner","repo":"repo","path":"private.txt","branch":"main"}`), 1024,
	)
	require.NoError(t, err)
	call := FileUploadCall{
		ToolName:      "create_or_update_file",
		ArgumentsHash: argumentsHash,
		Destination:   testUploadDestination(),
		Files:         []FileInput{file},
	}

	interim, err := BeginFileUpload(context.Background(), provider, call)
	require.NoError(t, err)
	assert.Equal(t, "opaque-state", interim.RequestState)
	require.Equal(t, call, provider.call)
	result, err := interim.UploadRequiredResult()
	require.NoError(t, err)
	assert.Equal(t, "upload_required", result.ResultType)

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

func TestBeginFileUploadRejectsInlineAndEmptyFiles(t *testing.T) {
	empty := fileInputForBytes(nil)
	empty.ID = "empty"
	inline := fileInputForBytes([]byte("inline"))
	inline.ID = "inline"
	inlineData := base64.StdEncoding.EncodeToString([]byte("inline"))
	inline.Data = &inlineData

	for _, file := range []FileInput{empty, inline} {
		provider := &testFileUploadProvider{maxBytes: 16}
		_, err := BeginFileUpload(context.Background(), provider, FileUploadCall{
			ToolName:    "create_or_update_file",
			Destination: testUploadDestination(),
			Files:       []FileInput{file},
		})
		require.Error(t, err)
		assert.Zero(t, provider.begins)
	}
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
