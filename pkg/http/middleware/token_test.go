package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	ghcontext "github.com/github/github-mcp-server/v2/pkg/context"
	"github.com/github/github-mcp-server/v2/pkg/http/headers"
	"github.com/github/github-mcp-server/v2/pkg/http/oauth"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractUserToken(t *testing.T) {
	oauthCfg := &oauth.Config{
		BaseURL:             "https://example.com",
		AuthorizationServer: "https://github.com/login/oauth",
	}

	tests := []struct {
		name               string
		authHeader         string
		expectedStatusCode int
		expectedTokenType  utils.TokenType
		expectedToken      string
		expectTokenInfo    bool
		expectWWWAuth      bool
	}{
		// Missing authorization header
		{
			name:               "missing Authorization header returns 401 with WWW-Authenticate",
			authHeader:         "",
			expectedStatusCode: http.StatusUnauthorized,
			expectTokenInfo:    false,
			expectWWWAuth:      true,
		},
		// Personal Access Token (classic) - ghp_ prefix
		{ //nolint:gosec // G101: Synthetic token fixture exercises classic PAT prefix detection; it cannot authenticate.
			name:               "personal access token (classic) with Bearer prefix",
			authHeader:         "Bearer ghp_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectedStatusCode: http.StatusOK,
			expectedTokenType:  utils.TokenTypePersonalAccessToken,
			expectedToken:      "ghp_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectTokenInfo:    true,
		},
		{ //nolint:gosec // G101: Synthetic token fixture exercises lowercase bearer parsing; it cannot authenticate.
			name:               "personal access token (classic) with bearer lowercase",
			authHeader:         "bearer ghp_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectedStatusCode: http.StatusOK,
			expectedTokenType:  utils.TokenTypePersonalAccessToken,
			expectedToken:      "ghp_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectTokenInfo:    true,
		},
		{
			name:               "personal access token (classic) without Bearer prefix",
			authHeader:         "ghp_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectedStatusCode: http.StatusOK,
			expectedTokenType:  utils.TokenTypePersonalAccessToken,
			expectedToken:      "ghp_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectTokenInfo:    true,
		},
		// Fine-grained Personal Access Token - github_pat_ prefix
		{ //nolint:gosec // G101: Synthetic token fixture exercises fine-grained PAT prefix detection; it cannot authenticate.
			name:               "fine-grained personal access token with Bearer prefix",
			authHeader:         "Bearer github_pat_xxxxxxxxxxxxxxxxxxxxxxx",
			expectedStatusCode: http.StatusOK,
			expectedTokenType:  utils.TokenTypeFineGrainedPersonalAccessToken,
			expectedToken:      "github_pat_xxxxxxxxxxxxxxxxxxxxxxx",
			expectTokenInfo:    true,
		},
		{ //nolint:gosec // G101: Synthetic token fixture exercises fine-grained PAT parsing without a bearer prefix; it cannot authenticate.
			name:               "fine-grained personal access token without Bearer prefix",
			authHeader:         "github_pat_xxxxxxxxxxxxxxxxxxxxxxx",
			expectedStatusCode: http.StatusOK,
			expectedTokenType:  utils.TokenTypeFineGrainedPersonalAccessToken,
			expectedToken:      "github_pat_xxxxxxxxxxxxxxxxxxxxxxx",
			expectTokenInfo:    true,
		},
		// OAuth Access Token - gho_ prefix
		{
			name:               "OAuth access token with Bearer prefix",
			authHeader:         "Bearer gho_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectedStatusCode: http.StatusOK,
			expectedTokenType:  utils.TokenTypeOAuthAccessToken,
			expectedToken:      "gho_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectTokenInfo:    true,
		},
		{
			name:               "OAuth access token without Bearer prefix",
			authHeader:         "gho_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectedStatusCode: http.StatusOK,
			expectedTokenType:  utils.TokenTypeOAuthAccessToken,
			expectedToken:      "gho_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectTokenInfo:    true,
		},
		// User-to-Server GitHub App Token - ghu_ prefix
		{
			name:               "user-to-server GitHub App token with Bearer prefix",
			authHeader:         "Bearer ghu_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectedStatusCode: http.StatusOK,
			expectedTokenType:  utils.TokenTypeUserToServerGitHubAppToken,
			expectedToken:      "ghu_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectTokenInfo:    true,
		},
		{
			name:               "user-to-server GitHub App token without Bearer prefix",
			authHeader:         "ghu_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectedStatusCode: http.StatusOK,
			expectedTokenType:  utils.TokenTypeUserToServerGitHubAppToken,
			expectedToken:      "ghu_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectTokenInfo:    true,
		},
		// Server-to-Server GitHub App Token (installation token) - ghs_ prefix
		{ //nolint:gosec // G101: Synthetic token fixture exercises installation token prefix detection; it cannot authenticate.
			name:               "server-to-server GitHub App token with Bearer prefix",
			authHeader:         "Bearer ghs_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectedStatusCode: http.StatusOK,
			expectedTokenType:  utils.TokenTypeServerToServerGitHubAppToken,
			expectedToken:      "ghs_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectTokenInfo:    true,
		},
		{
			name:               "server-to-server GitHub App token without Bearer prefix",
			authHeader:         "ghs_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectedStatusCode: http.StatusOK,
			expectedTokenType:  utils.TokenTypeServerToServerGitHubAppToken,
			expectedToken:      "ghs_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			expectTokenInfo:    true,
		},
		// Old-style Personal Access Token (40 hex characters, pre-2021)
		{
			name:               "old-style personal access token (40 hex chars) with Bearer prefix",
			authHeader:         "Bearer 0123456789abcdef0123456789abcdef01234567",
			expectedStatusCode: http.StatusOK,
			expectedTokenType:  utils.TokenTypePersonalAccessToken,
			expectedToken:      "0123456789abcdef0123456789abcdef01234567",
			expectTokenInfo:    true,
		},
		{
			name:               "old-style personal access token (40 hex chars) without Bearer prefix",
			authHeader:         "0123456789abcdef0123456789abcdef01234567",
			expectedStatusCode: http.StatusOK,
			expectedTokenType:  utils.TokenTypePersonalAccessToken,
			expectedToken:      "0123456789abcdef0123456789abcdef01234567",
			expectTokenInfo:    true,
		},
		// Error cases
		{
			name:               "unsupported GitHub-Bearer header returns 400",
			authHeader:         "GitHub-Bearer some_encrypted_token",
			expectedStatusCode: http.StatusBadRequest,
			expectTokenInfo:    false,
		},
		{
			name:               "invalid token format returns 400",
			authHeader:         "Bearer invalid_token_format",
			expectedStatusCode: http.StatusBadRequest,
			expectTokenInfo:    false,
		},
		{
			name:               "unrecognized prefix returns 400",
			authHeader:         "Bearer xyz_notavalidprefix",
			expectedStatusCode: http.StatusBadRequest,
			expectTokenInfo:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var capturedTokenInfo *ghcontext.TokenInfo
			var tokenInfoCaptured bool

			nextHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				capturedTokenInfo, tokenInfoCaptured = ghcontext.GetTokenInfo(r.Context())
				w.WriteHeader(http.StatusOK)
			})

			middleware := ExtractUserToken(oauthCfg)
			handler := middleware(nextHandler)

			req := httptest.NewRequest(http.MethodGet, "/test", nil)
			if tt.authHeader != "" {
				req.Header.Set(headers.AuthorizationHeader, tt.authHeader)
			}
			rr := httptest.NewRecorder()

			handler.ServeHTTP(rr, req)

			assert.Equal(t, tt.expectedStatusCode, rr.Code)

			if tt.expectWWWAuth {
				wwwAuth := rr.Header().Get("WWW-Authenticate")
				assert.NotEmpty(t, wwwAuth, "expected WWW-Authenticate header")
				assert.Contains(t, wwwAuth, "Bearer resource_metadata=")
			}

			if tt.expectTokenInfo {
				require.True(t, tokenInfoCaptured, "expected TokenInfo to be present in context")
				require.NotNil(t, capturedTokenInfo)
				assert.Equal(t, tt.expectedTokenType, capturedTokenInfo.TokenType)
				assert.Equal(t, tt.expectedToken, capturedTokenInfo.Token)
			} else {
				assert.False(t, tokenInfoCaptured, "expected no TokenInfo in context")
			}
		})
	}
}

