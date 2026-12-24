package github

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/ifc"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	mcplog "github.com/github/github-mcp-server/v2/pkg/log"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	signedTestToken  = "sentinel-raw-token-0000"
	signedTestCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	signedTestPath   = "docs/secret file.txt"
)

func signedTestURL(host string) string {
	return "https://" + host + "/owner/repo/" + signedTestCommit + "/docs/secret%20file.txt?token=" + signedTestToken
}

func TestFilesExtensionSignedDownloads(t *testing.T) {
	content := []byte("private bytes")
	sha := gitBlobSHA(content)
	validURL := signedTestURL("raw.githubusercontent.com")
	capability := map[string]any{"extensions": map[string]any{filesExtensionID: map[string]any{"download": map[string]any{}}}}
	lfs := "version https://git-lfs.github.com/spec/v1\noid sha256:abc\nsize 12345\n"
	cases := []struct {
		name        string
		flag        bool
		capability  any
		protocol    string
		baseURL     string
		visibility  string // private (default), public, denied
		downloadURL string // defaults to validURL
		size        int
		body        string
		wantTarget  bool
		wantError   bool
		wantLegacy  bool
	}{
		{name: "capability on", flag: true, capability: capability, wantTarget: true},
		{name: "large file omitted by Contents", flag: true, capability: capability, size: 5 * 1024 * 1024, body: "-", wantTarget: true},
		{name: "flag off", capability: capability, wantLegacy: true},
		{name: "no capability", flag: true, wantLegacy: true},
		{name: "download not declared", flag: true, capability: map[string]any{}, wantLegacy: true},
		{name: "old protocol", flag: true, capability: capability, protocol: "2025-11-25", wantLegacy: true},
		{name: "enterprise host", flag: true, capability: capability, baseURL: "https://ghe.example/api/v3/", wantLegacy: true},
		{name: "internal visibility", flag: true, capability: capability, visibility: "internal", wantLegacy: true},
		{name: "missing visibility", flag: true, capability: capability, visibility: "missing", wantLegacy: true},
		{name: "access denied", flag: true, capability: capability, visibility: "denied", wantLegacy: true},
		{name: "lfs pointer", flag: true, capability: capability, body: lfs, wantLegacy: true},
		{name: "media host", flag: true, capability: capability, downloadURL: signedTestURL("media.githubusercontent.com"), wantError: true},
		{name: "foreign host", flag: true, capability: capability, downloadURL: signedTestURL("example.com"), wantError: true},
		{name: "lookalike host", flag: true, capability: capability, downloadURL: signedTestURL("raw.githubusercontent.com.example.com"), wantError: true},
		{name: "http scheme", flag: true, capability: capability, downloadURL: strings.Replace(validURL, "https:", "http:", 1), wantError: true},
		{name: "userinfo", flag: true, capability: capability, downloadURL: strings.Replace(validURL, "https://", "https://u:p@", 1), wantError: true},
		{name: "port", flag: true, capability: capability, downloadURL: signedTestURL("raw.githubusercontent.com:8443"), wantError: true},
		{name: "other repository", flag: true, capability: capability, downloadURL: strings.Replace(validURL, "/owner/repo/", "/owner/other/", 1), wantError: true},
		{name: "other path", flag: true, capability: capability, downloadURL: strings.Replace(validURL, "secret%20file", "other", 1), wantError: true},
		{name: "other ref", flag: true, capability: capability, downloadURL: strings.Replace(validURL, signedTestCommit, strings.Repeat("b", 40), 1), wantError: true},
		{name: "extra leading segment", flag: true, capability: capability, downloadURL: strings.Replace(validURL, "/owner/repo/", "/x/owner/repo/", 1), wantError: true},
		{name: "dot segments", flag: true, capability: capability, downloadURL: strings.Replace(validURL, "/docs/", "/docs/../docs/", 1), wantError: true},
		{name: "encoded dot segments", flag: true, capability: capability, downloadURL: strings.Replace(validURL, "/docs/", "/docs/%2e%2e/docs/", 1), wantError: true},
		{name: "encoded slash", flag: true, capability: capability, downloadURL: strings.Replace(validURL, "/docs/secret", "/docs%2Fsecret", 1), wantError: true},
		{name: "empty segment", flag: true, capability: capability, downloadURL: strings.Replace(validURL, "/docs/", "//docs/", 1), wantError: true},
		{name: "extra trailing segment", flag: true, capability: capability, downloadURL: strings.Replace(validURL, "?token", "/extra?token", 1), wantError: true},
		{name: "missing url", flag: true, capability: capability, downloadURL: "-", wantError: true},
		{name: "oversize", flag: true, capability: capability, size: maxFileDownloadSize + 1, body: "-", wantError: true},
	}
	var legacy string
	for _, tc := range append([]struct {
		name        string
		flag        bool
		capability  any
		protocol    string
		baseURL     string
		visibility  string
		downloadURL string
		size        int
		body        string
		wantTarget  bool
		wantError   bool
		wantLegacy  bool
	}{{name: "legacy baseline", wantLegacy: true}}, cases...) {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			t.Cleanup(func() { slog.SetDefault(previous) })

			downloadURL := tc.downloadURL
			switch downloadURL {
			case "":
				downloadURL = validURL
			case "-":
				downloadURL = ""
			}
			body := tc.body
			size := tc.size
			if body == "" {
				body = string(content)
			}
			if size == 0 {
				size = len(body)
			}
			inline := body
			if body == "-" {
				inline = ""
			}
			fileSHA := sha
			contentPtr, encoding := &inline, (*string)(nil)
			if body == "-" {
				contentPtr, encoding = nil, new("none")
			}
			if inline != "" {
				fileSHA = gitBlobSHA([]byte(inline))
			}
			api := MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.Contains(r.URL.Path, "/git/trees/"):
					if strings.HasSuffix(r.URL.Path, signedTestCommit) {
						mockResponse(t, http.StatusOK, `{"tree":[{"path":"docs","type":"tree","mode":"040000","sha":"`+strings.Repeat("b", 40)+`"}]}`)(w, r)
						return
					}
					mockResponse(t, http.StatusOK, `{"tree":[{"path":"secret file.txt","type":"blob","mode":"100644","sha":"`+fileSHA+`"}]}`)(w, r)
				case strings.Contains(r.URL.Path, "/contents/"):
					mockResponse(t, http.StatusOK, &github.RepositoryContent{
						Name: new("secret file.txt"), Type: new("file"), SHA: &fileSHA, Size: &size,
						Content: contentPtr, Encoding: encoding, DownloadURL: &downloadURL,
					})(w, r)
				case r.URL.Path == "/repos/owner/repo":
					switch tc.visibility {
					case "public":
						mockResponse(t, http.StatusOK, `{"private":false,"visibility":"public","full_name":"owner/repo"}`)(w, r)
					case "internal":
						mockResponse(t, http.StatusOK, `{"private":true,"visibility":"internal","full_name":"owner/repo"}`)(w, r)
					case "missing":
						mockResponse(t, http.StatusOK, `{"private":true,"full_name":"owner/repo"}`)(w, r)
					case "denied":
						mockResponse(t, http.StatusNotFound, `{"message":"Not Found"}`)(w, r)
					default:
						mockResponse(t, http.StatusOK, `{"private":true,"visibility":"private","full_name":"owner/repo"}`)(w, r)
					}
				default:
					http.NotFound(w, r)
				}
			})
			var flags []inventory.FeatureFlag
			if tc.flag {
				flags = append(flags, FeatureFlagFilesExtension)
			}
			client := mustNewGHClient(t, api)
			if tc.baseURL != "" {
				var err error
				client, err = github.NewClient(github.WithHTTPClient(api), github.WithEnterpriseURLs(tc.baseURL, tc.baseURL))
				require.NoError(t, err)
			}
			deps := BaseDeps{Client: client, featureChecker: featureCheckerFor(flags...)}
			request := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo", "path": signedTestPath, "sha": signedTestCommit})
			if tc.capability != nil {
				protocol := tc.protocol
				if protocol == "" {
					protocol = inventory.ProtocolVersionMultiRoundTrip
				}
				request.Params.Meta = mcp.Meta{mcp.MetaKeyProtocolVersion: protocol, mcp.MetaKeyClientCapabilities: tc.capability}
			}
			requestStart := time.Now().Truncate(time.Second)
			anonymousCalls := 0
			transport := recorderTransport{handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { anonymousCalls++ })}
			tool := getFileContents(translations.NullTranslationHelper, transport)
			result, err := tool.Handler(deps)(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			require.NotNil(t, result)
			assert.Zero(t, anonymousCalls, "the anonymous transport must not be used for private repositories")
			assert.Equal(t, tc.wantError, result.IsError, "%s", func() string { b, _ := json.Marshal(result.Content); return string(b) }())

			// Everything except the extension _meta must be free of the token.
			visible := *result
			visible.Meta = nil
			visibleJSON, err := json.Marshal(visible)
			require.NoError(t, err)
			assert.NotContains(t, string(visibleJSON), signedTestToken)
			assert.NotContains(t, string(visibleJSON), "githubusercontent.com")
			assert.NotContains(t, logs.String(), signedTestToken)
			encoded, err := json.Marshal(result)
			require.NoError(t, err)

			switch {
			case tc.wantTarget:
				require.Contains(t, result.Meta, filesExtensionID)
				var meta struct {
					Downloads []struct {
						Name        string `json:"name"`
						MIMEType    string `json:"mimeType"`
						Size        int    `json:"size"`
						URL         string `json:"url"`
						Credentials string `json:"credentials"`
						ExpiresAt   string `json:"expiresAt"`
					} `json:"downloads"`
				}
				metaJSON, err := json.Marshal(result.Meta[filesExtensionID])
				require.NoError(t, err)
				require.NoError(t, json.Unmarshal(metaJSON, &meta))
				require.Len(t, meta.Downloads, 1)
				target := meta.Downloads[0]
				assert.Equal(t, validURL, target.URL)
				assert.Equal(t, "omit", target.Credentials)
				assert.Equal(t, size, target.Size)
				assert.Equal(t, "secret file.txt", target.Name)
				assert.Equal(t, "application/octet-stream", target.MIMEType)
				expires, err := time.Parse(time.RFC3339, target.ExpiresAt)
				require.NoError(t, err)
				// Counted from before the Contents call, minus a margin, never from receipt.
				assert.False(t, expires.After(requestStart.Add(assumedSignedFileDownloadTTL-signedFileDownloadExpiryMargin+time.Second)))
				assert.True(t, expires.After(time.Now()))
				assert.Less(t, assumedSignedFileDownloadTTL-signedFileDownloadExpiryMargin, assumedSignedFileDownloadTTL)
				assert.NotContains(t, string(encoded), string(content))
			case tc.wantError:
				assert.NotContains(t, result.Meta, filesExtensionID)
				assert.NotContains(t, string(encoded), signedTestToken)
			default:
				assert.NotContains(t, result.Meta, filesExtensionID)
			}
			if tc.name == "legacy baseline" {
				legacy = string(encoded)
			}
			if tc.wantLegacy && tc.body == "" {
				assert.Equal(t, legacy, string(encoded))
			}
		})
	}
}

