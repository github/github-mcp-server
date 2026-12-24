package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// copilotFake serves canned responses for the APIs the Copilot events read: the
// agent tasks and automations APIs and the GitHub REST API. A resource is found
// by its path, with page and cursor variants for paginated lists, and may carry
// an ETag so that revalidation is exercised.
type copilotFake struct {
	t   *testing.T
	srv *httptest.Server

	mu          sync.Mutex
	resources   map[string]*copilotResource
	requests    []string
	revalidated int
	etags       int
}

type copilotResource struct {
	status int
	body   string
	etag   string
	link   string
}

func newCopilotFake(t *testing.T) (*copilotFake, *gogithub.Client) {
	t.Helper()
	f := &copilotFake{t: t, resources: map[string]*copilotResource{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f, f.clientFor("")
}

// clientFor is a client of the fake that authenticates with the token, if any.
// Clients with different tokens are different callers of one API host.
func (f *copilotFake) clientFor(token string) *gogithub.Client {
	f.t.Helper()
	options := []gogithub.ClientOptionsFunc{gogithub.WithHTTPClient(f.srv.Client()), gogithub.WithEnterpriseURLs(f.srv.URL, f.srv.URL)}
	if token != "" {
		options = append(options, gogithub.WithAuthToken(token))
	}
	client, err := gogithub.NewClient(options...)
	require.NoError(f.t, err)
	return client
}

func (f *copilotFake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api/v3")
	f.requests = append(f.requests, path+"?"+r.URL.RawQuery)

	// A resource keyed "token|path" answers only the caller that authenticated
	// with that token, so two callers can differ on one host.
	caller := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	find := func(key string) (*copilotResource, bool) {
		if res, ok := f.resources[caller+"|"+key]; ok {
			return res, true
		}
		res, ok := f.resources[key]
		return res, ok
	}
	q := r.URL.Query()
	res, _ := find(path)
	if page := q.Get("page"); page != "" {
		if paged, ok := find(path + "#page=" + page); ok {
			res = paged
		}
	}
	if cursor := q.Get("cursor"); cursor != "" {
		if paged, ok := find(path + "#cursor=" + cursor); ok {
			res = paged
		}
	}
	if res == nil {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		return
	}
	if res.link != "" {
		w.Header().Set("Link", res.link)
	}
	if res.etag != "" {
		w.Header().Set("ETag", res.etag)
		if inm := r.Header.Get("If-None-Match"); inm != "" {
			f.revalidated++
			if inm == res.etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
	}
	status := res.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(res.body))
}

func (f *copilotFake) set(key, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resources[key] = &copilotResource{body: body}
}

// setLinked serves a page of a list with a Link header.
func (f *copilotFake) setLinked(key, body, link string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resources[key] = &copilotResource{body: body, link: link}
}

// setETag serves a body whose ETag changes with every call.
func (f *copilotFake) setETag(key, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.etags++
	f.resources[key] = &copilotResource{body: body, etag: fmt.Sprintf(`"v%d"`, f.etags)}
}

// setETagged serves a body under an ETag chosen by the test, so that two
// resources can answer to the same validator.
func (f *copilotFake) setETagged(key, body, etag string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resources[key] = &copilotResource{body: body, etag: etag}
}

func (f *copilotFake) fail(key string, h int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resources[key] = &copilotResource{status: h, body: `{"message":"nope"}`}
}

func (f *copilotFake) remove(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.resources, key)
}

func (f *copilotFake) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.requests
	f.requests = nil
	return out
}

func (f *copilotFake) revalidations() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.revalidated
}

const (
	copilotTask    = "11111111-2222-4333-8444-555555555555"
	copilotTaskTwo = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	copilotTaskURL = "/agents/tasks/" + copilotTask
)

func copilotSession(id, state, completedAt string) string {
	body := fmt.Sprintf(`{"id":%q,"state":%q,"created_at":"2026-12-01T10:00:01Z","updated_at":"2026-12-01T10:30:00Z"`, id, state)
	if completedAt != "" {
		body += fmt.Sprintf(`,"completed_at":%q`, completedAt)
	}
	return body + "}"
}

func copilotPull(id int64, node string) string {
	return fmt.Sprintf(`{"provider":"github","type":"pull","data":{"id":%d,"global_id":%q}}`, id, node)
}

const copilotBranch = `{"provider":"github","type":"branch","data":{"head_ref":"copilot/fix","base_ref":"main"}}`

func copilotTaskBody(state, updatedAt string, sessions []string, artifacts ...string) string {
	return fmt.Sprintf(`{"id":%q,"state":%q,"created_at":"2026-12-01T10:00:00Z","updated_at":%q,"sessions":[%s],"artifacts":[%s]}`,
		copilotTask, state, updatedAt, strings.Join(sessions, ","), strings.Join(artifacts, ","))
}

// copilotArchivedTaskBody is a task that has been archived at archivedAt.
func copilotArchivedTaskBody(state, updatedAt, archivedAt string) string {
	return fmt.Sprintf(`{"id":%q,"state":%q,"created_at":"2026-12-01T10:00:00Z","updated_at":%q,"archived_at":%q,"sessions":[],"artifacts":[]}`,
		copilotTask, state, updatedAt, archivedAt)
}

func isCopilotEventName(name string) bool { return strings.HasPrefix(name, "copilot.") }

// onlyCopilotEvents keeps the Copilot events of a listing.
func onlyCopilotEvents(names []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return !isCopilotEventName(name) })
}

// withoutCopilotEvents drops the Copilot events from a listing, leaving the
// events of other areas that the same toolsets may also offer.
func withoutCopilotEvents(names []string) []string {
	return slices.DeleteFunc(slices.Clone(names), isCopilotEventName)
}

// copilotRegistry serves every event from the fake, sharing no task reads
// unless a test asks to.
func copilotRegistry(t *testing.T, client *gogithub.Client, taskReadTTL time.Duration) *events.Registry {
	t.Helper()
	backends := buildCopilotEventBackends(func(context.Context) (*gogithub.Client, error) { return client, nil }, taskReadTTL)
	reg, err := NewEventsRegistry(backends, EventAccess{ToolConfigured: func(string) bool { return true }})
	require.NoError(t, err)
	return reg
}

func copilotTaskArgs(id string) map[string]any { return map[string]any{"task_id": id} }

func copilotAutomationArgs(id string) map[string]any {
	return map[string]any{"owner": "fixture", "repo": "widgets", "automation_id": id}
}

func copilotRepoArgs() map[string]any { return map[string]any{"owner": "fixture", "repo": "widgets"} }

func copilotPayloads(t *testing.T, occurrences []events.Occurrence) []string {
	t.Helper()
	out := make([]string, len(occurrences))
	for i, o := range occurrences {
		raw, err := json.Marshal(o.Data)
		require.NoError(t, err)
		out[i] = string(raw)
	}
	return out
}

func requireCopilotEventError(t *testing.T, err error, code int64) {
	t.Helper()
	require.Error(t, err)
	got, _ := rpcCode(t, err)
	assert.Equal(t, code, got)
}

func TestCopilotContractsMatchTheHostedWireFormat(t *testing.T) {
	t.Parallel()

	wire := func(t *testing.T, c *events.Contract) (input, payload string) {
		t.Helper()
		in, err := json.Marshal(c.Definition.InputSchema)
		require.NoError(t, err)
		out, err := json.Marshal(c.Definition.PayloadSchema)
		require.NoError(t, err)
		return string(in), string(out)
	}

	t.Run("copilot.task.completed", func(t *testing.T) {
		input, payload := wire(t, CopilotTaskCompletedContract)
		assert.JSONEq(t, `{"type":"object","properties":{"task_id":{"type":"string","format":"uuid","description":"Exact task UUID, matching get_copilot_task_status"}},"required":["task_id"],"additionalProperties":false}`, input)
		assert.JSONEq(t, `{"type":"object","properties":{"task_id":{"type":"string"},"state":{"type":"string"}},"required":["task_id","state"]}`, payload)
		assert.Equal(t, "Fires when the Copilot task itself reaches a terminal state; a session ending does not imply the task ended.", CopilotTaskCompletedContract.Definition.Description)
	})
	t.Run("copilot.session.completed", func(t *testing.T) {
		input, payload := wire(t, CopilotSessionCompletedContract)
		assert.JSONEq(t, `{"type":"object","properties":{"task_id":{"type":"string","format":"uuid","description":"Exact task UUID, matching get_copilot_task_status"}},"required":["task_id"],"additionalProperties":false}`, input)
		assert.JSONEq(t, `{"type":"object","properties":{"task_id":{"type":"string"},"session_id":{"type":"string"},"state":{"type":"string"}},"required":["task_id","session_id","state"]}`, payload)
		assert.Equal(t, "Fires when a session belonging to a Copilot task reaches a terminal state.", CopilotSessionCompletedContract.Definition.Description)
	})
	t.Run("copilot.session.activity", func(t *testing.T) {
		input, payload := wire(t, CopilotSessionActivityContract)
		assert.JSONEq(t, `{"type":"object","properties":{"task_id":{"type":"string","format":"uuid"},"session_id":{"type":"string"}},"required":["task_id","session_id"],"additionalProperties":false}`, input)
		assert.JSONEq(t, `{"type":"object","properties":{"session_id":{"type":"string"},"activity":{"enum":["started","turn_ended","failed"]}},"required":["session_id","activity"],"additionalProperties":false}`, payload)
	})
}

