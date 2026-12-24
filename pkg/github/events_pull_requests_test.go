package github

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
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

func TestPullEventListingAccess(t *testing.T) {
	t.Parallel()
	poller := &countingPoller{}
	reg, err := NewEventsRegistry(EventBackends{
		EventPullRequestLifecycleChange: {Poller: poller},
		EventPullRequestReviewChange:    {Poller: poller},
	}, EventAccess{ToolConfigured: func(tool string) bool { return tool == "pull_request_read" }})
	require.NoError(t, err)

	repo := events.PollParams{Name: EventPullRequestLifecycleChange, Arguments: json.RawMessage(`{"owner":"o","repo":"r"}`)}
	pr := events.PollParams{Name: EventPullRequestReviewChange, Arguments: json.RawMessage(`{"owner":"o","repo":"r","pull_number":9}`)}
	_, err = reg.Poll(t.Context(), repo)
	require.ErrorContains(t, err, "list_pull_requests")
	assert.Zero(t, poller.count())
	_, err = reg.Poll(t.Context(), pr)
	require.NoError(t, err)
	reader, _ := EventReader(repo.Name, repo.Arguments)
	assert.Equal(t, "list_pull_requests", reader)
	reader, _ = EventReader(pr.Name, pr.Arguments)
	assert.Equal(t, "pull_request_read", reader)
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
	pullTimelinePages(api, `[]`, `[]`, `[]`, `[]`,
		`[{"event":"reviewed","state":"approved","id":55,"submitted_at":"2026-01-01T00:00:00Z"},
			{"event":"labeled","id":1234,"created_at":"2026-01-01T00:00:01Z"}]`)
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

func pullTimelinePages(api *fakeGitHub, pages ...string) {
	api.fail(pullRepoPath+"issues/9/timeline", func(w http.ResponseWriter, r *http.Request) {
		page, err := strconv.Atoi(r.URL.Query().Get("page"))
		if err != nil || page < 1 || page > len(pages) {
			api.t.Errorf("unexpected timeline page %q", r.URL.RawQuery)
			http.NotFound(w, r)
			return
		}
		if page < len(pages) {
			w.Header().Set("Link", fmt.Sprintf(`<https://api.github.com/repo?page=%d>; rel="next", <https://api.github.com/repo?page=%d>; rel="last"`, page+1, len(pages)))
		}
		_, _ = w.Write([]byte(pages[page-1]))
	})
}

func TestPullEventTimelineRewind(t *testing.T) {
	t.Parallel()
	const before = `{"event":"reviewed","state":"commented","id":9,"submitted_at":"2026-01-01T00:00:00Z"}`
	const old = `{"event":"reviewed","state":"approved","id":10,"submitted_at":"2026-01-01T00:00:01Z"}`
	const tied = `{"event":"reviewed","state":"commented","id":8,"submitted_at":"2026-01-01T00:00:01Z"}`
	const first = `{"event":"reviewed","state":"commented","id":11,"submitted_at":"2026-01-01T00:00:02Z"}`
	const second = `{"event":"reviewed","state":"commented","id":12,"submitted_at":"2026-01-01T00:00:03Z"}`
	const commits = `[{"event":"committed","sha":"a"},{"event":"committed","sha":"b"}]`
	for _, tc := range []struct {
		name   string
		before []string
		after  []string
		want   []string
		gap    bool
	}{
		{"nonempty saved page", []string{commits, `[` + old + `]`}, []string{`[` + old + `,` + first + `]`, `[` + second + `]`}, []string{"pull-review:11", "pull-review:12"}, false},
		{"no matching tail item", []string{`[` + old + `]`, commits}, []string{`[` + old + `,` + first + `]`, `[]`}, []string{"pull-review:11"}, false},
		{"tie across the original tail", []string{`[` + before + `,` + tied + `]`, `[` + old + `]`}, []string{`[` + tied + `,` + old + `,` + first + `]`, `[]`}, []string{"pull-review:11"}, false},
		{"boundary beyond budget", []string{commits, commits, commits, commits, commits, `[` + before + `,` + old + `]`}, []string{`[` + before + `,` + old + `]`, `[` + first + `]`, commits, commits, commits, `[` + second + `]`}, []string{"pull-review:11", "pull-review:12"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, client := newFakeGitHub(t)
			pullResponse(api, "pulls/9", `{"id":71,"number":9}`)
			pullTimelinePages(api, tc.before...)
			sub := subscribe(t, restRegistry(t, client), EventPullRequestReviewChange, pullArgs)
			api.takeRequests()
			pullTimelinePages(api, tc.after...)
			out := sub.poll(0, 0)
			assert.Equal(t, tc.want, ids(out.Events))
			assert.Equal(t, tc.gap, out.Truncated)
			assert.LessOrEqual(t, len(api.takeRequests()), maxPullFeedPages+1)
			assert.Empty(t, sub.poll(0, 0).Events)
		})
	}
}

func TestPullEventTimelineWithoutLastLink(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls/9", `{"id":71,"number":9}`)
	api.fail(pullRepoPath+"issues/9/timeline", func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		w.Header().Set("Link", fmt.Sprintf(`<https://api.github.com/repo?page=%d>; rel="next"`, page+1))
		_, _ = fmt.Fprintf(w, `[{"event":"reopened","id":%d,"created_at":"2026-01-01T00:00:%02dZ"}]`, page, page)
	})
	sub := eventsSubscription{t: t, reg: restRegistry(t, client), name: EventPullRequestTimelineChange, args: pullArgs}
	_, err := sub.pollErr(1, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeResourceExhausted), code)
	assert.Nil(t, sub.cursor)
	assert.LessOrEqual(t, len(api.takeRequests()), maxPullFeedPages+1)
}

