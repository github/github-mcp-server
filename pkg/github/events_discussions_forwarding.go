package github

import (
	"encoding/json"
	"strconv"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
)

func init() {
	registerEventForwarding(forwardedArea{
		webhooks: []string{"discussion", "discussion_comment"},
		targets: map[string]forwardedTarget{
			EventDiscussionCreated: func(sub events.Subscription) (string, string, string, bool) {
				args, ok := sub.Arguments.(DiscussionEventArgs)
				return args.Owner, args.Repo, "discussion:created", ok
			},
			EventDiscussionEdited:          discussionTarget,
			EventDiscussionAnswered:        discussionTarget,
			EventDiscussionUnanswered:      discussionTarget,
			EventDiscussionClosed:          discussionTarget,
			EventDiscussionReopened:        discussionTarget,
			EventDiscussionCategoryChanged: discussionTarget,
			EventDiscussionLabeled:         discussionTarget,
			EventDiscussionUnlabeled:       discussionTarget,
			EventDiscussionLocked:          discussionTarget,
			EventDiscussionUnlocked:        discussionTarget,
			EventDiscussionTransferred:     discussionTarget,
			EventDiscussionCommentCreated:  discussionCommentTarget,
			EventDiscussionCommentEdited:   discussionCommentTarget,
			EventDiscussionCommentDeleted:  discussionCommentTarget,
		},
		subjects: discussionDeliverySubjects,
	})
}

func discussionTarget(sub events.Subscription) (string, string, string, bool) {
	args, ok := sub.Arguments.(DiscussionEventArgs)
	return args.Owner, args.Repo, "discussion:" + strconv.Itoa(args.DiscussionNumber), ok
}

func discussionCommentTarget(sub events.Subscription) (string, string, string, bool) {
	args, ok := sub.Arguments.(DiscussionEventArgs)
	return args.Owner, args.Repo, "discussion_comment:" + strconv.Itoa(args.DiscussionNumber), ok
}

func discussionDeliverySubjects(d webhookforward.Delivery) []string {
	if d.Event != "discussion" && d.Event != "discussion_comment" {
		return nil
	}
	var payload struct {
		Action     string
		Discussion struct{ Number int }
	}
	if json.Unmarshal(d.Body, &payload) != nil || payload.Discussion.Number <= 0 || payload.Action == "" {
		return nil
	}
	if d.Event == "discussion" && payload.Action == "created" {
		return []string{"discussion:created"}
	}
	return []string{d.Event + ":" + strconv.Itoa(payload.Discussion.Number)}
}
