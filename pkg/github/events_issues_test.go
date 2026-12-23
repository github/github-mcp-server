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
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// obj is a JSON object of a REST response.
type obj = map[string]any

// scriptedAPI serves fixed documents by path, the way GitHub serves its REST
// API: a list is paged by per_page and page and carries a Link header, every
// response has an entity tag, and a request that presents the tag it was last
// given is answered 304 without a body. Its clock is the Date it reports.
type scriptedAPI struct {
	t *testing.T

	mu       sync.Mutex
	docs     map[string]any
	clock    time.Time
	requests []string
}

func newScriptedAPI(t *testing.T) (*scriptedAPI, *gogithub.Client) {
	t.Helper()
	a := &scriptedAPI{t: t, docs: map[string]any{}, clock: eventsTestEpoch}
	srv := httptest.NewServer(http.HandlerFunc(a.serve))
	t.Cleanup(srv.Close)
	client, err := gogithub.NewClient(gogithub.WithHTTPClient(srv.Client()), gogithub.WithEnterpriseURLs(srv.URL, srv.URL))
	require.NoError(t, err)
	return a, client
}

// set serves doc at the path of a repository endpoint; a slice is served as a
// list, an http.HandlerFunc answers by itself, and nil removes the path.
func (a *scriptedAPI) set(path string, doc any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if doc == nil {
		delete(a.docs, "/repos/fixture/widgets/"+path)
		return
	}
	a.docs["/repos/fixture/widgets/"+path] = doc
}

// advance moves the clock the API reports, and returns the new time.
func (a *scriptedAPI) advance(d time.Duration) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.clock = a.clock.Add(d)
	return a.clock
}

// take returns the requests made since the last call, as "path?query", with
// " 304" appended to the ones answered as not modified.
func (a *scriptedAPI) take() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.requests
	a.requests = nil
	return out
}