// TestFilesExtensionSignedDownloadOverMCP runs a real MCP client that declares
// the download capability against the server, then consumes the target like a
// harness would, using a fake raw endpoint with a synthetic token.
func TestFilesExtensionSignedDownloadOverMCP(t *testing.T) {
	content := []byte("private bytes")
	sha := gitBlobSHA(content)
	downloadURL := signedTestURL("raw.githubusercontent.com")
	api := MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/contents/") {
			mockResponse(t, http.StatusOK, &github.RepositoryContent{
				Name: new("secret file.txt"), Type: new("file"), SHA: &sha,
				Size: new(len(content)), Content: new(string(content)), DownloadURL: &downloadURL,
			})(w, r)
			return
		}
		mockResponse(t, http.StatusOK, `{"private":true,"visibility":"private","full_name":"owner/repo"}`)(w, r)
	})
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	checker := featureCheckerFor(FeatureFlagFilesExtension)
	deps := BaseDeps{Client: mustNewGHClient(t, api), featureChecker: checker}
	inv, err := inventory.NewBuilder().SetTools([]inventory.ServerTool{getFileContents(translations.NullTranslationHelper, nil)}).
		WithToolsets([]string{"all"}).WithFeatureChecker(checker).Build()
	require.NoError(t, err)
	cfg := MCPServerConfig{Version: "test", Translator: translations.NullTranslationHelper, Logger: logger}
	server, err := NewMCPServer(context.Background(), &cfg, deps, inv)
	require.NoError(t, err)
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(context.Background(), st, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ss.Close() })
	caps := &mcp.ClientCapabilities{}
	caps.AddExtension(filesExtensionID, map[string]any{"download": map[string]any{}})
	client := mcp.NewClient(&mcp.Implementation{Name: "test"}, &mcp.ClientOptions{Capabilities: caps})
	cs, err := client.Connect(context.Background(), ct, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })

	result, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_file_contents",
		Arguments: map[string]any{"owner": "owner", "repo": "repo", "path": signedTestPath, "sha": signedTestCommit},
	})
	require.NoError(t, err)
	require.False(t, result.IsError)

	modelVisible, err := json.Marshal(map[string]any{"content": result.Content, "structuredContent": result.StructuredContent})
	require.NoError(t, err)
	assert.NotContains(t, string(modelVisible), signedTestToken)
	assert.NotContains(t, string(modelVisible), string(content))
	assert.NotContains(t, logs.String(), signedTestToken)

	metaJSON, err := json.Marshal(result.Meta[filesExtensionID])
	require.NoError(t, err)
	var meta struct {
		Downloads []struct {
			URL         string `json:"url"`
			Size        int    `json:"size"`
			Credentials string `json:"credentials"`
		} `json:"downloads"`
	}
	require.NoError(t, json.Unmarshal(metaJSON, &meta))
	require.Len(t, meta.Downloads, 1)

	// Harness-side fetch: credentials omitted, no redirects, fake raw endpoint.
	fetched := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: fileDownloadTestTransport(func(req *http.Request) (*http.Response, error) {
			assert.Equal(t, "raw.githubusercontent.com", req.URL.Host)
			assert.Equal(t, signedTestToken, req.URL.Query().Get("token"))
			assert.Empty(t, req.Header.Get("Authorization"))
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(content)), Header: http.Header{}}, nil
		}),
	}
	require.Equal(t, "omit", meta.Downloads[0].Credentials)
	resp, err := fetched.Get(meta.Downloads[0].URL)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, content, got)
	assert.Equal(t, meta.Downloads[0].Size, len(got))
}

