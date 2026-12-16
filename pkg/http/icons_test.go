package http

import (
	"encoding/json"
	"image/png"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/github"
	"github.com/github/github-mcp-server/v2/pkg/http/headers"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/go-chi/chi/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTPIconMetadataAndRoutes(t *testing.T) {
	apiHost, err := utils.NewAPIHost("https://api.github.com")
	require.NoError(t, err)
	cfg := &ServerConfig{Version: "test", BaseURL: "https://public.example/", ResourcePath: "/mcp/"}
	h := NewHTTPMcpHandler(t.Context(), cfg, github.BaseDeps{}, translations.NullTranslationHelper,
		slog.Default(), apiHost, WithScopeFetcher(allScopesFetcher{}))
	r := newHTTPRouter(func(r chi.Router) {
		h.RegisterMiddleware(r)
		h.RegisterRoutes(r)
	}, h.RegisterIconRoutes)

	call := func(body string, result any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://internal.example/", strings.NewReader(body))
		req.Header.Set(headers.ContentTypeHeader, headers.ContentTypeJSON)
		req.Header.Set(headers.AcceptHeader, "application/json, text/event-stream")
		req.Header.Set(headers.AuthorizationHeader, "ghs_test-token")
		req.Header.Set(headers.MCPProtocolVersionHeader, "2025-11-25")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var reply struct {
			Result json.RawMessage `json:"result"`
		}
		payload := rec.Body.String()
		if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
			for line := range strings.SplitSeq(payload, "\n") {
				if data, ok := strings.CutPrefix(line, "data: "); ok {
					payload = data
					break
				}
			}
		}
		require.NoError(t, json.Unmarshal([]byte(payload), &reply), rec.Body.String())
		require.NoError(t, json.Unmarshal(reply.Result, result), rec.Body.String())
		assert.NotContains(t, rec.Body.String(), "data:image/png;base64,")
	}

	verifyIcons := func(icons []mcp.Icon, name string) {
		t.Helper()
		require.Len(t, icons, 2)
		for i, theme := range []mcp.IconTheme{mcp.IconThemeLight, mcp.IconThemeDark} {
			icon := icons[i]
			assert.Equal(t, theme, icon.Theme)
			assert.Equal(t, "image/png", icon.MIMEType)
			assert.Equal(t, "https://public.example/mcp/icons/"+name+"-"+string(theme)+".png", icon.Source)
			u, err := url.Parse(icon.Source)
			require.NoError(t, err)
			for _, path := range []string{u.Path, strings.TrimPrefix(u.Path, "/mcp")} {
				rec := httptest.NewRecorder()
				r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				assert.Equal(t, "image/png", rec.Header().Get("Content-Type"))
				_, err := png.Decode(rec.Body)
				require.NoError(t, err)
			}
		}
	}

	var initialized mcp.InitializeResult
	call(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`, &initialized)
	require.NotNil(t, initialized.ServerInfo)
	verifyIcons(initialized.ServerInfo.Icons, "mark-github")

	var tools mcp.ListToolsResult
	call(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`, &tools)
	i := slices.IndexFunc(tools.Tools, func(tool *mcp.Tool) bool { return tool.Name == "get_me" })
	require.NotEqual(t, -1, i)
	verifyIcons(tools.Tools[i].Icons, "person")

	var templates mcp.ListResourceTemplatesResult
	call(`{"jsonrpc":"2.0","id":1,"method":"resources/templates/list","params":{}}`, &templates)
	require.NotEmpty(t, templates.ResourceTemplates)
	for _, template := range templates.ResourceTemplates {
		require.Len(t, template.Icons, 2)
		for _, icon := range template.Icons {
			assert.Contains(t, icon.Source, "https://public.example/mcp/icons/")
		}
	}

	head := httptest.NewRecorder()
	r.ServeHTTP(head, httptest.NewRequest(http.MethodHead, "/icons/mark-github-light.png", nil))
	assert.Equal(t, http.StatusOK, head.Code)
	assert.Equal(t, "image/png", head.Header().Get("Content-Type"))
	assert.Empty(t, head.Body.String())

	for _, path := range []string{"/icons/missing.png", "/icons/nested/repo-light.png", "/icons/required_icons.txt"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		assert.Equal(t, http.StatusNotFound, rec.Code)
	}

	post := httptest.NewRecorder()
	r.ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/icons/repo-light.png", nil))
	assert.Equal(t, http.StatusMethodNotAllowed, post.Code)
}

func TestIconBaseURLFromRequest(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "http://internal.example:8080/", nil)
	req.Header.Set("X-Forwarded-Host", "public.example")
	req.Header.Set("X-Forwarded-Proto", "https")
	h := &Handler{config: &ServerConfig{}}
	assert.Empty(t, h.iconBaseURL(req))
	h.RegisterIconRoutes(chi.NewRouter())
	assert.Equal(t, "http://internal.example:8080/icons", h.iconBaseURL(req))
	h.config.TrustProxyHeaders = true
	assert.Equal(t, "https://public.example/icons", h.iconBaseURL(req))
}
