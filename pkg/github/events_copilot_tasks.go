package github

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
)

const (
	// copilotTaskPollInterval is the recommended wait while a task is running or
	// queued. A task that is paused or finished is polled at the default rate.
	copilotTaskPollInterval = 15 * time.Second
	// copilotTaskReadTTL is how long one read of a task is shared between
	// subscriptions to it. It is far below the recommended poll interval, so it
	// only merges polls that arrive together, such as several events about the
	// same task.
	copilotTaskReadTTL = 3 * time.Second
	// maxCopilotTaskReads bounds the task reads remembered at once.
	maxCopilotTaskReads = 64
	// maxCopilotTaskPullRequests bounds the pull requests a cursor remembers.
	maxCopilotTaskPullRequests = 64
	// maxCopilotStateLength bounds a state string read back from a cursor.
	maxCopilotStateLength = 32
)

// copilotTaskArtifact is an artifact of a task. Pull requests carry their
// database and node IDs; branches carry refs, which are ignored.
type copilotTaskArtifact struct {
	Provider string `json:"provider"`
	Type     string `json:"type"`
	Data     struct {
		ID       int64  `json:"id"`
		GlobalID string `json:"global_id"`
	} `json:"data"`
}

// copilotTaskSnapshot is one read of a task: what get_copilot_task_status
// returns, plus the artifacts that tool leaves out.
type copilotTaskSnapshot struct {
	copilotTaskStatus
	Artifacts []copilotTaskArtifact `json:"artifacts"`
}

func decodeCopilotTaskSnapshot(taskID string, body []byte) (*copilotTaskSnapshot, error) {
	var snapshot copilotTaskSnapshot
	if err := json.Unmarshal(body, &snapshot); err != nil {
		return nil, fmt.Errorf("decoding Copilot task: %w", err)
	}
	if !strings.EqualFold(snapshot.ID, taskID) {
		return nil, errors.New("task ID does not match the requested task")
	}
	if snapshot.State == "" || snapshot.CreatedAt.IsZero() {
		return nil, errors.New("task has no state or creation time")
	}
	if len(snapshot.Sessions) > copilotTaskStatusSessionLimit {
		return nil, fmt.Errorf("task has more than %d sessions", copilotTaskStatusSessionLimit)
	}
	return &snapshot, nil
}

// updatedAt is when the task last changed, falling back to its creation.
func (s *copilotTaskSnapshot) updatedAt() time.Time {
	if s.UpdatedAt != nil && !s.UpdatedAt.IsZero() {
		return s.UpdatedAt.UTC()
	}
	return s.CreatedAt.UTC()
}

// archived reports whether the task has been archived. Archiving is a separate
// time on the task, not a state.
func (s *copilotTaskSnapshot) archived() bool {
	return s.ArchivedAt != nil && !s.ArchivedAt.IsZero()
}

func (s *copilotTaskSnapshot) session(id string) (copilotTaskSessionStatus, bool) {
	for _, session := range s.Sessions {
		if session.ID == id {
			return session, true
		}
	}
	return copilotTaskSessionStatus{}, false
}

func firstCopilotTime(times ...*time.Time) time.Time {
	for _, t := range times {
		if t != nil && !t.IsZero() {
			return t.UTC()
		}
	}
	return time.Time{}
}

// pullRequests lists the pull request artifacts with a database ID, in the
// order the task reports them.
func (s *copilotTaskSnapshot) pullRequests() []copilotTaskArtifact {
	var out []copilotTaskArtifact
	for _, artifact := range s.Artifacts {
		if artifact.Type == "pull" && artifact.Data.ID > 0 {
			out = append(out, artifact)
		}
	}
	return out
}