func TestPullEventSameSecond(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls/9", `{"id":71,"number":9}`)
	reg := restRegistry(t, client)
	const reviewed = `{"event":"reviewed","state":"approved","id":90,"submitted_at":"2026-01-01T00:00:01Z"}`
	const pending = `{"event":"reviewed","state":"pending","id":8}`
	const submitted = `{"event":"reviewed","state":"commented","id":8,"submitted_at":"2026-01-01T00:00:01Z"}`
	pullTimelinePages(api, `[`+pending+`,`+reviewed+`]`)
	reviews := subscribe(t, reg, EventPullRequestReviewChange, pullArgs)
	pullTimelinePages(api, `[`+reviewed+`,`+submitted+`]`)
	assert.Equal(t, []string{"pull-review:8"}, ids(reviews.poll(1, 0).Events))
	assert.Empty(t, reviews.poll(0, 0).Events)

	const high = `{"id":90,"created_at":"2026-01-01T00:00:01Z","updated_at":"2026-01-01T00:00:01Z"}`
	const low = `{"id":8,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:01Z"}`
	pullResponse(api, "pulls/9/comments", `[`+high+`]`)
	comments := subscribe(t, reg, EventPullRequestReviewCommentChange, pullArgs)
	api.fail(pullRepoPath+"pulls/9/comments", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "1" {
			w.Header().Set("Link", `<https://api.github.com/repo?page=2>; rel="next"`)
			_, _ = w.Write([]byte(`[` + high + `]`))
			return
		}
		_, _ = w.Write([]byte(`[` + low + `]`))
	})
	pullEventPayloads(t, PullRequestReviewCommentChangedContract, comments.poll(1, 0),
		`{"pull_request_id":71,"comment_id":8,"action":"updated"}`)
	assert.Empty(t, comments.poll(0, 0).Events)
}

func TestPullEventBoundaryOverflow(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls/9", `{"id":71,"number":9}`)
	pullTimelinePages(api, `[]`)
	sub := subscribe(t, restRegistry(t, client), EventPullRequestReviewChange, pullArgs)
	var batch []string
	for i := range 100 {
		batch = append(batch, fmt.Sprintf(`{"event":"reviewed","state":"commented","id":%d,"submitted_at":"2026-01-01T00:00:01Z"}`, 9000000000000000000+int64(i)))
	}
	pullTimelinePages(api, `[`+strings.Join(batch, ",")+`]`)
	out := sub.poll(100, 0)
	assert.True(t, out.Truncated)
	assert.LessOrEqual(t, len(out.Cursor), events.MaxCursorLength)
	assert.Len(t, out.Events, 100)
	assert.Empty(t, sub.poll(100, 0).Events)
}

