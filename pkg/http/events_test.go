package http

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/github"
	"github.com/github/github-mcp-server/v2/pkg/http/headers"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/observability"
	"github.com/github/github-mcp-server/v2/pkg/observability/metrics"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/go-chi/chi/v5"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const oldProtocolVersion = "2025-11-25"

type eventsRouterOptions struct {
	eventsEnabled bool
	toolsets      []string
	// tools are configured in addition to the toolsets.
	tools    []string
	lockdown bool
	// factory, when set, builds the MCP server in place of the default.
	factory GitHubMCPServerFactoryFunc
}

// newEventsRouter serves the real handler and routing, backed by a GitHub API
// that knows one finished workflow run.
func newEventsRouter(t *testing.T, opts eventsRouterOptions) http.Handler {
	t.Helper()

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/repos/fixture/widgets/actions/runs/1234" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1234, "run_attempt": 1, "status": "completed", "conclusion": "success"})
	}))
	t.Cleanup(api.Close)
	client, err := gogithub.NewClient(gogithub.WithHTTPClient(api.Client()), gogithub.WithEnterpriseURLs(api.URL, api.URL))
	require.NoError(t, err)

	checker := func(_ context.Context, flag string) (bool, error) {
		return opts.eventsEnabled && flag == github.FeatureFlagEvents, nil
	}
	exporters, err := observability.NewExporters(slog.New(slog.DiscardHandler), metrics.NewNoopMetrics())
	require.NoError(t, err)
	deps := github.NewBaseDeps(client, nil, nil, nil, translations.NullTranslationHelper, github.FeatureFlags{LockdownMode: opts.lockdown}, 0, checker, exporters)

	apiHost, err := utils.NewAPIHost("https://api.github.com")
	require.NoError(t, err)
	options := []HandlerOption{
		WithInventoryFactory(func(_ *http.Request) (*inventory.Inventory, error) {
			return github.NewInventory(translations.NullTranslationHelper).WithToolsets(opts.toolsets).WithTools(opts.tools).WithFeatureChecker(checker).Build()
		}),
		WithScopeFetcher(allScopesFetcher{}),
	}
	if opts.factory != nil {
		options = append(options, WithGitHubMCPServerFactory(opts.factory))
	}
	handler := NewHTTPMcpHandler(
		context.Background(),
		&ServerConfig{Version: "test"},
		deps,
		translations.NullTranslationHelper,
		slog.Default(),
		apiHost,
		options...,
	)
	router := chi.NewRouter()
	handler.RegisterMiddleware(router)
	handler.RegisterRoutes(router)
	return router
}

type rpcResponse struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *jsonrpc.Error  `json:"error"`
}

// rpc sends one JSON-RPC request the way a client of the given protocol
// version does, with the routing headers it is told to send.
func rpc(t *testing.T, router http.Handler, version, method string, params map[string]any, extraHeaders map[string]string) (int, rpcResponse) {
	t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	params["_meta"] = map[string]any{
		mcp.MetaKeyProtocolVersion:    version,
		mcp.MetaKeyClientCapabilities: map[string]any{},
		mcp.MetaKeyClientInfo:         map[string]any{"name": "test", "version": "v0.0.1"},
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 42, "method": method, "params": params})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body)))
	req.Header.Set(headers.ContentTypeHeader, headers.ContentTypeJSON)
	req.Header.Set(headers.AcceptHeader, strings.Join([]string{headers.ContentTypeJSON, headers.ContentTypeEventStream}, ", "))
	req.Header.Set(headers.MCPProtocolVersionHeader, version)
	req.Header.Set(headers.MCPMethodHeader, method)
	req.Header.Set(headers.AuthorizationHeader, strings.Join([]string{"ghs", "test-token"}, "_"))
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)

	payload := recorder.Body.String()
	for line := range strings.SplitSeq(payload, "\n") {
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			payload = data
			break
		}
	}
	var out rpcResponse
	require.NoError(t, json.Unmarshal([]byte(payload), &out), "status %d, body: %s", recorder.Code, recorder.Body.String())
	return recorder.Code, out
}

