package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
)

// Event types for the authenticated user's notifications. The notifications
// API is built for polling: it names a pace to keep (X-Poll-Interval) and
// answers a repeated request with 304 Not Modified while nothing changed, so
// these pollers honour both.
const (
	EventNotificationsInboxUpdated                  = "notifications.inbox.updated"
	EventNotificationsInboxRead                     = "notifications.inbox.read"
	EventNotificationsThreadChanged                 = "notifications.thread.changed"
	EventNotificationsRepositorySubscriptionChanged = "notifications.repository_subscription.changed"
)

// Actions reported by notifications.thread.changed.
const (
	NotificationThreadUpdated      = "updated"
	NotificationThreadRead         = "read"
	NotificationThreadDone         = "done"
	NotificationThreadSubscribed   = "subscribed"
	NotificationThreadIgnored      = "ignored"
	NotificationThreadUnsubscribed = "unsubscribed"
)

var notificationThreadActions = []string{
	NotificationThreadUpdated,
	NotificationThreadRead,
	NotificationThreadDone,
	NotificationThreadSubscribed,
	NotificationThreadIgnored,
	NotificationThreadUnsubscribed,
}

// Actions reported by notifications.repository_subscription.changed.
const (
	RepositorySubscriptionSubscribed   = "subscribed"
	RepositorySubscriptionIgnored      = "ignored"
	RepositorySubscriptionUnsubscribed = "unsubscribed"
)

var repositorySubscriptionActions = []string{
	RepositorySubscriptionSubscribed,
	RepositorySubscriptionIgnored,
	RepositorySubscriptionUnsubscribed,
}

// NotificationsInboxUpdatedArgs are the subscription arguments of
// notifications.inbox.updated. Everything is optional: with none, every
// notification of the authenticated user is reported.
type NotificationsInboxUpdatedArgs struct {
	// Reasons limits the events to notifications raised for these reasons,
	// such as review_requested, mention, assign, ci_activity or team_mention.
	Reasons []string `json:"reasons,omitempty"`
	// Owner and Repo, given together, limit the events to one repository.
	Owner string `json:"owner,omitempty"`
	Repo  string `json:"repo,omitempty"`
	// Participating limits the events to threads the user takes part in or is
	// mentioned in directly.
	Participating bool `json:"participating,omitempty"`
}

// NotificationsInboxUpdatedData is the payload of notifications.inbox.updated.
// It names the thread, why it reached the user and what it is about, and
// deliberately carries no title or comment text: payloads are untrusted input
// to a consumer, and the thread is a read away with get_notification_details.
type NotificationsInboxUpdatedData struct {
	ThreadID      string `json:"thread_id"`
	Reason        string `json:"reason"`
	Owner         string `json:"owner"`
	Repo          string `json:"repo"`
	SubjectType   string `json:"subject_type"`
	SubjectNumber int    `json:"subject_number,omitempty"`
	Unread        bool   `json:"unread"`
}

// NotificationsInboxUpdatedEventID identifies one update of a thread. A thread
// is updated again whenever there is new activity, which moves its timestamp.
func NotificationsInboxUpdatedEventID(threadID string, updatedAt time.Time) string {
	return "notification:" + threadID + ":" + formatUnix(updatedAt)
}

// NewNotificationsInboxUpdatedOccurrence builds the occurrence for an update
// of a notification thread.
func NewNotificationsInboxUpdatedOccurrence(data NotificationsInboxUpdatedData, updatedAt time.Time) events.Occurrence {
	return events.Occurrence{
		EventID:   NotificationsInboxUpdatedEventID(data.ThreadID, updatedAt),
		Name:      EventNotificationsInboxUpdated,
		Timestamp: updatedAt.UTC(),
		Data:      data,
	}
}

// NotificationsInboxReadArgs are the subscription arguments of
// notifications.inbox.read. Owner and Repo, given together, limit the events
// to one repository.
type NotificationsInboxReadArgs struct {
	Owner string `json:"owner,omitempty"`
	Repo  string `json:"repo,omitempty"`
}

// NotificationsInboxReadData is the payload of notifications.inbox.read.
type NotificationsInboxReadData struct {
	ThreadID string `json:"thread_id"`
}

