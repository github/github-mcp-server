package github

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func gistRegistry(t *testing.T, handler http.HandlerFunc) *events.Registry {
	t.Helper()
	api := httptest.NewServer(handler)
	t.Cleanup(api.Close)
	c, err := gogithub.NewClient(gogithub.WithHTTPClient(api.Client()), gogithub.WithEnterpriseURLs(api.URL, api.URL))
	require.NoError(t, err)
	return restRegistry(t, c)
}

func TestGistActivity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, initial, updated, first, second string
	}{
		{EventGistCreated, "users/octo/gists", `[{"id":"a","created_at":"2026-01-01T00:00:01Z"}]`,
			`[{"id":"c","created_at":"2026-01-01T00:00:02Z"},{"id":"b","created_at":"2026-01-01T00:00:01Z"},{"id":"a","created_at":"2026-01-01T00:00:01Z"}]`,
			"gists.gist.created:b", "gists.gist.created:c"},
		{EventGistUpdated, "gists/ab/commits", `[{"version":"a","committed_at":"2026-01-01T00:00:02Z"}]`,
			`[{"version":"c","committed_at":"2026-01-01T00:00:03Z"},{"version":"b","committed_at":"2026-01-01T00:00:01Z"},{"version":"a","committed_at":"2026-01-01T00:00:02Z"}]`,
			"gists.gist.updated:ab:b", "gists.gist.updated:ab:c"},
		{EventGistForked, "gists/ab/forks", `[]`,
			`[{"id":"b","created_at":"2026-01-01T00:00:01Z"},{"id":"c","created_at":"2026-01-01T00:00:01Z"}]`,
			"gists.gist.forked:ab:b", "gists.gist.forked:ab:c"},
		{EventGistCommented, "gists/ab/comments", `[]`,
			`[{"id":2,"created_at":"2026-01-01T00:00:01Z","body":"untrusted"},{"id":3,"created_at":"2026-01-01T00:00:02Z"}]`,
			"gists.gist.commented:ab:2", "gists.gist.commented:ab:3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			reg := gistRegistry(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api/v3/"+tc.path, r.URL.Path)
				assert.Equal(t, "100", r.URL.Query().Get("per_page"))
				w.Header().Set("X-Poll-Interval", "63")
				tag := r.Header.Get("If-None-Match")
				switch calls.Add(1) {
				case 1:
					w.Header().Set("ETag", `"baseline"`)
					_, _ = fmt.Fprint(w, tc.initial)
				case 2:
					assert.Equal(t, `"baseline"`, tag)
					w.WriteHeader(http.StatusNotModified)
				case 3, 4:
					assert.NotEqual(t, `"updated"`, tag, "a partial batch cannot use its new ETag")
					w.Header().Set("ETag", `"updated"`)
					_, _ = fmt.Fprint(w, tc.updated)
				default:
					assert.Equal(t, `"updated"`, tag)
					w.WriteHeader(http.StatusNotModified)
				}
			})
			args := map[string]any{"gist_id": "AB"}
			if tc.name == EventGistCreated {
				args = map[string]any{"username": "octo"}
			}
			sub := subscribe(t, reg, tc.name, args)
			start := *sub.cursor
			quiet := sub.poll(1, 0)
			assert.Equal(t, start, quiet.Cursor)
			assert.Equal(t, 63*time.Second, quiet.NextPoll)
			first := sub.poll(1, 0)
			require.Equal(t, []string{tc.first}, ids(first.Events))
			assert.False(t, first.HasMore, "draining the backlog needs another request, which X-Poll-Interval holds back")
			assert.Equal(t, 63*time.Second, first.NextPoll)
			assert.NotContains(t, occurrencesJSON(t, first), "untrusted")
			second := sub.poll(1, 0)
			assert.Equal(t, []string{tc.second}, ids(second.Events))
			assert.False(t, second.HasMore)
			assert.False(t, second.Truncated)
			assert.Empty(t, sub.poll(1, 0).Events)
		})
	}
}

func TestGistStarChecksVisibility(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	reg := gistRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/gists/ab/star" {
			switch calls.Add(1) {
			case 1, 2, 5:
				w.WriteHeader(http.StatusNotFound)
			default:
				w.WriteHeader(http.StatusNoContent)
			}
			return
		}
		assert.Equal(t, "/api/v3/gists/ab", r.URL.Path)
		switch calls.Load() {
		case 1:
			w.Header().Set("Last-Modified", "Mon, 02 Jan 2006 15:04:05 GMT")
			_, _ = fmt.Fprint(w, `{"id":"ab"}`)
		case 2:
			assert.Equal(t, "Mon, 02 Jan 2006 15:04:05 GMT", r.Header.Get("If-Modified-Since"))
			w.WriteHeader(http.StatusNotModified)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	sub := subscribe(t, reg, EventGistStarred, map[string]any{"gist_id": "ab"})
	assert.Empty(t, sub.poll(0, 0).Events)
	out := sub.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.Equal(t, GistEventData{GistID: "ab"}, out.Events[0].Data)
	assert.Empty(t, sub.poll(0, 0).Events)
	_, err := sub.pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code)
}

