package github

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	ghcontext "github.com/github/github-mcp-server/v2/pkg/context"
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

	// Deliveries that cannot concern this subscription, or that no area
	// recognizes, do not cause a read.
	ef.onDelivery("fixture", "widgets", issueDelivery("closed", 8))
	ef.onDelivery("fixture", "widgets", webhookforward.Delivery{Event: "ping", Body: []byte(`{"zen":"Keep it logically awesome."}`)})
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

func TestForwardingOverMCPLeavesTheClientContractUnchanged(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	// Cursors hold positions on GitHub's clock, which must not tick between
	// the plain and forwarded reads that are compared.
	api.date = eventsTestEpoch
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

type countingPoller struct {
	mu    sync.Mutex
	reads int
}

func (p *countingPoller) Poll(context.Context, events.Subscription, events.PollRequest) (events.PollResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads++
	return events.PollResult{State: json.RawMessage(`1`)}, nil
}

func (p *countingPoller) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reads
}

func TestOrganizationDeliveriesWakeOrganizationSubscriptions(t *testing.T) {
	t.Parallel()
	link := &fakeLink{}
	link.set(true, 1)
	ef := newEventForwarding(link)
	ef.areas = &forwardingCatalog{targets: map[string]forwardedTarget{}}
	ef.areas.register(forwardedArea{
		orgWebhooks: []string{"organization"},
		targets: map[string]forwardedTarget{"org.changed": func(events.Subscription) (string, string, string, bool) {
			return "Fixture", "", "members", true
		}},
		subjects: func(d webhookforward.Delivery) []string {
			if d.Event != "organization" {
				return nil
			}
			return []string{"members"}
		},
	})
	reader := &countingPoller{}
	poller := ef.Wrap(EventBackends{"org.changed": {Poller: reader}})["org.changed"].Poller
	sub := events.Subscription{Event: "org.changed", Key: "org.changed:fixture"}
	poll := func(state json.RawMessage) json.RawMessage {
		res, err := poller.Poll(context.Background(), sub, events.PollRequest{State: state})
		require.NoError(t, err)
		return res.State
	}

	state := poll(nil)
	state = poll(state)
	assert.Equal(t, 1, reader.count(), "the organization's link covers the subscription")
	assert.Contains(t, link.watched, "Fixture/", "an organization is watched with no repository")

	ef.onDelivery("fixture", "widgets", webhookforward.Delivery{Event: "organization"})
	poll(state)
	assert.Equal(t, 1, reader.count(), "a repository's delivery does not concern the organization")

	ef.onDelivery("fixture", "", webhookforward.Delivery{Event: "organization"})
	poll(state)
	assert.Equal(t, 2, reader.count())
}

// gatedForwarding forwards one subscription, to "thing.changed" in
// fixture/widgets, over a reader whose reads each wait for the test to answer
// them, so tests can overlap reads in the order they choose.
type gatedForwarding struct {
	t      *testing.T
	ef     *EventForwarding
	poller events.Poller
	reads  chan chan events.PollResult
	// ctx is what polls are made with.
	ctx context.Context
}

func newGatedForwarding(t *testing.T) *gatedForwarding {
	t.Helper()
	link := &fakeLink{}
	link.set(true, 1)
	ef := newEventForwarding(link)
	ef.areas = &forwardingCatalog{targets: map[string]forwardedTarget{}}
	ef.areas.register(forwardedArea{
		webhooks: []string{"thing"},
		targets: map[string]forwardedTarget{"thing.changed": func(events.Subscription) (string, string, string, bool) {
			return "fixture", "widgets", "thing", true
		}},
		subjects: func(webhookforward.Delivery) []string { return []string{"thing"} },
	})
	g := &gatedForwarding{t: t, ef: ef, reads: make(chan chan events.PollResult), ctx: context.Background()}
	g.poller = ef.Wrap(EventBackends{"thing.changed": {Poller: g}})["thing.changed"].Poller
	return g
}

// Poll is the API read that forwarding wraps.
func (g *gatedForwarding) Poll(context.Context, events.Subscription, events.PollRequest) (events.PollResult, error) {
	answer := make(chan events.PollResult)
	g.reads <- answer
	return <-answer, nil
}

// clock gives the forwarding a fake clock and returns what advances it.
func (g *gatedForwarding) clock() func(time.Duration) {
	var mu sync.Mutex
	now := time.Now()
	g.ef.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	return func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
	}
}

func (g *gatedForwarding) deliver() {
	g.ef.onDelivery("fixture", "widgets", webhookforward.Delivery{Event: "thing"})
}

func (g *gatedForwarding) start(state string) <-chan events.PollResult {
	done := make(chan events.PollResult, 1)
	go func() {
		res, err := g.poller.Poll(g.ctx, events.Subscription{Event: "thing.changed", Key: "thing"},
			events.PollRequest{State: json.RawMessage(state), MaxEvents: 1})
		assert.NoError(g.t, err)
		done <- res
	}()
	return done
}

// covered polls from state and requires the answer to come without a read.
func (g *gatedForwarding) covered(state, why string) events.PollResult {
	g.t.Helper()
	done := g.start(state)
	select {
	case res := <-done:
		return res
	case answer := <-g.reads:
		answer <- events.PollResult{State: json.RawMessage(state)}
		<-done
		g.t.Fatalf("poll from %s read the API: %s", state, why)
		return events.PollResult{}
	}
}

// gatedRead is a read in flight, finished when the test answers it.
type gatedRead struct {
	answer chan<- events.PollResult
	done   <-chan events.PollResult
}