// copilotTaskReader reads tasks from the agent tasks API. Every task event
// about the same task shares one read: concurrent and near-simultaneous polls
// are answered from a single request. The API sends no validators, so there is
// nothing for a conditional request to use; the shared read is what keeps
// several interests in one task from each spending a request. A read is shared
// only between polls made with the same client: what a caller may read is
// decided by GitHub for that caller, so one caller's read never answers
// another's.
type copilotTaskReader struct {
	client eventsClientFunc
	http   *conditionalGetter
	ttl    time.Duration
	now    func() time.Time

	mu    sync.Mutex
	reads map[copilotTaskReadKey]*copilotTaskRead
}

// copilotTaskReadKey names a task as read by one client.
type copilotTaskReadKey struct {
	client *gogithub.Client
	taskID string
}

type copilotTaskRead struct {
	done     chan struct{}
	snapshot *copilotTaskSnapshot
	err      error
	at       time.Time
}

func newCopilotTaskReader(client eventsClientFunc, http *conditionalGetter, ttl time.Duration) *copilotTaskReader {
	return &copilotTaskReader{client: client, http: http, ttl: ttl, now: time.Now, reads: map[copilotTaskReadKey]*copilotTaskRead{}}
}

// read returns the task, reusing a read that the same client has in flight or
// finished within copilotTaskReadTTL. Failures are shared with the polls
// waiting on them but never remembered, so the next poll reads again.
func (r *copilotTaskReader) read(ctx context.Context, taskID string) (*copilotTaskSnapshot, error) {
	client, err := r.client.resolve(ctx)
	if err != nil {
		return nil, err
	}
	key := copilotTaskReadKey{client: client, taskID: taskID}
	for attempt := 0; ; attempt++ {
		r.mu.Lock()
		read, ok := r.reads[key]
		if !ok || r.expired(read) {
			read = &copilotTaskRead{done: make(chan struct{})}
			r.evictLocked()
			r.reads[key] = read
			r.mu.Unlock()
			r.fetch(ctx, client, key, read)
			return read.snapshot, read.err
		}
		r.mu.Unlock()

		select {
		case <-read.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		// A read that was cut short by its own caller's cancellation says
		// nothing about this poll, which is still live.
		if read.err != nil && (errors.Is(read.err, context.Canceled) || errors.Is(read.err, context.DeadlineExceeded)) && ctx.Err() == nil && attempt < 2 {
			continue
		}
		return read.snapshot, read.err
	}
}

// expired reports whether a finished read can no longer be shared. A read still
// in flight is never expired.
func (r *copilotTaskReader) expired(read *copilotTaskRead) bool {
	select {
	case <-read.done:
		return read.err != nil || r.now().Sub(read.at) >= r.ttl
	default:
		return false
	}
}

func (r *copilotTaskReader) evictLocked() {
	if len(r.reads) < maxCopilotTaskReads {
		return
	}
	for id, read := range r.reads {
		select {
		case <-read.done:
			if r.expired(read) {
				delete(r.reads, id)
			}
		default:
		}
	}
	for len(r.reads) >= maxCopilotTaskReads {
		for id := range r.reads {
			delete(r.reads, id)
			break
		}
	}
}

func (r *copilotTaskReader) fetch(ctx context.Context, client *gogithub.Client, key copilotTaskReadKey, read *copilotTaskRead) {
	defer func() {
		read.at = r.now()
		close(read.done)
		if read.err != nil {
			r.mu.Lock()
			if r.reads[key] == read {
				delete(r.reads, key)
			}
			r.mu.Unlock()
		}
	}()

	ctx, cancel := context.WithTimeout(ctx, copilotTaskStatusTimeout)
	defer cancel()
	request, err := newAgentAutomationHTTPRequest(ctx, client, agentAutomationRequest{method: http.MethodGet, path: "agents/tasks/" + key.taskID})
	if err != nil {
		read.err = fmt.Errorf("creating Copilot task request: %w", err)
		return
	}
	page, resp, err := r.http.get(client, request, copilotTaskStatusResponseLimit)
	if err != nil {
		read.err = eventsAPIError("reading Copilot task", "Copilot task", resp, err)
		return
	}
	read.snapshot, read.err = decodeCopilotTaskSnapshot(key.taskID, page.Body)
}

// conditionalGetter issues GET requests that revalidate what an earlier
// response said with its ETag, so an unchanged resource answers 304, which
// GitHub does not count against the rate limit. Only responses that carry an
// ETag are remembered, so an endpoint without validators is simply read each
// time. A response is remembered for the client that read it and is only
// revalidated for that client, so callers that share a getter never see each
// other's responses.
type conditionalGetter struct {
	mu      sync.Mutex
	entries map[conditionalKey]conditionalEntry
	order   []conditionalKey
}

// conditionalKey names a resource as read by one client.
type conditionalKey struct {
	client *gogithub.Client
	url    string
}

type conditionalEntry struct {
	etag string
	page conditionalPage
}

// conditionalPage is a response body with the pagination a Link header gave.
type conditionalPage struct {
	Body     []byte
	NextPage int
	LastPage int
	Cursor   string
}

// maxConditionalEntries bounds the responses remembered for revalidation.
const maxConditionalEntries = 128

func newConditionalGetter() *conditionalGetter {
	return &conditionalGetter{entries: map[conditionalKey]conditionalEntry{}}
}

// get sends the request, revalidating when the same client read the same URL
// before, and returns the body, which is limited to limit bytes. On failure the
// response, when there is one, is returned for error translation.
func (g *conditionalGetter) get(client *gogithub.Client, req *http.Request, limit int64) (conditionalPage, *gogithub.Response, error) {
	key := conditionalKey{client: client, url: req.URL.String()}
	g.mu.Lock()
	cached, haveCached := g.entries[key]
	g.mu.Unlock()
	if haveCached {
		req.Header.Set("If-None-Match", cached.etag)
	}

	resp, err := client.BareDo(req)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	// go-github reports a 304 as an error; here it is the point.
	if resp != nil && resp.StatusCode == http.StatusNotModified {
		if haveCached {
			return cached.page, resp, nil
		}
		return conditionalPage{}, resp, errors.New("unexpected 304 Not Modified for an unconditional request")
	}
	if err != nil {
		return conditionalPage{}, resp, err
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return conditionalPage{}, resp, fmt.Errorf("reading response: %w", err)
	}
	if int64(len(body)) > limit {
		return conditionalPage{}, resp, fmt.Errorf("response exceeds %d bytes", limit)
	}
	page := conditionalPage{Body: body, NextPage: resp.NextPage, LastPage: resp.LastPage, Cursor: resp.Cursor}
	if etag := resp.Header.Get("ETag"); etag != "" {
		g.remember(key, conditionalEntry{etag: etag, page: page})
	} else {
		g.forget(key)
	}
	return page, resp, nil
}

func (g *conditionalGetter) remember(key conditionalKey, entry conditionalEntry) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.entries[key]; !ok {
		if len(g.order) >= maxConditionalEntries {
			delete(g.entries, g.order[0])
			g.order = g.order[1:]
		}
		g.order = append(g.order, key)
	}
	g.entries[key] = entry
}

