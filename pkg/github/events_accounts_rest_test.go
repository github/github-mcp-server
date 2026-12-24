package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bearerTransport authenticates every request of a client with one token.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func TestClientsWithNoTokenInTheirContextDoNotShareCachedResponses(t *testing.T) {
	t.Parallel()
	t0 := time.Now().UTC().Truncate(time.Second)
	modified := map[string]time.Time{"Bearer a": t0, "Bearer b": t0.Add(-time.Hour)}
	body := map[string]int{"Bearer a": 1, "Bearer b": 2}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		w.Header().Set("Last-Modified", modified[auth].Format(http.TimeFormat))
		if since, err := http.ParseTime(r.Header.Get("If-Modified-Since")); err == nil && !modified[auth].After(since) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = fmt.Fprintf(w, `[{"id":%d}]`, body[auth])
	}))
	t.Cleanup(srv.Close)
	newClient := func(token string) *gogithub.Client {
		client, err := gogithub.NewClient(
			gogithub.WithHTTPClient(&http.Client{Transport: bearerTransport{token}}),
			gogithub.WithEnterpriseURLs(srv.URL, srv.URL))
		require.NoError(t, err)
		return client
	}
	a, b := newClient("a"), newClient("b")

	read := func(client *gogithub.Client) (int64, bool) {
		var items []struct {
			ID int64 `json:"id"`
		}
		page, _, err := accountsFetch(context.Background(), client, "user/things", &items, "reading", "things", false)
		require.NoError(t, err)
		require.Len(t, items, 1)
		return items[0].ID, page.Revalidated
	}
	id, revalidated := read(a)
	assert.Equal(t, int64(1), id)
	assert.False(t, revalidated)

	// B's resource is older than A's, so A's validator would get a 304 for it,
	// and with it A's body.
	id, revalidated = read(b)
	assert.Equal(t, int64(2), id, "B reads its own response, not A's")
	assert.False(t, revalidated, "A's validators are not sent on B's behalf")

	for token, client := range map[string]*gogithub.Client{"a": a, "b": b} {
		id, revalidated = read(client)
		assert.Equal(t, int64(map[string]int{"a": 1, "b": 2}[token]), id)
		assert.True(t, revalidated, "each client still revalidates its own responses")
	}
}

func TestANotModifiedAnswerCanMoveTheListsNextPage(t *testing.T) {
	t.Parallel()
	f, client := newAcctFake(t)
	var items []any
	for i := range accountsPerPage {
		items = append(items, acctUser(int64(i+1), "u"+strconv.Itoa(i+1)))
	}
	f.list("user/followers", items...)
	got, _, _, more, err := accountsListAll[map[string]any](context.Background(), client, "user/followers", 3, "reading", "followers", false)
	require.NoError(t, err)
	assert.Len(t, got, accountsPerPage)
	assert.False(t, more)

	// The first page is the same, so it is answered 304, now with a link to a
	// second page that did not exist before.
	f.list("user/followers", append(items, acctUser(500, "late"))...)
	f.take()
	got, _, _, more, err = accountsListAll[map[string]any](context.Background(), client, "user/followers", 3, "reading", "followers", false)
	require.NoError(t, err)
	assert.Len(t, got, accountsPerPage+1, "the page the 304's Link names is read")
	assert.False(t, more)
	assert.Equal(t, http.StatusNotModified, f.take()[0].Status)
}

