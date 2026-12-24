// Package webhookforward receives GitHub webhook deliveries through the
// websocket forwarder that `gh webhook forward` uses, so a process that cannot
// accept inbound connections still hears about repository activity.
//
// It speaks that protocol natively; nothing here runs or depends on the gh
// CLI. The forwarder is a beta GitHub feature without public documentation.
// What this package relies on, as observed:
//
//   - POST repos/{owner}/{repo}/hooks with the name "cli" returns a hook whose
//     ws_url is the forwarder socket. A repository has at most one such hook
//     (HTTP 422 otherwise), and creating it needs repository admin rights and
//     a token that may manage repository webhooks.
//   - The same holds for an organization at orgs/{org}/hooks, which needs
//     organization owner rights and the admin:org_hook scope. A repository
//     hook cannot carry the organization-only events, such as the Projects v2
//     ones: GitHub answers 422 "These events are not allowed for this hook".
//   - The socket is dialed with the bare token as the Authorization value and
//     no Origin header, then the hook is activated with PATCH.
//   - Each delivery arrives as a JSON frame {Header, Body}, answered by a
//     {Status, Header, Body} frame.
//   - GitHub removes the hook when the socket closes, however it closes. A
//     hook that was created but never connected is not removed.
//
// Deliveries are hints that something changed, not a source of truth: the
// socket can be down, and nothing guarantees a delivery for every change. A
// [Status] therefore says whether the link is up and which connection
// ("epoch") it is, so a consumer can tell when its picture may have a gap and
// read the authoritative API again.
package webhookforward

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	gogithub "github.com/google/go-github/v92/github"
)

const (
	// hookName is the hook name that selects the forwarder.
	hookName = "cli"

	// DefaultIdleTimeout is how long a repository is forwarded after the last
	// Watch for it.
	DefaultIdleTimeout = 10 * time.Minute
	// DefaultMaxRepos bounds the repositories forwarded at once, and so the
	// hooks this process holds.
	DefaultMaxRepos = 10

	// maxRefused bounds the repositories remembered as refusing forwarding.
	maxRefused = 1000
	// stableSession is how long a connection must hold for its end to be an
	// ordinary drop rather than another failure to back off from.
	stableSession = time.Minute

	// staleHookAge is how old an unconnected hook must be before it is taken
	// to be abandoned and reused, which leaves a window for a hook another
	// process has just created to be connected.
	staleHookAge = 2 * time.Minute

	maxFrameBytes = 8 << 20
	callTimeout   = 20 * time.Second
	dialTimeout   = 20 * time.Second
	cleanupWait   = 5 * time.Second
	writeTimeout  = 10 * time.Second
	pingEvery     = 30 * time.Second
	pingTimeout   = 15 * time.Second
	retryBase     = 5 * time.Second
	retryMax      = 10 * time.Minute
)

// Delivery is one webhook delivery.
type Delivery struct {
	// ID is the X-GitHub-Delivery GUID.
	ID string
	// Event is the X-GitHub-Event name, such as "issues".
	Event string
	// Body is the JSON payload.
	Body []byte
}

// Handler receives the deliveries of a repository, or of an organization when
// it was watched with no repository. It runs on the socket's read loop, so it
// must return quickly. The owner and repo are as passed to Watch.
type Handler func(owner, repo string, d Delivery)

// Status describes the forwarding link of one repository.
type Status struct {
	// Up reports that deliveries are being received now.
	Up bool
	// Epoch identifies the current connection. It changes on every connect,
	// and a Forwarder never reuses one, even for a repository's later link, so
	// a consumer that last read under another epoch may have missed
	// deliveries. It is zero until the first connection.
	Epoch uint64
}

