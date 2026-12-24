package github

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	ghcontext "github.com/github/github-mcp-server/v2/pkg/context"
	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
)

const (
	// forwardedPollInterval is the poll interval recommended while forwarding
	// covers a subscription. A poll then costs no GitHub API request unless a
	// delivery arrived, so clients can poll often.
	forwardedPollInterval = 5 * time.Second
	// forwardedReconcileInterval bounds how long a covered subscription goes
	// without being read from the REST API, whatever forwarding reports. It
	// limits how long a delivery GitHub never sent can hide an event.
	forwardedReconcileInterval = 5 * time.Minute
	// maxForwardedSubscriptions bounds the subscriptions tracked at once.
	maxForwardedSubscriptions = 256
)

// ForwardedWebhookEvents are the webhook events a repository's forwarding hook
// subscribes to: those that can change a supported event type. Areas add
// theirs with registerEventForwarding; the list is sorted and names each
// webhook event once, however many areas use it.
var ForwardedWebhookEvents []string

// ForwardedOrgWebhookEvents are the webhook events an organization's
// forwarding hook subscribes to, for event types whose webhooks only
// organizations have. Organizations are not forwarded while it is empty.
var ForwardedOrgWebhookEvents []string

// forwardedArea is one area's contribution to webhook forwarding: which
// deliveries can change its events, and how a subscription and a delivery name
// what they concern. An area registers it with registerEventForwarding from an
// init function in its own files. Forwarding only decides when a poll reads
// the API, so an area's contracts and pollers do not depend on it.
type forwardedArea struct {
	// webhooks are the repository webhook events that can change the area's
	// events.
	webhooks []string
	// orgWebhooks are the organization webhook events that can.
	orgWebhooks []string
	// targets names what a subscription to each event watches. An event
	// without a target is always polled.
	targets map[string]forwardedTarget
	// subjects names everything a delivery may have changed, in the terms the
	// area's targets use, and nothing for a delivery the area ignores. Every
	// area sees every delivery, so areas can share a webhook event.
	subjects func(webhookforward.Delivery) []string
}

// forwardingCatalog is what the areas have registered for forwarding.
type forwardingCatalog struct {
	webhooks    []string
	orgWebhooks []string
	targets     map[string]forwardedTarget
	subjects    []func(webhookforward.Delivery) []string
}

var registeredForwarding = forwardingCatalog{targets: map[string]forwardedTarget{}}

func registerEventForwarding(area forwardedArea) {
	registeredForwarding.register(area)
	ForwardedWebhookEvents = slices.Clone(registeredForwarding.webhooks)
	ForwardedOrgWebhookEvents = slices.Clone(registeredForwarding.orgWebhooks)
}

// register adds an area. Two targets for one event are a programming error and
// panic when the package is initialized.
func (c *forwardingCatalog) register(area forwardedArea) {
	for name := range area.targets {
		if _, dup := c.targets[name]; dup {
			panic(fmt.Sprintf("github: event %q has two forwarding targets", name))
		}
	}
	maps.Copy(c.targets, area.targets)
	c.webhooks = mergeWebhookEvents(c.webhooks, area.webhooks)
	c.orgWebhooks = mergeWebhookEvents(c.orgWebhooks, area.orgWebhooks)
	if area.subjects != nil {
		c.subjects = append(c.subjects, area.subjects)
	}
}

func mergeWebhookEvents(list, add []string) []string {
	merged := slices.Concat(list, add)
	slices.Sort(merged)
	return slices.Compact(merged)
}

// deliverySubjects names everything a delivery may have changed, across the
// areas. A delivery no area recognizes names nothing, so it never causes a read.
func (c *forwardingCatalog) deliverySubjects(d webhookforward.Delivery) []string {
	var subjects []string
	for _, area := range c.subjects {
		subjects = append(subjects, area(d)...)
	}
	return subjects
}

// eventWatcher reports the state of a repository's webhook forwarding link.
type eventWatcher interface {
	Watch(owner, repo string) webhookforward.Status
}

