package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pinnedProjectLifecycleDefinition is the wire definition of
// projects_v2.lifecycle.changed that every deployment serves. Changing it
// breaks clients that subscribe with one and poll another.
const pinnedProjectLifecycleDefinition = `{
	"name": "projects_v2.lifecycle.changed",
	"description": "Project, item and field changes for one readable user or organization project. Field changes identify the field, not its values.",
	"inputSchema": {
		"type": "object", "additionalProperties": false, "required": ["owner", "project_number"],
		"properties": {
			"owner": {"type": "string", "minLength": 1, "x-mcp-header": "owner"},
			"project_number": {"type": "integer", "minimum": 1, "maximum": 2147483647}
		}
	},
	"payloadSchema": {
		"type": "object", "additionalProperties": false, "required": ["project_id", "action"],
		"properties": {
			"project_id": {"type": "integer", "minimum": 1},
			"action": {"enum": ["created", "edited", "closed", "reopened", "removed", "restored", "item_added", "item_updated", "item_removed", "field_set", "field_changed", "field_cleared"]},
			"item_id": {"type": "integer", "minimum": 1},
			"field_id": {"type": "integer", "minimum": 1},
			"is_status": {"type": "boolean"}
		}
	}
}`

func TestProjectsV2LifecycleContractIsPinned(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(ProjectsV2LifecycleChangedContract.Definition)
	require.NoError(t, err)
	assert.JSONEq(t, pinnedProjectLifecycleDefinition, string(raw), "the event is defined once, for every deployment")
}

func TestProjectsV2EventsAcceptTheSameSubscriptions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		args  string
		valid bool
	}{
		{"project", `{"owner":"octo","project_number":3}`, true},
		{"largest number", `{"owner":"octo","project_number":2147483647}`, true},
		{"no owner", `{"project_number":3}`, false},
		{"empty owner", `{"owner":"","project_number":3}`, false},
		{"owner with a path delimiter", `{"owner":"octo/x","project_number":3}`, false},
		{"no number", `{"owner":"octo"}`, false},
		{"number zero", `{"owner":"octo","project_number":0}`, false},
		{"number beyond the API's integer", `{"owner":"octo","project_number":2147483648}`, false},
		{"number as a string", `{"owner":"octo","project_number":"3"}`, false},
		{"fractional number", `{"owner":"octo","project_number":1.5}`, false},
		{"unknown argument", `{"owner":"octo","project_number":3,"title":"x"}`, false},
		{"no arguments", ``, false},
	}
	for _, contract := range []*events.Contract{ProjectsV2LifecycleChangedContract, ProjectsV2ItemChangedContract, ProjectsV2StatusUpdateChangedContract} {
		for _, tc := range tests {
			t.Run(contract.Definition.Name+"/"+tc.name, func(t *testing.T) {
				_, err := contract.Subscribe(json.RawMessage(tc.args))
				if tc.valid {
					require.NoError(t, err)
					return
				}
				require.Error(t, err)
				code, _ := rpcCode(t, err)
				assert.Equal(t, int64(jsonrpc.CodeInvalidParams), code)
			})
		}

		a, err := contract.Subscribe(json.RawMessage(`{"owner":"Octo","project_number":3}`))
		require.NoError(t, err)
		b, err := contract.Subscribe(json.RawMessage(`{"project_number":3,"owner":"octo"}`))
		require.NoError(t, err)
		assert.Equal(t, a.Key, b.Key, "a login's case and the order of arguments do not change the subscription")
	}
}

func TestProjectsV2EventsAreRoutedByTheOwnerHeader(t *testing.T) {
	t.Parallel()
	for _, contract := range []*events.Contract{ProjectsV2LifecycleChangedContract, ProjectsV2ItemChangedContract, ProjectsV2StatusUpdateChangedContract} {
		raw, err := json.Marshal(contract.Definition.InputSchema)
		require.NoError(t, err)
		assert.Contains(t, string(raw), `"x-mcp-header":"owner"`, contract.Definition.Name)
	}
}

