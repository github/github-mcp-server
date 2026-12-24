package github

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/http/transport"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// issueObj is a JSON object of a REST response.
type issueObj = map[string]any

// scriptedIssueAPI serves fixed documents by path, the way GitHub serves its REST
// API: a list is paged by per_page and page and carries a Link header, every
// response has an entity tag, and a request that presents the tag it was last
// given is answered 304 without a body. Its clock is the Date it reports.
type scriptedIssueAPI struct {
	t *testing.T

	mu       sync.Mutex
	docs     map[string]any
	clock    time.Time
	requests []string
	// pollEvery, when set, is sent as X-Poll-Interval on every response.
	pollEvery time.Duration
	// noLinks leaves out the Link header, which names no page after a full one.
	noLinks bool
}

func newScriptedIssueAPI(t *testing.T) (*scriptedIssueAPI, *gogithub.Client) {
	t.Helper()
	return newScriptedIssueAPIThrough(t, nil)
}

// newScriptedIssueAPIThrough is newScriptedIssueAPI for a client whose requests
// go through wrap, such as the response cache of the local server.
func newScriptedIssueAPIThrough(t *testing.T, wrap func(http.RoundTripper) http.RoundTripper) (*scriptedIssueAPI, *gogithub.Client) {
	t.Helper()
	a := &scriptedIssueAPI{t: t, docs: map[string]any{}, clock: eventsTestEpoch}
	srv := httptest.NewServer(http.HandlerFunc(a.serve))
	t.Cleanup(srv.Close)
	httpClient := srv.Client()
	if wrap != nil {
		httpClient.Transport = wrap(httpClient.Transport)
	}
	client, err := gogithub.NewClient(gogithub.WithHTTPClient(httpClient), gogithub.WithEnterpriseURLs(srv.URL, srv.URL))
	require.NoError(t, err)
	return a, client
}

// set serves doc at the path of a repository endpoint; a slice is served as a
// list, an http.HandlerFunc answers by itself, and nil removes the path.
func (a *scriptedIssueAPI) set(path string, doc any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if doc == nil {
		delete(a.docs, "/repos/fixture/widgets/"+path)
		return
	}
	a.docs["/repos/fixture/widgets/"+path] = doc
}

// setPath is set for a path that is not under the repository's own.
func (a *scriptedIssueAPI) setPath(path string, doc any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.docs[path] = doc
}

// advance moves the clock the API reports, and returns the new time.
func (a *scriptedIssueAPI) advance(d time.Duration) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.clock = a.clock.Add(d)
	return a.clock
}

// take returns the requests made since the last call, as "path?query", with
// " 304" appended to the ones answered as not modified.
func (a *scriptedIssueAPI) take() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.requests
	a.requests = nil
	return out
}

func (a *scriptedIssueAPI) serve(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api/v3")
	logged := path + "?" + r.URL.RawQuery
	w.Header().Set("Date", a.clock.Format(http.TimeFormat))
	if a.pollEvery > 0 {
		w.Header().Set("X-Poll-Interval", strconv.Itoa(int(a.pollEvery.Seconds())))
	}

	doc, ok := a.docs[path]
	if !ok {
		a.requests = append(a.requests, logged)
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		return
	}
	if handler, ok := doc.(http.HandlerFunc); ok {
		a.requests = append(a.requests, logged)
		handler(w, r)
		return
	}

	value := reflect.ValueOf(doc)
	if value.Kind() == reflect.Slice {
		perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		if perPage <= 0 {
			perPage = 30
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		page = max(page, 1)
		last := max((value.Len()+perPage-1)/perPage, 1)
		if page < last && !a.noLinks {
			link := func(rel string, n int) string {
				return fmt.Sprintf("<http://%s%s?page=%d&per_page=%d>; rel=%q", r.Host, r.URL.Path, n, perPage, rel)
			}
			w.Header().Set("Link", link("next", page+1)+", "+link("last", last))
		}
		start := min((page-1)*perPage, value.Len())
		doc = value.Slice(start, min(start+perPage, value.Len())).Interface()
	}

	body, err := json.Marshal(doc)
	require.NoError(a.t, err)
	sum := sha256.Sum256(body)
	etag := `W/"` + hex.EncodeToString(sum[:16]) + `"`
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		a.requests = append(a.requests, logged+" 304")
		w.WriteHeader(http.StatusNotModified)
		return
	}
	a.requests = append(a.requests, logged)
	_, _ = w.Write(body)
}

func issueStamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func issueDoc(number int, mods ...func(issueObj)) issueObj {
	doc := issueObj{"id": 1000 + number, "number": number, "state": "open", "body": "first body", "created_at": issueStamp(eventsTestEpoch), "updated_at": issueStamp(eventsTestEpoch)}
	for _, mod := range mods {
		mod(doc)
	}
	return doc
}

func issueDocAsPullRequest(doc issueObj) {
	doc["pull_request"] = issueObj{"url": "https://example.test/pull"}
}

func issueRepoRef(fullName string, number int) issueObj {
	return issueObj{"number": number, "title": "x", "state": "open", "repository": issueObj{"full_name": fullName}}
}

func issueEventDoc(id int64, kind string, mods ...func(issueObj)) issueObj {
	doc := issueObj{"id": id, "event": kind, "created_at": issueStamp(eventsTestEpoch.Add(time.Duration(id) * time.Second))}
	for _, mod := range mods {
		mod(doc)
	}
	return doc
}

func withIssueDocField(key string, value any) func(issueObj) {
	return func(d issueObj) { d[key] = value }
}

func issueRepoArgs() map[string]any { return map[string]any{"owner": "fixture", "repo": "widgets"} }

// scriptIssue serves an issue with the empty lists a poll of it reads.
func (a *scriptedIssueAPI) scriptIssue(number int, mods ...func(issueObj)) {
	n := strconv.Itoa(number)
	a.set("issues/"+n, issueDoc(number, mods...))
	a.set("issues/"+n+"/events", []issueObj{})
	a.set("issues/"+n+"/comments", []issueObj{})
}

func issueOccurrenceData(t *testing.T, o events.Occurrence) IssueLifecycleChangedData {
	t.Helper()
	data, ok := o.Data.(IssueLifecycleChangedData)
	require.True(t, ok, "payload of %s", o.EventID)
	assertMatchesSchema(t, IssueLifecycleChangedContract.Definition.PayloadSchema, data)
	return data
}