// NotificationsInboxReadEventID identifies one thread leaving the unread set
// within a subscription.
func NotificationsInboxReadEventID(threadID string, batch int64) string {
	return "notification:" + threadID + ":read:" + strconv.FormatInt(batch, 10)
}

// NotificationsThreadChangedArgs are the subscription arguments of
// notifications.thread.changed: the one thread to watch.
type NotificationsThreadChangedArgs struct {
	ThreadID string `json:"thread_id"`
}

// NotificationsThreadChangedData is the payload of
// notifications.thread.changed. Reason is set for updated.
type NotificationsThreadChangedData struct {
	ThreadID string `json:"thread_id"`
	Action   string `json:"action"`
	Reason   string `json:"reason,omitempty"`
}

// NotificationsRepositorySubscriptionChangedArgs are the subscription
// arguments of notifications.repository_subscription.changed.
type NotificationsRepositorySubscriptionChangedArgs struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
}

// NotificationsRepositorySubscriptionChangedData is the payload of
// notifications.repository_subscription.changed.
type NotificationsRepositorySubscriptionChangedData struct {
	Owner  string `json:"owner"`
	Repo   string `json:"repo"`
	Action string `json:"action"`
}

var notificationReasonPattern = regexp.MustCompile(`^[a-z][a-z_]{0,62}$`)

func normalizeNotificationRepository(owner, repo string) error {
	if (owner == "") != (repo == "") {
		return fmt.Errorf("owner and repo must be given together")
	}
	if owner == "" {
		return nil
	}
	return validateEventRepository(owner, repo)
}

