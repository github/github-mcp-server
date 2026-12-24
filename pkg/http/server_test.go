package http

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ghcontext "github.com/github/github-mcp-server/v2/pkg/context"
	"github.com/github/github-mcp-server/v2/pkg/github"
	"github.com/github/github-mcp-server/v2/pkg/http/middleware"
	"github.com/github/github-mcp-server/v2/pkg/http/oauth"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/scopes"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunHTTPServerRejectsInvalidStaticTools(t *testing.T) {
	tests := []struct {
		name         string
		enabledTools []string
	}{
		{
			name:         "mixed valid and invalid tools",
			enabledTools: []string{"get_file_contents", "nonexistent_tool"},
		},
		{
			name:         "all invalid tools",
			enabledTools: []string{"nonexistent_tool", "another_nonexistent_tool"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := RunHTTPServer(ServerConfig{
				Version:      "test",
				Host:         "https://github.com",
				EnabledTools: tt.enabledTools,
			})

			require.ErrorIs(t, err, inventory.ErrUnknownTools)
			assert.ErrorContains(t, err, "failed to build inventory")
		})
	}
}

func TestHTTPLogLevel(t *testing.T) {
	tests := []struct {
		name        string
		configured  string
		logFilePath string
		want        slog.Level
		wantErr     bool
	}{
		{name: "default to info on stderr", want: slog.LevelInfo},
		{name: "default to debug with log file", logFilePath: "server.log", want: slog.LevelDebug},
		{name: "debug", configured: "debug", want: slog.LevelDebug},
		{name: "info overrides log file default", configured: "info", logFilePath: "server.log", want: slog.LevelInfo},
		{name: "warn", configured: "warn", want: slog.LevelWarn},
		{name: "error", configured: "error", want: slog.LevelError},
		{name: "invalid level", configured: "trace", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			level, err := httpLogLevel(tt.configured, tt.logFilePath)
			if tt.wantErr {
				require.Error(t, err)
				assert.ErrorContains(t, err, "must be debug, info, warn, or error")
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, level)
		})
	}
}

func TestHTTPLogLevelFiltersRecords(t *testing.T) {
	level, err := httpLogLevel("warn", "")
	require.NoError(t, err)

	var output strings.Builder
	logger := slog.New(slog.NewTextHandler(&output, &slog.HandlerOptions{Level: level}))
	logger.Info("session connected")
	logger.Warn("request warning")
	logger.Error("request failed")

	assert.NotContains(t, output.String(), "session connected")
	assert.Contains(t, output.String(), "request warning")
	assert.Contains(t, output.String(), "request failed")
}

func TestNewOAuthConfig(t *testing.T) {
	tests := []struct {
		name                string
		authorizationServer string
	}{
		{
			name: "unset preserves host-derived authorization server",
		},
		{
			name:                "explicit override is propagated",
			authorizationServer: "https://oauth-proxy.example.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := newOAuthConfig(ServerConfig{
				BaseURL:             "https://mcp.example.com",
				ResourcePath:        "/mcp",
				TrustProxyHeaders:   true,
				AuthorizationServer: tt.authorizationServer,
			})

			assert.Equal(t, &oauth.Config{
				BaseURL:             "https://mcp.example.com",
				ResourcePath:        "/mcp",
				TrustProxyHeaders:   true,
				AuthorizationServer: tt.authorizationServer,
			}, cfg)
		})
	}
}