func TestIssueEventsMapToTheContract(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	api.set("issues/7", issueDoc(7, withIssueDocField("state", "closed"), withIssueDocField("state_reason", "not_planned"), withIssueDocField("updated_at", issueStamp(eventsTestEpoch.Add(time.Minute)))))

	tests := []struct {
		name  string
		event issueObj
		want  IssueLifecycleChangedData
	}{
		{"closed with the event's reason", issueEventDoc(101, "closed", withIssueDocField("state_reason", "completed")), IssueLifecycleChangedData{Action: "closed", StateReason: "completed"}},
		{"closed falls back to the issue's reason", issueEventDoc(102, "closed"), IssueLifecycleChangedData{Action: "closed", StateReason: "not_planned"}},
		{"reopened", issueEventDoc(103, "reopened"), IssueLifecycleChangedData{Action: "reopened"}},
		{"labeled", issueEventDoc(104, "labeled", withIssueDocField("label", issueObj{"name": "bug"})), IssueLifecycleChangedData{Action: "labeled", Label: "bug"}},
		{"unlabeled", issueEventDoc(105, "unlabeled", withIssueDocField("label", issueObj{"name": "bug"})), IssueLifecycleChangedData{Action: "unlabeled", Label: "bug"}},
		{"assigned", issueEventDoc(106, "assigned", withIssueDocField("assignee", issueObj{"id": 42})), IssueLifecycleChangedData{Action: "assigned", AssigneeID: 42}},
		{"unassigned", issueEventDoc(107, "unassigned", withIssueDocField("assignee", issueObj{"id": 42})), IssueLifecycleChangedData{Action: "unassigned", AssigneeID: 42}},
		{"milestoned", issueEventDoc(108, "milestoned", withIssueDocField("milestone", issueObj{"title": "v1"})), IssueLifecycleChangedData{Action: "milestoned", Milestone: "v1"}},
		{"demilestoned", issueEventDoc(109, "demilestoned", withIssueDocField("milestone", issueObj{"title": "v1"})), IssueLifecycleChangedData{Action: "demilestoned", Milestone: "v1"}},
		{"renamed is an edit of the title", issueEventDoc(110, "renamed", withIssueDocField("rename", issueObj{"from": "a", "to": "b"})), IssueLifecycleChangedData{Action: "edited", Changes: []string{"title"}}},
		{"locked", issueEventDoc(111, "locked", withIssueDocField("lock_reason", "spam")), IssueLifecycleChangedData{Action: "locked", LockReason: "spam"}},
		{"unlocked", issueEventDoc(112, "unlocked"), IssueLifecycleChangedData{Action: "unlocked"}},
		{"pinned", issueEventDoc(113, "pinned"), IssueLifecycleChangedData{Action: "pinned"}},
		{"unpinned", issueEventDoc(114, "unpinned"), IssueLifecycleChangedData{Action: "unpinned"}},
		{"marked as duplicate", issueEventDoc(115, "marked_as_duplicate"), IssueLifecycleChangedData{Action: "marked_as_duplicate"}},
		{"unmarked as duplicate", issueEventDoc(116, "unmarked_as_duplicate"), IssueLifecycleChangedData{Action: "unmarked_as_duplicate"}},
		{"converted to a discussion", issueEventDoc(117, "converted_to_discussion"), IssueLifecycleChangedData{Action: "converted_to_discussion"}},
		{"transferred in", issueEventDoc(118, "transferred"), IssueLifecycleChangedData{Action: "transferred_in"}},
		{"type added", issueEventDoc(119, "issue_type_added", withIssueDocField("issue_type", issueObj{"id": 5, "name": "Bug"})), IssueLifecycleChangedData{Action: "typed", IssueType: "Bug", IssueTypeID: 5}},
		{"type changed", issueEventDoc(120, "issue_type_changed", withIssueDocField("issue_type", issueObj{"id": 6, "name": "Task"}), withIssueDocField("prev_issue_type", issueObj{"id": 5, "name": "Bug"})),
			IssueLifecycleChangedData{Action: "typed", IssueType: "Task", IssueTypeID: 6, PreviousIssueType: "Bug", PreviousIssueTypeID: 5}},
		{"type removed", issueEventDoc(121, "issue_type_removed", withIssueDocField("issue_type", issueObj{"id": 6, "name": "Task"})), IssueLifecycleChangedData{Action: "untyped", IssueType: "Task", IssueTypeID: 6}},
		{"sub-issue added", issueEventDoc(122, "sub_issue_added", withIssueDocField("sub_issue", issueRepoRef("Fixture/Widgets", 20))), IssueLifecycleChangedData{Action: "sub_issue_added", RelatedIssueNumber: 20}},
		{"sub-issue removed", issueEventDoc(123, "sub_issue_removed", withIssueDocField("sub_issue", issueRepoRef("fixture/widgets", 20))), IssueLifecycleChangedData{Action: "sub_issue_removed", RelatedIssueNumber: 20}},
		{"parent added", issueEventDoc(124, "parent_issue_added", withIssueDocField("parent_issue", issueRepoRef("fixture/widgets", 3))), IssueLifecycleChangedData{Action: "parent_issue_added", RelatedIssueNumber: 3}},
		{"parent removed", issueEventDoc(125, "parent_issue_removed", withIssueDocField("parent_issue", issueRepoRef("fixture/widgets", 3))), IssueLifecycleChangedData{Action: "parent_issue_removed", RelatedIssueNumber: 3}},
		{"blocked by added", issueEventDoc(126, "blocked_by_added", withIssueDocField("blocked_by", issueRepoRef("fixture/widgets", 4))), IssueLifecycleChangedData{Action: "blocked_by_added", RelatedIssueNumber: 4}},
		{"blocked by removed", issueEventDoc(127, "blocked_by_removed", withIssueDocField("blocked_by", issueRepoRef("fixture/widgets", 4))), IssueLifecycleChangedData{Action: "blocked_by_removed", RelatedIssueNumber: 4}},
		{"blocking added", issueEventDoc(128, "blocking_added", withIssueDocField("blocking", issueRepoRef("fixture/widgets", 5))), IssueLifecycleChangedData{Action: "blocking_added", RelatedIssueNumber: 5}},
		{"blocking removed", issueEventDoc(129, "blocking_removed", withIssueDocField("blocking", issueRepoRef("fixture/widgets", 5))), IssueLifecycleChangedData{Action: "blocking_removed", RelatedIssueNumber: 5}},
		{"a link to another repository names no issue", issueEventDoc(130, "blocked_by_added", withIssueDocField("blocked_by", issueRepoRef("other/private", 9))), IssueLifecycleChangedData{Action: "blocked_by_added"}},
	}
	var stream []issueObj
	for _, tc := range tests {
		stream = append(stream, tc.event)
	}
	// Events that are not part of the lifecycle are consumed without being reported.
	stream = append(stream, issueEventDoc(131, "subscribed"), issueEventDoc(132, "mentioned"), issueEventDoc(133, "cross-referenced"), issueEventDoc(134, "added_to_project_v2"))
	api.set("issues/7/events", stream)
	api.advance(time.Minute)

	out := sub.poll(100, 0)
	require.Len(t, out.Events, len(tests))
	assert.False(t, out.HasMore)
	for i, tc := range tests {
		want := tc.want
		want.Owner, want.Repo, want.IssueNumber, want.IssueID = "fixture", "widgets", 7, 1007
		o := out.Events[i]
		assert.Equal(t, EventIssueLifecycleChange, o.Name)
		assert.Equal(t, strconv.Itoa(int(tc.event["id"].(int64))), o.EventID, tc.name)
		assert.Equal(t, want, issueOccurrenceData(t, o), tc.name)
	}
	assert.Empty(t, sub.poll(100, 0).Events, "unreported events are not offered again")
}

