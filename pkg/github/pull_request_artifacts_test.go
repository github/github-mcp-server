package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/github/github-mcp-server/v2/internal/toolsnaps"
	"github.com/github/github-mcp-server/v2/pkg/ifc"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pullRequestArtifactTestTools() []inventory.ServerTool {
	t := translations.NullTranslationHelper
	return []inventory.ServerTool{PullRequestArtifactRead(t), PullRequestArtifactWrite(t)}
}

func pullRequestArtifactTestTool(method string) inventory.ServerTool {
	if method == "list" || method == "get" {
		return PullRequestArtifactRead(translations.NullTranslationHelper)
	}
	return PullRequestArtifactWrite(translations.NullTranslationHelper)
}

func pullRequestArtifactTestClient(t *testing.T, handler http.HandlerFunc) *gogithub.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := gogithub.NewClient(
		gogithub.WithHTTPClient(server.Client()),
		gogithub.WithEnterpriseURLs(server.URL+"/api/v3/", server.URL+"/api/uploads/"),
	)
	require.NoError(t, err)
	return client
}

func pullRequestArtifactTestSession(t *testing.T, deps BaseDeps, protocol string, options ...*mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	inv, err := inventory.NewBuilder().SetTools(pullRequestArtifactTestTools()).
		WithFeatureChecker(featureCheckerFor(FeatureFlagPullRequestArtifacts)).Build()
	require.NoError(t, err)
	server := mcp.NewServer(&mcp.Implementation{Name: "pull-request-artifacts", Version: "v1"}, nil)
	server.AddReceivingMiddleware(InjectDepsMiddleware(deps))
	inv.RegisterTools(context.Background(), server, deps)
	if len(options) > 0 {
		serverTransport, clientTransport := mcp.NewInMemoryTransports()
		serverSession, err := server.Connect(context.Background(), serverTransport, nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = serverSession.Close() })
		client := mcp.NewClient(&mcp.Implementation{Name: "artifact-approval-test", Version: "v1"}, options[0])
		session, err := client.Connect(context.Background(), commentVisibilityProtocolTransport{clientTransport, protocol}, nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = session.Close() })
		require.Equal(t, protocol, session.InitializeResult().ProtocolVersion)
		return session
	}
	return connectCommentVisibilityClient(t, server, protocol)
}

func TestPullRequestArtifactTools(t *testing.T) {
	session := pullRequestArtifactTestSession(t, BaseDeps{}, inventory.ProtocolVersionMultiRoundTrip)
	list, err := session.ListTools(context.Background(), nil)
	require.NoError(t, err)
	require.Len(t, list.Tools, 2)
	for _, wireTool := range list.Tools {
		require.NoError(t, toolsnaps.Test(wireTool.Name+"_ff_"+FeatureFlagPullRequestArtifacts, wireTool))
		assert.NotNil(t, wireTool.OutputSchema)
	}
	for _, tool := range pullRequestArtifactTestTools() {
		assert.Equal(t, ToolsetMetadataPullRequests.ID, tool.Toolset.ID)
		assert.Equal(t, []inventory.FeatureFlag{FeatureFlagPullRequestArtifacts}, tool.FeatureRule.Features())
		readOnly := tool.Tool.Name == "pull_request_artifact_read"
		assert.Equal(t, readOnly, tool.IsReadOnly())
		assert.Equal(t, !readOnly, *tool.Tool.Annotations.DestructiveHint)
		schema := tool.Tool.InputSchema.(*jsonschema.Schema)
		required := []string{"owner", "repo", "pull_number", "method"}
		assert.ElementsMatch(t, required, schema.Required)
	}
	for _, tc := range []struct {
		name     string
		flags    []inventory.FeatureFlag
		toolsets []string
		readOnly bool
		count    int
	}{
		{name: "default"},
		{name: "explicit", flags: []inventory.FeatureFlag{FeatureFlagPullRequestArtifacts}, count: 2},
		{name: "read only", flags: []inventory.FeatureFlag{FeatureFlagPullRequestArtifacts}, readOnly: true, count: 1},
		{name: "read only default", readOnly: true},
		{name: "granular", flags: []inventory.FeatureFlag{FeatureFlagPullRequestArtifacts, inventory.FeatureFlag(FeatureFlagPullRequestsGranular)}, count: 2},
		{name: "pull request toolset", flags: []inventory.FeatureFlag{FeatureFlagPullRequestArtifacts}, toolsets: []string{"pull_requests"}, count: 2},
		{name: "other toolset", flags: []inventory.FeatureFlag{FeatureFlagPullRequestArtifacts}, toolsets: []string{"issues"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inv, err := inventory.NewBuilder().SetTools(AllTools(translations.NullTranslationHelper)).
				WithToolsets(tc.toolsets).WithReadOnly(tc.readOnly).
				WithFeatureChecker(featureCheckerFor(tc.flags...)).Build()
			require.NoError(t, err)
			count := 0
			for _, tool := range inv.AvailableTools(context.Background()) {
				if strings.HasPrefix(tool.Tool.Name, "pull_request_artifact_") {
					count++
					if tc.readOnly {
						assert.True(t, tool.IsReadOnly())
					}
				}
			}
			assert.Equal(t, tc.count, count)
		})
	}
	assert.False(t, ResolveFeatureFlags(nil, false)[FeatureFlagPullRequestArtifacts])
	assert.False(t, ResolveFeatureFlags(nil, true)[FeatureFlagPullRequestArtifacts])
	assert.True(t, ResolveFeatureFlags([]string{"pull_request_artifacts"}, false)[FeatureFlagPullRequestArtifacts])
	assert.NotContains(t, ResolveFeatureFlags([]string{"pull_request_artifacts_api"}, false), "pull_request_artifacts_api")
}

