package github

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/shurcooL/githubv4"
)

func init() {
	registerEventArea(eventArea{
		definitions: discussionEventDefinitions,
		graphQL:     DiscussionEventBackends,
	})
}

const (
	EventDiscussionCreated         = "discussions.discussion.created"
	EventDiscussionEdited          = "discussions.discussion.edited"
	EventDiscussionAnswered        = "discussions.discussion.answered"
	EventDiscussionUnanswered      = "discussions.discussion.unanswered"
	EventDiscussionClosed          = "discussions.discussion.closed"
	EventDiscussionReopened        = "discussions.discussion.reopened"
	EventDiscussionCategoryChanged = "discussions.discussion.category_changed"
	EventDiscussionLabeled         = "discussions.discussion.labeled"
	EventDiscussionUnlabeled       = "discussions.discussion.unlabeled"
	EventDiscussionLocked          = "discussions.discussion.locked"
	EventDiscussionUnlocked        = "discussions.discussion.unlocked"
	EventDiscussionTransferred     = "discussions.discussion.transferred"
	EventDiscussionCommentCreated  = "discussions.comment.created"
	EventDiscussionCommentEdited   = "discussions.comment.edited"
	EventDiscussionCommentDeleted  = "discussions.comment.deleted"
)

type DiscussionEventArgs struct {
	Owner            string `json:"owner"`
	Repo             string `json:"repo"`
	DiscussionNumber int    `json:"discussion_number,omitempty"`
}

type DiscussionEventData struct {
	DiscussionNumber int    `json:"discussion_number"`
	DiscussionID     string `json:"discussion_id"`
	CommentID        string `json:"comment_id,omitempty"`
}

func NewDiscussionOccurrence(name string, data DiscussionEventData, at time.Time) events.Occurrence {
	id := name + ":" + data.DiscussionID
	if data.CommentID != "" {
		id += ":" + data.CommentID
	}
	return events.Occurrence{
		Name: name, Timestamp: at.UTC(), Data: data,
		EventID: id + ":" + strconv.FormatInt(at.Unix(), 10),
	}
}

var discussionEventDefinitions = []eventDefinition{
	discussionDefinition(EventDiscussionCreated, "New discussion in a repository", "list_discussions"),
	discussionDefinition(EventDiscussionEdited, "Discussion last edit changed", "get_discussion"),
	discussionDefinition(EventDiscussionAnswered, "Discussion answer chosen or replaced", "get_discussion"),
	discussionDefinition(EventDiscussionUnanswered, "Discussion answer removed", "get_discussion"),
	discussionDefinition(EventDiscussionClosed, "Discussion closed", "get_discussion"),
	discussionDefinition(EventDiscussionReopened, "Discussion reopened", "get_discussion"),
	discussionDefinition(EventDiscussionCategoryChanged, "Discussion moved to another category", "get_discussion"),
	discussionDefinition(EventDiscussionLabeled, "One or more labels added to a discussion", "get_discussion"),
	discussionDefinition(EventDiscussionUnlabeled, "One or more labels removed from a discussion", "get_discussion"),
	discussionDefinition(EventDiscussionLocked, "Discussion locked", "get_discussion"),
	discussionDefinition(EventDiscussionUnlocked, "Discussion unlocked", "get_discussion"),
	discussionDefinition(EventDiscussionTransferred, "Discussion moved to another repository while still reachable by its original number", "get_discussion"),
	discussionDefinition(EventDiscussionCommentCreated, "Discussion comment or reply created", "get_discussion_comments"),
	discussionDefinition(EventDiscussionCommentEdited, "Discussion comment or reply edited", "get_discussion_comments"),
	discussionDefinition(EventDiscussionCommentDeleted, "Discussion comment with replies marked deleted", "get_discussion_comments"),
}