func TestPullEventReviewOnEarlierPage(t *testing.T) {
	t.Parallel()
	const earlier = `{"event":"labeled","id":1,"created_at":"2026-01-01T00:00:00Z"}`
	const late = `{"event":"reviewed","id":8,"state":"commented","submitted_at":"2026-01-01T00:00:01Z"}`
	const boundary = `{"event":"reviewed","id":90,"state":"approved","submitted_at":"2026-01-01T00:00:01Z"}`
	const older = `{"event":"labeled","id":2,"created_at":"2026-01-01T00:00:00Z"},`
	for _, tc := range []struct{ name, prefix, tag string }{
		{"same second", "", ""},
		{"same second with ETag", "", `"unchanged"`},
		{"mixed timestamps", older, ""},
		{"mixed timestamps with ETag", older, `"unchanged"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, client := newFakeGitHub(t)
			pullResponse(api, "pulls/9", `{"id":71,"number":9}`)
			setPages := func(first string) {
				api.fail(pullRepoPath+"issues/9/timeline", func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("page") == "1" {
						w.Header().Set("Link", `<https://api.github.com/repo?page=2>; rel="next"`)
						_, _ = w.Write([]byte(first))
						return
					}
					if tc.tag != "" && r.Header.Get("If-None-Match") == tc.tag {
						w.WriteHeader(http.StatusNotModified)
						return
					}
					w.Header().Set("ETag", tc.tag)
					_, _ = w.Write([]byte(`[` + tc.prefix + boundary + `]`))
				})
			}
			setPages(`[` + earlier + `,{"event":"reviewed","id":8,"state":"pending"}]`)
			sub := subscribe(t, restRegistry(t, client), EventPullRequestReviewChange, pullArgs)
			assert.Empty(t, sub.poll(0, 0).Events)
			setPages(`[` + earlier + `,` + late + `]`)
			assert.Equal(t, []string{"pull-review:8"}, ids(sub.poll(0, 0).Events))
			assert.Empty(t, sub.poll(0, 0).Events)
		})
	}
}

func TestPullEventPendingReviewCoverage(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls/9", `{"id":71,"number":9}`)
	const pending = `[{"event":"reviewed","id":8,"state":"pending"}]`
	const submitted = `[{"event":"reviewed","id":8,"state":"approved","submitted_at":"2026-01-01T00:00:02Z"}]`
	const tail = `[{"event":"labeled","id":1,"created_at":"2026-01-01T00:00:00Z"},{"event":"closed","id":2,"created_at":"2026-01-01T00:00:01Z"}]`
	pullTimelinePages(api, `[]`, pending, tail)
	sub := subscribe(t, restRegistry(t, client), EventPullRequestReviewChange, pullArgs)
	api.takeRequests()
	pullTimelinePages(api, `[]`, pending, tail, `[]`, `[]`, `[]`, tail)
	assert.True(t, sub.poll(0, 0).Truncated, "new activity used the budget before the pending page could be checked")
	assert.LessOrEqual(t, len(api.takeRequests()), maxPullFeedPages+1)
	pullTimelinePages(api, `[]`, submitted, tail, `[]`, `[]`, `[]`, tail)
	assert.Equal(t, []string{"pull-review:8"}, ids(sub.poll(0, 0).Events))

	pullTimelinePages(api, `[]`, pending, `[]`, `[]`, `[]`, tail)
	api.takeRequests()
	wide := eventsSubscription{t: t, reg: sub.reg, name: sub.name, args: pullArgs}
	assert.True(t, wide.poll(0, 0).Truncated, "not all pages could be checked for pending reviews")
	assert.LessOrEqual(t, len(api.takeRequests()), maxPullFeedPages+1)
}

