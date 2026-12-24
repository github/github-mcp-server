package webhookforward

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testToken = "test-token-value"

// fakeGitHub plays the two services involved: the hooks REST API and the
// websocket forwarder behind a hook's ws_url. Like GitHub, it allows one "cli"
// hook per repository and removes a hook when its socket closes.
type fakeGitHub struct {
	t *testing.T

	api *httptest.Server
	ws  *httptest.Server

	mu         sync.Mutex
	nextID     int64
	hooks      map[int64]*fakeHook
	requests   []string       // "METHOD path"
	forceError map[string]int // by method, or by "METHOD owner/repo"
	refuseWS   bool
	redirectWS string        // where the forwarder redirects a connection, if anywhere
	omitWSURL  bool          // hooks come back without a forwarder address
	holdDelete chan struct{} // when set, deletions wait until it is closed
	wsRequests []wsRequest
	patched    []map[string]any
	created    [][]string // the events each hook was created with
	acks       chan []byte
	conns      chan *websocket.Conn
}

type fakeHook struct {
	repo      string
	active    bool
	createdAt time.Time
}

type wsRequest struct{ authorization, origin string }

func newFakeGitHub(t *testing.T) (*fakeGitHub, *gogithub.Client) {
	t.Helper()
	f := &fakeGitHub{
		t: t, nextID: 100,
		hooks:      map[int64]*fakeHook{},
		forceError: map[string]int{},
		acks:       make(chan []byte, 32),
		conns:      make(chan *websocket.Conn, 32),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v3/repos/{owner}/{repo}/hooks", f.createHook)
	mux.HandleFunc("GET /api/v3/repos/{owner}/{repo}/hooks", f.listHooks)
	mux.HandleFunc("PATCH /api/v3/repos/{owner}/{repo}/hooks/{id}", f.patchHook)
	mux.HandleFunc("DELETE /api/v3/repos/{owner}/{repo}/hooks/{id}", f.deleteHook)
	// Organization hooks behave as repository hooks do; with no repo in the
	// path, they are keyed by the bare owner.
	mux.HandleFunc("POST /api/v3/orgs/{owner}/hooks", f.createHook)
	mux.HandleFunc("GET /api/v3/orgs/{owner}/hooks", f.listHooks)
	mux.HandleFunc("PATCH /api/v3/orgs/{owner}/hooks/{id}", f.patchHook)
	mux.HandleFunc("DELETE /api/v3/orgs/{owner}/hooks/{id}", f.deleteHook)
	f.api = httptest.NewServer(mux)
	f.ws = httptest.NewServer(http.HandlerFunc(f.serveWS))
	t.Cleanup(f.api.Close)
	t.Cleanup(f.ws.Close)

	client, err := gogithub.NewClient(gogithub.WithHTTPClient(f.api.Client()), gogithub.WithEnterpriseURLs(f.api.URL, f.api.URL))
	require.NoError(t, err)
	return f, client
}

func (f *fakeGitHub) record(r *http.Request) {
	f.requests = append(f.requests, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/api/v3"))
}

func (f *fakeGitHub) hookJSON(id int64, h *fakeHook) map[string]any {
	return map[string]any{
		"id": id, "name": "cli", "active": h.active, "created_at": h.createdAt,
		"ws_url": "ws" + strings.TrimPrefix(f.ws.URL, "http") + "/forward?hook_id=" + strconv.FormatInt(id, 10),
	}
}

func (f *fakeGitHub) createHook(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(r)
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	status := f.forceError["POST"]
	if forced := f.forceError["POST "+repo]; forced != 0 {
		status = forced
	}
	if status != 0 {
		http.Error(w, `{"message":"refused"}`, status)
		return
	}
	var body struct {
		Name   string   `json:"name"`
		Events []string `json:"events"`
		Active bool     `json:"active"`
	}
	assert.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
	assert.Equal(f.t, "cli", body.Name)
	assert.False(f.t, body.Active, "a hook is created inactive and activated once connected")
	f.created = append(f.created, body.Events)
	for _, h := range f.hooks {
		if h.repo == repo {
			http.Error(w, `{"message":"Validation Failed","errors":[{"message":"Hook already exists on this repository"}]}`, http.StatusUnprocessableEntity)
			return
		}
	}
	f.nextID++
	h := &fakeHook{repo: repo, createdAt: time.Now()}
	f.hooks[f.nextID] = h
	if f.omitWSURL {
		w.WriteHeader(http.StatusCreated)
		assert.NoError(f.t, json.NewEncoder(w).Encode(map[string]any{"id": f.nextID, "name": "cli", "active": false}))
		return
	}
	w.WriteHeader(http.StatusCreated)
	assert.NoError(f.t, json.NewEncoder(w).Encode(f.hookJSON(f.nextID, h)))
}

func (f *fakeGitHub) listHooks(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(r)
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	out := []map[string]any{}
	for id, h := range f.hooks {
		if h.repo == repo {
			out = append(out, f.hookJSON(id, h))
		}
	}
	assert.NoError(f.t, json.NewEncoder(w).Encode(out))
}

func (f *fakeGitHub) patchHook(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(r)
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	h, ok := f.hooks[id]
	if !ok {
		http.NotFound(w, r)
		return
	}
	var body map[string]any
	assert.NoError(f.t, json.NewDecoder(r.Body).Decode(&body))
	f.patched = append(f.patched, body)
	h.active = body["active"] == true
	assert.NoError(f.t, json.NewEncoder(w).Encode(f.hookJSON(id, h)))
}

func (f *fakeGitHub) deleteHook(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.record(r)
	hold := f.holdDelete
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if _, ok := f.hooks[id]; !ok {
		http.NotFound(w, r)
		return
	}
	delete(f.hooks, id)
	w.WriteHeader(http.StatusNoContent)
}

// serveWS accepts a forwarder connection. Closing it removes the hook, as
// GitHub does.
func (f *fakeGitHub) serveWS(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.wsRequests = append(f.wsRequests, wsRequest{r.Header.Get("Authorization"), r.Header.Get("Origin")})
	refuse, redirect := f.refuseWS, f.redirectWS
	f.mu.Unlock()
	if refuse {
		http.Error(w, "refused", http.StatusBadRequest)
		return
	}
	if redirect != "" {
		http.Redirect(w, r, redirect, http.StatusFound)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	id, _ := strconv.ParseInt(r.URL.Query().Get("hook_id"), 10, 64)
	f.conns <- conn
	for {
		_, data, err := conn.Read(context.Background())
		if err != nil {
			break
		}
		f.acks <- data
	}
	f.mu.Lock()
	delete(f.hooks, id)
	f.mu.Unlock()
}

// seed adds a hook that already exists on a repository.
func (f *fakeGitHub) seed(repo string, active bool, age time.Duration) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.hooks[f.nextID] = &fakeHook{repo: repo, active: active, createdAt: time.Now().Add(-age)}
	return f.nextID
}

func (f *fakeGitHub) hookCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.hooks)
}