func TestPullRequestArtifactRequests(t *testing.T) {
	artifact := `{"id":42,"number":3,"type":"embedded_html","name":"report","body":"full body","commit_oid":null,"creator":{"login":"monalisa","id":1},"updated_by_actor":null,"created_at":null,"updated_at":null}`
	versions := `[{"version":2,"name":"report","body":"full body","commit_oid":null,"actor":{"login":"monalisa","id":1},"created_at":"2026-10-02T12:00:00Z"}]`
	commit := strings.Repeat("a", 40)
	for _, protocol := range []string{inventory.ProtocolVersionMultiRoundTrip, "2025-11-25"} {
		for _, tc := range []struct {
			name, method, verb, query, body string
			args                            map[string]any
			status                          int
			response                        string
			next                            bool
		}{
			{name: "publish create", method: "publish", verb: "PUT", args: map[string]any{"name": "report", "body": "new"}, body: `{"body":"new"}`, status: 201, response: artifact},
			{name: "publish update with commit and type", method: "publish", verb: "PUT", args: map[string]any{"name": "report", "type": "embedded_html", "body": "new", "commit_oid": commit}, body: `{"type":"embedded_html","body":"new","commit_oid":"` + commit + `"}`, status: 200, response: artifact},
			{name: "publish with lossless key", method: "publish", verb: "PUT", args: map[string]any{"name_key": "cmVwb3J0", "body": "new"}, body: `{"body":"new"}`, status: 200, response: artifact},
			{name: "get by number", method: "get", verb: "GET", args: map[string]any{"artifact_number": 3}, query: "page=1&per_page=30", status: 200, response: `{"artifact":` + artifact + `,"versions":` + versions + `,"has_next_page":false}`},
			{name: "get versions page", method: "get", verb: "GET", args: map[string]any{"artifact_number": 3, "page": 2, "perPage": 1}, query: "page=2&per_page=1", status: 200, response: `{"artifact":` + artifact + `,"versions":` + versions + `,"has_next_page":true}`},
			{name: "update by number", method: "update", verb: "PATCH", args: map[string]any{"artifact_number": 3, "body": "new", "commit_oid": commit}, body: `{"body":"new","commit_oid":"` + commit + `"}`, status: 200, response: artifact},
			{name: "update body only", method: "update", verb: "PATCH", args: map[string]any{"artifact_number": 3, "body": "new"}, body: `{"body":"new"}`, status: 200, response: artifact},
			{name: "update commit only", method: "update", verb: "PATCH", args: map[string]any{"artifact_number": 3, "commit_oid": commit}, body: `{"commit_oid":"` + commit + `"}`, status: 200, response: artifact},
			{name: "list default", method: "list", verb: "GET", query: "page=1&per_page=30", status: 200, response: "[" + artifact + "]"},
			{name: "list current", method: "list", verb: "GET", args: map[string]any{"commit_oid": "current"}, query: "commit_oid=current&page=1&per_page=30", status: 200, response: "[" + artifact + "]"},
			{name: "list all", method: "list", verb: "GET", args: map[string]any{"commit_oid": "all"}, query: "commit_oid=all&page=1&per_page=30", status: 200, response: "[" + artifact + "]"},
			{name: "list explicit commit and page", method: "list", verb: "GET", args: map[string]any{"commit_oid": commit, "page": 2, "perPage": 1}, query: "commit_oid=" + commit + "&page=2&per_page=1", status: 200, response: "[" + artifact + "]"},
			{name: "list empty", method: "list", verb: "GET", query: "page=1&per_page=30", status: 200, response: "[]"},
			{name: "short page with next link", method: "list", verb: "GET", query: "page=1&per_page=30", status: 200, response: "[" + artifact + "]", next: true},
			{name: "full page without next link", method: "list", verb: "GET", args: map[string]any{"perPage": 1}, query: "page=1&per_page=1", status: 200, response: "[" + artifact + "]"},
		} {
			t.Run(protocol+"/"+tc.name, func(t *testing.T) {
				calls := 0
				client := pullRequestArtifactTestClient(t, func(w http.ResponseWriter, r *http.Request) {
					calls++
					w.Header().Set("Content-Type", "application/json")
					if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/repos/") {
						assert.Equal(t, http.MethodGet, r.Method)
						assert.Equal(t, "/api/v3/repos/o/r", r.URL.Path)
						_, _ = w.Write([]byte(`{"id":42,"private":true}`))
						return
					}
					assert.Equal(t, tc.verb, r.Method)
					path := "/api/v3/repositories/42/pulls/12/artifacts"
					switch tc.method {
					case "get", "update":
						path += "/3"
					case "publish":
						path += "/report"
					}
					assert.Equal(t, path, r.URL.Path)
					assert.Equal(t, tc.query, r.URL.RawQuery)
					if tc.body != "" {
						var body json.RawMessage
						require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
						assert.JSONEq(t, tc.body, string(body))
					}
					if tc.next {
						w.Header().Set("Link", `<https://api.example/repositories/42/pulls/12/artifacts?page=2&per_page=30>; rel="next"`)
					}
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.response))
				})
				deps := BaseDeps{Client: client, featureChecker: featureCheckerFor(FeatureFlagIFCLabels)}
				session := pullRequestArtifactTestSession(t, deps, protocol)
				args := map[string]any{"owner": "o", "repo": "r", "pull_number": 12, "method": tc.method}
				maps.Copy(args, tc.args)
				tool := pullRequestArtifactTestTool(tc.method)
				result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool.Tool.Name, Arguments: args})
				require.NoError(t, err)
				require.False(t, result.IsError, mustMarshalJSON(t, result))
				assert.Equal(t, 2, calls, "one repo lookup and one artifact request, without pagination or IFC refetches")
				text := getTextResult(t, result).Text
				if protocol == inventory.ProtocolVersionMultiRoundTrip {
					assert.JSONEq(t, text, mustMarshalJSON(t, result.StructuredContent))
				} else {
					assert.Nil(t, result.StructuredContent)
				}
				assert.JSONEq(t, mustMarshalJSON(t, ifc.PrivateUntrusted()), mustMarshalJSON(t, result.Meta["ifc"]))
				switch tc.method {
				case "list":
					var output PullRequestArtifactReadOutput
					require.NoError(t, json.Unmarshal([]byte(text), &output))
					require.NotNil(t, output.List)
					require.NotNil(t, output.List.Artifacts)
					nextPage := 0
					if tc.next {
						nextPage = 2
					}
					assert.Equal(t, nextPage, output.List.NextPage)
					if tc.name == "list explicit commit and page" {
						assert.Equal(t, 2, output.List.Page)
						assert.Equal(t, 1, output.List.PerPage)
					}
				case "get":
					expected := strings.Replace(artifact, `"name":"report"`, `"name":"report","name_key":"cmVwb3J0"`, 1)
					page, nextPage := `"page":1,"perPage":30`, ""
					if tc.name == "get versions page" {
						page, nextPage = `"page":2,"perPage":1`, `,"next_page":3`
					}
					assert.JSONEq(t, `{"get":{"artifact":`+expected+`,"versions":`+versions+`,`+page+nextPage+`}}`, text)
				case "publish", "update":
					expected := strings.Replace(artifact, `"name":"report"`, `"name":"report","name_key":"cmVwb3J0"`, 1)
					assert.JSONEq(t, `{"artifact":`+expected+`}`, text)
				}
			})
		}
	}
}

