package github

import (
	"encoding/json"
	"slices"
	"strconv"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
)

var actionsWebhooks = []string{"workflow_run", "workflow_job", "check_run", "check_suite", "deployment", "deployment_status"}

func init() {
	registerEventForwarding(forwardedArea{
		webhooks: actionsWebhooks,
		targets: map[string]forwardedTarget{
			EventWorkflowRunRequested:      actionsForwardedTarget,
			EventWorkflowRunInProgress:     actionsForwardedTarget,
			EventWorkflowRunCompleted:      actionsForwardedTarget,
			EventWorkflowDispatchCompleted: actionsForwardedTarget,
			EventWorkflowJobQueued:         actionsForwardedTarget,
			EventWorkflowJobWaiting:        actionsForwardedTarget,
			EventWorkflowJobInProgress:     actionsForwardedTarget,
			EventWorkflowJobCompleted:      actionsForwardedTarget,
			EventCheckRunChanged:           actionsForwardedTarget,
			EventCheckSuiteChanged:         actionsForwardedTarget,
			EventDeploymentCreated:         actionsForwardedTarget,
			EventDeploymentStatusCreated:   actionsForwardedTarget,
		},
		subjects: actionsDeliverySubjects,
	})
}

func actionsSubject(name string, id int64) string {
	return name + ":" + strconv.FormatInt(id, 10)
}

func actionsForwardedTarget(sub events.Subscription) (string, string, string, bool) {
	switch args := sub.Arguments.(type) {
	case WorkflowRunCompletedArgs:
		return args.Owner, args.Repo, actionsSubject(sub.Event, args.RunID), true
	case ActionsEventArgs:
		return args.Owner, args.Repo, actionsSubject(sub.Event, args.id()), true
	}
	return "", "", "", false
}

func actionsDeliverySubjects(d webhookforward.Delivery) []string {
	if !slices.Contains(actionsWebhooks, d.Event) {
		return nil
	}
	type resource struct {
		ID int64 `json:"id"`
	}
	var payload struct {
		Action     string   `json:"action"`
		Run        resource `json:"workflow_run"`
		Job        resource `json:"workflow_job"`
		CheckRun   resource `json:"check_run"`
		CheckSuite resource `json:"check_suite"`
		Deployment resource `json:"deployment"`
	}
	if json.Unmarshal(d.Body, &payload) != nil {
		return nil
	}
	var subjects []string
	wake := func(name string, id int64) {
		if id > 0 {
			subjects = append(subjects, actionsSubject(name, id))
		}
	}
	switch d.Event {
	case "workflow_run":
		if payload.Run.ID <= 0 {
			return nil
		}
		// GitHub skips the requested webhook on reruns. A later action also
		// wakes earlier milestones, both repository-wide and for this run.
		wakeRun := func(name string) {
			subjects = append(subjects, actionsSubject(name, 0))
			wake(name, payload.Run.ID)
		}
		switch payload.Action {
		case "completed":
			wakeRun(EventWorkflowRunCompleted)
			wakeRun(EventWorkflowDispatchCompleted)
			fallthrough
		case "in_progress":
			wakeRun(EventWorkflowRunInProgress)
			fallthrough
		case "requested":
			wakeRun(EventWorkflowRunRequested)
		}
	case "workflow_job":
		// Every transition updates previous_status, even for interests that
		// will not emit an occurrence until a later transition.
		wake(EventWorkflowJobQueued, payload.Job.ID)
		wake(EventWorkflowJobWaiting, payload.Job.ID)
		wake(EventWorkflowJobInProgress, payload.Job.ID)
		wake(EventWorkflowJobCompleted, payload.Job.ID)
	case "check_run":
		wake(EventCheckRunChanged, payload.CheckRun.ID)
	case "check_suite":
		wake(EventCheckSuiteChanged, payload.CheckSuite.ID)
	case "deployment":
		if payload.Deployment.ID > 0 && payload.Action == "created" {
			return []string{actionsSubject(EventDeploymentCreated, 0)}
		}
	case "deployment_status":
		wake(EventDeploymentStatusCreated, payload.Deployment.ID)
	}
	return subjects
}
