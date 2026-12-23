package github

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var pullRepoArgs = map[string]any{"owner": "fixture", "repo": "widgets"}
var pullArgs = map[string]any{"owner": "fixture", "repo": "widgets", "pull_number": 9}

func TestPullEventContracts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		contract *events.Contract
		name     string
		input    string
		payload  string
	}{
		{
			PullRequestLifecycleChangedContract, "pull_requests.lifecycle.changed",
			`{"type":"object","properties":{"owner":{"type":"string","x-mcp-header":"owner"},"repo":{"type":"string","x-mcp-header":"repo"}},"required":["owner","repo"],"additionalProperties":false}`,
			`{"type":"object","properties":{"pull_request_id":{"type":"integer"},"pull_number":{"type":"integer"},"action":{"enum":["opened","ready_for_review","converted_to_draft","closed","merged"]},"draft":{"type":"boolean"}},"required":["pull_request_id","pull_number","action"],"additionalProperties":false}`,
		},
		{
			PullRequestReviewChangedContract, "pull_requests.review.changed",
			`{"type":"object","properties":{"owner":{"type":"string","x-mcp-header":"owner"},"repo":{"type":"string","x-mcp-header":"repo"},"pull_number":{"type":"integer","minimum":1}},"required":["owner","repo","pull_number"],"additionalProperties":false}`,
			`{"type":"object","properties":{"pull_request_id":{"type":"integer"},"review_id":{"type":"integer"},"action":{"enum":["submitted","dismissed"]},"state":{"enum":["approved","changes_requested","commented","dismissed"]}},"required":["pull_request_id","review_id","action","state"],"additionalProperties":false}`,
		},
	} {
		d := tc.contract.Definition
		assert.Equal(t, tc.name, d.Name)
		input, err := json.Marshal(d.InputSchema)
		require.NoError(t, err)
		assert.JSONEq(t, tc.input, string(input))
		payload, err := json.Marshal(d.PayloadSchema)
		require.NoError(t, err)
		assert.JSONEq(t, tc.payload, string(payload))
	}
	for _, raw := range []string{
		`{"owner":"o","repo":"r"}`, `{"owner":"o","repo":"r","pull_number":0}`,
		`{"owner":"o","repo":"../r","pull_number":1}`, `{"owner":"o","repo":"r","pull_number":1,"state":"all"}`,
	} {
		_, err := PullRequestReviewChangedContract.Subscribe([]byte(raw))
		require.Error(t, err)
	}
}

func TestPullEventDiscovery(t *testing.T) {
	t.Parallel()
	_, client := newFakeGitHub(t)
	names := []string{EventPullRequestLifecycleChange, EventPullRequestReviewChange, EventPullRequestTimelineChange,
		EventPullRequestStateChange, EventPullRequestReviewCommentChange}
	opts := eventsServerOptions{toolsets: []string{"pull_requests"}, tune: onlyEvents(client, nil, names...)}
	assert.Empty(t, listedEvents(t, newEventsServer(t, client, opts)))
	opts.flags = []string{FeatureFlagEvents}
	opts.method = events.MethodList
	assert.ElementsMatch(t, names, listedEvents(t, newEventsServer(t, client, opts)))
	opts.lockdown = true
	assert.Empty(t, listedEvents(t, newEventsServer(t, client, opts)))
	opts.lockdown = false
	opts.tune = onlyEvents(client, func(_ *MCPServerConfig, b *inventory.Builder) {
		b.WithExcludeTools([]string{"pull_request_read"})
	}, names...)
	assert.Empty(t, listedEvents(t, newEventsServer(t, client, opts)))
}

const pullRepoPath = "/repos/fixture/widgets/"

func pullResponse(api *fakeGitHub, path, body string, headers ...string) {
	api.fail(pullRepoPath+path, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(api.t, http.MethodGet, r.Method)
		for i := 0; i < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}
		if tag := w.Header().Get("ETag"); tag != "" && r.Header.Get("If-None-Match") == tag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte(body))
	})
}