func TestPullRequestArtifactNameSchema(t *testing.T) {
	tool := PullRequestArtifactWrite(translations.NullTranslationHelper)
	schema, err := tool.Tool.InputSchema.(*jsonschema.Schema).Resolve(nil)
	require.NoError(t, err)
	for _, tc := range []struct {
		name  string
		valid bool
	}{
		{"A", true},
		{"Plan v1.2_final-draft 3", true},
		{"\u00e9\u6570\u5b57\u0661", true},
		{"e\u0301", true},
		{"\u0661\u0662", true},
		{strings.Repeat("\u00e9", 231), true},
		{strings.Repeat("a", 232), false},
		{strings.Repeat("\u00e9", 232), false},
		{"123", false},
		{" Plan", false},
		{"Plan ", false},
		{"-Plan", false},
		{"Plan.", false},
		{"\u0301Plan", false},
		{"Plan \u0301draft", false},
		{"Plan/report", false},
		{"Plan: draft", false},
		{"Plan\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{"owner": "o", "repo": "r", "pull_number": 12, "method": "publish", "name": tc.name, "body": "content"}
			err := schema.Validate(args)
			if tc.valid {
				assert.NoError(t, err)
				return
			}
			assert.Error(t, err)
			for _, field := range []string{"name", "name_key"} {
				args := map[string]any{"owner": "o", "repo": "r", "pull_number": 12, "method": "publish", "body": "content"}
				args[field] = tc.name
				if field == "name_key" {
					args[field] = base64.RawURLEncoding.EncodeToString([]byte(tc.name))
				}
				result := callArtifactTool(t, tool, BaseDeps{}, args)
				assert.True(t, result.IsError, "%s", field)
				assert.Contains(t, getTextResult(t, result).Text, "name", "%s", field)
			}
		})
	}
}

