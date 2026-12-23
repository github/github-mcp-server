package github

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeLink stands in for webhook forwarding: tests choose whether the link is
// up and under which connection.
type fakeLink struct {
	mu      sync.Mutex
	current webhookforward.Status
	watched []string
}

func (l *fakeLink) Watch(owner, repo string) webhookforward.Status {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.watched = append(l.watched, owner+"/"+repo)
	return l.current
}

func (l *fakeLink) set(up bool, epoch uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.current = webhookforward.Status{Up: up, Epoch: epoch}
}

func newForwardedRegistry(t *testing.T, client *gogithub.Client, link *fakeLink) (*events.Registry, *EventForwarding) {
	t.Helper()
	ef := newEventForwarding(link)
	reg, err := NewEventsRegistry(
		ef.Wrap(RESTEventBackends(func(context.Context) (*gogithub.Client, error) { return client, nil })),
		EventAccess{ToolConfigured: func(string) bool { return true }},
	)
	require.NoError(t, err)
	return reg, ef
}

func issueDelivery(action string, number int) webhookforward.Delivery {
	return webhookforward.Delivery{Event: "issues", Body: []byte(`{"action":"` + action + `","issue":{"number":` + strconv.Itoa(number) + `}}`)}
}

func runDelivery(action string, id int64) webhookforward.Delivery {
	return webhookforward.Delivery{Event: "workflow_run", Body: []byte(`{"action":"` + action + `","workflow_run":{"id":` + strconv.FormatInt(id, 10) + `}}`)}
}

func occurrencesJSON(t *testing.T, out *events.PollOutcome) string {
	t.Helper()
	raw, err := json.Marshal(out.Events)
	require.NoError(t, err)
	return string(raw)
}

func TestForwardingAnswersCoveredPollsWithoutReadingTheAPI(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(7, false)
	link := &fakeLink{}
	link.set(true, 1)
	reg, _ := newForwardedRegistry(t, client, link)

	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	assert.NotEmpty(t, api.takeRequests(), "the first poll reads the API to position the subscription")

	cursor := *sub.cursor
	for range 3 {
		out := sub.poll(0, 0)
		assert.Empty(t, out.Events)
		assert.Equal(t, forwardedPollInterval, out.NextPoll, "cheap polls may come quickly")
		assert.Equal(t, cursor, out.Cursor, "a covered poll leaves the position where it was")
	}
	assert.Empty(t, api.takeRequests(), "covered polls cost no API requests")
	assert.Contains(t, link.watched, "fixture/widgets", "every poll keeps the repository's link alive")
}

func TestADeliveryTriggersAReadThatYieldsWhatPollingYields(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(7, false)
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)
	forwarded := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	polled := subscribe(t, restRegistry(t, client), EventIssueLifecycleChange, issueArgs(7))
	api.takeRequests()

	api.addIssueEvents(7,
		issueEvent(3, "closed"),
		issueEvent(4, "labeled", withLabel("bug")),
		issueEvent(5, "subscribed"),
		issueEvent(6, "assigned", withAssignee(99)),
	)

	// Deliveries that cannot concern this subscription, or that are not
	// lifecycle changes, do not cause a read.
	ef.onDelivery("fixture", "widgets", issueDelivery("closed", 8))
	ef.onDelivery("fixture", "widgets", issueDelivery("deleted", 7))
	ef.onDelivery("fixture", "widgets", runDelivery("completed", 7))
	ef.onDelivery("fixture", "widgets", webhookforward.Delivery{Event: "issues", Body: []byte(`not json`)})
	ef.onDelivery("fixture", "other", issueDelivery("closed", 7))
	assert.Empty(t, forwarded.poll(0, 0).Events)
	assert.Empty(t, api.takeRequests())

	ef.onDelivery("Fixture", "Widgets", issueDelivery("closed", 7))
	out := forwarded.poll(0, 0)
	assert.Equal(t, []string{"3", "4", "6"}, ids(out.Events))
	assert.NotEmpty(t, api.takeRequests())

	want := polled.poll(0, 0)
	assert.JSONEq(t, occurrencesJSON(t, want), occurrencesJSON(t, out), "occurrences, event IDs and payloads are those of polling")
	assert.Equal(t, want.Cursor, out.Cursor, "so is the position, and the sources can be swapped mid-stream")

	assert.Empty(t, forwarded.poll(0, 0).Events)
	api.takeRequests()
	assert.Empty(t, forwarded.poll(0, 0).Events)
	assert.Empty(t, api.takeRequests(), "covered again once the delivery has been read")
}