func TestFilesExtensionSignedDownloadExpiryIgnoresResponseDelay(t *testing.T) {
	content := []byte("private bytes")
	sha := gitBlobSHA(content)
	downloadURL := signedTestURL("raw.githubusercontent.com")
	api := MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/contents/") {
			time.Sleep(3 * time.Second)
			mockResponse(t, http.StatusOK, &github.RepositoryContent{
				Name: new("secret file.txt"), Type: new("file"), SHA: &sha,
				Size: new(len(content)), Content: new(string(content)), DownloadURL: &downloadURL,
			})(w, r)
			return
		}
		mockResponse(t, http.StatusOK, `{"private":true,"visibility":"private","full_name":"owner/repo"}`)(w, r)
	})
	deps := BaseDeps{Client: mustNewGHClient(t, api), featureChecker: featureCheckerFor(FeatureFlagFilesExtension)}
	request := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo", "path": signedTestPath, "sha": signedTestCommit})
	request.Params.Meta = mcp.Meta{
		mcp.MetaKeyProtocolVersion:    inventory.ProtocolVersionMultiRoundTrip,
		mcp.MetaKeyClientCapabilities: map[string]any{"extensions": map[string]any{filesExtensionID: map[string]any{"download": map[string]any{}}}},
	}
	requestStart := time.Now()
	tool := getFileContents(translations.NullTranslationHelper, nil)
	result, err := tool.Handler(deps)(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	require.False(t, result.IsError)
	responseProcessed := time.Now()

	metaJSON, err := json.Marshal(result.Meta[filesExtensionID])
	require.NoError(t, err)
	var meta struct {
		Downloads []struct {
			ExpiresAt string `json:"expiresAt"`
		} `json:"downloads"`
	}
	require.NoError(t, json.Unmarshal(metaJSON, &meta))
	require.Len(t, meta.Downloads, 1)
	expires, err := time.Parse(time.RFC3339, meta.Downloads[0].ExpiresAt)
	require.NoError(t, err)
	// One second of slack for whole-second truncation; the 3s delay is larger
	// than that slack, so a deadline counted from receipt would fail the bound.
	limit := requestStart.Add(assumedSignedFileDownloadTTL - signedFileDownloadExpiryMargin + time.Second)
	assert.False(t, expires.After(limit), "expiry must be counted from request start")
	assert.True(t, responseProcessed.Add(assumedSignedFileDownloadTTL-signedFileDownloadExpiryMargin).After(limit),
		"the delay must be long enough to distinguish start from receipt")
}