// Config configures a Forwarder.
type Config struct {
	// Client creates, activates and deletes hooks; its transport carries the
	// credentials and the API host.
	Client *gogithub.Client
	// Token returns the credential for the forwarder socket. It is read at
	// each connection, before the hook is created, and an empty value
	// disables forwarding.
	Token func() string
	// Events are the webhook events a repository hook subscribes to.
	// Repositories are not forwarded when it is empty.
	Events []string
	// OrgEvents are the webhook events an organization hook subscribes to.
	// Organizations are not forwarded when it is empty.
	OrgEvents []string
	// Logger receives connection events. It never sees payloads or tokens.
	Logger *slog.Logger
	// IdleTimeout, when zero, is DefaultIdleTimeout.
	IdleTimeout time.Duration
	// MaxRepos, when zero, is DefaultMaxRepos.
	MaxRepos int
}

// Forwarder keeps a forwarding hook for each watched repository, and removes
// it once the repository is idle or the forwarder is closed.
type Forwarder struct {
	cfg    Config
	handle Handler
	log    *slog.Logger
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// Tuning that tests shorten or relax.
	insecure   bool // accept ws:// and addresses off the API's domain
	retry      time.Duration
	retryMax   time.Duration
	stale      time.Duration
	ping       time.Duration
	stable     time.Duration
	maxRefused int

	// epochs numbers connections across every link.
	epochs atomic.Uint64

	mu sync.Mutex
	// links holds every link until its teardown has finished, so a retiring
	// link still takes its slot and its repository is not started again
	// while its hook is being removed.
	links map[string]*link
	// refused holds, for repositories that refused forwarding, when it may
	// be tried again. They hold no link, so they take no slot or worker.
	refused map[string]time.Time
	closed  bool
}

// New returns a Forwarder that stops when ctx is done. Nothing is created on
// GitHub until the first Watch.
func New(ctx context.Context, cfg Config, handle Handler) *Forwarder {
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = DefaultIdleTimeout
	}
	if cfg.MaxRepos <= 0 {
		cfg.MaxRepos = DefaultMaxRepos
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	ctx, cancel := context.WithCancel(ctx)
	return &Forwarder{
		cfg: cfg, handle: handle, log: logger, ctx: ctx, cancel: cancel,
		retry: retryBase, retryMax: retryMax, stale: staleHookAge, ping: pingEvery,
		stable: stableSession, maxRefused: maxRefused,
		links: map[string]*link{}, refused: map[string]time.Time{},
	}
}

// Watch asks for the repository to be forwarded, which needs Config.Events,
// and reports the link's status. With an empty repo it asks for the
// organization to be forwarded instead, which needs Config.OrgEvents. It never blocks on the network: the
// first call starts connecting in the background and reports a link that is
// not up. Calling it again keeps the repository from going idle.
func (f *Forwarder) Watch(owner, repo string) Status {
	if (repo == "" && len(f.cfg.OrgEvents) == 0) || (repo != "" && len(f.cfg.Events) == 0) {
		return Status{}
	}
	key := strings.ToLower(owner + "/" + repo)

	f.mu.Lock()
	st, settled := f.settled(key)
	f.mu.Unlock()
	if settled {
		return st
	}
	// The token provider may block while it refreshes a token, so it is
	// asked without holding the lock that every poll's Watch takes.
	if f.cfg.Token == nil || f.cfg.Token() == "" {
		return Status{}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if st, settled := f.settled(key); settled {
		return st
	}
	// The new link connects in the background and may come up before this
	// returns; it is reported down until the next call regardless.
	f.start(key, owner, repo)
	return Status{}
}

// settled reports the repository's status when Watch is not to start a link
// for it: the forwarder is closed, the repository has a link already, it
// refused forwarding recently, or every slot is taken. f.mu must be held.
func (f *Forwarder) settled(key string) (Status, bool) {
	if f.closed {
		return Status{}, true
	}
	if l := f.links[key]; l != nil {
		return l.touch(), true
	}
	if until, ok := f.refused[key]; ok {
		if time.Now().Before(until) {
			return Status{}, true
		}
		delete(f.refused, key)
	}
	return Status{}, len(f.links) >= f.cfg.MaxRepos
}

// refuse retires a link whose repository cannot be forwarded, remembering
// not to try it again until retryMax has passed. The memory is bounded: when
// it is full, the repository due to be retried soonest is forgotten first.
func (f *Forwarder) refuse(l *link) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.links[l.key] == l {
		delete(f.links, l.key)
	}
	now := time.Now()
	for key, until := range f.refused {
		if !now.Before(until) {
			delete(f.refused, key)
		}
	}
	if len(f.refused) >= f.maxRefused {
		soonest := ""
		for key, until := range f.refused {
			if soonest == "" || until.Before(f.refused[soonest]) {
				soonest = key
			}
		}
		delete(f.refused, soonest)
	}
	f.refused[l.key] = now.Add(f.retryMax)
}