func (r gatedRead) finish(res events.PollResult) events.PollResult {
	r.answer <- res
	return <-r.done
}

// read polls from state and requires the poll to read the API.
func (g *gatedForwarding) read(state, why string) gatedRead {
	g.t.Helper()
	done := g.start(state)
	select {
	case answer := <-g.reads:
		return gatedRead{answer: answer, done: done}
	case <-done:
		g.t.Fatalf("poll from %s was answered without a read: %s", state, why)
		return gatedRead{}
	}
}

func positionedAt(state string) events.PollResult {
	return events.PollResult{State: json.RawMessage(state)}
}

func TestOverlappingReadsCannotHideADelivery(t *testing.T) {
	t.Parallel()
	g := newGatedForwarding(t)
	g.read("0", "nothing has been read yet").finish(positionedAt("1"))
	g.covered("1", "the read covers its position")

	g.deliver()
	slow := g.read("1", "a delivery arrived")
	fast := g.read("1", "the delivery stays pending while the read it woke is in flight")
	fast.finish(positionedAt("2"))
	slow.finish(positionedAt("1"))
	g.covered("2", "the read that began last is the one kept")
	g.read("1", "a read that finished late does not vouch for its older position").finish(positionedAt("2"))

	g.deliver()
	during := g.read("2", "a delivery arrived")
	g.deliver()
	during.finish(positionedAt("3"))
	g.read("3", "a delivery during a read is not settled by it").finish(positionedAt("3"))
	g.covered("3", "the delivery has been read")
}

func TestWhatAReadSawIsOnlyServedToItsCredential(t *testing.T) {
	t.Parallel()
	g := newGatedForwarding(t)
	as := func(token string) context.Context {
		return ghcontext.WithTokenInfo(context.Background(), &ghcontext.TokenInfo{Token: token})
	}

	g.ctx = as("alice")
	g.read("0", "nothing has been read yet").finish(positionedAt("1"))
	g.covered("1", "alice's read covers her position")

	g.ctx = as("mallory")
	g.read("1", "another caller presenting the same cursor must read for itself").finish(positionedAt("1"))
	g.covered("1", "once it has, its own read covers it")

	g.ctx = as("alice")
	g.covered("1", "callers do not displace each other")

	g.ctx = context.Background()
	g.ef.credential = func(context.Context) string { return "before refresh" }
	g.read("1", "a token from no request is a credential too").finish(positionedAt("1"))
	g.ef.credential = func(context.Context) string { return "after refresh" }
	g.read("1", "a refreshed token reads afresh").finish(positionedAt("1"))
}

func TestForwardingKeepsTheUpstreamsInterval(t *testing.T) {
	t.Parallel()
	g := newGatedForwarding(t)
	advance := g.clock()

	out := g.read("0", "nothing has been read yet").finish(events.PollResult{State: json.RawMessage(`1`), NextPoll: time.Minute})
	assert.Equal(t, time.Minute, out.NextPoll, "a read passes on the interval its upstream asked for")
	assert.Equal(t, time.Minute, g.covered("1", "nothing was delivered").NextPoll, "and so does every poll answered from memory")

	// An early delivery waits for the interval: a read before it could not
	// see the change, but would settle the delivery.
	advance(10 * time.Second)
	g.deliver()
	assert.Equal(t, time.Minute, g.covered("1", "the upstream's interval has not passed").NextPoll)
	advance(50 * time.Second)
	out = g.read("1", "the interval has passed and a delivery is pending").finish(events.PollResult{State: json.RawMessage(`2`), NextPoll: time.Second})
	assert.Equal(t, forwardedPollInterval, out.NextPoll, "forwarding's pace applies when the upstream asks for less")
	assert.Equal(t, forwardedPollInterval, g.covered("2", "the upstream's shorter interval has not passed").NextPoll)

	advance(time.Second)
	g.read("2", "the upstream's interval has passed").finish(positionedAt("2"))
	assert.Equal(t, forwardedPollInterval, g.covered("2", "with no interval, only a delivery prompts a read").NextPoll)

	g.deliver()
	g.read("2", "nothing holds the delivery back").finish(events.PollResult{State: json.RawMessage(`3`), NextPoll: time.Minute, Paced: true})
	assert.Equal(t, forwardedPollInterval, g.covered("3", "a source's own pace is not an upstream interval").NextPoll)
	g.deliver()
	out = g.read("3", "a source's own pace does not hold back a delivery").finish(events.PollResult{State: json.RawMessage(`3`), NextPoll: time.Minute, Paced: true})
	assert.Equal(t, forwardedPollInterval, out.NextPoll, "nor slows down polls that forwarding makes cheap")
}

func TestALaggingUpstreamIsReadAgainOnceItsIntervalPasses(t *testing.T) {
	t.Parallel()
	g := newGatedForwarding(t)
	advance := g.clock()
	lagging := func(state string) events.PollResult {
		return events.PollResult{State: json.RawMessage(state), NextPoll: time.Minute}
	}

	g.read("0", "nothing has been read yet").finish(lagging("1"))
	g.deliver()
	advance(time.Minute)
	// The upstream has not caught up with the delivery yet, and answers as
	// before.
	g.read("1", "a delivery is pending").finish(lagging("1"))
	advance(time.Minute - time.Second)
	g.covered("1", "the upstream's interval has not passed")
	advance(time.Second)
	g.read("1", "the change the delivery announced may not have been seen yet").finish(lagging("2"))
}
