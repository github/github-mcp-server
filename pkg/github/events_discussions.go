package github

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/shurcooL/githubv4"
)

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
	discussionDefinition(EventDiscussionTransferred, "Discussion node moved to another accessible repository", "get_discussion"),
	discussionDefinition(EventDiscussionCommentCreated, "Discussion comment or reply created", "get_discussion_comments"),
	discussionDefinition(EventDiscussionCommentEdited, "Discussion comment or reply edited", "get_discussion_comments"),
	discussionDefinition(EventDiscussionCommentDeleted, "Discussion comment with replies marked deleted", "get_discussion_comments"),
}

func discussionDefinition(name, description, reader string) eventDefinition {
	input := objectSchema(map[string]*jsonschema.Schema{
		"owner": stringSchema("Repository owner"),
		"repo":  stringSchema("Repository name"),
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
	var reads sync.Map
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
			if name == EventDiscussionTransferred && req.State != nil {
				return pollDiscussionTransfer(ctx, c, a, req)
			}
			// Concurrent interests share only the in-flight read, never a cached
			// snapshot across callers or a later poll following a webhook.
			key := struct {
				Client *githubv4.Client
				Args   DiscussionEventArgs
				Reader string
			}{c, a, def.reader}
			read, _ := reads.LoadOrStore(key, sync.OnceValues(func() (*discussionSnapshot, error) {
				defer reads.Delete(key)
				return readDiscussionSnapshot(ctx, c, a, def.reader)
			}))
			snapshot, err := read.(func() (*discussionSnapshot, error))()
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
				// record predates the cursor. Replies have no such ordering.
				partial = partial && records[len(records)-1].Timestamp.Unix() >= pos.At
			}
			result := pos.consume(records, req)
			result.State = encodeEventState(pos)
			result.Truncated = result.Truncated || partial
			return result, nil
		})}
	}
	return backends
}

type discussionState struct {
	ID         string   `json:"i"`
	Repository string   `json:"r"`
	Edited     int64    `json:"e"`
	Answer     string   `json:"a"`
	Category   string   `json:"c"`
	Closed     bool     `json:"d"`
	Locked     bool     `json:"l"`
	Labels     []uint32 `json:"s,omitempty"`
}

type discussionSnapshot struct {
	state                     discussionState
	updated, answered, closed time.Time
	activity                  []discussionActivity
	partial                   bool
	labelsIncomplete          bool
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
	now := s.state
	if name != EventDiscussionLabeled && name != EventDiscussionUnlabeled {
		now.Labels = nil
	} else if s.labelsIncomplete {
		return events.PollResult{}, events.ResourceExhausted("too many discussion labels", "discussionLabels", 100)
	}
	result := events.PollResult{State: encodeEventState(now)}
	if req.State == nil {
		return result, nil
	}
	var old discussionState
	if json.Unmarshal(req.State, &old) != nil || old.ID != now.ID || old.Repository == "" {
		return events.PollResult{}, events.InvalidParams("cursor does not match this discussion")
	}
	at := s.updated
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
		return result, nil
	}
	if at.IsZero() {
		at = s.updated
	}
	if req.MaxAge > 0 && at.Before(time.Now().Add(-req.MaxAge)) {
		result.Truncated = true
		return result, nil
	}
	data := DiscussionEventData{DiscussionNumber: args.DiscussionNumber, DiscussionID: now.ID}
	result.Events = []events.Occurrence{NewDiscussionOccurrence(name, data, at)}
	return result, nil
}

func discussionForwardedTarget(sub events.Subscription) (string, string, string, bool) {
	args, ok := sub.Arguments.(DiscussionEventArgs)
	if sub.Event == EventDiscussionCreated {
		return args.Owner, args.Repo, "discussion:created", ok
	}
	prefix := "discussion:"
	if strings.HasPrefix(sub.Event, "discussions.comment.") {
		prefix = "discussion_comment:"
	}
	return args.Owner, args.Repo, prefix + strconv.Itoa(args.DiscussionNumber), ok
}

func discussionDeliverySubject(d webhookforward.Delivery) (string, bool) {
	var payload struct {
		Action     string
		Discussion struct{ Number int }
	}
	if json.Unmarshal(d.Body, &payload) != nil || payload.Discussion.Number <= 0 || payload.Action == "" {
		return "", false
	}
	if d.Event == "discussion" && payload.Action == "created" {
		return "discussion:created", true
	}
	return d.Event + ":" + strconv.Itoa(payload.Discussion.Number), true
}