func TestADeliveryCannotInjectAnOccurrence(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(7, false)
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	// A delivery only says that something may have changed. What it claims
	// never reaches a client; only what the API reports does.
	ef.onDelivery("fixture", "widgets", webhookforward.Delivery{Event: "issues", Body: []byte(
		`{"action":"labeled","label":{"name":"secret"},"issue":{"number":7,"title":"private title"}}`)})
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestWithoutALinkEveryPollReadsTheAPIAndAReconnectResyncs(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(7, false)
	link := &fakeLink{}
	reg, _ := newForwardedRegistry(t, client, link)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	api.addIssueEvents(7, issueEvent(3, "closed"))
	api.takeRequests()
	out := sub.poll(0, 0)
	assert.Equal(t, []string{"3"}, ids(out.Events))
	assert.NotEmpty(t, api.takeRequests())
	assert.Equal(t, events.DefaultNextPoll, out.NextPoll, "plain polling keeps its usual pace")
	sub.poll(0, 0)
	assert.NotEmpty(t, api.takeRequests(), "without a link nothing is ever assumed")

	// The link comes up: one read puts the subscription under its epoch.
	link.set(true, 1)
	api.addIssueEvents(7, issueEvent(4, "reopened"))
	api.takeRequests()
	out = sub.poll(0, 0)
	assert.Equal(t, []string{"4"}, ids(out.Events))
	assert.Equal(t, forwardedPollInterval, out.NextPoll)
	api.takeRequests()
	sub.poll(0, 0)
	assert.Empty(t, api.takeRequests())

	// A change whose delivery was lost to a reconnect is found by the read the
	// new epoch forces.
	api.addIssueEvents(7, issueEvent(5, "closed"))
	link.set(true, 2)
	assert.Equal(t, []string{"5"}, ids(sub.poll(0, 0).Events))
	api.takeRequests()
	assert.Empty(t, sub.poll(0, 0).Events)
	assert.Empty(t, api.takeRequests())

	// A dropped link falls back to reading at once.
	link.set(false, 2)
	api.addIssueEvents(7, issueEvent(6, "labeled", withLabel("bug")))
	assert.Equal(t, []string{"6"}, ids(sub.poll(0, 0).Events))
}

func TestAPositionOtherThanTheLastReadIsServedFromTheAPI(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(7, false)
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	start := *sub.cursor

	api.addIssueEvents(7, issueEvent(3, "closed"))
	ef.onDelivery("fixture", "widgets", issueDelivery("closed", 7))
	assert.Equal(t, []string{"3"}, ids(sub.poll(0, 0).Events))

	// A client resuming from an earlier cursor must get what followed it, not
	// a covered, empty answer.
	sub.cursor = &start
	api.takeRequests()
	assert.Equal(t, []string{"3"}, ids(sub.poll(0, 0).Events))
	assert.NotEmpty(t, api.takeRequests())
}

func TestACoveredSubscriptionIsReconciledPeriodically(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(7, false)
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)
	clock := time.Now()
	ef.now = func() time.Time { return clock }
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	// A delivery GitHub never sent leaves the change unseen only until the
	// reconcile interval ends.
	api.addIssueEvents(7, issueEvent(3, "closed"))
	clock = clock.Add(forwardedReconcileInterval - time.Second)
	assert.Empty(t, sub.poll(0, 0).Events)
	clock = clock.Add(2 * time.Second)
	assert.Equal(t, []string{"3"}, ids(sub.poll(0, 0).Events))
	api.takeRequests()
	assert.Empty(t, sub.poll(0, 0).Events)
	assert.Empty(t, api.takeRequests())
}