// fakeGraphQL serves recorded-shape GraphQL responses and keeps the requests.
type fakeGraphQL struct {
	t        *testing.T
	mu       sync.Mutex
	requests []graphqlRequest
	handle   func(graphqlRequest) (int, string)
}

type graphqlRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

func newFakeGraphQL(t *testing.T, handle func(graphqlRequest) (int, string)) (*githubv4.Client, *fakeGraphQL) {
	t.Helper()
	f := &fakeGraphQL{t: t, handle: handle}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		var req graphqlRequest
		require.NoError(t, json.Unmarshal(body, &req))
		f.mu.Lock()
		f.requests = append(f.requests, req)
		f.mu.Unlock()
		status, response := handle(req)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(server.Close)
	return githubv4.NewEnterpriseClient(server.URL, server.Client()), f
}

func (f *fakeGraphQL) all() []graphqlRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]graphqlRequest(nil), f.requests...)
}

const (
	projectProbeResponse = `{"data":{"repositoryOwner":{"projectV2":{
		"id":"PVT_kwHOAElqXs4Bw4mG","fullDatabaseId":"29591942",
		"createdAt":"2026-05-01T12:00:00Z","updatedAt":"2026-05-01T12:05:00Z",
		"closed":false,"closedAt":null,"title":"Roadmap","shortDescription":null,"public":false,"template":false,
		"items":{"totalCount":2},
		"statusUpdates":{"totalCount":2,"nodes":[
			{"id":"PVTSU_lAHOAElqXs4Bw4mGzgAF-d0","status":"ON_TRACK","createdAt":"2026-05-01T12:04:00Z","updatedAt":"2026-05-01T12:04:30Z"},
			{"id":"PVTSU_lAHOAElqXs4Bw4mGzgAF-d1","status":"AT_RISK","createdAt":"2026-05-01T12:03:00Z","updatedAt":"2026-05-01T12:03:00Z"}
		]}}}}}`

	projectNotFoundResponse = `{"data":{"repositoryOwner":{"projectV2":null}},"errors":[{"type":"NOT_FOUND","path":["repositoryOwner","projectV2"],"locations":[{"line":1,"column":80}],"message":"Could not resolve to a ProjectV2 with the number 9."}]}`
)

func TestProjectsV2ReaderReadsTheProject(t *testing.T) {
	t.Parallel()
	client, api := newFakeGraphQL(t, func(graphqlRequest) (int, string) { return http.StatusOK, projectProbeResponse })

	probe, err := gqlProjectsReader{client: client}.probe(context.Background(), "octo", 3)
	require.NoError(t, err)
	require.NotNil(t, probe)
	assert.Equal(t, "PVT_kwHOAElqXs4Bw4mG", probe.NodeID)
	assert.Equal(t, uint64(29591942), probe.ID, "the project ID is the database ID the projects tools use")
	assert.Equal(t, time.Date(2026, 5, 1, 12, 5, 0, 0, time.UTC), probe.UpdatedAt)
	assert.False(t, probe.Closed)
	assert.True(t, probe.ClosedAt.IsZero(), "a project that is not closed has no closing time")
	assert.Empty(t, probe.ShortDescription, "a project without a description reads as empty")
	assert.Equal(t, 2, probe.ItemCount)
	assert.Equal(t, 2, probe.StatusUpdateCount)
	require.Len(t, probe.StatusUpdates, 2)
	assert.Equal(t, "PVTSU_lAHOAElqXs4Bw4mGzgAF-d0", probe.StatusUpdates[0].NodeID)
	assert.Equal(t, "ON_TRACK", probe.StatusUpdates[0].Status)
	assert.Equal(t, time.Date(2026, 5, 1, 12, 4, 30, 0, time.UTC), probe.StatusUpdates[0].UpdatedAt)

	requests := api.all()
	require.Len(t, requests, 1, "a project is probed in one request")
	assert.Equal(t, map[string]any{"owner": "octo", "number": float64(3)}, requests[0].Variables)
}

