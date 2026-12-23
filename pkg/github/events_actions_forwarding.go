package github

import (
	"encoding/json"
	"strconv"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
)

func init() {
	registerEventForwarding(forwardedArea{
		webhooks: []string{"workflow_run"},
		targets: map[string]forwardedTarget{
			EventWorkflowRunCompleted: func(sub events.Subscription) (string, string, string, bool) {
				args, ok := sub.Arguments.(WorkflowRunCompletedArgs)
				return args.Owner, args.Repo, workflowRunSubject(args.RunID), ok
			},
		},
		subjects: workflowRunDeliverySubjects,
	})
}

func workflowRunSubject(id int64) string { return "run:" + strconv.FormatInt(id, 10) }

// workflowRunDeliverySubjects names the run whose completion a workflow_run
// delivery reports. Other actions do not finish an attempt, so they never
// cause a read.
func workflowRunDeliverySubjects(d webhookforward.Delivery) []string {
	if d.Event != "workflow_run" {
		return nil
	}
	var payload struct {
		Action      string `json:"action"`
		WorkflowRun struct {
			ID int64 `json:"id"`
		} `json:"workflow_run"`
	}
	if json.Unmarshal(d.Body, &payload) != nil || payload.WorkflowRun.ID <= 0 || payload.Action != "completed" {
		return nil
	}
	return []string{workflowRunSubject(payload.WorkflowRun.ID)}
}
