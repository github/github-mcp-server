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
	"github.com/github/github-mcp-server/v2/pkg/http/transport"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const repoEventPath = "/repos/fixture/widgets"

func repositoryEventTestArgs() map[string]any {
	return map[string]any{"owner": "fixture", "repo": "widgets"}
}

func repoJSON(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}
}

func assertRepoData(t *testing.T, got *events.PollOutcome, name string, want RepositoryEventData) {
	t.Helper()
	require.Len(t, got.Events, 1)
	event := got.Events[0]
	assert.Equal(t, name, event.Name)
	assert.NotEmpty(t, event.EventID)
	assert.False(t, event.Timestamp.IsZero())
	assert.Equal(t, want, event.Data)
	for _, def := range repositoryEventDefinitions {
		if def.contract.Definition.Name == name {
			assertMatchesSchema(t, def.contract.Definition.PayloadSchema, event.Data)
			return
		}
	}
	t.Fatalf("missing contract for %s", name)
}

func TestRepositoryEventsFollowToolsets(t *testing.T) {
	t.Parallel()
	_, client := newFakeGitHub(t)
	var names []string
	for _, def := range repositoryEventDefinitions {
		names = append(names, def.contract.Definition.Name)
	}
	for _, tc := range []struct {
		toolset string
		want    []string
	}{
		{"stargazers", []string{EventStarCreated, EventStarRemoved}},
		{"git", []string{EventRefChanged}},
		{"pull_requests", []string{EventCommitStatusChanged}},
		{"repos", []string{
			EventBranchPushed, EventBranchCreated, EventBranchDeleted, EventTagCreated, EventTagDeleted,
			EventCommitAdded, EventFileChanged, EventForkCreated,
			EventReleaseCreated, EventReleasePublished, EventReleaseEdited, EventReleaseDeleted,
			EventRepositoryCreated, EventRepositoryArchived, EventRepositoryUnarchived,
			EventRepositoryRenamed, EventRepositoryTransferred, EventRepositoryVisibilityChanged,
			EventCollaboratorAdded, EventCollaboratorRemoved,
		}},
	} {
		session := newEventsServer(t, client, eventsServerOptions{
			flags: []string{FeatureFlagEvents}, toolsets: []string{tc.toolset},
			tune: onlyEvents(client, nil, names...),
		})
		assert.ElementsMatch(t, tc.want, listedEvents(t, session), tc.toolset)
	}
}

func TestRepositoryEventInputValidation(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)
	for _, tc := range []struct{ name, args string }{
		{EventBranchPushed, `{"owner":"o","repo":"r","ref":"refs/tags/v1"}`},
		{EventRefChanged, `{"owner":"o","repo":"r","ref":"refs/heads/../main"}`},
		{EventRefChanged, `{"owner":"o","repo":"r","ref":"refs/heads/"}`},
		{EventCommitAdded, `{"owner":"o","repo":"r"}`},
		{EventFileChanged, `{"owner":"o","repo":"r","ref":"refs/heads/main","path":"../outside"}`},
		{EventCommitStatusChanged, `{"owner":"o","repo":"r","sha":"main"}`},
		{EventRepositoryArchived, `{"owner":"a/b","repo":"r"}`},
		{EventForkCreated, `{"owner":"o","repo":"r","path":"file"}`},
		{EventReleaseEdited, `{"owner":"o","repo":"r","release_id":-1}`},
	} {
		_, err := reg.Poll(t.Context(), events.PollParams{Name: tc.name, Arguments: json.RawMessage(tc.args)})
		code, _ := rpcCode(t, err)
		assert.Equal(t, int64(jsonrpc.CodeInvalidParams), code)
	}
	assert.Empty(t, api.takeRequests())
}

func TestRepositoryEventMirroredHeaders(t *testing.T) {
	t.Parallel()
	args := json.RawMessage(`{"owner":"fixture","repo":"widgets"}`)
	for _, def := range repositoryEventDefinitions {
		name := def.contract.Definition.Name
		headers := http.Header{"Mcp-Param-Owner": {"fixture"}, "Mcp-Param-Repo": {"widgets"}}
		require.NoError(t, ValidateEventParamHeaders(headers, name, args), name)
		for key := range headers {
			mismatch := headers.Clone()
			mismatch.Set(key, "other")
			code, _ := rpcCode(t, ValidateEventParamHeaders(mismatch, name, args))
			assert.Equal(t, int64(events.CodeHeaderMismatch), code, "%s: %s", name, key)
		}
	}
}