func (f *fakeGitHub) count(request string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r == request || strings.HasPrefix(r, request+"/") {
			n++
		}
	}
	return n
}

func (f *fakeGitHub) conn(t *testing.T) *websocket.Conn {
	t.Helper()
	select {
	case c := <-f.conns:
		return c
	case <-time.After(5 * time.Second):
		require.FailNow(t, "no forwarder connection")
		return nil
	}
}

// send delivers a webhook the way the forwarder does and returns the client's reply.
func (f *fakeGitHub) send(t *testing.T, conn *websocket.Conn, event, id, body string) map[string]any {
	t.Helper()
	frame, err := json.Marshal(map[string]any{
		"Header": map[string][]string{"X-Github-Event": {event}, "X-Github-Delivery": {id}},
		"Body":   []byte(body),
	})
	require.NoError(t, err)
	require.NoError(t, conn.Write(context.Background(), websocket.MessageText, frame))
	select {
	case ack := <-f.acks:
		var reply map[string]any
		require.NoError(t, json.Unmarshal(ack, &reply))
		return reply
	case <-time.After(5 * time.Second):
		require.FailNow(t, "delivery was not acknowledged")
		return nil
	}
}

type recorder struct {
	mu   sync.Mutex
	seen []string
	// recorded, when set, is closed once the next delivery is recorded.
	recorded chan struct{}
}

func (r *recorder) handle(owner, repo string, d Delivery) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, fmt.Sprintf("%s/%s %s %s %s", owner, repo, d.Event, d.ID, d.Body))
	if r.recorded != nil {
		close(r.recorded)
		r.recorded = nil
	}
}