func pollRunParams() map[string]any {
	return map[string]any{
		"name":      github.EventWorkflowRunCompleted,
		"arguments": map[string]any{"owner": "fixture", "repo": "widgets", "run_id": 1234},
	}
}

// runPollHeaders are the routing headers a client sends with pollRunParams,
// naming the event as name.
func runPollHeaders(name string) map[string]string {
	return map[string]string{headers.MCPNameHeader: name, "Mcp-Param-owner": "fixture", "Mcp-Param-repo": "widgets"}
}

func TestEventsPollRequiresMatchingMcpNameOverHTTP(t *testing.T) {
	router := newEventsRouter(t, eventsRouterOptions{eventsEnabled: true, toolsets: []string{"actions", "issues"}})
	wrapped := "=?base64?" + base64.StdEncoding.EncodeToString([]byte(github.EventWorkflowRunCompleted)) + "?="

	t.Run("a modern poll with the matching name is served", func(t *testing.T) {
		status, res := rpc(t, router, events.ProtocolVersion, events.MethodPoll, pollRunParams(), runPollHeaders(github.EventWorkflowRunCompleted))
		require.Equal(t, http.StatusOK, status)
		require.Nil(t, res.Error)
		var body events.PollResultBody
		require.NoError(t, json.Unmarshal(res.Result, &body))
		assert.Equal(t, "complete", body.ResultType)
		assert.NotEmpty(t, body.Cursor)
	})

	t.Run("a wrapped name is unwrapped", func(t *testing.T) {
		status, res := rpc(t, router, events.ProtocolVersion, events.MethodPoll, pollRunParams(), runPollHeaders(wrapped))
		require.Equal(t, http.StatusOK, status)
		assert.Nil(t, res.Error)
	})

	for name, header := range map[string]map[string]string{
		"a missing name":    nil,
		"a mismatched name": {headers.MCPNameHeader: github.EventIssueLifecycleChange},
		"an empty name":     {headers.MCPNameHeader: ""},
	} {
		t.Run(name+" is a header mismatch", func(t *testing.T) {
			status, res := rpc(t, router, events.ProtocolVersion, events.MethodPoll, pollRunParams(), header)
			assert.Equal(t, http.StatusBadRequest, status)
			require.NotNil(t, res.Error)
			assert.Equal(t, int64(events.CodeHeaderMismatch), res.Error.Code)
			assert.JSONEq(t, "42", string(res.ID), "the response answers the request")
		})
	}

	t.Run("an argument that is not mirrored is a header mismatch", func(t *testing.T) {
		status, res := rpc(t, router, events.ProtocolVersion, events.MethodPoll, pollRunParams(), map[string]string{
			headers.MCPNameHeader: github.EventWorkflowRunCompleted, "Mcp-Param-owner": "fixture",
		})
		assert.Equal(t, http.StatusBadRequest, status)
		require.NotNil(t, res.Error)
		assert.Equal(t, int64(events.CodeHeaderMismatch), res.Error.Code)
	})

	t.Run("a mirrored argument that differs from the body is a header mismatch", func(t *testing.T) {
		status, res := rpc(t, router, events.ProtocolVersion, events.MethodPoll, pollRunParams(), map[string]string{
			headers.MCPNameHeader: github.EventWorkflowRunCompleted, "Mcp-Param-owner": "fixture", "Mcp-Param-repo": "elsewhere",
		})
		assert.Equal(t, http.StatusBadRequest, status)
		require.NotNil(t, res.Error)
		assert.Equal(t, int64(events.CodeHeaderMismatch), res.Error.Code)
	})

	t.Run("other methods are unaffected", func(t *testing.T) {
		status, res := rpc(t, router, events.ProtocolVersion, events.MethodList, nil, nil)
		require.Equal(t, http.StatusOK, status)
		var list events.ListResult
		require.NoError(t, json.Unmarshal(res.Result, &list))
		var names []string
		for _, descriptor := range list.Events {
			names = append(names, descriptor.Name)
		}
		assert.Subset(t, names, []string{github.EventWorkflowRunCompleted, github.EventIssueLifecycleChange})

		status, res = rpc(t, router, events.ProtocolVersion, "tools/list", nil, nil)
		require.Equal(t, http.StatusOK, status)
		assert.Nil(t, res.Error)

		status, res = rpc(t, router, events.ProtocolVersion, "server/discover", nil, nil)
		require.Equal(t, http.StatusOK, status)
		var discovered struct {
			Capabilities mcp.ServerCapabilities `json:"capabilities"`
		}
		require.NoError(t, json.Unmarshal(res.Result, &discovered))
		assert.Contains(t, discovered.Capabilities.Extensions, events.ExtensionID)
	})
}

