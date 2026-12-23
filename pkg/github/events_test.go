package github

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/skills"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeGitHub is the slice of the GitHub REST API the event pollers read. It
// pages issue events at a configurable size and honours Link headers, as the
// real API does, so pagination is exercised without large fixtures.
type fakeGitHub struct {
	t        *testing.T
	pageSize int

	mu       sync.Mutex
	runs     map[int64][]*gogithub.WorkflowRun // attempts, oldest first
	issues   map[int]*fakeIssue
	failures map[string]http.HandlerFunc
	requests []string
}

type fakeIssue struct {
	pullRequest bool
	events      []*gogithub.IssueEvent
}

func newFakeGitHub(t *testing.T) (*fakeGitHub, *gogithub.Client) {
	t.Helper()
	f := &fakeGitHub{
		t:        t,
		pageSize: 2,
		runs:     map[int64][]*gogithub.WorkflowRun{},
		issues:   map[int]*fakeIssue{},
		failures: map[string]http.HandlerFunc{},
	}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)

	client, err := gogithub.NewClient(gogithub.WithHTTPClient(srv.Client()), gogithub.WithEnterpriseURLs(srv.URL, srv.URL))
	require.NoError(t, err)
	return f, client
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api/v3")
	f.requests = append(f.requests, path+"?"+r.URL.RawQuery)

	if fail, ok := f.failures[path]; ok {
		fail(w, r)
		return
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	// repos/{o}/{r}/actions/runs/{id}[/attempts/{n}]
	case len(parts) >= 6 && parts[3] == "actions" && parts[4] == "runs":
		var id int64
		_, _ = fmt.Sscan(parts[5], &id)
		attempts, ok := f.runs[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		run := attempts[len(attempts)-1]
		if len(parts) == 8 {
			var n int
			_, _ = fmt.Sscan(parts[7], &n)
			if n < 1 || n > len(attempts) {
				http.NotFound(w, r)
				return
			}
			run = attempts[n-1]
		}
		_ = json.NewEncoder(w).Encode(run)
	// repos/{o}/{r}/issues/{n}[/events]
	case len(parts) >= 5 && parts[3] == "issues":
		var number int
		_, _ = fmt.Sscan(parts[4], &number)
		issue, ok := f.issues[number]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if len(parts) == 5 {
			body := map[string]any{"number": number, "id": 1000 + number}
			if issue.pullRequest {
				body["pull_request"] = map[string]any{"url": "https://example.test/pull"}
			}
			_ = json.NewEncoder(w).Encode(body)
			return
		}
		if parts[5] != "events" {
			// Comments, sub-issues and field values: none to report.
			_, _ = w.Write([]byte("[]"))
			return
		}
		f.serveIssueEvents(w, r, issue)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeGitHub) serveIssueEvents(w http.ResponseWriter, r *http.Request, issue *fakeIssue) {
	page := 1
	if p := r.URL.Query().Get("page"); p != "" {
		_, _ = fmt.Sscan(p, &page)
	}
	last := max((len(issue.events)+f.pageSize-1)/f.pageSize, 1)
	link := func(rel string, n int) string {
		return fmt.Sprintf("<http://%s%s?page=%d>; rel=%q", r.Host, r.URL.Path, n, rel)
	}
	var links []string
	if page < last {
		links = append(links, link("next", page+1), link("last", last))
	}
	if len(links) > 0 {
		w.Header().Set("Link", strings.Join(links, ", "))
	}
	start := min((page-1)*f.pageSize, len(issue.events))
	end := min(start+f.pageSize, len(issue.events))
	batch := issue.events[start:end]
	if batch == nil {
		batch = []*gogithub.IssueEvent{}
	}
	_ = json.NewEncoder(w).Encode(batch)
}

func (f *fakeGitHub) setIssue(number int, pull bool, evs ...*gogithub.IssueEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issues[number] = &fakeIssue{pullRequest: pull, events: evs}
}

func (f *fakeGitHub) addIssueEvents(number int, evs ...*gogithub.IssueEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issues[number].events = append(f.issues[number].events, evs...)
}

func (f *fakeGitHub) replaceIssueEvents(number int, evs ...*gogithub.IssueEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issues[number].events = evs
}

func (f *fakeGitHub) setRun(id int64, attempts ...*gogithub.WorkflowRun) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[id] = attempts
}

func (f *fakeGitHub) fail(path string, h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures[path] = h
}

// requestsSince returns the requests made since the last call.
func (f *fakeGitHub) takeRequests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.requests
	f.requests = nil
	return out
}