func TestPullRequestArtifactPublishNameEscaping(t *testing.T) {
	name := "report \u00e9.1_draft-2"
	for _, field := range []string{"name", "name_key"} {
		t.Run(field, func(t *testing.T) {
			calls := 0
			client := pullRequestArtifactTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/repos/") {
					_, _ = w.Write([]byte(`{"id":42}`))
					return
				}
				assert.Equal(t, "/api/v3/repositories/42/pulls/12/artifacts/report%20%C3%A9.1_draft-2", r.URL.EscapedPath())
				assert.Empty(t, r.URL.RawQuery)
				var body map[string]any
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				assert.NotContains(t, body, "name")
				_, _ = fmt.Fprintf(w, `{"id":9007199254740993,"number":3,"name":%q,"body":"x"}`, name)
			})
			args := map[string]any{"owner": "o", "repo": "r", "pull_number": 12, "method": "publish", "body": "x"}
			args[field] = name
			if field == "name_key" {
				args[field] = base64.RawURLEncoding.EncodeToString([]byte(name))
			}
			deps := BaseDeps{Client: client}
			result := invokePullRequestArtifactWithApproval(context.Background(), t, deps, args)
			require.False(t, result.IsError, mustMarshalJSON(t, result))
			assert.Equal(t, 2, calls)
			assert.Contains(t, getTextResult(t, result).Text, `"id":9007199254740993`)
		})
	}
}

func TestPullRequestArtifactRepositoryEscaping(t *testing.T) {
	calls := 0
	client := pullRequestArtifactTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			assert.Equal(t, "/api/v3/repos/o%3Fquery/r%23fragment%252F", r.URL.EscapedPath())
			assert.Empty(t, r.URL.RawQuery)
			_, _ = w.Write([]byte(`{"id":42}`))
			return
		}
		assert.Equal(t, "/api/v3/repositories/42/pulls/12/artifacts", r.URL.Path)
		_, _ = w.Write([]byte(`[]`))
	})
	deps := BaseDeps{Client: client}
	tool := PullRequestArtifactRead(translations.NullTranslationHelper)
	request := createMCPRequest(map[string]any{"owner": "o?query", "repo": "r#fragment%2F", "pull_number": 12, "method": "list"})
	result, err := tool.Handler(deps)(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	require.False(t, result.IsError, mustMarshalJSON(t, result))
	assert.Equal(t, 2, calls)
}