func signedTestCall(t *testing.T, api *http.Client, flags ...inventory.FeatureFlag) *mcp.CallToolResult {
	t.Helper()
	deps := BaseDeps{Client: mustNewGHClient(t, api), featureChecker: featureCheckerFor(append(flags, FeatureFlagFilesExtension)...)}
	request := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo", "path": signedTestPath, "sha": signedTestCommit})
	request.Params.Meta = mcp.Meta{
		mcp.MetaKeyProtocolVersion:    inventory.ProtocolVersionMultiRoundTrip,
		mcp.MetaKeyClientCapabilities: map[string]any{"extensions": map[string]any{filesExtensionID: map[string]any{"download": map[string]any{}}}},
	}
	tool := getFileContents(translations.NullTranslationHelper, nil)
	result, err := tool.Handler(deps)(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	require.NotNil(t, result)
	return result
}

func signedTestContents(t *testing.T, downloadURL string) http.HandlerFunc {
	content := []byte("private bytes")
	sha := gitBlobSHA(content)
	return func(w http.ResponseWriter, r *http.Request) {
		mockResponse(t, http.StatusOK, &github.RepositoryContent{
			Name: new("secret file.txt"), Type: new("file"), SHA: &sha,
			Size: new(len(content)), Content: new(string(content)), DownloadURL: &downloadURL,
		})(w, r)
	}
}

func TestFilesExtensionSignedDownloadIFCUsesKnownVisibility(t *testing.T) {
	lookups := 0
	contents := signedTestContents(t, signedTestURL("raw.githubusercontent.com"))
	api := MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/contents/"):
			contents(w, r)
		case r.URL.Path == "/repos/owner/repo":
			lookups++
			if lookups > 1 {
				mockResponse(t, http.StatusInternalServerError, `{"message":"unavailable"}`)(w, r)
				return
			}
			mockResponse(t, http.StatusOK, `{"private":true,"visibility":"private","full_name":"owner/repo"}`)(w, r)
		default:
			http.NotFound(w, r)
		}
	})
	result := signedTestCall(t, api, FeatureFlagIFCLabels)
	require.False(t, result.IsError)
	assert.Contains(t, result.Meta, filesExtensionID)
	assert.Equal(t, ifc.LabelGetFileContents(true), result.Meta["ifc"])
	assert.Equal(t, 1, lookups)
}

