package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
)

func init() {
	registerEventArea(eventArea{
		definitions: []eventDefinition{
			{contract: IssueLifecycleChangedContract, reader: "issue_read", lister: "list_issues", withheldInLockdown: true},
		},
		rest: func(client eventsClientFunc) EventBackends {
			return EventBackends{EventIssueLifecycleChange: {Poller: newRESTIssueLifecyclePoller(client)}}
		},
	})
}

// maxCachedIssueKinds bounds how many issues a poller remembers the kind of.
const maxCachedIssueKinds = 4096

// issueLifecycleState is the position of an issues.lifecycle.changed
// subscription, kept in its cursor. The sources it reads each keep a position of
// their own, so that one poll can serve several of them and report what each
// has: the issue events, the comments, the issues created, and for one issue
// what is remembered of it to find the changes no event reports.
//
// The first three fields are the position of an earlier version of this event,
// which read the issue events of one issue only. A position in that form is
// still accepted; the sources it lacks start from the moment it is first used.
type issueLifecycleState struct {
	// ID is the last issue event consumed.
	ID int64 `json:"i"`
	// Page is the page of the issue's events it was read from.
	Page int `json:"p,omitempty"`
	// ETag is the entity tag of the issue events as last read.
	ETag string `json:"e,omitempty"`

	Comments *commentPosition `json:"c,omitempty"`
	Opened   *openedPosition  `json:"o,omitempty"`
	Issue    *issueSnapshot   `json:"s,omitempty"`
}

// restIssueLifecyclePoller serves issues.lifecycle.changed from the GitHub REST
// API. For one issue it reads the issue's events, comments and representation;
// for a repository it reads the repository's issue events, comments and issues.
//
// Every list is read with a conditional request, so a poll in which nothing
// changed costs no rate limit, and the position says what was last read. The
// issue events and the comments are lists of issues and pull requests alike,
// and pull requests are never reported.
type restIssueLifecyclePoller struct {
	client eventsClientFunc
	kinds  *issueKindCache
}

func newRESTIssueLifecyclePoller(client eventsClientFunc) events.Poller {
	p := &restIssueLifecyclePoller{client: client, kinds: &issueKindCache{kinds: map[string]issueKind{}}}
	return events.TypedPoller[IssueLifecycleChangedArgs](p.poll)
}

func (p *restIssueLifecyclePoller) poll(ctx context.Context, args IssueLifecycleChangedArgs, req events.PollRequest) (events.PollResult, error) {
	client, err := p.client.resolve(ctx)
	if err != nil {
		return events.PollResult{}, err
	}
	run := &issueRun{
		ctx: ctx, client: client, args: args, req: req, kinds: p.kinds,
		owner: strings.ToLower(args.Owner), repo: strings.ToLower(args.Repo),
	}
	if req.MaxAge > 0 {
		run.floor = time.Now().Add(-req.MaxAge)
	}

	var state issueLifecycleState
	if req.State != nil {
		if err := json.Unmarshal(req.State, &state); err != nil || state.ID < 0 {
			return events.PollResult{}, events.InvalidParams("cursor does not match this subscription")
		}
	}
	if args.IssueNumber > 0 {
		return run.pollIssue(state)
	}
	return run.pollRepository(state)
}

// issueRun is one poll.
type issueRun struct {
	ctx    context.Context
	client *gogithub.Client
	args   IssueLifecycleChangedArgs
	req    events.PollRequest
	kinds  *issueKindCache
	// owner and repo are the lower-case names reported in payloads.
	owner, repo string
	floor       time.Time

	// issueID is the database ID of the issue, when watching one, and issue
	// the issue as read by this poll, unless it was unchanged.
	issueID    int64
	issue      *issueWire
	serverTime time.Time
	pollEvery  time.Duration
}

// see records what a response says about time: the clock of GitHub, and how
// often it asks to be polled.
func (r *issueRun) see(serverTime time.Time, pollEvery time.Duration) {
	if !serverTime.IsZero() {
		r.serverTime = serverTime
	}
	r.pollEvery = max(r.pollEvery, pollEvery)
}

// now is the time on GitHub's clock when a response has told it, so that a
// position taken from it does not depend on the local clock.
func (r *issueRun) now() time.Time { return issueServerNow(r.serverTime) }

func (r *issueRun) orNow(t time.Time) time.Time {
	if t.IsZero() {
		return r.now()
	}
	return t
}