func TestGistCommentTail(t *testing.T) {
	t.Parallel()
	var changed atomic.Bool
	reg := gistRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		const comment = `{"id":1,"created_at":"2026-01-01T00:00:01Z"}`
		switch r.URL.Query().Get("page") {
		case "1":
			w.Header().Set("Link", `<https://api.github.com/gists/ab/comments?page=2>; rel="next", <https://api.github.com/gists/ab/comments?page=12>; rel="last"`)
			_, _ = fmt.Fprint(w, `[]`)
		case "11":
			w.Header().Set("Link", `<https://api.github.com/gists/ab/comments?page=12>; rel="next"`)
			_, _ = fmt.Fprint(w, `[{"id":3,"created_at":"2026-01-01T00:00:00Z"}]`)
		case "12":
			if changed.Load() {
				w.Header().Set("Link", `<https://api.github.com/gists/ab/comments?page=13>; rel="next"`)
			}
			_, _ = fmt.Fprint(w, `[`+comment+`]`)
		default:
			assert.Equal(t, "13", r.URL.Query().Get("page"))
			if r.Header.Get("If-None-Match") != "" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"tail"`)
			_, _ = fmt.Fprint(w, `[{"id":2,"created_at":"2026-01-01T00:00:02Z"}]`)
		}
	})
	sub := subscribe(t, reg, EventGistCommented, map[string]any{"gist_id": "ab"})
	changed.Store(true)
	out := sub.poll(1, time.Second)
	assert.Empty(t, out.Events)
	assert.True(t, out.Truncated)
	assert.Empty(t, sub.poll(1, 0).Events)
}

// TestGistFullTailPageIsReread covers a tail page that holds a full page of
// rows: a 304 for it would carry no Link header, hiding a new next page, so it
// is read unconditionally.
func TestGistFullTailPageIsReread(t *testing.T) {
	t.Parallel()
	var grown atomic.Bool
	reg := gistRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			assert.True(t, grown.Load())
			_, _ = fmt.Fprint(w, `[{"id":101,"created_at":"2026-01-01T01:00:00Z"}]`)
			return
		}
		assert.Equal(t, "1", r.URL.Query().Get("page"))
		if r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"full"`)
		if grown.Load() {
			w.Header().Set("Link", `<https://api.github.com/gists/ab/comments?page=2>; rel="next", <https://api.github.com/gists/ab/comments?page=2>; rel="last"`)
		}
		rows := make([]string, 100)
		for i := range rows {
			at := time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC).Format(time.RFC3339)
			rows[i] = fmt.Sprintf(`{"id":%d,"created_at":%q}`, i+1, at)
		}
		_, _ = fmt.Fprint(w, "["+strings.Join(rows, ",")+"]")
	})
	sub := subscribe(t, reg, EventGistCommented, map[string]any{"gist_id": "ab"})
	assert.Empty(t, sub.poll(10, 0).Events)
	grown.Store(true)
	assert.Equal(t, []string{"gists.gist.commented:ab:101"}, ids(sub.poll(10, 0).Events))
}

func TestGistSameSecondPageShift(t *testing.T) {
	t.Parallel()
	var changed atomic.Bool
	reg := gistRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "1" {
			w.Header().Set("Link", `<https://api.github.com/gists/ab/comments?page=2>; rel="next", <https://api.github.com/gists/ab/comments?page=2>; rel="last"`)
			if changed.Load() {
				_, _ = fmt.Fprint(w, `[{"id":2,"created_at":"2026-01-01T00:00:01Z"},{"id":3,"created_at":"2026-01-01T00:00:01Z"}]`)
			} else {
				_, _ = fmt.Fprint(w, `[{"id":1,"created_at":"2026-01-01T00:00:00Z"}]`)
			}
			return
		}
		if changed.Load() {
			assert.Empty(t, r.Header.Get("If-None-Match"), "the preceding page may have changed even if this page has not")
			_, _ = fmt.Fprint(w, `[{"id":4,"created_at":"2026-01-01T00:00:01Z"}]`)
		} else {
			_, _ = fmt.Fprint(w, `[{"id":2,"created_at":"2026-01-01T00:00:01Z"}]`)
		}
	})
	sub := subscribe(t, reg, EventGistCommented, map[string]any{"gist_id": "ab"})
	changed.Store(true)
	assert.Equal(t, []string{"gists.gist.commented:ab:3"}, ids(sub.poll(1, 0).Events))
	assert.Equal(t, []string{"gists.gist.commented:ab:4"}, ids(sub.poll(1, 0).Events))
}