// waitFor returns every delivery recorded once there are at least n. A
// delivery is acknowledged before it is handled, so its reply does not mean
// it has been recorded yet.
func (r *recorder) waitFor(t *testing.T, n int) []string {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		r.mu.Lock()
		if len(r.seen) >= n {
			seen := append([]string(nil), r.seen...)
			r.mu.Unlock()
			return seen
		}
		if r.recorded == nil {
			r.recorded = make(chan struct{})
		}
		recorded := r.recorded
		r.mu.Unlock()
		select {
		case <-recorded:
		case <-timeout:
			require.FailNow(t, "delivery was not handled")
			return nil
		}
	}
}

func newTestForwarder(t *testing.T, client *gogithub.Client, rec *recorder, tune func(*Forwarder)) *Forwarder {
	t.Helper()
	f := New(t.Context(), Config{
		Client: client, Token: func() string { return testToken },
		Events: []string{"issues", "workflow_run"}, IdleTimeout: time.Minute,
	}, rec.handle)
	f.insecure = true
	f.retry, f.retryMax = 10*time.Millisecond, 50*time.Millisecond
	if tune != nil {
		tune(f)
	}
	t.Cleanup(func() { _ = f.Close(context.Background()) })
	return f
}

func waitUp(t *testing.T, f *Forwarder, repo string) Status {
	t.Helper()
	return waitUpAfter(t, f, repo, 0)
}

// waitUpAfter waits for the repository's link to be up under a connection
// newer than epoch.
func waitUpAfter(t *testing.T, f *Forwarder, repo string, epoch uint64) Status {
	t.Helper()
	var st Status
	require.Eventually(t, func() bool {
		st = f.Watch("octo", repo)
		return st.Up && st.Epoch > epoch
	}, 5*time.Second, 5*time.Millisecond, "link never came up")
	return st
}

func TestForwardsDeliveriesAndCleansUp(t *testing.T) {
	gh, client := newFakeGitHub(t)
	rec := &recorder{}
	fw := newTestForwarder(t, client, rec, nil)

	assert.Equal(t, Status{}, fw.Watch("octo", "widgets"), "Watch reports the link down while it connects")
	conn := gh.conn(t)
	st := waitUp(t, fw, "widgets")
	assert.Equal(t, Status{Up: true, Epoch: 1}, st)

	gh.mu.Lock()
	require.Len(t, gh.wsRequests, 1)
	assert.Equal(t, testToken, gh.wsRequests[0].authorization, "the token is the whole Authorization value")
	assert.Empty(t, gh.wsRequests[0].origin, "the forwarder rejects an Origin header")
	require.Len(t, gh.patched, 1)
	assert.Equal(t, true, gh.patched[0]["active"])
	assert.Equal(t, []any{"issues", "workflow_run"}, gh.patched[0]["events"])
	gh.mu.Unlock()

	reply := gh.send(t, conn, "issues", "d-1", `{"action":"closed"}`)
	assert.EqualValues(t, 200, reply["Status"])
	assert.Equal(t, []string{`octo/widgets issues d-1 {"action":"closed"}`}, rec.waitFor(t, 1))

	require.NoError(t, fw.Close(context.Background()))
	assert.Equal(t, 0, gh.hookCount(), "closing removes the hook")
	assert.Equal(t, Status{}, fw.Watch("octo", "widgets"), "a closed forwarder starts nothing")
	assert.Equal(t, 1, gh.count("POST /repos/octo/widgets/hooks"))
}

func TestReconnectsUnderANewEpochAndReplacesTheHook(t *testing.T) {
	gh, client := newFakeGitHub(t)
	fw := newTestForwarder(t, client, &recorder{}, nil)

	fw.Watch("octo", "widgets")
	first := gh.conn(t)
	assert.Equal(t, uint64(1), waitUp(t, fw, "widgets").Epoch)

	// Reconnecting fails until the API recovers, so the drop can be seen.
	gh.mu.Lock()
	gh.forceError["POST"] = http.StatusServiceUnavailable
	gh.mu.Unlock()
	require.NoError(t, first.CloseNow())
	require.Eventually(t, func() bool { return !fw.Watch("octo", "widgets").Up }, 5*time.Second, 2*time.Millisecond, "a dropped link is reported down")
	gh.mu.Lock()
	delete(gh.forceError, "POST")
	gh.mu.Unlock()

	gh.conn(t)
	st := waitUpAfter(t, fw, "widgets", 1)
	assert.Equal(t, uint64(2), st.Epoch, "a new connection is a new epoch, so readers know there may be a gap")
	assert.Equal(t, 1, gh.hookCount())
	gh.mu.Lock()
	assert.Len(t, gh.created, 2, "the dropped connection's hook was replaced")
	gh.mu.Unlock()
}