func status(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"message":"nope"}`))
	}
}

func rateLimited(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("X-RateLimit-Limit", "5000")
	w.Header().Set("X-RateLimit-Remaining", "0")
	w.Header().Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(time.Hour).Unix()))
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
}

var eventsTestEpoch = time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

func issueEvent(id int64, kind string, mods ...func(*gogithub.IssueEvent)) *gogithub.IssueEvent {
	ev := &gogithub.IssueEvent{
		ID:        new(id),
		Event:     new(kind),
		CreatedAt: &gogithub.Timestamp{Time: eventsTestEpoch.Add(time.Duration(id) * time.Minute)},
	}
	for _, m := range mods {
		m(ev)
	}
	return ev
}

func withLabel(name string) func(*gogithub.IssueEvent) {
	return func(ev *gogithub.IssueEvent) { ev.Label = &gogithub.Label{Name: name} }
}

func withAssignee(id int64) func(*gogithub.IssueEvent) {
	return func(ev *gogithub.IssueEvent) { ev.Assignee = &gogithub.User{ID: new(id)} }
}

func at(t time.Time) func(*gogithub.IssueEvent) {
	return func(ev *gogithub.IssueEvent) { ev.CreatedAt = &gogithub.Timestamp{Time: t} }
}

func workflowRun(id int64, attempt int, runStatus, conclusion string) *gogithub.WorkflowRun {
	run := &gogithub.WorkflowRun{
		ID:         new(id),
		RunAttempt: new(attempt),
		Status:     new(runStatus),
		UpdatedAt:  &gogithub.Timestamp{Time: eventsTestEpoch.Add(time.Duration(attempt) * time.Hour)},
	}
	if conclusion != "" {
		run.Conclusion = new(conclusion)
	}
	return run
}

func restRegistry(t *testing.T, client *gogithub.Client) *events.Registry {
	t.Helper()
	reg, err := NewEventsRegistry(
		RESTEventBackends(func(context.Context) (*gogithub.Client, error) { return client, nil }),
		EventAccess{ToolConfigured: func(string) bool { return true }},
	)
	require.NoError(t, err)
	return reg
}

type eventsSubscription struct {
	t      *testing.T
	reg    *events.Registry
	name   string
	args   map[string]any
	cursor *string
}

func subscribe(t *testing.T, reg *events.Registry, name string, args map[string]any) *eventsSubscription {
	t.Helper()
	s := &eventsSubscription{t: t, reg: reg, name: name, args: args}
	out := s.poll(0, 0)
	require.Empty(t, out.Events, "a new subscription starts from now")
	return s
}

func (s *eventsSubscription) pollErr(maxEvents int, maxAge time.Duration) (*events.PollOutcome, error) {
	raw, err := json.Marshal(s.args)
	require.NoError(s.t, err)
	out, err := s.reg.Poll(context.Background(), events.PollParams{
		Name: s.name, Arguments: raw, Cursor: s.cursor, MaxEvents: maxEvents, MaxAge: maxAge,
	})
	if err == nil {
		s.cursor = &out.Cursor
	}
	return out, err
}

func (s *eventsSubscription) poll(maxEvents int, maxAge time.Duration) *events.PollOutcome {
	s.t.Helper()
	out, err := s.pollErr(maxEvents, maxAge)
	require.NoError(s.t, err)
	return out
}

func ids(occurrences []events.Occurrence) []string {
	out := make([]string, len(occurrences))
	for i, o := range occurrences {
		out[i] = o.EventID
	}
	return out
}

func issueArgs(number int) map[string]any {
	return map[string]any{"owner": "fixture", "repo": "widgets", "issue_number": number}
}

func runArgs(id int64) map[string]any {
	return map[string]any{"owner": "fixture", "repo": "widgets", "run_id": id}
}

func rpcCode(t *testing.T, err error) (int64, string) {
	t.Helper()
	var rpc *jsonrpc.Error
	require.ErrorAs(t, err, &rpc)
	return rpc.Code, string(rpc.Data)
}

func TestEventContractsFixWireFormat(t *testing.T) {
	t.Parallel()

	t.Run("workflow run completion", func(t *testing.T) {
		occurrence := NewWorkflowRunCompletedOccurrence(WorkflowRunCompletedData{
			Owner: "fixture", Repo: "widgets", RunID: 1234, RunAttempt: 2, Status: "completed", Conclusion: "success",
		}, eventsTestEpoch)
		assert.Equal(t, "actions-run:1234:2", occurrence.EventID)
		assert.Equal(t, "actions.workflow_run.completed", occurrence.Name)
		raw, err := json.Marshal(occurrence.Data)
		require.NoError(t, err)
		assert.JSONEq(t, `{"owner":"fixture","repo":"widgets","run_id":1234,"run_attempt":2,"status":"completed","conclusion":"success"}`, string(raw))
		assertMatchesSchema(t, WorkflowRunCompletedContract.Definition.PayloadSchema, occurrence.Data)
	})

	t.Run("issue lifecycle", func(t *testing.T) {
		for _, tc := range []struct {
			data IssueLifecycleChangedData
			json string
		}{
			{IssueLifecycleChangedData{Owner: "fixture", Repo: "widgets", IssueNumber: 7, IssueID: 70, Action: IssueActionClosed}, `{"owner":"fixture","repo":"widgets","issue_number":7,"issue_id":70,"action":"closed"}`},
			{IssueLifecycleChangedData{Owner: "fixture", Repo: "widgets", IssueNumber: 7, IssueID: 70, Action: IssueActionLabeled, Label: "bug"}, `{"owner":"fixture","repo":"widgets","issue_number":7,"issue_id":70,"action":"labeled","label":"bug"}`},
			{IssueLifecycleChangedData{Owner: "fixture", Repo: "widgets", IssueNumber: 7, IssueID: 70, Action: IssueActionAssigned, AssigneeID: 99}, `{"owner":"fixture","repo":"widgets","issue_number":7,"issue_id":70,"action":"assigned","assignee_id":99}`},
		} {
			occurrence := NewIssueLifecycleChangedOccurrence(555, tc.data, eventsTestEpoch)
			assert.Equal(t, "555", occurrence.EventID, "the event ID is the decimal GitHub issue event ID")
			assert.Equal(t, "issues.lifecycle.changed", occurrence.Name)
			raw, err := json.Marshal(occurrence.Data)
			require.NoError(t, err)
			assert.JSONEq(t, tc.json, string(raw))
			assertMatchesSchema(t, IssueLifecycleChangedContract.Definition.PayloadSchema, occurrence.Data)
		}
	})
}

func assertMatchesSchema(t *testing.T, schema *jsonschema.Schema, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	var instance any
	require.NoError(t, json.Unmarshal(raw, &instance))
	resolved, err := schema.Resolve(nil)
	require.NoError(t, err)
	assert.NoError(t, resolved.Validate(instance))
}

func TestEventSubscriptionArguments(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		contract *events.Contract
		args     string
		valid    bool
	}{
		{"run", WorkflowRunCompletedContract, `{"owner":"o","repo":"r","run_id":1}`, true},
		{"run with a large ID", WorkflowRunCompletedContract, `{"owner":"o","repo":"r","run_id":9007199254740993}`, true},
		{"run without id", WorkflowRunCompletedContract, `{"owner":"o","repo":"r"}`, false},
		{"run id zero", WorkflowRunCompletedContract, `{"owner":"o","repo":"r","run_id":0}`, false},
		{"run id as string", WorkflowRunCompletedContract, `{"owner":"o","repo":"r","run_id":"1"}`, false},
		{"run unknown argument", WorkflowRunCompletedContract, `{"owner":"o","repo":"r","run_id":1,"branch":"main"}`, false},
		{"owner with path delimiter", WorkflowRunCompletedContract, `{"owner":"o/x","repo":"r","run_id":1}`, false},
		{"repo dot-dot", WorkflowRunCompletedContract, `{"owner":"o","repo":"..","run_id":1}`, false},
		{"empty owner", WorkflowRunCompletedContract, `{"owner":"","repo":"r","run_id":1}`, false},
		{"issue", IssueLifecycleChangedContract, `{"owner":"o","repo":"r","issue_number":3}`, true},
		{"issue number zero", IssueLifecycleChangedContract, `{"owner":"o","repo":"r","issue_number":0}`, false},
		{"issue fractional number", IssueLifecycleChangedContract, `{"owner":"o","repo":"r","issue_number":1.5}`, false},
		{"issue without owner", IssueLifecycleChangedContract, `{"repo":"r","issue_number":3}`, false},
		{"issue no arguments", IssueLifecycleChangedContract, ``, false},
		{"repository without an issue number", IssueLifecycleChangedContract, `{"owner":"o","repo":"r"}`, true},
		{"negative issue number", IssueLifecycleChangedContract, `{"owner":"o","repo":"r","issue_number":-1}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.contract.Subscribe(json.RawMessage(tc.args))
			if tc.valid {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			code, _ := rpcCode(t, err)
			assert.Equal(t, int64(jsonrpc.CodeInvalidParams), code)
		})
	}

	a, err := IssueLifecycleChangedContract.Subscribe(json.RawMessage(`{"owner":"o","repo":"r","issue_number":3}`))
	require.NoError(t, err)
	b, err := IssueLifecycleChangedContract.Subscribe(json.RawMessage(`{"issue_number":3,"repo":"r","owner":"o"}`))
	require.NoError(t, err)
	assert.Equal(t, a.Key, b.Key, "argument order does not change the subscription")
}