func discussionDefinition(name, description, reader string) eventDefinition {
	input := objectSchema(map[string]*jsonschema.Schema{
		"owner": withMCPHeader(stringSchema("Repository owner"), "owner"),
		"repo":  withMCPHeader(stringSchema("Repository name"), "repo"),
	}, "owner", "repo")
	if name != EventDiscussionCreated {
		input.Properties["discussion_number"] = integerSchema("Discussion number to watch")
		input.Required = append(input.Required, "discussion_number")
	}
	output := objectSchema(map[string]*jsonschema.Schema{
		"discussion_number": integerSchema("Discussion number in the subscribed repository"),
		"discussion_id":     stringSchema("Discussion node ID"),
	}, "discussion_number", "discussion_id")
	if reader == "get_discussion_comments" {
		output.Properties["comment_id"] = stringSchema("Discussion comment or reply node ID")
		output.Required = append(output.Required, "comment_id")
	}
	contract := events.MustContract(events.Definition{
		Name: name, Title: description, Description: description + ". Polling observes snapshots, not intermediate changes.",
		InputSchema: input, PayloadSchema: output,
	}, func(a DiscussionEventArgs) (DiscussionEventArgs, error) {
		if name != EventDiscussionCreated && (a.DiscussionNumber < 1 || a.DiscussionNumber > 1<<31-1) {
			return a, fmt.Errorf("discussion_number must be a positive GraphQL Int")
		}
		return a, validateEventRepository(a.Owner, a.Repo)
	})
	return eventDefinition{contract: contract, reader: reader}
}

// DiscussionEventBackends uses the same GraphQL client as the discussion tools.
func DiscussionEventBackends(client func(context.Context) (*githubv4.Client, error)) EventBackends {
	backends := EventBackends{}
	for _, def := range discussionEventDefinitions {
		name := def.contract.Definition.Name
		backends[name] = events.Backend{Poller: events.TypedPoller[DiscussionEventArgs](func(ctx context.Context, a DiscussionEventArgs, req events.PollRequest) (events.PollResult, error) {
			c, err := client(ctx)
			if err != nil {
				return events.PollResult{}, fmt.Errorf("creating discussion client: %w", err)
			}
			if c == nil {
				return events.PollResult{}, fmt.Errorf("no discussion client is available")
			}
			started := time.Now().Unix()
			// A webhook can wake a poll while an older read is still in flight.
			snapshot, err := readDiscussionSnapshot(ctx, c, a, def.reader)
			if err != nil {
				return events.PollResult{}, err
			}
			if def.reader == "get_discussion" {
				return snapshot.transition(name, a, req)
			}
			var pos activityPosition
			if err := decodeActivityPosition(req.State, &pos); err != nil {
				return events.PollResult{}, err
			}
			records := snapshot.records(name)
			partial := snapshot.partial && req.State != nil
			if name == EventDiscussionCreated && len(records) > 0 {
				// A page ordered by creation covers the cursor once its oldest
				// record predates the cursor.
				partial = partial && records[len(records)-1].Timestamp.Unix() >= pos.At
			}
			// Omitted top-level comments can still gain replies, so they stay
			// conservative; reply windows are checked against the cursor.
			partial = partial || req.State != nil && snapshot.repliesOmitted(name, pos.At)
			result := pos.consume(records, req)
			if req.State == nil && started > pos.At {
				// Activity outside the first snapshot, such as an earlier edit to
				// a comment that later enters the window, predates the subscription.
				pos.At, pos.Seen = started, nil
			}
			result.State = encodeEventState(pos)
			result.Truncated = result.Truncated || partial
			return result, nil
		})}
	}
	return backends
}

type discussionState struct {
	Sequence   uint64   `json:"q,omitempty"`
	ID         string   `json:"i"`
	Repository string   `json:"r"`
	Edited     int64    `json:"e"`
	Answer     string   `json:"a"`
	Category   string   `json:"c"`
	Closed     bool     `json:"d"`
	Locked     bool     `json:"l"`
	Labels     []uint32 `json:"s,omitempty"`
}

// Keep only the state that defines this transition. In particular an edit
// unrelated to the subscription must not change the ID on a cursor replay.
func (s discussionState) forEvent(name string) discussionState {
	state := discussionState{ID: s.ID, Repository: s.Repository, Sequence: s.Sequence}
	switch name {
	case EventDiscussionEdited:
		state.Edited = s.Edited
	case EventDiscussionAnswered, EventDiscussionUnanswered:
		state.Answer = s.Answer
	case EventDiscussionClosed, EventDiscussionReopened:
		state.Closed = s.Closed
	case EventDiscussionCategoryChanged:
		state.Category = s.Category
	case EventDiscussionLabeled, EventDiscussionUnlabeled:
		state.Labels = slices.Clone(s.Labels)
		slices.Sort(state.Labels)
	case EventDiscussionLocked, EventDiscussionUnlocked:
		state.Locked = s.Locked
	}
	return state
}