func TestFilesExtensionSignedDownloadRenamedRepository(t *testing.T) {
	for _, tc := range []struct {
		name       string
		repository string
		want       bool
	}{
		{"canonical name", "new-owner/new-repo", true},
		{"stale name", "owner/repo", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			downloadURL := "https://raw.githubusercontent.com/" + tc.repository + "/" + signedTestCommit + "/docs/secret%20file.txt?token=" + signedTestToken
			contents := signedTestContents(t, downloadURL)
			api := MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.Contains(r.URL.Path, "/contents/"):
					contents(w, r)
				case r.URL.Path == "/repos/owner/repo":
					http.Redirect(w, r, "/repositories/123", http.StatusMovedPermanently)
				case r.URL.Path == "/repositories/123":
					mockResponse(t, http.StatusOK, `{"private":true,"visibility":"private","full_name":"new-owner/new-repo"}`)(w, r)
				default:
					http.NotFound(w, r)
				}
			})
			result := signedTestCall(t, api)
			assert.Equal(t, !tc.want, result.IsError)
			if tc.want {
				assert.Contains(t, result.Meta, filesExtensionID)
			} else {
				assert.NotContains(t, result.Meta, filesExtensionID)
			}
		})
	}
}

// TestFilesExtensionSignedDownloadCommandLogging runs the response through the
// real command-logging IOLogger: the log must not hold the token, while the
// client still receives the URL.
func TestFilesExtensionSignedDownloadCommandLogging(t *testing.T) {
	downloadURL := signedTestURL("raw.githubusercontent.com") + "&other=1"
	contents := signedTestContents(t, downloadURL)
	api := MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/contents/") {
			contents(w, r)
			return
		}
		mockResponse(t, http.StatusOK, `{"private":true,"visibility":"private","full_name":"owner/repo"}`)(w, r)
	})
	checker := featureCheckerFor(FeatureFlagFilesExtension)
	deps := BaseDeps{Client: mustNewGHClient(t, api), featureChecker: checker}
	inv, err := inventory.NewBuilder().SetTools([]inventory.ServerTool{getFileContents(translations.NullTranslationHelper, nil)}).
		WithToolsets([]string{"all"}).WithFeatureChecker(checker).Build()
	require.NoError(t, err)
	cfg := MCPServerConfig{Version: "test", Translator: translations.NullTranslationHelper, Logger: slog.New(slog.DiscardHandler)}
	server, err := NewMCPServer(context.Background(), &cfg, deps, inv)
	require.NoError(t, err)

	clientToServerR, clientToServerW := io.Pipe()
	serverToClientR, serverToClientW := io.Pipe()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	loggedIO := mcplog.NewIOLogger(clientToServerR, serverToClientW, logger)
	ss, err := server.Connect(context.Background(), &mcp.IOTransport{Reader: loggedIO, Writer: loggedIO}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ss.Close() })

	caps := &mcp.ClientCapabilities{}
	caps.AddExtension(filesExtensionID, map[string]any{"download": map[string]any{}})
	client := mcp.NewClient(&mcp.Implementation{Name: "test"}, &mcp.ClientOptions{Capabilities: caps})
	cs, err := client.Connect(context.Background(), &mcp.IOTransport{Reader: serverToClientR, Writer: clientToServerW}, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })

	result, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_file_contents",
		Arguments: map[string]any{"owner": "owner", "repo": "repo", "path": signedTestPath, "sha": signedTestCommit},
	})
	require.NoError(t, err)
	require.False(t, result.IsError)
	metaJSON, err := json.Marshal(result.Meta[filesExtensionID])
	require.NoError(t, err)
	assert.Contains(t, string(metaJSON), signedTestToken, "the client must still receive the URL")
	assert.Contains(t, logs.String(), "[stdout]", "the response must have gone through the logger")
	assert.NotContains(t, logs.String(), signedTestToken)
	assert.Contains(t, logs.String(), "[REDACTED]")
}