func repositoryFeedClient(t *testing.T, provider func() string) (*fakeGitHub, *gogithub.Client) {
	t.Helper()
	api, client := newFakeGitHub(t)
	auth := &transport.BearerAuthTransport{Token: "static", TokenProvider: provider, Transport: client.Client().Transport}
	client, err := gogithub.NewClient(gogithub.WithTransport(auth), gogithub.WithEnterpriseURLs(client.BaseURL(), client.UploadURL()))
	require.NoError(t, err)
	return api, client
}

func TestRepositoryFeedSharingFilteringAndWakeups(t *testing.T) {
	t.Parallel()
	api, client := repositoryFeedClient(t, nil)
	now := eventsTestEpoch
	backends := RESTEventBackends(func(context.Context) (*gogithub.Client, error) { return client, nil })
	backends[EventBranchPushed].Poller.(*repositoryPoller).now = func() time.Time { return now }
	link := &fakeLink{}
	link.set(true, 1)
	ef := newEventForwarding(link)
	ef.now = func() time.Time { return now }
	reg, err := NewEventsRegistry(ef.Wrap(backends), EventAccess{ToolConfigured: func(string) bool { return true }})
	require.NoError(t, err)
	api.fail(repoEventPath+"/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `W/"a"`)
		w.Header().Set("X-Poll-Interval", "60")
		repoJSON(`[{"id":"10","type":"IssuesEvent"}]`)(w, r)
	})
	tests := []struct {
		name, hook string
		want       RepositoryEventData
	}{
		{EventBranchCreated, "create", RepositoryEventData{Ref: "refs/heads/dev"}},
		{EventBranchDeleted, "delete", RepositoryEventData{Ref: "refs/heads/dev"}},
		{EventTagCreated, "create", RepositoryEventData{Ref: "refs/tags/v1"}},
		{EventTagDeleted, "delete", RepositoryEventData{Ref: "refs/tags/v1"}},
		{EventBranchPushed, "push", RepositoryEventData{Ref: "refs/heads/main", Before: "old", SHA: "new"}},
		{EventForkCreated, "fork", RepositoryEventData{RepositoryID: 22}},
		{EventStarCreated, "star", RepositoryEventData{Count: 1}},
	}
	subs := make(map[string]*eventsSubscription)
	for _, tc := range tests {
		args := repositoryEventTestArgs()
		if tc.name == EventBranchPushed {
			args["ref"] = "refs/heads/main"
		}
		subs[tc.name] = subscribe(t, reg, tc.name, args)
		assert.Contains(t, ForwardedWebhookEvents, tc.hook)
		ef.onDelivery("fixture", "widgets", webhookforward.Delivery{Event: tc.hook})
	}
	assert.Len(t, api.takeRequests(), 1, "one baseline read serves all feed interests")
	now = now.Add(time.Second)
	quiet := subs[EventBranchPushed].poll(0, 0)
	assert.Empty(t, quiet.Events)
	assert.Equal(t, time.Minute, quiet.NextPoll, "covered polls keep the upstream interval")
	assert.Empty(t, api.takeRequests(), "an early hint must respect X-Poll-Interval")

	api.fail(repoEventPath+"/events", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, `W/"a"`, r.Header.Get("If-None-Match"))
		w.Header().Set("X-Poll-Interval", "90")
		w.Header().Set("ETag", `"b"`)
		repoJSON(`[
			{"id":"19","type":"PushEvent","payload":{"ref":"refs/heads/other","head":"ignored"}},
			{"id":"18","type":"PushEvent","payload":{"ref":"refs/tags/v1","head":"ignored"}},
			{"id":"17","type":"WatchEvent","actor":{"id":33},"payload":{"action":"started"},"created_at":"2026-05-01T12:00:07Z"},
			{"id":"16","type":"ForkEvent","payload":{"forkee":{"id":22}},"created_at":"2026-05-01T12:00:06Z"},
			{"id":"15","type":"PushEvent","payload":{"ref":"refs/heads/main","head":"new","before":"old"},"created_at":"2026-05-01T12:00:05Z"},
			{"id":"14","type":"DeleteEvent","payload":{"ref_type":"tag","ref":"v1"},"created_at":"2026-05-01T12:00:04Z"},
			{"id":"13","type":"CreateEvent","payload":{"ref_type":"tag","ref":"v1"},"created_at":"2026-05-01T12:00:03Z"},
			{"id":"12","type":"DeleteEvent","payload":{"ref_type":"branch","ref":"dev"},"created_at":"2026-05-01T12:00:02Z"},
			{"id":"11","type":"CreateEvent","payload":{"ref_type":"branch","ref":"dev"},"created_at":"2026-05-01T12:00:01Z"},
			{"id":"10","type":"IssuesEvent"}
		]`)(w, r)
	})
	now = now.Add(time.Minute)
	for _, tc := range tests {
		assertRepoData(t, subs[tc.name].poll(0, 0), tc.name, tc.want)
	}
	assert.Len(t, api.takeRequests(), 1)
	ef.onDelivery("fixture", "widgets", webhookforward.Delivery{Event: "push"})
	now = now.Add(2 * time.Minute)
	api.fail(repoEventPath+"/events", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, `"b"`, r.Header.Get("If-None-Match"))
		w.Header().Set("X-Poll-Interval", "60")
		w.WriteHeader(http.StatusNotModified)
	})
	quiet = subs[EventBranchPushed].poll(0, 0)
	assert.Empty(t, quiet.Events)
	assert.Equal(t, time.Minute, quiet.NextPoll)
	assert.Len(t, api.takeRequests(), 1)

	// The push only becomes visible after the hint and a 304. It must
	// arrive at the feed's next refresh without a second webhook.
	now = now.Add(quiet.NextPoll)
	api.fail(repoEventPath+"/events", repoJSON(`[
		{"id":"20","type":"PushEvent","payload":{"ref":"refs/heads/main","head":"later","before":"new"},"created_at":"2026-05-01T12:01:05Z"},
		{"id":"19","type":"IssuesEvent"}
	]`))
	assertRepoData(t, subs[EventBranchPushed].poll(0, 0), EventBranchPushed, RepositoryEventData{Ref: "refs/heads/main", Before: "new", SHA: "later"})
}