func pullEventPayloads(t *testing.T, contract *events.Contract, out *events.PollOutcome, want ...string) {
	t.Helper()
	require.Len(t, out.Events, len(want))
	for i, expected := range want {
		ev := out.Events[i]
		assert.Equal(t, contract.Definition.Name, ev.Name)
		assert.False(t, ev.Timestamp.IsZero())
		assertMatchesSchema(t, contract.Definition.PayloadSchema, ev.Data)
		data, err := json.Marshal(ev.Data)
		require.NoError(t, err)
		assert.JSONEq(t, expected, string(data))
	}
}

func TestPullEventLifecycle(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls", `[{"number":9,"id":71,"created_at":"2026-01-01T00:00:00Z"}]`, "ETag", `"old"`)
	pullResponse(api, "issues/events", `[]`, "ETag", `"empty"`)
	sub := subscribe(t, restRegistry(t, client), EventPullRequestLifecycleChange, pullRepoArgs)
	pullResponse(api, "pulls/9", `{"number":9,"id":71}`)
	pullResponse(api, "pulls", `[{"number":10,"id":72,"draft":true,"created_at":"2026-01-01T00:00:02Z","title":"secret"}]`, "ETag", `"new"`)
	pullResponse(api, "issues/events", `[
		{"id":8,"event":"closed","created_at":"2026-01-01T00:00:08Z","issue":{"number":9,"pull_request":{"merged_at":"2026-01-01T00:00:07Z"}}},
		{"id":7,"event":"merged","created_at":"2026-01-01T00:00:07Z","issue":{"number":9,"pull_request":{"merged_at":"2026-01-01T00:00:07Z"}}},
		{"id":6,"event":"closed","created_at":"2026-01-01T00:00:06Z","issue":{"number":11}},
		{"id":5,"event":"ready_for_review","created_at":"2026-01-01T00:00:05Z","issue":{"number":9,"pull_request":{}}},
		{"id":4,"event":"convert_to_draft","created_at":"2026-01-01T00:00:04Z","issue":{"number":9,"pull_request":{}}},
		{"id":1,"event":"closed","created_at":"2026-01-01T00:00:01Z","issue":{"id":1001,"number":9,"pull_request":{"merged_at":"2026-01-01T00:00:07Z"}}}
	]`, "ETag", `"events"`)
	first := sub.poll(2, 0)
	assert.True(t, first.HasMore)
	assert.Equal(t, []string{"pull-event:1", "pull:72:opened"}, ids(first.Events))
	pullEventPayloads(t, PullRequestLifecycleChangedContract, first,
		`{"pull_request_id":71,"pull_number":9,"action":"closed"}`,
		`{"pull_request_id":72,"pull_number":10,"action":"opened","draft":true}`)
	api.takeRequests()
	second := sub.poll(0, 0)
	assert.False(t, second.HasMore)
	pullEventPayloads(t, PullRequestLifecycleChangedContract, second,
		`{"pull_request_id":71,"pull_number":9,"action":"converted_to_draft","draft":true}`,
		`{"pull_request_id":71,"pull_number":9,"action":"ready_for_review","draft":false}`,
		`{"pull_request_id":71,"pull_number":9,"action":"merged","draft":false}`)
	assert.Len(t, api.takeRequests(), 3, "two feeds plus one pull lookup for three transitions")
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestPullEventTimeline(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls/9", `{"id":71,"number":9}`)
	const before = `{"id":90,"event":"reviewed","state":"commented","submitted_at":"2026-01-01T00:00:00Z"}`
	pullResponse(api, "issues/9/timeline", `[`+before+`]`)
	reg := restRegistry(t, client)
	reviews := subscribe(t, reg, EventPullRequestReviewChange, pullArgs)
	timeline := subscribe(t, reg, EventPullRequestTimelineChange, pullArgs)
	pullResponse(api, "issues/9/timeline", `[`+before+`,
		{"event":"committed","sha":"abc"},
		{"id":11,"event":"reopened","created_at":"2026-01-01T00:00:01Z"},
		{"id":12,"event":"review_requested","created_at":"2026-01-01T00:00:02Z","requested_team":{"id":23}},
		{"id":13,"event":"review_request_removed","created_at":"2026-01-01T00:00:03Z","requested_reviewer":{"id":24}},
		{"id":77,"event":"reviewed","state":"dismissed","submitted_at":"2026-01-01T00:00:04Z","body":"private"},
		{"id":99,"event":"reviewed","state":"pending"},
		{"id":100,"event":"review_dismissed","created_at":"2026-01-01T00:00:05Z","dismissed_review":{"state":"approved","review_id":77}},
		{"id":78,"event":"reviewed","state":"CHANGES_REQUESTED","submitted_at":"2026-01-01T00:00:06Z"},
		{"id":79,"event":"reviewed","state":"commented","submitted_at":"2026-01-01T00:00:06Z"},
		{"id":101,"event":"head_ref_force_pushed","created_at":"2026-01-01T00:00:07Z"}
	]`, "ETag", `"v2"`)
	first := reviews.poll(1, 0)
	assert.True(t, first.HasMore)
	pullEventPayloads(t, PullRequestReviewChangedContract, first,
		`{"pull_request_id":71,"review_id":77,"action":"submitted","state":"approved"}`)
	second := reviews.poll(0, 0)
	assert.False(t, second.HasMore)
	pullEventPayloads(t, PullRequestReviewChangedContract, second,
		`{"pull_request_id":71,"review_id":77,"action":"dismissed","state":"dismissed"}`,
		`{"pull_request_id":71,"review_id":78,"action":"submitted","state":"changes_requested"}`,
		`{"pull_request_id":71,"review_id":79,"action":"submitted","state":"commented"}`)
	assert.Empty(t, reviews.poll(0, 0).Events)
	pullEventPayloads(t, PullRequestTimelineChangedContract, timeline.poll(0, 0),
		`{"pull_request_id":71,"action":"reopened"}`,
		`{"pull_request_id":71,"action":"review_requested","team_id":23}`,
		`{"pull_request_id":71,"action":"review_request_removed","reviewer_id":24}`,
		`{"pull_request_id":71,"action":"head_ref_force_pushed"}`)
}

func TestPullEventTimelineTail(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls/9", `{"id":71,"number":9}`)
	api.fail(pullRepoPath+"issues/9/timeline", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "1" {
			w.Header().Set("Link", `<https://api.github.com/repo?page=2>; rel="next", <https://api.github.com/repo?page=5>; rel="last"`)
			_, _ = w.Write([]byte(`[]`))
			return
		}
		assert.Equal(t, "5", r.URL.Query().Get("page"))
		_, _ = w.Write([]byte(`[{"event":"reviewed","state":"approved","id":55,"submitted_at":"2026-01-01T00:00:00Z"},
			{"event":"labeled","id":1234,"created_at":"2026-01-01T00:00:01Z"}]`))
	})
	sub := subscribe(t, restRegistry(t, client), EventPullRequestReviewChange, pullArgs)
	api.takeRequests()
	api.fail(pullRepoPath+"issues/9/timeline", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("page") {
		case "5":
			w.Header().Set("Link", `<https://api.github.com/repo?page=6>; rel="next"`)
			_, _ = w.Write([]byte(`[{"event":"reviewed","id":55,"state":"approved","submitted_at":"2026-01-01T00:00:00Z"},
				{"event":"reviewed","id":50,"state":"commented","submitted_at":"2026-01-01T00:00:01Z"}]`))
		case "6":
			_, _ = w.Write([]byte(`[{"event":"reviewed","id":60,"state":"commented","submitted_at":"2026-01-01T00:00:02Z"}]`))
		default:
			t.Errorf("unexpected timeline request: %v", r.URL)
		}
	})
	assert.Equal(t, []string{"pull-review:50", "pull-review:60"}, ids(sub.poll(0, 0).Events))
	assert.Len(t, api.takeRequests(), 3, "resume at the tail plus the next page and PR read")
}