func (f *Forwarder) start(key, owner, repo string) {
	ctx, cancel := context.WithCancel(f.ctx)
	l := &link{f: f, key: key, owner: owner, repo: repo, cancel: cancel, lastUse: time.Now()}
	f.links[key] = l
	f.wg.Add(1)
	go l.run(ctx)
}

// Close stops forwarding, closing every socket and deleting every hook that
// was created, and waits for that until ctx is done.
func (f *Forwarder) Close(ctx context.Context) error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	f.cancel()

	done := make(chan struct{})
	go func() { f.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("waiting for webhook forwarding to stop: %w", ctx.Err())
	}
}

func (f *Forwarder) forget(l *link) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.links[l.key] == l {
		delete(f.links, l.key)
	}
}

// expireIfIdle retires the link when it has not been watched for IdleTimeout.
// It stays in f.links, reported down, until run has torn it down.
func (f *Forwarder) expireIfIdle(l *link) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !l.retireIfIdle(f.cfg.IdleTimeout) {
		return false
	}
	l.cancel()
	return true
}

// link forwards one repository.
type link struct {
	f      *Forwarder
	key    string
	owner  string
	repo   string
	cancel context.CancelFunc

	mu       sync.Mutex
	up       bool
	retiring bool
	epoch    uint64
	lastUse  time.Time
}

func (l *link) touch() Status {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.retiring {
		return Status{}
	}
	l.lastUse = time.Now()
	return Status{Up: l.up, Epoch: l.epoch}
}

// retireIfIdle marks the link retiring, and so down, when it has not been
// watched for idle.
func (l *link) retireIfIdle(idle time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if time.Since(l.lastUse) < idle {
		return false
	}
	l.retiring, l.up = true, false
	return true
}

func (l *link) set(up bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.retiring {
		return
	}
	l.up = up
	if up {
		l.epoch = l.f.epochs.Add(1)
	}
}

// run connects, reconnecting with backoff, until the link is retired.
func (l *link) run(ctx context.Context) {
	defer l.f.wg.Done()
	defer l.f.forget(l)
	defer l.cancel()

	go l.retireWhenIdle(ctx)

	failures := 0
	for ctx.Err() == nil {
		held, err := l.session(ctx)
		l.set(false)
		if ctx.Err() != nil {
			return
		}
		var unavailable *unavailableError
		if errors.As(err, &unavailable) && unavailable.permanent {
			l.f.refuse(l)
			l.f.log.Info("webhook forwarding unavailable; polling continues", "repo", l.name(), "reason", err.Error(), "retryIn", l.f.retryMax.String())
			return
		}
		// A connection that held has dropped as connections do; only one that
		// failed or dropped at once is a reason to wait longer each time.
		if held >= l.f.stable {
			failures = 0
		}
		wait := min(l.f.retry<<min(failures, 10), l.f.retryMax)
		failures++
		l.f.log.Info("webhook forwarding unavailable; polling continues", "repo", l.name(), "reason", err.Error(), "retryIn", wait.String())
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (l *link) retireWhenIdle(ctx context.Context) {
	tick := max(l.f.cfg.IdleTimeout/4, time.Millisecond)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(tick):
			if l.f.expireIfIdle(l) {
				return
			}
		}
	}
}