func TestPullRequestArtifactInvalidInputs(t *testing.T) {
	for _, tc := range []struct {
		name, method string
		args         map[string]any
	}{
		{"missing body", "publish", nil},
		{"missing name", "publish", map[string]any{"name": "", "body": "x"}},
		{"empty publish body", "publish", map[string]any{"body": ""}},
		{"null body", "publish", map[string]any{"body": nil}},
		{"blank name", "publish", map[string]any{"name": " ", "body": "x"}},
		{"dot name", "publish", map[string]any{"name": ".", "body": "x"}},
		{"traversal name", "publish", map[string]any{"name": "..", "body": "x"}},
		{"slash name", "publish", map[string]any{"name": "../x", "body": "x"}},
		{"backslash name", "publish", map[string]any{"name": `a\b`, "body": "x"}},
		{"numeric name", "publish", map[string]any{"name": "123", "body": "x"}},
		{"long name", "publish", map[string]any{"name": strings.Repeat("\u00e9", 232), "body": "x"}},
		{"invalid name punctuation", "publish", map[string]any{"name": "report: draft", "body": "x"}},
		{"numeric key", "publish", map[string]any{"name": "", "name_key": base64.RawURLEncoding.EncodeToString([]byte("123")), "body": "x"}},
		{"long key", "publish", map[string]any{"name": "", "name_key": base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("\u00e9", 232))), "body": "x"}},
		{"delete body", "delete", map[string]any{"body": ""}},
		{"delete commit", "delete", map[string]any{"commit_oid": "abc"}},
		{"both name and key", "publish", map[string]any{"name_key": "cmVwb3J0", "body": ""}},
		{"invalid key", "publish", map[string]any{"name": "", "name_key": "%", "body": ""}},
		{"noncanonical key", "publish", map[string]any{"name": "", "name_key": "cmVwb3J0\n", "body": ""}},
		{"invalid UTF-8 key", "publish", map[string]any{"name": "", "name_key": "_w", "body": ""}},
		{"slash key", "publish", map[string]any{"name": "", "name_key": "YS9i", "body": ""}},
		{"traversal key", "publish", map[string]any{"name": "", "name_key": "Li4", "body": "x"}},
		{"publish number", "publish", map[string]any{"artifact_number": 3, "body": "x"}},
		{"invalid type", "publish", map[string]any{"type": "other", "body": "x"}},
		{"missing get number", "get", map[string]any{"artifact_number": 0}},
		{"get commit", "get", map[string]any{"commit_oid": "all"}},
		{"get negative page", "get", map[string]any{"page": -1}},
		{"get large size", "get", map[string]any{"perPage": 101}},
		{"list number", "list", map[string]any{"artifact_number": 3}},
		{"missing update number", "update", map[string]any{"artifact_number": 0, "body": "x"}},
		{"missing update body and commit", "update", nil},
		{"empty update body", "update", map[string]any{"body": ""}},
		{"update name", "update", map[string]any{"name": "report", "body": "x"}},
		{"update type", "update", map[string]any{"type": "generic", "body": "x"}},
		{"missing delete number", "delete", map[string]any{"artifact_number": 0}},
		{"delete name", "delete", map[string]any{"name": "report"}},
		{"delete key", "delete", map[string]any{"name_key": "cmVwb3J0"}},
		{"negative pull", "list", map[string]any{"pull_number": -1}},
		{"missing pull", "list", map[string]any{"pull_number": 0}},
		{"empty owner", "list", map[string]any{"owner": " "}},
		{"traversal repo", "list", map[string]any{"repo": ".."}},
		{"slash owner", "list", map[string]any{"owner": "a/b"}},
		{"negative page", "list", map[string]any{"page": -1}},
		{"negative size", "list", map[string]any{"perPage": -1}},
		{"large size", "list", map[string]any{"perPage": 101}},
		{"unknown read method", "list", map[string]any{"method": "other"}},
		{"unknown write method", "publish", map[string]any{"method": "create", "body": ""}},
		{"missing method", "list", map[string]any{"method": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := pullRequestArtifactTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.WriteHeader(http.StatusInternalServerError)
			})
			args := map[string]any{"owner": "o", "repo": "r", "pull_number": 12, "method": tc.method}
			switch tc.method {
			case "publish":
				args["name"] = "report"
			case "get", "update", "delete":
				args["artifact_number"] = 3
			}
			maps.Copy(args, tc.args)
			deps := BaseDeps{Client: client}
			tool := pullRequestArtifactTestTool(tc.method)
			session := pullRequestArtifactTestSession(t, deps, inventory.ProtocolVersionMultiRoundTrip)
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool.Tool.Name, Arguments: args})
			require.NoError(t, err)
			assert.True(t, result.IsError, mustMarshalJSON(t, result))
			request := createMCPRequest(args)
			direct, err := tool.Handler(deps)(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			assert.True(t, direct.IsError, mustMarshalJSON(t, direct))
			assert.Zero(t, calls)
		})
	}
}