func TestRepositoryIssueEventsAreAttributedAndPullRequestsDropped(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	issue := func(number int, mods ...func(issueObj)) func(issueObj) {
		return withIssueDocField("issue", issueDoc(number, mods...))
	}
	api.set("issues/events", []issueObj{issueEventDoc(5, "closed", issue(2))})
	api.set("issues", []issueObj{issueDoc(2)})
	api.set("issues/comments", []issueObj{})
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueRepoArgs())

	api.advance(time.Minute)
	// Newest first, as the API lists them.
	api.set("issues/events", []issueObj{
		issueEventDoc(9, "labeled", withIssueDocField("label", issueObj{"name": "bug"}), issue(3)),
		issueEventDoc(8, "closed", issue(9, issueDocAsPullRequest)),
		issueEventDoc(7, "closed", issue(3, withIssueDocField("state", "closed"), withIssueDocField("state_reason", "not_planned"))),
		issueEventDoc(6, "locked", withIssueDocField("lock_reason", "resolved"), issue(2)),
		issueEventDoc(5, "closed", issue(2)),
	})
	out := sub.poll(0, 0)
	assert.Equal(t, []string{"6", "7", "9"}, ids(out.Events))
	var got []IssueLifecycleChangedData
	for _, o := range out.Events {
		got = append(got, issueOccurrenceData(t, o))
	}
	assert.Equal(t, []IssueLifecycleChangedData{
		{Owner: "fixture", Repo: "widgets", IssueNumber: 2, IssueID: 1002, Action: "locked", LockReason: "resolved"},
		{Owner: "fixture", Repo: "widgets", IssueNumber: 3, IssueID: 1003, Action: "closed", StateReason: "not_planned"},
		{Owner: "fixture", Repo: "widgets", IssueNumber: 3, IssueID: 1003, Action: "labeled", Label: "bug"},
	}, got)
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestRepositoryIssuesReportOpenedIssuesNotPullRequests(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.set("issues/events", []issueObj{})
	api.set("issues", []issueObj{issueDoc(4)})
	api.set("issues/comments", []issueObj{})
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueRepoArgs())

	api.advance(time.Minute)
	api.set("issues", []issueObj{issueDoc(7), issueDoc(6, issueDocAsPullRequest), issueDoc(5), issueDoc(4)})
	out := sub.poll(0, 0)
	assert.Equal(t, []string{"issue-opened:1005", "issue-opened:1007"}, ids(out.Events))
	assert.Equal(t, IssueLifecycleChangedData{Owner: "fixture", Repo: "widgets", IssueNumber: 5, IssueID: 1005, Action: "opened"}, issueOccurrenceData(t, out.Events[0]))

	assert.Empty(t, sub.poll(0, 0).Events)
	assert.Empty(t, sub.poll(0, 0).Events)
	api.take()
	assert.Empty(t, sub.poll(0, 0).Events)
	for _, request := range api.take() {
		assert.True(t, strings.HasSuffix(request, " 304"), "a quiet repository costs no rate limit: %s", request)
	}
}

func TestCommentsAreReportedWhenCreatedAndWhenEdited(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	assert.Empty(t, sub.poll(0, 0).Events)

	created := api.advance(time.Minute)
	comment := issueObj{"id": 55, "created_at": issueStamp(created), "updated_at": issueStamp(created), "issue_url": "https://api.example.test/repos/fixture/widgets/issues/7"}
	api.set("issues/7/comments", []issueObj{comment})
	out := sub.poll(0, 0)
	require.Equal(t, []string{"issue-comment:55"}, ids(out.Events))
	assert.Equal(t, IssueLifecycleChangedData{Owner: "fixture", Repo: "widgets", IssueNumber: 7, IssueID: 1007, Action: "commented", CommentID: 55}, issueOccurrenceData(t, out.Events[0]))
	assert.Equal(t, created, out.Events[0].Timestamp)
	assert.Empty(t, sub.poll(0, 0).Events, "a comment is reported once")

	edited := api.advance(time.Hour)
	comment = issueObj{"id": 55, "created_at": issueStamp(created), "updated_at": issueStamp(edited), "issue_url": comment["issue_url"]}
	api.set("issues/7/comments", []issueObj{comment})
	out = sub.poll(0, 0)
	require.Equal(t, []string{"issue-comment-edited:55:" + strconv.FormatInt(edited.Unix(), 10)}, ids(out.Events))
	assert.Equal(t, "comment_edited", issueOccurrenceData(t, out.Events[0]).Action)
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestRepositoryCommentsNameTheirIssueAndSkipPullRequests(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.set("issues/events", []issueObj{})
	api.set("issues", []issueObj{})
	api.set("issues/comments", []issueObj{})
	api.set("issues/3", issueDoc(3))
	api.set("issues/9", issueDoc(9, issueDocAsPullRequest))
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueRepoArgs())

	at := api.advance(time.Minute)
	comment := func(id, number int) issueObj {
		return issueObj{"id": id, "created_at": issueStamp(at), "updated_at": issueStamp(at), "issue_url": fmt.Sprintf("https://api.example.test/repos/fixture/widgets/issues/%d", number)}
	}
	api.set("issues/comments", []issueObj{comment(10, 3), comment(11, 9)})
	out := sub.poll(0, 0)
	require.Equal(t, []string{"issue-comment:10"}, ids(out.Events))
	assert.Equal(t, IssueLifecycleChangedData{Owner: "fixture", Repo: "widgets", IssueNumber: 3, IssueID: 1003, Action: "commented", CommentID: 10}, issueOccurrenceData(t, out.Events[0]))
}

func TestAQuietIssueCostsNoRateLimit(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	sub.poll(0, 0)
	sub.poll(0, 0)
	api.take()

	assert.Empty(t, sub.poll(0, 0).Events)
	requests := api.take()
	require.NotEmpty(t, requests)
	for _, request := range requests {
		assert.True(t, strings.HasSuffix(request, " 304"), "every read of a quiet issue is conditional: %s", request)
	}
}

func TestAQuietPollKeepsTheIntervalGitHubAsksFor(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7)
	api.pollEvery = 90 * time.Second
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	sub.poll(0, 0)
	api.take()

	out := sub.poll(0, 0)
	for _, request := range api.take() {
		require.True(t, strings.HasSuffix(request, " 304"), "the poll is answered by 304s: %s", request)
	}
	assert.Equal(t, 90*time.Second, out.NextPoll, "a 304 carries the interval as well")
}