func TestWorkflowRunCompletedFollowsReruns(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)

	// The first attempt is executing when the subscription starts.
	api.setRun(1234, workflowRun(1234, 1, "in_progress", ""))
	sub := subscribe(t, reg, EventWorkflowRunCompleted, runArgs(1234))

	out := sub.poll(0, 0)
	assert.Empty(t, out.Events)
	assert.Equal(t, 15*time.Second, out.NextPoll, "a run still executing is polled sooner")

	api.setRun(1234, workflowRun(1234, 1, "completed", "failure"))
	out = sub.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.Equal(t, "actions-run:1234:1", out.Events[0].EventID)
	assert.Equal(t, WorkflowRunCompletedData{Owner: "fixture", Repo: "widgets", RunID: 1234, RunAttempt: 1, Status: "completed", Conclusion: "failure"}, out.Events[0].Data)

	// Nothing new: the same completion is not delivered twice.
	assert.Empty(t, sub.poll(0, 0).Events)

	// A rerun is attempt 2 of the same run and completes under its own ID.
	api.setRun(1234, workflowRun(1234, 1, "completed", "failure"), workflowRun(1234, 2, "in_progress", ""))
	assert.Empty(t, sub.poll(0, 0).Events)

	api.setRun(1234, workflowRun(1234, 1, "completed", "failure"), workflowRun(1234, 2, "completed", "success"))
	out = sub.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.Equal(t, "actions-run:1234:2", out.Events[0].EventID)
	raw, err := json.Marshal(out.Events[0].Data)
	require.NoError(t, err)
	assert.JSONEq(t, `{"owner":"fixture","repo":"widgets","run_id":1234,"run_attempt":2,"status":"completed","conclusion":"success"}`, string(raw))
	assert.Equal(t, eventsTestEpoch.Add(2*time.Hour), out.Events[0].Timestamp)
}

func TestWorkflowRunCompletedDoesNotReplayWhatAlreadyFinished(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)

	api.setRun(7, workflowRun(7, 1, "completed", "success"), workflowRun(7, 2, "completed", "success"))
	sub := subscribe(t, reg, EventWorkflowRunCompleted, runArgs(7))
	assert.Empty(t, sub.poll(0, 0).Events)

	api.setRun(7, workflowRun(7, 1, "completed", "success"), workflowRun(7, 2, "completed", "success"), workflowRun(7, 3, "completed", "cancelled"))
	assert.Equal(t, []string{"actions-run:7:3"}, ids(sub.poll(0, 0).Events))
}

func TestWorkflowRunCompletedCatchesUpOnMissedAttempts(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)

	api.setRun(9, workflowRun(9, 1, "in_progress", ""))
	sub := subscribe(t, reg, EventWorkflowRunCompleted, runArgs(9))

	// Two reruns finish before the next poll.
	api.setRun(9,
		workflowRun(9, 1, "completed", "failure"),
		workflowRun(9, 2, "completed", "failure"),
		workflowRun(9, 3, "completed", "success"))
	api.takeRequests()

	out := sub.poll(2, 0)
	assert.Equal(t, []string{"actions-run:9:1", "actions-run:9:2"}, ids(out.Events))
	assert.True(t, out.HasMore)
	assert.Zero(t, out.NextPoll)

	api.takeRequests()
	out = sub.poll(2, 0)
	assert.Equal(t, []string{"actions-run:9:3"}, ids(out.Events))
	assert.False(t, out.HasMore)
	for _, request := range api.takeRequests() {
		assert.NotContains(t, request, "/attempts/", "the newest attempt is read from the run itself")
	}
}