// unavailableError reports why a repository cannot be forwarded now.
type unavailableError struct {
	reason string
	// permanent marks causes that waiting will not cure, such as missing
	// admin rights.
	permanent bool
}

func (e *unavailableError) Error() string { return e.reason }

// session holds one connection: it acquires a hook, connects, activates it and
// reads until the socket or ctx ends, then removes the hook. It reports how
// long the connection was up.
func (l *link) session(ctx context.Context) (time.Duration, error) {
	token, err := l.token(ctx)
	if err != nil {
		return 0, err
	}
	h, owned, err := l.acquireHook(ctx)
	if err != nil {
		return 0, err
	}
	// A reused hook is removed only once this socket has connected to it, as
	// GitHub removes it when that socket closes anyway. Before that, another
	// process that picked the same abandoned hook may be using it.
	defer func() {
		if owned {
			l.deleteHook(ctx, h.ID)
		}
	}()

	conn, err := l.dial(ctx, h.WSURL, token)
	if err != nil {
		return 0, err
	}
	owned = true
	defer func() { _ = conn.CloseNow() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close(websocket.StatusNormalClosure, "forwarding stopped") })
	defer stop()

	if err := l.activate(ctx, h.ID); err != nil {
		return 0, err
	}
	l.set(true)
	up := time.Now()
	l.f.log.Info("webhook forwarding connected", "repo", l.name())

	pingCtx, stopPing := context.WithCancel(ctx)
	defer stopPing()
	go l.keepAlive(pingCtx, conn)

	for {
		_, raw, err := conn.Read(context.Background())
		if err != nil {
			if ctx.Err() != nil {
				return time.Since(up), nil
			}
			return time.Since(up), fmt.Errorf("forwarder connection lost: %w", err)
		}
		l.deliver(ctx, conn, raw)
	}
}

// keepAlive closes a connection that stops answering pings, so a silently
// dead link is noticed instead of being trusted.
func (l *link) keepAlive(ctx context.Context, conn *websocket.Conn) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(l.f.ping):
		}
		pctx, cancel := context.WithTimeout(ctx, pingTimeout)
		err := conn.Ping(pctx)
		cancel()
		if err != nil && ctx.Err() == nil {
			_ = conn.CloseNow()
			return
		}
	}
}

// frame is a delivery as the forwarder sends it.
type frame struct {
	Header http.Header
	Body   []byte
}

// reply acknowledges a delivery the way `gh webhook forward` does.
type reply struct {
	Status int
	Header http.Header
	Body   []byte
}

func (l *link) deliver(ctx context.Context, conn *websocket.Conn, raw []byte) {
	var fr frame
	if err := json.Unmarshal(raw, &fr); err != nil {
		l.f.log.Warn("ignoring malformed webhook frame", "repo", l.name())
		return
	}
	ack, _ := json.Marshal(reply{Status: http.StatusOK, Header: http.Header{}, Body: []byte("OK")})
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	_ = conn.Write(wctx, websocket.MessageText, ack)
	cancel()
	if l.f.handle != nil {
		l.f.handle(l.owner, l.repo, Delivery{ID: fr.Header.Get("X-GitHub-Delivery"), Event: fr.Header.Get("X-GitHub-Event"), Body: fr.Body})
	}
}

// hook is the part of a repository webhook this package reads.
type hook struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Active    bool      `json:"active"`
	WSURL     string    `json:"ws_url"`
	CreatedAt time.Time `json:"created_at"`
}

// name identifies what the link forwards in logs: owner/repo, or the
// organization's login.
func (l *link) name() string {
	if l.repo == "" {
		return l.owner
	}
	return l.owner + "/" + l.repo
}