// pollIssue serves a subscription to one issue.
func (r *issueRun) pollIssue(state issueLifecycleState) (events.PollResult, error) {
	start := r.req.State == nil
	if state.Issue != nil && state.Issue.Moved {
		return events.PollResult{}, events.NotFound("subscription", "the issue was transferred to another repository")
	}
	etag := ""
	if state.Issue != nil {
		etag = state.Issue.ETag
	}

	obj, resp, err := getIssueRESTObject[issueWire](r.ctx, r.client, issueRESTPath(r.args.Owner, r.args.Repo, "issues", strconv.Itoa(r.args.IssueNumber)), etag)
	if err != nil {
		return events.PollResult{}, issueAPIError("reading issue", "issue", resp, err)
	}
	r.see(obj.ServerTime, obj.PollEvery)
	var issue *issueWire
	if obj.NotModified {
		r.issueID = state.Issue.ID
	} else {
		issue = &obj.Value
		r.issue, r.issueID = issue, issue.ID
		// A pull request shares the number space and the endpoints of an
		// issue. It is reported as missing so that nothing about it crosses
		// this contract.
		if issue.isPullRequest() {
			return events.PollResult{}, events.NotFound("subscription", "issue not found")
		}
	}
	if state.Issue != nil {
		// A transferred issue is gone from its number: the API sends the
		// request on to the issue in its new repository.
		moved := issue != nil && (issue.ID != state.Issue.ID || issue.Number != r.args.IssueNumber)
		if !moved {
			if moved, err = r.sentToAnotherRepository(resp); err != nil {
				return events.PollResult{}, err
			}
		}
		if moved {
			return r.transferredOut(state), nil
		}
	}

	st := state
	var feeds []issueFeed
	for _, read := range []func() (issueFeed, error){
		func() (issueFeed, error) { return r.issueEventsFeed(&st, start) },
		func() (issueFeed, error) { return r.commentsFeed(&st) },
		func() (issueFeed, error) { return r.issueStateFeed(&st, issue, obj.ETag), nil },
		func() (issueFeed, error) { return r.subIssuesFeed(&st, issue) },
		func() (issueFeed, error) { return r.issueFieldsFeed(&st) },
	} {
		feed, err := read()
		if err != nil {
			return events.PollResult{}, err
		}
		feeds = append(feeds, feed)
	}
	return r.finish(&st, feeds), nil
}

// sentToAnotherRepository tells whether the read of the issue was answered from
// another place than its number in the repository, because it was transferred,
// as opposed to the repository having been renamed or moved, which redirects
// the same way. A transferred issue is not told from the one it replaced by
// its ID or number alone, so it is the repository, still answering under its
// own name, that shows the issue left it.
func (r *issueRun) sentToAnotherRepository(resp *gogithub.Response) (bool, error) {
	if !redirectedFrom(resp, issueRESTPath(r.args.Owner, r.args.Repo, "issues", strconv.Itoa(r.args.IssueNumber))) {
		return false, nil
	}
	repoPath := issueRESTPath(r.args.Owner, r.args.Repo)
	_, repoResp, err := getIssueRESTObject[issueIDWire](r.ctx, r.client, repoPath, "")
	if err != nil {
		return false, issueAPIError("reading repository", "repository", repoResp, err)
	}
	return !redirectedFrom(repoResp, repoPath), nil
}

// redirectedFrom reports whether a response was served from a path other than
// the one that was requested, relative to the API's root.
func redirectedFrom(resp *gogithub.Response, path string) bool {
	if resp == nil || resp.Response == nil || resp.Request == nil || resp.Request.URL == nil {
		return false
	}
	return !strings.HasSuffix(strings.ToLower(resp.Request.URL.EscapedPath()), "/"+strings.ToLower(path))
}

// transferredOut reports that the watched issue moved to another repository.
// Nothing more can be read for it: the events and comments now served at its
// number belong to a different issue.
func (r *issueRun) transferredOut(state issueLifecycleState) events.PollResult {
	state.Issue.Moved = true
	data := IssueLifecycleChangedData{
		Owner: r.owner, Repo: r.repo, IssueNumber: r.args.IssueNumber, IssueID: state.Issue.ID, Action: IssueActionTransferredOut,
	}
	eventID := "issue-transferred-out:" + strconv.FormatInt(state.Issue.ID, 10)
	return events.PollResult{
		Events: []events.Occurrence{NewIssueLifecycleChangedOccurrenceWithID(eventID, data, r.now())},
		State:  encodeEventState(state),
	}
}

// pollRepository serves a subscription to every issue of a repository.
func (r *issueRun) pollRepository(state issueLifecycleState) (events.PollResult, error) {
	start := r.req.State == nil
	st := state
	var feeds []issueFeed
	for _, read := range []func() (issueFeed, error){
		func() (issueFeed, error) { return r.repositoryEventsFeed(&st, start) },
		func() (issueFeed, error) { return r.openedFeed(&st) },
		func() (issueFeed, error) { return r.commentsFeed(&st) },
	} {
		feed, err := read()
		if err != nil {
			return events.PollResult{}, err
		}
		feeds = append(feeds, feed)
	}
	return r.finish(&st, feeds), nil
}