func TestExtractUserToken_NilOAuthConfig(t *testing.T) {
	var capturedTokenInfo *ghcontext.TokenInfo
	var tokenInfoCaptured bool

	nextHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedTokenInfo, tokenInfoCaptured = ghcontext.GetTokenInfo(r.Context())
		w.WriteHeader(http.StatusOK)
	})

	middleware := ExtractUserToken(nil)
	handler := middleware(nextHandler)

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req.Header.Set(headers.AuthorizationHeader, "Bearer ghp_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx")
	rr := httptest.NewRecorder()

	handler.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)
	require.True(t, tokenInfoCaptured)
	require.NotNil(t, capturedTokenInfo)
	assert.Equal(t, utils.TokenTypePersonalAccessToken, capturedTokenInfo.TokenType)
}

func TestExtractUserToken_MissingAuthHeader_WWWAuthenticateFormat(t *testing.T) {
	oauthCfg := &oauth.Config{
		BaseURL:             "https://api.example.com",
		AuthorizationServer: "https://github.com/login/oauth",
		ResourcePath:        "/mcp",
	}

	nextHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	middleware := ExtractUserToken(oauthCfg)
	handler := middleware(nextHandler)

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	// No Authorization header
	rr := httptest.NewRecorder()

	handler.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusUnauthorized, rr.Code)
	wwwAuth := rr.Header().Get("WWW-Authenticate")
	assert.NotEmpty(t, wwwAuth)
	assert.Contains(t, wwwAuth, "Bearer")
	assert.Contains(t, wwwAuth, "resource_metadata=")
	assert.Contains(t, wwwAuth, "/.well-known/oauth-protected-resource")
}