func (a *scriptedAPI) serve(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api/v3")
	logged := path + "?" + r.URL.RawQuery
	w.Header().Set("Date", a.clock.Format(http.TimeFormat))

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
		if page < last {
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

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func issueDoc(number int, mods ...func(obj)) obj {
	doc := obj{"id": 1000 + number, "number": number, "state": "open", "body": "first body", "created_at": stamp(eventsTestEpoch), "updated_at": stamp(eventsTestEpoch)}
	for _, mod := range mods {
		mod(doc)
	}
	return doc
}

func asPullRequest(doc obj) { doc["pull_request"] = obj{"url": "https://example.test/pull"} }

func repoRef(fullName string, number int) obj {
	return obj{"number": number, "title": "x", "state": "open", "repository": obj{"full_name": fullName}}
}

func ev(id int64, kind string, mods ...func(obj)) obj {
	doc := obj{"id": id, "event": kind, "created_at": stamp(eventsTestEpoch.Add(time.Duration(id) * time.Second))}
	for _, mod := range mods {
		mod(doc)
	}
	return doc
}

func with(key string, value any) func(obj) { return func(d obj) { d[key] = value } }

func repoArgs() map[string]any { return map[string]any{"owner": "fixture", "repo": "widgets"} }

// scriptIssue serves an issue with the empty lists a poll of it reads.
func (a *scriptedAPI) scriptIssue(number int, mods ...func(obj)) {
	n := strconv.Itoa(number)
	a.set("issues/"+n, issueDoc(number, mods...))
	a.set("issues/"+n+"/events", []obj{})
	a.set("issues/"+n+"/comments", []obj{})
}

func occurrenceData(t *testing.T, o events.Occurrence) IssueLifecycleChangedData {
	t.Helper()
	data, ok := o.Data.(IssueLifecycleChangedData)
	require.True(t, ok, "payload of %s", o.EventID)
	assertMatchesSchema(t, IssueLifecycleChangedContract.Definition.PayloadSchema, data)
	return data
}

func TestIssueEventsMapToTheContract(t *testing.T) {
	t.Parallel()
	api, client := newScriptedAPI(t)
	api.scriptIssue(7)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	api.set("issues/7", issueDoc(7, with("state", "closed"), with("state_reason", "not_planned"), with("updated_at", stamp(eventsTestEpoch.Add(time.Minute)))))

	tests := []struct {
		name  string
		event obj
		want  IssueLifecycleChangedData
	}{
		{"closed with the event's reason", ev(101, "closed", with("state_reason", "completed")), IssueLifecycleChangedData{Action: "closed", StateReason: "completed"}},
		{"closed falls back to the issue's reason", ev(102, "closed"), IssueLifecycleChangedData{Action: "closed", StateReason: "not_planned"}},
		{"reopened", ev(103, "reopened"), IssueLifecycleChangedData{Action: "reopened"}},
		{"labeled", ev(104, "labeled", with("label", obj{"name": "bug"})), IssueLifecycleChangedData{Action: "labeled", Label: "bug"}},
		{"unlabeled", ev(105, "unlabeled", with("label", obj{"name": "bug"})), IssueLifecycleChangedData{Action: "unlabeled", Label: "bug"}},
		{"assigned", ev(106, "assigned", with("assignee", obj{"id": 42})), IssueLifecycleChangedData{Action: "assigned", AssigneeID: 42}},
		{"unassigned", ev(107, "unassigned", with("assignee", obj{"id": 42})), IssueLifecycleChangedData{Action: "unassigned", AssigneeID: 42}},
		{"milestoned", ev(108, "milestoned", with("milestone", obj{"title": "v1"})), IssueLifecycleChangedData{Action: "milestoned", Milestone: "v1"}},
		{"demilestoned", ev(109, "demilestoned", with("milestone", obj{"title": "v1"})), IssueLifecycleChangedData{Action: "demilestoned", Milestone: "v1"}},
		{"renamed is an edit of the title", ev(110, "renamed", with("rename", obj{"from": "a", "to": "b"})), IssueLifecycleChangedData{Action: "edited", Changes: []string{"title"}}},
		{"locked", ev(111, "locked", with("lock_reason", "spam")), IssueLifecycleChangedData{Action: "locked", LockReason: "spam"}},
		{"unlocked", ev(112, "unlocked"), IssueLifecycleChangedData{Action: "unlocked"}},
		{"pinned", ev(113, "pinned"), IssueLifecycleChangedData{Action: "pinned"}},
		{"unpinned", ev(114, "unpinned"), IssueLifecycleChangedData{Action: "unpinned"}},
		{"marked as duplicate", ev(115, "marked_as_duplicate"), IssueLifecycleChangedData{Action: "marked_as_duplicate"}},
		{"unmarked as duplicate", ev(116, "unmarked_as_duplicate"), IssueLifecycleChangedData{Action: "unmarked_as_duplicate"}},
		{"converted to a discussion", ev(117, "converted_to_discussion"), IssueLifecycleChangedData{Action: "converted_to_discussion"}},
		{"transferred in", ev(118, "transferred"), IssueLifecycleChangedData{Action: "transferred_in"}},
		{"type added", ev(119, "issue_type_added", with("issue_type", obj{"id": 5, "name": "Bug"})), IssueLifecycleChangedData{Action: "typed", IssueType: "Bug", IssueTypeID: 5}},
		{"type changed", ev(120, "issue_type_changed", with("issue_type", obj{"id": 6, "name": "Task"}), with("prev_issue_type", obj{"id": 5, "name": "Bug"})),
			IssueLifecycleChangedData{Action: "typed", IssueType: "Task", IssueTypeID: 6, PreviousIssueType: "Bug", PreviousIssueTypeID: 5}},
		{"type removed", ev(121, "issue_type_removed", with("issue_type", obj{"id": 6, "name": "Task"})), IssueLifecycleChangedData{Action: "untyped", IssueType: "Task", IssueTypeID: 6}},
		{"sub-issue added", ev(122, "sub_issue_added", with("sub_issue", repoRef("Fixture/Widgets", 20))), IssueLifecycleChangedData{Action: "sub_issue_added", RelatedIssueNumber: 20}},
		{"sub-issue removed", ev(123, "sub_issue_removed", with("sub_issue", repoRef("fixture/widgets", 20))), IssueLifecycleChangedData{Action: "sub_issue_removed", RelatedIssueNumber: 20}},
		{"parent added", ev(124, "parent_issue_added", with("parent_issue", repoRef("fixture/widgets", 3))), IssueLifecycleChangedData{Action: "parent_issue_added", RelatedIssueNumber: 3}},
		{"parent removed", ev(125, "parent_issue_removed", with("parent_issue", repoRef("fixture/widgets", 3))), IssueLifecycleChangedData{Action: "parent_issue_removed", RelatedIssueNumber: 3}},
		{"blocked by added", ev(126, "blocked_by_added", with("blocked_by", repoRef("fixture/widgets", 4))), IssueLifecycleChangedData{Action: "blocked_by_added", RelatedIssueNumber: 4}},
		{"blocked by removed", ev(127, "blocked_by_removed", with("blocked_by", repoRef("fixture/widgets", 4))), IssueLifecycleChangedData{Action: "blocked_by_removed", RelatedIssueNumber: 4}},
		{"blocking added", ev(128, "blocking_added", with("blocking", repoRef("fixture/widgets", 5))), IssueLifecycleChangedData{Action: "blocking_added", RelatedIssueNumber: 5}},
		{"blocking removed", ev(129, "blocking_removed", with("blocking", repoRef("fixture/widgets", 5))), IssueLifecycleChangedData{Action: "blocking_removed", RelatedIssueNumber: 5}},
		{"a link to another repository names no issue", ev(130, "blocked_by_added", with("blocked_by", repoRef("other/private", 9))), IssueLifecycleChangedData{Action: "blocked_by_added"}},
	}
	var stream []obj
	for _, tc := range tests {
		stream = append(stream, tc.event)
	}
	// Events that are not part of the lifecycle are consumed without being reported.
	stream = append(stream, ev(131, "subscribed"), ev(132, "mentioned"), ev(133, "cross-referenced"), ev(134, "added_to_project_v2"))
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
		assert.Equal(t, want, occurrenceData(t, o), tc.name)
	}
	assert.Empty(t, sub.poll(100, 0).Events, "unreported events are not offered again")
}

func TestRepositoryIssueEventsAreAttributedAndPullRequestsDropped(t *testing.T) {
	t.Parallel()
	api, client := newScriptedAPI(t)
	issue := func(number int, mods ...func(obj)) func(obj) {
		return with("issue", issueDoc(number, mods...))
	}
	api.set("issues/events", []obj{ev(5, "closed", issue(2))})
	api.set("issues", []obj{issueDoc(2)})
	api.set("issues/comments", []obj{})
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, repoArgs())

	api.advance(time.Minute)
	// Newest first, as the API lists them.
	api.set("issues/events", []obj{
		ev(9, "labeled", with("label", obj{"name": "bug"}), issue(3)),
		ev(8, "closed", issue(9, asPullRequest)),
		ev(7, "closed", issue(3, with("state", "closed"), with("state_reason", "not_planned"))),
		ev(6, "locked", with("lock_reason", "resolved"), issue(2)),
		ev(5, "closed", issue(2)),
	})
	out := sub.poll(0, 0)
	assert.Equal(t, []string{"6", "7", "9"}, ids(out.Events))
	var got []IssueLifecycleChangedData
	for _, o := range out.Events {
		got = append(got, occurrenceData(t, o))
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
	api, client := newScriptedAPI(t)
	api.set("issues/events", []obj{})
	api.set("issues", []obj{issueDoc(4)})
	api.set("issues/comments", []obj{})
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, repoArgs())

	api.advance(time.Minute)
	api.set("issues", []obj{issueDoc(7), issueDoc(6, asPullRequest), issueDoc(5), issueDoc(4)})
	out := sub.poll(0, 0)
	assert.Equal(t, []string{"issue-opened:1005", "issue-opened:1007"}, ids(out.Events))
	assert.Equal(t, IssueLifecycleChangedData{Owner: "fixture", Repo: "widgets", IssueNumber: 5, IssueID: 1005, Action: "opened"}, occurrenceData(t, out.Events[0]))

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
	api, client := newScriptedAPI(t)
	api.scriptIssue(7)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	assert.Empty(t, sub.poll(0, 0).Events)

	created := api.advance(time.Minute)
	comment := obj{"id": 55, "created_at": stamp(created), "updated_at": stamp(created), "issue_url": "https://api.example.test/repos/fixture/widgets/issues/7"}
	api.set("issues/7/comments", []obj{comment})
	out := sub.poll(0, 0)
	require.Equal(t, []string{"issue-comment:55"}, ids(out.Events))
	assert.Equal(t, IssueLifecycleChangedData{Owner: "fixture", Repo: "widgets", IssueNumber: 7, IssueID: 1007, Action: "commented", CommentID: 55}, occurrenceData(t, out.Events[0]))
	assert.Equal(t, created, out.Events[0].Timestamp)
	assert.Empty(t, sub.poll(0, 0).Events, "a comment is reported once")

	edited := api.advance(time.Hour)
	comment = obj{"id": 55, "created_at": stamp(created), "updated_at": stamp(edited), "issue_url": comment["issue_url"]}
	api.set("issues/7/comments", []obj{comment})
	out = sub.poll(0, 0)
	require.Equal(t, []string{"issue-comment-edited:55:" + strconv.FormatInt(edited.Unix(), 10)}, ids(out.Events))
	assert.Equal(t, "comment_edited", occurrenceData(t, out.Events[0]).Action)
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestRepositoryCommentsNameTheirIssueAndSkipPullRequests(t *testing.T) {
	t.Parallel()
	api, client := newScriptedAPI(t)
	api.set("issues/events", []obj{})
	api.set("issues", []obj{})
	api.set("issues/comments", []obj{})
	api.set("issues/3", issueDoc(3))
	api.set("issues/9", issueDoc(9, asPullRequest))
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, repoArgs())

	at := api.advance(time.Minute)
	comment := func(id, number int) obj {
		return obj{"id": id, "created_at": stamp(at), "updated_at": stamp(at), "issue_url": fmt.Sprintf("https://api.example.test/repos/fixture/widgets/issues/%d", number)}
	}
	api.set("issues/comments", []obj{comment(10, 3), comment(11, 9)})
	out := sub.poll(0, 0)
	require.Equal(t, []string{"issue-comment:10"}, ids(out.Events))
	assert.Equal(t, IssueLifecycleChangedData{Owner: "fixture", Repo: "widgets", IssueNumber: 3, IssueID: 1003, Action: "commented", CommentID: 10}, occurrenceData(t, out.Events[0]))
}

