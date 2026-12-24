package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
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

func TestIssueLifecycleChangedWireFormat(t *testing.T) {
	t.Parallel()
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

	properties := IssueLifecycleChangedContract.Definition.InputSchema.Properties
	assert.Equal(t, "owner", properties["owner"].Extra["x-mcp-header"], "subscriptions route by owner and repo as tools do")
	assert.Equal(t, "repo", properties["repo"].Extra["x-mcp-header"])
}

func TestIssueLifecycleChangedSubscriptionArguments(t *testing.T) {
	t.Parallel()
	assertSubscriptionArguments(t, IssueLifecycleChangedContract, []subscriptionArgumentsCase{
		{"issue", `{"owner":"o","repo":"r","issue_number":3}`, true},
		{"issue number zero", `{"owner":"o","repo":"r","issue_number":0}`, false},
		{"issue fractional number", `{"owner":"o","repo":"r","issue_number":1.5}`, false},
		{"issue without owner", `{"repo":"r","issue_number":3}`, false},
		{"issue no arguments", ``, false},
		{"repository without an issue number", `{"owner":"o","repo":"r"}`, true},
		{"negative issue number", `{"owner":"o","repo":"r","issue_number":-1}`, false},
	})

	a, err := IssueLifecycleChangedContract.Subscribe(json.RawMessage(`{"owner":"o","repo":"r","issue_number":3}`))
	require.NoError(t, err)
	b, err := IssueLifecycleChangedContract.Subscribe(json.RawMessage(`{"issue_number":3,"repo":"r","owner":"o"}`))
	require.NoError(t, err)
	assert.Equal(t, a.Key, b.Key, "argument order does not change the subscription")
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
	issue := IssueLifecycleChangedData{Owner: "fixture", Repo: "widgets", IssueNumber: 7, IssueID: 1007}
	expect := func(mod func(*IssueLifecycleChangedData)) IssueLifecycleChangedData {
		d := issue
		mod(&d)
		return d
	}
	assert.Equal(t, []IssueLifecycleChangedData{
		expect(func(d *IssueLifecycleChangedData) { d.Action = "closed" }),
		expect(func(d *IssueLifecycleChangedData) { d.Action = "reopened" }),
		expect(func(d *IssueLifecycleChangedData) { d.Action = "closed" }),
		expect(func(d *IssueLifecycleChangedData) { d.Action, d.Label = "labeled", "needs-info" }),
		expect(func(d *IssueLifecycleChangedData) { d.Action, d.Label = "unlabeled", "needs-info" }),
		expect(func(d *IssueLifecycleChangedData) { d.Action, d.AssigneeID = "assigned", 77 }),
		expect(func(d *IssueLifecycleChangedData) { d.Action, d.AssigneeID = "unassigned", 77 }),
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

func TestIssueLifecycleContinuesAWalkBackThatTheBudgetEndedAtOnce(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(9, false, issueEvent(1, "closed"))

	poller := newRESTIssueLifecyclePoller(func(context.Context) (*gogithub.Client, error) { return client, nil })
	sub, err := IssueLifecycleChangedContract.Subscribe(json.RawMessage(`{"owner":"fixture","repo":"widgets","issue_number":9}`))
	require.NoError(t, err)

	// The position names a page far beyond the history. Nothing is known to be
	// lost, so the walk is not reported as a gap but goes on at the next poll,
	// which is due at once, until the position is reconciled.
	res, err := poller.Poll(context.Background(), sub, events.PollRequest{State: json.RawMessage(`{"i":1,"p":40}`), MaxEvents: 10})
	require.NoError(t, err)
	assert.True(t, res.HasMore)
	assert.False(t, res.Truncated)
	assert.Empty(t, res.Events)
	for polls := 0; res.HasMore; polls++ {
		require.Less(t, polls, 20, "the walk back ends")
		res, err = poller.Poll(context.Background(), sub, events.PollRequest{State: res.State, MaxEvents: 10})
		require.NoError(t, err)
		assert.False(t, res.Truncated)
		assert.Empty(t, res.Events)
	}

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

	restSession := newEventsServer(t, client, eventsServerOptions{
		flags: []string{FeatureFlagEvents}, toolsets: []string{"issues"},
		tune: onlyEvents(client, nil, EventIssueLifecycleChange),
	})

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

func TestWatchingAWholeRepositoryOfIssuesNeedsTheListingTool(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7)
	reg, err := NewEventsRegistry(
		RESTEventBackends(func(context.Context) (*gogithub.Client, error) { return client, nil }),
		EventAccess{ToolConfigured: func(name string) bool { return name != "list_issues" }},
	)
	require.NoError(t, err)

	repository := &eventsSubscription{t: t, reg: reg, name: EventIssueLifecycleChange, args: issueRepoArgs()}
	_, err = repository.pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(jsonrpc.CodeInvalidParams), code)
	assert.Empty(t, api.take(), "a refused subscription reads nothing")

	single := &eventsSubscription{t: t, reg: reg, name: EventIssueLifecycleChange, args: issueArgs(7)}
	_, err = single.pollErr(0, 0)
	require.NoError(t, err, "one issue needs only the reader")
}