func TestWorkflowRunCompletedMaxAgeSkipsOldCompletions(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)

	api.setRun(5, workflowRun(5, 1, "in_progress", ""))
	sub := subscribe(t, reg, EventWorkflowRunCompleted, runArgs(5))

	// Attempt timestamps in the fixture are in the past, outside the window.
	api.setRun(5, workflowRun(5, 1, "completed", "success"))
	out := sub.poll(0, time.Minute)
	assert.Empty(t, out.Events)
	assert.True(t, out.Truncated, "skipping events is reported as a gap")
	assert.Empty(t, sub.poll(0, time.Minute).Events)
	assert.False(t, sub.poll(0, 0).Truncated)
}

func TestWorkflowRunCompletedUpstreamFailures(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)
	api.setRun(1, workflowRun(1, 1, "completed", "success"))

	_, err := (&eventsSubscription{t: t, reg: reg, name: EventWorkflowRunCompleted, args: runArgs(404)}).pollErr(0, 0)
	code, data := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code)
	assert.JSONEq(t, `{"kind":"subscription"}`, data)

	api.fail("/repos/fixture/widgets/actions/runs/1", status(http.StatusForbidden))
	_, err = (&eventsSubscription{t: t, reg: reg, name: EventWorkflowRunCompleted, args: runArgs(1)}).pollErr(0, 0)
	code, _ = rpcCode(t, err)
	assert.Equal(t, int64(events.CodeForbidden), code)

	api.fail("/repos/fixture/widgets/actions/runs/1", rateLimited)
	_, err = (&eventsSubscription{t: t, reg: reg, name: EventWorkflowRunCompleted, args: runArgs(1)}).pollErr(0, 0)
	code, data = rpcCode(t, err)
	assert.Equal(t, int64(events.CodeResourceExhausted), code)
	assert.JSONEq(t, `{"limit":"github_api_rate_limit","max":5000}`, data)
}

func TestWorkflowRunCompletedRejectsAForeignPosition(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setRun(1, workflowRun(1, 1, "completed", "success"))

	poller := newRESTWorkflowRunPoller(func(context.Context) (*gogithub.Client, error) { return client, nil })
	sub, err := WorkflowRunCompletedContract.Subscribe(json.RawMessage(`{"owner":"fixture","repo":"widgets","run_id":1}`))
	require.NoError(t, err)

	for _, state := range []string{`{"a":5}`, `{"a":-1}`, `"x"`} {
		_, err := poller.Poll(context.Background(), sub, events.PollRequest{State: json.RawMessage(state), MaxEvents: 10})
		code, _ := rpcCode(t, err)
		assert.Equal(t, int64(jsonrpc.CodeInvalidParams), code, state)
	}
}

func TestIssueLifecycleReportsEveryTransitionAcrossPages(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)

	api.setIssue(7, false, issueEvent(1, "labeled", withLabel("bug")), issueEvent(2, "renamed"))
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	// Eight new events across four pages: repeated close and reopen, label and
	// assignment changes, and an event that is not part of the lifecycle.
	api.addIssueEvents(7,
		issueEvent(3, "closed"),
		issueEvent(4, "reopened"),
		issueEvent(5, "closed"),
		issueEvent(6, "subscribed"),
		issueEvent(7, "labeled", withLabel("needs-info")),
		issueEvent(8, "unlabeled", withLabel("needs-info")),
		issueEvent(9, "assigned", withAssignee(77)),
		issueEvent(10, "unassigned", withAssignee(77)),
	)
	api.takeRequests()

	out := sub.poll(0, 0)
	assert.Equal(t, []string{"3", "4", "5", "7", "8", "9", "10"}, ids(out.Events))
	assert.False(t, out.HasMore)
	var data []IssueLifecycleChangedData
	for _, o := range out.Events {
		assert.Equal(t, EventIssueLifecycleChange, o.Name)
		data = append(data, o.Data.(IssueLifecycleChangedData))
	}
	base := IssueLifecycleChangedData{Owner: "fixture", Repo: "widgets", IssueNumber: 7, IssueID: 1007}
	with := func(mod func(*IssueLifecycleChangedData)) IssueLifecycleChangedData {
		d := base
		mod(&d)
		return d
	}
	assert.Equal(t, []IssueLifecycleChangedData{
		with(func(d *IssueLifecycleChangedData) { d.Action = "closed" }),
		with(func(d *IssueLifecycleChangedData) { d.Action = "reopened" }),
		with(func(d *IssueLifecycleChangedData) { d.Action = "closed" }),
		with(func(d *IssueLifecycleChangedData) { d.Action, d.Label = "labeled", "needs-info" }),
		with(func(d *IssueLifecycleChangedData) { d.Action, d.Label = "unlabeled", "needs-info" }),
		with(func(d *IssueLifecycleChangedData) { d.Action, d.AssigneeID = "assigned", 77 }),
		with(func(d *IssueLifecycleChangedData) { d.Action, d.AssigneeID = "unassigned", 77 }),
	}, data)
	assert.Equal(t, eventsTestEpoch.Add(3*time.Minute), out.Events[0].Timestamp)

	// The next poll resumes at the end of the history, not from the start.
	api.takeRequests()
	assert.Empty(t, sub.poll(0, 0).Events)
	var eventPages []string
	for _, request := range api.takeRequests() {
		if strings.Contains(request, "/events") {
			eventPages = append(eventPages, request)
		}
	}
	require.Len(t, eventPages, 1)
	assert.Contains(t, eventPages[0], "page=5")

	api.addIssueEvents(7, issueEvent(12, "closed"))
	assert.Equal(t, []string{"12"}, ids(sub.poll(0, 0).Events))
}