func TestHTTPRouterCORSContract(t *testing.T) {
	router := newHTTPRouter(
		func(r chi.Router) {
			r.Use(middleware.ExtractUserToken(&oauth.Config{
				BaseURL:      "https://mcp.example.com",
				ResourcePath: "/mcp",
			}))
			r.Post("/", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})
		},
		func(r chi.Router) {
			r.Get("/metadata", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})
			r.Get("/metadata-error", func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "metadata unavailable", http.StatusInternalServerError)
			})
		},
	)

	tests := []struct {
		name            string
		method          string
		path            string
		requestHeaders  string
		expectedStatus  int
		expectChallenge bool
		expectedAllow   []string
	}{
		{
			name:           "MCP preflight",
			method:         http.MethodOptions,
			path:           "/",
			requestHeaders: "content-type, mcp-method, mcp-name, mcp-param-owner, mcp-param-region",
			expectedStatus: http.StatusOK,
			expectedAllow:  []string{"Content-Type", "Mcp-Method", "Mcp-Name", "Mcp-Param-owner", "Mcp-Param-Region"},
		},
		{
			name:           "metadata preflight",
			method:         http.MethodOptions,
			path:           "/metadata",
			requestHeaders: "content-type",
			expectedStatus: http.StatusOK,
			expectedAllow:  []string{"Content-Type"},
		},
		{
			name:            "authentication challenge",
			method:          http.MethodPost,
			path:            "/",
			expectedStatus:  http.StatusUnauthorized,
			expectChallenge: true,
		},
		{
			name:           "metadata success",
			method:         http.MethodGet,
			path:           "/metadata",
			expectedStatus: http.StatusNoContent,
		},
		{
			name:           "metadata error",
			method:         http.MethodGet,
			path:           "/metadata-error",
			expectedStatus: http.StatusInternalServerError,
		},
		{
			name:           "method not allowed",
			method:         http.MethodPost,
			path:           "/metadata",
			expectedStatus: http.StatusMethodNotAllowed,
		},
		{
			name:           "not found",
			method:         http.MethodGet,
			path:           "/not-found",
			expectedStatus: http.StatusNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, nil)
			req.Header.Set("Origin", "https://confer.to")
			if tt.method == http.MethodOptions {
				req.Header.Set("Access-Control-Request-Method", http.MethodPost)
				req.Header.Set("Access-Control-Request-Headers", tt.requestHeaders)
			}

			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			assert.Equal(t, tt.expectedStatus, rec.Code)
			assert.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
			assert.Empty(t, rec.Header().Get("Access-Control-Allow-Credentials"))
			assert.Contains(t, rec.Header().Get("Access-Control-Expose-Headers"), "Mcp-Session-Id")
			assert.Contains(t, rec.Header().Get("Access-Control-Expose-Headers"), "WWW-Authenticate")
			for _, header := range tt.expectedAllow {
				assert.Contains(t, rec.Header().Get("Access-Control-Allow-Headers"), header)
			}
			if tt.expectChallenge {
				assert.Equal(t,
					`Bearer resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource/mcp"`,
					rec.Header().Get("WWW-Authenticate"),
				)
			}
		})
	}
}

func TestOAuthChallengeMetadataRouteContracts(t *testing.T) {
	const baseURL = "https://mcp.example.com"
	oauthCfg := &oauth.Config{
		BaseURL:      baseURL,
		ResourcePath: "/mcp",
	}
	apiHost, err := utils.NewAPIHost("https://api.github.com")
	require.NoError(t, err)
	oauthHandler, err := oauth.NewAuthHandler(oauthCfg, apiHost)
	require.NoError(t, err)

	resourcePaths := []string{
		"/",
		"/readonly",
		"/insiders",
		"/readonly/insiders",
		"/x/repos",
		"/x/repos/readonly",
		"/x/repos/insiders",
		"/x/repos/readonly/insiders",
	}

	router := newHTTPRouter(
		func(r chi.Router) {
			r.Use(middleware.ExtractUserToken(oauthCfg))
			for _, path := range resourcePaths {
				r.Post(path, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNoContent)
				})
			}
		},
		oauthHandler.RegisterRoutes,
	)

	for _, path := range resourcePaths {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, path, nil)
			req.Header.Set("Origin", "https://confer.to")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusUnauthorized, rec.Code)
			assert.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
			challenge := rec.Header().Get("WWW-Authenticate")
			require.True(t, strings.HasPrefix(challenge, `Bearer resource_metadata="`))
			metadataURL := strings.TrimSuffix(
				strings.TrimPrefix(challenge, `Bearer resource_metadata="`),
				`"`,
			)
			metadataPath := strings.TrimPrefix(metadataURL, baseURL)

			req = httptest.NewRequest(http.MethodGet, metadataPath, nil)
			req.Header.Set("Origin", "https://confer.to")
			rec = httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))

			var metadata map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &metadata))
			expectedResourcePath := "/mcp"
			if path != "/" {
				expectedResourcePath += path
			}
			assert.Equal(t, baseURL+expectedResourcePath, metadata["resource"])
		})
	}

	// Query-bearing MCP server URLs must round-trip: the challenge's
	// resource_metadata URL and the served metadata document's "resource"
	// must both carry the exact same query as the URL the client connects to,
	// because go-sdk validates metadata.resource with exact string equality.
	queryPath := "/x/repos?features=issue_dependencies"
	t.Run(queryPath, func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, queryPath, nil)
		req.Header.Set("Origin", "https://confer.to")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		require.Equal(t, http.StatusUnauthorized, rec.Code)
		challenge := rec.Header().Get("WWW-Authenticate")
		require.True(t, strings.HasPrefix(challenge, `Bearer resource_metadata="`))
		metadataURL := strings.TrimSuffix(
			strings.TrimPrefix(challenge, `Bearer resource_metadata="`),
			`"`,
		)
		assert.Equal(t,
			baseURL+"/.well-known/oauth-protected-resource/mcp/x/repos?features=issue_dependencies",
			metadataURL,
		)

		metadataPaths := []string{
			strings.TrimPrefix(metadataURL, baseURL),
			oauth.OAuthProtectedResourcePrefix + queryPath,
		}
		for _, metadataPath := range metadataPaths {
			req = httptest.NewRequest(http.MethodGet, metadataPath, nil)
			req.Header.Set("Origin", "https://confer.to")
			rec = httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			var metadata map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &metadata))
			assert.Equal(t, baseURL+"/mcp"+queryPath, metadata["resource"])
		}
	})

	req := httptest.NewRequest(
		http.MethodGet,
		oauth.OAuthProtectedResourcePrefix+"/mcp/unknown",
		nil,
	)
	req.Header.Set("Origin", "https://confer.to")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
	assert.Empty(t, rec.Header().Get("WWW-Authenticate"))
}

