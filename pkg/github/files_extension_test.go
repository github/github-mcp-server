package github

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFilesExtensionDownloads(t *testing.T) {
	content := []byte("public file\n")
	sha := gitBlobSHA(content)
	const token = "test-secret-token"
	capability := map[string]any{"extensions": map[string]any{filesExtensionID: map[string]any{"download": map[string]any{}}}}
	cases := []struct {
		name        string
		flag        bool
		capability  any
		visibility  string
		anonymous   string
		wantTarget  bool
		wantError   bool
		wantLookups int
	}{
		{name: "baseline"},
		{name: "flag off", capability: capability},
		{name: "client does not support download", flag: true, capability: map[string]any{}},
		{name: "public", flag: true, capability: capability, visibility: "public", anonymous: string(content), wantTarget: true, wantLookups: 1},
		{name: "private", flag: true, capability: capability, visibility: "private", wantLookups: 1},
		{name: "visibility unknown", flag: true, capability: capability, visibility: "unknown", wantLookups: 1},
		{name: "visibility missing", flag: true, capability: capability, visibility: "missing", wantLookups: 1},
		{name: "unavailable public file", flag: true, capability: capability, visibility: "public", wantError: true, wantLookups: 1},
		{name: "redirected public file", flag: true, capability: capability, visibility: "public", anonymous: "redirect", wantError: true, wantLookups: 1},
		{name: "mismatched public file", flag: true, capability: capability, visibility: "public", anonymous: "incorrect", wantError: true, wantLookups: 1},
	}
	var baseline string
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lookups := 0
			api := MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.Contains(r.URL.Path, "/contents/"):
					mockResponse(t, http.StatusOK, &github.RepositoryContent{
						Name: new("file.txt"), Type: new("file"), SHA: &sha,
						Size: new(len(content)), Content: new(string(content)),
						DownloadURL: new("https://example.com/file?token=" + token),
					})(w, r)
				case r.URL.Path == "/repos/owner/repo":
					lookups++
					switch tc.visibility {
					case "public":
						mockResponse(t, http.StatusOK, `{"private":false,"visibility":"public"}`)(w, r)
					case "private":
						mockResponse(t, http.StatusOK, `{"private":true,"visibility":"private"}`)(w, r)
					case "missing":
						mockResponse(t, http.StatusOK, `{"private":false}`)(w, r)
					default:
						mockResponse(t, http.StatusInternalServerError, `{"message":"unavailable"}`)(w, r)
					}
				default:
					http.NotFound(w, r)
				}
			})
			anonymousCalls := 0
			transport := recorderTransport{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				anonymousCalls++
				assert.Equal(t, "api.github.com", r.URL.Host)
				assert.Empty(t, r.Header.Get("Authorization"))
				assert.Empty(t, r.Header.Get("Cookie"))
				assert.Equal(t, "application/vnd.github.raw+json", r.Header.Get("Accept"))
				if tc.anonymous == "redirect" {
					http.Redirect(w, r, "https://example.com/redirect", http.StatusFound)
					return
				}
				if tc.anonymous == "" {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write([]byte(tc.anonymous))
			})}
			deps := BaseDeps{Client: mustNewGHClient(t, api), featureChecker: featureCheckerFor()}
			if tc.flag {
				deps.featureChecker = featureCheckerFor(FeatureFlagFilesExtension)
			}
			request := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo", "path": "file.txt", "sha": strings.Repeat("a", 40)})
			if tc.capability != nil {
				request.Params.Meta = mcp.Meta{mcp.MetaKeyClientCapabilities: tc.capability}
			}
			tool := getFileContents(translations.NullTranslationHelper, transport)
			result, err := tool.Handler(deps)(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			require.NotNil(t, result)
			assert.Equal(t, tc.wantLookups, lookups)
			assert.Equal(t, tc.wantError, result.IsError)
			encoded, err := json.Marshal(result)
			require.NoError(t, err)
			assert.NotContains(t, string(encoded), token)
			if tc.wantTarget {
				require.Equal(t, 1, anonymousCalls)
				var meta struct {
					Downloads []struct {
						URL         string `json:"url"`
						Size        int    `json:"size"`
						Credentials string `json:"credentials"`
						Digest      struct {
							Algorithm string `json:"algorithm"`
							Value     string `json:"value"`
						} `json:"digest"`
					} `json:"downloads"`
				}
				metaJSON, err := json.Marshal(result.Meta[filesExtensionID])
				require.NoError(t, err)
				require.NoError(t, json.Unmarshal(metaJSON, &meta))
				require.Len(t, meta.Downloads, 1)
				assert.Equal(t, "https://api.github.com/repos/owner/repo/git/blobs/"+sha, meta.Downloads[0].URL)
				assert.Equal(t, len(content), meta.Downloads[0].Size)
				assert.Equal(t, "omit", meta.Downloads[0].Credentials)
				assert.Equal(t, "sha-256", meta.Downloads[0].Digest.Algorithm)
				assert.NotEmpty(t, meta.Downloads[0].Digest.Value)
				assert.NotContains(t, string(encoded), string(content))
			} else {
				assert.NotContains(t, result.Meta, filesExtensionID)
			}
			if tc.name == "baseline" {
				baseline = string(encoded)
			}
			if tc.name == "flag off" || tc.name == "client does not support download" || tc.name == "private" || tc.name == "visibility unknown" || tc.name == "visibility missing" {
				assert.Equal(t, baseline, string(encoded))
				assert.Zero(t, anonymousCalls)
			}
		})
	}
}