func TestIssueLifecycleDoesNotReplayHistory(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)

	api.setIssue(1, false,
		issueEvent(1, "closed"), issueEvent(2, "reopened"), issueEvent(3, "closed"),
		issueEvent(4, "reopened"), issueEvent(5, "closed"))
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(1))
	assert.Empty(t, sub.poll(0, 0).Events)

	api.addIssueEvents(1, issueEvent(6, "reopened"))
	assert.Equal(t, []string{"6"}, ids(sub.poll(0, 0).Events))
}

func TestIssueLifecycleBoundsWorkPerPoll(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)

	api.setIssue(2, false)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(2))

	var backlog []*gogithub.IssueEvent
	var want []string
	for i := int64(1); i <= 14; i++ {
		backlog = append(backlog, issueEvent(i, "closed"))
		want = append(want, fmt.Sprint(i))
	}
	api.addIssueEvents(2, backlog...)
	api.takeRequests()

	// Fourteen events over seven pages exceed the pages one poll may read.
	var got []string
	out := sub.poll(0, 0)
	got = append(got, ids(out.Events)...)
	require.True(t, out.HasMore)
	assert.Zero(t, out.NextPoll)
	eventRequests := 0
	for _, request := range api.takeRequests() {
		if strings.Contains(request, "/events") {
			eventRequests++
		}
	}
	assert.Equal(t, maxIssueEventPagesPerPoll, eventRequests)

	for range 3 {
		if !out.HasMore {
			break
		}
		out = sub.poll(0, 0)
		got = append(got, ids(out.Events)...)
	}
	assert.False(t, out.HasMore)
	assert.Equal(t, want, got, "a backlog drains completely, in order, without repeats")
}

func TestIssueLifecycleHonoursMaxEvents(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)

	api.setIssue(3, false)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(3))
	api.addIssueEvents(3,
		issueEvent(1, "closed"), issueEvent(2, "subscribed"), issueEvent(3, "reopened"),
		issueEvent(4, "closed"), issueEvent(5, "reopened"), issueEvent(6, "closed"))

	out := sub.poll(4, 0)
	assert.Equal(t, []string{"1", "3", "4", "5"}, ids(out.Events))
	assert.True(t, out.HasMore)
	out = sub.poll(4, 0)
	assert.Equal(t, []string{"6"}, ids(out.Events))
	assert.False(t, out.HasMore)
}

func TestIssueLifecycleNeverReportsPullRequests(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)

	api.setIssue(5, true, issueEvent(1, "closed"), issueEvent(2, "labeled", withLabel("secret")))
	raw, err := json.Marshal(issueArgs(5))
	require.NoError(t, err)

	for _, cursor := range []*string{nil} {
		_, err := reg.Poll(context.Background(), events.PollParams{Name: EventIssueLifecycleChange, Arguments: raw, Cursor: cursor})
		code, data := rpcCode(t, err)
		assert.Equal(t, int64(events.CodeNotFound), code)
		assert.JSONEq(t, `{"kind":"subscription"}`, data)
	}
	for _, request := range api.takeRequests() {
		assert.NotContains(t, request, "/events", "a pull request's events are never read")
	}

	// The check repeats on every poll, so a cursor cannot be used to reach one.
	api.setIssue(6, false, issueEvent(1, "closed"))
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(6))
	api.setIssue(6, true, issueEvent(1, "closed"), issueEvent(2, "closed"))
	api.takeRequests()
	_, err = sub.pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code)
	for _, request := range api.takeRequests() {
		assert.NotContains(t, request, "/events")
	}
}

func TestIssueLifecycleRecoversWhenEarlierEventsDisappear(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)

	api.setIssue(8, false,
		issueEvent(1, "closed"), issueEvent(2, "reopened"), issueEvent(3, "closed"),
		issueEvent(4, "reopened"), issueEvent(5, "closed"), issueEvent(6, "reopened"))
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(8)) // position: event 6, page 3

	// History shrinks: the position's page no longer exists.
	api.replaceIssueEvents(8, issueEvent(5, "closed"), issueEvent(6, "reopened"), issueEvent(7, "closed"), issueEvent(8, "reopened"))
	out := sub.poll(0, 0)
	assert.Equal(t, []string{"7", "8"}, ids(out.Events))
	assert.False(t, out.Truncated)
}

func TestIssueLifecycleReportsAnUnreconcilablePositionAsAGap(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(9, false, issueEvent(1, "closed"))

	poller := newRESTIssueLifecyclePoller(func(context.Context) (*gogithub.Client, error) { return client, nil })
	sub, err := IssueLifecycleChangedContract.Subscribe(json.RawMessage(`{"owner":"fixture","repo":"widgets","issue_number":9}`))
	require.NoError(t, err)

	res, err := poller.Poll(context.Background(), sub, events.PollRequest{State: json.RawMessage(`{"i":1,"p":40}`), MaxEvents: 10})
	require.NoError(t, err)
	assert.True(t, res.Truncated)
	assert.Empty(t, res.Events)

	_, err = poller.Poll(context.Background(), sub, events.PollRequest{State: json.RawMessage(`{"i":-3,"p":1}`), MaxEvents: 10})
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(jsonrpc.CodeInvalidParams), code)
}

func TestIssueLifecycleMaxAgeSkipsOldTransitions(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)

	api.setIssue(4, false)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(4))
	api.addIssueEvents(4,
		issueEvent(1, "closed", at(time.Now().Add(-48*time.Hour))),
		issueEvent(2, "reopened", at(time.Now().Add(-time.Minute))))

	out := sub.poll(0, time.Hour)
	assert.Equal(t, []string{"2"}, ids(out.Events))
	assert.True(t, out.Truncated)
	assert.False(t, sub.poll(0, time.Hour).Truncated)
}