func TestInitGlobalToolScopeMapUsesHost(t *testing.T) {
	tests := []struct {
		name     string
		hostType utils.HostType
		want     string
	}{
		{
			name:     "dotcom uses semantic search",
			hostType: utils.HostTypeDotcom,
			want:     "Search issues using natural-language semantic matching. Best for conceptual or paraphrased queries (e.g. \"login fails after password reset\"). Already scoped to is:issue.",
		},
		{
			name:     "GHES uses lexical search",
			hostType: utils.HostTypeGHES,
			want:     "Search for issues in GitHub repositories using issues search syntax already scoped to is:issue",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			translations := make(map[string]string)
			translator := func(key, defaultValue string) string {
				if value, ok := translations[key]; ok {
					return value
				}
				translations[key] = defaultValue
				return defaultValue
			}

			require.NoError(t, initGlobalToolScopeMap(translator, tt.hostType))

			tool := github.SearchIssues(translator, github.WithHost(tt.hostType))
			assert.True(t, strings.HasPrefix(tool.Tool.Description, tt.want))
			assert.Contains(t, tool.Tool.Description, "status:")
		})
	}
}

func TestEventPollsAreChallengedLikeTheirReaders(t *testing.T) {
	require.NoError(t, initGlobalToolScopeMap(translations.NullTranslationHelper, utils.HostTypeDotcom))
	t.Cleanup(func() {
		scopes.SetGlobalToolScopeMap(nil)
		scopes.SetEventReader(nil)
	})

	access, ok := scopes.GetEventScopeAccess(github.EventWorkflowRunCompleted, json.RawMessage(`{"owner":"octo","repo":"widgets","run_id":1}`))
	require.True(t, ok, "a workflow run poll is held to actions_get's scopes")
	assert.Equal(t, []string{"repo"}, access.ResolveChallenge(map[string]any{}, nil))
}

