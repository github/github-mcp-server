package github

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/ifc"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fileDownloadTestDeps struct {
	BaseDeps
	options FileDownloadOptions
}

func (d fileDownloadTestDeps) GetFileDownloadOptions(context.Context) FileDownloadOptions {
	return d.options
}

type fileDownloadTestTransport func(*http.Request) (*http.Response, error)

func (f fileDownloadTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type trackedDownloadBody struct {
	io.Reader
	closed bool
}

func (b *trackedDownloadBody) Close() error {
	b.closed = true
	return nil
}

func TestFilesExtensionDownloads(t *testing.T) {
	content := []byte("public file\n")
	sha := gitBlobSHA(content)
	const token = "test-secret-token"
	const commit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const path = "docs/file #1.txt"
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
		protocol    string
		renamed     bool
		ifc         bool
		shortSHA    bool
	}{
		{name: "baseline"},
		{name: "flag off", capability: capability},
		{name: "client does not support download", flag: true, capability: map[string]any{}},
		{name: "old protocol", flag: true, capability: capability, protocol: "2025-11-25"},
		{name: "public", flag: true, capability: capability, visibility: "public", anonymous: string(content), wantTarget: true, wantLookups: 1},
		{name: "abbreviated commit", flag: true, capability: capability, visibility: "public", anonymous: string(content), wantTarget: true, wantLookups: 1, shortSHA: true},
		{name: "renamed public with IFC", flag: true, capability: capability, visibility: "public", anonymous: string(content), wantTarget: true, wantLookups: 1, renamed: true, ifc: true},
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
			canonical := "owner/repo"
			if tc.renamed {
				canonical = "new-owner/new-repo"
			}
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
					if tc.renamed {
						http.Redirect(w, r, "/repositories/123", http.StatusMovedPermanently)
						return
					}
					switch tc.visibility {
					case "public":
						mockResponse(t, http.StatusOK, `{"private":false,"visibility":"public","full_name":"owner/repo"}`)(w, r)
					case "private":
						mockResponse(t, http.StatusOK, `{"private":true,"visibility":"private"}`)(w, r)
					case "missing":
						mockResponse(t, http.StatusOK, `{"private":false}`)(w, r)
					default:
						mockResponse(t, http.StatusInternalServerError, `{"message":"unavailable"}`)(w, r)
					}
				case tc.renamed && r.URL.Path == "/repositories/123":
					mockResponse(t, http.StatusOK, `{"private":false,"visibility":"public","full_name":"new-owner/new-repo"}`)(w, r)
				case tc.shortSHA && r.URL.Path == "/repos/owner/repo/commits/"+commit[:7]:
					_, _ = w.Write([]byte(commit))
				default:
					http.NotFound(w, r)
				}
			})
			anonymousCalls := 0
			transport := recorderTransport{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				anonymousCalls++
				assert.Equal(t, "raw.githubusercontent.com", r.URL.Host)
				assert.Equal(t, "/"+canonical+"/"+commit+"/"+path, r.URL.Path)
				assert.Empty(t, r.Header.Get("Authorization"))
				assert.Empty(t, r.Header.Get("Cookie"))
				assert.Empty(t, r.Header.Get("Accept"))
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
			var flags []inventory.FeatureFlag
			if tc.flag {
				flags = append(flags, FeatureFlagFilesExtension)
			}
			if tc.ifc {
				flags = append(flags, FeatureFlagIFCLabels)
			}
			deps := BaseDeps{Client: mustNewGHClient(t, api), featureChecker: featureCheckerFor(flags...)}
			inputSHA := commit
			if tc.shortSHA {
				inputSHA = commit[:7]
			}
			request := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo", "path": path, "sha": inputSHA})
			protocol := tc.protocol
			if protocol == "" {
				protocol = inventory.ProtocolVersionMultiRoundTrip
			}
			if tc.capability != nil {
				request.Params.Meta = mcp.Meta{mcp.MetaKeyProtocolVersion: protocol, mcp.MetaKeyClientCapabilities: tc.capability}
			}
			tool := getFileContents(translations.NullTranslationHelper, transport)
			result, err := tool.Handler(deps)(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			require.NotNil(t, result)
			assert.Equal(t, tc.wantLookups, lookups)
			assert.Equal(t, tc.wantError, result.IsError)
			if tc.ifc {
				assert.Equal(t, ifc.PublicUntrusted(), result.Meta["ifc"])
			} else {
				assert.NotContains(t, result.Meta, "ifc")
			}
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
				assert.Equal(t, "https://raw.githubusercontent.com/"+canonical+"/"+commit+"/docs/file%20%231.txt", meta.Downloads[0].URL)
				assert.Equal(t, len(content), meta.Downloads[0].Size)
				assert.Equal(t, "omit", meta.Downloads[0].Credentials)
				assert.Equal(t, "sha-256", meta.Downloads[0].Digest.Algorithm)
				assert.NotEmpty(t, meta.Downloads[0].Digest.Value)
				assert.NotContains(t, string(encoded), string(content))
			} else {
				assert.NotContains(t, result.Meta, filesExtensionID)
			}
			if tc.wantError {
				assert.Equal(t, 1, anonymousCalls)
			}
			if tc.name == "baseline" {
				baseline = string(encoded)
			}
			if !tc.wantTarget && !tc.wantError {
				assert.Equal(t, baseline, string(encoded))
				assert.Zero(t, anonymousCalls)
			}
		})
	}
}