func TestPullRequestArtifactLockdown(t *testing.T) {
	for _, method := range []string{"list", "get", "publish", "update", "delete"} {
		t.Run(method, func(t *testing.T) {
			deps := BaseDeps{Flags: FeatureFlags{LockdownMode: true}}
			tool := pullRequestArtifactTestTool(method)
			args := map[string]any{"owner": "o", "repo": "r", "pull_number": 12, "method": method}
			switch method {
			case "publish":
				args["name"] = "report"
			case "get", "update", "delete":
				args["artifact_number"] = 3
			}
			switch method {
			case "publish", "update":
				args["body"] = "x"
			}
			request := createMCPRequest(args)
			result, err := tool.Handler(deps)(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			require.True(t, result.IsError)
			assert.Contains(t, getTextResult(t, result).Text, "lockdown")
		})
	}
}

func TestPullRequestArtifactFailures(t *testing.T) {
	for _, method := range []string{"list", "get", "publish", "update", "delete"} {
		for _, status := range []int{400, 401, 403, 404, 409, 422, 429, 500, 503} {
			t.Run(method+"/"+http.StatusText(status), func(t *testing.T) {
				calls := 0
				client := pullRequestArtifactTestClient(t, func(w http.ResponseWriter, r *http.Request) {
					calls++
					w.Header().Set("Content-Type", "application/json")
					if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/repos/") {
						_, _ = w.Write([]byte(`{"id":42}`))
						return
					}
					if status == http.StatusTooManyRequests {
						w.Header().Set("Retry-After", "60")
					}
					w.WriteHeader(status)
					_, _ = w.Write([]byte(`{"message":"artifact access failed"}`))
				})
				deps := BaseDeps{Client: client}
				args := map[string]any{"owner": "o", "repo": "r", "pull_number": 12, "method": method}
				switch method {
				case "publish":
					args["name"] = "report"
				case "get", "update", "delete":
					args["artifact_number"] = 3
				}
				switch method {
				case "publish", "update":
					args["body"] = "x"
				}
				result := invokePullRequestArtifactWithApproval(context.Background(), t, deps, args)
				require.True(t, result.IsError)
				assert.Contains(t, getTextResult(t, result).Text, "artifact")
				if status == http.StatusTooManyRequests {
					assert.Contains(t, getTextResult(t, result).Text, "Retry after")
				}
				expectedCalls := 2
				if method == "delete" {
					expectedCalls++
				}
				assert.Equal(t, expectedCalls, calls, "errors must not cause retries or fallback requests")
			})
		}
	}
}

func TestPullRequestArtifactRepositoryFailures(t *testing.T) {
	for _, response := range []struct {
		status int
		body   string
	}{
		{404, `{"message":"Not Found"}`},
		{200, `{}`},
		{200, `null`},
	} {
		t.Run(response.body, func(t *testing.T) {
			calls := 0
			client := pullRequestArtifactTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				assert.Equal(t, "/api/v3/repos/o/r", r.URL.Path)
				w.WriteHeader(response.status)
				_, _ = w.Write([]byte(response.body))
			})
			deps := BaseDeps{Client: client}
			tool := PullRequestArtifactRead(translations.NullTranslationHelper)
			request := createMCPRequest(map[string]any{"owner": "o", "repo": "r", "pull_number": 12, "method": "list"})
			result, err := tool.Handler(deps)(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			require.True(t, result.IsError)
			assert.Equal(t, 1, calls, "lookup failure must prevent artifact access")
		})
	}
}