func TestWithoutAdminRightsForwardingIsUnavailableAndNotRetriedQuickly(t *testing.T) {
	gh, client := newFakeGitHub(t)
	gh.forceError["POST"] = http.StatusNotFound
	fw := newTestForwarder(t, client, &recorder{}, func(f *Forwarder) { f.retryMax = time.Hour })

	fw.Watch("octo", "widgets")
	require.Eventually(t, func() bool { return gh.count("POST /repos/octo/widgets/hooks") == 1 }, 5*time.Second, 2*time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, 1, gh.count("POST /repos/octo/widgets/hooks"), "a refusal is not retried until the long backoff ends")
	assert.Equal(t, Status{}, fw.Watch("octo", "widgets"))
	assert.Empty(t, gh.wsRequests, "no socket is opened without a hook")
}

func TestAbandonedHookIsReusedButAnotherProcessesHookIsNot(t *testing.T) {
	tests := []struct {
		name      string
		active    bool
		age       time.Duration
		wantUp    bool
		wantHooks int
	}{
		{name: "an old unconnected hook is reused", age: 10 * time.Minute, wantUp: true, wantHooks: 0},
		{name: "an active hook belongs to another process", active: true, age: 10 * time.Minute, wantHooks: 1},
		{name: "a hook still being set up is left alone", age: time.Second, wantHooks: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh, client := newFakeGitHub(t)
			gh.seed("octo/widgets", tt.active, tt.age)
			fw := newTestForwarder(t, client, &recorder{}, func(f *Forwarder) { f.stale, f.retryMax = 2*time.Minute, time.Hour })

			fw.Watch("octo", "widgets")
			if tt.wantUp {
				gh.conn(t)
				waitUp(t, fw, "widgets")
			} else {
				require.Eventually(t, func() bool { return gh.count("GET /repos/octo/widgets/hooks") == 1 }, 5*time.Second, 2*time.Millisecond)
				assert.False(t, fw.Watch("octo", "widgets").Up)
				assert.Empty(t, gh.wsRequests)
			}
			require.NoError(t, fw.Close(context.Background()))
			assert.Equal(t, tt.wantHooks, gh.hookCount())
		})
	}
}

func TestFailedConnectionDeletesItsHook(t *testing.T) {
	gh, client := newFakeGitHub(t)
	gh.refuseWS = true
	// One attempt only: a retry would create and delete another hook.
	fw := newTestForwarder(t, client, &recorder{}, func(f *Forwarder) { f.retry, f.retryMax = time.Hour, time.Hour })

	fw.Watch("octo", "widgets")
	require.Eventually(t, func() bool { return gh.count("DELETE /repos/octo/widgets/hooks") == 1 }, 5*time.Second, 2*time.Millisecond)
	assert.Equal(t, 0, gh.hookCount(), "a hook that never connected would never be removed by GitHub")
}

func TestAReusedHookIsNotDeletedWhenItsConnectionFails(t *testing.T) {
	gh, client := newFakeGitHub(t)
	id := gh.seed("octo/widgets", false, 10*time.Minute)
	gh.refuseWS = true
	fw := newTestForwarder(t, client, &recorder{}, func(f *Forwarder) { f.stale = 2 * time.Minute })

	fw.Watch("octo", "widgets")
	require.Eventually(t, func() bool { return gh.count("GET /repos/octo/widgets/hooks") >= 2 }, 5*time.Second, 2*time.Millisecond, "reuse is retried")
	require.NoError(t, fw.Close(context.Background()))
	assert.Zero(t, gh.count("DELETE /repos/octo/widgets/hooks"),
		"another process may have picked the same abandoned hook and connected to it")
	gh.mu.Lock()
	assert.Contains(t, gh.hooks, id)
	gh.mu.Unlock()
}

func TestTokenIsOnlySentToTheGitHubForwarder(t *testing.T) {
	gh, client := newFakeGitHub(t)
	fw := newTestForwarder(t, client, &recorder{}, func(f *Forwarder) { f.insecure = false; f.retryMax = time.Hour })

	fw.Watch("octo", "widgets")
	require.Eventually(t, func() bool { return gh.count("DELETE /repos/octo/widgets/hooks") == 1 }, 5*time.Second, 2*time.Millisecond)
	assert.Empty(t, gh.wsRequests, "the fake's address is neither secure nor on the API's domain, so it is never dialed")
}