func TestAReadThatStopsShortIsContinuedImmediately(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(7, false)
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	api.addIssueEvents(7, issueEvent(3, "closed"), issueEvent(4, "reopened"), issueEvent(5, "closed"))
	ef.onDelivery("fixture", "widgets", issueDelivery("closed", 7))

	first := sub.poll(1, 0)
	assert.Equal(t, []string{"3"}, ids(first.Events))
	assert.True(t, first.HasMore)
	assert.Zero(t, first.NextPoll, "more is available now")
	assert.Equal(t, []string{"4"}, ids(sub.poll(1, 0).Events), "the rest is read although no new delivery arrived")
	assert.Equal(t, []string{"5"}, ids(sub.poll(1, 0).Events))
	api.takeRequests()
	assert.Empty(t, sub.poll(1, 0).Events)
	assert.Empty(t, api.takeRequests())
}

func TestAFailedReadIsNotMistakenForQuiet(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(7, false)
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	api.addIssueEvents(7, issueEvent(3, "closed"))
	ef.onDelivery("fixture", "widgets", issueDelivery("closed", 7))
	api.fail("/repos/fixture/widgets/issues/7", status(http.StatusForbidden))
	_, err := sub.pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeForbidden), code)

	api.mu.Lock()
	delete(api.failures, "/repos/fixture/widgets/issues/7")
	api.mu.Unlock()
	assert.Equal(t, []string{"3"}, ids(sub.poll(0, 0).Events), "the next poll reads again although no delivery followed")
}

func TestForwardedWorkflowRunCompletionsMatchPolling(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setRun(5, workflowRun(5, 1, "in_progress", ""))
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)
	forwarded := subscribe(t, reg, EventWorkflowRunCompleted, runArgs(5))
	polled := subscribe(t, restRegistry(t, client), EventWorkflowRunCompleted, runArgs(5))
	api.takeRequests()

	api.setRun(5, workflowRun(5, 1, "completed", "success"))
	ef.onDelivery("fixture", "widgets", runDelivery("requested", 5))
	ef.onDelivery("fixture", "widgets", runDelivery("in_progress", 5))
	assert.Empty(t, forwarded.poll(0, 0).Events, "only a completion is a reason to read")
	assert.Empty(t, api.takeRequests())

	ef.onDelivery("fixture", "widgets", runDelivery("completed", 5))
	out := forwarded.poll(0, 0)
	assert.Equal(t, []string{"actions-run:5:1"}, ids(out.Events))
	assert.JSONEq(t, occurrencesJSON(t, polled.poll(0, 0)), occurrencesJSON(t, out))

	// A rerun completes under the same run ID with a higher attempt.
	api.setRun(5, workflowRun(5, 1, "completed", "success"), workflowRun(5, 2, "completed", "failure"))
	ef.onDelivery("fixture", "widgets", runDelivery("completed", 5))
	out = forwarded.poll(0, 0)
	assert.Equal(t, []string{"actions-run:5:2"}, ids(out.Events))
	assert.JSONEq(t, occurrencesJSON(t, polled.poll(0, 0)), occurrencesJSON(t, out))
}

func TestForwardingNeverReportsPullRequests(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(9, true, issueEvent(1, "closed"))
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)

	raw, err := json.Marshal(issueArgs(9))
	require.NoError(t, err)
	for range 2 {
		ef.onDelivery("fixture", "widgets", issueDelivery("closed", 9))
		_, err = reg.Poll(context.Background(), events.PollParams{Name: EventIssueLifecycleChange, Arguments: raw})
		code, _ := rpcCode(t, err)
		assert.Equal(t, int64(events.CodeNotFound), code)
	}
	for _, request := range api.takeRequests() {
		assert.NotContains(t, request, "/events")
	}
}