func TestRepositoryFeedDrainsBacklogBeforeNextRefresh(t *testing.T) {
	t.Parallel()
	api, client := repositoryFeedClient(t, nil)
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)
	api.fail(repoEventPath+"/events", repoJSON(`[]`))
	sub := subscribe(t, reg, EventBranchCreated, repositoryEventTestArgs())
	api.fail(repoEventPath+"/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Poll-Interval", "60")
		repoJSON(`[
			{"id":"2","type":"CreateEvent","payload":{"ref_type":"branch","ref":"two"},"created_at":"2026-05-01T12:00:02Z"},
			{"id":"1","type":"CreateEvent","payload":{"ref_type":"branch","ref":"one"},"created_at":"2026-05-01T12:00:01Z"}
		]`)(w, r)
	})
	ef.onDelivery("fixture", "widgets", webhookforward.Delivery{Event: "create"})
	first := sub.poll(1, 0)
	assertRepoData(t, first, EventBranchCreated, RepositoryEventData{Ref: "refs/heads/one"})
	require.True(t, first.HasMore)
	assert.Zero(t, first.NextPoll)
	assert.Len(t, api.takeRequests(), 2)

	second := sub.poll(1, 0)
	assertRepoData(t, second, EventBranchCreated, RepositoryEventData{Ref: "refs/heads/two"})
	assert.False(t, second.HasMore)
	assert.Positive(t, second.NextPoll)
	assert.Empty(t, api.takeRequests(), "drain the cached page without another upstream read")
}

