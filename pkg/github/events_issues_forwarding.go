package github

import (
	"encoding/json"
	"slices"
	"strconv"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
)

func init() {
	registerEventForwarding(forwardedArea{
		webhooks: []string{"issues"},
		targets: map[string]forwardedTarget{
			EventIssueLifecycleChange: func(sub events.Subscription) (string, string, string, bool) {
				args, ok := sub.Arguments.(IssueLifecycleChangedArgs)
				return args.Owner, args.Repo, issueSubject(args.IssueNumber), ok
			},
		},
		subjects: issueDeliverySubjects,
	})
}

func issueSubject(number int) string { return "issue:" + strconv.Itoa(number) }

// issueDeliverySubjects names the issue an issues delivery reports a
// lifecycle action of. Other actions are not reported, so they never cause a
// read.
func issueDeliverySubjects(d webhookforward.Delivery) []string {
	if d.Event != "issues" {
		return nil
	}
	var payload struct {
		Action string `json:"action"`
		Issue  struct {
			Number int `json:"number"`
		} `json:"issue"`
	}
	if json.Unmarshal(d.Body, &payload) != nil || payload.Issue.Number <= 0 || !slices.Contains(issueLifecycleActions, payload.Action) {
		return nil
	}
	return []string{issueSubject(payload.Issue.Number)}
}