func TestSendAuthChallenge(t *testing.T) {
	tests := []struct {
		name             string
		oauthCfg         *oauth.Config
		requestPath      string
		expectedContains []string
	}{
		{
			name: "with base URL configured",
			oauthCfg: &oauth.Config{
				BaseURL: "https://mcp.example.com",
			},
			requestPath: "/api/test",
			expectedContains: []string{
				"Bearer",
				"resource_metadata=",
				"https://mcp.example.com/.well-known/oauth-protected-resource",
			},
		},
		{
			name:        "with nil config uses request host",
			oauthCfg:    nil,
			requestPath: "/api/test",
			expectedContains: []string{
				"Bearer",
				"resource_metadata=",
				"/.well-known/oauth-protected-resource",
			},
		},
		{
			name: "with resource path configured",
			oauthCfg: &oauth.Config{
				BaseURL:      "https://mcp.example.com",
				ResourcePath: "/mcp",
			},
			requestPath: "/api/test",
			expectedContains: []string{
				"Bearer",
				"resource_metadata=",
				"/mcp",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, tt.requestPath, nil)

			sendAuthChallenge(rr, req, tt.oauthCfg)

			assert.Equal(t, http.StatusUnauthorized, rr.Code)
			wwwAuth := rr.Header().Get("WWW-Authenticate")
			for _, expected := range tt.expectedContains {
				assert.Contains(t, wwwAuth, expected)
			}
		})
	}
}

func TestExtractUserTokenWithStaticToken(t *testing.T) {
	oauthCfg := &oauth.Config{
		BaseURL:             "https://example.com",
		AuthorizationServer: "https://github.com/login/oauth",
	}
	const staticToken = "ghp_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx" //nolint:gosec // G101: synthetic token fixture cannot authenticate.

	tests := []struct {
		name               string
		staticToken        string
		authHeader         string
		expectedStatusCode int
		expectedToken      string
		expectedTokenType  utils.TokenType
		expectWWWAuth      bool
	}{
		{
			name:               "missing header uses static token",
			staticToken:        staticToken,
			expectedStatusCode: http.StatusOK,
			expectedToken:      staticToken,
			expectedTokenType:  utils.TokenTypePersonalAccessToken,
		},
		{
			name:               "explicit header takes precedence over static token",
			staticToken:        staticToken,
			authHeader:         "Bearer github_pat_xxxxxxxxxxxxxxxxxxxxxxx", //nolint:gosec // G101: synthetic token fixture cannot authenticate.
			expectedStatusCode: http.StatusOK,
			expectedToken:      "github_pat_xxxxxxxxxxxxxxxxxxxxxxx",
			expectedTokenType:  utils.TokenTypeFineGrainedPersonalAccessToken,
		},
		{
			name:               "malformed header is still rejected",
			staticToken:        staticToken,
			authHeader:         "Bearer invalid_token_format",
			expectedStatusCode: http.StatusBadRequest,
		},
		{
			name:               "empty static token keeps the 401 challenge",
			staticToken:        "",
			expectedStatusCode: http.StatusUnauthorized,
			expectWWWAuth:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var capturedTokenInfo *ghcontext.TokenInfo
			var tokenInfoCaptured bool

			nextHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				capturedTokenInfo, tokenInfoCaptured = ghcontext.GetTokenInfo(r.Context())
				w.WriteHeader(http.StatusOK)
			})

			handler := ExtractUserTokenWithStaticToken(oauthCfg, tt.staticToken)(nextHandler)

			req := httptest.NewRequest(http.MethodGet, "/test", nil)
			if tt.authHeader != "" {
				req.Header.Set(headers.AuthorizationHeader, tt.authHeader)
			}
			rr := httptest.NewRecorder()

			handler.ServeHTTP(rr, req)

			assert.Equal(t, tt.expectedStatusCode, rr.Code)
			if tt.expectWWWAuth {
				assert.Contains(t, rr.Header().Get("WWW-Authenticate"), "Bearer resource_metadata=")
			}

			if tt.expectedToken != "" {
				require.True(t, tokenInfoCaptured, "expected TokenInfo to be present in context")
				require.NotNil(t, capturedTokenInfo)
				assert.Equal(t, tt.expectedToken, capturedTokenInfo.Token)
				assert.Equal(t, tt.expectedTokenType, capturedTokenInfo.TokenType)
			} else {
				assert.False(t, tokenInfoCaptured, "expected no TokenInfo in context")
			}
		})
	}
}