func TestRepositoryFeedDoesNotShareAcrossClients(t *testing.T) {
	t.Parallel()
	api, client := repositoryFeedClient(t, nil)
	otherAPI, otherClient := repositoryFeedClient(t, nil)
	api.fail(repoEventPath+"/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Poll-Interval", "60")
		repoJSON(`[{"id":"1"}]`)(w, r)
	})
	otherAPI.fail(repoEventPath+"/events", status(404))
	backends := RESTEventBackends(func(context.Context) (*gogithub.Client, error) { return client, nil })
	reg, err := NewEventsRegistry(backends, EventAccess{ToolConfigured: func(string) bool { return true }})
	require.NoError(t, err)
	sub := subscribe(t, reg, EventBranchCreated, repositoryEventTestArgs())
	client = otherClient
	_, err = sub.pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code)
}

func TestRepositoryFeedReauthorizesProviderClient(t *testing.T) {
	t.Parallel()
	token := "first"
	api, client := repositoryFeedClient(t, func() string { return token })
	api.fail(repoEventPath+"/events", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer first" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("X-Poll-Interval", "60")
		repoJSON(`[{"id":"1"}]`)(w, r)
	})
	sub := subscribe(t, restRegistry(t, client), EventBranchCreated, repositoryEventTestArgs())
	token = "second"
	_, err := sub.pollErr(0, 0)
	require.Error(t, err)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code)
}

func TestRepositoryFeedPageBoundary(t *testing.T) {
	t.Parallel()
	api, client := repositoryFeedClient(t, nil)
	now := eventsTestEpoch
	backends := repositoryEventBackends(func(context.Context) (*gogithub.Client, error) { return client, nil })
	backends[EventBranchCreated].Poller.(*repositoryPoller).now = func() time.Time { return now }
	reg, err := NewEventsRegistry(backends, EventAccess{ToolConfigured: func(string) bool { return true }})
	require.NoError(t, err)
	api.fail(repoEventPath+"/events", repoJSON(`[{"id":"1"}]`))
	sub := subscribe(t, reg, EventBranchCreated, repositoryEventTestArgs())
	baseline := sub.cursor
	const branch = `{"id":"2","type":"CreateEvent","payload":{"ref_type":"branch","ref":"dev"},"created_at":"2026-05-01T12:00:02Z"}`
	pages := func(first, second string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "2" {
				w.Header().Set("X-Poll-Interval", "120")
				repoJSON(second)(w, r)
				return
			}
			w.Header().Set("X-Poll-Interval", "60")
			w.Header().Set("Link", `<https://example.test/events?page=2>; rel="next"`)
			repoJSON(first)(w, r)
		}
	}
	api.fail(repoEventPath+"/events", pages(`[`+branch+`]`, `[{"id":"1"}]`))
	first := sub.poll(0, 0)
	require.Len(t, first.Events, 1)
	now = now.Add(time.Minute)
	const latest = `{"id":"4","type":"CreateEvent","payload":{"ref_type":"branch","ref":"latest"},"created_at":"2026-05-01T12:00:04Z"}`
	api.fail(repoEventPath+"/events", pages(`[`+latest+`,{"id":"3"}]`, `[`+branch+`,{"id":"1"}]`))
	sub.cursor = baseline
	backlog := sub.poll(1, 0)
	assert.Equal(t, ids(first.Events), ids(backlog.Events))
	assert.False(t, backlog.HasMore, "resuming needs a second page from GitHub")
	assert.Equal(t, 2*time.Minute, backlog.NextPoll)
	now = now.Add(backlog.NextPoll)
	assertRepoData(t, sub.poll(1, 0), EventBranchCreated, RepositoryEventData{Ref: "refs/heads/latest"})
}