func TestIssueLifecycleUpstreamFailures(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)
	api.setIssue(1, false)

	_, err := (&eventsSubscription{t: t, reg: reg, name: EventIssueLifecycleChange, args: issueArgs(404)}).pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code)

	api.fail("/repos/fixture/widgets/issues/1/events", status(http.StatusForbidden))
	_, err = (&eventsSubscription{t: t, reg: reg, name: EventIssueLifecycleChange, args: issueArgs(1)}).pollErr(0, 0)
	code, _ = rpcCode(t, err)
	assert.Equal(t, int64(events.CodeForbidden), code)
}

// eventsServerOptions describes one connection to a full server.
type eventsServerOptions struct {
	flags    []string
	toolsets []string
	lockdown bool
	// protocol is the version the client negotiates; it defaults to the one
	// the extension targets.
	protocol string
	tune     func(*MCPServerConfig, *inventory.Builder)
	// method narrows the inventory the way a request-scoped HTTP server does.
	method string
}

// newEventsServer builds a full server with the given configuration, as a
// deployment would, and connects an in-memory client.
func newEventsServer(t *testing.T, client *gogithub.Client, opts eventsServerOptions) *mcp.ClientSession {
	t.Helper()
	checker := featureCheckerFor(toFeatureFlags(opts.flags)...)
	cfg := MCPServerConfig{Version: "test", Translator: translations.NullTranslationHelper}
	deps := NewBaseDeps(client, nil, nil, nil, cfg.Translator, FeatureFlags{LockdownMode: opts.lockdown}, 0, checker, stubExporters())
	builder := NewInventory(cfg.Translator).WithToolsets(opts.toolsets).WithFeatureChecker(checker)
	if opts.tune != nil {
		opts.tune(&cfg, builder)
	}
	inv, err := builder.Build()
	require.NoError(t, err)
	if opts.method != "" {
		inv = inv.ForMCPRequest(opts.method, "")
	}
	server, err := NewMCPServer(context.Background(), &cfg, deps, inv)
	require.NoError(t, err)

	return connectEventsClient(t, server, cmp.Or(opts.protocol, events.ProtocolVersion))
}

func connectEventsClient(t *testing.T, server *mcp.Server, protocol string) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ss.Close() })

	c := mcp.NewClient(&mcp.Implementation{Name: "events-test", Version: "1"}, nil)
	require.NoError(t, mcp.AddSendingCustomMethod[*events.ListParams, *events.ListResult](c, events.MethodList))
	require.NoError(t, mcp.AddSendingCustomMethod[*events.PollRequestParams, *events.PollResultBody](c, events.MethodPoll))
	session, err := c.Connect(ctx, ct, &mcp.ClientSessionOptions{ProtocolVersion: protocol})
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func toFeatureFlags(flags []string) []inventory.FeatureFlag {
	out := make([]inventory.FeatureFlag, len(flags))
	for i, f := range flags {
		out[i] = inventory.FeatureFlag(f)
	}
	return out
}

func listedEvents(t *testing.T, session *mcp.ClientSession) []string {
	t.Helper()
	res, err := mcp.CallCustomMethod[*events.ListParams, *events.ListResult](context.Background(), session, events.MethodList, &events.ListParams{})
	if err != nil {
		code, _ := rpcCode(t, err)
		require.Equal(t, int64(jsonrpc.CodeMethodNotFound), code)
		return nil
	}
	var names []string
	for _, e := range res.Events {
		assert.Equal(t, []events.Mode{events.ModePoll}, e.Delivery)
		names = append(names, e.Name)
	}
	return names
}

func advertisesEvents(session *mcp.ClientSession) bool {
	_, ok := session.InitializeResult().Capabilities.Extensions[events.ExtensionID]
	return ok
}