func TestPullEventLifecycleOpeningDraft(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls", `[]`)
	pullResponse(api, "issues/events", `[]`)
	sub := subscribe(t, restRegistry(t, client), EventPullRequestLifecycleChange, pullRepoArgs)
	pullResponse(api, "pulls", `[{"id":73,"number":9,"draft":false,"created_at":"2026-01-01T00:00:00Z"}]`)
	pullResponse(api, "issues/events", `[{"id":1,"event":"ready_for_review","created_at":"2026-01-01T00:00:05Z","issue":{"number":9,"pull_request":{}}}]`)
	pullEventPayloads(t, PullRequestLifecycleChangedContract, sub.poll(0, 0),
		`{"pull_request_id":73,"pull_number":9,"action":"opened","draft":true}`,
		`{"pull_request_id":73,"pull_number":9,"action":"ready_for_review","draft":false}`)
}

func TestPullEventState(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls/9", `{"id":71,"number":9,"title":"old","head":{"sha":"old"},"mergeable":true,"mergeable_state":"clean"}`, "ETag", `"initial"`)
	sub := subscribe(t, restRegistry(t, client), EventPullRequestStateChange, pullArgs)
	api.takeRequests()
	pullResponse(api, "pulls/9", `{"id":71,"number":9,"title":"new","body":"private","head":{"sha":"abc"},"auto_merge":{},"mergeable":null,"updated_at":"2026-01-02T00:00:00Z"}`, "ETag", `"changed"`)
	first := sub.poll(2, 0)
	assert.True(t, first.HasMore)
	assert.Len(t, api.takeRequests(), 1)
	pullEventPayloads(t, PullRequestStateChangedContract, first,
		`{"pull_request_id":71,"action":"edited"}`,
		`{"pull_request_id":71,"action":"synchronize","head_sha":"abc"}`)
	pullEventPayloads(t, PullRequestStateChangedContract, sub.poll(0, 0),
		`{"pull_request_id":71,"action":"auto_merge_enabled"}`)
	assert.Empty(t, sub.poll(0, 0).Events)
	pullResponse(api, "pulls/9", `{"id":71,"number":9,"title":"new","body":"private","head":{"sha":"abc"},"auto_merge":null,"mergeable":false,"mergeable_state":"dirty","updated_at":"2026-01-03T00:00:00Z"}`)
	replay := sub.cursor
	out := sub.poll(0, 0)
	pullEventPayloads(t, PullRequestStateChangedContract, out,
		`{"pull_request_id":71,"action":"auto_merge_disabled"}`,
		`{"pull_request_id":71,"action":"mergeability_changed","mergeable":false,"mergeable_state":"dirty"}`)
	sub.cursor = replay
	assert.Equal(t, ids(out.Events), ids(sub.poll(0, 0).Events), "replaying the same transition preserves IDs")
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestPullEventReviewComments(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls/9", `{"id":71,"number":9}`)
	pullResponse(api, "pulls/9/comments", `[{"id":1,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}]`)
	sub := subscribe(t, restRegistry(t, client), EventPullRequestReviewCommentChange, pullArgs)
	api.fail(pullRepoPath+"pulls/9/comments", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "updated", r.URL.Query().Get("sort"))
		if r.URL.Query().Get("page") == "1" {
			w.Header().Set("Link", `<https://api.github.com/repo?page=2>; rel="next"`)
			_, _ = w.Write([]byte(`[{"id":2,"pull_request_review_id":88,"in_reply_to_id":1,"created_at":"2026-01-01T00:00:02Z","updated_at":"2026-01-01T00:00:02Z","body":"private"}]`))
			return
		}
		_, _ = w.Write([]byte(`[{"id":1,"pull_request_review_id":77,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:01Z"}]`))
	})
	pullEventPayloads(t, PullRequestReviewCommentChangedContract, sub.poll(0, 0),
		`{"pull_request_id":71,"action":"updated","comment_id":1,"review_id":77}`,
		`{"pull_request_id":71,"action":"created","comment_id":2,"review_id":88,"in_reply_to_id":1}`)
	assert.Empty(t, sub.poll(0, 0).Events)
	pullResponse(api, "pulls/9/comments", `[{"id":3,"created_at":"2026-01-02T00:00:00Z","updated_at":"2026-01-02T00:00:00Z"}]`)
	old := sub.poll(0, time.Second)
	assert.True(t, old.Truncated)
	assert.Empty(t, old.Events)
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestPullEventConditionalRequests(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	const modified = "Thu, 01 Jan 2026 00:00:00 GMT"
	pullResponse(api, "pulls", `[]`, "ETag", `W/"pulls"`, "Last-Modified", modified)
	pullResponse(api, "issues/events", `[]`, "Last-Modified", modified)
	sub := subscribe(t, restRegistry(t, client), EventPullRequestLifecycleChange, pullRepoArgs)
	api.fail(pullRepoPath+"pulls", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, `W/"pulls"`, r.Header.Get("If-None-Match"))
		assert.Empty(t, r.Header.Get("If-Modified-Since"))
		w.Header().Set("X-Poll-Interval", "70")
		w.WriteHeader(http.StatusNotModified)
	})
	api.fail(pullRepoPath+"issues/events", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, modified, r.Header.Get("If-Modified-Since"))
		w.Header().Set("X-Poll-Interval", "45")
		w.WriteHeader(http.StatusNotModified)
	})
	cursor := *sub.cursor
	out := sub.poll(0, 0)
	assert.Empty(t, out.Events)
	assert.Equal(t, cursor, out.Cursor)
	assert.Equal(t, 70*time.Second, out.NextPoll)
	api.fail(pullRepoPath+"issues/events", status(http.StatusForbidden))
	_, err := sub.pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeForbidden), code)
}