func (g *conditionalGetter) forget(key conditionalKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.entries[key]; ok {
		delete(g.entries, key)
		g.order = slices.DeleteFunc(g.order, func(k conditionalKey) bool { return k == key })
	}
}

// copilotTaskPollers serve the task and session events from one task read.
type copilotTaskPollers struct {
	reader *copilotTaskReader
}

// copilotStateCursor is the position of the task events that follow one state:
// the state last reported or deliberately skipped and, for a task, whether it
// was archived.
type copilotStateCursor struct {
	State    string `json:"s"`
	Archived bool   `json:"a,omitempty"`
}

// copilotSessionsCursor is the position of copilot.session.completed: the
// sessions that were terminal at the last read, by a short digest of their IDs.
type copilotSessionsCursor struct {
	Terminal []string `json:"t"`
}

// copilotPullRequestsCursor is the position of copilot.task.pull_request_opened:
// the pull requests the task had at the last read.
type copilotPullRequestsCursor struct {
	Pulls []int64 `json:"p"`
}

func decodeCopilotCursor[S any](raw json.RawMessage, what string) (S, error) {
	var state S
	if err := json.Unmarshal(raw, &state); err != nil {
		return state, events.InvalidParams("cursor does not match this %s", what)
	}
	return state, nil
}

func (c copilotStateCursor) valid() bool { return len(c.State) <= maxCopilotStateLength }