func TestExtractUserTokenWithStaticToken_CrossOriginRejected(t *testing.T) {
	oauthCfg := &oauth.Config{
		BaseURL:             "https://example.com",
		AuthorizationServer: "https://github.com/login/oauth",
	}
	const (
		staticToken = "ghp_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx" //nolint:gosec // G101: synthetic token fixture cannot authenticate.
		callerToken = "ghp_yyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyy" //nolint:gosec // G101: synthetic token fixture cannot authenticate.
	)

	tests := []struct {
		name         string
		origin       string
		secFetchSite string
		authHeader   string
		wantStatus   int
		wantToken    string
	}{
		{
			name:       "non-browser request uses static token",
			wantStatus: http.StatusOK,
			wantToken:  staticToken,
		},
		{
			name:       "cross-origin Origin is rejected before fallback",
			origin:     "https://evil.example",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "null Origin is rejected before fallback",
			origin:     "null",
			wantStatus: http.StatusForbidden,
		},
		{
			name:         "cross-site Sec-Fetch-Site is rejected before fallback",
			secFetchSite: "cross-site",
			wantStatus:   http.StatusForbidden,
		},
		{
			name:         "same-site Sec-Fetch-Site is rejected before fallback",
			secFetchSite: "same-site",
			wantStatus:   http.StatusForbidden,
		},
		{
			name:       "same-origin Origin is allowed",
			origin:     "https://example.com",
			wantStatus: http.StatusOK,
			wantToken:  staticToken,
		},
		{
			name:         "same-origin Sec-Fetch-Site is allowed",
			secFetchSite: "same-origin",
			wantStatus:   http.StatusOK,
			wantToken:    staticToken,
		},
		{
			name:       "explicit token with cross-origin Origin is allowed",
			origin:     "https://evil.example",
			authHeader: "Bearer " + callerToken,
			wantStatus: http.StatusOK,
			wantToken:  callerToken,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var capturedTokenInfo *ghcontext.TokenInfo
			var tokenInfoCaptured bool

			nextHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				capturedTokenInfo, tokenInfoCaptured = ghcontext.GetTokenInfo(r.Context())
				w.WriteHeader(http.StatusOK)
			})

			handler := ExtractUserTokenWithStaticToken(oauthCfg, staticToken)(nextHandler)

			req := httptest.NewRequest(http.MethodPost, "/test", nil)
			if tt.origin != "" {
				req.Header.Set(headers.OriginHeader, tt.origin)
			}
			if tt.secFetchSite != "" {
				req.Header.Set(headers.SecFetchSiteHeader, tt.secFetchSite)
			}
			if tt.authHeader != "" {
				req.Header.Set(headers.AuthorizationHeader, tt.authHeader)
			}
			rr := httptest.NewRecorder()

			handler.ServeHTTP(rr, req)

			assert.Equal(t, tt.wantStatus, rr.Code)
			if tt.wantToken == "" {
				assert.False(t, tokenInfoCaptured, "expected no TokenInfo in context")
				return
			}
			require.True(t, tokenInfoCaptured, "expected TokenInfo to be present in context")
			require.NotNil(t, capturedTokenInfo)
			assert.Equal(t, tt.wantToken, capturedTokenInfo.Token)
		})
	}
}

func TestExtractUserTokenWithStaticToken_EmptyAuthorizationHeaderRejected(t *testing.T) {
	oauthCfg := &oauth.Config{
		BaseURL:             "https://example.com",
		AuthorizationServer: "https://github.com/login/oauth",
	}
	const staticToken = "ghp_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx" //nolint:gosec // G101: synthetic token fixture cannot authenticate.

	tests := []struct {
		name    string
		headers []string
	}{
		{name: "explicitly empty header", headers: []string{""}},
		{name: "empty header followed by caller token", headers: []string{"", "Bearer ghp_yyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyy"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var tokenInfoCaptured bool
			nextHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, tokenInfoCaptured = ghcontext.GetTokenInfo(r.Context())
				w.WriteHeader(http.StatusOK)
			})

			handler := ExtractUserTokenWithStaticToken(oauthCfg, staticToken)(nextHandler)

			req := httptest.NewRequest(http.MethodGet, "/test", nil)
			for _, value := range tt.headers {
				req.Header.Add(headers.AuthorizationHeader, value)
			}
			rr := httptest.NewRecorder()

			handler.ServeHTTP(rr, req)

			assert.Equal(t, http.StatusBadRequest, rr.Code)
			assert.False(t, tokenInfoCaptured, "expected no TokenInfo in context")
		})
	}
}