func TestForwarderAddressMustShareTheAPIDomain(t *testing.T) {
	tests := []struct {
		api, ws string
		wantErr bool
	}{
		{api: "https://api.github.com/", ws: "wss://webhook-forwarder.github.com/forward?hook_id=1"},
		{api: "https://api.octo.ghe.com/", ws: "wss://webhook-forwarder.octo.ghe.com/forward"},
		{api: "https://github.example.com/api/v3/", ws: "wss://github.example.com/forward"},
		{api: "https://api.github.com/", ws: "ws://webhook-forwarder.github.com/forward", wantErr: true},
		{api: "https://api.github.com/", ws: "wss://webhook-forwarder.github.com.evil.example/forward", wantErr: true},
		{api: "https://api.github.com/", ws: "wss://evil.example/forward", wantErr: true},
		{api: "https://api.github.com/", ws: "wss://notgithub.com/forward", wantErr: true},
		{api: "http://127.0.0.1:8080/api/v3/", ws: "wss://127.0.0.1:9090/forward"},
		{api: "https://github.example.com/api/v3/", ws: "wss://forwarder.github.example.com/forward"},
		{api: "https://github.example.com/api/v3/", ws: "wss://intranet.example.com/forward", wantErr: true},
		{api: "https://example.co.uk/api/v3/", ws: "wss://attacker.co.uk/forward", wantErr: true},
		{api: "https://api.example.com/", ws: "wss://evil.example.com/forward", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.api+" "+tt.ws, func(t *testing.T) {
			client, err := gogithub.NewClient(gogithub.WithEnterpriseURLs(tt.api, tt.api))
			require.NoError(t, err)
			l := &link{f: &Forwarder{cfg: Config{Client: client}}}
			err = l.checkAddress(tt.ws)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestIdleRepositoriesAreReleased(t *testing.T) {
	gh, client := newFakeGitHub(t)
	fw := New(t.Context(), Config{
		Client: client, Token: func() string { return testToken },
		Events: []string{"issues"}, IdleTimeout: 80 * time.Millisecond,
	}, nil)
	fw.insecure = true
	t.Cleanup(func() { _ = fw.Close(context.Background()) })

	// The link is watched until it is up, as a polling client would, so the
	// short idle timeout cannot retire it while it connects.
	waitUp(t, fw, "widgets")

	require.Eventually(t, func() bool { return gh.hookCount() == 0 }, 5*time.Second, 5*time.Millisecond, "an unwatched repository's hook is released")
	assert.Equal(t, uint64(2), waitUp(t, fw, "widgets").Epoch,
		"watching again starts a fresh link, whose connection is never taken for the old one")
}

func TestARetiringLinkKeepsItsSlotUntilItsHookIsRemoved(t *testing.T) {
	gh, client := newFakeGitHub(t)
	hold := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(hold) }) })
	fw := New(t.Context(), Config{
		Client: client, Token: func() string { return testToken },
		Events: []string{"issues"}, IdleTimeout: 80 * time.Millisecond, MaxRepos: 1,
	}, nil)
	fw.insecure = true
	t.Cleanup(func() { _ = fw.Close(context.Background()) })
	gh.holdDelete = hold

	waitUp(t, fw, "one")
	fw.mu.Lock()
	retiring := fw.links["octo/one"]
	fw.mu.Unlock()
	require.Eventually(t, func() bool { return gh.count("DELETE /repos/octo/one/hooks") == 1 }, 5*time.Second, 5*time.Millisecond, "the idle link is torn down")

	assert.Equal(t, Status{}, fw.Watch("octo", "two"), "the retiring link still takes its slot")
	assert.Equal(t, Status{}, fw.Watch("octo", "one"), "a retiring link is down")
	fw.mu.Lock()
	assert.Equal(t, map[string]*link{"octo/one": retiring}, fw.links, "and its repository is not started again meanwhile")
	fw.mu.Unlock()

	release.Do(func() { close(hold) })
	waitUp(t, fw, "two")
}