func TestChangesWithNoEventAreFoundByComparison(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	status := func(id int, name, category string) func(issueObj) {
		return withIssueDocField("status", issueObj{"id": id, "name": name, "category": category})
	}
	field := func(id int, value string) issueObj {
		return issueObj{"issue_field_id": id, "data_type": "text", "value": value}
	}
	api.scriptIssue(7, withIssueDocField("sub_issues_summary", issueObj{"total": 2}), status(2, "Backlog", "backlog"))
	api.set("issues/7/sub_issues", []issueObj{{"id": 31}, {"id": 32}})
	api.set("issues/7/issue-field-values", []issueObj{field(1, "a"), field(2, "b")})
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	assert.Empty(t, sub.poll(0, 0).Events, "nothing changed")

	api.advance(time.Minute)
	api.set("issues/7", issueDoc(7, withIssueDocField("sub_issues_summary", issueObj{"total": 2}), status(8, "In review", "active"), withIssueDocField("body", "second body")))
	api.set("issues/7/sub_issues", []issueObj{{"id": 32}, {"id": 31}})
	api.set("issues/7/issue-field-values", []issueObj{field(1, "changed")})
	out := sub.poll(0, 0)

	var got []IssueLifecycleChangedData
	for _, o := range out.Events {
		got = append(got, issueOccurrenceData(t, o))
	}
	base := IssueLifecycleChangedData{Owner: "fixture", Repo: "widgets", IssueNumber: 7, IssueID: 1007}
	assert.ElementsMatch(t, []IssueLifecycleChangedData{
		{Owner: base.Owner, Repo: base.Repo, IssueNumber: 7, IssueID: 1007, Action: "edited", Changes: []string{"body"}},
		{Owner: base.Owner, Repo: base.Repo, IssueNumber: 7, IssueID: 1007, Action: "status_changed", Status: "In review", StatusID: 8, Category: "active", PreviousStatus: "Backlog", PreviousStatusID: 2},
		{Owner: base.Owner, Repo: base.Repo, IssueNumber: 7, IssueID: 1007, Action: "sub_issues_reprioritized"},
		{Owner: base.Owner, Repo: base.Repo, IssueNumber: 7, IssueID: 1007, Action: "field_value_changed", FieldID: 1, Operation: "update"},
		{Owner: base.Owner, Repo: base.Repo, IssueNumber: 7, IssueID: 1007, Action: "field_value_changed", FieldID: 2, Operation: "delete"},
	}, got)
	assert.Empty(t, sub.poll(0, 0).Events, "each change is reported once")

	api.set("issues/7", issueDoc(7, withIssueDocField("sub_issues_summary", issueObj{"total": 2})))
	out = sub.poll(0, 0)
	require.Len(t, out.Events, 2, "the status cleared and the body changed back")
}

func TestATransferredIssueIsReportedOnceThenGone(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	// The API sends the request for the old number on to the issue's new home.
	api.set("issues/7", issueObj{"id": 5555, "number": 2, "state": "open", "created_at": issueStamp(eventsTestEpoch), "updated_at": issueStamp(eventsTestEpoch)})
	api.advance(time.Minute)
	out := sub.poll(0, 0)
	require.Equal(t, []string{"issue-transferred-out:1007"}, ids(out.Events))
	assert.Equal(t, IssueLifecycleChangedData{Owner: "fixture", Repo: "widgets", IssueNumber: 7, IssueID: 1007, Action: "transferred_out"}, issueOccurrenceData(t, out.Events[0]))

	_, err := sub.pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code)
}

func TestAnEarlierPositionStillResumes(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7)
	api.set("issues/7/events", []issueObj{issueEventDoc(2, "closed"), issueEventDoc(3, "reopened"), issueEventDoc(4, "closed")})
	poller := newRESTIssueLifecyclePoller(func(context.Context) (*gogithub.Client, error) { return client, nil })
	sub, err := IssueLifecycleChangedContract.Subscribe(json.RawMessage(`{"owner":"fixture","repo":"widgets","issue_number":7}`))
	require.NoError(t, err)

	// The position of the version that read the events of one issue only.
	res, err := poller.Poll(t.Context(), sub, events.PollRequest{State: json.RawMessage(`{"i":3,"p":1}`), MaxEvents: 10})
	require.NoError(t, err)
	assert.Equal(t, []string{"4"}, ids(res.Events))
	assert.False(t, res.Truncated)

	var state map[string]any
	require.NoError(t, json.Unmarshal(res.State, &state))
	assert.EqualValues(t, 4, state["i"], "the position keeps the fields it had")
	assert.EqualValues(t, 1, state["p"])
}

func TestAHistoryThatBeginsAfterThePositionIsReportedAsAGap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		state         string
		history       []issueObj
		want          []string
		wantTruncated bool
	}{
		{
			name:          "the first event is after the last one consumed",
			state:         `{"i":3,"p":1}`,
			history:       []issueObj{issueEventDoc(8, "closed"), issueEventDoc(9, "reopened")},
			want:          []string{"8", "9"},
			wantTruncated: true,
		},
		{
			name:    "a new subscription has no earlier history to lose",
			state:   `{"i":0,"p":1}`,
			history: []issueObj{issueEventDoc(8, "closed"), issueEventDoc(9, "reopened")},
			want:    []string{"8", "9"},
		},
		{
			name:    "the last event consumed is still the first",
			state:   `{"i":3,"p":1}`,
			history: []issueObj{issueEventDoc(3, "closed"), issueEventDoc(4, "reopened")},
			want:    []string{"4"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			api, client := newScriptedIssueAPI(t)
			api.scriptIssue(7)
			api.set("issues/7/events", tc.history)
			poller := newRESTIssueLifecyclePoller(func(context.Context) (*gogithub.Client, error) { return client, nil })
			sub, err := IssueLifecycleChangedContract.Subscribe(json.RawMessage(`{"owner":"fixture","repo":"widgets","issue_number":7}`))
			require.NoError(t, err)

			res, err := poller.Poll(t.Context(), sub, events.PollRequest{State: json.RawMessage(tc.state), MaxEvents: 10})
			require.NoError(t, err)
			assert.Equal(t, tc.want, ids(res.Events))
			assert.Equal(t, tc.wantTruncated, res.Truncated)
		})
	}
}

func TestEventsFromSeveralSourcesDrainInOrderAcrossPolls(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.set("issues/events", []issueObj{})
	api.set("issues", []issueObj{issueDoc(3)})
	api.set("issues/comments", []issueObj{})
	api.set("issues/3", issueDoc(3))
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueRepoArgs())

	base := api.advance(time.Minute)
	issue := func(number int) func(issueObj) { return withIssueDocField("issue", issueDoc(number)) }
	at := func(seconds int) func(issueObj) {
		return withIssueDocField("created_at", issueStamp(base.Add(time.Duration(seconds)*time.Second)))
	}
	comment := func(id, seconds int) issueObj {
		when := issueStamp(base.Add(time.Duration(seconds) * time.Second))
		return issueObj{"id": id, "created_at": when, "updated_at": when, "issue_url": "https://api.example.test/repos/fixture/widgets/issues/3"}
	}
	api.set("issues/events", []issueObj{issueEventDoc(4, "closed", issue(3), at(4)), issueEventDoc(3, "reopened", issue(3), at(2)), issueEventDoc(2, "closed", issue(3), at(0))})
	api.set("issues/comments", []issueObj{comment(20, 1), comment(21, 3), comment(22, 5)})
	api.set("issues", []issueObj{issueDoc(9, withIssueDocField("created_at", issueStamp(base.Add(2500*time.Millisecond)))), issueDoc(3)})

	var got []string
	for range 5 {
		out := sub.poll(2, 0)
		require.LessOrEqual(t, len(out.Events), 2)
		got = append(got, ids(out.Events)...)
		if !out.HasMore {
			break
		}
	}
	assert.Equal(t, []string{"2", "issue-comment:20", "3", "issue-opened:1009", "issue-comment:21", "4", "issue-comment:22"}, got,
		"every source is drained, once each, in the order the changes happened")
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestIssueEventsOfARepositoryHonourMaxAge(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.set("issues/events", []issueObj{})
	api.set("issues", []issueObj{})
	api.set("issues/comments", []issueObj{})
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueRepoArgs())

	issue := withIssueDocField("issue", issueDoc(3))
	api.advance(time.Minute)
	api.set("issues/events", []issueObj{
		issueEventDoc(2, "reopened", issue, withIssueDocField("created_at", issueStamp(time.Now().Add(-time.Minute)))),
		issueEventDoc(1, "closed", issue, withIssueDocField("created_at", issueStamp(time.Now().Add(-48*time.Hour)))),
	})
	out := sub.poll(0, time.Hour)
	assert.Equal(t, []string{"2"}, ids(out.Events))
	assert.True(t, out.Truncated)
}