func TestPullRequestArtifactRepositoryGate(t *testing.T) {
	for _, method := range []string{"list", "get", "publish", "update", "delete"} {
		t.Run(method, func(t *testing.T) {
			calls := 0
			client := pullRequestArtifactTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				switch r.URL.Path {
				case "/api/v3/repos/o/enabled":
					_, _ = w.Write([]byte(`{"id":42}`))
				case "/api/v3/repos/o/disabled":
					_, _ = w.Write([]byte(`{"id":43}`))
				default:
					if strings.HasPrefix(r.URL.Path, "/api/v3/repositories/43/") {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message":"Not Found"}`))
						return
					}
					require.True(t, strings.HasPrefix(r.URL.Path, "/api/v3/repositories/42/"))
					artifact := `{"id":1,"number":1,"name":"report","body":"x"}`
					switch method {
					case "list":
						_, _ = w.Write([]byte("[" + artifact + "]"))
					case "get":
						_, _ = w.Write([]byte(`{"artifact":` + artifact + `,"versions":[],"has_next_page":false}`))
					case "publish", "update":
						_, _ = w.Write([]byte(artifact))
					case "delete":
						w.WriteHeader(http.StatusNoContent)
					}
				}
			})
			deps := BaseDeps{Client: client}
			ctx := inventory.WithFeatureState(ContextWithDeps(context.Background(), deps), featureCheckerFor(FeatureFlagPullRequestArtifacts))
			for _, repo := range []string{"enabled", "disabled", "enabled"} {
				args := map[string]any{"owner": "o", "repo": repo, "pull_number": 12, "method": method}
				switch method {
				case "publish":
					args["name"] = "report"
				case "get", "update", "delete":
					args["artifact_number"] = 1
				}
				switch method {
				case "publish", "update":
					args["body"] = "x"
				}
				result := invokePullRequestArtifactWithApproval(ctx, t, deps, args)
				assert.Equal(t, repo == "disabled", result.IsError, mustMarshalJSON(t, result))
			}
			expectedCalls := 6
			if method == "delete" {
				expectedCalls = 9
			}
			assert.Equal(t, expectedCalls, calls)
		})
	}
}