var (
	// NotificationsInboxUpdatedContract is the contract of
	// notifications.inbox.updated.
	NotificationsInboxUpdatedContract = events.MustContract(events.Definition{
		Name:        EventNotificationsInboxUpdated,
		Title:       "Notification thread updated",
		Description: "A notification thread of the authenticated user was created or had new activity, such as a review request, a mention, an assignment or CI activity. A thread reports again for each later update. Read state changes are not updates; see notifications.inbox.read.",
		InputSchema: objectSchema(map[string]*jsonschema.Schema{
			"reasons":       acctStringArraySchema("Only report notifications raised for these reasons, such as review_requested, mention, assign, ci_activity, team_mention, author, comment, state_change, subscribed or security_alert"),
			"owner":         withMCPHeader(stringSchema("Repository owner; with repo, only report this repository"), "owner"),
			"repo":          withMCPHeader(stringSchema("Repository name; with owner, only report this repository"), "repo"),
			"participating": acctBooleanSchema("Only report threads the user participates in or is mentioned in directly"),
		}),
		PayloadSchema: objectSchema(map[string]*jsonschema.Schema{
			"thread_id":      stringSchema("ID of the notification thread"),
			"reason":         stringSchema("Why the user received the notification"),
			"owner":          stringSchema("Repository owner"),
			"repo":           stringSchema("Repository name"),
			"subject_type":   stringSchema("What the thread is about, such as Issue, PullRequest, CheckSuite, Discussion, Release or Commit"),
			"subject_number": integerSchema("Issue or pull request number, for those subjects"),
			"unread":         acctBooleanSchema("Whether the thread is unread"),
		}, "thread_id", "reason", "owner", "repo", "subject_type", "unread"),
	}, func(a NotificationsInboxUpdatedArgs) (NotificationsInboxUpdatedArgs, error) {
		if err := normalizeNotificationRepository(a.Owner, a.Repo); err != nil {
			return a, err
		}
		if len(a.Reasons) > 32 {
			return a, fmt.Errorf("at most 32 reasons may be given")
		}
		reasons := make([]string, 0, len(a.Reasons))
		for _, reason := range a.Reasons {
			reason = strings.ToLower(strings.TrimSpace(reason))
			if !notificationReasonPattern.MatchString(reason) {
				return a, fmt.Errorf("%q is not a notification reason", reason)
			}
			reasons = append(reasons, reason)
		}
		slices.Sort(reasons)
		a.Reasons = slices.Compact(reasons)
		if len(a.Reasons) == 0 {
			a.Reasons = nil
		}
		return a, nil
	})

	// NotificationsInboxReadContract is the contract of
	// notifications.inbox.read.
	NotificationsInboxReadContract = events.MustContract(events.Definition{
		Name:        EventNotificationsInboxRead,
		Title:       "Notification thread read",
		Description: "A thread left the unread set of the authenticated user's notifications: it was marked read or done, usually on another device. Only the 100 most recent unread threads are watched; a thread that is not unread is not reported again until it has new activity.",
		InputSchema: objectSchema(map[string]*jsonschema.Schema{
			"owner": withMCPHeader(stringSchema("Repository owner; with repo, only report this repository"), "owner"),
			"repo":  withMCPHeader(stringSchema("Repository name; with owner, only report this repository"), "repo"),
		}),
		PayloadSchema: objectSchema(map[string]*jsonschema.Schema{
			"thread_id": stringSchema("ID of the notification thread"),
		}, "thread_id"),
	}, func(a NotificationsInboxReadArgs) (NotificationsInboxReadArgs, error) {
		return a, normalizeNotificationRepository(a.Owner, a.Repo)
	})

	// NotificationsThreadChangedContract is the contract of
	// notifications.thread.changed.
	NotificationsThreadChangedContract = events.MustContract(events.Definition{
		Name:        EventNotificationsThreadChanged,
		Title:       "Notification thread changed",
		Description: "One notification thread had new activity, was read or marked done, or had its subscription changed (subscribed, ignored or unsubscribed). A thread marked done is reported as done and not watched further.",
		InputSchema: objectSchema(map[string]*jsonschema.Schema{
			"thread_id": acctDigitsSchema("ID of the notification thread to watch"),
		}, "thread_id"),
		PayloadSchema: objectSchema(map[string]*jsonschema.Schema{
			"thread_id": stringSchema("ID of the notification thread"),
			"action":    acctEnumSchema("What happened to the thread", notificationThreadActions),
			"reason":    stringSchema("Why the user received the notification, for updated"),
		}, "thread_id", "action"),
	}, func(a NotificationsThreadChangedArgs) (NotificationsThreadChangedArgs, error) {
		return a, validateThreadID(a.ThreadID)
	})

	// NotificationsRepositorySubscriptionChangedContract is the contract of
	// notifications.repository_subscription.changed.
	NotificationsRepositorySubscriptionChangedContract = events.MustContract(events.Definition{
		Name:        EventNotificationsRepositorySubscriptionChanged,
		Title:       "Repository subscription changed",
		Description: "The authenticated user's notification subscription to a repository changed: watching it, ignoring it, or neither. A repository that does not exist, or that the user cannot see, reads as not subscribed.",
		InputSchema: objectSchema(map[string]*jsonschema.Schema{
			"owner": withMCPHeader(stringSchema("Repository owner"), "owner"),
			"repo":  withMCPHeader(stringSchema("Repository name"), "repo"),
		}, "owner", "repo"),
		PayloadSchema: objectSchema(map[string]*jsonschema.Schema{
			"owner":  stringSchema("Repository owner"),
			"repo":   stringSchema("Repository name"),
			"action": acctEnumSchema("The subscription the user now has", repositorySubscriptionActions),
		}, "owner", "repo", "action"),
	}, func(a NotificationsRepositorySubscriptionChangedArgs) (NotificationsRepositorySubscriptionChangedArgs, error) {
		return a, validateEventRepository(a.Owner, a.Repo)
	})
)

const (
	// notificationPagesPerPoll bounds the pages one poll reads of the
	// notifications that changed since its cursor.
	notificationPagesPerPoll = 5
	// notificationWindow is how many unread threads notifications.inbox.read
	// watches: the first page of the unread list.
	notificationWindow = accountsPerPage
)

func notificationsListPath(owner, repo string) string {
	if owner == "" {
		return "notifications"
	}
	return fmt.Sprintf("repos/%s/%s/notifications", accountsSegments(owner, repo)...)
}

// restNotificationInboxPoller serves notifications.inbox.updated.
//
// Notifications come back in no order a cursor can rely on, so the position is
// a timestamp: the newest update consumed, with the threads consumed within
// that second. Each poll asks for everything updated since then, which for a
// quiet inbox is an unchanged request the API answers with 304.
type restNotificationInboxPoller struct {
	client eventsClientFunc
}

