package github

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/stretchr/testify/require"
)

// acctFake is the slice of the GitHub REST API the account, notification, team
// and governance pollers read. Like the real API it answers every successful
// read with an ETag and a repeated request that carries it with 304, pages
// lists with Link headers, and names the pace pollers should keep.
type acctFake struct {
	t *testing.T

	mu       sync.Mutex
	routes   map[string]*acctRoute
	requests []acctRequest
	// clock is GitHub's clock in Date headers; the real time when zero.
	clock time.Time
}

type acctRequest struct {
	Path        string
	Query       url.Values
	IfNoneMatch string
	Status      int
}

type acctRoute struct {
	status   int
	object   any
	items    []any
	isList   bool
	pageSize int
	pollSecs int
	noETag   bool
	// filter narrows a list by the request's query, as the API does.
	filter func(q url.Values, items []any) []any
}

func newAcctFake(t *testing.T) (*acctFake, *gogithub.Client) {
	t.Helper()
	f := &acctFake{t: t, routes: map[string]*acctRoute{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	client, err := gogithub.NewClient(gogithub.WithHTTPClient(srv.Client()), gogithub.WithEnterpriseURLs(srv.URL, srv.URL))
	require.NoError(t, err)
	return f, client
}

func acctRegistry(t *testing.T) (*acctFake, *events.Registry) {
	t.Helper()
	f, client := newAcctFake(t)
	return f, restRegistry(t, client)
}

func (f *acctFake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v3"), "/")
	record := acctRequest{Path: path, Query: r.URL.Query(), IfNoneMatch: r.Header.Get("If-None-Match")}
	finish := func(status int) { record.Status = status; f.requests = append(f.requests, record) }

	if !f.clock.IsZero() {
		w.Header().Set("Date", f.clock.UTC().Format(http.TimeFormat))
	}
	route, ok := f.routes[path]
	if !ok {
		finish(http.StatusNotFound)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	if route.pollSecs > 0 {
		w.Header().Set("X-Poll-Interval", strconv.Itoa(route.pollSecs))
	}
	if route.status != 0 && route.status != http.StatusOK {
		finish(route.status)
		w.WriteHeader(route.status)
		_, _ = w.Write([]byte(`{"message":"nope"}`))
		return
	}

	body := route.object
	if route.isList {
		items := route.items
		if route.filter != nil {
			items = route.filter(r.URL.Query(), items)
		}
		perPage := 100
		if route.pageSize > 0 {
			perPage = route.pageSize
		}
		if n, err := strconv.Atoi(r.URL.Query().Get("per_page")); err == nil && n > 0 && n < perPage {
			perPage = n
		}
		page := 1
		if n, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && n > 0 {
			page = n
		}
		start, end := min((page-1)*perPage, len(items)), min(page*perPage, len(items))
		if end < len(items) {
			next := url.Values{}
			maps.Copy(next, r.URL.Query())
			next.Set("page", strconv.Itoa(page+1))
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?%s>; rel="next"`, r.Host, r.URL.Path, next.Encode()))
		}
		body = append([]any{}, items[start:end]...)
	}
	raw, err := json.Marshal(body)
	require.NoError(f.t, err)

	if !route.noETag {
		sum := sha256.Sum256(append([]byte(r.URL.RawQuery+"|"), raw...))
		etag := `W/"` + hex.EncodeToString(sum[:12]) + `"`
		w.Header().Set("ETag", etag)
		if record.IfNoneMatch == etag {
			finish(http.StatusNotModified)
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	finish(http.StatusOK)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

func (f *acctFake) route(path string) *acctRoute {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.routes[path]
	if !ok {
		r = &acctRoute{}
		f.routes[path] = r
	}
	return r
}

// list makes path a list of items, replacing any earlier content.
func (f *acctFake) list(path string, items ...any) *acctRoute {
	r := f.route(path)
	f.mu.Lock()
	defer f.mu.Unlock()
	*r = acctRoute{isList: true, items: items}
	return r
}

// object makes path a single resource.
func (f *acctFake) object(path string, body any) *acctRoute {
	r := f.route(path)
	f.mu.Lock()
	defer f.mu.Unlock()
	*r = acctRoute{object: body}
	return r
}

// fail makes path answer with a status.
func (f *acctFake) fail(path string, status int) {
	r := f.route(path)
	f.mu.Lock()
	defer f.mu.Unlock()
	*r = acctRoute{status: status}
}

// remove makes path not exist.
func (f *acctFake) remove(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.routes, path)
}

func (f *acctFake) setClock(t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clock = t
}

// take returns the requests made since the last call.
func (f *acctFake) take() []acctRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.requests
	f.requests = nil
	return out
}

func (f *acctFake) count(path string, status int) int {
	n := 0
	for _, r := range f.take() {
		if r.Path == path && r.Status == status {
			n++
		}
	}
	return n
}

func acctUser(id int64, login string) map[string]any {
	return map[string]any{"id": id, "login": login}
}

// acctData returns the payloads of a poll's occurrences as T.
func acctData[T any](t *testing.T, out *events.PollOutcome) []T {
	t.Helper()
	data := make([]T, len(out.Events))
	for i, e := range out.Events {
		v, ok := e.Data.(T)
		require.Truef(t, ok, "occurrence %d carries %T", i, e.Data)
		data[i] = v
	}
	return data
}