func TestEventsAreOffByDefaultAndFollowTheirReaderTools(t *testing.T) {
	t.Parallel()
	_, client := newFakeGitHub(t)

	both := []string{EventWorkflowRunCompleted, EventIssueLifecycleChange}
	tests := []struct {
		name     string
		flags    []string
		toolsets []string
		lockdown bool
		tune     func(*MCPServerConfig, *inventory.Builder)
		want     []string
	}{
		{name: "flag off", toolsets: []string{"issues", "actions"}},
		{name: "unrelated flag", flags: []string{FeatureFlagCSVOutput}, toolsets: []string{"issues", "actions"}},
		{name: "issues toolset only", flags: []string{FeatureFlagEvents}, toolsets: []string{"issues"}, want: []string{EventIssueLifecycleChange}},
		{name: "actions toolset only", flags: []string{FeatureFlagEvents}, toolsets: []string{"actions"}, want: []string{EventWorkflowRunCompleted}},
		{name: "both toolsets", flags: []string{FeatureFlagEvents}, toolsets: []string{"actions", "issues"}, want: both},
		{name: "no relevant toolset", flags: []string{FeatureFlagEvents}, toolsets: []string{"context"}},
		{
			name: "read-only mode still reads", flags: []string{FeatureFlagEvents}, toolsets: []string{"actions", "issues"},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) { b.WithReadOnly(true) },
			want: both,
		},
		{
			name: "granular issue tools still read issues", flags: []string{FeatureFlagEvents, FeatureFlagIssuesGranular}, toolsets: []string{"issues"},
			want: []string{EventIssueLifecycleChange},
		},
		{
			name: "excluding issue_read withdraws the issue event", flags: []string{FeatureFlagEvents}, toolsets: []string{"actions", "issues"},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) { b.WithExcludeTools([]string{"issue_read"}) },
			want: []string{EventWorkflowRunCompleted},
		},
		{
			name: "excluding actions_get withdraws the workflow event", flags: []string{FeatureFlagEvents}, toolsets: []string{"actions", "issues"},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) { b.WithExcludeTools([]string{"actions_get"}) },
			want: []string{EventIssueLifecycleChange},
		},
		{
			name: "other tools of the toolset do not offer the event", flags: []string{FeatureFlagEvents}, toolsets: []string{"actions", "issues"},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) {
				b.WithExcludeTools([]string{"issue_read", "actions_get"})
			},
		},
		{
			name: "an allowlist naming the reader offers its event", flags: []string{FeatureFlagEvents}, toolsets: []string{},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) { b.WithTools([]string{"issue_read"}) },
			want: []string{EventIssueLifecycleChange},
		},
		{
			name: "an allowlist of other tools offers neither", flags: []string{FeatureFlagEvents}, toolsets: []string{},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) { b.WithTools([]string{"list_issues", "actions_list"}) },
		},
		{
			name: "a filter hiding the reader withdraws its event", flags: []string{FeatureFlagEvents}, toolsets: []string{"actions", "issues"},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) {
				b.WithFilter(func(_ context.Context, tool *inventory.ServerTool) (bool, error) {
					return tool.Tool.Name != "actions_get", nil
				})
			},
			want: []string{EventIssueLifecycleChange},
		},
		{
			// Both readers are public-read tools, so a token without repository
			// scopes still sees them and the events follow.
			name: "token scope filtering follows the readers", flags: []string{FeatureFlagEvents}, toolsets: []string{"actions", "issues"},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) { b.WithFilter(CreateToolScopeFilter([]string{"gist"})) },
			want: both,
		},
		{
			name: "lockdown withholds the issue event", flags: []string{FeatureFlagEvents}, toolsets: []string{"actions", "issues"}, lockdown: true,
			want: []string{EventWorkflowRunCompleted},
		},
		{name: "lockdown with only issues offers nothing", flags: []string{FeatureFlagEvents}, toolsets: []string{"issues"}, lockdown: true},
	}
	for _, tc := range tests {
		for _, method := range []string{"", "server/discover", "events/list", "events/poll"} {
			t.Run(tc.name+"/"+method, func(t *testing.T) {
				t.Parallel()
				session := newEventsServer(t, client, eventsServerOptions{flags: tc.flags, toolsets: tc.toolsets, lockdown: tc.lockdown, tune: tc.tune, method: method})
				assert.Equal(t, tc.want != nil, advertisesEvents(session))
				assert.ElementsMatch(t, tc.want, listedEvents(t, session), "availability does not depend on how the request narrows the inventory")
			})
		}
	}
}

func TestEventsAreOnlyServedOnProtocolsThatDefineThem(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(1, false)

	for _, protocol := range []string{"2025-03-26", "2025-06-18", "2025-11-25", events.ProtocolVersion} {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()
			session := newEventsServer(t, client, eventsServerOptions{
				flags:    []string{FeatureFlagEvents, FeatureFlagSkillsExtension},
				toolsets: []string{"issues", "actions"},
				protocol: protocol,
			})
			caps := session.InitializeResult().Capabilities
			assert.Contains(t, caps.Extensions, skills.ExtensionID, "unrelated extensions are preserved")
			assert.NotNil(t, caps.Tools, "unrelated capabilities are preserved")

			supported := events.SupportsProtocol(protocol)
			assert.Equal(t, supported, advertisesEvents(session))

			_, err := mcp.CallCustomMethod[*events.ListParams, *events.ListResult](context.Background(), session, events.MethodList, &events.ListParams{})
			args, marshalErr := json.Marshal(issueArgs(1))
			require.NoError(t, marshalErr)
			_, pollErr := mcp.CallCustomMethod[*events.PollRequestParams, *events.PollResultBody](context.Background(), session, events.MethodPoll,
				&events.PollRequestParams{Name: EventIssueLifecycleChange, Arguments: args})
			if supported {
				require.NoError(t, err)
				require.NoError(t, pollErr)
				return
			}
			for _, got := range []error{err, pollErr} {
				code, _ := rpcCode(t, got)
				assert.Equal(t, int64(jsonrpc.CodeMethodNotFound), code)
			}
		})
	}
}

func TestWithdrawingEventsFromOneConnectionDoesNotAffectAnother(t *testing.T) {
	t.Parallel()
	_, client := newFakeGitHub(t)
	checker := featureCheckerFor(FeatureFlagEvents)
	cfg := MCPServerConfig{Version: "test", Translator: translations.NullTranslationHelper}
	deps := NewBaseDeps(client, nil, nil, nil, cfg.Translator, FeatureFlags{}, 0, checker, stubExporters())
	inv, err := NewInventory(cfg.Translator).WithToolsets([]string{"issues"}).WithFeatureChecker(checker).Build()
	require.NoError(t, err)
	server, err := NewMCPServer(context.Background(), &cfg, deps, inv)
	require.NoError(t, err)

	older := connectEventsClient(t, server, "2025-11-25")
	current := connectEventsClient(t, server, events.ProtocolVersion)
	olderAgain := connectEventsClient(t, server, "2025-06-18")
	assert.False(t, advertisesEvents(older))
	assert.True(t, advertisesEvents(current))
	assert.False(t, advertisesEvents(olderAgain))
}