func TestPullRequestArtifactResponseValidation(t *testing.T) {
	for _, tc := range []struct {
		name, method, response string
		status                 int
	}{
		{"null list", "list", "null", 200},
		{"missing ID", "list", `[{"number":1,"name":"report","body":""}]`, 200},
		{"invalid ID", "list", `[{"id":"a","number":1,"name":"report","body":""}]`, 200},
		{"missing number", "publish", `{"id":1,"name":"report","body":""}`, 200},
		{"mismatched name", "publish", `{"id":1,"number":1,"name":"other","body":""}`, 200},
		{"bare get artifact", "get", `{"id":1,"number":3,"name":"report","body":""}`, 200},
		{"mismatched get number", "get", `{"artifact":{"id":1,"number":1,"name":"report","body":""},"versions":[],"has_next_page":false}`, 200},
		{"missing get versions", "get", `{"artifact":{"id":1,"number":3,"name":"report","body":""},"has_next_page":false}`, 200},
		{"missing version number", "get", `{"artifact":{"id":1,"number":3,"name":"report","body":""},"versions":[{"name":"report","body":""}],"has_next_page":false}`, 200},
		{"mismatched update number", "update", `{"id":1,"number":1,"name":"report","body":""}`, 200},
		{"unexpected success", "publish", `{}`, 202},
		{"unexpected delete", "delete", `{}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := pullRequestArtifactTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/repos/") {
					_, _ = w.Write([]byte(`{"id":42}`))
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.response))
			})
			deps := BaseDeps{Client: client}
			args := map[string]any{"owner": "o", "repo": "r", "pull_number": 12, "method": tc.method}
			switch tc.method {
			case "publish":
				args["name"] = "report"
			case "get", "update", "delete":
				args["artifact_number"] = 3
			}
			switch tc.method {
			case "publish", "update":
				args["body"] = "x"
			}
			result := invokePullRequestArtifactWithApproval(context.Background(), t, deps, args)
			require.True(t, result.IsError)
			expectedCalls := 2
			if tc.method == "delete" {
				expectedCalls++
			}
			assert.Equal(t, expectedCalls, calls)
		})
	}
}

func TestPullRequestArtifactSanitization(t *testing.T) {
	calls := 0
	client := pullRequestArtifactTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			_, _ = w.Write([]byte(`{"id":42,"private":false}`))
			return
		}
		_, _ = w.Write([]byte(`[{"id":123,"number":1,"name":"<b>report</b>","body":"<p>sa\u200bfe</p>","commit_oid":"abc123","creator":{"login":"<b>octocat</b>","id":7},"updated_by_actor":{"login":"<i>hubot</i>","id":8},"created_at":"2026-11-13T00:00:00Z","updated_at":"2026-11-13T00:00:00Z"}]`))
	})
	deps := BaseDeps{Client: client, featureChecker: featureCheckerFor(FeatureFlagIFCLabels)}
	session := pullRequestArtifactTestSession(t, deps, inventory.ProtocolVersionMultiRoundTrip)
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "pull_request_artifact_read", Arguments: map[string]any{"owner": "o", "repo": "r", "pull_number": 12, "method": "list"},
	})
	require.NoError(t, err)
	require.False(t, result.IsError, mustMarshalJSON(t, result))
	var output PullRequestArtifactReadOutput
	require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &output))
	require.Len(t, output.List.Artifacts, 1)
	artifact := output.List.Artifacts[0]
	assert.Equal(t, "report", artifact.Name)
	assert.Equal(t, "<p>safe</p>", artifact.Body)
	require.NotNil(t, artifact.Creator)
	assert.Equal(t, "octocat", artifact.Creator.Login)
	assert.Equal(t, int64(7), artifact.Creator.ID)
	require.NotNil(t, artifact.UpdatedByActor)
	assert.Equal(t, "hubot", artifact.UpdatedByActor.Login)
	assert.Equal(t, "abc123", *artifact.CommitOID)
	assert.Equal(t, "2026-11-13T00:00:00Z", *artifact.CreatedAt)
	assert.Equal(t, "2026-11-13T00:00:00Z", *artifact.UpdatedAt)
	assert.JSONEq(t, mustMarshalJSON(t, ifc.PublicUntrusted()), mustMarshalJSON(t, result.Meta["ifc"]))
	assert.Equal(t, 2, calls)
}

func TestPullRequestArtifactIFCLabels(t *testing.T) {
	for _, method := range []string{"list", "get", "publish", "update"} {
		for _, visibility := range []struct {
			name, repository string
			label            ifc.SecurityLabel
		}{
			{"public", `{"id":42,"private":false}`, ifc.PublicUntrusted()},
			{"private", `{"id":42,"private":true}`, ifc.PrivateUntrusted()},
			{"unknown visibility", `{"id":42}`, ifc.PrivateUntrusted()},
		} {
			for _, enabled := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/enabled=%t", method, visibility.name, enabled), func(t *testing.T) {
					calls := 0
					client := pullRequestArtifactTestClient(t, func(w http.ResponseWriter, r *http.Request) {
						calls++
						w.Header().Set("Content-Type", "application/json")
						if r.URL.Path == "/api/v3/repos/o/r" {
							_, _ = w.Write([]byte(visibility.repository))
							return
						}
						artifact := `{"id":1,"number":1,"name":"report","body":"artifact content"}`
						switch method {
						case "list":
							artifact = "[" + artifact + "]"
						case "get":
							artifact = `{"artifact":` + artifact + `,"versions":[],"has_next_page":false}`
						}
						_, _ = w.Write([]byte(artifact))
					})
					deps := BaseDeps{Client: client}
					if enabled {
						deps.featureChecker = featureCheckerFor(FeatureFlagIFCLabels)
					}
					session := pullRequestArtifactTestSession(t, deps, inventory.ProtocolVersionMultiRoundTrip)
					args := map[string]any{"owner": "o", "repo": "r", "pull_number": 12, "method": method}
					switch method {
					case "publish":
						args["name"], args["body"] = "report", "artifact content"
					case "get":
						args["artifact_number"] = 1
					case "update":
						args["artifact_number"], args["body"] = 1, "artifact content"
					}
					result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
						Name: pullRequestArtifactTestTool(method).Tool.Name, Arguments: args,
					})
					require.NoError(t, err)
					require.False(t, result.IsError, mustMarshalJSON(t, result))
					if enabled {
						assert.JSONEq(t, mustMarshalJSON(t, visibility.label), mustMarshalJSON(t, result.Meta["ifc"]))
					} else {
						assert.NotContains(t, result.Meta, "ifc")
					}
					assert.Contains(t, getTextResult(t, result).Text, "artifact content")
					assert.Equal(t, 2, calls, "IFC labels reuse the existing repository lookup")
				})
			}
		}
	}
}
