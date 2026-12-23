package github

import (
	"encoding/json"
	"slices"
	"strconv"

	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
)

// Subjects of the issue and label events, which webhook deliveries mark. An
// issue's own subject is "issue:<number>".
const (
	forwardedRepositoryIssues = "issues"
	forwardedRepositoryLabels = "labels"
)

// issuesWebhookActions are the actions of the issues webhook after which an
// issue's events, representation or fields may have changed in a way
// issues.lifecycle.changed reports. Deletion is not among them, as nothing
// remains to report.
var issuesWebhookActions = []string{
	"opened", "edited", "closed", "reopened", "labeled", "unlabeled",
	"assigned", "unassigned", "milestoned", "demilestoned", "locked", "unlocked",
	"transferred", "typed", "untyped", "status_changed", "field_added", "field_removed",
	"pinned", "unpinned",
}

// forwardedIssueSubject is the subject of a subscription to
// issues.lifecycle.changed: one issue, or every issue of the repository.
func forwardedIssueSubject(issueNumber int) string {
	if issueNumber > 0 {
		return "issue:" + strconv.Itoa(issueNumber)
	}
	return forwardedRepositoryIssues
}

// issueDeliverySubjects names what a delivery of an issue or label webhook may
// have changed: each issue it concerns, which an issue-scoped subscription
// watches, and the repository's issues or labels, which a repository-scoped
// one does. A delivery only wakes a poll, so naming too much costs a read and
// naming too little delays an event until the periodic reconciliation.
func issueDeliverySubjects(d webhookforward.Delivery) ([]string, bool) {
	var payload struct {
		Action string `json:"action"`
		Issue  struct {
			Number      int             `json:"number"`
			PullRequest json.RawMessage `json:"pull_request"`
		} `json:"issue"`
		ParentIssue   struct{ Number int } `json:"parent_issue"`
		SubIssue      struct{ Number int } `json:"sub_issue"`
		BlockedIssue  struct{ Number int } `json:"blocked_issue"`
		BlockingIssue struct{ Number int } `json:"blocking_issue"`
	}
	if json.Unmarshal(d.Body, &payload) != nil {
		return nil, false
	}

	var numbers []int
	switch d.Event {
	case "issues":
		if !slices.Contains(issuesWebhookActions, payload.Action) {
			return nil, false
		}
		numbers = []int{payload.Issue.Number}
	case "issue_comment":
		if (payload.Action != "created" && payload.Action != "edited") || len(payload.Issue.PullRequest) > 0 {
			return nil, false
		}
		numbers = []int{payload.Issue.Number}
	case "sub_issues":
		numbers = []int{payload.ParentIssue.Number, payload.SubIssue.Number}
	case "issue_dependencies":
		numbers = []int{payload.BlockedIssue.Number, payload.BlockingIssue.Number}
	case "label":
		if payload.Action != "created" && payload.Action != "edited" && payload.Action != "deleted" {
			return nil, false
		}
		return []string{forwardedRepositoryLabels}, true
	default:
		return nil, false
	}

	subjects := []string{forwardedRepositoryIssues}
	for _, number := range numbers {
		if number > 0 {
			subjects = append(subjects, forwardedIssueSubject(number))
		}
	}
	return subjects, len(subjects) > 1
}