func TestGistActivityOverflow(t *testing.T) {
	t.Parallel()
	var count atomic.Int32
	count.Store(maxActivityTies + 1)
	reg := gistRegistry(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `[`)
		for i := range count.Load() {
			if i > 0 {
				_, _ = fmt.Fprint(w, `,`)
			}
			_, _ = fmt.Fprintf(w, `{"id":%d,"created_at":"2026-01-01T00:00:01Z"}`, i+1)
		}
		_, _ = fmt.Fprint(w, `]`)
	})
	sub := subscribe(t, reg, EventGistCommented, map[string]any{"gist_id": "ab"})
	assert.False(t, sub.poll(0, 0).Truncated)
	count.Add(1)
	assert.True(t, sub.poll(0, 0).Truncated)
}

func TestGistRevisionBatchOrder(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	reg := gistRegistry(t, func(w http.ResponseWriter, _ *http.Request) {
		const initial = `{"version":"a","committed_at":"2026-01-01T00:00:02Z"}`
		if calls.Add(1) == 1 {
			_, _ = fmt.Fprint(w, `[`+initial+`]`)
			return
		}
		_, _ = fmt.Fprint(w, `[{"version":"c","committed_at":"2026-01-01T00:00:01Z"},{"version":"b","committed_at":"2026-01-01T00:00:03Z"},`+initial+`]`)
	})
	sub := subscribe(t, reg, EventGistUpdated, map[string]any{"gist_id": "ab"})
	assert.Equal(t, []string{"gists.gist.updated:ab:c", "gists.gist.updated:ab:b"}, ids(sub.poll(2, 0).Events))
	assert.Empty(t, sub.poll(2, 0).Events)
}

func TestGistStarReplay(t *testing.T) {
	t.Parallel()
	var starred atomic.Bool
	var later atomic.Bool
	reg := gistRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/gists/ab" {
			_, _ = fmt.Fprint(w, `{"id":"ab"}`)
			return
		}
		if !starred.Load() {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		date := "Mon, 02 Jan 2006 15:04:05 GMT"
		if later.Load() {
			date = "Mon, 02 Jan 2006 15:04:06 GMT"
		}
		w.Header().Set("Date", date)
		w.WriteHeader(http.StatusNoContent)
	})
	sub := subscribe(t, reg, EventGistStarred, map[string]any{"gist_id": "ab"})
	start := sub.cursor
	starred.Store(true)
	first := sub.poll(0, 0)
	require.Len(t, first.Events, 1)
	later.Store(true)
	sub.cursor = start
	assert.Equal(t, ids(first.Events), ids(sub.poll(0, 0).Events))
	starred.Store(false)
	assert.Empty(t, sub.poll(0, 0).Events)
	starred.Store(true)
	next := sub.poll(0, time.Millisecond)
	require.Len(t, next.Events, 1)
	assert.NotEqual(t, ids(first.Events), ids(next.Events))
}

func TestGistOverflowedSecondDrainsForward(t *testing.T) {
	t.Parallel()
	var added atomic.Bool
	var lowest atomic.Int64
	reg := gistRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		page, err := strconv.Atoi(r.URL.Query().Get("page"))
		assert.NoError(t, err)
		last := 5
		if added.Load() {
			last = 6
			if lowest.Load() == 0 || int64(page) < lowest.Load() {
				lowest.Store(int64(page))
			}
		}
		link := fmt.Sprintf(`<https://api.github.com/gists/ab/comments?page=%d>; rel="last"`, last)
		if page < last {
			link = fmt.Sprintf(`<https://api.github.com/gists/ab/comments?page=%d>; rel="next", `, page+1) + link
		}
		w.Header().Set("Link", link)
		if page == 6 {
			_, _ = fmt.Fprint(w, `[{"id":501,"created_at":"2026-01-01T00:00:02Z"}]`)
			return
		}
		rows := make([]string, 100)
		for i := range rows {
			rows[i] = fmt.Sprintf(`{"id":%d,"created_at":"2026-01-01T00:00:01Z"}`, (page-1)*100+i+1)
		}
		_, _ = fmt.Fprint(w, "["+strings.Join(rows, ",")+"]")
	})
	sub := subscribe(t, reg, EventGistCommented, map[string]any{"gist_id": "ab"})
	added.Store(true)
	out := sub.poll(0, 0)
	assert.Equal(t, []string{"gists.gist.commented:ab:501"}, ids(out.Events))
	assert.False(t, out.HasMore)
	assert.Equal(t, int64(5), lowest.Load(), "rows tied at an overflowed second are not backtracked over")
}