func TestIssueEventsContractIsTheHostedContract(t *testing.T) {
	t.Parallel()
	def := IssueLifecycleChangedContract.Definition
	assert.Equal(t, "issues.lifecycle.changed", def.Name)

	input, err := json.Marshal(def.InputSchema)
	require.NoError(t, err)
	var schema struct {
		Required   []string                  `json:"required"`
		Properties map[string]map[string]any `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(input, &schema))
	assert.ElementsMatch(t, []string{"owner", "repo"}, schema.Required)
	assert.Equal(t, "owner", schema.Properties["owner"]["x-mcp-header"])
	assert.Equal(t, "repo", schema.Properties["repo"]["x-mcp-header"])
	assert.NotContains(t, schema.Properties["issue_number"], "x-mcp-header")
	assert.EqualValues(t, 1, schema.Properties["issue_number"]["minimum"])

	payload, err := json.Marshal(def.PayloadSchema)
	require.NoError(t, err)
	var shape struct {
		Required   []string                  `json:"required"`
		Properties map[string]map[string]any `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(payload, &shape))
	assert.ElementsMatch(t, []string{"owner", "repo", "issue_id", "action"}, shape.Required)
	for _, field := range []string{
		"owner", "repo", "issue_number", "issue_id", "action", "state_reason", "label", "assignee_id", "comment_id",
		"issue_type", "issue_type_id", "field_id", "operation", "status", "status_id", "previous_status",
		"previous_status_id", "category", "related_issue_number", "related_issue_id",
	} {
		assert.Contains(t, shape.Properties, field)
	}
	actions := shape.Properties["action"]["enum"].([]any)
	for _, action := range []string{
		"opened", "closed", "reopened", "labeled", "unlabeled", "assigned", "unassigned", "commented", "typed", "untyped",
		"field_value_changed", "status_changed", "transferred_in", "transferred_out", "sub_issue_added", "sub_issue_removed",
		"sub_issues_reprioritized", "blocked_by_added", "blocked_by_removed", "blocking_added", "blocking_removed",
		"related_added", "related_removed",
	} {
		assert.Contains(t, actions, action)
	}
}

func TestAnIssuePositionAlwaysFitsACursor(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("e", 64)
	state := issueLifecycleState{
		ID: 9007199254740993, Page: 123456, ETag: long,
		Comments: &commentPosition{At: eventsTestEpoch, ETag: long},
		Issue: &issueSnapshot{
			ID: 9007199254740993, ETag: long, Body: "0123456789abcdef", SubETag: long, FieldsETag: long,
			Status:    &issueStatusSnapshot{ID: 9007199254740993, Name: strings.Repeat("n", 60)},
			SubIssues: 100, SubOrder: "0123456789abcdef", SubSet: "0123456789abcdef",
			Fields: map[string]string{},
		},
	}
	for i := range maxCommentIDsKept {
		state.Comments.IDs = append(state.Comments.IDs, 9007199254740000+int64(i))
	}
	for i := range maxTrackedIssueFields {
		state.Issue.Fields[strconv.Itoa(900000000+i)] = "0123abcd"
	}
	require.Greater(t, len(encodeEventState(state)), maxIssueStateBytes, "the position of an issue can outgrow a cursor")

	raw := encodeIssueState(&state)
	assert.LessOrEqual(t, len(raw), maxIssueStateBytes)
	envelope, err := json.Marshal(map[string]any{"v": 1, "k": strings.Repeat("k", 24), "s": json.RawMessage(raw)})
	require.NoError(t, err)
	assert.LessOrEqual(t, base64.RawURLEncoding.EncodedLen(len(envelope)), events.MaxCursorLength)
	assert.Equal(t, 9007199254740993, int(state.ID), "what the position says is kept")
}

func TestFieldValuesSetOnAnIssueWithNoneAreReported(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7)
	api.set("issues/7/issue-field-values", []issueObj{})
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	assert.Empty(t, sub.poll(0, 0).Events)

	value := func(v string) []issueObj { return []issueObj{{"issue_field_id": 3, "data_type": "text", "value": v}} }
	for i, step := range []struct {
		values    []issueObj
		operation string
	}{
		{value("a"), "update"},
		{[]issueObj{}, "delete"},
		{value("b"), "update"},
	} {
		api.advance(time.Minute)
		api.set("issues/7/issue-field-values", step.values)
		out := sub.poll(0, 0)
		require.Len(t, out.Events, 1, "step %d", i)
		data := issueOccurrenceData(t, out.Events[0])
		assert.Equal(t, "field_value_changed", data.Action)
		assert.Equal(t, int64(3), data.FieldID)
		assert.Equal(t, step.operation, data.Operation)
	}
}

func TestACommentCreatedBeforeTheBatchEndsStaysCreated(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	at := func(seconds int) string { return issueStamp(eventsTestEpoch.Add(time.Duration(seconds) * time.Second)) }
	url := "https://api.example.test/repos/fixture/widgets/issues/7"
	// Listed by update, the first comment's update is later than the second
	// comment was created, so a batch that ends between them moves the
	// position past the second comment's creation.
	api.set("issues/7/comments", []issueObj{
		{"id": 1, "created_at": at(2), "updated_at": at(10), "issue_url": url},
		{"id": 3, "created_at": at(9), "updated_at": at(11), "issue_url": url},
	})

	out := sub.poll(1, 0)
	assert.Equal(t, []string{"issue-comment:1"}, ids(out.Events))
	assert.True(t, out.HasMore)
	out = sub.poll(1, 0)
	assert.Equal(t, []string{"issue-comment:3"}, ids(out.Events), "reported as created, not edited")
	assert.False(t, out.HasMore)
}

func redirectTo(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/api/v3"+path, http.StatusMovedPermanently)
	}
}

func TestATransferredIssueKeepingItsNumberAndIDIsStillNoticed(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	// Neither the ID nor the number tells the issue in the other repository
	// from this one, but the request for it was sent on, and the repository
	// still answers under its own name.
	api.set("issues/7", redirectTo("/repos/fixture/elsewhere/issues/7"))
	api.setPath("/repos/fixture/elsewhere/issues/7", issueDoc(7, withIssueDocField("body", "moved")))
	api.setPath("/repos/fixture/widgets", issueObj{"id": 1, "name": "widgets"})
	api.advance(time.Minute)
	out := sub.poll(0, 0)
	require.Equal(t, []string{"issue-transferred-out:1007"}, ids(out.Events))
	assert.Equal(t, "transferred_out", issueOccurrenceData(t, out.Events[0]).Action)
}