func newRESTNotificationInboxPoller(client eventsClientFunc) events.Poller {
	p := &restNotificationInboxPoller{client: client}
	return events.TypedPoller[NotificationsInboxUpdatedArgs](p.poll)
}

func (p *restNotificationInboxPoller) poll(ctx context.Context, args NotificationsInboxUpdatedArgs, req events.PollRequest) (events.PollResult, error) {
	client, err := p.client.resolve(ctx)
	if err != nil {
		return events.PollResult{}, err
	}
	base := notificationsListPath(args.Owner, args.Repo)
	query := []string{"all", "true"}
	if args.Participating {
		query = append(query, "participating", "true")
	}

	if req.State == nil {
		// Start from GitHub's own clock, the one updated_at is on.
		var probe []*gogithub.Notification
		page, _, err := accountsFetch(ctx, client, accountsPath(base, append(slices.Clone(query), "per_page", "1")...), &probe, "listing notifications", "notifications", false)
		if err != nil {
			return events.PollResult{}, err
		}
		started := page.Date
		if started.IsZero() {
			started = time.Now()
		}
		return events.PollResult{State: encodeEventState(accountFeedState{T: started.Unix()}), NextPoll: page.PollInterval}, nil
	}

	var state accountFeedState
	if err := json.Unmarshal(req.State, &state); err != nil || !state.valid() {
		return events.PollResult{}, events.InvalidParams("cursor does not match these notifications")
	}

	// since is exclusive, so asking from a second earlier includes the second
	// already consumed, which state.IDs then filters. While a backlog is being
	// drained the same since is asked again, so the requests that drain it are
	// the same URL and revalidate with a 304 instead of reading the inbox anew.
	since := state.T - 1
	if state.S > 0 {
		since = state.S
	}
	path := accountsPath(base, append(slices.Clone(query), "since", time.Unix(since, 0).UTC().Format(time.RFC3339))...)
	threads, first, _, more, err := accountsListAll[*gogithub.Notification](ctx, client, path, notificationPagesPerPoll, "listing notifications", "notifications", false)
	if err != nil {
		return events.PollResult{}, err
	}

	fresh := threads[:0]
	for _, thread := range threads {
		if state.fresh(thread.GetID(), thread.GetUpdatedAt().Time) {
			fresh = append(fresh, thread)
		}
	}
	slices.SortFunc(fresh, func(a, b *gogithub.Notification) int {
		return compareAccountFeedItems(a.GetUpdatedAt().Time, a.GetID(), b.GetUpdatedAt().Time, b.GetID())
	})

	var floor time.Time
	if req.MaxAge > 0 {
		floor = time.Now().Add(-req.MaxAge)
	}
	result := events.PollResult{NextPoll: first.PollInterval}
	for _, thread := range fresh {
		at := thread.GetUpdatedAt().Time
		if len(args.Reasons) == 0 || slices.Contains(args.Reasons, thread.GetReason()) {
			switch {
			case !floor.IsZero() && at.Before(floor):
				result.Truncated = true
			case len(result.Events) == req.MaxEvents:
				result.HasMore = true
			default:
				result.Events = append(result.Events, NewNotificationsInboxUpdatedOccurrence(notificationInboxData(thread), at))
			}
			if result.HasMore {
				break
			}
		}
		state.consume(thread.GetID(), at)
	}
	// Pages that were not read hold updates this poll cannot see the order of,
	// so reading on from the newest one it did see could skip them.
	if more {
		result.Truncated = true
	}
	state.S = 0
	if result.HasMore {
		state.S = max(since, 0)
	}
	result.State = encodeEventState(state)
	return result, nil
}

func notificationInboxData(thread *gogithub.Notification) NotificationsInboxUpdatedData {
	return NotificationsInboxUpdatedData{
		ThreadID:      thread.GetID(),
		Reason:        thread.GetReason(),
		Owner:         thread.GetRepository().GetOwner().GetLogin(),
		Repo:          thread.GetRepository().GetName(),
		SubjectType:   thread.GetSubject().GetType(),
		SubjectNumber: notificationSubjectNumber(thread.GetSubject().GetURL()),
		Unread:        thread.GetUnread(),
	}
}