func TestPullEventForwarding(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	for _, path := range []string{"pulls", "issues/events", "issues/9/timeline", "pulls/9/comments"} {
		pullResponse(api, path, `[]`)
	}
	pullResponse(api, "pulls/9", `{"number":9,"id":71}`)
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)
	lifecycle := subscribe(t, reg, EventPullRequestLifecycleChange, pullRepoArgs)
	reviews := subscribe(t, reg, EventPullRequestReviewChange, pullArgs)
	comments := subscribe(t, reg, EventPullRequestReviewCommentChange, pullArgs)
	timeline := subscribe(t, reg, EventPullRequestTimelineChange, pullArgs)
	state := subscribe(t, reg, EventPullRequestStateChange, pullArgs)
	api.takeRequests()
	for _, tc := range []struct {
		event, action string
		number        int
		wake          *eventsSubscription
	}{
		{"pull_request", "opened", 10, lifecycle},
		{"pull_request", "review_requested", 9, timeline},
		{"pull_request_review", "submitted", 9, reviews},
		{"pull_request_review_comment", "created", 9, comments},
		{"pull_request_review_thread", "resolved", 9, state},
		{"pull_request", "synchronize", 9, state},
		{"pull_request", "auto_merge_enabled", 9, state},
	} {
		assert.Contains(t, ForwardedWebhookEvents, tc.event)
		body := fmt.Sprintf(`{"action":%q,"pull_request":{"number":%d,"title":"not from REST"}}`, tc.action, tc.number)
		ef.onDelivery("fixture", "widgets", webhookforward.Delivery{Event: tc.event, Body: []byte(body)})
		assert.Empty(t, tc.wake.poll(0, 0).Events)
		assert.NotEmpty(t, api.takeRequests(), tc.action)
		assert.Empty(t, tc.wake.poll(0, 0).Events)
		assert.Empty(t, api.takeRequests())
		if tc.number == 9 {
			ef.onDelivery("fixture", "widgets", webhookforward.Delivery{Event: tc.event, Body: []byte(strings.Replace(body, `"number":9`, `"number":8`, 1))})
			assert.Empty(t, tc.wake.poll(0, 0).Events)
			assert.Empty(t, api.takeRequests(), "unrelated PRs do not wake a numbered subscription")
		}
	}
}
