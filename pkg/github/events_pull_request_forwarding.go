package github

import (
	"encoding/json"
	"strconv"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
)

func init() {
	registerEventForwarding(forwardedArea{
		webhooks: []string{"pull_request", "pull_request_review", "pull_request_review_comment", "pull_request_review_thread"},
		targets: map[string]forwardedTarget{
			EventPullRequestLifecycleChange:     forwardedPullTarget,
			EventPullRequestReviewChange:        forwardedPullTarget,
			EventPullRequestTimelineChange:      forwardedPullTarget,
			EventPullRequestStateChange:         forwardedPullTarget,
			EventPullRequestReviewCommentChange: forwardedPullTarget,
		},
		subjects: pullDeliverySubjects,
	})
}

func forwardedPullTarget(sub events.Subscription) (string, string, string, bool) {
	args, ok := sub.Arguments.(PullRequestEventArgs)
	return args.Owner, args.Repo, sub.Event + ":" + strconv.Itoa(args.PullNumber), ok
}

// A delivery may wake the repository lifecycle and a single PR's state.
// Reviews and thread resolution can also change mergeability.
func pullDeliverySubjects(d webhookforward.Delivery) []string {
	switch d.Event {
	case "pull_request", "pull_request_review", "pull_request_review_comment", "pull_request_review_thread":
	default:
		return nil
	}
	var payload struct {
		Action string `json:"action"`
		Pull   struct {
			Number int `json:"number"`
		} `json:"pull_request"`
	}
	if json.Unmarshal(d.Body, &payload) != nil || payload.Pull.Number < 1 {
		return nil
	}
	suffix := ":" + strconv.Itoa(payload.Pull.Number)
	state := EventPullRequestStateChange + suffix
	switch d.Event {
	case "pull_request":
		switch payload.Action {
		case "opened", "ready_for_review", "converted_to_draft", "closed":
			return []string{EventPullRequestLifecycleChange + ":0", state}
		case "reopened", "review_requested", "review_request_removed", "synchronize":
			return []string{EventPullRequestTimelineChange + suffix, state}
		case "edited", "auto_merge_enabled", "auto_merge_disabled":
			return []string{state}
		}
	case "pull_request_review":
		if payload.Action == "submitted" || payload.Action == "dismissed" {
			return []string{EventPullRequestReviewChange + suffix, state}
		}
	case "pull_request_review_comment":
		if payload.Action == "created" || payload.Action == "edited" || payload.Action == "deleted" {
			return []string{EventPullRequestReviewCommentChange + suffix, state}
		}
	case "pull_request_review_thread":
		if payload.Action == "resolved" || payload.Action == "unresolved" {
			return []string{state}
		}
	}
	return nil
}
