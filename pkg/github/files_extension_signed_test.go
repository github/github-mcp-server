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

	"github.com/github/github-mcp-server/v2/pkg/inventory"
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
				assert.False(t, expires.After(requestStart.Add(assumedSignedFileDownloadTTL-signedFileDownloadExpiryMargin)))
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
		mockResponse(t, http.StatusOK, `{"private":true,"visibility":"private"}`)(w, r)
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
			time.Sleep(1500 * time.Millisecond)
			mockResponse(t, http.StatusOK, &github.RepositoryContent{
				Name: new("secret file.txt"), Type: new("file"), SHA: &sha,
				Size: new(len(content)), Content: new(string(content)), DownloadURL: &downloadURL,
			})(w, r)
			return
		}
		mockResponse(t, http.StatusOK, `{"private":true,"visibility":"private"}`)(w, r)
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
	limit := requestStart.Add(assumedSignedFileDownloadTTL - signedFileDownloadExpiryMargin)
	assert.False(t, expires.After(limit), "expiry must be counted from request start")
	assert.True(t, expires.Before(responseProcessed.Add(assumedSignedFileDownloadTTL-signedFileDownloadExpiryMargin-time.Second)),
		"expiry must not be counted from response processing")
}