// EventForwarding lets webhook forwarding decide when a poll needs to read the
// GitHub API, so quiet subscriptions cost nothing and changes are seen quickly.
//
// A delivery is only a hint that a subscription's source may have changed. It
// is never turned into an occurrence: payloads, and issue event IDs in
// particular, which webhook payloads do not carry, always come from the
// wrapped REST poller. Occurrences, event IDs and cursors are therefore
// identical to polling's, there is nothing to deduplicate between the two
// sources, and a missed or spoofed delivery can only cause a needless read or
// a late one.
//
// A subscription is answered without a read only while all of these hold, and
// is read from the API otherwise:
//
//   - the repository's link is up, and under the same connection (epoch) as at
//     the subscription's last read, so no delivery can have been lost to a
//     reconnect;
//   - what that read saw still stands. When the source's upstream asked for an
//     interval with it (a positive NextPoll that is not Paced, such as
//     GitHub's X-Poll-Interval), that is until the interval passes, deliveries
//     or not: a sooner read could not see more, and the upstream may lag
//     behind the deliveries announcing a change, so it is read again then.
//     Otherwise it is until a relevant delivery arrives after the read began,
//     or forwardedReconcileInterval passes;
//   - that read reached the newest events;
//   - the client's cursor is the one that read returned, so no other position
//     needs serving.
//
// Every poll under a link, read or not, recommends the longer of
// forwardedPollInterval and that upstream interval.
//
// What a read saw is kept per credential, so a poll is only answered from it
// under the credential that made the read, never another caller's or an
// earlier token's.
//
// Reads of one subscription may overlap. Only the outcome of the one that
// began last is kept, so a slow read cannot replace a newer one's position or
// vouch for deliveries it began before.
type EventForwarding struct {
	watcher eventWatcher
	stop    func(context.Context) error
	now     func() time.Time
	areas   *forwardingCatalog
	// credential returns the credential a poll reads the API with.
	credential func(context.Context) string

	mu   sync.Mutex
	subs map[string]*forwardedSub
}

// forwardedSub tracks what a poll last read for one subscription.
type forwardedSub struct {
	repo    string // lower-case owner/repo, or owner/ for an organization
	subject string // what the subscription watches, as its area's target names it
	// epoch is the link epoch captured before the last kept read; zero when
	// that read was not under a working link, or failed.
	epoch uint64
	state json.RawMessage
	// hints counts the deliveries that may have changed the subscription, and
	// readHints how many of them had arrived when the last kept read began.
	hints, readHints uint64
	// began numbers reads as they start, and kept is the number of the read
	// whose outcome is recorded.
	began, kept uint64
	// more reports that the last kept read stopped short of the newest events.
	more bool
	// upstream is the interval the source's upstream asked for with the last
	// kept read, or zero.
	upstream time.Duration
	readAt   time.Time
	usedAt   time.Time
}

// fresh reports whether what the last kept read saw still stands.
func (sub *forwardedSub) fresh(now time.Time) bool {
	age := now.Sub(sub.readAt)
	if sub.upstream > 0 {
		return age < sub.upstream
	}
	return sub.readHints == sub.hints && age < forwardedReconcileInterval
}

// upstreamInterval is the interval a result's upstream asked for, or zero.
func upstreamInterval(result events.PollResult) time.Duration {
	if result.Paced {
		return 0
	}
	return max(result.NextPoll, 0)
}

// forwardedRead identifies a read from the API, so its outcome is only kept
// if no read of the same subscription began after it.
type forwardedRead struct {
	sub   *forwardedSub
	seq   uint64
	hints uint64
}

// NewEventForwarding starts webhook forwarding for the repositories events are
// polled for. It stops, removing its hooks, when ctx is done or Close is
// called.
func NewEventForwarding(ctx context.Context, cfg webhookforward.Config) *EventForwarding {
	ef := newEventForwarding(nil)
	fw := webhookforward.New(ctx, cfg, ef.onDelivery)
	ef.watcher, ef.stop = fw, fw.Close
	if cfg.Token != nil {
		ef.credential = func(ctx context.Context) string {
			if token := requestToken(ctx); token != "" {
				return token
			}
			return cfg.Token()
		}
	}
	return ef
}

func newEventForwarding(watcher eventWatcher) *EventForwarding {
	return &EventForwarding{watcher: watcher, now: time.Now, areas: &registeredForwarding, credential: requestToken, subs: map[string]*forwardedSub{}}
}

// requestToken is the token a request authenticated with, if it carries one.
func requestToken(ctx context.Context) string {
	if info, ok := ghcontext.GetTokenInfo(ctx); ok && info != nil {
		return info.Token
	}
	return ""
}

// trackingKey keeps a subscription's tracking apart per credential. Only a
// digest of the credential is kept.
func (ef *EventForwarding) trackingKey(ctx context.Context, sub events.Subscription) string {
	sum := sha256.Sum256([]byte(ef.credential(ctx) + "\n" + sub.Key))
	return hex.EncodeToString(sum[:16])
}

// Close stops forwarding and waits, until ctx is done, for its hooks to be
// removed.
func (ef *EventForwarding) Close(ctx context.Context) error {
	if ef.stop == nil {
		return nil
	}
	return ef.stop(ctx)
}