func TestRepositoryCountAndMissingTokenAreRespected(t *testing.T) {
	gh, client := newFakeGitHub(t)
	fw := newTestForwarder(t, client, &recorder{}, nil)
	fw.cfg.MaxRepos = 1

	fw.Watch("octo", "one")
	fw.Watch("octo", "two")
	gh.conn(t)
	waitUp(t, fw, "one")
	assert.Equal(t, 0, gh.count("POST /repos/octo/two/hooks"), "beyond the cap a repository is simply not forwarded")

	noToken := newTestForwarder(t, client, &recorder{}, nil)
	noToken.cfg.Token = func() string { return "" }
	noToken.Watch("octo", "three")
	time.Sleep(30 * time.Millisecond)
	assert.Equal(t, 0, gh.count("POST /repos/octo/three/hooks"), "no token, no hook")
}

func (f *Forwarder) linkCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.links)
}

func TestTheTokenIsNotSentThroughARedirect(t *testing.T) {
	gh, client := newFakeGitHub(t)
	var mu sync.Mutex
	var reached []string
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reached = append(reached, r.Header.Get("Authorization"))
		mu.Unlock()
		http.Error(w, "no", http.StatusBadRequest)
	}))
	t.Cleanup(elsewhere.Close)
	gh.redirectWS = elsewhere.URL + "/elsewhere"
	fw := newTestForwarder(t, client, &recorder{}, nil)

	fw.Watch("octo", "widgets")
	require.Eventually(t, func() bool { return gh.count("DELETE /repos/octo/widgets/hooks") >= 1 }, 5*time.Second, 2*time.Millisecond)
	require.NoError(t, fw.Close(context.Background()))
	mu.Lock()
	defer mu.Unlock()
	assert.Empty(t, reached, "only the checked address may receive the token, so redirects are not followed")
}

func TestAHookWithoutAForwarderAddressIsDeleted(t *testing.T) {
	gh, client := newFakeGitHub(t)
	gh.omitWSURL = true
	fw := newTestForwarder(t, client, &recorder{}, func(f *Forwarder) { f.retryMax = time.Hour })

	fw.Watch("octo", "widgets")
	require.Eventually(t, func() bool { return gh.count("DELETE /repos/octo/widgets/hooks") == 1 }, 5*time.Second, 2*time.Millisecond)
	assert.Equal(t, 0, gh.hookCount(), "a hook that is never connected would hold the repository's only forwarding hook")
	assert.Equal(t, 1, gh.count("POST /repos/octo/widgets/hooks"), "and is not created again soon")
}

func TestWatchDoesNotWaitForAnotherRepositorysToken(t *testing.T) {
	gh, client := newFakeGitHub(t)
	var refreshing atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	fw := newTestForwarder(t, client, &recorder{}, func(f *Forwarder) {
		f.cfg.Token = func() string {
			if refreshing.Load() {
				once.Do(func() { close(entered) })
				<-release
			}
			return testToken
		}
	})
	defer close(release)

	fw.Watch("octo", "one")
	gh.conn(t)
	waitUp(t, fw, "one")

	refreshing.Store(true)
	go fw.Watch("octo", "two")
	<-entered
	watched := make(chan Status, 1)
	go func() { watched <- fw.Watch("octo", "one") }()
	select {
	case st := <-watched:
		assert.True(t, st.Up)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "watching a forwarded repository waited for another repository's token")
	}
}

func TestARefusedRepositoryHoldsNoSlotAndRetriesWithinTheCap(t *testing.T) {
	gh, client := newFakeGitHub(t)
	gh.forceError["POST octo/denied"] = http.StatusForbidden
	fw := newTestForwarder(t, client, &recorder{}, nil)
	fw.cfg.MaxRepos = 1

	fw.Watch("octo", "denied")
	require.Eventually(t, func() bool { return gh.count("POST /repos/octo/denied/hooks") == 1 && fw.linkCount() == 0 },
		5*time.Second, 2*time.Millisecond, "a refused repository holds no link or worker")
	fw.Watch("octo", "widgets")
	gh.conn(t)
	waitUp(t, fw, "widgets")

	gh.mu.Lock()
	delete(gh.forceError, "POST octo/denied")
	gh.mu.Unlock()
	time.Sleep(3 * fw.retryMax)
	assert.Equal(t, Status{}, fw.Watch("octo", "denied"), "once its refusal has expired it waits for a free slot like any other")
	assert.Equal(t, 1, gh.count("POST /repos/octo/denied/hooks"))
	assert.Equal(t, 1, gh.hookCount(), "so the cap on hooks holds")
}