func TestARenamedRepositoryIsNotATransfer(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	// A rename sends every request of the repository on, the issue's included.
	api.set("issues/7", redirectTo("/repositories/9/issues/7"))
	api.setPath("/repositories/9/issues/7", issueDoc(7, withIssueDocField("body", "after the rename")))
	api.setPath("/repos/fixture/widgets", redirectTo("/repositories/9"))
	api.setPath("/repositories/9", issueObj{"id": 9, "name": "gadgets"})
	api.advance(time.Minute)
	out := sub.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.Equal(t, "edited", issueOccurrenceData(t, out.Events[0]).Action, "the issue is still watched")
	sub.poll(0, 0)
}

func TestIssuesOpenedOutOfNumberOrderAreEachReportedOnce(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.set("issues/events", []issueObj{})
	api.set("issues", []issueObj{issueDoc(100)})
	api.set("issues/comments", []issueObj{})
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueRepoArgs())

	// Listed by creation, an issue transferred in sits among older ones under
	// the newest number.
	api.set("issues", []issueObj{issueDoc(102), issueDoc(101), issueDoc(103)})
	var got []string
	for range 5 {
		out := sub.poll(1, 0)
		got = append(got, ids(out.Events)...)
		if !out.HasMore {
			break
		}
	}
	assert.Equal(t, []string{"issue-opened:1101", "issue-opened:1102", "issue-opened:1103"}, got)
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestManyCommentsInOneSecondAreEachReportedOnce(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	at := issueStamp(eventsTestEpoch.Add(time.Minute))
	total := maxCommentIDsKept + 4
	var comments []issueObj
	var want []string
	for id := 1; id <= total; id++ {
		comments = append(comments, issueObj{"id": id, "created_at": at, "updated_at": at, "issue_url": "https://api.example.test/repos/fixture/widgets/issues/7"})
		want = append(want, fmt.Sprintf("issue-comment:%d", id))
	}
	api.set("issues/7/comments", comments)

	var got []string
	for range total + 2 {
		out := sub.poll(1, 0)
		got = append(got, ids(out.Events)...)
		if !out.HasMore {
			break
		}
	}
	assert.Equal(t, want, got, "more comments than are remembered, all in one second, each once and in order")
	assert.Empty(t, sub.poll(0, 0).Events)

	// An edit of one that was let go of is still an edit, not a new comment.
	comments[0] = issueObj{"id": 1, "created_at": at, "updated_at": issueStamp(eventsTestEpoch.Add(2 * time.Minute)), "issue_url": "https://api.example.test/repos/fixture/widgets/issues/7"}
	api.set("issues/7/comments", comments)
	out := sub.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.Equal(t, "comment_edited", issueOccurrenceData(t, out.Events[0]).Action)
}

func TestCommentsForgottenOfASecondStayConsumed(t *testing.T) {
	t.Parallel()
	pos := &commentPosition{At: eventsTestEpoch}
	for id := int64(1); id <= maxCommentIDsKept; id++ {
		pos.IDs = append(pos.IDs, id)
	}
	pos.keep(4)

	assert.Equal(t, []int64{13, 14, 15, 16}, pos.IDs)
	for id := int64(1); id <= 16; id++ {
		assert.True(t, pos.seen(&commentWire{ID: id, UpdatedAt: eventsTestEpoch}), "comment %d", id)
	}
	assert.False(t, pos.seen(&commentWire{ID: 17, UpdatedAt: eventsTestEpoch}))
	assert.False(t, pos.seen(&commentWire{ID: 1, UpdatedAt: eventsTestEpoch.Add(time.Second)}), "the next second starts again")
}

func TestEventsOfABatchAreReportedOldestFirst(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	at := func(seconds int) string { return issueStamp(eventsTestEpoch.Add(time.Duration(seconds) * time.Second)) }
	url := "https://api.example.test/repos/fixture/widgets/issues/7"
	// Listed by update, the comment created last comes first.
	api.set("issues/7/comments", []issueObj{
		{"id": 1, "created_at": at(9), "updated_at": at(10), "issue_url": url},
		{"id": 2, "created_at": at(2), "updated_at": at(11), "issue_url": url},
	})
	out := sub.poll(0, 0)
	assert.Equal(t, []string{"issue-comment:2", "issue-comment:1"}, ids(out.Events))
	assert.True(t, out.Events[0].Timestamp.Before(out.Events[1].Timestamp))
}

func TestAChangeBackAfterAPartialDeliveryOfTheIssueIsNotHiddenByItsEntityTag(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	status := func(id int, name string) func(issueObj) {
		return withIssueDocField("status", issueObj{"id": id, "name": name, "category": "backlog"})
	}
	api.scriptIssue(7, status(2, "Backlog"))
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	api.advance(time.Minute)
	api.set("issues/7", issueDoc(7, status(8, "In review"), withIssueDocField("body", "second body"), withIssueDocField("updated_at", issueStamp(eventsTestEpoch.Add(30*time.Second)))))
	out := sub.poll(1, 0)
	require.Len(t, out.Events, 1)
	assert.Equal(t, "edited", issueOccurrenceData(t, out.Events[0]).Action)
	assert.True(t, out.HasMore, "the status change is left for the next poll")

	// The issue is as it was when the entity tag was taken, though the position
	// has moved on from that.
	api.set("issues/7", issueDoc(7, status(2, "Backlog")))
	rest := sub.poll(0, 0)
	require.Len(t, rest.Events, 1, "the body changed back")
	assert.Equal(t, "edited", issueOccurrenceData(t, rest.Events[0]).Action)
}

func TestAChangeBackAfterAPartialDeliveryOfFieldsIsNotHiddenByTheirEntityTag(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	field := func(id int, value string) issueObj {
		return issueObj{"issue_field_id": id, "data_type": "text", "value": value}
	}
	api.scriptIssue(7)
	api.set("issues/7/issue-field-values", []issueObj{field(1, "a"), field(2, "b")})
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	assert.Empty(t, sub.poll(0, 0).Events)

	api.advance(time.Minute)
	api.set("issues/7/issue-field-values", []issueObj{field(1, "x"), field(2, "y")})
	out := sub.poll(1, 0)
	require.Len(t, out.Events, 1)
	assert.Equal(t, int64(1), issueOccurrenceData(t, out.Events[0]).FieldID)

	api.set("issues/7/issue-field-values", []issueObj{field(1, "a"), field(2, "b")})
	rest := sub.poll(0, 0)
	require.Len(t, rest.Events, 1, "the first field changed back")
	data := issueOccurrenceData(t, rest.Events[0])
	assert.Equal(t, int64(1), data.FieldID)
	assert.Equal(t, "update", data.Operation)
}

func TestFieldValuesBeyondWhatCanBeTrackedAreReportedAsAGap(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	values := func(first string) []issueObj {
		out := []issueObj{{"issue_field_id": 1, "data_type": "text", "value": first}}
		for id := 2; id <= maxTrackedIssueFields+1; id++ {
			out = append(out, issueObj{"issue_field_id": id, "data_type": "text", "value": "v"})
		}
		return out
	}
	api.scriptIssue(7)
	api.set("issues/7/issue-field-values", values("a"))
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	api.advance(time.Minute)
	api.set("issues/7/issue-field-values", values("b"))
	out := sub.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.True(t, out.Truncated, "a value that is not tracked may have changed too")
}