func TestForwardingOverMCPLeavesTheClientContractUnchanged(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(7, false)
	link := &fakeLink{}
	link.set(true, 1)
	ef := newEventForwarding(link)

	flags := []string{FeatureFlagEvents}
	plain := newEventsServer(t, client, eventsServerOptions{flags: flags, toolsets: []string{"issues", "actions"}})
	forwarded := newEventsServer(t, client, eventsServerOptions{flags: flags, toolsets: []string{"issues", "actions"}, tune: func(cfg *MCPServerConfig, _ *inventory.Builder) {
		cfg.EventForwarding = ef
	}})

	list := func(session *mcp.ClientSession) string {
		res, err := mcp.CallCustomMethod[*events.ListParams, *events.ListResult](context.Background(), session, events.MethodList, &events.ListParams{})
		require.NoError(t, err)
		raw, err := json.Marshal(res.Events)
		require.NoError(t, err)
		return string(raw)
	}
	assert.JSONEq(t, list(plain), list(forwarded), "forwarding changes neither what is offered nor how")

	args, err := json.Marshal(issueArgs(7))
	require.NoError(t, err)
	poll := func(session *mcp.ClientSession, cursor *string) *events.PollResultBody {
		res, err := mcp.CallCustomMethod[*events.PollRequestParams, *events.PollResultBody](context.Background(), session, events.MethodPoll,
			&events.PollRequestParams{Name: EventIssueLifecycleChange, Arguments: args, Cursor: cursor})
		require.NoError(t, err)
		return res
	}
	plainStart, forwardedStart := poll(plain, nil), poll(forwarded, nil)
	api.addIssueEvents(7, issueEvent(3, "closed"), issueEvent(4, "unlabeled", withLabel("bug")))
	ef.onDelivery("fixture", "widgets", issueDelivery("closed", 7))
	plainOut, forwardedOut := poll(plain, &plainStart.Cursor), poll(forwarded, &forwardedStart.Cursor)

	require.Len(t, forwardedOut.Events, 2)
	plainJSON, err := json.Marshal(plainOut.Events)
	require.NoError(t, err)
	forwardedJSON, err := json.Marshal(forwardedOut.Events)
	require.NoError(t, err)
	assert.JSONEq(t, string(plainJSON), string(forwardedJSON))
	assert.Equal(t, plainOut.Cursor, forwardedOut.Cursor)
}

type stubPoller struct{}

func (*stubPoller) Poll(context.Context, events.Subscription, events.PollRequest) (events.PollResult, error) {
	return events.PollResult{}, nil
}

func TestWrapOnlyGatesPollersItUnderstands(t *testing.T) {
	t.Parallel()
	ef := newEventForwarding(&fakeLink{})
	custom := &stubPoller{}
	wrapped := ef.Wrap(EventBackends{
		EventIssueLifecycleChange: {},
		EventWorkflowRunCompleted: {Poller: custom},
		"custom.event":            {Poller: custom},
	})
	assert.Nil(t, wrapped[EventIssueLifecycleChange].Poller, "a backend that cannot poll stays that way")
	assert.NotSame(t, custom, wrapped[EventWorkflowRunCompleted].Poller)
	assert.Same(t, custom, wrapped["custom.event"].Poller)
}

func TestTrackedSubscriptionsAreBounded(t *testing.T) {
	t.Parallel()
	ef := newEventForwarding(&fakeLink{})
	clock := time.Now()
	ef.now = func() time.Time { return clock }
	for i := range 2 * maxForwardedSubscriptions {
		clock = clock.Add(time.Second)
		ef.covered(strconv.Itoa(i), "fixture/widgets", "issue:"+strconv.Itoa(i), nil, webhookforward.Status{})
	}
	assert.Len(t, ef.subs, maxForwardedSubscriptions)
	assert.Contains(t, ef.subs, strconv.Itoa(2*maxForwardedSubscriptions-1), "the least recently used go first")
	assert.NotContains(t, ef.subs, "0")
}