func TestRepositoryCommitAndPathHistory(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)
	args := repositoryEventTestArgs()
	args["ref"] = "refs/heads/topic/x"
	base, topic, merge := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	for _, name := range []string{EventCommitAdded, EventFileChanged} {
		if name == EventFileChanged {
			args["path"] = "a #&/file.go"
		}
		api.fail(repoEventPath+"/commits", func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			assert.Equal(t, args["ref"], q.Get("sha"))
			assert.False(t, q.Has("path"), "baseline the ref tip, not the newest path match")
			w.Header().Set("Last-Modified", "Fri, 01 May 2026 12:00:00 GMT")
			repoJSON(fmt.Sprintf(`[{"sha":%q}]`, base))(w, r)
		})
		sub := subscribe(t, reg, name, args)
		api.fail(repoEventPath+"/commits", func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "Fri, 01 May 2026 12:00:00 GMT", r.Header.Get("If-Modified-Since"))
			w.Header().Set("X-Poll-Interval", "75")
			w.WriteHeader(http.StatusNotModified)
		})
		quiet := sub.poll(0, 0)
		assert.Empty(t, quiet.Events)
		assert.Equal(t, 75*time.Second, quiet.NextPoll)
		api.fail(repoEventPath+"/commits", func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if q.Has("path") {
				assert.Equal(t, args["path"], q.Get("path"))
				assert.Equal(t, merge, q.Get("sha"))
				repoJSON(fmt.Sprintf(`[{"sha":%q},{"sha":%q}]`, base, topic))(w, r)
				return
			}
			repoJSON(fmt.Sprintf(`[{"sha":%q},{"sha":%q},{"sha":%q}]`, merge, base, topic))(w, r)
		})
		api.fail(repoEventPath+"/compare/"+base+"..."+merge, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "2" {
				repoJSON(fmt.Sprintf(`{"status":"ahead","commits":[{"sha":%q,"commit":{"committer":{"date":"2026-05-01T12:02:00Z"}}}]}`, merge))(w, r)
				return
			}
			w.Header().Set("Link", `<https://example.test/compare?page=2>; rel="next"`)
			repoJSON(fmt.Sprintf(`{"status":"ahead","commits":[{"sha":%q,"commit":{"committer":{"date":"2026-05-01T12:01:00Z"}}}]}`, topic))(w, r)
		})
		first := sub.poll(1, 0)
		assertRepoData(t, first, name, RepositoryEventData{SHA: topic})
		assert.False(t, first.Truncated)
		if name == EventCommitAdded {
			require.True(t, first.HasMore)
			api.fail(repoEventPath+"/commits", status(500)) // draining must not re-resolve the moving ref
			second := sub.poll(1, 0)
			assertRepoData(t, second, name, RepositoryEventData{SHA: merge})
			assert.False(t, second.HasMore)
			api.fail(repoEventPath+"/commits", repoJSON(fmt.Sprintf(`[{"sha":%q}]`, merge)))
		} else {
			assert.False(t, first.HasMore, "the merge itself did not touch this path")
		}
		assert.Empty(t, sub.poll(0, 0).Events)
		api.fail(repoEventPath+"/commits", repoJSON(fmt.Sprintf(`[{"sha":%q}]`, base)))
		api.fail(repoEventPath+"/compare/"+merge+"..."+base, repoJSON(`{"status":"behind","commits":[]}`))
		rewritten := sub.poll(0, 0)
		assert.True(t, rewritten.Truncated)
		assert.Empty(t, rewritten.Events, "resetting to an ancestor adds no commits")
		api.fail(repoEventPath+"/commits", repoJSON(fmt.Sprintf(`[{"sha":%q}]`, topic)))
		api.fail(repoEventPath+"/compare/"+base+"..."+topic, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Poll-Interval", "60")
			status(404)(w, r)
		})
		gap := sub.poll(0, 0)
		assert.True(t, gap.Truncated, "no common ancestor")
		assert.Equal(t, time.Minute, gap.NextPoll)
		assert.False(t, sub.poll(0, 0).Truncated, "resume from the observed ref")
	}
}

func TestRepositoryStatusHistory(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	sha := strings.Repeat("a", 40)
	args := repositoryEventTestArgs()
	args["sha"] = sha
	path := repoEventPath + "/commits/" + sha + "/statuses"
	api.fail(path, repoJSON(`[]`))
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)
	sub := subscribe(t, reg, EventCommitStatusChanged, args)
	api.fail(path, repoJSON(fmt.Sprintf(`[
		{"id":3,"context":"ci","state":"success","created_at":%q},
		{"id":2,"context":"ci","state":"pending","created_at":%q},
		{"id":1,"context":"ci","state":"error","created_at":"2001-01-01T01:01:01Z"}
	]`, time.Now().UTC().Format(time.RFC3339), time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))))
	ef.onDelivery("fixture", "widgets", webhookforward.Delivery{Event: "status"})
	out := sub.poll(1, time.Hour)
	assert.True(t, out.Truncated)
	assert.True(t, out.HasMore)
	assertRepoData(t, out, EventCommitStatusChanged, RepositoryEventData{StatusID: 2, SHA: sha, Context: "ci", State: "pending"})
	assertRepoData(t, sub.poll(1, time.Hour), EventCommitStatusChanged, RepositoryEventData{StatusID: 3, SHA: sha, Context: "ci", State: "success"})
}