func TestRefusedRepositoriesAreRememberedWithinABound(t *testing.T) {
	gh, client := newFakeGitHub(t)
	gh.forceError["POST"] = http.StatusNotFound
	fw := newTestForwarder(t, client, &recorder{}, func(f *Forwarder) { f.retryMax, f.maxRefused = time.Hour, 2 })

	for _, repo := range []string{"a", "b", "c"} {
		fw.Watch("octo", repo)
		require.Eventually(t, func() bool { return gh.count("POST /repos/octo/"+repo+"/hooks") == 1 && fw.linkCount() == 0 },
			5*time.Second, 2*time.Millisecond)
	}
	fw.mu.Lock()
	assert.Len(t, fw.refused, 2)
	assert.NotContains(t, fw.refused, "octo/a", "the repository due to be retried soonest is forgotten first")
	fw.mu.Unlock()

	fw.Watch("octo", "b")
	fw.Watch("octo", "c")
	fw.Watch("octo", "a")
	require.Eventually(t, func() bool { return gh.count("POST /repos/octo/a/hooks") == 2 }, 5*time.Second, 2*time.Millisecond)
	assert.Equal(t, 1, gh.count("POST /repos/octo/b/hooks"), "a remembered refusal is not retried early")
	assert.Equal(t, 1, gh.count("POST /repos/octo/c/hooks"))
}

func TestBackoffResetsAfterAConnectionThatHeld(t *testing.T) {
	gh, client := newFakeGitHub(t)
	// Every connection here holds long enough to count, so none of the drops
	// adds to the wait; were they failures, the twelfth reconnect would wait
	// 10ms<<11, far beyond the time each step allows.
	fw := newTestForwarder(t, client, &recorder{}, func(f *Forwarder) { f.retryMax, f.stable = time.Hour, time.Nanosecond })

	fw.Watch("octo", "widgets")
	var epoch uint64
	for range 12 {
		conn := gh.conn(t)
		epoch = waitUpAfter(t, fw, "widgets", epoch).Epoch
		require.NoError(t, conn.CloseNow())
	}
}

func TestShutdownDoesNotWaitForASlowToken(t *testing.T) {
	gh, client := newFakeGitHub(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var calls atomic.Int32
	fw := newTestForwarder(t, client, &recorder{}, func(f *Forwarder) {
		f.cfg.Token = func() string {
			// Watch's check is answered; the connection's refresh hangs.
			if calls.Add(1) > 1 {
				<-release
			}
			return testToken
		}
	})

	fw.Watch("octo", "widgets")
	require.Eventually(t, func() bool { return calls.Load() == 2 }, 5*time.Second, 2*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, fw.Close(ctx))
	assert.Zero(t, gh.count("POST /repos/octo/widgets/hooks"), "no hook is created before the token is in hand")
}

// stalledTransport hangs every request until released, as a transport
// refreshing its token may.
type stalledTransport struct{ release chan struct{} }

func (s stalledTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	<-s.release
	return nil, r.Context().Err()
}

func TestAResultThatArrivedWinsOverItsContextEnding(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Were both ready cases chosen between at random, a hundred tries would
	// all but certainly lose one result.
	for range 100 {
		done := make(chan int, 1)
		done <- 1
		v, err := await(ctx, done)
		require.NoError(t, err, "a request that completed is not reported as cancelled")
		require.Equal(t, 1, v)
	}
	_, err := await(ctx, make(chan int))
	assert.ErrorIs(t, err, context.Canceled, "without a result, the context's end is reported")
}

func TestAPICallsKeepToTheirDeadlineWhenTheTransportStalls(t *testing.T) {
	stalled := stalledTransport{release: make(chan struct{})}
	t.Cleanup(func() { close(stalled.release) })
	client, err := gogithub.NewClient(gogithub.WithHTTPClient(&http.Client{Transport: stalled}), gogithub.WithEnterpriseURLs("https://github.example.com/api/v3/", "https://github.example.com/api/v3/"))
	require.NoError(t, err)
	l := &link{f: &Forwarder{cfg: Config{Client: client}}, owner: "octo", repo: "widgets"}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = l.call(ctx, http.MethodDelete, l.hookPath(1), nil, nil)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 2*time.Second, "cleanup keeps to its deadline")
}