func TestCopilotRepositoryArgumentsAreMirroredIntoHeaders(t *testing.T) {
	t.Parallel()

	for _, c := range []*events.Contract{
		CopilotIssuePullRequestOpenedContract, CopilotCodeReviewCompletedContract,
		CopilotAutomationCreatedContract, CopilotAutomationChangedContract,
	} {
		raw, err := json.Marshal(c.Definition.InputSchema)
		require.NoError(t, err)
		var schema struct {
			Properties map[string]map[string]any `json:"properties"`
		}
		require.NoError(t, json.Unmarshal(raw, &schema))
		assert.Equal(t, "owner", schema.Properties["owner"]["x-mcp-header"], c.Definition.Name)
		assert.Equal(t, "repo", schema.Properties["repo"]["x-mcp-header"], c.Definition.Name)
	}
}

func TestCopilotOccurrencesMatchTheirPayloadSchemas(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		contract   *events.Contract
		occurrence events.Occurrence
		eventID    string
		json       string
	}{
		{CopilotTaskUpdatedContract, newCopilotOccurrence(EventCopilotTaskUpdated, CopilotTaskEventID(copilotTask, "idle", at), at, CopilotTaskUpdatedData{TaskID: copilotTask, State: "idle"}),
			copilotTask + ":task:idle:2026-12-01T10:30:00Z", `{"task_id":"` + copilotTask + `","state":"idle","archived":false}`},
		{CopilotTaskUpdatedContract, newCopilotOccurrence(EventCopilotTaskUpdated, CopilotTaskArchiveEventID(copilotTask, "idle", at, true), at, CopilotTaskUpdatedData{TaskID: copilotTask, State: "idle", Archived: true}),
			copilotTask + ":task:idle:2026-12-01T10:30:00Z:archived", `{"task_id":"` + copilotTask + `","state":"idle","archived":true}`},
		{CopilotTaskUpdatedContract, newCopilotOccurrence(EventCopilotTaskUpdated, CopilotTaskArchiveEventID(copilotTask, "idle", at, false), at, CopilotTaskUpdatedData{TaskID: copilotTask, State: "idle"}),
			copilotTask + ":task:idle:2026-12-01T10:30:00Z:unarchived", `{"task_id":"` + copilotTask + `","state":"idle","archived":false}`},
		{CopilotTaskCompletedContract, newCopilotOccurrence(EventCopilotTaskCompleted, CopilotTaskEventID(copilotTask, "timed_out", at), at, CopilotTaskCompletedData{TaskID: copilotTask, State: "timed_out"}),
			copilotTask + ":task:timed_out:2026-12-01T10:30:00Z", `{"task_id":"` + copilotTask + `","state":"timed_out"}`},
		{CopilotSessionCompletedContract, newCopilotOccurrence(EventCopilotSessionCompleted, CopilotSessionCompletedEventID(copilotTask, "s1", "failed", at), at, CopilotSessionCompletedData{TaskID: copilotTask, SessionID: "s1", State: "failed"}),
			copilotTask + ":session:s1:failed:2026-12-01T10:30:00Z", `{"task_id":"` + copilotTask + `","session_id":"s1","state":"failed"}`},
		{CopilotSessionActivityContract, newCopilotOccurrence(EventCopilotSessionActivity, CopilotSessionActivityEventID("s1", CopilotActivityStarted, at), at, CopilotSessionActivityData{SessionID: "s1", Activity: CopilotActivityStarted}),
			"s1:activity:started:2026-12-01T10:30:00Z", `{"session_id":"s1","activity":"started"}`},
		{CopilotTaskPullRequestOpenedContract, newCopilotOccurrence(EventCopilotTaskPullRequestOpened, CopilotTaskPullRequestEventID(copilotTask, 77), at, CopilotTaskPullRequestOpenedData{TaskID: copilotTask, PullRequestID: 77, PullRequestNodeID: "PR_x"}),
			copilotTask + ":pull:77", `{"task_id":"` + copilotTask + `","pull_request_id":77,"pull_request_node_id":"PR_x"}`},
		{CopilotIssuePullRequestOpenedContract, newCopilotOccurrence(EventCopilotIssuePullRequestOpened, CopilotIssuePullRequestEventID("Fixture", "Widgets", 7, 9), at, CopilotIssuePullRequestOpenedData{IssueNumber: 7, PullNumber: 9}),
			"copilot-pr:fixture/widgets#7:9", `{"issue_number":7,"pull_number":9}`},
		{CopilotCodeReviewCompletedContract, newCopilotOccurrence(EventCopilotCodeReviewCompleted, CopilotCodeReviewEventID(555), at, CopilotCodeReviewCompletedData{PullNumber: 9, ReviewID: 555, State: "COMMENTED"}),
			"copilot-review:555", `{"pull_number":9,"review_id":555,"state":"COMMENTED"}`},
		{CopilotAutomationCreatedContract, newCopilotOccurrence(EventCopilotAutomationCreated, CopilotAutomationCreatedEventID("a1"), at, CopilotAutomationCreatedData{AutomationID: "a1"}),
			"automation:a1:created", `{"automation_id":"a1"}`},
		{CopilotAutomationChangedContract, newCopilotOccurrence(EventCopilotAutomationChanged, CopilotAutomationRevisionEventID("a1", 3), at, CopilotAutomationChangedData{AutomationID: "a1", Action: "edited", RevisionNumber: 3}),
			"automation:a1:revision:3", `{"automation_id":"a1","action":"edited","revision_number":3}`},
		{CopilotAutomationChangedContract, newCopilotOccurrence(EventCopilotAutomationChanged, CopilotAutomationDeletedEventID("a1"), at, CopilotAutomationChangedData{AutomationID: "a1", Action: CopilotAutomationDeleted}),
			"automation:a1:deleted", `{"automation_id":"a1","action":"deleted"}`},
	} {
		assert.Equal(t, tc.eventID, tc.occurrence.EventID)
		assert.Equal(t, tc.contract.Definition.Name, tc.occurrence.Name)
		raw, err := json.Marshal(tc.occurrence.Data)
		require.NoError(t, err)
		assert.JSONEq(t, tc.json, string(raw))
		assertMatchesSchema(t, tc.contract.Definition.PayloadSchema, tc.occurrence.Data)
	}
}