func TestProjectsV2ReaderReportsWhatIsMissing(t *testing.T) {
	t.Parallel()

	t.Run("a project that cannot be found or read", func(t *testing.T) {
		client, _ := newFakeGraphQL(t, func(graphqlRequest) (int, string) { return http.StatusOK, projectNotFoundResponse })
		probe, err := gqlProjectsReader{client: client}.probe(context.Background(), "octo", 9)
		require.NoError(t, err)
		assert.Nil(t, probe, "it is told apart from a failure, and an unreadable project looks like a missing one")
	})

	t.Run("an owner that does not exist", func(t *testing.T) {
		client, _ := newFakeGraphQL(t, func(graphqlRequest) (int, string) {
			return http.StatusOK, `{"data":{"repositoryOwner":null}}`
		})
		_, err := gqlProjectsReader{client: client}.probe(context.Background(), "nobody", 1)
		assert.ErrorIs(t, err, errProjectsOwnerNotFound)
	})
}

func TestProjectsV2ReaderFailuresAreClassified(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		body   string
		code   int64
	}{
		{"bad credentials", http.StatusUnauthorized, `{"message":"Bad credentials"}`, events.CodeForbidden},
		{"forbidden", http.StatusForbidden, `{"message":"Forbidden"}`, events.CodeForbidden},
		{"missing scope", http.StatusOK, `{"errors":[{"type":"INSUFFICIENT_SCOPES","message":"Your token has not been granted the required scopes to execute this query."}]}`, events.CodeForbidden},
		{"rate limit", http.StatusOK, `{"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded for user ID 1."}]}`, events.CodeResourceExhausted},
		{"not found", http.StatusOK, projectNotFoundResponse, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := newFakeGraphQL(t, func(graphqlRequest) (int, string) { return tc.status, tc.body })
			// A project that is not found is the reader's null answer, not a failure.
			if tc.code == 0 {
				probe, err := gqlProjectsReader{client: client}.probe(context.Background(), "octo", 9)
				require.NoError(t, err)
				assert.Nil(t, probe)
				return
			}
			_, err := gqlProjectsReader{client: client}.probe(context.Background(), "octo", 3)
			require.Error(t, err)
			code, _ := rpcCode(t, projectsAPIError("reading project", err))
			assert.Equal(t, tc.code, code)
		})
	}
}

func TestProjectsV2ReaderWalksItemsPageByPage(t *testing.T) {
	t.Parallel()
	client, api := newFakeGraphQL(t, func(r graphqlRequest) (int, string) {
		switch r.Variables["after"] {
		case nil:
			return http.StatusOK, `{"data":{"repositoryOwner":{"projectV2":{"readme":"# Plan","items":{
				"pageInfo":{"hasNextPage":true,"endCursor":"Y3Vyc29yOjI="},
				"nodes":[
					{"id":"PVTI_1","fullDatabaseId":"101","type":"DRAFT_ISSUE","createdAt":"2026-05-01T12:00:00Z","updatedAt":"2026-05-01T12:01:00Z"},
					{"id":"PVTI_bad","fullDatabaseId":"not-a-number","type":"ISSUE","createdAt":"2026-05-01T12:00:00Z","updatedAt":"2026-05-01T12:01:00Z"}
				]}}}}}`
		case "Y3Vyc29yOjI=":
			return http.StatusOK, `{"data":{"repositoryOwner":{"projectV2":{"items":{
				"pageInfo":{"hasNextPage":false,"endCursor":null},
				"nodes":[{"id":"PVTI_2","fullDatabaseId":"102","type":"ISSUE","createdAt":"2026-05-01T12:00:00Z","updatedAt":"2026-05-01T12:02:00Z"}]}}}}}`
		}
		return http.StatusBadRequest, `{}`
	})
	reader := gqlProjectsReader{client: client}

	first, err := reader.walk(context.Background(), "octo", 3, "")
	require.NoError(t, err)
	assert.Equal(t, "# Plan", first.Readme)
	assert.Equal(t, "Y3Vyc29yOjI=", first.Next)
	require.Len(t, first.Items, 1, "an item without a usable ID is left out")
	assert.Equal(t, projectItemInfo{NodeID: "PVTI_1", ID: 101, Type: "DRAFT_ISSUE",
		CreatedAt: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC), UpdatedAt: time.Date(2026, 5, 1, 12, 1, 0, 0, time.UTC)}, first.Items[0])

	second, err := reader.walk(context.Background(), "octo", 3, first.Next)
	require.NoError(t, err)
	assert.Empty(t, second.Next)
	assert.Empty(t, second.Readme)
	require.Len(t, second.Items, 1)
	assert.Equal(t, uint64(102), second.Items[0].ID)

	requests := api.all()
	require.Len(t, requests, 2)
	assert.Contains(t, requests[0].Query, "readme")
	assert.NotContains(t, requests[1].Query, "readme", "the readme is read once, not with every page")
}