func TestRepositorySnapshotTransitions(t *testing.T) {
	t.Parallel()
	const (
		repoBefore = `{"id":1,"archived":false,"owner":{"id":5,"login":"fixture"},"name":"widgets","visibility":"public","stargazers_count":9}`
		repoAfter  = `{"id":1,"archived":true,"owner":{"id":6,"login":"new"},"name":"renamed","visibility":"private","stargazers_count":7}`
		draft      = `[{"id":11,"draft":true}]`
		release    = `[{"id":11,"draft":false}]`
	)
	for _, tc := range []struct {
		name, hook, endpoint, before, after string
		want                                RepositoryEventData
	}{
		{EventRepositoryArchived, "repository", "", repoBefore, repoAfter, RepositoryEventData{RepositoryID: 1}},
		{EventRepositoryUnarchived, "repository", "", repoAfter, repoBefore, RepositoryEventData{RepositoryID: 1}},
		{EventRepositoryRenamed, "repository", "", repoBefore, repoAfter, RepositoryEventData{RepositoryID: 1, Repo: "renamed"}},
		{EventRepositoryTransferred, "repository", "", repoBefore, repoAfter, RepositoryEventData{RepositoryID: 1, Owner: "new"}},
		{EventRepositoryVisibilityChanged, "repository", "", repoBefore, repoAfter, RepositoryEventData{RepositoryID: 1, Visibility: "private"}},
		{EventStarRemoved, "star", "", repoBefore, repoAfter, RepositoryEventData{Count: 2}},
		{EventReleaseCreated, "release", "/releases", `[]`, draft, RepositoryEventData{ReleaseID: 11}},
		{EventReleasePublished, "release", "/releases", draft, release, RepositoryEventData{ReleaseID: 11}},
		{EventReleasePublished, "release", "/releases", `[]`, release, RepositoryEventData{ReleaseID: 11}},
		{EventReleaseEdited, "release", "/releases", release, `[{"id":11,"body":"updated"}]`, RepositoryEventData{ReleaseID: 11}},
		{EventReleaseDeleted, "release", "/releases", release, `[]`, RepositoryEventData{ReleaseID: 11}},
		{EventCollaboratorAdded, "member", "/collaborators", `[{"id":1}]`, `[{"id":2},{"id":1}]`, RepositoryEventData{UserID: 2}},
		{EventCollaboratorRemoved, "member", "/collaborators", `[{"id":1},{"id":2}]`, `[{"id":1}]`, RepositoryEventData{UserID: 2}},
		{EventRefChanged, "push", "/git/ref/heads/feature/x", `{"object":{"sha":"old"}}`, `{"object":{"sha":"new"}}`, RepositoryEventData{Ref: "refs/heads/feature/x", Before: "old", SHA: "new"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, client := newFakeGitHub(t)
			link := &fakeLink{}
			link.set(true, 1)
			reg, ef := newForwardedRegistry(t, client, link)
			args := repositoryEventTestArgs()
			if tc.name == EventRefChanged {
				args["ref"] = tc.want.Ref
			}
			path := repoEventPath + tc.endpoint
			api.fail(path, repoJSON(tc.before))
			sub := subscribe(t, reg, tc.name, args)
			old := sub.cursor
			api.fail(path, repoJSON(tc.after))
			assert.Contains(t, ForwardedWebhookEvents, tc.hook)
			ef.onDelivery("other", "widgets", webhookforward.Delivery{Event: tc.hook})
			assert.Empty(t, sub.poll(0, 0).Events)
			ef.onDelivery("fixture", "widgets", webhookforward.Delivery{Event: tc.hook})
			out := sub.poll(0, 0)
			assertRepoData(t, out, tc.name, tc.want)
			ef.onDelivery("fixture", "widgets", webhookforward.Delivery{Event: tc.hook})
			assert.Empty(t, sub.poll(0, 0).Events)
			sub.cursor = old
			assert.Equal(t, ids(out.Events), ids(sub.poll(0, 0).Events), "retry of the same cursor")
		})
	}
}

