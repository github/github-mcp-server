package github

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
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
	"github.com/shurcooL/githubv4"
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
	// date, when set, is GitHub's clock in Date headers; the real time otherwise.
	date time.Time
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
	if !f.date.IsZero() {
		w.Header().Set("Date", f.date.Format(http.TimeFormat))
	}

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

// subscriptionArgumentsCase is one subscription request a contract accepts or
// rejects.
type subscriptionArgumentsCase struct {
	name  string
	args  string
	valid bool
}

// assertSubscriptionArguments checks which subscription requests a contract
// accepts, and that it rejects the others as invalid parameters.
func assertSubscriptionArguments(t *testing.T, contract *events.Contract, cases []subscriptionArgumentsCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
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

// onlyEvents limits a connection to the named events, served by the backends
// it would otherwise get, so a test asserts about those events alone whatever
// else the areas register. It composes with another tune.
func onlyEvents(client *gogithub.Client, tune func(*MCPServerConfig, *inventory.Builder), names ...string) func(*MCPServerConfig, *inventory.Builder) {
	return func(cfg *MCPServerConfig, b *inventory.Builder) {
		if tune != nil {
			tune(cfg, b)
		}
		all := cfg.EventBackends
		if all == nil {
			all = RESTEventBackends(func(context.Context) (*gogithub.Client, error) { return client, nil })
			addEventBackends(all, GraphQLEventBackends(func(context.Context) (*githubv4.Client, error) {
				return nil, errors.New("no GraphQL client in this test")
			}))
		}
		cfg.EventBackends = EventBackends{}
		for _, name := range names {
			if backend, ok := all[name]; ok {
				cfg.EventBackends[name] = backend
			}
		}
	}
}

func TestEventsAreOffByDefaultAndFollowTheirReaderTools(t *testing.T) {
	t.Parallel()
	_, client := newFakeGitHub(t)

	// The base events are asserted on their own, so the cases hold whatever
	// other events their toolsets offer.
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
				session := newEventsServer(t, client, eventsServerOptions{
					flags: tc.flags, toolsets: tc.toolsets, lockdown: tc.lockdown, method: method,
					tune: onlyEvents(client, tc.tune, both...),
				})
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

func TestEventAuthorizationRunsBeforeAnyRead(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(1, false)

	var authorized atomic.Bool
	session := newEventsServer(t, client, eventsServerOptions{
		flags:    []string{FeatureFlagEvents},
		toolsets: []string{"issues"},
		tune: onlyEvents(client, func(cfg *MCPServerConfig, _ *inventory.Builder) {
			cfg.EventAuthorization = func(context.Context) error {
				if authorized.Load() {
					return nil
				}
				return events.Forbidden("authorize at https://example.com/login")
			}
		}, EventIssueLifecycleChange),
	})
	args, err := json.Marshal(issueArgs(1))
	require.NoError(t, err)
	poll := func(name string) error {
		_, err := mcp.CallCustomMethod[*events.PollRequestParams, *events.PollResultBody](context.Background(), session, events.MethodPoll,
			&events.PollRequestParams{Name: name, Arguments: args})
		return err
	}
	api.takeRequests()

	code, _ := rpcCode(t, poll("no.such.event"))
	assert.Equal(t, int64(events.CodeNotFound), code, "requests are validated before authorization")

	err = poll(EventIssueLifecycleChange)
	code, _ = rpcCode(t, err)
	assert.Equal(t, int64(events.CodeForbidden), code)
	assert.ErrorContains(t, err, "https://example.com/login")
	assert.Empty(t, api.takeRequests(), "nothing is read before authorization")

	authorized.Store(true)
	require.NoError(t, poll(EventIssueLifecycleChange))
	assert.NotEmpty(t, api.takeRequests())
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
	listed := listedEvents(t, session)
	assert.Contains(t, listed, EventWorkflowRunCompleted)
	assert.NotContains(t, listed, EventIssueLifecycleChange)

	onlyNonPolling := newEventsServer(t, client, eventsServerOptions{flags: []string{FeatureFlagEvents}, toolsets: []string{"issues"}, tune: func(cfg *MCPServerConfig, _ *inventory.Builder) {
		cfg.EventBackends = EventBackends{EventIssueLifecycleChange: {}}
	}})
	assert.False(t, advertisesEvents(onlyNonPolling), "nothing is advertised that cannot be served")
	assert.Empty(t, listedEvents(t, onlyNonPolling))
}

// TestEventOwnerAndRepoAreMirroredLikeTools covers every registered event whose
// arguments name a repository: owner and repo carry the headers tools use, and
// a poll's mirrors of them must match the arguments.
func TestEventOwnerAndRepoAreMirroredLikeTools(t *testing.T) {
	t.Parallel()
	args := json.RawMessage(`{"owner":"octo","repo":"hello"}`)
	mirrors := func(values map[string]string) http.Header {
		header := http.Header{}
		for prop, value := range values {
			header.Set("Mcp-Param-"+inventory.HeaderParams[prop], value)
		}
		return header
	}
	checked := 0
	for _, def := range registeredEvents.definitions {
		name, schema := def.contract.Definition.Name, def.contract.Definition.InputSchema
		if schema.Properties["owner"] == nil || schema.Properties["repo"] == nil {
			continue
		}
		for prop, header := range inventory.HeaderParams {
			assert.Equalf(t, header, schema.Properties[prop].Extra["x-mcp-header"], "event %q argument %q", name, prop)
		}
		assert.NoErrorf(t, ValidateEventParamHeaders(mirrors(map[string]string{"owner": "octo", "repo": "hello"}), name, args), "event %q", name)
		for _, header := range []http.Header{
			mirrors(map[string]string{"owner": "octo", "repo": "other"}),
			mirrors(map[string]string{"owner": "octo"}),
		} {
			code, _ := rpcCode(t, ValidateEventParamHeaders(header, name, args))
			assert.Equalf(t, int64(events.CodeHeaderMismatch), code, "event %q with %v", name, header)
		}
		checked++
	}
	require.Positive(t, checked, "some event names a repository")
}

func TestEventsAPIErrorReportsAnUnavailableTargetAsNotFound(t *testing.T) {
	t.Parallel()
	tests := []struct {
		status int
		code   int64
	}{
		{status: http.StatusNotFound, code: events.CodeNotFound},
		{status: http.StatusGone, code: events.CodeNotFound},
		{status: http.StatusForbidden, code: events.CodeForbidden},
	}
	for _, tc := range tests {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			resp := &gogithub.Response{Response: &http.Response{StatusCode: tc.status}}
			err := eventsAPIError("reading issue events", "issue", resp, errors.New(http.StatusText(tc.status)))
			code, _ := rpcCode(t, err)
			assert.Equal(t, tc.code, code)
		})
	}
}