func TestEventsEndToEndOverMCP(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(7, false, issueEvent(1, "labeled", withLabel("bug")))
	session := newEventsServer(t, client, eventsServerOptions{flags: []string{FeatureFlagEvents}, toolsets: []string{"issues"}})

	args, err := json.Marshal(issueArgs(7))
	require.NoError(t, err)
	call := func(cursor *string) *events.PollResultBody {
		res, err := mcp.CallCustomMethod[*events.PollRequestParams, *events.PollResultBody](context.Background(), session, events.MethodPoll,
			&events.PollRequestParams{Name: EventIssueLifecycleChange, Arguments: args, Cursor: cursor})
		require.NoError(t, err)
		assert.Equal(t, "complete", res.ResultType)
		return res
	}

	first := call(nil)
	assert.Empty(t, first.Events)

	api.addIssueEvents(7, issueEvent(2, "closed"), issueEvent(3, "reopened"), issueEvent(4, "closed"))
	res := call(&first.Cursor)
	require.Len(t, res.Events, 3)
	assert.Equal(t, []string{"2", "3", "4"}, ids(res.Events))
	assert.Equal(t, map[string]any{"owner": "fixture", "repo": "widgets", "issue_number": float64(7), "issue_id": float64(1007), "action": "closed"}, res.Events[0].Data)
	assert.Equal(t, int64(30000), res.NextPollMs)

	// An event this connection does not offer cannot be polled.
	_, err = mcp.CallCustomMethod[*events.PollRequestParams, *events.PollResultBody](context.Background(), session, events.MethodPoll,
		&events.PollRequestParams{Name: EventWorkflowRunCompleted, Arguments: json.RawMessage(`{"owner":"o","repo":"r","run_id":1}`)})
	code, data := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code)
	assert.JSONEq(t, `{"kind":"event"}`, data)
}

// TestEventBackendsCanBeSwapped replaces the REST backend, for the same issue
// event, with one that has no connection to the GitHub API. What a client
// sees, the listing and the identifier and payload of the occurrence, is
// decided by the contract and does not change.
func TestEventBackendsCanBeSwapped(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(7, false)

	restSession := newEventsServer(t, client, eventsServerOptions{flags: []string{FeatureFlagEvents}, toolsets: []string{"issues"}})

	var delivered []events.Occurrence
	swapped := EventBackends{EventIssueLifecycleChange: {Poller: events.TypedPoller[IssueLifecycleChangedArgs](
		func(_ context.Context, args IssueLifecycleChangedArgs, req events.PollRequest) (events.PollResult, error) {
			if req.State == nil {
				return events.PollResult{State: json.RawMessage(`0`)}, nil
			}
			out := events.PollResult{State: json.RawMessage(`1`)}
			if string(req.State) == "0" {
				out.Events = append(out.Events, NewIssueLifecycleChangedOccurrence(3,
					IssueLifecycleChangedData{Owner: args.Owner, Repo: args.Repo, IssueNumber: args.IssueNumber, IssueID: 1007, Action: IssueActionClosed}, eventsTestEpoch.Add(3*time.Minute)))
			}
			delivered = out.Events
			return out, nil
		})}}
	swappedSession := newEventsServer(t, nil, eventsServerOptions{flags: []string{FeatureFlagEvents}, toolsets: []string{"issues"}, tune: func(cfg *MCPServerConfig, _ *inventory.Builder) {
		cfg.EventBackends = swapped
	}})

	list := func(session *mcp.ClientSession) []byte {
		res, err := mcp.CallCustomMethod[*events.ListParams, *events.ListResult](context.Background(), session, events.MethodList, &events.ListParams{})
		require.NoError(t, err)
		raw, err := json.Marshal(res.Events)
		require.NoError(t, err)
		return raw
	}
	assert.JSONEq(t, string(list(restSession)), string(list(swappedSession)))

	args, err := json.Marshal(issueArgs(7))
	require.NoError(t, err)
	poll := func(session *mcp.ClientSession, cursor *string) *events.PollResultBody {
		res, err := mcp.CallCustomMethod[*events.PollRequestParams, *events.PollResultBody](context.Background(), session, events.MethodPoll,
			&events.PollRequestParams{Name: EventIssueLifecycleChange, Arguments: args, Cursor: cursor})
		require.NoError(t, err)
		return res
	}

	restStart := poll(restSession, nil)
	api.addIssueEvents(7, issueEvent(3, "closed"))
	restEvents := poll(restSession, &restStart.Cursor)
	swappedStart := poll(swappedSession, nil)
	swappedEvents := poll(swappedSession, &swappedStart.Cursor)

	require.Len(t, restEvents.Events, 1)
	require.Len(t, swappedEvents.Events, 1)
	require.Len(t, delivered, 1)
	restJSON, err := json.Marshal(restEvents.Events)
	require.NoError(t, err)
	swappedJSON, err := json.Marshal(swappedEvents.Events)
	require.NoError(t, err)
	assert.JSONEq(t, string(restJSON), string(swappedJSON))
}

func TestABackendThatCannotPollIsNotOffered(t *testing.T) {
	t.Parallel()
	_, client := newFakeGitHub(t)

	// A backend with no poller, one that delivers by another path entirely, is
	// simply not offered over poll; it never has to supply a poll method.
	session := newEventsServer(t, client, eventsServerOptions{flags: []string{FeatureFlagEvents}, toolsets: []string{"issues", "actions"}, tune: func(cfg *MCPServerConfig, _ *inventory.Builder) {
		backends := RESTEventBackends(func(context.Context) (*gogithub.Client, error) { return client, nil })
		backends[EventIssueLifecycleChange] = events.Backend{}
		cfg.EventBackends = backends
	}})
	assert.Equal(t, []string{EventWorkflowRunCompleted}, listedEvents(t, session))

	onlyNonPolling := newEventsServer(t, client, eventsServerOptions{flags: []string{FeatureFlagEvents}, toolsets: []string{"issues"}, tune: func(cfg *MCPServerConfig, _ *inventory.Builder) {
		cfg.EventBackends = EventBackends{EventIssueLifecycleChange: {}}
	}})
	assert.False(t, advertisesEvents(onlyNonPolling), "nothing is advertised that cannot be served")
	assert.Empty(t, listedEvents(t, onlyNonPolling))
}