func TestCreateHTTPFeatureChecker(t *testing.T) {
	tests := []struct {
		name           string
		staticFeatures []string
		staticInsiders bool
		flagName       string
		headerFeatures []string
		insidersMode   bool
		wantEnabled    bool
	}{
		{
			name:           "allowed issues_granular flag accepted from header",
			flagName:       github.FeatureFlagIssuesGranular,
			headerFeatures: []string{github.FeatureFlagIssuesGranular},
			wantEnabled:    true,
		},
		{
			name:           "allowed pull_requests_granular flag accepted from header",
			flagName:       github.FeatureFlagPullRequestsGranular,
			headerFeatures: []string{github.FeatureFlagPullRequestsGranular},
			wantEnabled:    true,
		},
		{
			name:           "MCP Apps form deferral opt-out accepted from header",
			flagName:       github.MCPAppsDisableFormDeferralFeatureFlag,
			headerFeatures: []string{github.MCPAppsDisableFormDeferralFeatureFlag},
			wantEnabled:    true,
		},
		{
			name:           "unknown flag in header is ignored",
			flagName:       "unknown_flag",
			headerFeatures: []string{"unknown_flag"},
			wantEnabled:    false,
		},
		{
			name:           "allowed flag not in header returns false",
			flagName:       github.FeatureFlagIssuesGranular,
			headerFeatures: nil,
			wantEnabled:    false,
		},
		{
			name:           "allowed flag with different flag in header returns false",
			flagName:       github.FeatureFlagIssuesGranular,
			headerFeatures: []string{github.FeatureFlagPullRequestsGranular},
			wantEnabled:    false,
		},
		{
			name:           "multiple allowed flags in header",
			flagName:       github.FeatureFlagIssuesGranular,
			headerFeatures: []string{github.FeatureFlagIssuesGranular, github.FeatureFlagPullRequestsGranular},
			wantEnabled:    true,
		},
		{
			name:           "empty header features",
			flagName:       github.FeatureFlagIssuesGranular,
			headerFeatures: []string{},
			wantEnabled:    false,
		},
		{
			name:         "insiders mode enables CSV output without header",
			flagName:     github.FeatureFlagCSVOutput,
			insidersMode: true,
			wantEnabled:  true,
		},
		{
			name:         "insiders mode does not disable MCP Apps form deferral",
			flagName:     github.MCPAppsDisableFormDeferralFeatureFlag,
			insidersMode: true,
			wantEnabled:  false,
		},
		{
			name:           "static feature is enabled without header",
			staticFeatures: []string{github.FeatureFlagCSVOutput},
			flagName:       github.FeatureFlagCSVOutput,
			wantEnabled:    true,
		},
		{
			name:           "static features combine with header features",
			staticFeatures: []string{github.FeatureFlagCSVOutput},
			flagName:       github.FeatureFlagIssuesGranular,
			headerFeatures: []string{github.FeatureFlagIssuesGranular},
			wantEnabled:    true,
		},
		{
			name:           "static insiders enables insiders flags without route context",
			staticInsiders: true,
			flagName:       github.FeatureFlagCSVOutput,
			wantEnabled:    true,
		},
		{
			name:         "insiders mode does not auto-enable ifc labels",
			flagName:     github.FeatureFlagIFCLabels,
			insidersMode: true,
			wantEnabled:  false,
		},
		{
			name:         "insiders mode does not enable granular flags",
			flagName:     github.FeatureFlagIssuesGranular,
			insidersMode: true,
			wantEnabled:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checker := createHTTPFeatureChecker(tt.staticFeatures, tt.staticInsiders)
			ctx := context.Background()
			if len(tt.headerFeatures) > 0 {
				ctx = ghcontext.WithHeaderFeatures(ctx, tt.headerFeatures)
			}
			if tt.insidersMode {
				ctx = ghcontext.WithInsidersMode(ctx, true)
			}

			enabled, err := checker(ctx, tt.flagName)
			require.NoError(t, err)
			assert.Equal(t, tt.wantEnabled, enabled)
		})
	}
}

func TestResolveListenAddress(t *testing.T) {
	tests := []struct {
		name string
		host string
		port int
		want string
	}{
		{
			name: "empty host falls back to :port",
			host: "",
			port: 8082,
			want: ":8082",
		},
		{
			name: "ipv4 host is joined with port",
			host: "127.0.0.1",
			port: 9090,
			want: "127.0.0.1:9090",
		},
		{
			name: "ipv6 host is bracketed and joined with port",
			host: "::1",
			port: 9090,
			want: "[::1]:9090",
		},
		{
			name: "hostname is joined with port",
			host: "localhost",
			port: 8082,
			want: "localhost:8082",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolveListenAddress(tt.host, tt.port)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestConfigureRequestState(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("missing key disables protected mutation tools", func(t *testing.T) {
		cfg := &ServerConfig{}
		sealer, err := configureRequestState(cfg, logger)
		require.NoError(t, err)
		assert.Nil(t, sealer)
		assert.True(t, cfg.disableDeleteRepository)
		assert.True(t, cfg.disableDeleteAutomation)
	})

	t.Run("valid key configures sealer", func(t *testing.T) {
		cfg := &ServerConfig{
			MRTRStateKey: base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")),
		}
		sealer, err := configureRequestState(cfg, logger)
		require.NoError(t, err)
		require.NotNil(t, sealer)
		assert.False(t, cfg.disableDeleteRepository)
		assert.False(t, cfg.disableDeleteAutomation)

		token, err := sealer.Seal(context.Background(), []byte("state"))
		require.NoError(t, err)
		opened, err := sealer.Open(token)
		require.NoError(t, err)
		assert.Equal(t, []byte("state"), opened)
	})

	t.Run("malformed key fails", func(t *testing.T) {
		cfg := &ServerConfig{MRTRStateKey: "invalid"}
		_, err := configureRequestState(cfg, logger)
		require.ErrorContains(t, err, "invalid "+MRTRStateKeyEnv)
	})
}

func TestHeaderAllowedFeatureFlagsMatchesAllowed(t *testing.T) {
	// Ensure HeaderAllowedFeatureFlags delegates to AllowedFeatureFlags
	allowed := github.HeaderAllowedFeatureFlags()
	assert.Equal(t, github.AllowedFeatureFlags, allowed,
		"HeaderAllowedFeatureFlags() should match AllowedFeatureFlags")
	assert.NotEmpty(t, allowed, "AllowedFeatureFlags should not be empty")
}