func copilotIDDigest(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:4])
}

// copilotSessionTime is when a session last changed state as far as the task
// reports it: when it completed, else when it was last updated, else when it
// was created.
func copilotSessionTime(session copilotTaskSessionStatus) time.Time {
	return firstCopilotTime(session.CompletedAt, session.UpdatedAt, &session.CreatedAt)
}

// pollFloor is the oldest occurrence a poll with a maxAge may deliver.
func pollFloor(req events.PollRequest) time.Time {
	if req.MaxAge > 0 {
		return time.Now().Add(-req.MaxAge)
	}
	return time.Time{}
}

func taskPollInterval(state string) time.Duration {
	if state == CopilotStateQueued || state == CopilotStateInProgress {
		return copilotTaskPollInterval
	}
	return 0
}

// copilotTaskChange decides whether a task going from one position to the next
// is an occurrence, and what it reports.
type copilotTaskChange func(taskID string, task *copilotTaskSnapshot, previous copilotStateCursor) (occurrence copilotTaskOccurrence, ok bool)

// copilotTaskOccurrence is what a task event reports for one change.
type copilotTaskOccurrence struct {
	id   string
	at   time.Time
	data any
}

// pollTaskState serves copilot.task.updated and copilot.task.completed, which
// follow the same position and differ in which changes they report.
func (p *copilotTaskPollers) pollTaskState(name string, change copilotTaskChange) events.TypedPoller[CopilotTaskArgs] {
	return func(ctx context.Context, args CopilotTaskArgs, req events.PollRequest) (events.PollResult, error) {
		task, err := p.reader.read(ctx, args.TaskID)
		if err != nil {
			return events.PollResult{}, err
		}
		current := copilotStateCursor{State: task.State, Archived: task.archived()}
		result := events.PollResult{NextPoll: taskPollInterval(task.State), State: encodeEventState(current)}
		if req.State == nil {
			return result, nil
		}
		previous, err := decodeCopilotCursor[copilotStateCursor](req.State, "task")
		if err != nil || !previous.valid() {
			return events.PollResult{}, events.InvalidParams("cursor does not match this task")
		}
		occurrence, ok := change(args.TaskID, task, previous)
		if !ok {
			return result, nil
		}
		if floor := pollFloor(req); !floor.IsZero() && occurrence.at.Before(floor) {
			result.Truncated = true
			return result, nil
		}
		result.Events = []events.Occurrence{newCopilotOccurrence(name, occurrence.id, occurrence.at, occurrence.data)}
		return result, nil
	}
}

// updated reports each change of the task's state. A task archived or restored
// with its state unchanged is reported too, under its own event ID: archiving
// is neither a state nor a completion.
func (p *copilotTaskPollers) updated() events.TypedPoller[CopilotTaskArgs] {
	return p.pollTaskState(EventCopilotTaskUpdated, func(taskID string, task *copilotTaskSnapshot, previous copilotStateCursor) (copilotTaskOccurrence, bool) {
		data := CopilotTaskUpdatedData{TaskID: taskID, State: task.State, Archived: task.archived()}
		at := task.updatedAt()
		switch {
		case task.State != previous.State:
			return copilotTaskOccurrence{id: CopilotTaskEventID(taskID, task.State, at), at: at, data: data}, true
		case task.archived() != previous.Archived:
			if task.archived() {
				at = task.ArchivedAt.UTC()
			}
			return copilotTaskOccurrence{id: CopilotTaskArchiveEventID(taskID, task.State, at, task.archived()), at: at, data: data}, true
		}
		return copilotTaskOccurrence{}, false
	})
}