// signedMCPCall calls get_file_contents through a real MCP client, so the
// result includes everything a model could see (content and structuredContent).
func signedMCPCall(t *testing.T, api *http.Client, baseURL string, flag, capability bool, args map[string]any) string {
	t.Helper()
	var flags []inventory.FeatureFlag
	if flag {
		flags = append(flags, FeatureFlagFilesExtension)
	}
	checker := featureCheckerFor(flags...)
	client := mustNewGHClient(t, api)
	if baseURL != "" {
		var err error
		client, err = github.NewClient(github.WithHTTPClient(api), github.WithEnterpriseURLs(baseURL, baseURL))
		require.NoError(t, err)
	}
	deps := BaseDeps{Client: client, featureChecker: checker}
	inv, err := inventory.NewBuilder().SetTools([]inventory.ServerTool{getFileContents(translations.NullTranslationHelper, nil)}).
		WithToolsets([]string{"all"}).WithFeatureChecker(checker).Build()
	require.NoError(t, err)
	cfg := MCPServerConfig{Version: "test", Translator: translations.NullTranslationHelper, Logger: slog.New(slog.DiscardHandler)}
	server, err := NewMCPServer(context.Background(), &cfg, deps, inv)
	require.NoError(t, err)
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(context.Background(), st, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ss.Close() })
	caps := &mcp.ClientCapabilities{}
	if capability {
		caps.AddExtension(filesExtensionID, map[string]any{"download": map[string]any{}})
	}
	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "test"}, &mcp.ClientOptions{Capabilities: caps})
	cs, err := mcpClient.Connect(context.Background(), ct, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	result, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_file_contents", Arguments: args})
	require.NoError(t, err)
	// Meta is the extension channel; everything else is model-visible.
	visible, err := json.Marshal(map[string]any{
		"content": result.Content, "structuredContent": result.StructuredContent, "isError": result.IsError,
	})
	require.NoError(t, err)
	return string(visible)
}

