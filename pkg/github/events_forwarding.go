package github

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strconv"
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

// ForwardedWebhookEvents are the webhook events the forwarding hook subscribes
// to: those from which the supported event types are derived.
var ForwardedWebhookEvents = []string{"issues", "workflow_run"}

// ForwardedOrgWebhookEvents are the webhook events an organization's
// forwarding hook subscribes to. Projects v2 webhooks exist only for
// organization-owned projects and only on organization hooks: a repository hook
// cannot carry them, and user-owned projects have no webhooks, so those are
// polled.
var ForwardedOrgWebhookEvents = []string{"projects_v2", "projects_v2_item", "projects_v2_status_update"}

// projectsSubject names every project of an owner. Project deliveries identify
// their project by node ID, and only some by number, so any of them is taken to
// concern every project subscription of the organization.
const projectsSubject = "projects"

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

	mu   sync.Mutex
	subs map[string]*forwardedSub
}

// forwardedSub tracks what a poll last read for one subscription.
type forwardedSub struct {
	repo    string // lower-case owner/repo, or owner/ for an organization
	subject string // "issue:<number>", "run:<id>" or "projects"
	// epoch is the link epoch captured before the last read; zero when that
	// read was not under a working link.
	epoch  uint64
	state  json.RawMessage
	dirty  bool
	readAt time.Time
	usedAt time.Time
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
	return &EventForwarding{watcher: watcher, now: time.Now, subs: map[string]*forwardedSub{}}
}

// Close stops forwarding and waits, until ctx is done, for its hooks to be
// removed.
func (ef *EventForwarding) Close(ctx context.Context) error {
	if ef.stop == nil {
		return nil
	}
	return ef.stop(ctx)
}

// forwardedTarget names the repository, or with no repository the organization,
// and the thing within it that a subscription watches.
type forwardedTarget func(sub events.Subscription) (owner, repo, subject string, ok bool)

func projectsTarget(sub events.Subscription) (string, string, string, bool) {
	args, ok := sub.Arguments.(ProjectsV2Args)
	return args.Owner, "", projectsSubject, ok
}

var forwardedTargets = map[string]forwardedTarget{
	EventProjectsV2LifecycleChanged:    projectsTarget,
	EventProjectsV2ItemChanged:         projectsTarget,
	EventProjectsV2StatusUpdateChanged: projectsTarget,
	EventWorkflowRunCompleted: func(sub events.Subscription) (string, string, string, bool) {
		args, ok := sub.Arguments.(WorkflowRunCompletedArgs)
		return args.Owner, args.Repo, "run:" + strconv.FormatInt(args.RunID, 10), ok
	},
	EventIssueLifecycleChange: func(sub events.Subscription) (string, string, string, bool) {
		args, ok := sub.Arguments.(IssueLifecycleChangedArgs)
		return args.Owner, args.Repo, "issue:" + strconv.Itoa(args.IssueNumber), ok
	},
}

// Wrap returns backends whose pollers are gated by forwarding. Events without
// a forwarded target, and backends that cannot poll, are returned unchanged.
func (ef *EventForwarding) Wrap(backends EventBackends) EventBackends {
	wrapped := make(EventBackends, len(backends))
	for name, backend := range backends {
		if target, ok := forwardedTargets[name]; ok && backend.Poller != nil {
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

	if status.Up && sub.epoch == status.Epoch && !sub.dirty && state != nil &&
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

// onDelivery marks the subscriptions a webhook delivery may change.
func (ef *EventForwarding) onDelivery(owner, repo string, d webhookforward.Delivery) {
	subject, ok := deliverySubject(d)
	if !ok {
		return
	}
	repoKey := strings.ToLower(owner + "/" + repo)
	ef.mu.Lock()
	defer ef.mu.Unlock()
	for _, sub := range ef.subs {
		if sub.repo == repoKey && sub.subject == subject {
			sub.dirty = true
		}
	}
}

// deliverySubject names what a delivery may have changed, for the deliveries
// that matter to a supported event: an issue's lifecycle actions, a workflow
// run's completion and any change to an organization's projects. Other
// deliveries are ignored, so they never cause a read.
func deliverySubject(d webhookforward.Delivery) (string, bool) {
	switch d.Event {
	case "issues":
		var payload struct {
			Action string `json:"action"`
			Issue  struct {
				Number int `json:"number"`
			} `json:"issue"`
		}
		if json.Unmarshal(d.Body, &payload) != nil || payload.Issue.Number <= 0 || !slices.Contains(issueLifecycleActions, payload.Action) {
			return "", false
		}
		return "issue:" + strconv.Itoa(payload.Issue.Number), true
	case "workflow_run":
		var payload struct {
			Action      string `json:"action"`
			WorkflowRun struct {
				ID int64 `json:"id"`
			} `json:"workflow_run"`
		}
		if json.Unmarshal(d.Body, &payload) != nil || payload.WorkflowRun.ID <= 0 || payload.Action != "completed" {
			return "", false
		}
		return "run:" + strconv.FormatInt(payload.WorkflowRun.ID, 10), true
	case "projects_v2", "projects_v2_item", "projects_v2_status_update":
		// Every action of these deliveries is one of the changes reported.
		return projectsSubject, true
	}
	return "", false
}
