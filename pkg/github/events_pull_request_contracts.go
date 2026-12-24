package github

import (
	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/google/jsonschema-go/jsonschema"
)

const (
	EventPullRequestLifecycleChange     = "pull_requests.lifecycle.changed"
	EventPullRequestReviewChange        = "pull_requests.review.changed"
	EventPullRequestTimelineChange      = "pull_requests.timeline.changed"
	EventPullRequestStateChange         = "pull_requests.state.changed"
	EventPullRequestReviewCommentChange = "pull_requests.review_comment.changed"
)

// PullRequestEventArgs identifies a repository for lifecycle events and one
// pull request in that repository for the other subscriptions.
type PullRequestEventArgs struct {
	Owner      string `json:"owner"`
	Repo       string `json:"repo"`
	PullNumber int    `json:"pull_number,omitempty"`
}

func (a PullRequestEventArgs) listsRepository() bool { return a.PullNumber == 0 }

type PullRequestLifecycleChangedData struct {
	PullRequestID int64  `json:"pull_request_id"`
	PullNumber    int    `json:"pull_number"`
	Action        string `json:"action"`
	Draft         *bool  `json:"draft,omitempty"`
}

type PullRequestReviewChangedData struct {
	PullRequestID int64  `json:"pull_request_id"`
	ReviewID      int64  `json:"review_id"`
	Action        string `json:"action"`
	State         string `json:"state"`
}

type PullRequestTimelineChangedData struct {
	PullRequestID int64  `json:"pull_request_id"`
	Action        string `json:"action"`
	ReviewerID    int64  `json:"reviewer_id,omitempty"`
	TeamID        int64  `json:"team_id,omitempty"`
}

type PullRequestStateChangedData struct {
	PullRequestID  int64  `json:"pull_request_id"`
	Action         string `json:"action"`
	HeadSHA        string `json:"head_sha,omitempty"`
	Mergeable      *bool  `json:"mergeable,omitempty"`
	MergeableState string `json:"mergeable_state,omitempty"`
}

type PullRequestReviewCommentChangedData struct {
	PullRequestID int64  `json:"pull_request_id"`
	CommentID     int64  `json:"comment_id"`
	ReviewID      int64  `json:"review_id,omitempty"`
	InReplyToID   int64  `json:"in_reply_to_id,omitempty"`
	Action        string `json:"action"`
}

var (
	pullTimelineActions = []string{"reopened", "review_requested", "review_request_removed", "head_ref_deleted", "head_ref_restored", "head_ref_force_pushed"}
	pullReviewStates    = []string{"approved", "changes_requested", "commented", "dismissed"}

	PullRequestLifecycleChangedContract = pullEventContract(EventPullRequestLifecycleChange,
		"Pull requests opened, marked ready for review, converted to draft, closed without merging, or merged in a repository.",
		objectSchema(map[string]*jsonschema.Schema{
			"pull_request_id": {Type: "integer"},
			"pull_number":     {Type: "integer"},
			"action":          {Enum: []any{"opened", "ready_for_review", "converted_to_draft", "closed", "merged"}},
			"draft":           {Type: "boolean"},
		}, "pull_request_id", "pull_number", "action"))

	PullRequestReviewChangedContract = pullEventContract(EventPullRequestReviewChange,
		"Reviews submitted or dismissed on one pull request.",
		objectSchema(map[string]*jsonschema.Schema{
			"pull_request_id": {Type: "integer"},
			"review_id":       {Type: "integer"},
			"action":          {Enum: []any{"submitted", "dismissed"}},
			"state":           {Enum: stringsToAny(pullReviewStates)},
		}, "pull_request_id", "review_id", "action", "state"))

	PullRequestTimelineChangedContract = pullEventContract(EventPullRequestTimelineChange,
		"Reopening, review requests and removals, and head branch deletion, restoration or force pushes on one pull request.",
		objectSchema(map[string]*jsonschema.Schema{
			"pull_request_id": {Type: "integer"},
			"action":          {Enum: stringsToAny(pullTimelineActions)},
			"reviewer_id":     {Type: "integer"},
			"team_id":         {Type: "integer"},
		}, "pull_request_id", "action"))

	PullRequestStateChangedContract = pullEventContract(EventPullRequestStateChange,
		"Observed edits, head SHA changes (including branch updates), auto-merge and mergeability changes on one pull request. Intermediate states between polls may be missed.",
		objectSchema(map[string]*jsonschema.Schema{
			"pull_request_id": {Type: "integer"},
			"action":          {Enum: []any{"edited", "synchronize", "auto_merge_enabled", "auto_merge_disabled", "mergeability_changed"}},
			"head_sha":        {Type: "string"},
			"mergeable":       {Type: "boolean"},
			"mergeable_state": {Type: "string"},
		}, "pull_request_id", "action"))

	PullRequestReviewCommentChangedContract = pullEventContract(EventPullRequestReviewCommentChange,
		"New or updated review comments, including replies, on one pull request.",
		objectSchema(map[string]*jsonschema.Schema{
			"pull_request_id": {Type: "integer"},
			"comment_id":      {Type: "integer"},
			"review_id":       {Type: "integer"},
			"in_reply_to_id":  {Type: "integer"},
			"action":          {Enum: []any{"created", "updated"}},
		}, "pull_request_id", "comment_id", "action"))
)

func pullEventContract(name, description string, payload *jsonschema.Schema) *events.Contract {
	input := objectSchema(map[string]*jsonschema.Schema{
		"owner": withMCPHeader(stringSchema(""), "owner"),
		"repo":  withMCPHeader(stringSchema(""), "repo"),
	}, "owner", "repo")
	if name != EventPullRequestLifecycleChange {
		input.Properties["pull_number"] = &jsonschema.Schema{Type: "integer", Minimum: new(float64(1))}
		input.Required = append(input.Required, "pull_number")
	}
	return events.MustContract(events.Definition{
		Name: name, Description: description, InputSchema: input, PayloadSchema: payload,
	}, func(args PullRequestEventArgs) (PullRequestEventArgs, error) {
		return args, validateEventRepository(args.Owner, args.Repo)
	})
}