func TestFilesExtensionCapabilityRequiresPerRequestDownload(t *testing.T) {
	for _, tc := range []struct {
		name string
		meta any
		want bool
	}{
		{"missing", nil, false},
		{"download", map[string]any{"extensions": map[string]any{filesExtensionID: map[string]any{"download": map[string]any{}}}}, true},
		{"null download", map[string]any{"extensions": map[string]any{filesExtensionID: map[string]any{"download": nil}}}, false},
		{"invalid download", map[string]any{"extensions": map[string]any{filesExtensionID: map[string]any{"download": true}}}, false},
		{"unknown revision", map[string]any{"extensions": map[string]any{filesExtensionID: map[string]any{"download": map[string]any{}, "revision": "future"}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := createMCPRequest(nil)
			req.Params.Meta = mcp.Meta{mcp.MetaKeyClientCapabilities: tc.meta}
			assert.Equal(t, tc.want, clientAcceptsFileDownloads(&req))
		})
	}
}

func TestFilesExtensionServerCapability(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "on"}[enabled], func(t *testing.T) {
			flags := []inventory.FeatureFlag{}
			if enabled {
				flags = append(flags, FeatureFlagFilesExtension)
			}
			checker := featureCheckerFor(flags...)
			deps := BaseDeps{featureChecker: checker}
			inv, err := inventory.NewBuilder().WithFeatureChecker(checker).Build()
			require.NoError(t, err)
			cfg := MCPServerConfig{Version: "test", Translator: translations.NullTranslationHelper, Logger: slog.New(slog.DiscardHandler)}
			server, err := NewMCPServer(context.Background(), &cfg, deps, inv)
			require.NoError(t, err)
			st, ct := mcp.NewInMemoryTransports()
			ss, err := server.Connect(context.Background(), st, nil)
			require.NoError(t, err)
			t.Cleanup(func() { _ = ss.Close() })
			client := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil)
			cs, err := client.Connect(context.Background(), ct, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
			require.NoError(t, err)
			t.Cleanup(func() { _ = cs.Close() })
			_, ok := cs.InitializeResult().Capabilities.Extensions[filesExtensionID]
			assert.Equal(t, enabled, ok)
		})
	}
	assert.NotContains(t, InsidersFeatureFlags, FeatureFlagFilesExtension)
	assert.Contains(t, AllowedFeatureFlags, FeatureFlagFilesExtension)
}

func TestFilesExtensionOverMCP(t *testing.T) {
	content := []byte("hello")
	sha := gitBlobSHA(content)
	api := MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/contents/") {
			mockResponse(t, http.StatusOK, &github.RepositoryContent{
				Name: new("file.txt"), Type: new("file"), SHA: &sha,
				Size: new(len(content)), Content: new(string(content)),
			})(w, r)
			return
		}
		mockResponse(t, http.StatusOK, `{"private":false,"visibility":"public"}`)(w, r)
	})
	transport := recorderTransport{handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(content)
	})}
	checker := featureCheckerFor(FeatureFlagFilesExtension)
	deps := BaseDeps{Client: mustNewGHClient(t, api), featureChecker: checker}
	inv, err := inventory.NewBuilder().SetTools([]inventory.ServerTool{getFileContents(translations.NullTranslationHelper, transport)}).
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
	caps.AddExtension(filesExtensionID, map[string]any{"download": map[string]any{}})
	client := mcp.NewClient(&mcp.Implementation{Name: "test"}, &mcp.ClientOptions{Capabilities: caps})
	cs, err := client.Connect(context.Background(), ct, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	result, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_file_contents",
		Arguments: map[string]any{"owner": "owner", "repo": "repo", "path": "file.txt", "sha": strings.Repeat("a", 40)},
	})
	require.NoError(t, err)
	require.False(t, result.IsError)
	assert.Contains(t, result.Meta, filesExtensionID)
	wire, err := json.Marshal(result)
	require.NoError(t, err)
	assert.NotContains(t, string(wire), string(content))
}