func TestFilesExtensionTrustedCUSRouteAndTransport(t *testing.T) {
	content := []byte("public file\n")
	sha := gitBlobSHA(content)
	const commit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const path = "docs/file.txt"
	cases := []struct {
		name        string
		baseURL     string
		options     FileDownloadOptions
		visibility  string
		redirect    bool
		wantLookup  int
		wantTarget  bool
		wantError   bool
		wantRawCall int
	}{
		{
			name:        "standard GitHub.com route",
			baseURL:     "https://api.github.com/",
			visibility:  "public",
			wantLookup:  1,
			wantTarget:  true,
			wantRawCall: 1,
		},
		{
			name:        "trusted GitHub.com CUS route off",
			baseURL:     "https://cus.internal/api/v3/",
			options:     FileDownloadOptions{GitHubDotCom: true, CUSRouteOff: true, CUSBaseURL: "https://cus.internal/api/v3/"},
			visibility:  "public",
			wantLookup:  1,
			wantTarget:  true,
			wantRawCall: 1,
		},
		{
			name:       "CUS route on",
			baseURL:    "https://cus.internal/api/v3/",
			options:    FileDownloadOptions{GitHubDotCom: true, CUSBaseURL: "https://cus.internal/api/v3/"},
			visibility: "public",
		},
		{
			name:       "unknown route rejected even when CUS is trusted",
			baseURL:    "https://custom.internal/api/v3/",
			options:    FileDownloadOptions{GitHubDotCom: true, CUSRouteOff: true, CUSBaseURL: "https://cus.internal/api/v3/"},
			visibility: "public",
		},
		{
			name:       "enterprise route rejected even when CUS route-off is set",
			baseURL:    "https://ghe.example/api/v3/",
			options:    FileDownloadOptions{GitHubDotCom: true, CUSRouteOff: true, CUSBaseURL: "https://cus.internal/api/v3/"},
			visibility: "public",
		},
		{
			name:       "private repository rejected",
			baseURL:    "https://cus.internal/api/v3/",
			options:    FileDownloadOptions{GitHubDotCom: true, CUSRouteOff: true, CUSBaseURL: "https://cus.internal/api/v3/"},
			visibility: "private",
			wantLookup: 1,
		},
		{
			name:       "unknown visibility rejected",
			baseURL:    "https://cus.internal/api/v3/",
			options:    FileDownloadOptions{GitHubDotCom: true, CUSRouteOff: true, CUSBaseURL: "https://cus.internal/api/v3/"},
			visibility: "unknown",
			wantLookup: 1,
		},
		{
			name:        "redirect is rejected on injected transport",
			baseURL:     "https://cus.internal/api/v3/",
			options:     FileDownloadOptions{GitHubDotCom: true, CUSRouteOff: true, CUSBaseURL: "https://cus.internal/api/v3/"},
			visibility:  "public",
			redirect:    true,
			wantLookup:  1,
			wantError:   true,
			wantRawCall: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lookups := 0
			api := MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/repos/owner/repo/contents/"+path):
					mockResponse(t, http.StatusOK, &github.RepositoryContent{
						Name: new("file.txt"), Type: new("file"), SHA: &sha,
						Size: new(len(content)), Content: new(string(content)),
					})(w, r)
				case strings.HasSuffix(r.URL.Path, "/repos/owner/repo"):
					lookups++
					switch tc.visibility {
					case "public":
						mockResponse(t, http.StatusOK, `{"private":false,"visibility":"public","full_name":"owner/repo"}`)(w, r)
					case "private":
						mockResponse(t, http.StatusOK, `{"private":true,"visibility":"private"}`)(w, r)
					default:
						mockResponse(t, http.StatusOK, `{"private":false,"visibility":"unknown","full_name":"owner/repo"}`)(w, r)
					}
				default:
					http.NotFound(w, r)
				}
			})
			client, err := github.NewClient(
				github.WithHTTPClient(api),
				github.WithEnterpriseURLs(tc.baseURL, tc.baseURL),
			)
			require.NoError(t, err)

			rawCalls := 0
			var responseBody *trackedDownloadBody
			rawTransport := fileDownloadTestTransport(func(req *http.Request) (*http.Response, error) {
				rawCalls++
				assert.Equal(t, "raw.githubusercontent.com", req.URL.Host)
				assert.Empty(t, req.Header.Get("Authorization"))
				assert.Empty(t, req.Header.Get("Cookie"))
				assert.Empty(t, req.Header.Get("Accept"))
				req.Header.Set("X-Download-Trace", "instrumented")
				assert.Equal(t, "instrumented", req.Header.Get("X-Download-Trace"))

				if tc.redirect {
					responseBody = &trackedDownloadBody{Reader: strings.NewReader("")}
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": []string{"https://example.com/redirect"}},
						Body:       responseBody,
						Request:    req,
					}, nil
				}
				responseBody = &trackedDownloadBody{Reader: strings.NewReader(string(content))}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       responseBody,
					Request:    req,
				}, nil
			})
			tc.options.Transport = rawTransport
			flags := featureCheckerFor(FeatureFlagFilesExtension)
			deps := fileDownloadTestDeps{
				Client:         client,
				featureChecker: flags,
				options:        tc.options,
			}
			request := createMCPRequest(map[string]any{
				"owner": "owner", "repo": "repo", "path": path, "sha": commit,
			})
			request.Params.Meta = mcp.Meta{
				mcp.MetaKeyProtocolVersion: inventory.ProtocolVersionMultiRoundTrip,
				mcp.MetaKeyClientCapabilities: map[string]any{
					"extensions": map[string]any{
						filesExtensionID: map[string]any{"download": map[string]any{}},
					},
				},
			}

			tool := getFileContents(translations.NullTranslationHelper, http.DefaultTransport)
			result, err := tool.Handler(deps)(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			require.NotNil(t, result)
			assert.Equal(t, tc.wantLookup, lookups)
			assert.Equal(t, tc.wantRawCall, rawCalls)
			assert.Equal(t, tc.wantError, result.IsError)
			if responseBody != nil {
				assert.True(t, responseBody.closed)
			}
			if tc.wantTarget {
				assert.Contains(t, result.Meta, filesExtensionID)
			} else {
				assert.NotContains(t, result.Meta, filesExtensionID)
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
			req.Params.Meta = mcp.Meta{mcp.MetaKeyProtocolVersion: inventory.ProtocolVersionMultiRoundTrip, mcp.MetaKeyClientCapabilities: tc.meta}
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
	assert.NotContains(t, AllowedFeatureFlags, FeatureFlagPrivateFilesExtension)
	assert.NotContains(t, InsidersFeatureFlags, FeatureFlagPrivateFilesExtension)
	assert.False(t, ResolveFeatureFlags([]string{FeatureFlagPrivateFilesExtension}, true)[FeatureFlagPrivateFilesExtension])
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
		mockResponse(t, http.StatusOK, `{"private":false,"visibility":"public","full_name":"owner/repo"}`)(w, r)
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