// completed reports the task reaching a terminal state, whether or not it is
// archived.
func (p *copilotTaskPollers) completed() events.TypedPoller[CopilotTaskArgs] {
	return p.pollTaskState(EventCopilotTaskCompleted, func(taskID string, task *copilotTaskSnapshot, previous copilotStateCursor) (copilotTaskOccurrence, bool) {
		if task.State == previous.State || !isTerminalCopilotState(task.State) {
			return copilotTaskOccurrence{}, false
		}
		at := task.updatedAt()
		return copilotTaskOccurrence{id: CopilotTaskEventID(taskID, task.State, at), at: at, data: CopilotTaskCompletedData{TaskID: taskID, State: task.State}}, true
	})
}

// sessionCompleted serves copilot.session.completed. A session is reported each
// time it becomes terminal, so one that is resumed and finishes again reports
// again, under a new event ID.
func (p *copilotTaskPollers) sessionCompleted() events.TypedPoller[CopilotTaskArgs] {
	return func(ctx context.Context, args CopilotTaskArgs, req events.PollRequest) (events.PollResult, error) {
		task, err := p.reader.read(ctx, args.TaskID)
		if err != nil {
			return events.PollResult{}, err
		}
		result := events.PollResult{NextPoll: taskPollInterval(task.State)}

		var reported map[string]bool
		baseline := req.State == nil
		if !baseline {
			previous, err := decodeCopilotCursor[copilotSessionsCursor](req.State, "task")
			if err != nil || len(previous.Terminal) > copilotTaskStatusSessionLimit {
				return events.PollResult{}, events.InvalidParams("cursor does not match this task")
			}
			reported = make(map[string]bool, len(previous.Terminal))
			for _, digest := range previous.Terminal {
				reported[digest] = true
			}
		}

		floor := pollFloor(req)
		// Oldest first, whatever order the task lists its sessions in, so a
		// small maxEvents never delivers a newer end before an older one.
		sessions := slices.Clone(task.Sessions)
		slices.SortStableFunc(sessions, func(a, b copilotTaskSessionStatus) int {
			return cmp.Or(copilotSessionTime(a).Compare(copilotSessionTime(b)), cmp.Compare(a.ID, b.ID))
		})
		var terminal []string
		for _, session := range sessions {
			if !isTerminalCopilotState(session.State) {
				continue
			}
			digest := copilotIDDigest(session.ID)
			if baseline || reported[digest] {
				terminal = append(terminal, digest)
				continue
			}
			if len(result.Events) >= req.MaxEvents {
				// Left out of the cursor, so the next poll reports it.
				result.HasMore = true
				continue
			}
			terminal = append(terminal, digest)
			at := copilotSessionTime(session)
			if !floor.IsZero() && at.Before(floor) {
				result.Truncated = true
				continue
			}
			result.Events = append(result.Events, newCopilotOccurrence(EventCopilotSessionCompleted,
				CopilotSessionCompletedEventID(args.TaskID, session.ID, session.State, at), at,
				CopilotSessionCompletedData{TaskID: args.TaskID, SessionID: session.ID, State: session.State}))
		}
		result.State = encodeEventState(copilotSessionsCursor{Terminal: terminal})
		if result.HasMore {
			result.NextPoll = 0
		}
		return result, nil
	}
}