func TestFilesExtensionOptedInNeverExposesDownloadURLToModel(t *testing.T) {
	const bigSize = 2 * 1024 * 1024
	dirURL := signedTestURL("raw.githubusercontent.com")
	big := gitBlobSHA([]byte("big"))
	anonDirURL := "https://raw.githubusercontent.com/owner/repo/" + signedTestCommit + "/dir/pub.txt"
	paramDirURL := "https://github.com/owner/repo/raw/c/dir/param.txt;token=" + signedTestToken
	doubleEncodedDirURL := "https://github.com/owner/repo/raw/c/dir/dbl.txt%253Btoken=" + signedTestToken
	encodedParamDirURL := "https://github.com/owner/repo/raw/c/dir/enc.txt%3Btoken=" + signedTestToken
	repoJSON := map[string]string{
		"private":  `{"private":true,"visibility":"private","full_name":"owner/repo"}`,
		"internal": `{"private":true,"visibility":"internal","full_name":"owner/repo"}`,
		"missing":  `{"private":true,"full_name":"owner/repo"}`,
	}
	newAPI := func(t *testing.T, visibility, _ string) *http.Client {
		return MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/repos/owner/repo":
				mockResponse(t, http.StatusOK, repoJSON[visibility])(w, r)
			case strings.Contains(r.URL.Path, "/git/trees/"):
				if strings.HasSuffix(r.URL.Path, signedTestCommit) {
					mockResponse(t, http.StatusOK, `{"tree":[{"path":"big.bin","type":"blob","mode":"100644","sha":"`+big+`"}]}`)(w, r)
					return
				}
				http.NotFound(w, r)
			case strings.HasSuffix(r.URL.Path, "/contents/dir"):
				mockResponse(t, http.StatusOK, []*github.RepositoryContent{
					{Type: new("file"), Name: new("a.txt"), Path: new("dir/a.txt"), SHA: &big, Size: new(3), DownloadURL: &dirURL},
					{Type: new("file"), Name: new("pub.txt"), Path: new("dir/pub.txt"), SHA: &big, Size: new(3), DownloadURL: &anonDirURL},
					{Type: new("file"), Name: new("param.txt"), Path: new("dir/param.txt"), SHA: &big, Size: new(3), DownloadURL: &paramDirURL},
					{Type: new("file"), Name: new("enc.txt"), Path: new("dir/enc.txt"), SHA: &big, Size: new(3), DownloadURL: &encodedParamDirURL},
					{Type: new("file"), Name: new("dbl.txt"), Path: new("dir/dbl.txt"), SHA: &big, Size: new(3), DownloadURL: &doubleEncodedDirURL},
					{Type: new("dir"), Name: new("sub"), Path: new("dir/sub")},
				})(w, r)
			case strings.HasSuffix(r.URL.Path, "/contents/big.bin"):
				mockResponse(t, http.StatusOK, &github.RepositoryContent{
					Type: new("file"), Name: new("big.bin"), Path: new("big.bin"), SHA: &big, Size: new(bigSize),
					Encoding: new("none"), DownloadURL: &dirURL,
				})(w, r)
			default:
				http.NotFound(w, r)
			}
		})
	}
	dirArgs := map[string]any{"owner": "owner", "repo": "repo", "path": "dir", "sha": signedTestCommit}
	bigArgs := map[string]any{"owner": "owner", "repo": "repo", "path": "big.bin", "sha": signedTestCommit}

	t.Run("directory listing", func(t *testing.T) {
		fieldsArgs := map[string]any{"owner": "owner", "repo": "repo", "path": "dir", "sha": signedTestCommit, "fields": []any{"name", "download_url"}}
		for name, args := range map[string]map[string]any{"plain": dirArgs, "fields": fieldsArgs} {
			for _, state := range []struct {
				name             string
				flag, capability bool
			}{{"flag off", false, false}, {"flag off with capability", false, true}, {"flag on no capability", true, false}, {"opted in", true, true}} {
				t.Run(name+"/"+state.name, func(t *testing.T) {
					out := signedMCPCall(t, newAPI(t, "private", ""), "", state.flag, state.capability, args)
					assert.NotContains(t, out, signedTestToken, "token-bearing download_url must never be model-visible")
					assert.Contains(t, out, "a.txt", "the listing must stay usable")
					assert.Contains(t, out, "pub.txt")
					if state.flag && state.capability {
						assert.NotContains(t, out, anonDirURL)
					} else {
						assert.Contains(t, out, anonDirURL, "anonymous token-free URLs are preserved")
					}
					if name == "plain" {
						assert.Contains(t, out, `"sha":"`+big+`"`, "other fields are intact")
					}
				})
			}
		}
	})

	t.Run("large file without a usable target", func(t *testing.T) {
		for name, tc := range map[string]struct {
			visibility string
			baseURL    string
		}{
			"internal visibility": {"internal", ""},
			"missing visibility":  {"missing", ""},
			"enterprise host":     {"private", "https://ghe.example/api/v3/"},
		} {
			t.Run(name, func(t *testing.T) {
				opted := signedMCPCall(t, newAPI(t, tc.visibility, ""), tc.baseURL, true, true, bigArgs)
				assert.NotContains(t, opted, signedTestToken)
				assert.NotContains(t, opted, "githubusercontent.com")
				assert.Contains(t, opted, "too large to display")
				assert.Contains(t, opted, `"type":"resource_link"`, "the file stays readable through the resource link")
				flagOff := signedMCPCall(t, newAPI(t, tc.visibility, ""), tc.baseURL, false, true, bigArgs)
				noCapability := signedMCPCall(t, newAPI(t, tc.visibility, ""), tc.baseURL, true, false, bigArgs)
				assert.Equal(t, flagOff, noCapability)
				assert.NotContains(t, flagOff, signedTestToken, "the large-file message never carries a token-bearing URL")
				assert.Contains(t, flagOff, `"type":"resource_link"`)
			})
		}
	})

	t.Run("large private file with a valid target", func(t *testing.T) {
		validBig := strings.Replace(signedTestURL("raw.githubusercontent.com"), "docs/secret%20file.txt", "big.bin", 1)
		api := MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/repos/owner/repo":
				mockResponse(t, http.StatusOK, repoJSON["private"])(w, r)
			case strings.Contains(r.URL.Path, "/git/trees/"):
				mockResponse(t, http.StatusOK, `{"tree":[{"path":"big.bin","type":"blob","mode":"100644","sha":"`+big+`"}]}`)(w, r)
			default:
				mockResponse(t, http.StatusOK, &github.RepositoryContent{
					Type: new("file"), Name: new("big.bin"), SHA: &big, Size: new(bigSize), Encoding: new("none"), DownloadURL: &validBig,
				})(w, r)
			}
		})
		opted := signedMCPCall(t, api, "", true, true, bigArgs)
		assert.NotContains(t, opted, signedTestToken)
		assert.Contains(t, opted, "available for download")
	})
}