func TestRepositoryCreationRequiresNewIdentityAndCreationTime(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)
	api.fail(repoEventPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Date", "Fri, 01 May 2026 12:00:00 GMT")
		w.WriteHeader(http.StatusNotFound)
	})
	sub := subscribe(t, reg, EventRepositoryCreated, repositoryEventTestArgs())
	api.fail(repoEventPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", "Fri, 01 May 2026 12:00:01 GMT")
		repoJSON(`{"id":1,"created_at":"2026-05-01T12:00:00Z"}`)(w, r)
	})
	assert.Empty(t, sub.poll(0, 0).Events, "same-second access is ambiguous")
	api.fail(repoEventPath, repoJSON(`{"id":2,"created_at":"2026-05-01T12:00:02Z"}`))
	assertRepoData(t, sub.poll(0, 0), EventRepositoryCreated, RepositoryEventData{RepositoryID: 2})
	assert.Empty(t, sub.poll(0, 0).Events)
	api.fail(repoEventPath, status(403))
	_, err := sub.pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeForbidden), code)
}

func TestRepositorySnapshotBoundaries(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)
	path := repoEventPath + "/collaborators"
	api.fail(path, repoJSON(`[]`))
	sub := subscribe(t, reg, EventCollaboratorAdded, repositoryEventTestArgs())
	api.fail(path, repoJSON(`[{"id":9},{"id":2},{"id":5}]`))
	first := sub.poll(1, 0)
	assert.True(t, first.HasMore)
	assertRepoData(t, first, EventCollaboratorAdded, RepositoryEventData{UserID: 2})
	out := sub.poll(2, 0)
	require.Len(t, out.Events, 2)
	assert.Equal(t, RepositoryEventData{UserID: 5}, out.Events[0].Data)
	assert.Equal(t, RepositoryEventData{UserID: 9}, out.Events[1].Data)
	assert.False(t, out.Truncated)
	assert.False(t, out.HasMore)
	assert.Empty(t, sub.poll(1, 0).Events)

	partial := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", `<https://example.test/list?page=2>; rel="next"`)
		repoJSON(`[{"id":20}]`)(w, r)
	}
	api.fail(path, partial)
	_, err := sub.pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeResourceExhausted), code)

	path = repoEventPath + "/releases"
	api.fail(path, repoJSON(`[{"id":10}]`))
	sub = subscribe(t, reg, EventReleaseDeleted, repositoryEventTestArgs())
	api.fail(path, partial)
	api.fail(path+"/10", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Poll-Interval", "75")
		repoJSON(`{"id":10}`)(w, r)
	})
	out = sub.poll(0, 0)
	assert.False(t, out.Truncated)
	assert.Empty(t, out.Events, "being pushed off the first page isn't a deletion")
	assert.Equal(t, 75*time.Second, out.NextPoll)
	api.fail(path, repoJSON(`[{"id":21}]`))
	assertRepoData(t, sub.poll(0, 0), EventReleaseDeleted, RepositoryEventData{ReleaseID: 20})

	args := repositoryEventTestArgs()
	args["release_id"] = 10
	sub = subscribe(t, reg, EventReleaseDeleted, args)
	api.fail(path+"/10", status(404))
	api.fail(path, status(404))
	_, err = sub.pollErr(0, 0)
	code, _ = rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code, "access loss is not deletion")
	api.fail(path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Poll-Interval", "60")
		partial(w, r)
	})
	out = sub.poll(0, 0)
	assertRepoData(t, out, EventReleaseDeleted, RepositoryEventData{ReleaseID: 10})
	assert.Equal(t, time.Minute, out.NextPoll)
}