func TestEventsAreNotServedOrAdvertisedOnOlderProtocols(t *testing.T) {
	router := newEventsRouter(t, eventsRouterOptions{eventsEnabled: true, toolsets: []string{"actions"}})

	for _, method := range []string{events.MethodList, events.MethodPoll} {
		status, res := rpc(t, router, oldProtocolVersion, method, pollRunParams(), nil)
		assert.Equal(t, http.StatusOK, status, method+" is an unknown method, not a malformed request")
		require.NotNil(t, res.Error, method)
		assert.Equal(t, int64(jsonrpc.CodeMethodNotFound), res.Error.Code, method)
	}

	initialize := map[string]any{"protocolVersion": oldProtocolVersion, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"}}
	status, res := rpc(t, router, oldProtocolVersion, "initialize", initialize, nil)
	require.Equal(t, http.StatusOK, status)
	require.Nil(t, res.Error)
	var result mcp.InitializeResult
	require.NoError(t, json.Unmarshal(res.Result, &result))
	assert.Equal(t, oldProtocolVersion, result.ProtocolVersion)
	assert.NotNil(t, result.Capabilities.Tools, "other capabilities are preserved")
	assert.NotContains(t, result.Capabilities.Extensions, events.ExtensionID)
}

func TestEventsRoutingIsLeftAloneWhereTheyAreNotServed(t *testing.T) {
	tests := []struct {
		name string
		opts eventsRouterOptions
	}{
		{name: "feature off", opts: eventsRouterOptions{toolsets: []string{"actions", "issues"}}},
		{name: "no tools", opts: eventsRouterOptions{eventsEnabled: true, toolsets: []string{}}},
		{
			// Events gated by issue_read are withheld in lockdown, as its reads
			// are restricted there.
			name: "issue events withheld in lockdown",
			opts: eventsRouterOptions{eventsEnabled: true, toolsets: []string{}, tools: []string{"issue_read"}, lockdown: true},
		},
		{
			name: "a server factory that serves no events",
			opts: eventsRouterOptions{eventsEnabled: true, toolsets: []string{"actions", "issues"}, factory: func(r *http.Request, deps github.ToolDependencies, inv *inventory.Inventory, cfg *github.MCPServerConfig) (*mcp.Server, error) {
				cfg.EventBackends = github.EventBackends{}
				return DefaultGitHubMCPServerFactory(r, deps, inv, cfg)
			}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			router := newEventsRouter(t, tc.opts)
			status, res := rpc(t, router, events.ProtocolVersion, events.MethodPoll, pollRunParams(), nil)
			assert.NotEqual(t, http.StatusBadRequest, status, "the SDK answers an unknown method; there is no routing header to enforce")
			require.NotNil(t, res.Error)
			assert.Equal(t, int64(jsonrpc.CodeMethodNotFound), res.Error.Code)
		})
	}
}