func TestProjectsV2ReaderReadsFieldValuesByItem(t *testing.T) {
	t.Parallel()
	client, api := newFakeGraphQL(t, func(r graphqlRequest) (int, string) {
		ids, _ := r.Variables["ids"].([]any)
		if len(ids) == 100 {
			return http.StatusOK, `{"data":{"nodes":[` + strings.TrimSuffix(strings.Repeat("null,", 100), ",") + `]}}`
		}
		return http.StatusOK, `{"data":{"nodes":[
			{"id":"PVTI_1","fullDatabaseId":"101","type":"DRAFT_ISSUE","createdAt":"2026-05-01T12:00:00Z","updatedAt":"2026-05-01T12:01:00Z","isArchived":false,
			 "fieldValues":{"nodes":[
				{"databaseId":5001,"updatedAt":"2026-05-01T12:00:00Z","field":{"databaseId":900,"name":"Title","dataType":"TITLE"}},
				{"databaseId":5002,"updatedAt":"2026-05-01T12:01:00Z","field":{"databaseId":901,"name":"Status","dataType":"SINGLE_SELECT"}},
				{"databaseId":5003,"updatedAt":"2026-05-01T12:01:00Z","field":{"databaseId":902,"name":"Status","dataType":"TEXT"}},
				{"databaseId":5004,"updatedAt":"2026-05-01T12:01:00Z","field":{"databaseId":903,"name":"Stage","dataType":"SINGLE_SELECT"}},
				{"databaseId":5005,"updatedAt":"2026-05-01T12:01:00Z","field":{"databaseId":904,"name":"Estimate","dataType":"NUMBER"}},
				{}
			 ]}},
			{"id":"PVTI_2","fullDatabaseId":"102","type":"ISSUE","createdAt":"2026-05-01T12:00:00Z","updatedAt":"2026-05-01T12:02:00Z","isArchived":true,"fieldValues":{"nodes":[]}},
			null
		]},
		"errors":[{"type":"NOT_FOUND","path":["nodes",2],"message":"Could not resolve to a node with the global id of 'PVTI_gone'."}]}`
	})
	reader := gqlProjectsReader{client: client}

	got, err := reader.items(context.Background(), []string{"PVTI_1", "PVTI_2", "PVTI_gone"})
	require.NoError(t, err)
	require.Len(t, got, 2, "an item that no longer exists is absent, not an error")

	draft := got["PVTI_1"]
	assert.False(t, draft.Archived)
	assert.Equal(t, uint64(101), draft.ID)
	assert.Len(t, draft.Values, 4, "the title is the item's content and values that are not the project's own are not reported")
	assert.Equal(t, projectFieldValue{ValueID: 5002, FieldID: 901, UpdatedAt: time.Date(2026, 5, 1, 12, 1, 0, 0, time.UTC), IsStatus: true}, draft.Values[901])
	assert.False(t, draft.Values[902].IsStatus, "only the single-select field named Status is status")
	assert.False(t, draft.Values[903].IsStatus)
	assert.False(t, draft.Values[904].IsStatus)
	assert.True(t, got["PVTI_2"].Archived)

	t.Run("items are read in batches", func(t *testing.T) {
		ids := make([]string, 150)
		for i := range ids {
			ids[i] = fmt.Sprintf("PVTI_%d", i)
		}
		before := len(api.all())
		_, err := reader.items(context.Background(), ids)
		require.NoError(t, err)
		requests := api.all()[before:]
		require.Len(t, requests, 2)
		assert.Len(t, requests[0].Variables["ids"], 100)
		assert.Len(t, requests[1].Variables["ids"], 50)
	})
}