// finish merges the feeds by time into one batch, and moves each feed's position
// in the cursor to just past what the batch took from it. A feed the batch did
// not use up keeps its position at the last entry taken, and the poll reports
// that more is available.
func (r *issueRun) finish(st *issueLifecycleState, feeds []issueFeed) events.PollResult {
	result := events.PollResult{}
	heads := make([]int, len(feeds))
	for {
		next := -1
		for i := range feeds {
			// Entries that are not reported cost nothing, so they are
			// always consumed.
			for heads[i] < len(feeds[i].items) && feeds[i].items[heads[i]].occ == nil {
				feeds[i].items[heads[i]].advance(st)
				heads[i]++
			}
			if heads[i] < len(feeds[i].items) && (next < 0 || feeds[i].items[heads[i]].at.Before(feeds[next].items[heads[next]].at)) {
				next = i
			}
		}
		if next < 0 {
			break
		}
		if len(result.Events) == r.req.MaxEvents {
			result.HasMore = true
			break
		}
		item := feeds[next].items[heads[next]]
		heads[next]++
		item.advance(st)
		if !r.floor.IsZero() && item.occ.Timestamp.Before(r.floor) {
			result.Truncated = true
			continue
		}
		result.Events = append(result.Events, *item.occ)
	}
	for i, feed := range feeds {
		result.Truncated = result.Truncated || feed.truncated
		if heads[i] < len(feed.items) {
			result.HasMore = true
			continue
		}
		if feed.done != nil {
			feed.done(st)
		}
		result.HasMore = result.HasMore || feed.more
	}
	// A feed's entries are in the order of its position, which is not always
	// the order of their times: comments are listed by update, and reported at
	// the time they were created.
	slices.SortStableFunc(result.Events, func(a, b events.Occurrence) int { return a.Timestamp.Compare(b.Timestamp) })
	result.State = encodeIssueState(st)
	result.NextPoll = r.pollEvery
	return result
}

// maxIssueStateBytes bounds the position of a subscription so that its cursor,
// which wraps it in an envelope and encodes it in base64, stays within the
// extension's limit of events.MaxCursorLength.
const maxIssueStateBytes = 1400

// encodeIssueState encodes the position, and when it is too large for a
// cursor gives up what is cheapest to lose, in order: the entity tags, which
// only save rate limit; the comments remembered for their second, of which a
// repeat is reported again under the same event ID; and the issue field
// values, which are then read afresh as a baseline.
func encodeIssueState(st *issueLifecycleState) json.RawMessage {
	raw := encodeEventState(st)
	if len(raw) <= maxIssueStateBytes {
		return raw
	}
	st.ETag = ""
	if st.Comments != nil {
		st.Comments.ETag = ""
	}
	if st.Opened != nil {
		st.Opened.ETag = ""
	}
	if snap := st.Issue; snap != nil {
		snap.ETag, snap.SubETag, snap.FieldsETag = "", "", ""
	}
	if raw = encodeEventState(st); len(raw) <= maxIssueStateBytes {
		return raw
	}
	if st.Comments != nil && len(st.Comments.IDs) > 4 {
		st.Comments.keep(4)
	}
	if raw = encodeEventState(st); len(raw) <= maxIssueStateBytes {
		return raw
	}
	if st.Issue != nil {
		st.Issue.Fields, st.Issue.FieldsRead = nil, false
	}
	return encodeEventState(st)
}

// issueKind is what is remembered of an issue or pull request, neither of
// which changes.
type issueKind struct {
	ID          int64
	PullRequest bool
}

type issueKindCache struct {
	mu    sync.Mutex
	kinds map[string]issueKind
}

// issueKind tells whether a number of the repository is an issue, and which.
// An issue the caller cannot read has no ID, as if it did not exist.
func (r *issueRun) issueKind(number int) (issueKind, error) {
	key := r.owner + "/" + r.repo + "#" + strconv.Itoa(number)
	r.kinds.mu.Lock()
	kind, ok := r.kinds.kinds[key]
	r.kinds.mu.Unlock()
	if ok {
		return kind, nil
	}

	obj, resp, err := getIssueRESTObject[issueWire](r.ctx, r.client, issueRESTPath(r.args.Owner, r.args.Repo, "issues", strconv.Itoa(number)), "")
	if err != nil {
		if resp != nil && resp.Response != nil && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone) {
			return issueKind{}, nil
		}
		return issueKind{}, issueAPIError("reading issue", "issue", resp, err)
	}
	kind = issueKind{ID: obj.Value.ID, PullRequest: obj.Value.isPullRequest()}
	r.kinds.mu.Lock()
	if len(r.kinds.kinds) >= maxCachedIssueKinds {
		clear(r.kinds.kinds)
	}
	r.kinds.kinds[key] = kind
	r.kinds.mu.Unlock()
	return kind, nil
}

// issueAPIError is eventsAPIError for the issue endpoints, which answer 410
// where issues are disabled.
func issueAPIError(operation, target string, resp *gogithub.Response, err error) error {
	if resp != nil && resp.Response != nil && resp.StatusCode == http.StatusGone {
		return events.NotFound("subscription", "issues are not available for the "+target)
	}
	return eventsAPIError(operation, target, resp, err)
}

func isIssueRateLimit(err error) bool {
	var rateLimit *gogithub.RateLimitError
	var secondaryLimit *gogithub.AbuseRateLimitError
	return errors.As(err, &rateLimit) || errors.As(err, &secondaryLimit)
}