// forwardedTarget names the repository, or with an empty repo the
// organization, and the thing within it that a subscription watches. Its
// subject is matched against the subjects deliveries name; it is not ok for a
// subscription forwarding cannot cover, which is then always polled.
type forwardedTarget func(sub events.Subscription) (owner, repo, subject string, ok bool)

// Wrap returns backends whose pollers are gated by forwarding. Events without
// a forwarded target, and backends that cannot poll, are returned unchanged.
func (ef *EventForwarding) Wrap(backends EventBackends) EventBackends {
	wrapped := make(EventBackends, len(backends))
	for name, backend := range backends {
		if target, ok := ef.areas.targets[name]; ok && backend.Poller != nil {
			backend.Poller = &forwardedPoller{ef: ef, read: backend.Poller, target: target}
		}
		wrapped[name] = backend
	}
	return wrapped
}

type forwardedPoller struct {
	ef     *EventForwarding
	read   events.Poller
	target forwardedTarget
}

// Poll implements events.Poller.
func (p *forwardedPoller) Poll(ctx context.Context, sub events.Subscription, req events.PollRequest) (events.PollResult, error) {
	owner, repo, subject, ok := p.target(sub)
	if !ok {
		return p.read.Poll(ctx, sub, req)
	}
	ef := p.ef
	status := ef.watcher.Watch(owner, repo)

	key := ef.trackingKey(ctx, sub)
	next, read, covered := ef.covered(key, strings.ToLower(owner+"/"+repo), subject, req.State, status)
	if covered {
		return events.PollResult{State: req.State, NextPoll: next}, nil
	}

	// The epoch is taken before the read: a change after it is delivered
	// under that epoch, and one before it is seen by the read.
	var epoch uint64
	if status.Up {
		epoch = status.Epoch
	}
	result, err := p.read.Poll(ctx, sub, req)
	ef.read(key, read, epoch, result, err)
	// Under a link polls are cheap, so forwarding sets their pace, but never
	// below an interval the upstream asked for.
	if err == nil && epoch != 0 && !result.HasMore {
		result.NextPoll = max(upstreamInterval(result), forwardedPollInterval)
	}
	return result, err
}

// covered reports whether forwarding vouches for the subscription, so the poll
// can answer without reading, and how soon to poll again. When it does not, it
// returns the read the poll is about to make.
func (ef *EventForwarding) covered(key, repo, subject string, state json.RawMessage, status webhookforward.Status) (time.Duration, forwardedRead, bool) {
	ef.mu.Lock()
	defer ef.mu.Unlock()
	now := ef.now()

	sub, ok := ef.subs[key]
	if !ok {
		if len(ef.subs) >= maxForwardedSubscriptions {
			ef.evictOldest()
		}
		sub = &forwardedSub{repo: repo, subject: subject}
		ef.subs[key] = sub
	}
	sub.usedAt = now

	if status.Up && sub.epoch == status.Epoch && !sub.more && state != nil &&
		bytes.Equal(sub.state, state) && sub.fresh(now) {
		return max(sub.upstream, forwardedPollInterval), forwardedRead{}, true
	}
	sub.began++
	return 0, forwardedRead{sub: sub, seq: sub.began, hints: sub.hints}, false
}

// read records the outcome of a read from the API, unless a read of the same
// subscription began after it.
func (ef *EventForwarding) read(key string, read forwardedRead, epoch uint64, result events.PollResult, err error) {
	ef.mu.Lock()
	defer ef.mu.Unlock()
	sub := read.sub
	if ef.subs[key] != sub || read.seq < sub.kept {
		return
	}
	sub.kept = read.seq
	if err != nil {
		sub.epoch = 0
		return
	}
	sub.epoch, sub.state, sub.readAt = epoch, result.State, ef.now()
	sub.readHints, sub.more, sub.upstream = read.hints, result.HasMore, upstreamInterval(result)
}

func (ef *EventForwarding) evictOldest() {
	var oldest string
	var at time.Time
	for key, sub := range ef.subs {
		if oldest == "" || sub.usedAt.Before(at) {
			oldest, at = key, sub.usedAt
		}
	}
	delete(ef.subs, oldest)
}

// onDelivery marks the subscriptions a webhook delivery may change. An
// organization's deliveries come with an empty repo.
func (ef *EventForwarding) onDelivery(owner, repo string, d webhookforward.Delivery) {
	subjects := ef.areas.deliverySubjects(d)
	if len(subjects) == 0 {
		return
	}
	repoKey := strings.ToLower(owner + "/" + repo)
	ef.mu.Lock()
	defer ef.mu.Unlock()
	for _, sub := range ef.subs {
		if sub.repo == repoKey && slices.Contains(subjects, sub.subject) {
			sub.hints++
		}
	}
}