func TestProjectsV2ReaderNeverSelectsWhatTheItemsHold(t *testing.T) {
	t.Parallel()
	client, api := newFakeGraphQL(t, func(r graphqlRequest) (int, string) {
		switch {
		case strings.Contains(r.Query, "statusUpdates"):
			return http.StatusOK, projectProbeResponse
		case strings.Contains(r.Query, "nodes(ids"):
			return http.StatusOK, `{"data":{"nodes":[]}}`
		}
		return http.StatusOK, `{"data":{"repositoryOwner":{"projectV2":{"readme":null,"items":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[]}}}}}`
	})
	reader := gqlProjectsReader{client: client}
	_, err := reader.probe(context.Background(), "octo", 3)
	require.NoError(t, err)
	_, err = reader.walk(context.Background(), "octo", 3, "")
	require.NoError(t, err)
	_, err = reader.items(context.Background(), []string{"PVTI_1"})
	require.NoError(t, err)

	requests := api.all()
	require.Len(t, requests, 3)
	for _, r := range requests {
		for _, content := range []string{"content", "Issue", "PullRequest", "creator", "author", "assignee", "label", "body", "text"} {
			assert.NotContains(t, r.Query, content, "linked issues, pull requests and drafts are not read: a project reader may not be able to read them")
		}
	}
}

func newProjectsEventsServer(t *testing.T, gql *githubv4.Client, opts eventsServerOptions) *mcp.ClientSession {
	t.Helper()
	checker := featureCheckerFor(toFeatureFlags(opts.flags)...)
	cfg := MCPServerConfig{Version: "test", Translator: translations.NullTranslationHelper}
	deps := NewBaseDeps(nil, gql, nil, nil, cfg.Translator, FeatureFlags{}, 0, checker, stubExporters())
	builder := NewInventory(cfg.Translator).WithToolsets(opts.toolsets).WithFeatureChecker(checker)
	if opts.tune != nil {
		opts.tune(&cfg, builder)
	}
	inv, err := builder.Build()
	require.NoError(t, err)
	server, err := NewMCPServer(context.Background(), &cfg, deps, inv)
	require.NoError(t, err)
	return connectEventsClient(t, server, events.ProtocolVersion)
}

var projectEventNames = []string{EventProjectsV2LifecycleChanged, EventProjectsV2ItemChanged, EventProjectsV2StatusUpdateChanged}

// projectsAndIssueBaseline are the events this test asserts exactly: every
// Projects event, and the issue event the issues toolset had before other areas
// added theirs to it. What other areas offer is theirs to assert, so a toolset
// gaining an event does not change this test.
var projectsAndIssueBaseline = append([]string{EventIssueLifecycleChange}, projectEventNames...)

func TestProjectsV2EventsFollowTheProjectsReaderTool(t *testing.T) {
	t.Parallel()
	gql, _ := newFakeGraphQL(t, func(graphqlRequest) (int, string) { return http.StatusOK, projectProbeResponse })

	tests := []struct {
		name     string
		flags    []string
		toolsets []string
		exclude  []string
		want     []string
	}{
		{"flag off", nil, []string{"projects"}, nil, nil},
		{"projects toolset", []string{FeatureFlagEvents}, []string{"projects"}, nil, projectEventNames},
		{"another toolset", []string{FeatureFlagEvents}, []string{"issues"}, nil, []string{EventIssueLifecycleChange}},
		{"projects and issues", []string{FeatureFlagEvents}, []string{"projects", "issues"}, nil, append([]string{EventIssueLifecycleChange}, projectEventNames...)},
		{"projects_get excluded", []string{FeatureFlagEvents}, []string{"projects"}, []string{"projects_get"}, nil},
		{"another projects tool excluded", []string{FeatureFlagEvents}, []string{"projects"}, []string{"projects_list"}, projectEventNames},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			session := newProjectsEventsServer(t, gql, eventsServerOptions{flags: tc.flags, toolsets: tc.toolsets, tune: func(_ *MCPServerConfig, b *inventory.Builder) {
				if tc.exclude != nil {
					b.WithExcludeTools(tc.exclude)
				}
			}})
			listed := slices.DeleteFunc(listedEvents(t, session), func(name string) bool {
				return !slices.Contains(projectsAndIssueBaseline, name)
			})
			assert.ElementsMatch(t, tc.want, listed)
		})
	}
}

