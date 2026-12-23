package github

import (
	"encoding/json"
	"strconv"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
)

func actionsForwardedTarget(sub events.Subscription) (string, string, string, bool) {
	switch args := sub.Arguments.(type) {
	case WorkflowRunCompletedArgs:
		return args.Owner, args.Repo, sub.Event + ":" + strconv.FormatInt(args.RunID, 10), true
	case ActionsEventArgs:
		subject := "deployment"
		switch {
		case args.JobID > 0:
			subject = "workflow_job"
		case args.CheckRunID > 0:
			subject = "check_run"
		case args.CheckSuiteID > 0:
			subject = "check_suite"
		case args.DeploymentID > 0:
			subject = "deployment_status"
		}
		return args.Owner, args.Repo, subject + ":" + strconv.FormatInt(args.id(), 10), true
	}
	return "", "", "", false
}

func actionsDeliverySubjects(d webhookforward.Delivery) []string {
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
	var id int64
	switch d.Event {
	case "workflow_run":
		if payload.Run.ID <= 0 {
			return nil
		}
		// GitHub skips the requested webhook on reruns. A later action also
		// wakes earlier milestones, both repository-wide and for this run.
		var subjects []string
		wake := func(name string) {
			subjects = append(subjects, name+":0", name+":"+strconv.FormatInt(payload.Run.ID, 10))
		}
		switch payload.Action {
		case "completed":
			wake(EventWorkflowRunCompleted)
			wake(EventWorkflowDispatchCompleted)
			fallthrough
		case "in_progress":
			wake(EventWorkflowRunInProgress)
			fallthrough
		case "requested":
			wake(EventWorkflowRunRequested)
		}
		return subjects
	case "workflow_job":
		id = payload.Job.ID
	case "check_run":
		id = payload.CheckRun.ID
	case "check_suite":
		id = payload.CheckSuite.ID
	case "deployment":
		if payload.Deployment.ID > 0 && payload.Action == "created" {
			return []string{"deployment:0"}
		}
	case "deployment_status":
		id = payload.Deployment.ID
	}
	if id <= 0 {
		return nil
	}
	return []string{d.Event + ":" + strconv.FormatInt(id, 10)}
}