// notificationSubjectNumber returns the issue or pull request number at the
// end of a subject's API URL, or zero for any other subject.
func notificationSubjectNumber(subjectURL string) int {
	parsed, err := url.Parse(subjectURL)
	if err != nil {
		return 0
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 2 || (parts[len(parts)-2] != "issues" && parts[len(parts)-2] != "pulls") {
		return 0
	}
	number, err := strconv.Atoi(parts[len(parts)-1])
	if err != nil || number < 1 {
		return 0
	}
	return number
}

// newNotificationInboxReadSource watches the front of the unread list. A
// thread that leaves it was read or marked done, unless a hundred newer unread
// threads arrived and pushed it out, which is why a window that is full has its
// departures confirmed against the threads themselves.
func newNotificationInboxReadSource() setSource[NotificationsInboxReadArgs] {
	return setSource[NotificationsInboxReadArgs]{
		fetch: func(ctx context.Context, client *gogithub.Client, args NotificationsInboxReadArgs) (setFetched, error) {
			var unread []*gogithub.Notification
			path := accountsPath(notificationsListPath(args.Owner, args.Repo), "per_page", strconv.Itoa(notificationWindow), "page", "1")
			page, _, err := accountsFetch(ctx, client, path, &unread, "listing unread notifications", "notifications", false)
			if err != nil {
				return setFetched{}, err
			}
			entries := make(map[string]setEntry, len(unread))
			for _, thread := range unread {
				entries[thread.GetID()] = setEntry{}
			}
			return setFetched{Entries: entries, Window: page.NextPage != 0, PollHint: page.PollInterval}, nil
		},
		confirmRemoved: func(ctx context.Context, client *gogithub.Client, _ NotificationsInboxReadArgs, keys []string) (map[string]bool, error) {
			gone := make(map[string]bool, len(keys))
			for _, key := range keys {
				var thread gogithub.Notification
				_, found, err := accountsFetch(ctx, client, "notifications/threads/"+url.PathEscape(key), &thread, "reading notification thread", "notification thread", true)
				if err != nil {
					return nil, err
				}
				gone[key] = !found || !thread.GetUnread()
			}
			return gone, nil
		},
		occur: func(_ NotificationsInboxReadArgs, c setChange, b setBatch) (events.Occurrence, bool) {
			if c.Kind != setRemoved {
				return events.Occurrence{}, false
			}
			return events.Occurrence{
				EventID:   NotificationsInboxReadEventID(c.Key, b.Number),
				Name:      EventNotificationsInboxRead,
				Timestamp: b.At.UTC(),
				Data:      NotificationsInboxReadData{ThreadID: c.Key},
			}, true
		},
	}
}

// Keys of the parts of a notification thread that notifications.thread.changed
// tracks.
const (
	threadKeyExists       = "x"
	threadKeyUpdated      = "t"
	threadKeyUnread       = "u"
	threadKeySubscription = "s"
)

// Versions of a thread subscription: absent from the set when the user has
// none.
const (
	subscriptionSubscribed uint32 = 1
	subscriptionIgnored    uint32 = 2
)

// subscriptionBody is the part of a subscription response the pollers read.
type subscriptionBody struct {
	Subscribed bool `json:"subscribed"`
	Ignored    bool `json:"ignored"`
}

func (s subscriptionBody) version() uint32 {
	switch {
	case s.Ignored:
		return subscriptionIgnored
	case s.Subscribed:
		return subscriptionSubscribed
	}
	return 0
}

func newNotificationThreadSource() setSource[NotificationsThreadChangedArgs] {
	return setSource[NotificationsThreadChangedArgs]{
		fetch: func(ctx context.Context, client *gogithub.Client, args NotificationsThreadChangedArgs) (setFetched, error) {
			path := "notifications/threads/" + url.PathEscape(args.ThreadID)
			var thread gogithub.Notification
			page, found, err := accountsFetch(ctx, client, path, &thread, "reading notification thread", "notification thread", true)
			if err != nil {
				return setFetched{}, err
			}
			if !found {
				return setFetched{Missing: true, PollHint: page.PollInterval}, nil
			}
			unread := uint32(0)
			if thread.GetUnread() {
				unread = 1
			}
			entries := map[string]setEntry{
				threadKeyExists:  {Version: 1},
				threadKeyUpdated: {Version: fingerprint24(formatUnix(thread.GetUpdatedAt().Time)), Info: &thread},
				threadKeyUnread:  {Version: unread},
			}
			var sub subscriptionBody
			_, subscribed, err := accountsFetch(ctx, client, path+"/subscription", &sub, "reading thread subscription", "notification thread", true)
			if err != nil {
				return setFetched{}, err
			}
			if subscribed && sub.version() != 0 {
				entries[threadKeySubscription] = setEntry{Version: sub.version()}
			}
			return setFetched{Entries: entries, PollHint: page.PollInterval}, nil
		},
		occur: func(args NotificationsThreadChangedArgs, c setChange, b setBatch) (events.Occurrence, bool) {
			data := NotificationsThreadChangedData{ThreadID: args.ThreadID}
			at := b.At
			eventID := "notification:" + args.ThreadID + ":"
			switch c.Key {
			case threadKeyUpdated:
				if c.Kind == setRemoved {
					return events.Occurrence{}, false
				}
				thread, _ := c.New.Info.(*gogithub.Notification)
				data.Action, data.Reason = NotificationThreadUpdated, thread.GetReason()
				at = thread.GetUpdatedAt().Time
				eventID += formatUnix(at)
			case threadKeyUnread:
				if c.Kind == setRemoved || c.New.Version != 0 {
					return events.Occurrence{}, false
				}
				data.Action = NotificationThreadRead
				eventID += "read:" + strconv.FormatInt(b.Number, 10)
			case threadKeySubscription:
				switch {
				case c.Kind != setRemoved && c.New.Version == subscriptionIgnored:
					data.Action = NotificationThreadIgnored
				case c.Kind != setRemoved:
					data.Action = NotificationThreadSubscribed
				default:
					if gone, ok := b.Change(threadKeyExists); ok && gone.Kind == setRemoved {
						return events.Occurrence{}, false
					}
					data.Action = NotificationThreadUnsubscribed
				}
				eventID += data.Action + ":" + strconv.FormatInt(b.Number, 10)
			case threadKeyExists:
				if c.Kind != setRemoved {
					return events.Occurrence{}, false
				}
				data.Action = NotificationThreadDone
				eventID += "done"
			default:
				return events.Occurrence{}, false
			}
			return events.Occurrence{EventID: eventID, Name: EventNotificationsThreadChanged, Timestamp: at.UTC(), Data: data}, true
		},
	}
}

func newNotificationRepositorySubscriptionSource() setSource[NotificationsRepositorySubscriptionChangedArgs] {
	return setSource[NotificationsRepositorySubscriptionChangedArgs]{
		fetch: func(ctx context.Context, client *gogithub.Client, args NotificationsRepositorySubscriptionChangedArgs) (setFetched, error) {
			var sub subscriptionBody
			path := fmt.Sprintf("repos/%s/%s/subscription", accountsSegments(args.Owner, args.Repo)...)
			page, found, err := accountsFetch(ctx, client, path, &sub, "reading repository subscription", "repository subscription", true)
			if err != nil {
				return setFetched{}, err
			}
			entries := map[string]setEntry{}
			if found && sub.version() != 0 {
				entries[threadKeySubscription] = setEntry{Version: sub.version()}
			}
			return setFetched{Entries: entries, PollHint: page.PollInterval}, nil
		},
		occur: func(args NotificationsRepositorySubscriptionChangedArgs, c setChange, b setBatch) (events.Occurrence, bool) {
			action := RepositorySubscriptionUnsubscribed
			switch {
			case c.Kind != setRemoved && c.New.Version == subscriptionIgnored:
				action = RepositorySubscriptionIgnored
			case c.Kind != setRemoved:
				action = RepositorySubscriptionSubscribed
			}
			return events.Occurrence{
				EventID:   "repo-subscription:" + strings.ToLower(args.Owner+"/"+args.Repo) + ":" + action + ":" + strconv.FormatInt(b.Number, 10),
				Name:      EventNotificationsRepositorySubscriptionChanged,
				Timestamp: b.At.UTC(),
				Data:      NotificationsRepositorySubscriptionChangedData{Owner: args.Owner, Repo: args.Repo, Action: action},
			}, true
		},
	}
}
