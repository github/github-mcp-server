package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"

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
		for _, args := range []map[string]any{
			dirArgs,
			{"owner": "owner", "repo": "repo", "path": "dir", "sha": signedTestCommit, "fields": []any{"name", "download_url"}},
		} {
			opted := signedMCPCall(t, newAPI(t, "private", ""), "", true, true, args)
			assert.NotContains(t, opted, signedTestToken)
			assert.Contains(t, opted, "a.txt", "the listing must stay usable")
		}
		// Flag off and non-opted-in outputs are unchanged and identical to each other.
		flagOff := signedMCPCall(t, newAPI(t, "private", ""), "", false, true, dirArgs)
		noCapability := signedMCPCall(t, newAPI(t, "private", ""), "", true, false, dirArgs)
		assert.Equal(t, flagOff, noCapability)
		assert.NotContains(t, flagOff, signedTestToken, "token-bearing URLs are redacted regardless of the flag")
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
				assert.NotContains(t, flagOff, signedTestToken, "token-bearing URLs are redacted regardless of the flag")
			})
		}
	})

	t.Run("large private file with a well-formed GitHub URL", func(t *testing.T) {
		// No GitHub-issued URL is ever handed out, even when it looks valid.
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
		assert.NotContains(t, opted, "githubusercontent.com")
		assert.NotContains(t, opted, filesExtensionID)
		assert.Contains(t, opted, `"type":"resource_link"`)
	})
}

func TestFilesExtensionPrivateFilesNeverGetGitHubTargets(t *testing.T) {
	content := "hello private"
	sha := gitBlobSHA([]byte(content))
	lfs := "version https://git-lfs.github.com/spec/v1\noid sha256:abc\nsize 10\n"
	lfsSHA := gitBlobSHA([]byte(lfs))
	url := signedTestURL("raw.githubusercontent.com")
	for name, body := range map[string]string{"regular file": content, "LFS pointer": lfs} {
		t.Run(name, func(t *testing.T) {
			fileSHA := sha
			if body == lfs {
				fileSHA = lfsSHA
			}
			api := MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/repos/owner/repo" {
					mockResponse(t, http.StatusOK, `{"private":true,"visibility":"private","full_name":"owner/repo"}`)(w, r)
					return
				}
				mockResponse(t, http.StatusOK, &github.RepositoryContent{
					Type: new("file"), Name: new("f.txt"), Path: new("f.txt"), SHA: &fileSHA, Size: new(len(body)),
					Encoding: new("base64"), Content: new(base64.StdEncoding.EncodeToString([]byte(body))), DownloadURL: &url,
				})(w, r)
			})
			args := map[string]any{"owner": "owner", "repo": "repo", "path": "f.txt", "sha": signedTestCommit}
			opted := signedMCPCall(t, api, "", true, true, args)
			assert.NotContains(t, opted, signedTestToken)
			assert.NotContains(t, opted, "githubusercontent.com")
			assert.NotContains(t, opted, filesExtensionID, "no download target is issued for private files")
			assert.Contains(t, opted, "f.txt", "the file stays readable")
			assert.Equal(t, signedMCPCall(t, api, "", false, true, args), signedMCPCall(t, api, "", true, false, args),
				"flag-off and non-opted-in outputs are identical")
		})
	}
}

func TestFilesExtensionCommandLoggingRedactsGitHubURLs(t *testing.T) {
	var logs bytes.Buffer
	var out bytes.Buffer
	lg := mcplog.NewIOLogger(nil, &out, slog.New(slog.NewTextHandler(&logs, nil)))
	_, err := lg.Write([]byte(`{"url":"` + signedTestURL("raw.githubusercontent.com") + `"}`))
	require.NoError(t, err)
	assert.NotContains(t, logs.String(), signedTestToken)
	assert.Contains(t, out.String(), signedTestToken, "the transmitted bytes are unchanged")
}

func TestTokenBearingDownloadURLRedactedRegardlessOfFlag(t *testing.T) {
	const bigSize = 2 * 1024 * 1024
	big := gitBlobSHA([]byte("big"))
	public := "https://raw.githubusercontent.com/owner/repo/" + signedTestCommit + "/dir/a.txt"
	cases := map[string]struct {
		url       string
		sensitive bool
	}{
		"raw token":         {signedTestURL("raw.githubusercontent.com"), true},
		"LFS media token":   {signedTestURL("media.githubusercontent.com"), true},
		"other param":       {"https://example.test/f?access_token=" + signedTestToken, true},
		"userinfo":          {"https://user:" + signedTestToken + "@example.test/f", true},
		"trailing dot host": {"https://raw.githubusercontent.com./owner/repo/c/p?sig=" + signedTestToken, true},
		"schemeless":        {"raw.githubusercontent.com/owner/repo/c/p?sig=" + signedTestToken, true},
		"semicolon query":   {"https://example.test/f?a=1;token=" + signedTestToken, true},
		"fragment":          {"https://example.test/f#token=" + signedTestToken, true},
		"unknown param":     {"https://ghes.example/raw/f?sig=" + signedTestToken, true},
		"anonymous":         {public, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			api := MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/repos/owner/repo":
					mockResponse(t, http.StatusOK, `{"private":true,"visibility":"private","full_name":"owner/repo"}`)(w, r)
				case strings.Contains(r.URL.Path, "/git/trees/"):
					mockResponse(t, http.StatusOK, `{"tree":[{"path":"big.bin","type":"blob","mode":"100644","sha":"`+big+`"}]}`)(w, r)
				case strings.HasSuffix(r.URL.Path, "/contents/dir"):
					mockResponse(t, http.StatusOK, []*github.RepositoryContent{
						{Type: new("file"), Name: new("a.txt"), Path: new("dir/a.txt"), SHA: &big, Size: new(3), DownloadURL: &tc.url},
					})(w, r)
				default:
					mockResponse(t, http.StatusOK, &github.RepositoryContent{
						Type: new("file"), Name: new("big.bin"), Path: new("big.bin"), SHA: &big, Size: new(bigSize),
						Encoding: new("none"), DownloadURL: &tc.url,
					})(w, r)
				}
			})
			for _, args := range []map[string]any{
				{"owner": "owner", "repo": "repo", "path": "dir", "sha": signedTestCommit},
				{"owner": "owner", "repo": "repo", "path": "dir", "sha": signedTestCommit, "fields": []any{"name", "download_url"}},
				{"owner": "owner", "repo": "repo", "path": "big.bin", "sha": signedTestCommit},
			} {
				for _, state := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
					out := signedMCPCall(t, api, "", state[0], state[1], args)
					if tc.sensitive {
						assert.NotContains(t, out, signedTestToken, "flag=%v capability=%v", state[0], state[1])
					}
				}
				flagOff := signedMCPCall(t, api, "", false, false, args)
				if tc.sensitive {
					assert.NotContains(t, flagOff, signedTestToken)
					assert.True(t, strings.Contains(flagOff, "a.txt") || strings.Contains(flagOff, "big.bin"), "non-sensitive fields are preserved")
				} else {
					assert.Contains(t, flagOff, public, "anonymous URLs are preserved when the flag is off")
				}
			}
		})
	}
}
