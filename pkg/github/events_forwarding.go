package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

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
//   - no relevant delivery has arrived since that read;
//   - the client's cursor is the one that read returned, so no other position
//     needs serving;
//   - the last read is no older than forwardedReconcileInterval.
type EventForwarding struct {
	watcher eventWatcher
	stop    func(context.Context) error
	now     func() time.Time
	areas   *forwardingCatalog

	mu   sync.Mutex
	subs map[string]*forwardedSub
}

// forwardedSub tracks what a poll last read for one subscription.
type forwardedSub struct {
	repo    string // lower-case owner/repo, or owner/ for an organization
	subject string // what the subscription watches, as its area's target names it
	// epoch is the link epoch captured before the last read; zero when that
	// read was not under a working link.
	epoch  uint64
	state  json.RawMessage
	dirty  bool
	readAt time.Time
	usedAt time.Time

	retryAt time.Time // earliest refresh of a shared repository feed
}

// NewEventForwarding starts webhook forwarding for the repositories events are
// polled for. It stops, removing its hooks, when ctx is done or Close is
// called.
func NewEventForwarding(ctx context.Context, cfg webhookforward.Config) *EventForwarding {
	ef := newEventForwarding(nil)
	fw := webhookforward.New(ctx, cfg, ef.onDelivery)
	ef.watcher, ef.stop = fw, fw.Close
	return ef
}

func newEventForwarding(watcher eventWatcher) *EventForwarding {
	return &EventForwarding{watcher: watcher, now: time.Now, areas: &registeredForwarding, subs: map[string]*forwardedSub{}}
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

	if ef.covered(sub.Key, strings.ToLower(owner+"/"+repo), subject, req.State, status) {
		return events.PollResult{State: req.State, NextPoll: forwardedPollInterval}, nil
	}

	// The epoch is taken before the read: a change after it is delivered
	// under that epoch, and one before it is seen by the read.
	var epoch uint64
	if status.Up {
		epoch = status.Epoch
	}
	result, err := p.read.Poll(ctx, sub, req)
	ef.read(sub.Key, epoch, result, err)
	if err == nil && epoch != 0 && !result.HasMore {
		result.NextPoll = forwardedPollInterval
	}
	return result, err
}

// covered reports whether forwarding vouches for the subscription, so the poll
// can answer without reading. When it does not, the subscription is marked
// clean ahead of the read it is about to get; a delivery during that read marks
// it dirty again.
func (ef *EventForwarding) covered(key, repo, subject string, state json.RawMessage, status webhookforward.Status) bool {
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

	if status.Up && sub.epoch == status.Epoch && (!sub.dirty || now.Before(sub.retryAt)) && state != nil &&
		bytes.Equal(sub.state, state) && now.Sub(sub.readAt) < forwardedReconcileInterval {
		return true
	}
	sub.dirty = false
	return false
}

// read records the outcome of a read from the API.
func (ef *EventForwarding) read(key string, epoch uint64, result events.PollResult, err error) {
	ef.mu.Lock()
	defer ef.mu.Unlock()
	sub, ok := ef.subs[key]
	if !ok {
		return
	}
	if err != nil {
		sub.epoch, sub.dirty = 0, true
		return
	}
	sub.epoch, sub.state, sub.readAt = epoch, result.State, ef.now()
	// Keep an early hint pending until X-Poll-Interval expires. Reading
	// a cached page now would clear the hint without consulting GitHub.
	sub.retryAt = time.Time{}
	if strings.HasPrefix(sub.subject, "repo:") && !result.HasMore && result.NextPoll > 0 {
		sub.retryAt = sub.readAt.Add(result.NextPoll)
	}
	// A read that stopped short leaves events behind the cursor.
	if result.HasMore {
		sub.dirty = true
	}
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
			sub.dirty = true
		}
	}
}