func TestCopilotSubscriptionArguments(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		contract *events.Contract
		args     string
		valid    bool
	}{
		{"task", CopilotTaskUpdatedContract, `{"task_id":"` + copilotTask + `"}`, true},
		{"task id in capitals", CopilotTaskCompletedContract, `{"task_id":"` + strings.ToUpper(copilotTask) + `"}`, true},
		{"task id is not a UUID", CopilotTaskUpdatedContract, `{"task_id":"task-1"}`, false},
		{"task id is the nil UUID", CopilotTaskUpdatedContract, `{"task_id":"00000000-0000-0000-0000-000000000000"}`, false},
		{"task unknown argument", CopilotTaskUpdatedContract, `{"task_id":"` + copilotTask + `","session_id":"s"}`, false},
		{"session", CopilotSessionActivityContract, `{"task_id":"` + copilotTask + `","session_id":"abc-123"}`, true},
		{"session without id", CopilotSessionActivityContract, `{"task_id":"` + copilotTask + `"}`, false},
		{"session id with a path delimiter", CopilotSessionActivityContract, `{"task_id":"` + copilotTask + `","session_id":"a/b"}`, false},
		{"issue", CopilotIssuePullRequestOpenedContract, `{"owner":"o","repo":"r","issue_number":3}`, true},
		{"issue number zero", CopilotIssuePullRequestOpenedContract, `{"owner":"o","repo":"r","issue_number":0}`, false},
		{"review", CopilotCodeReviewCompletedContract, `{"owner":"o","repo":"r","pull_number":3}`, true},
		{"review without a pull request", CopilotCodeReviewCompletedContract, `{"owner":"o","repo":"r"}`, false},
		{"automations", CopilotAutomationCreatedContract, `{"owner":"o","repo":"r"}`, true},
		{"automations with a dot owner", CopilotAutomationCreatedContract, `{"owner":"..","repo":"r"}`, false},
		{"automation", CopilotAutomationChangedContract, `{"owner":"o","repo":"r","automation_id":"a-1"}`, true},
		{"automation id that names an endpoint", CopilotAutomationChangedContract, `{"owner":"o","repo":"r","automation_id":"revisions"}`, false},
		{"automation without id", CopilotAutomationChangedContract, `{"owner":"o","repo":"r"}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.contract.Subscribe(json.RawMessage(tc.args))
			if tc.valid {
				require.NoError(t, err)
				return
			}
			requireCopilotEventError(t, err, int64(jsonrpc.CodeInvalidParams))
		})
	}

	a, err := CopilotTaskUpdatedContract.Subscribe(json.RawMessage(`{"task_id":"` + copilotTask + `"}`))
	require.NoError(t, err)
	b, err := CopilotTaskUpdatedContract.Subscribe(json.RawMessage(`{"task_id":"` + strings.ToUpper(copilotTask) + `"}`))
	require.NoError(t, err)
	assert.Equal(t, a.Key, b.Key, "the case of a task ID does not change the subscription")
}

func TestCopilotTaskUpdatedReportsEveryStateTheTaskReaches(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)

	f.set(copilotTaskURL, copilotTaskBody("queued", "2026-12-01T10:00:00Z", []string{copilotSession("s1", "queued", "")}))
	sub := subscribe(t, reg, EventCopilotTaskUpdated, copilotTaskArgs(copilotTask))

	steps := []struct{ state, updated string }{
		{"in_progress", "2026-12-01T10:01:00Z"},
		{"waiting_for_user", "2026-12-01T10:02:00Z"},
		{"in_progress", "2026-12-01T10:03:00Z"},
		{"idle", "2026-12-01T10:04:00Z"},
		{"timed_out", "2026-12-01T10:05:00Z"},
	}
	for _, step := range steps {
		f.set(copilotTaskURL, copilotTaskBody(step.state, step.updated, []string{copilotSession("s1", step.state, "")}))
		out := sub.poll(0, 0)
		require.Len(t, out.Events, 1, step.state)
		assert.Equal(t, fmt.Sprintf("%s:task:%s:%s", copilotTask, step.state, step.updated), out.Events[0].EventID)
		assert.JSONEq(t, fmt.Sprintf(`{"task_id":%q,"state":%q,"archived":false}`, copilotTask, step.state), copilotPayloads(t, out.Events)[0])
	}

	// Another change to the task that leaves its state alone reports nothing.
	f.set(copilotTaskURL, copilotTaskBody("timed_out", "2026-12-01T11:00:00Z", []string{copilotSession("s1", "timed_out", "")}))
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestCopilotTaskUpdatedReportsArchivingWithoutCallingItACompletion(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)

	// The API reports archiving as a time beside the state, which stays as it was.
	f.set(copilotTaskURL, copilotTaskBody("idle", "2026-12-01T10:00:00Z", nil))
	updated := subscribe(t, reg, EventCopilotTaskUpdated, copilotTaskArgs(copilotTask))
	completed := subscribe(t, reg, EventCopilotTaskCompleted, copilotTaskArgs(copilotTask))

	f.set(copilotTaskURL, copilotArchivedTaskBody("idle", "2026-12-01T10:10:00Z", "2026-12-01T10:09:00Z"))
	out := updated.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.Equal(t, copilotTask+":task:idle:2026-12-01T10:09:00Z:archived", out.Events[0].EventID)
	assert.JSONEq(t, `{"task_id":"`+copilotTask+`","state":"idle","archived":true}`, copilotPayloads(t, out.Events)[0])
	assert.Empty(t, completed.poll(0, 0).Events, "an archived idle task has not completed")
	assert.Empty(t, updated.poll(0, 0).Events, "nothing is reported twice")

	// A state change of an archived task still reports, and says it is archived.
	f.set(copilotTaskURL, copilotArchivedTaskBody("failed", "2026-12-01T10:20:00Z", "2026-12-01T10:09:00Z"))
	out = updated.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.JSONEq(t, `{"task_id":"`+copilotTask+`","state":"failed","archived":true}`, copilotPayloads(t, out.Events)[0])
	require.Len(t, completed.poll(0, 0).Events, 1, "a terminal state completes the task, archived or not")

	f.set(copilotTaskURL, copilotTaskBody("failed", "2026-12-01T10:30:00Z", nil))
	out = updated.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.Equal(t, copilotTask+":task:failed:2026-12-01T10:30:00Z:unarchived", out.Events[0].EventID)
	assert.JSONEq(t, `{"task_id":"`+copilotTask+`","state":"failed","archived":false}`, copilotPayloads(t, out.Events)[0])
}

func TestCopilotTaskSubscriptionsDoNotReplayTheCurrentState(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)

	f.set(copilotTaskURL, copilotTaskBody("completed", "2026-12-01T10:00:00Z",
		[]string{copilotSession("s1", "completed", "2026-12-01T10:00:00Z")}, copilotPull(5, "PR_a")))
	for _, name := range []string{EventCopilotTaskUpdated, EventCopilotTaskCompleted, EventCopilotSessionCompleted, EventCopilotTaskPullRequestOpened} {
		sub := subscribe(t, reg, name, copilotTaskArgs(copilotTask))
		assert.Empty(t, sub.poll(0, 0).Events, name)
	}
	sub := subscribe(t, reg, EventCopilotSessionActivity, map[string]any{"task_id": copilotTask, "session_id": "s1"})
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestCopilotTaskCompletedIgnoresPausesAndNeverMistakesThemForCompletion(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)

	f.set(copilotTaskURL, copilotTaskBody("in_progress", "2026-12-01T10:00:00Z", []string{copilotSession("s1", "in_progress", "")}))
	sub := subscribe(t, reg, EventCopilotTaskCompleted, copilotTaskArgs(copilotTask))

	// Archiving is the API's archived_at, not a state, so no state called
	// archived is a completion either.
	for i, state := range []string{"waiting_for_user", "in_progress", "idle", "queued", "archived"} {
		f.set(copilotTaskURL, copilotTaskBody(state, fmt.Sprintf("2026-12-01T10:0%d:00Z", i+1), []string{copilotSession("s1", state, "")}))
		assert.Empty(t, sub.poll(0, 0).Events, "%s is not a terminal state", state)
	}

	// The API spells the last one cancelled; the other spelling and any case are
	// still a cancellation, and the state is passed through as reported.
	for _, terminal := range []string{"completed", "failed", "timed_out", "cancelled", "canceled", "Cancelled"} {
		f.set(copilotTaskURL, copilotTaskBody("in_progress", "2026-12-01T11:00:00Z", []string{copilotSession("s1", "in_progress", "")}))
		assert.Empty(t, sub.poll(0, 0).Events)
		f.set(copilotTaskURL, copilotTaskBody(terminal, "2026-12-01T11:05:00Z", []string{copilotSession("s1", terminal, "2026-12-01T11:05:00Z")}))
		out := sub.poll(0, 0)
		require.Len(t, out.Events, 1, terminal)
		assert.JSONEq(t, fmt.Sprintf(`{"task_id":%q,"state":%q}`, copilotTask, terminal), copilotPayloads(t, out.Events)[0])
	}
}

func TestCopilotSessionCompletedIsNotTaskCompletion(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)

	f.set(copilotTaskURL, copilotTaskBody("in_progress", "2026-12-01T10:00:00Z", []string{
		copilotSession("s1", "completed", "2026-12-01T10:00:00Z"),
		copilotSession("s2", "in_progress", ""),
		copilotSession("s3", "in_progress", ""),
		copilotSession("s4", "in_progress", ""),
	}))
	sessions := subscribe(t, reg, EventCopilotSessionCompleted, copilotTaskArgs(copilotTask))
	task := subscribe(t, reg, EventCopilotTaskCompleted, copilotTaskArgs(copilotTask))

	// Three sessions end, one of them by timing out, while the task, which
	// still has work to do, goes on.
	f.set(copilotTaskURL, copilotTaskBody("in_progress", "2026-12-01T10:10:00Z", []string{
		copilotSession("s1", "completed", "2026-12-01T10:00:00Z"),
		copilotSession("s2", "failed", "2026-12-01T10:09:00Z"),
		copilotSession("s3", "cancelled", "2026-12-01T10:08:00Z"),
		copilotSession("s4", "timed_out", "2026-12-01T10:07:00Z"),
	}))
	first := sessions.poll(0, 0)
	assert.Equal(t, []string{
		copilotTask + ":session:s4:timed_out:2026-12-01T10:07:00Z",
		copilotTask + ":session:s3:cancelled:2026-12-01T10:08:00Z",
		copilotTask + ":session:s2:failed:2026-12-01T10:09:00Z",
	}, ids(first.Events), "oldest first, and only the sessions that ended in this task: s1, which had ended before, is not reported")
	assert.Empty(t, task.poll(0, 0).Events, "the task has not ended")
	assert.Empty(t, sessions.poll(0, 0).Events, "nothing is reported twice")
}

func TestCopilotSessionCompletedDrainsAcrossPolls(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)

	f.set(copilotTaskURL, copilotTaskBody("in_progress", "2026-12-01T10:00:00Z", []string{
		copilotSession("s1", "in_progress", ""), copilotSession("s2", "in_progress", ""), copilotSession("s3", "in_progress", ""),
	}))
	sub := subscribe(t, reg, EventCopilotSessionCompleted, copilotTaskArgs(copilotTask))
	// The task lists its sessions in an order that is not the order they ended in.
	f.set(copilotTaskURL, copilotTaskBody("in_progress", "2026-12-01T10:10:00Z", []string{
		copilotSession("s1", "failed", "2026-12-01T10:03:00Z"), copilotSession("s2", "completed", "2026-12-01T10:01:00Z"), copilotSession("s3", "completed", "2026-12-01T10:02:00Z"),
	}))

	var got []string
	for range 3 {
		out := sub.poll(1, 0)
		require.LessOrEqual(t, len(out.Events), 1)
		got = append(got, ids(out.Events)...)
		if !out.HasMore {
			break
		}
	}
	assert.Equal(t, []string{
		copilotTask + ":session:s2:completed:2026-12-01T10:01:00Z",
		copilotTask + ":session:s3:completed:2026-12-01T10:02:00Z",
		copilotTask + ":session:s1:failed:2026-12-01T10:03:00Z",
	}, got, "the oldest end is delivered first, whatever order the task lists its sessions in")
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestCopilotSessionActivityReportsStartAndFailure(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	args := map[string]any{"task_id": copilotTask, "session_id": "s1"}

	f.set(copilotTaskURL, copilotTaskBody("queued", "2026-12-01T10:00:00Z", []string{copilotSession("s1", "queued", "")}))
	sub := subscribe(t, reg, EventCopilotSessionActivity, args)
	f.set(copilotTaskURL, copilotTaskBody("in_progress", "2026-12-01T10:01:00Z", []string{copilotSession("s1", "in_progress", "")}))
	out := sub.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.JSONEq(t, `{"session_id":"s1","activity":"started"}`, copilotPayloads(t, out.Events)[0])

	// Pausing for a person is neither a start nor a failure.
	f.set(copilotTaskURL, copilotTaskBody("waiting_for_user", "2026-12-01T10:02:00Z", []string{copilotSession("s1", "waiting_for_user", "")}))
	assert.Empty(t, sub.poll(0, 0).Events)
	f.set(copilotTaskURL, copilotTaskBody("idle", "2026-12-01T10:03:00Z", []string{copilotSession("s1", "idle", "")}))
	assert.Empty(t, sub.poll(0, 0).Events)

	f.set(copilotTaskURL, copilotTaskBody("failed", "2026-12-01T10:04:00Z", []string{copilotSession("s1", "failed", "2026-12-01T10:04:00Z")}))
	out = sub.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.JSONEq(t, `{"session_id":"s1","activity":"failed"}`, copilotPayloads(t, out.Events)[0])

	t.Run("a queued session that is cancelled never started", func(t *testing.T) {
		f.set(copilotTaskURL, copilotTaskBody("queued", "2026-12-01T10:00:00Z", []string{copilotSession("s1", "queued", "")}))
		sub := subscribe(t, reg, EventCopilotSessionActivity, args)
		f.set(copilotTaskURL, copilotTaskBody("cancelled", "2026-12-01T10:01:00Z", []string{copilotSession("s1", "cancelled", "2026-12-01T10:01:00Z")}))
		assert.Empty(t, sub.poll(0, 0).Events)
	})

	t.Run("a session of another task is not found", func(t *testing.T) {
		f.set(copilotTaskURL, copilotTaskBody("queued", "2026-12-01T10:00:00Z", []string{copilotSession("other", "queued", "")}))
		raw, err := json.Marshal(args)
		require.NoError(t, err)
		_, err = reg.Poll(context.Background(), events.PollParams{Name: EventCopilotSessionActivity, Arguments: raw})
		requireCopilotEventError(t, err, events.CodeNotFound)
	})
}

func TestCopilotTaskPullRequestOpenedReportsEachPullRequestOnce(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)

	f.set(copilotTaskURL, copilotTaskBody("in_progress", "2026-12-01T10:00:00Z", nil, copilotBranch, copilotPull(5, "PR_a")))
	sub := subscribe(t, reg, EventCopilotTaskPullRequestOpened, copilotTaskArgs(copilotTask))

	f.set(copilotTaskURL, copilotTaskBody("in_progress", "2026-12-01T10:05:00Z", nil, copilotBranch, copilotPull(5, "PR_a"), copilotPull(6, "PR_b"), copilotBranch))
	out := sub.poll(0, 0)
	assert.Equal(t, []string{copilotTask + ":pull:6"}, ids(out.Events))
	assert.JSONEq(t, `{"task_id":"`+copilotTask+`","pull_request_id":6,"pull_request_node_id":"PR_b"}`, copilotPayloads(t, out.Events)[0])
	assert.Equal(t, time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC), out.Events[0].Timestamp, "artifacts have no time of their own, so the task's last update stands in")
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestCopilotTaskEventsShareOneReadOfATask(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, copilotTaskReadTTL)

	f.set(copilotTaskURL, copilotTaskBody("in_progress", "2026-12-01T10:00:00Z", []string{copilotSession("s1", "in_progress", "")}))
	names := []string{EventCopilotTaskUpdated, EventCopilotTaskCompleted, EventCopilotSessionCompleted, EventCopilotTaskPullRequestOpened}
	f.take()
	var wg sync.WaitGroup
	for _, name := range names {
		wg.Go(func() {
			raw, err := json.Marshal(copilotTaskArgs(copilotTask))
			assert.NoError(t, err)
			_, err = reg.Poll(context.Background(), events.PollParams{Name: name, Arguments: raw})
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	assert.Len(t, f.take(), 1, "four interests in one task cost one request")

	// A read is shared only briefly: a later poll sees the task as it is then.
	reg = copilotRegistry(t, client, 0)
	f.take()
	for _, name := range names {
		raw, err := json.Marshal(copilotTaskArgs(copilotTask))
		require.NoError(t, err)
		_, err = reg.Poll(context.Background(), events.PollParams{Name: name, Arguments: raw})
		require.NoError(t, err)
	}
	assert.Len(t, f.take(), len(names))
}

func TestCopilotTaskReadFailuresAreReportedAndNotRemembered(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, copilotTaskReadTTL)
	raw, err := json.Marshal(copilotTaskArgs(copilotTask))
	require.NoError(t, err)
	poll := func() error {
		_, err := reg.Poll(context.Background(), events.PollParams{Name: EventCopilotTaskUpdated, Arguments: raw})
		return err
	}

	requireCopilotEventError(t, poll(), events.CodeNotFound)

	f.fail(copilotTaskURL, http.StatusForbidden)
	requireCopilotEventError(t, poll(), events.CodeForbidden)

	f.set(copilotTaskURL, copilotTaskBody("idle", "2026-12-01T10:00:00Z", nil))
	require.NoError(t, poll(), "a failed read is not served again once the API recovers")

	t.Run("a task that is not the one asked for is refused", func(t *testing.T) {
		f.set(copilotTaskURL, `{"id":"`+copilotTaskTwo+`","state":"idle","created_at":"2026-12-01T10:00:00Z"}`)
		_, err := copilotRegistry(t, client, 0).Poll(context.Background(), events.PollParams{Name: EventCopilotTaskUpdated, Arguments: raw})
		assert.ErrorContains(t, err, "does not match the requested task")
	})
	t.Run("a task without a state is refused", func(t *testing.T) {
		f.set(copilotTaskURL, `{"id":"`+copilotTask+`","created_at":"2026-12-01T10:00:00Z"}`)
		_, err := copilotRegistry(t, client, 0).Poll(context.Background(), events.PollParams{Name: EventCopilotTaskUpdated, Arguments: raw})
		assert.ErrorContains(t, err, "no state")
	})
}

func TestCopilotPollersRejectAPositionThatIsNotTheirs(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	backends := buildCopilotEventBackends(func(context.Context) (*gogithub.Client, error) { return client, nil }, 0)

	f.set(copilotTaskURL, copilotTaskBody("idle", "2026-12-01T10:00:00Z", []string{copilotSession("s1", "idle", "")}, copilotPull(5, "PR_a")))
	f.set("/agents/repos/fixture/widgets/automations", `{"automations":[]}`)
	f.set("/agents/repos/fixture/widgets/automations/a1", copilotAutomationUpdated("a1", "2026-12-01T10:01:00Z"))
	f.set("/agents/repos/fixture/widgets/automations/a1/revisions", copilotRevisionBody("a1", 1))
	f.set("/repos/fixture/widgets/issues/7", `{"number":7}`)
	f.set("/repos/fixture/widgets/issues/7/timeline", `[]`)
	f.set("/repos/fixture/widgets/pulls/9/reviews", `[]`)

	for _, tc := range []struct {
		contract *events.Contract
		args     string
	}{
		{CopilotTaskUpdatedContract, `{"task_id":"` + copilotTask + `"}`},
		{CopilotTaskCompletedContract, `{"task_id":"` + copilotTask + `"}`},
		{CopilotSessionCompletedContract, `{"task_id":"` + copilotTask + `"}`},
		{CopilotTaskPullRequestOpenedContract, `{"task_id":"` + copilotTask + `"}`},
		{CopilotSessionActivityContract, `{"task_id":"` + copilotTask + `","session_id":"s1"}`},
		{CopilotIssuePullRequestOpenedContract, `{"owner":"fixture","repo":"widgets","issue_number":7}`},
		{CopilotCodeReviewCompletedContract, `{"owner":"fixture","repo":"widgets","pull_number":9}`},
		{CopilotAutomationCreatedContract, `{"owner":"fixture","repo":"widgets"}`},
		{CopilotAutomationChangedContract, `{"owner":"fixture","repo":"widgets","automation_id":"a1"}`},
	} {
		name := tc.contract.Definition.Name
		sub, err := tc.contract.Subscribe(json.RawMessage(tc.args))
		require.NoError(t, err, name)
		poller := backends[name].Poller
		require.NotNil(t, poller, name)

		_, err = poller.Poll(context.Background(), sub, events.PollRequest{State: json.RawMessage(`"not a position"`), MaxEvents: 1})
		requireCopilotEventError(t, err, int64(jsonrpc.CodeInvalidParams))
	}
}

func TestCopilotTaskUpdatedMaxAgeDropsOldStates(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)

	f.set(copilotTaskURL, copilotTaskBody("in_progress", "2020-12-01T10:00:00Z", nil))
	sub := subscribe(t, reg, EventCopilotTaskUpdated, copilotTaskArgs(copilotTask))
	f.set(copilotTaskURL, copilotTaskBody("idle", "2020-12-01T10:05:00Z", nil))
	out := sub.poll(0, time.Hour)
	assert.Empty(t, out.Events)
	assert.True(t, out.Truncated, "the dropped state is reported as a gap")
}

func copilotAutomationFixture(id, createdAt string) string {
	return fmt.Sprintf(`{"id":%q,"name":"n","enabled":true,"state":"enabled","type":"shared","created_at":%q,"updated_at":%q}`, id, createdAt, createdAt)
}

func TestCopilotAutomationCreatedReportsNewAutomationsOnly(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	list := "/agents/repos/fixture/widgets/automations"

	f.set(list, `{"automations":[`+copilotAutomationFixture("a1", "2026-12-01T10:00:00Z")+`],"total_count":1}`)
	sub := subscribe(t, reg, EventCopilotAutomationCreated, copilotRepoArgs())
	assert.Empty(t, sub.poll(0, 0).Events)

	f.set(list, `{"automations":[`+copilotAutomationFixture("a3", "2026-12-01T12:00:00Z")+`,`+copilotAutomationFixture("a1", "2026-12-01T10:00:00Z")+`,`+copilotAutomationFixture("a2", "2026-12-01T11:00:00Z")+`],"total_count":3}`)
	out := sub.poll(0, 0)
	assert.Equal(t, []string{"automation:a2:created", "automation:a3:created"}, ids(out.Events), "oldest first")
	assert.Equal(t, time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC), out.Events[0].Timestamp)
	assert.Empty(t, sub.poll(0, 0).Events)

	// An automation that is deleted is not a creation, and does not disturb what follows.
	f.set(list, `{"automations":[`+copilotAutomationFixture("a3", "2026-12-01T12:00:00Z")+`],"total_count":1}`)
	assert.Empty(t, sub.poll(0, 0).Events)
	f.set(list, `{"automations":[`+copilotAutomationFixture("a4", "2026-12-01T13:00:00Z")+`,`+copilotAutomationFixture("a3", "2026-12-01T12:00:00Z")+`],"total_count":2}`)
	assert.Equal(t, []string{"automation:a4:created"}, ids(sub.poll(0, 0).Events))
}

func TestCopilotAutomationCreatedDrainsAndPagesThroughALargeRepository(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	list := "/agents/repos/fixture/widgets/automations"

	page := func(from, to int) string {
		var items []string
		for i := from; i < to; i++ {
			items = append(items, copilotAutomationFixture(fmt.Sprintf("old-%d", i), time.Date(2026, 1, 1, 0, i, 0, 0, time.UTC).Format(time.RFC3339)))
		}
		return `{"automations":[` + strings.Join(items, ",") + `]}`
	}
	f.set(list+"#page=1", page(0, 100))
	f.set(list+"#page=2", page(100, 105))
	sub := subscribe(t, reg, EventCopilotAutomationCreated, copilotRepoArgs())
	assert.Empty(t, sub.poll(0, 0).Events)

	f.set(list+"#page=2", `{"automations":[`+copilotAutomationFixture("late", "2026-12-01T10:00:00Z")+`,`+copilotAutomationFixture("later", "2026-12-01T11:00:00Z")+`]}`)
	out := sub.poll(1, 0)
	assert.Equal(t, []string{"automation:late:created"}, ids(out.Events))
	assert.True(t, out.HasMore)
	out = sub.poll(1, 0)
	assert.Equal(t, []string{"automation:later:created"}, ids(out.Events))
	assert.False(t, out.HasMore)
}

func copilotRevisionBody(automationID string, numbers ...int) string {
	var items []string
	for _, n := range numbers {
		kind := "edited"
		if n == 1 {
			kind = "created"
		}
		items = append(items, fmt.Sprintf(`{"id":"rev-%d","automation_id":%q,"change_type":%q,"changed_at":"2026-12-01T10:%02d:00Z","revision_number":%d}`, n, automationID, kind, n, n))
	}
	return `{"revisions":[` + strings.Join(items, ",") + `]}`
}

func copilotAutomationUpdated(id, updatedAt string) string {
	return fmt.Sprintf(`{"id":%q,"name":"n","state":"enabled","created_at":"2026-12-01T09:00:00Z","updated_at":%q}`, id, updatedAt)
}

func TestCopilotAutomationChangedReportsEachEditAndTheDeletion(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	one := "/agents/repos/fixture/widgets/automations/a1"
	list := "/agents/repos/fixture/widgets/automations"

	f.set(one, copilotAutomationUpdated("a1", "2026-12-01T10:02:00Z"))
	f.set(one+"/revisions", copilotRevisionBody("a1", 2, 1))
	sub := subscribe(t, reg, EventCopilotAutomationChanged, copilotAutomationArgs("a1"))

	// Quiet polls cost one request and read no revisions.
	f.take()
	assert.Empty(t, sub.poll(0, 0).Events)
	assert.Equal(t, []string{one + "?"}, f.take())

	// Two edits between polls are two occurrences, oldest first.
	f.set(one, copilotAutomationUpdated("a1", "2026-12-01T10:04:00Z"))
	f.set(one+"/revisions", copilotRevisionBody("a1", 4, 3, 2, 1))
	out := sub.poll(0, 0)
	assert.Equal(t, []string{"automation:a1:revision:3", "automation:a1:revision:4"}, ids(out.Events))
	assert.JSONEq(t, `{"automation_id":"a1","action":"edited","revision_number":3}`, copilotPayloads(t, out.Events)[0])
	assert.Empty(t, sub.poll(0, 0).Events)

	f.take()
	f.remove(one)
	f.set(list, `{"automations":[],"total_count":0}`)
	out = sub.poll(0, 0)
	assert.Equal(t, []string{"automation:a1:deleted"}, ids(out.Events))
	assert.JSONEq(t, `{"automation_id":"a1","action":"deleted"}`, copilotPayloads(t, out.Events)[0])

	f.take()
	assert.Empty(t, sub.poll(0, 0).Events)
	assert.Empty(t, f.take(), "once reported, a deletion is not looked for again")
}

func TestCopilotAutomationChangedDrainsABacklog(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	one := "/agents/repos/fixture/widgets/automations/a1"

	f.set(one, copilotAutomationUpdated("a1", "2026-12-01T10:01:00Z"))
	f.set(one+"/revisions", copilotRevisionBody("a1", 1))
	sub := subscribe(t, reg, EventCopilotAutomationChanged, copilotAutomationArgs("a1"))

	f.set(one, copilotAutomationUpdated("a1", "2026-12-01T10:05:00Z"))
	f.set(one+"/revisions", copilotRevisionBody("a1", 5, 4, 3, 2, 1))
	out := sub.poll(2, 0)
	assert.Equal(t, []string{"automation:a1:revision:2", "automation:a1:revision:3"}, ids(out.Events))
	assert.True(t, out.HasMore)
	out = sub.poll(10, 0)
	assert.Equal(t, []string{"automation:a1:revision:4", "automation:a1:revision:5"}, ids(out.Events))
	assert.False(t, out.HasMore)
}

func TestCopilotAutomationChangedFollowsTheRevisionCursor(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	one := "/agents/repos/fixture/widgets/automations/a1"

	f.set(one, copilotAutomationUpdated("a1", "2026-12-01T10:01:00Z"))
	f.set(one+"/revisions", copilotRevisionBody("a1", 1))
	sub := subscribe(t, reg, EventCopilotAutomationChanged, copilotAutomationArgs("a1"))

	f.set(one, copilotAutomationUpdated("a1", "2026-12-01T10:05:00Z"))
	f.setLinked(one+"/revisions", copilotRevisionBody("a1", 5, 4), `<`+one+`/revisions?cursor=rev_3>; rel="next"`)
	f.set(one+"/revisions#cursor=rev_3", copilotRevisionBody("a1", 3, 2, 1))
	out := sub.poll(0, 0)
	assert.Equal(t, []string{
		"automation:a1:revision:2", "automation:a1:revision:3", "automation:a1:revision:4", "automation:a1:revision:5",
	}, ids(out.Events))
}

func TestCopilotAutomationChangedRefusesWhatCannotBeWatched(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	one := "/agents/repos/fixture/widgets/automations/a1"
	raw, err := json.Marshal(copilotAutomationArgs("a1"))
	require.NoError(t, err)

	_, err = reg.Poll(context.Background(), events.PollParams{Name: EventCopilotAutomationChanged, Arguments: raw})
	requireCopilotEventError(t, err, events.CodeNotFound) // an automation that never existed is not found

	f.set(one, copilotAutomationUpdated("a1", "2026-12-01T10:01:00Z"))
	f.set(one+"/revisions", copilotRevisionBody("a1", 1))
	sub := subscribe(t, reg, EventCopilotAutomationChanged, copilotAutomationArgs("a1"))

	// A repository that can no longer be read is an access problem, not a deletion.
	f.remove(one)
	f.fail("/agents/repos/fixture/widgets/automations", http.StatusNotFound)
	_, err = sub.pollErr(0, 0)
	requireCopilotEventError(t, err, events.CodeNotFound)
	f.fail("/agents/repos/fixture/widgets/automations", http.StatusForbidden)
	_, err = sub.pollErr(0, 0)
	requireCopilotEventError(t, err, events.CodeForbidden)
}

func copilotTimelineFixture(event string, number int, login, userType, repo string, pull bool, at string) string {
	pullField := ""
	if pull {
		pullField = `,"pull_request":{"url":"https://example.test/pull"}`
	}
	return fmt.Sprintf(`{"event":%q,"created_at":%q,"source":{"type":"issue","issue":{"number":%d%s,"user":{"login":%q,"type":%q},"repository":{"full_name":%q}}}}`,
		event, at, number, pullField, login, userType, repo)
}

func TestCopilotIssuePullRequestOpenedReportsOnlyThePullRequestsCopilotOpens(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	issue := "/repos/fixture/widgets/issues/7"
	timeline := issue + "/timeline"

	f.set(issue, `{"number":7}`)
	f.set(timeline, `[`+copilotTimelineFixture("cross-referenced", 20, "Copilot", "Bot", "fixture/widgets", true, "2026-12-01T09:00:00Z")+`]`)
	sub := subscribe(t, reg, EventCopilotIssuePullRequestOpened, issueArgs(7))

	f.set(timeline, `[`+strings.Join([]string{
		copilotTimelineFixture("cross-referenced", 20, "Copilot", "Bot", "fixture/widgets", true, "2026-12-01T09:00:00Z"),
		copilotTimelineFixture("labeled", 0, "", "", "", false, "2026-12-01T10:00:00Z"),
		copilotTimelineFixture("cross-referenced", 21, "octocat", "User", "fixture/widgets", true, "2026-12-01T10:01:00Z"),
		copilotTimelineFixture("cross-referenced", 22, "Copilot", "Bot", "fixture/widgets", false, "2026-12-01T10:02:00Z"),
		copilotTimelineFixture("cross-referenced", 23, "Copilot", "Bot", "fixture/elsewhere", true, "2026-12-01T10:03:00Z"),
		copilotTimelineFixture("cross-referenced", 24, "Copilot", "User", "fixture/widgets", true, "2026-12-01T10:04:00Z"),
		copilotTimelineFixture("cross-referenced", 25, "Copilot", "Bot", "Fixture/Widgets", true, "2026-12-01T10:05:00Z"),
		copilotTimelineFixture("cross-referenced", 25, "Copilot", "Bot", "Fixture/Widgets", true, "2026-12-01T10:06:00Z"),
	}, ",")+`]`)
	out := sub.poll(0, 0)
	assert.Equal(t, []string{"copilot-pr:fixture/widgets#7:25"}, ids(out.Events), "a pull request cross-referenced twice is reported once")
	assert.JSONEq(t, `{"issue_number":7,"pull_number":25}`, copilotPayloads(t, out.Events)[0])
	assert.Equal(t, time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC), out.Events[0].Timestamp)
	assert.Empty(t, sub.poll(0, 0).Events)
}

// copilotAgentTimelineFixture is a cross-reference as the timeline of an issue
// reports a pull request the Copilot coding agent opened for a person: the
// pull request is authored by the person who assigned the work, so only the app
// it was made through identifies the agent.
func copilotAgentTimelineFixture(number int, assignee, slug, repo string, pull bool, at string) string {
	pullField := ""
	if pull {
		pullField = `,"pull_request":{"url":"https://example.test/pull"}`
	}
	return fmt.Sprintf(`{"event":"cross-referenced","created_at":%q,"actor":{"login":%q,"type":"User"},"source":{"type":"issue","issue":{"number":%d%s,"user":{"login":%q,"type":"User"},"performed_via_github_app":{"id":1143301,"slug":%q,"name":"Copilot SWE Agent","owner":{"login":"github"}},"repository":{"full_name":%q}}}}`,
		at, assignee, number, pullField, assignee, slug, repo)
}

func TestCopilotIssuePullRequestOpenedRecognisesTheAgentByTheAppItWorksThrough(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	issue := "/repos/fixture/widgets/issues/7"
	timeline := issue + "/timeline"

	f.set(issue, `{"number":7}`)
	f.set(timeline, `[`+copilotAgentTimelineFixture(39, "octocat", "copilot-swe-agent", "fixture/widgets", true, "2026-12-01T09:00:00Z")+`]`)
	sub := subscribe(t, reg, EventCopilotIssuePullRequestOpened, issueArgs(7))

	f.set(timeline, `[`+strings.Join([]string{
		copilotAgentTimelineFixture(39, "octocat", "copilot-swe-agent", "fixture/widgets", true, "2026-12-01T09:00:00Z"),
		copilotAgentTimelineFixture(40, "octocat", "copilot-swe-agent", "fixture/widgets", true, "2026-12-01T10:00:00Z"),
		copilotAgentTimelineFixture(41, "octocat", "dependabot", "fixture/widgets", true, "2026-12-01T10:01:00Z"),
		copilotAgentTimelineFixture(42, "octocat", "copilot-swe-agent-clone", "fixture/widgets", true, "2026-12-01T10:02:00Z"),
		copilotAgentTimelineFixture(43, "octocat", "copilot-swe-agent", "fixture/widgets", false, "2026-12-01T10:03:00Z"),
		copilotAgentTimelineFixture(44, "octocat", "copilot-swe-agent", "fixture/elsewhere", true, "2026-12-01T10:04:00Z"),
		copilotTimelineFixture("cross-referenced", 45, "octocat", "User", "fixture/widgets", true, "2026-12-01T10:05:00Z"),
		copilotTimelineFixture("cross-referenced", 46, "Copilot", "Bot", "fixture/widgets", true, "2026-12-01T10:06:00Z"),
	}, ",")+`]`)
	out := sub.poll(0, 0)
	assert.Equal(t, []string{"copilot-pr:fixture/widgets#7:40", "copilot-pr:fixture/widgets#7:46"}, ids(out.Events),
		"the agent's pull request is found by its app, and nothing else that references the issue is")
	assert.JSONEq(t, `{"issue_number":7,"pull_number":40}`, copilotPayloads(t, out.Events)[0])
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestCopilotIssuePullRequestOpenedReadsOnlyTheEndOfALongTimeline(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	issue := "/repos/fixture/widgets/issues/7"
	timeline := issue + "/timeline"
	link := func(next, last int) string {
		return fmt.Sprintf(`<%s?page=%d&per_page=100>; rel="next", <%s?page=%d&per_page=100>; rel="last"`, timeline, next, timeline, last)
	}

	f.set(issue, `{"number":7}`)
	f.setLinked(timeline, `[]`, link(2, 3))
	f.setLinked(timeline+"#page=2", `[`+copilotTimelineFixture("cross-referenced", 20, "Copilot", "Bot", "fixture/widgets", true, "2026-12-01T09:00:00Z")+`]`, link(3, 3))
	f.set(timeline+"#page=3", `[`+copilotTimelineFixture("cross-referenced", 21, "Copilot", "Bot", "fixture/widgets", true, "2026-12-01T09:30:00Z")+`]`)
	f.take()
	sub := subscribe(t, reg, EventCopilotIssuePullRequestOpened, issueArgs(7))
	assert.NotContains(t, strings.Join(f.take(), " "), "page=1&per_page=100&page=1")

	f.set(timeline+"#page=3", `[`+strings.Join([]string{
		copilotTimelineFixture("cross-referenced", 21, "Copilot", "Bot", "fixture/widgets", true, "2026-12-01T09:30:00Z"),
		copilotTimelineFixture("cross-referenced", 30, "Copilot", "Bot", "fixture/widgets", true, "2026-12-01T10:00:00Z"),
	}, ",")+`]`)
	f.take()
	out := sub.poll(0, 0)
	assert.Equal(t, []string{"copilot-pr:fixture/widgets#7:30"}, ids(out.Events))
	for _, request := range f.take() {
		assert.NotContains(t, request, "page=1&", "the first pages are not read again")
	}
}

func TestCopilotIssuePullRequestOpenedRefusesPullRequestsAndMissingIssues(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	raw, err := json.Marshal(issueArgs(7))
	require.NoError(t, err)

	_, err = reg.Poll(context.Background(), events.PollParams{Name: EventCopilotIssuePullRequestOpened, Arguments: raw})
	requireCopilotEventError(t, err, events.CodeNotFound)

	f.set("/repos/fixture/widgets/issues/7", `{"number":7,"pull_request":{"url":"https://example.test/pull"}}`)
	f.set("/repos/fixture/widgets/issues/7/timeline", `[]`)
	_, err = reg.Poll(context.Background(), events.PollParams{Name: EventCopilotIssuePullRequestOpened, Arguments: raw})
	requireCopilotEventError(t, err, events.CodeNotFound)
}

func TestCopilotPollsRevalidateWithETags(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	issue := "/repos/fixture/widgets/issues/7"
	timeline := issue + "/timeline"

	f.setETag(issue, `{"number":7}`)
	f.setETag(timeline, `[]`)
	sub := subscribe(t, reg, EventCopilotIssuePullRequestOpened, issueArgs(7))
	before := f.revalidations()
	for range 3 {
		assert.Empty(t, sub.poll(0, 0).Events, "a 304 leaves the position where it was")
	}
	assert.Equal(t, before+6, f.revalidations(), "the issue and its timeline are both revalidated on every poll")

	// A changed resource is read in full again, and the new body is used.
	f.setETag(timeline, `[`+copilotTimelineFixture("cross-referenced", 9, "Copilot", "Bot", "fixture/widgets", true, "2026-12-01T10:00:00Z")+`]`)
	assert.Equal(t, []string{"copilot-pr:fixture/widgets#7:9"}, ids(sub.poll(0, 0).Events))
}

func copilotReviewBody(id int64, login, userType, state, at string) string {
	return fmt.Sprintf(`{"id":%d,"state":%q,"submitted_at":%q,"user":{"login":%q,"type":%q}}`, id, state, at, login, userType)
}

func TestCopilotCodeReviewCompletedReportsOnlyCopilotReviews(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	reviews := "/repos/fixture/widgets/pulls/9/reviews"

	f.set(reviews, `[`+copilotReviewBody(100, "copilot-pull-request-reviewer[bot]", "Bot", "COMMENTED", "2026-12-01T09:00:00Z")+`]`)
	sub := subscribe(t, reg, EventCopilotCodeReviewCompleted, map[string]any{"owner": "fixture", "repo": "widgets", "pull_number": 9})

	f.set(reviews, `[`+strings.Join([]string{
		copilotReviewBody(100, "copilot-pull-request-reviewer[bot]", "Bot", "COMMENTED", "2026-12-01T09:00:00Z"),
		copilotReviewBody(101, "octocat", "User", "APPROVED", "2026-12-01T10:00:00Z"),
		copilotReviewBody(102, "octocat", "User", "PENDING", "2026-12-01T10:01:00Z"),
		copilotReviewBody(103, "impostor", "User", "COMMENTED", "2026-12-01T10:02:00Z"),
		copilotReviewBody(104, "copilot-pull-request-reviewer[bot]", "Bot", "COMMENTED", "2026-12-01T10:03:00Z"),
	}, ",")+`]`)
	out := sub.poll(0, 0)
	assert.Equal(t, []string{"copilot-review:104"}, ids(out.Events))
	assert.JSONEq(t, `{"pull_number":9,"review_id":104,"state":"COMMENTED"}`, copilotPayloads(t, out.Events)[0])
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestCopilotCodeReviewCompletedFollowsPagesAndHonoursMaxEvents(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	reviews := "/repos/fixture/widgets/pulls/9/reviews"
	link := func(next, last int) string {
		return fmt.Sprintf(`<%s?page=%d&per_page=100>; rel="next", <%s?page=%d&per_page=100>; rel="last"`, reviews, next, reviews, last)
	}
	copilot := func(id int64) string {
		return copilotReviewBody(id, "copilot-pull-request-reviewer[bot]", "Bot", "COMMENTED", fmt.Sprintf("2026-12-01T10:%02d:00Z", id%60))
	}

	f.setLinked(reviews, `[`+copilot(1)+`]`, link(2, 2))
	f.set(reviews+"#page=2", `[`+copilot(2)+`]`)
	sub := subscribe(t, reg, EventCopilotCodeReviewCompleted, map[string]any{"owner": "fixture", "repo": "widgets", "pull_number": 9})

	f.set(reviews+"#page=2", `[`+copilot(2)+`,`+copilot(3)+`,`+copilot(4)+`]`)
	out := sub.poll(2, 0)
	assert.Equal(t, []string{"copilot-review:3", "copilot-review:4"}, ids(out.Events))
	assert.False(t, out.HasMore)

	f.set(reviews+"#page=2", `[`+copilot(2)+`,`+copilot(3)+`,`+copilot(4)+`,`+copilot(5)+`,`+copilot(6)+`]`)
	out = sub.poll(1, 0)
	assert.Equal(t, []string{"copilot-review:5"}, ids(out.Events))
	assert.True(t, out.HasMore)
	assert.Equal(t, []string{"copilot-review:6"}, ids(sub.poll(1, 0).Events))
}

func TestCopilotCachesAreNotSharedBetweenCallers(t *testing.T) {
	t.Parallel()
	type callerKey struct{}
	f, _ := newCopilotFake(t)
	clients := map[string]*gogithub.Client{"owner": f.clientFor("owner"), "stranger": f.clientFor("stranger")}
	// One set of backends serves both callers on one API host, as a host that
	// keeps its backends between requests would.
	backends := buildCopilotEventBackends(func(ctx context.Context) (*gogithub.Client, error) {
		caller, _ := ctx.Value(callerKey{}).(string)
		return clients[caller], nil
	}, time.Minute)
	reg, err := NewEventsRegistry(backends, EventAccess{ToolConfigured: func(string) bool { return true }})
	require.NoError(t, err)
	as := func(caller string) context.Context {
		return context.WithValue(context.Background(), callerKey{}, caller)
	}

	t.Run("a task one caller can read is not served to another", func(t *testing.T) {
		f.set("owner|"+copilotTaskURL, copilotTaskBody("in_progress", "2026-12-01T10:00:00Z", []string{copilotSession("s1", "in_progress", "")}))
		raw, err := json.Marshal(copilotTaskArgs(copilotTask))
		require.NoError(t, err)
		_, err = reg.Poll(as("owner"), events.PollParams{Name: EventCopilotTaskUpdated, Arguments: raw})
		require.NoError(t, err)
		f.take()

		_, err = reg.Poll(as("stranger"), events.PollParams{Name: EventCopilotTaskUpdated, Arguments: raw})
		requireCopilotEventError(t, err, events.CodeNotFound)
		assert.Len(t, f.take(), 1, "the second caller's own read is made, not answered from the first")
	})

	t.Run("a validator one caller was given is not used for another", func(t *testing.T) {
		issue := "/repos/fixture/widgets/issues/7"
		f.set(issue, `{"number":7}`)
		// Both callers are given the same ETag for different timelines, so a body
		// remembered for the first would answer the second one's 304.
		f.setETagged("owner|"+issue+"/timeline", `[]`, `"same"`)
		f.setETagged("stranger|"+issue+"/timeline", `[`+copilotTimelineFixture("cross-referenced", 10, "Copilot", "Bot", "fixture/widgets", true, "2026-12-01T10:00:00Z")+`]`, `"same"`)
		raw, err := json.Marshal(issueArgs(7))
		require.NoError(t, err)

		first, err := reg.Poll(as("owner"), events.PollParams{Name: EventCopilotIssuePullRequestOpened, Arguments: raw})
		require.NoError(t, err)
		second, err := reg.Poll(as("stranger"), events.PollParams{Name: EventCopilotIssuePullRequestOpened, Arguments: raw, Cursor: &first.Cursor})
		require.NoError(t, err)
		assert.Equal(t, []string{"copilot-pr:fixture/widgets#7:10"}, ids(second.Events))
	})
}

func TestCopilotAutomationCreatedKeepsAutomationsThatShareAMoment(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	list := "/agents/repos/fixture/widgets/automations"
	const moment = "2026-12-01T10:00:00Z"
	listing := func(items ...string) string { return `{"automations":[` + strings.Join(items, ",") + `]}` }
	earlier := copilotAutomationFixture("a1", "2026-12-01T09:00:00Z")

	f.set(list, listing(earlier, copilotAutomationFixture("x", moment)))
	sub := subscribe(t, reg, EventCopilotAutomationCreated, copilotRepoArgs())
	assert.Empty(t, sub.poll(0, 0).Events, "an automation that already shared the newest moment is not new")

	// Two are created in the same second, and the batch ends between them.
	f.set(list, listing(earlier, copilotAutomationFixture("z", moment), copilotAutomationFixture("x", moment), copilotAutomationFixture("y", moment)))
	out := sub.poll(1, 0)
	assert.Equal(t, []string{"automation:y:created"}, ids(out.Events), "ties are delivered in a fixed order")
	assert.True(t, out.HasMore)
	out = sub.poll(1, 0)
	assert.Equal(t, []string{"automation:z:created"}, ids(out.Events))
	assert.False(t, out.HasMore)
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestCopilotIssuePullRequestOpenedRefusesMoreThanItCanFollow(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	issue := "/repos/fixture/widgets/issues/7"
	refs := func(to int) string {
		var entries []string
		for n := 1; n <= to; n++ {
			entries = append(entries, copilotTimelineFixture("cross-referenced", n, "Copilot", "Bot", "fixture/widgets", true, fmt.Sprintf("2026-12-01T10:%02d:00Z", n)))
		}
		return `[` + strings.Join(entries, ",") + `]`
	}
	f.set(issue, `{"number":7}`)
	raw, err := json.Marshal(issueArgs(7))
	require.NoError(t, err)

	f.set(issue+"/timeline", refs(maxCopilotSeenPullRequests+1))
	_, err = reg.Poll(context.Background(), events.PollParams{Name: EventCopilotIssuePullRequestOpened, Arguments: raw})
	requireCopilotEventError(t, err, events.CodeResourceExhausted)

	f.set(issue+"/timeline", refs(maxCopilotSeenPullRequests))
	full := subscribe(t, reg, EventCopilotIssuePullRequestOpened, issueArgs(7))
	for range 3 {
		assert.Empty(t, full.poll(1, 0).Events, "a pull request already known is not reported again")
	}
	f.set(issue+"/timeline", refs(maxCopilotSeenPullRequests+1))
	_, err = full.pollErr(1, 0)
	requireCopilotEventError(t, err, events.CodeResourceExhausted)

	// What fits is delivered before the one that does not is refused.
	f.set(issue+"/timeline", refs(maxCopilotSeenPullRequests-1))
	nearly := subscribe(t, reg, EventCopilotIssuePullRequestOpened, issueArgs(7))
	f.set(issue+"/timeline", refs(maxCopilotSeenPullRequests+1))
	out := nearly.poll(5, 0)
	assert.Equal(t, []string{fmt.Sprintf("copilot-pr:fixture/widgets#7:%d", maxCopilotSeenPullRequests)}, ids(out.Events))
	assert.True(t, out.HasMore)
	_, err = nearly.pollErr(5, 0)
	requireCopilotEventError(t, err, events.CodeResourceExhausted)
}

func TestCopilotCodeReviewCompletedWaitsForAPendingCopilotReview(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	reviews := "/repos/fixture/widgets/pulls/9/reviews"
	bot := "copilot-pull-request-reviewer[bot]"
	list := func(items ...string) string { return `[` + strings.Join(items, ",") + `]` }

	f.set(reviews, list(copilotReviewBody(100, bot, "Bot", "COMMENTED", "2026-12-01T09:00:00Z")))
	sub := subscribe(t, reg, EventCopilotCodeReviewCompleted, map[string]any{"owner": "fixture", "repo": "widgets", "pull_number": 9})

	// A pending review keeps its ID when it is submitted, so the position stays
	// before it and the review submitted after it waits.
	f.set(reviews, list(
		copilotReviewBody(100, bot, "Bot", "COMMENTED", "2026-12-01T09:00:00Z"),
		copilotReviewBody(102, bot, "Bot", "PENDING", "2026-12-01T10:02:00Z"),
		copilotReviewBody(103, bot, "Bot", "COMMENTED", "2026-12-01T10:03:00Z")))
	assert.Empty(t, sub.poll(0, 0).Events)
	assert.Empty(t, sub.poll(0, 0).Events)

	f.set(reviews, list(
		copilotReviewBody(100, bot, "Bot", "COMMENTED", "2026-12-01T09:00:00Z"),
		copilotReviewBody(102, bot, "Bot", "COMMENTED", "2026-12-01T10:04:00Z"),
		copilotReviewBody(103, bot, "Bot", "COMMENTED", "2026-12-01T10:03:00Z")))
	assert.Equal(t, []string{"copilot-review:102", "copilot-review:103"}, ids(sub.poll(0, 0).Events))
	assert.Empty(t, sub.poll(0, 0).Events)

	// Someone else's pending review has nothing to do with Copilot's.
	f.set(reviews, list(
		copilotReviewBody(103, bot, "Bot", "COMMENTED", "2026-12-01T10:03:00Z"),
		copilotReviewBody(104, "octocat", "User", "PENDING", "2026-12-01T10:05:00Z"),
		copilotReviewBody(105, bot, "Bot", "COMMENTED", "2026-12-01T10:06:00Z")))
	assert.Equal(t, []string{"copilot-review:105"}, ids(sub.poll(0, 0).Events))
}

func TestCopilotTaskPullRequestOpenedRefusesMoreThanItCanFollow(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)
	reg := copilotRegistry(t, client, 0)
	body := func(pulls int) string {
		artifacts := []string{copilotBranch}
		for i := 1; i <= pulls; i++ {
			artifacts = append(artifacts, copilotPull(int64(i), fmt.Sprintf("PR_%d", i)))
		}
		return copilotTaskBody("in_progress", "2026-12-01T10:00:00Z", nil, artifacts...)
	}
	raw, err := json.Marshal(copilotTaskArgs(copilotTask))
	require.NoError(t, err)

	f.set(copilotTaskURL, body(maxCopilotTaskPullRequests+1))
	_, err = reg.Poll(context.Background(), events.PollParams{Name: EventCopilotTaskPullRequestOpened, Arguments: raw})
	requireCopilotEventError(t, err, events.CodeResourceExhausted)

	f.set(copilotTaskURL, body(maxCopilotTaskPullRequests))
	sub := subscribe(t, reg, EventCopilotTaskPullRequestOpened, copilotTaskArgs(copilotTask))
	for range 3 {
		assert.Empty(t, sub.poll(1, 0).Events, "a pull request already known is not reported again")
	}
	f.set(copilotTaskURL, body(maxCopilotTaskPullRequests+1))
	_, err = sub.pollErr(1, 0)
	requireCopilotEventError(t, err, events.CodeResourceExhausted)
}

func TestCopilotEventsFollowTheirToolsOverMCP(t *testing.T) {
	t.Parallel()
	f, client := newCopilotFake(t)

	automationFlags := []string{FeatureFlagEvents, FeatureFlagAgentAutomations}
	taskAndAutomation := []string{
		EventCopilotTaskUpdated, EventCopilotTaskCompleted, EventCopilotTaskPullRequestOpened,
		EventCopilotSessionActivity, EventCopilotSessionCompleted, EventCopilotAutomationCreated, EventCopilotAutomationChanged,
	}
	issueEvent := []string{EventCopilotIssuePullRequestOpened}
	reviewEvent := []string{EventCopilotCodeReviewCompleted}
	githubEvents := append(slices.Clone(issueEvent), reviewEvent...)
	allEvents := append(slices.Clone(taskAndAutomation), githubEvents...)
	readers := []string{"issues", "pull_requests"}
	type tuning = func(*MCPServerConfig, *inventory.Builder)
	exclude := func(tools ...string) tuning {
		return func(_ *MCPServerConfig, b *inventory.Builder) { b.WithExcludeTools(tools) }
	}
	tests := []struct {
		name     string
		flags    []string
		toolsets []string
		lockdown bool
		tune     tuning
		want     []string
	}{
		{name: "events off", flags: []string{FeatureFlagAgentAutomations}, toolsets: []string{"copilot", "copilot_automations", "issues", "pull_requests"}},
		{name: "automation tools are off without their flag", flags: []string{FeatureFlagEvents}, toolsets: []string{"copilot_automations"}},
		{name: "the copilot toolset reads neither issues nor reviews", flags: []string{FeatureFlagEvents}, toolsets: []string{"copilot"}},
		{name: "issues toolset", flags: []string{FeatureFlagEvents}, toolsets: []string{"issues"}, want: issueEvent},
		{name: "pull requests toolset", flags: []string{FeatureFlagEvents}, toolsets: []string{"pull_requests"}, want: reviewEvent},
		{name: "issues and pull requests", flags: []string{FeatureFlagEvents}, toolsets: readers, want: githubEvents},
		{name: "automation toolset", flags: automationFlags, toolsets: []string{"copilot_automations"}, want: taskAndAutomation},
		{name: "everything", flags: automationFlags, toolsets: append([]string{"copilot", "copilot_automations"}, readers...), want: allEvents},
		{
			name: "read-only mode offers every event, as every reader is a read", flags: automationFlags,
			toolsets: append([]string{"copilot", "copilot_automations"}, readers...), want: allEvents,
			tune: func(_ *MCPServerConfig, b *inventory.Builder) { b.WithReadOnly(true) },
		},
		{
			name: "lockdown withholds the events that read what lockdown restricts", flags: automationFlags,
			toolsets: append([]string{"copilot_automations"}, readers...), lockdown: true, want: taskAndAutomation,
		},
		{
			name: "granular tools still read issues and pull requests", flags: []string{FeatureFlagEvents, FeatureFlagIssuesGranular, FeatureFlagPullRequestsGranular},
			toolsets: readers, want: githubEvents,
		},
		{name: "excluding issue_read withdraws the issue event", flags: []string{FeatureFlagEvents}, toolsets: readers, tune: exclude("issue_read"), want: reviewEvent},
		{name: "excluding pull_request_read withdraws the review event", flags: []string{FeatureFlagEvents}, toolsets: readers, tune: exclude("pull_request_read"), want: issueEvent},
		{name: "excluding a tool that starts the work changes nothing", flags: []string{FeatureFlagEvents}, toolsets: append([]string{"copilot"}, readers...), tune: exclude("assign_copilot_to_issue", "request_copilot_review"), want: githubEvents},
		{
			name: "an allowlist naming the readers offers their events", flags: []string{FeatureFlagEvents}, toolsets: []string{},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) {
				b.WithTools([]string{"issue_read", "pull_request_read"})
			},
			want: githubEvents,
		},
		{
			name: "an allowlist naming only the tools that start the work offers nothing", flags: []string{FeatureFlagEvents}, toolsets: []string{},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) {
				b.WithTools([]string{"assign_copilot_to_issue", "request_copilot_review"})
			},
		},
		{
			name: "token scope filtering follows the readers", flags: []string{FeatureFlagEvents}, toolsets: readers,
			tune: func(_ *MCPServerConfig, b *inventory.Builder) { b.WithFilter(CreateToolScopeFilter([]string{"gist"})) },
			want: githubEvents,
		},
	}
	for _, tc := range tests {
		for _, method := range []string{"", "server/discover", "events/list", "events/poll"} {
			t.Run(tc.name+"/"+method, func(t *testing.T) {
				t.Parallel()
				session := newEventsServer(t, client, eventsServerOptions{flags: tc.flags, toolsets: tc.toolsets, lockdown: tc.lockdown, tune: tc.tune, method: method})
				listed := listedEvents(t, session)
				assert.ElementsMatch(t, tc.want, onlyCopilotEvents(listed), "availability does not depend on how the request narrows the inventory")
				if tc.want == nil && len(withoutCopilotEvents(listed)) == 0 {
					assert.False(t, advertisesEvents(session), "nothing is advertised when nothing can be served")
				}
			})
		}
	}

	t.Run("a poll runs end to end", func(t *testing.T) {
		f.set(copilotTaskURL, copilotTaskBody("in_progress", "2026-12-01T10:00:00Z", []string{copilotSession("s1", "in_progress", "")}))
		session := newEventsServer(t, client, eventsServerOptions{flags: automationFlags, toolsets: []string{"copilot_automations"}})
		args, err := json.Marshal(copilotTaskArgs(copilotTask))
		require.NoError(t, err)
		poll := func(session *mcp.ClientSession, cursor *string) *events.PollResultBody {
			res, err := mcp.CallCustomMethod[*events.PollRequestParams, *events.PollResultBody](context.Background(), session, events.MethodPoll,
				&events.PollRequestParams{Name: EventCopilotTaskUpdated, Arguments: args, Cursor: cursor})
			require.NoError(t, err)
			return res
		}
		first := poll(session, nil)
		assert.Empty(t, first.Events)
		f.set(copilotTaskURL, copilotTaskBody("waiting_for_user", "2026-12-01T10:05:00Z", []string{copilotSession("s1", "waiting_for_user", "")}))

		// Reads of a task are shared for a few seconds, so the next poll comes
		// from a new server: the cursor alone carries the position.
		next := newEventsServer(t, client, eventsServerOptions{flags: automationFlags, toolsets: []string{"copilot_automations"}})
		second := poll(next, &first.Cursor)
		require.Len(t, second.Events, 1)
		assert.Equal(t, EventCopilotTaskUpdated, second.Events[0].Name)
		assert.Equal(t, copilotTask+":task:waiting_for_user:2026-12-01T10:05:00Z", second.Events[0].EventID)
	})

	issuePoll := func(session *mcp.ClientSession) error {
		args, err := json.Marshal(issueArgs(7))
		require.NoError(t, err)
		_, err = mcp.CallCustomMethod[*events.PollRequestParams, *events.PollResultBody](context.Background(), session, events.MethodPoll,
			&events.PollRequestParams{Name: EventCopilotIssuePullRequestOpened, Arguments: args})
		return err
	}
	t.Run("a read-only connection polls the issue event it is offered", func(t *testing.T) {
		f.set("/repos/fixture/widgets/issues/7", `{"number":7}`)
		f.set("/repos/fixture/widgets/issues/7/timeline", `[]`)
		session := newEventsServer(t, client, eventsServerOptions{
			flags: []string{FeatureFlagEvents}, toolsets: []string{"issues"},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) { b.WithReadOnly(true) },
		})
		require.NoError(t, issuePoll(session))
	})
	t.Run("a lockdown connection cannot poll the issue event by name", func(t *testing.T) {
		session := newEventsServer(t, client, eventsServerOptions{flags: []string{FeatureFlagEvents}, toolsets: []string{"issues", "actions"}, lockdown: true})
		requireCopilotEventError(t, issuePoll(session), events.CodeNotFound)
	})
}