func TestLargeFileMessageRedactsTokenBearingURLsInEveryState(t *testing.T) {
	const bigSize = 2 * 1024 * 1024
	big := gitBlobSHA([]byte("big"))
	anonymous := "https://raw.githubusercontent.com/owner/repo/" + signedTestCommit + "/big.bin"
	args := map[string]any{"owner": "owner", "repo": "repo", "path": "big.bin", "sha": signedTestCommit}
	for name, tc := range map[string]struct {
		url       string
		sensitive bool
	}{
		"raw token":                    {signedTestURL("raw.githubusercontent.com"), true},
		"LFS media token":              {signedTestURL("media.githubusercontent.com"), true},
		"trailing dot host":            {"https://raw.githubusercontent.com./o/r/c/p?sig=" + signedTestToken, true},
		"schemeless":                   {"raw.githubusercontent.com/o/r/c/p?sig=" + signedTestToken, true},
		"path parameter":               {"https://github.com/o/r/raw/c/p;token=" + signedTestToken, true},
		"encoded path parameter":       {"https://github.com/o/r/raw/c/p%3Btoken=" + signedTestToken, true},
		"encoded lower path parameter": {"https://github.com/o/r/raw/c/p%3btoken=" + signedTestToken, true},
		"encoded question":             {"https://github.com/o/r/raw/c/p%3Ftoken=" + signedTestToken, true},
		"double encoded":               {"https://github.com/o/r/raw/c/p%253Btoken=" + signedTestToken, true},
		"semicolon query":              {"https://example.test/f?a=1;token=" + signedTestToken, true},
		"fragment":                     {"https://example.test/f#token=" + signedTestToken, true},
		"userinfo":                     {"https://user:" + signedTestToken + "@example.test/f", true},
		"anonymous":                    {anonymous, false},
	} {
		t.Run(name, func(t *testing.T) {
			api := MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/repos/owner/repo":
					mockResponse(t, http.StatusOK, `{"private":true,"visibility":"private","full_name":"owner/repo"}`)(w, r)
				case strings.Contains(r.URL.Path, "/git/trees/"):
					mockResponse(t, http.StatusOK, `{"tree":[{"path":"big.bin","type":"blob","mode":"100644","sha":"`+big+`"}]}`)(w, r)
				default:
					mockResponse(t, http.StatusOK, &github.RepositoryContent{
						Type: new("file"), Name: new("big.bin"), Path: new("big.bin"), SHA: &big, Size: new(bigSize),
						Encoding: new("none"), DownloadURL: &tc.url,
					})(w, r)
				}
			})
			for _, state := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
				out := signedMCPCall(t, api, "", state[0], state[1], args)
				if !state[0] || !state[1] {
					// Opted-in private requests fail closed instead when the target is unusable.
					assert.Contains(t, out, `"type":"resource_link"`, "flag=%v capability=%v", state[0], state[1])
				}
				if tc.sensitive {
					assert.NotContains(t, out, signedTestToken, "flag=%v capability=%v", state[0], state[1])
					continue
				}
				if !state[0] || !state[1] {
					assert.Contains(t, out, anonymous, "anonymous URLs are preserved outside the opted-in path")
				}
			}
		})
	}
}

func TestTokenBearingDownloadURL(t *testing.T) {
	const raw = "https://raw.githubusercontent.com/o/r/c/"
	for url, sensitive := range map[string]bool{
		raw + "a-b_c.v1.bin":                       false,
		raw + "my%20file.txt":                      false,
		raw + "caf%C3%A9.txt":                      false,
		"https://ghes.example:8443/raw/o/r/c/p.md": false,
		"http://raw.githubusercontent.com/o/r/c/p": false,
		"":                    false,
		raw + "p?token=S":     true,
		raw + "p#token=S":     true,
		raw + "p;token=S":     true,
		raw + "p%3Btoken=S":   true,
		raw + "p%3btoken=S":   true,
		raw + "p%3Ftoken=S":   true,
		raw + "p%23token=S":   true,
		raw + "p%253Btoken=S": true,
		raw + "p%2Fq":         true,
		raw + "p%26sig%3DS":   true,
		raw + "p%40host":      true,
		raw + "p%00":          true,
		raw + "p%7f":          true,
		raw + "p%zz":          true,
		raw + "p%2":           true,
		"https://u:S@raw.githubusercontent.com/o": true,
		"raw.githubusercontent.com/o/r/c/p":       true,
		"/o/r/c/p":                                true,
		"ftp://example.test/p":                    true,
		"https:///p":                              true,
	} {
		assert.Equal(t, sensitive, tokenBearingDownloadURL(url), url)
	}
}