func TestPullEventPendingReviewMovesAfterForcePush(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls/9", `{"id":71,"number":9}`)
	const pending = `[{"event":"reviewed","id":8,"state":"pending"}]`
	const tail = `[{"event":"labeled","id":1,"created_at":"2026-01-01T00:00:00Z"},{"event":"closed","id":2,"created_at":"2026-01-01T00:00:01Z"}]`
	pullTimelinePages(api, `[{"event":"committed","sha":"abc"}]`, pending, tail)
	sub := subscribe(t, restRegistry(t, client), EventPullRequestReviewChange, pullArgs)
	api.takeRequests()

	// Removing the commits moves the pending review and the tail up a page.
	pages := map[string]string{"1": pending, "2": tail, "3": `[]`}
	api.fail(pullRepoPath+"issues/9/timeline", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"unchanged"`)
		_, _ = w.Write([]byte(pages[r.URL.Query().Get("page")]))
	})
	out := sub.poll(0, 0)
	assert.Empty(t, out.Events)
	assert.True(t, out.Truncated, "the pending review could have moved to an unread page")
	assert.Len(t, api.takeRequests(), 3, "two timeline pages and the PR read")
}

func TestPullEventReviewTieBeyondWindow(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls/9", `{"id":71,"number":9}`)
	pullTimelinePages(api, `[]`)
	sub := subscribe(t, restRegistry(t, client), EventPullRequestReviewChange, pullArgs)
	var pages []string
	for i := range maxPullFeedPages + 1 {
		pages = append(pages, fmt.Sprintf(`[{"event":"reviewed","id":%d,"state":"approved","submitted_at":"2026-01-01T00:00:01Z"}]`, i+1))
	}
	pullTimelinePages(api, pages...)
	fresh := eventsSubscription{t: t, reg: sub.reg, name: sub.name, args: pullArgs}
	_, err := fresh.pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.EqualValues(t, events.CodeResourceExhausted, code, "never start partway through existing tied reviews")

	first := sub.poll(0, 0)
	assert.True(t, first.Truncated)
	assert.True(t, first.HasMore)
	assert.Len(t, first.Events, maxPullFeedPages)
	last := sub.poll(0, 0)
	assert.Len(t, last.Events, 1)
	assert.False(t, last.HasMore)
	quiet := sub.poll(0, 0)
	assert.Empty(t, quiet.Events)
	assert.False(t, quiet.HasMore)
	assert.True(t, quiet.Truncated)
}

func TestPullEventTimelinePartialTie(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls/9", `{"id":71,"number":9}`)
	pullTimelinePages(api, `[]`)
	sub := subscribe(t, restRegistry(t, client), EventPullRequestReviewChange, pullArgs)
	const review = `{"event":"reviewed","state":"dismissed","id":42,"submitted_at":"2026-01-01T00:00:01Z"}`
	const dismissal = `{"event":"review_dismissed","id":42,"created_at":"2026-01-01T00:00:01Z","dismissed_review":{"state":"approved","review_id":42}}`
	pullTimelinePages(api, `[`+review+`]`, `[`+review+`,`+dismissal+`]`)
	first := sub.poll(1, 0)
	assert.True(t, first.HasMore)
	pullEventPayloads(t, PullRequestReviewChangedContract, first,
		`{"pull_request_id":71,"review_id":42,"action":"submitted","state":"approved"}`)
	second := sub.poll(1, 0)
	assert.False(t, second.HasMore)
	pullEventPayloads(t, PullRequestReviewChangedContract, second,
		`{"pull_request_id":71,"review_id":42,"action":"dismissed","state":"dismissed"}`)
	assert.Empty(t, sub.poll(1, 0).Events)
}

func TestPullEventLifecycleBetweenReads(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls", `[]`)
	pullResponse(api, "issues/events", `[]`)
	sub := subscribe(t, restRegistry(t, client), EventPullRequestLifecycleChange, pullRepoArgs)
	const pr = `{"id":73,"number":9,"draft":false,"created_at":"2026-01-01T00:00:00Z"}`
	pullResponse(api, "pulls/9", pr)
	pullResponse(api, "issues/events", `[{"id":1,"event":"ready_for_review","created_at":"2026-01-01T00:00:05Z","issue":{"number":9,"pull_request":{}}}]`, "ETag", `"ready"`)
	first := sub.poll(1, 0)
	assert.Empty(t, first.Events)
	assert.True(t, first.HasMore)
	pullResponse(api, "pulls", `[`+pr+`]`)
	pullEventPayloads(t, PullRequestLifecycleChangedContract, sub.poll(1, 0),
		`{"pull_request_id":73,"pull_number":9,"action":"opened","draft":true}`)
	pullEventPayloads(t, PullRequestLifecycleChangedContract, sub.poll(1, 0),
		`{"pull_request_id":73,"pull_number":9,"action":"ready_for_review","draft":false}`)
	assert.Empty(t, sub.poll(1, 0).Events)
}

func TestPullEventLifecycleOpeningOutsideWindow(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls", `[]`)
	pullResponse(api, "issues/events", `[]`)
	sub := subscribe(t, restRegistry(t, client), EventPullRequestLifecycleChange, pullRepoArgs)
	api.fail(pullRepoPath+"pulls", func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		w.Header().Set("Link", fmt.Sprintf(`<https://api.github.com/repo?page=%d>; rel="next"`, page+1))
		_, _ = fmt.Fprintf(w, `[{"number":%d,"id":%d,"created_at":"2026-01-01T00:00:%02dZ"}]`, 20-page, 100-page, 20-page)
	})
	pullResponse(api, "pulls/9", `{"id":73,"number":9,"created_at":"2026-01-01T00:00:01Z"}`)
	pullResponse(api, "issues/events", `[{"id":1,"event":"closed","created_at":"2026-01-01T00:00:05Z","issue":{"number":9,"pull_request":{}}}]`)
	out := sub.poll(0, 0)
	assert.True(t, out.Truncated)
	assert.False(t, out.HasMore, "an opening outside the window cannot be recovered by retrying")
	require.Len(t, out.Events, maxPullFeedPages+1)
	assert.Equal(t, "pull-event:1", out.Events[0].EventID)
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestPullEventCommentBatchReplay(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls/9", `{"id":71,"number":9}`)
	pullResponse(api, "pulls/9/comments", `[{"id":1,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}]`)
	sub := subscribe(t, restRegistry(t, client), EventPullRequestReviewCommentChange, pullArgs)
	start := sub.cursor
	pullResponse(api, "pulls/9/comments", `[
		{"id":2,"created_at":"2026-01-01T00:00:10Z","updated_at":"2026-01-01T00:00:30Z"},
		{"id":1,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:20Z"}]`)
	whole := sub.poll(0, 0)
	sub.cursor = start
	first := sub.poll(1, 0)
	require.True(t, first.HasMore)
	second := sub.poll(1, 0)
	require.False(t, second.HasMore)
	assert.Equal(t, whole.Events, append(first.Events, second.Events...))
	assert.Equal(t, whole.Cursor, second.Cursor)
}