func TestAQuietIssueCostsNoRateLimit(t *testing.T) {
	t.Parallel()
	api, client := newScriptedAPI(t)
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

func TestChangesWithNoEventAreFoundByComparison(t *testing.T) {
	t.Parallel()
	api, client := newScriptedAPI(t)
	status := func(id int, name, category string) func(obj) {
		return with("status", obj{"id": id, "name": name, "category": category})
	}
	field := func(id int, value string) obj {
		return obj{"issue_field_id": id, "data_type": "text", "value": value}
	}
	api.scriptIssue(7, with("sub_issues_summary", obj{"total": 2}), status(2, "Backlog", "backlog"))
	api.set("issues/7/sub_issues", []obj{{"id": 31}, {"id": 32}})
	api.set("issues/7/issue-field-values", []obj{field(1, "a"), field(2, "b")})
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	assert.Empty(t, sub.poll(0, 0).Events, "nothing changed")

	api.advance(time.Minute)
	api.set("issues/7", issueDoc(7, with("sub_issues_summary", obj{"total": 2}), status(8, "In review", "active"), with("body", "second body")))
	api.set("issues/7/sub_issues", []obj{{"id": 32}, {"id": 31}})
	api.set("issues/7/issue-field-values", []obj{field(1, "changed")})
	out := sub.poll(0, 0)

	var got []IssueLifecycleChangedData
	for _, o := range out.Events {
		got = append(got, occurrenceData(t, o))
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

	api.set("issues/7", issueDoc(7, with("sub_issues_summary", obj{"total": 2})))
	out = sub.poll(0, 0)
	require.Len(t, out.Events, 2, "the status cleared and the body changed back")
}

func TestATransferredIssueIsReportedOnceThenGone(t *testing.T) {
	t.Parallel()
	api, client := newScriptedAPI(t)
	api.scriptIssue(7)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	// The API sends the request for the old number on to the issue's new home.
	api.set("issues/7", obj{"id": 5555, "number": 2, "state": "open", "created_at": stamp(eventsTestEpoch), "updated_at": stamp(eventsTestEpoch)})
	api.advance(time.Minute)
	out := sub.poll(0, 0)
	require.Equal(t, []string{"issue-transferred-out:1007"}, ids(out.Events))
	assert.Equal(t, IssueLifecycleChangedData{Owner: "fixture", Repo: "widgets", IssueNumber: 7, IssueID: 1007, Action: "transferred_out"}, occurrenceData(t, out.Events[0]))

	_, err := sub.pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code)
}

func TestAnEarlierPositionStillResumes(t *testing.T) {
	t.Parallel()
	api, client := newScriptedAPI(t)
	api.scriptIssue(7)
	api.set("issues/7/events", []obj{ev(2, "closed"), ev(3, "reopened"), ev(4, "closed")})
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

func TestEventsFromSeveralSourcesDrainInOrderAcrossPolls(t *testing.T) {
	t.Parallel()
	api, client := newScriptedAPI(t)
	api.set("issues/events", []obj{})
	api.set("issues", []obj{issueDoc(3)})
	api.set("issues/comments", []obj{})
	api.set("issues/3", issueDoc(3))
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, repoArgs())

	base := api.advance(time.Minute)
	issue := func(number int) func(obj) { return with("issue", issueDoc(number)) }
	at := func(seconds int) func(obj) {
		return with("created_at", stamp(base.Add(time.Duration(seconds)*time.Second)))
	}
	comment := func(id, seconds int) obj {
		when := stamp(base.Add(time.Duration(seconds) * time.Second))
		return obj{"id": id, "created_at": when, "updated_at": when, "issue_url": "https://api.example.test/repos/fixture/widgets/issues/3"}
	}
	api.set("issues/events", []obj{ev(4, "closed", issue(3), at(4)), ev(3, "reopened", issue(3), at(2)), ev(2, "closed", issue(3), at(0))})
	api.set("issues/comments", []obj{comment(20, 1), comment(21, 3), comment(22, 5)})
	api.set("issues", []obj{issueDoc(9, with("created_at", stamp(base.Add(2500*time.Millisecond)))), issueDoc(3)})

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
	api, client := newScriptedAPI(t)
	api.set("issues/events", []obj{})
	api.set("issues", []obj{})
	api.set("issues/comments", []obj{})
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, repoArgs())

	issue := with("issue", issueDoc(3))
	api.advance(time.Minute)
	api.set("issues/events", []obj{
		ev(2, "reopened", issue, with("created_at", stamp(time.Now().Add(-time.Minute)))),
		ev(1, "closed", issue, with("created_at", stamp(time.Now().Add(-48*time.Hour)))),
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
	api, client := newScriptedAPI(t)
	api.scriptIssue(7)
	api.set("issues/7/issue-field-values", []obj{})
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))
	assert.Empty(t, sub.poll(0, 0).Events)

	value := func(v string) []obj { return []obj{{"issue_field_id": 3, "data_type": "text", "value": v}} }
	for i, step := range []struct {
		values    []obj
		operation string
	}{
		{value("a"), "update"},
		{[]obj{}, "delete"},
		{value("b"), "update"},
	} {
		api.advance(time.Minute)
		api.set("issues/7/issue-field-values", step.values)
		out := sub.poll(0, 0)
		require.Len(t, out.Events, 1, "step %d", i)
		data := occurrenceData(t, out.Events[0])
		assert.Equal(t, "field_value_changed", data.Action)
		assert.Equal(t, int64(3), data.FieldID)
		assert.Equal(t, step.operation, data.Operation)
	}
}

func TestACommentCreatedBeforeTheBatchEndsStaysCreated(t *testing.T) {
	t.Parallel()
	api, client := newScriptedAPI(t)
	api.scriptIssue(7)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7))

	at := func(seconds int) string { return stamp(eventsTestEpoch.Add(time.Duration(seconds) * time.Second)) }
	url := "https://api.example.test/repos/fixture/widgets/issues/7"
	// Listed by update, the first comment's update is later than the second
	// comment was created, so a batch that ends between them moves the
	// position past the second comment's creation.
	api.set("issues/7/comments", []obj{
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