func TestAFullPageOfIssueEventsStaysConditional(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7)
	var history []issueObj
	for id := 1; id <= issueEventsPerPage; id++ {
		history = append(history, issueEventDoc(int64(id), "closed"))
	}
	api.set("issues/7/events", history)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	assert.Empty(t, sub.poll(0, 0).Events)
	api.take()

	assert.Empty(t, sub.poll(0, 0).Events)
	requests := api.take()
	require.NotEmpty(t, requests)
	for _, request := range requests {
		assert.True(t, strings.HasSuffix(request, " 304"), "a quiet issue with a full page of events costs nothing: %s", request)
	}

	api.set("issues/7/events", append(history, issueEventDoc(101, "reopened")))
	assert.Equal(t, []string{"101"}, ids(sub.poll(0, 0).Events), "an event after the full page is found")
}

func TestRepositoryCommentsResolveOnlyTheIssuesOfTheBatch(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.set("issues/events", []issueObj{})
	api.set("issues", []issueObj{})
	api.set("issues/comments", []issueObj{})
	for number := 1; number <= 10; number++ {
		api.set(fmt.Sprintf("issues/%d", number), issueDoc(number))
	}
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueRepoArgs())

	var comments []issueObj
	var want []string
	for number := 1; number <= 10; number++ {
		at := issueStamp(eventsTestEpoch.Add(time.Duration(number) * time.Second))
		comments = append(comments, issueObj{"id": 100 + number, "created_at": at, "updated_at": at, "issue_url": fmt.Sprintf("https://api.example.test/repos/fixture/widgets/issues/%d", number)})
		want = append(want, fmt.Sprintf("issue-comment:%d", 100+number))
	}
	api.advance(time.Minute)
	api.set("issues/comments", comments)
	api.take()

	out := sub.poll(1, 0)
	require.Len(t, out.Events, 1)
	assert.True(t, out.HasMore)
	issueReads := regexp.MustCompile(`^/repos/fixture/widgets/issues/\d+\?`)
	count := 0
	for _, request := range api.take() {
		if issueReads.MatchString(request) {
			count++
		}
	}
	assert.Equal(t, 1, count, "one comment is reported, so one issue is read")

	got := ids(out.Events)
	for range 15 {
		if !out.HasMore {
			break
		}
		out = sub.poll(1, 0)
		got = append(got, ids(out.Events)...)
	}
	assert.Equal(t, want, got)
}

func TestPollingAnIssuePositionAgainNamesChangesAsBefore(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7, withIssueDocField("sub_issues_summary", issueObj{"total": 2}))
	api.set("issues/7/issue-field-values", []issueObj{})
	api.set("issues/7/sub_issues", []issueObj{{"id": 31}, {"id": 32}})
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	start := *sub.cursor

	api.set("issues/7/issue-field-values", []issueObj{{"issue_field_id": 3, "data_type": "text", "value": "a"}})
	api.set("issues/7/sub_issues", []issueObj{{"id": 32}, {"id": 31}})
	first := sub.poll(0, 0)
	require.Len(t, first.Events, 2)

	// A response that never arrived is recovered by polling the same position
	// again, later, and its occurrences must be recognizable as the same ones.
	api.advance(time.Hour)
	replay := &eventsSubscription{t: t, reg: reg, name: sub.name, args: sub.args, cursor: &start}
	again := replay.poll(0, 0)
	assert.ElementsMatch(t, ids(first.Events), ids(again.Events))

	// The same changes made again are new occurrences.
	api.set("issues/7/issue-field-values", []issueObj{})
	api.set("issues/7/sub_issues", []issueObj{{"id": 31}, {"id": 32}})
	assert.Len(t, sub.poll(0, 0).Events, 2)
	api.set("issues/7/issue-field-values", []issueObj{{"issue_field_id": 3, "data_type": "text", "value": "a"}})
	api.set("issues/7/sub_issues", []issueObj{{"id": 32}, {"id": 31}})
	third := sub.poll(0, 0)
	require.Len(t, third.Events, 2)
	assert.Empty(t, intersect(ids(first.Events), ids(third.Events)))
}

func intersect(a, b []string) []string {
	var out []string
	for _, x := range a {
		for _, y := range b {
			if x == y {
				out = append(out, x)
			}
		}
	}
	return out
}

func TestAHistoryThatShrankIsWalkedBackAcrossPolls(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7)
	var history []issueObj
	var want []string
	for id := int64(1); id <= 150; id++ {
		kind := "closed"
		if id%2 == 0 {
			kind = "reopened"
		}
		history = append(history, issueEventDoc(id, kind))
		if id > 3 {
			want = append(want, strconv.FormatInt(id, 10))
		}
	}
	api.set("issues/7/events", history)
	poller := newRESTIssueLifecyclePoller(func(context.Context) (*gogithub.Client, error) { return client, nil })
	sub, err := IssueLifecycleChangedContract.Subscribe(json.RawMessage(`{"owner":"fixture","repo":"widgets","issue_number":7}`))
	require.NoError(t, err)

	// The position names a page that the history no longer reaches, by more
	// pages than a poll may walk back.
	res, err := poller.Poll(t.Context(), sub, events.PollRequest{State: json.RawMessage(`{"i":3,"p":9}`), MaxEvents: 1000})
	require.NoError(t, err)
	assert.Empty(t, res.Events)
	assert.True(t, res.HasMore, "the walk is unfinished, so the next poll is due at once")
	assert.False(t, res.Truncated, "nothing is known to be lost yet")
	var state map[string]any
	require.NoError(t, json.Unmarshal(res.State, &state))
	assert.EqualValues(t, 3, state["i"], "the last event consumed is kept")
	assert.EqualValues(t, 5, state["p"], "the page reached is kept")

	var got []string
	for polls := 0; res.HasMore; polls++ {
		require.Less(t, polls, 20, "the walk back ends")
		res, err = poller.Poll(t.Context(), sub, events.PollRequest{State: res.State, MaxEvents: 1000})
		require.NoError(t, err)
		assert.False(t, res.Truncated)
		got = append(got, ids(res.Events)...)
	}
	assert.Equal(t, want, got, "every event after the position is reported once")
}

func TestAFullPageIsFollowedByTheNextWhateverItsLinksSay(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPIThrough(t, func(rt http.RoundTripper) http.RoundTripper {
		return &transport.ETagTransport{Transport: rt}
	})
	api.scriptIssue(7)
	var history []issueObj
	for id := int64(1); id <= issueEventsPerPage; id++ {
		history = append(history, issueEventDoc(id, "closed"))
	}
	api.set("issues/7/events", history)
	poller := newRESTIssueLifecyclePoller(func(context.Context) (*gogithub.Client, error) { return client, nil })
	sub, err := IssueLifecycleChangedContract.Subscribe(json.RawMessage(`{"owner":"fixture","repo":"widgets","issue_number":7}`))
	require.NoError(t, err)
	_, err = poller.Poll(t.Context(), sub, events.PollRequest{MaxEvents: 10})
	require.NoError(t, err)

	// The page is unchanged, so the cache answers for it with the links it
	// had before the page after it existed.
	api.set("issues/7/events", append(history, issueEventDoc(101, "reopened")))
	res, err := poller.Poll(t.Context(), sub, events.PollRequest{State: json.RawMessage(`{"i":100,"p":1}`), MaxEvents: 10})
	require.NoError(t, err)
	assert.Equal(t, []string{"101"}, ids(res.Events))
}