func TestListsAreReadWhetherBareOrWrapped(t *testing.T) {
	t.Parallel()
	type item struct {
		ID int `json:"id"`
	}
	for name, tc := range map[string]struct {
		body string
		want []item
		fail bool
	}{
		"a bare array":                  {body: `[{"id":1},{"id":2}]`, want: []item{{1}, {2}}},
		"an empty array":                {body: `[]`},
		"a wrapped array":               {body: `{"total_count":2,"rulesets":[{"id":1},{"id":2}]}`, want: []item{{1}, {2}}},
		"a wrapped empty array":         {body: `{"total_count":0,"rulesets":[]}`},
		"an object with several arrays": {body: `{"a":[],"b":[]}`, fail: true},
		"an object with none":           {body: `{"message":"nope"}`, fail: true},
		"something else":                {body: `"x"`, fail: true},
	} {
		t.Run(name, func(t *testing.T) {
			var got accountsItems[item]
			err := json.Unmarshal([]byte(tc.body), &got)
			if tc.fail {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.ElementsMatch(t, tc.want, []item(got))
		})
	}
}

func TestAFeedKeepsItsPlaceAmongMoreTiesThanItRemembers(t *testing.T) {
	t.Parallel()
	at := time.Unix(1_700_000_000, 0)
	var state accountFeedState
	state.T = at.Unix()
	const total = 3 * maxAccountFeedTies
	for i := 1; i <= total; i++ {
		id := strconv.Itoa(i)
		require.True(t, state.fresh(id, at), id)
		state.consume(id, at)
	}
	assert.LessOrEqual(t, len(state.IDs), maxAccountFeedTies, "the ties remembered stay bounded")
	for i := 1; i <= total; i++ {
		assert.False(t, state.fresh(strconv.Itoa(i), at), "%d was consumed, and is not delivered again", i)
	}
	assert.True(t, state.fresh(strconv.Itoa(total+1), at))
	assert.True(t, state.fresh("1", at.Add(time.Second)), "a later second starts afresh")

	state.consume("1", at.Add(time.Second))
	assert.Empty(t, state.W, "and has no watermark")
	assert.True(t, state.valid())
	assert.False(t, accountFeedState{T: 1, S: 2}.valid(), "a cursor cannot list from after its position")
}

func TestABacklogKeepsTheIntervalGitHubAsksFor(t *testing.T) {
	t.Parallel()
	f, reg := acctRegistry(t)
	t0 := time.Now().UTC().Truncate(time.Second)
	f.setClock(t0)
	f.list("user/followers")
	acctInbox(f, "notifications")
	f.list("repos/acme/widgets/rulesets/rule-suites")
	polls := map[string]*eventsSubscription{
		"notifications": subscribe(t, reg, EventNotificationsInboxUpdated, map[string]any{}),
		"followers":     subscribe(t, reg, EventUsersFollowerChanged, map[string]any{}),
		"rule suites":   subscribe(t, reg, EventGovernanceRuleSuiteEvaluated, map[string]any{"level": "repository", "owner": "acme", "repo": "widgets"}),
	}

	var threads, people, suites []any
	for i := 1; i <= 3; i++ {
		at := t0.Add(time.Duration(i) * 10 * time.Second)
		threads = append(threads, acctNotification(strconv.Itoa(i), "mention", "Issue", i, at))
		people = append(people, acctUser(int64(i), "user"+strconv.Itoa(i)))
		suites = append([]any{acctRuleSuite(int64(i), "fail", at)}, suites...)
	}
	acctInbox(f, "notifications", threads...).pollSecs = 60
	f.list("user/followers", people...).pollSecs = 60
	f.list("repos/acme/widgets/rulesets/rule-suites", suites...).pollSecs = 60

	// A backlog that needs another read of the list waits for the interval
	// GitHub asks for: it is reported as not yet available, with that
	// interval, and the polls that follow deliver the rest.
	for name, sub := range polls {
		first := sub.poll(2, 0)
		assert.Len(t, first.Events, 2, name)
		assert.False(t, first.HasMore, "%s: the backlog is held back, not drained at once", name)
		assert.Equal(t, time.Minute, first.NextPoll, "%s: more to read does not override X-Poll-Interval", name)

		second := sub.poll(2, 0)
		assert.Len(t, second.Events, 1, "%s: the rest of the backlog is delivered by the next poll", name)
		assert.False(t, second.HasMore, name)
	}
}