// events are the webhook events the link's hook subscribes to.
func (l *link) events() []string {
	if l.repo == "" {
		return l.f.cfg.OrgEvents
	}
	return l.f.cfg.Events
}

func (l *link) hooksPath() string {
	if l.repo == "" {
		return fmt.Sprintf("orgs/%s/hooks", url.PathEscape(l.owner))
	}
	return fmt.Sprintf("repos/%s/%s/hooks", url.PathEscape(l.owner), url.PathEscape(l.repo))
}

func (l *link) hookPath(id int64) string {
	return fmt.Sprintf("%s/%d", l.hooksPath(), id)
}

// call makes an API request. It returns once ctx is done even if the
// client's transport has not, as one waiting on a token refresh may not, so
// that cleanup keeps to its deadline.
func (l *link) call(ctx context.Context, method, path string, body, out any) (*gogithub.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := l.f.cfg.Client.NewRequest(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	type outcome struct {
		resp *gogithub.Response
		body json.RawMessage
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		var raw json.RawMessage
		resp, err := l.f.cfg.Client.Do(req, &raw)
		done <- outcome{resp, raw, err}
	}()
	o, err := await(ctx, done)
	if err != nil {
		return nil, err
	}
	if o.err == nil && out != nil && len(o.body) > 0 {
		if err := json.Unmarshal(o.body, out); err != nil {
			return o.resp, fmt.Errorf("decoding the response: %w", err)
		}
	}
	return o.resp, o.err
}

// token reads the socket credential, giving up when ctx is done. It is read
// before a hook is created, so a slow refresh cannot leave a hook waiting.
func (l *link) token(ctx context.Context) (string, error) {
	got := make(chan string, 1)
	go func() { got <- l.f.cfg.Token() }()
	token, err := await(ctx, got)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", &unavailableError{reason: "no token is available", permanent: true}
	}
	return token, nil
}

// await returns what done delivers, or ctx's error if ctx ends first. A value
// already delivered when ctx ends still wins: what produced it has happened,
// and a hook a request created must not be lost track of.
func await[T any](ctx context.Context, done <-chan T) (T, error) {
	select {
	case v := <-done:
		return v, nil
	case <-ctx.Done():
		select {
		case v := <-done:
			return v, nil
		default:
			var zero T
			return zero, ctx.Err()
		}
	}
}

// acquireHook creates the repository's forwarding hook, or reuses an
// abandoned one when it already has one, and reports whether it created it.
func (l *link) acquireHook(ctx context.Context) (hook, bool, error) {
	var h hook
	resp, err := l.call(ctx, http.MethodPost, l.hooksPath(), map[string]any{
		"name":   hookName,
		"events": l.events(),
		"active": false,
		"config": map[string]string{"content_type": "json", "insecure_ssl": "0"},
	}, &h)
	if err == nil {
		if h.ID == 0 || h.WSURL == "" {
			// A hook that is never connected is never removed by GitHub,
			// and would hold the repository's only forwarding hook.
			if h.ID != 0 {
				l.deleteHook(ctx, h.ID)
			}
			return hook{}, false, &unavailableError{reason: "GitHub returned a hook without a forwarder address", permanent: true}
		}
		return h, true, nil
	}
	if resp == nil || resp.StatusCode != http.StatusUnprocessableEntity {
		return hook{}, false, classify("creating the forwarding hook", resp, err)
	}
	h, err = l.reuseAbandonedHook(ctx)
	return h, false, err
}

// reuseAbandonedHook looks for a forwarding hook that was created but never
// connected, which GitHub does not remove. A hook that is active, or too
// recent to be abandoned, belongs to another process and is left alone.
func (l *link) reuseAbandonedHook(ctx context.Context) (hook, error) {
	var hooks []hook
	if resp, err := l.call(ctx, http.MethodGet, l.hooksPath()+"?per_page=100", nil, &hooks); err != nil {
		return hook{}, classify("listing hooks", resp, err)
	}
	for _, h := range hooks {
		if h.Name == hookName && !h.Active && h.WSURL != "" && time.Since(h.CreatedAt) >= l.f.stale {
			return h, nil
		}
	}
	return hook{}, &unavailableError{reason: "another process holds this repository's forwarding hook", permanent: true}
}