func TestPullEventCommentEditedDuringDrain(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls/9", `{"id":71,"number":9}`)
	pullResponse(api, "pulls/9/comments", `[]`)
	sub := subscribe(t, restRegistry(t, client), EventPullRequestReviewCommentChange, pullArgs)
	const a = `{"id":1,"created_at":"2026-01-01T00:00:01Z","updated_at":`
	const b = `{"id":2,"created_at":"2026-01-01T00:00:02Z","updated_at":"2026-01-01T00:00:02Z"}`
	pullResponse(api, "pulls/9/comments", `[`+b+`,`+a+`"2026-01-01T00:00:01Z"}]`)
	first := sub.poll(1, 0)
	require.True(t, first.HasMore)
	pullEventPayloads(t, PullRequestReviewCommentChangedContract, first, `{"pull_request_id":71,"comment_id":1,"action":"created"}`)
	pullResponse(api, "pulls/9/comments", `[`+a+`"2026-01-01T00:00:03Z"},`+b+`]`)
	pullEventPayloads(t, PullRequestReviewCommentChangedContract, sub.poll(1, 0), `{"pull_request_id":71,"comment_id":2,"action":"created"}`)
	pullEventPayloads(t, PullRequestReviewCommentChangedContract, sub.poll(1, 0), `{"pull_request_id":71,"comment_id":1,"action":"updated"}`)
	assert.Empty(t, sub.poll(1, 0).Events)
}

func TestPullEventCommentDrainCursorLimit(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	pullResponse(api, "pulls/9", `{"id":71,"number":9}`)
	pullResponse(api, "pulls/9/comments", `[]`)
	sub := subscribe(t, restRegistry(t, client), EventPullRequestReviewCommentChange, pullArgs)
	var batch []string
	for i := 66; i > 0; i-- {
		at := eventsTestEpoch.Add(time.Duration(i) * time.Second).Format(time.RFC3339)
		batch = append(batch, fmt.Sprintf(`{"id":%d,"created_at":%q,"updated_at":%q}`, 9000000000000000000+int64(i), at, at))
	}
	pullResponse(api, "pulls/9/comments", `[`+strings.Join(batch, ",")+`]`)
	first := sub.poll(63, 0)
	assert.False(t, first.Truncated)
	assert.LessOrEqual(t, len(first.Cursor), events.MaxCursorLength)
	assert.True(t, sub.poll(1, 0).Truncated)
	assert.Len(t, sub.poll(0, 0).Events, 2)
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