// TestProjectsV2EventsEndToEndOverMCP serves a project from a fake GraphQL API
// through a full server, with the wiring a deployment has, and polls it as a
// client does. It waits out the interval between reads of a project, so it
// takes a few seconds.
func TestProjectsV2EventsEndToEndOverMCP(t *testing.T) {
	t.Parallel()
	var closed atomic.Bool
	gql, api := newFakeGraphQL(t, func(r graphqlRequest) (int, string) {
		switch {
		case strings.Contains(r.Query, "statusUpdates"):
			return http.StatusOK, fmt.Sprintf(`{"data":{"repositoryOwner":{"projectV2":{
				"id":"PVT_e2e","fullDatabaseId":"777","createdAt":"2026-05-01T12:00:00Z","updatedAt":"2026-05-01T12:05:00Z",
				"closed":%t,"closedAt":%s,"title":"E2E","shortDescription":"","public":false,"template":false,
				"items":{"totalCount":0},"statusUpdates":{"totalCount":0,"nodes":[]}}}}}`,
				closed.Load(), map[bool]string{true: `"2026-05-01T12:06:00Z"`, false: `null`}[closed.Load()])
		case strings.Contains(r.Query, "nodes(ids"):
			return http.StatusOK, `{"data":{"nodes":[]}}`
		}
		return http.StatusOK, `{"data":{"repositoryOwner":{"projectV2":{"readme":null,"items":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[]}}}}}`
	})
	session := newProjectsEventsServer(t, gql, eventsServerOptions{flags: []string{FeatureFlagEvents}, toolsets: []string{"projects"}})

	list, err := mcp.CallCustomMethod[*events.ListParams, *events.ListResult](context.Background(), session, events.MethodList, &events.ListParams{})
	require.NoError(t, err)
	var listed []string
	for _, e := range list.Events {
		listed = append(listed, e.Name)
		raw, err := json.Marshal(e.InputSchema)
		require.NoError(t, err)
		assert.Contains(t, string(raw), `"x-mcp-header":"owner"`)
	}
	assert.ElementsMatch(t, projectEventNames, listed)

	// The server's trackers are shared by the process, so the project is one no
	// other test watches.
	args := json.RawMessage(`{"owner":"e2e-projects-owner","project_number":1}`)
	call := func(name string, cursor *string) *events.PollResultBody {
		res, err := mcp.CallCustomMethod[*events.PollRequestParams, *events.PollResultBody](context.Background(), session, events.MethodPoll,
			&events.PollRequestParams{Name: name, Arguments: args, Cursor: cursor})
		require.NoError(t, err)
		assert.Equal(t, "complete", res.ResultType)
		return res
	}

	first := call(EventProjectsV2LifecycleChanged, nil)
	assert.Empty(t, first.Events)
	assert.Equal(t, int64(15000), first.NextPollMs)

	closed.Store(true)
	time.Sleep(projectsProbeInterval + 100*time.Millisecond)
	res := call(EventProjectsV2LifecycleChanged, &first.Cursor)
	require.Len(t, res.Events, 1)
	assert.Equal(t, "projects-v2:777:closed:1777637160", res.Events[0].EventID)
	assert.Equal(t, map[string]any{"project_id": float64(777), "action": "closed"}, res.Events[0].Data)

	// A subscription to another event of the project is served by the same read.
	reads := len(api.all())
	other := call(EventProjectsV2StatusUpdateChanged, nil)
	assert.Empty(t, other.Events)
	assert.Len(t, api.all(), reads, "events of one project share what was read")
}