func (l *link) activate(ctx context.Context, id int64) error {
	resp, err := l.call(ctx, http.MethodPatch, l.hookPath(id), map[string]any{"events": l.events(), "active": true}, nil)
	if err != nil {
		return classify("activating the forwarding hook", resp, err)
	}
	return nil
}

// deleteHook removes the hook after the socket closes. GitHub normally has
// already done so, which is fine; this covers a failure before or after the
// connection, and runs even when ctx is done.
func (l *link) deleteHook(ctx context.Context, id int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupWait)
	defer cancel()
	resp, err := l.call(ctx, http.MethodDelete, l.hookPath(id), nil, nil)
	if err != nil && (resp == nil || resp.StatusCode != http.StatusNotFound) {
		l.f.log.Warn("could not delete the forwarding hook", "repo", l.name(), "hook", id, "error", err.Error())
	}
}

func (l *link) dial(ctx context.Context, wsURL, token string) (*websocket.Conn, error) {
	if err := l.checkAddress(wsURL); err != nil {
		return nil, &unavailableError{reason: err.Error(), permanent: true}
	}
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	// The forwarder rejects requests that carry an Origin header, which
	// browsers always send and this client does not. Redirects are refused:
	// only the checked address may receive the token.
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {token}},
		HTTPClient: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("the forwarder redirected the connection")
		}},
	})
	// The library may hand back a response without a body.
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		if resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			return nil, &unavailableError{reason: fmt.Sprintf("the forwarder refused the token (HTTP %d)", resp.StatusCode), permanent: true}
		}
		return nil, fmt.Errorf("connecting to the forwarder: %w", err)
	}
	conn.SetReadLimit(maxFrameBytes)
	return conn, nil
}

// checkAddress keeps the token from being sent anywhere but a GitHub-operated
// forwarder: the address must be secure and sit on the REST API's host or
// under it. For GitHub's own domains, whose API host is api.<domain>, the
// domain itself is the boundary.
func (l *link) checkAddress(wsURL string) error {
	if l.f.insecure {
		return nil
	}
	u, err := url.Parse(wsURL)
	if err != nil || u.Scheme != "wss" {
		return errors.New("the forwarder address is not a secure websocket address")
	}
	apiURL, err := url.Parse(l.f.cfg.Client.BaseURL())
	if err != nil {
		return errors.New("the API address is not valid")
	}
	api := strings.ToLower(apiURL.Hostname())
	parent := api
	if api == "api.github.com" || (strings.HasPrefix(api, "api.") && strings.HasSuffix(api, ".ghe.com")) {
		parent = strings.TrimPrefix(api, "api.")
	}
	host := strings.ToLower(u.Hostname())
	if host != parent && !strings.HasSuffix(host, "."+parent) {
		return errors.New("the forwarder address is not on the GitHub host")
	}
	return nil
}

// classify turns an API failure into an unavailableError, marking permanent
// the ones that retrying cannot fix.
func classify(operation string, resp *gogithub.Response, err error) error {
	status := 0
	if resp != nil && resp.Response != nil {
		status = resp.StatusCode
	}
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return &unavailableError{reason: fmt.Sprintf("%s was refused (HTTP %d); admin rights and webhook access are required, and for an organization the admin:org_hook scope", operation, status), permanent: true}
	case 0:
		return &unavailableError{reason: fmt.Sprintf("%s failed: %v", operation, err)}
	}
	return &unavailableError{reason: fmt.Sprintf("%s failed (HTTP %d)", operation, status)}
}