func TestAFullPageOfCommentsIsFollowedByTheNextWhateverItsLinksSay(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPIThrough(t, func(rt http.RoundTripper) http.RoundTripper {
		return &transport.ETagTransport{Transport: rt}
	})
	api.scriptIssue(7)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	comment := func(id int) issueObj {
		at := issueStamp(eventsTestEpoch.Add(time.Duration(60+id) * time.Second))
		return issueObj{"id": id, "created_at": at, "updated_at": at, "issue_url": "https://api.example.test/repos/fixture/widgets/issues/7"}
	}
	var comments []issueObj
	for id := 1; id <= issueEventsPerPage; id++ {
		comments = append(comments, comment(id))
	}
	api.set("issues/7/comments", comments)
	assert.Len(t, sub.poll(100, 0).Events, issueEventsPerPage)
	assert.Empty(t, sub.poll(100, 0).Events, "nothing is new")

	api.set("issues/7/comments", append(comments, comment(101)))
	assert.Equal(t, []string{"issue-comment:101"}, ids(sub.poll(100, 0).Events))
}

func TestTheOpenedBaselineIsTheHighestNumberOnItsPage(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.set("issues/events", []issueObj{})
	api.set("issues/comments", []issueObj{})
	// Listed by creation, #103 was transferred in after #100 was created.
	api.set("issues", []issueObj{issueDoc(100), issueDoc(103)})
	sub := subscribe(t, restRegistry(t, client), EventIssueLifecycleChange, issueRepoArgs())

	api.set("issues", []issueObj{issueDoc(100, withIssueDocField("title", "renamed")), issueDoc(103)})
	assert.Empty(t, sub.poll(0, 0).Events, "an issue that was there is not opened by a change to the page")
}

func TestMoreCommentsInOneSecondThanAPollReadsAreSkippedAsAGap(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.set("issues/events", []issueObj{})
	api.set("issues", []issueObj{})
	api.set("issues/comments", []issueObj{})
	api.scriptIssue(7)
	sub := subscribe(t, restRegistry(t, client), EventIssueLifecycleChange, issueRepoArgs())

	at := eventsTestEpoch.Add(time.Minute)
	var comments []issueObj
	for id := 1; id <= maxCommentPagesPerPoll*issueEventsPerPage+1; id++ {
		comments = append(comments, issueObj{"id": id, "created_at": issueStamp(at), "updated_at": issueStamp(at), "issue_url": "https://api.example.test/repos/fixture/widgets/issues/7"})
	}
	api.set("issues/comments", comments)

	reported, gap := 0, false
	for range 10 {
		out := sub.poll(issueEventsPerPage, 0)
		reported += len(out.Events)
		gap = gap || out.Truncated
		if !out.HasMore {
			break
		}
	}
	assert.Equal(t, maxCommentPagesPerPoll*issueEventsPerPage, reported, "what the polls could read is reported once")
	assert.True(t, gap, "the comment they could not reach is a gap")

	api.set("issues/comments", []issueObj{})
	api.take()
	assert.Empty(t, sub.poll(0, 0).Events)
	assert.Contains(t, strings.Join(api.take(), " "), url.QueryEscape(issueStamp(at.Add(time.Second))), "the position is past the second that was skipped")
}

func TestBodyEditsAndStatusChangesInOneSecondStayDistinct(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.scriptIssue(7)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	start := *sub.cursor

	// The update time of the issue does not move between these edits.
	api.set("issues/7", issueDoc(7, withIssueDocField("body", "second body")))
	first := sub.poll(0, 0)
	api.set("issues/7", issueDoc(7, withIssueDocField("body", "third body")))
	second := sub.poll(0, 0)
	require.Len(t, first.Events, 1)
	require.Len(t, second.Events, 1)
	assert.NotEqual(t, ids(first.Events), ids(second.Events))

	replay := &eventsSubscription{t: t, reg: reg, name: sub.name, args: sub.args, cursor: &start}
	assert.Equal(t, ids(first.Events), ids(replay.poll(0, 0).Events), "a position polled again names its change as before")
}

func TestStartingFromACachedPageReachesTheEndWithinTheBudget(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPIThrough(t, func(rt http.RoundTripper) http.RoundTripper {
		return &transport.ETagTransport{Transport: rt}
	})
	api.scriptIssue(7)
	history := func(n int) []issueObj {
		var docs []issueObj
		for id := int64(1); id <= int64(n); id++ {
			docs = append(docs, issueEventDoc(id, "closed"))
		}
		return docs
	}
	poller := newRESTIssueLifecyclePoller(func(context.Context) (*gogithub.Client, error) { return client, nil })
	sub, err := IssueLifecycleChangedContract.Subscribe(json.RawMessage(`{"owner":"fixture","repo":"widgets","issue_number":7}`))
	require.NoError(t, err)
	api.set("issues/7/events", history(150))
	_, err = poller.Poll(t.Context(), sub, events.PollRequest{MaxEvents: 10})
	require.NoError(t, err)

	// The cache answers for the unchanged first page with the last page it
	// named then, but the page it named has since filled up and moved on.
	api.set("issues/7/events", history(1000))
	api.take()
	res, err := poller.Poll(t.Context(), sub, events.PollRequest{MaxEvents: 10})
	require.NoError(t, err)
	assert.False(t, res.Truncated)
	reads := 0
	for _, request := range api.take() {
		if strings.HasPrefix(request, "/repos/fixture/widgets/issues/7/events?") {
			reads++
		}
	}
	assert.LessOrEqual(t, reads, maxIssueEventPagesPerPoll, "the last page any response names is gone to at once")

	api.set("issues/7/events", history(1001))
	res, err = poller.Poll(t.Context(), sub, events.PollRequest{State: res.State, MaxEvents: 10})
	require.NoError(t, err)
	assert.Equal(t, []string{"1001"}, ids(res.Events), "the subscription began at the newest event")
}

func TestAHistoryTooLongForOnePollStartsFromTheNewestEventReached(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.noLinks = true
	api.scriptIssue(7)
	var history []issueObj
	for id := int64(1); id <= 10*issueEventsPerPage; id++ {
		history = append(history, issueEventDoc(id, "closed"))
	}
	api.set("issues/7/events", history)
	poller := newRESTIssueLifecyclePoller(func(context.Context) (*gogithub.Client, error) { return client, nil })
	sub, err := IssueLifecycleChangedContract.Subscribe(json.RawMessage(`{"owner":"fixture","repo":"widgets","issue_number":7}`))
	require.NoError(t, err)

	res, err := poller.Poll(t.Context(), sub, events.PollRequest{MaxEvents: 10})
	require.NoError(t, err)
	assert.True(t, res.Truncated, "the end of the history was out of reach")
	reads := 0
	for _, request := range api.take() {
		if strings.HasPrefix(request, "/repos/fixture/widgets/issues/7/events?") {
			reads++
		}
	}
	assert.Equal(t, maxIssueEventPagesPerPoll, reads)
}
