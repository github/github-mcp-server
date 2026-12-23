package github

import (
	"fmt"
	"net/http"
	"net/http/httptest"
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
			assert.True(t, first.HasMore)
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
	var calls atomic.Int32
	reg := gistRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		const comment = `{"id":1,"created_at":"2026-01-01T00:00:01Z"}`
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Link", `<https://api.github.com/gists/ab/comments?page=2>; rel="next", <https://api.github.com/gists/ab/comments?page=12>; rel="last"`)
			_, _ = fmt.Fprint(w, `[]`)
		case 2:
			assert.Equal(t, "12", r.URL.Query().Get("page"))
			_, _ = fmt.Fprint(w, `[`+comment+`]`)
		case 3:
			assert.Equal(t, "12", r.URL.Query().Get("page"))
			w.Header().Set("Link", `<https://api.github.com/gists/ab/comments?page=13>; rel="next"`)
			_, _ = fmt.Fprint(w, `[`+comment+`]`)
		default:
			assert.Equal(t, "13", r.URL.Query().Get("page"))
			_, _ = fmt.Fprint(w, `[{"id":2,"created_at":"2026-01-01T00:00:02Z"}]`)
		}
	})
	sub := subscribe(t, reg, EventGistCommented, map[string]any{"gist_id": "ab"})
	out := sub.poll(1, time.Second)
	assert.Empty(t, out.Events)
	assert.True(t, out.Truncated)
	assert.Empty(t, sub.poll(1, 0).Events)
}