type discussionSnapshot struct {
	state                     discussionState
	updated, answered, closed time.Time
	activity                  []discussionActivity
	partial                   bool
	labelsIncomplete          bool
	// replyWindows holds the oldest reply shown for each thread whose earlier
	// replies were omitted.
	replyWindows []time.Time
}

// repliesOmitted reports whether omitted replies may hold activity after the
// cursor second at. A window omits only replies created no later than its
// oldest shown reply, but any of them can since have been edited or deleted.
func (s *discussionSnapshot) repliesOmitted(name string, at int64) bool {
	for _, oldest := range s.replyWindows {
		if name != EventDiscussionCommentCreated || oldest.IsZero() || oldest.Unix() >= at {
			return true
		}
	}
	return false
}

type discussionActivity struct {
	data                     DiscussionEventData
	created, edited, deleted time.Time
}

func (s *discussionSnapshot) records(name string) []events.Occurrence {
	var records []events.Occurrence
	for _, record := range s.activity {
		at := record.created
		switch name {
		case EventDiscussionCommentEdited:
			at = record.edited
		case EventDiscussionCommentDeleted:
			at = record.deleted
		}
		if !at.IsZero() {
			records = append(records, NewDiscussionOccurrence(name, record.data, at))
		}
	}
	return records
}

func (s *discussionSnapshot) transition(name string, args DiscussionEventArgs, req events.PollRequest) (events.PollResult, error) {
	now := s.state.forEvent(name)
	if (name == EventDiscussionLabeled || name == EventDiscussionUnlabeled) && s.labelsIncomplete {
		return events.PollResult{}, events.ResourceExhausted("too many discussion labels", "discussionLabels", 100)
	}
	if req.State == nil {
		return events.PollResult{State: encodeEventState(now)}, nil
	}
	var old discussionState
	if json.Unmarshal(req.State, &old) != nil || old.ID != now.ID || old.Repository == "" {
		return events.PollResult{}, events.InvalidParams("cursor does not match this discussion")
	}
	old = old.forEvent(name)
	now.Sequence = old.Sequence
	var at time.Time
	var changed bool
	switch name {
	case EventDiscussionEdited:
		changed, at = now.Edited > old.Edited, time.Unix(now.Edited, 0)
	case EventDiscussionAnswered:
		changed, at = now.Answer != "" && now.Answer != old.Answer, s.answered
	case EventDiscussionUnanswered:
		changed = old.Answer != "" && now.Answer == ""
	case EventDiscussionClosed:
		changed, at = now.Closed && !old.Closed, s.closed
	case EventDiscussionReopened:
		changed = !now.Closed && old.Closed
	case EventDiscussionCategoryChanged:
		changed = now.Category != old.Category
	case EventDiscussionLabeled:
		changed = slices.ContainsFunc(now.Labels, func(id uint32) bool { return !slices.Contains(old.Labels, id) })
	case EventDiscussionUnlabeled:
		changed = slices.ContainsFunc(old.Labels, func(id uint32) bool { return !slices.Contains(now.Labels, id) })
	case EventDiscussionLocked:
		changed = now.Locked && !old.Locked
	case EventDiscussionUnlocked:
		changed = !now.Locked && old.Locked
	case EventDiscussionTransferred:
		changed = now.Repository != old.Repository
	}
	if !changed {
		return events.PollResult{State: encodeEventState(now)}, nil
	}
	// Each observed transition advances the cursor's sequence. The ID uses the
	// before/after state, so two transitions in one second stay distinct while
	// a replay from the same cursor repeats the ID.
	now.Sequence++
	if at.IsZero() {
		at = s.updated
	}
	result := events.PollResult{State: encodeEventState(now)}
	if req.MaxAge > 0 && at.Before(time.Now().Add(-req.MaxAge)) {
		result.Truncated = true
		return result, nil
	}
	data := DiscussionEventData{DiscussionNumber: args.DiscussionNumber, DiscussionID: now.ID}
	occurrence := NewDiscussionOccurrence(name, data, at)
	key := sha256.Sum256(encodeEventState([2]discussionState{old, now}))
	occurrence.EventID = fmt.Sprintf("%s:%s:%x", name, now.ID, key[:12])
	result.Events = []events.Occurrence{occurrence}
	return result, nil
}