// sessionActivity serves copilot.session.activity for one session. The agent
// tasks API reports a session's state, so what is observable is a session
// leaving the queue and a session failing; where one turn of a session ends is
// not visible.
func (p *copilotTaskPollers) sessionActivity() events.TypedPoller[CopilotSessionActivityArgs] {
	return func(ctx context.Context, args CopilotSessionActivityArgs, req events.PollRequest) (events.PollResult, error) {
		task, err := p.reader.read(ctx, args.TaskID)
		if err != nil {
			return events.PollResult{}, err
		}
		session, ok := task.session(args.SessionID)
		if !ok {
			return events.PollResult{}, events.NotFound("subscription", "session not found in the task or not accessible")
		}
		result := events.PollResult{NextPoll: taskPollInterval(session.State), State: encodeEventState(copilotStateCursor{State: session.State})}
		if req.State == nil {
			return result, nil
		}
		previous, err := decodeCopilotCursor[copilotStateCursor](req.State, "session")
		if err != nil || !previous.valid() {
			return events.PollResult{}, events.InvalidParams("cursor does not match this session")
		}

		var activity string
		switch {
		case session.State == CopilotStateFailed && previous.State != CopilotStateFailed:
			activity = CopilotActivityFailed
		case previous.State == CopilotStateQueued && sessionRanSinceQueued(session.State):
			activity = CopilotActivityStarted
		default:
			return result, nil
		}
		at := firstCopilotTime(session.CompletedAt, session.UpdatedAt, &session.CreatedAt)
		if floor := pollFloor(req); !floor.IsZero() && at.Before(floor) {
			result.Truncated = true
			return result, nil
		}
		result.Events = []events.Occurrence{newCopilotOccurrence(EventCopilotSessionActivity,
			CopilotSessionActivityEventID(args.SessionID, activity, at), at,
			CopilotSessionActivityData{SessionID: args.SessionID, Activity: activity})}
		return result, nil
	}
}

// sessionRanSinceQueued reports whether a state, reached from queued, shows the
// session did run. A queued session that was cancelled or timed out is not
// reported as started.
func sessionRanSinceQueued(state string) bool {
	switch state {
	case CopilotStateInProgress, CopilotStateWaitingForUser, CopilotStateIdle, CopilotStateCompleted:
		return true
	}
	return false
}

// pullRequestOpened serves copilot.task.pull_request_opened. Artifacts carry no
// timestamps, so an occurrence is stamped with the task's last update.
func (p *copilotTaskPollers) pullRequestOpened() events.TypedPoller[CopilotTaskArgs] {
	return func(ctx context.Context, args CopilotTaskArgs, req events.PollRequest) (events.PollResult, error) {
		task, err := p.reader.read(ctx, args.TaskID)
		if err != nil {
			return events.PollResult{}, err
		}
		pulls := task.pullRequests()
		if len(pulls) > maxCopilotTaskPullRequests {
			// Forgetting one would report it again on every poll.
			return events.PollResult{}, copilotPullRequestLimitError("task", maxCopilotTaskPullRequests)
		}
		result := events.PollResult{NextPoll: taskPollInterval(task.State)}

		var known []int64
		if req.State != nil {
			previous, err := decodeCopilotCursor[copilotPullRequestsCursor](req.State, "task")
			if err != nil || len(previous.Pulls) > maxCopilotTaskPullRequests {
				return events.PollResult{}, events.InvalidParams("cursor does not match this task")
			}
			known = previous.Pulls
		}

		remembered := make([]int64, 0, len(pulls))
		at := task.updatedAt()
		floor := pollFloor(req)
		for _, pull := range pulls {
			if req.State == nil || slices.Contains(known, pull.Data.ID) {
				remembered = append(remembered, pull.Data.ID)
				continue
			}
			if len(result.Events) >= req.MaxEvents {
				result.HasMore = true
				continue
			}
			remembered = append(remembered, pull.Data.ID)
			if !floor.IsZero() && at.Before(floor) {
				result.Truncated = true
				continue
			}
			result.Events = append(result.Events, newCopilotOccurrence(EventCopilotTaskPullRequestOpened,
				CopilotTaskPullRequestEventID(args.TaskID, pull.Data.ID), at,
				CopilotTaskPullRequestOpenedData{TaskID: args.TaskID, PullRequestID: pull.Data.ID, PullRequestNodeID: pull.Data.GlobalID}))
		}
		result.State = encodeEventState(copilotPullRequestsCursor{Pulls: remembered})
		if result.HasMore {
			result.NextPoll = 0
		}
		return result, nil
	}
}
