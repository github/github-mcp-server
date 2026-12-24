package github

import (
	"cmp"
	"fmt"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/google/jsonschema-go/jsonschema"
)

const (
	EventWorkflowRunRequested      = "actions.workflow_run.requested"
	EventWorkflowRunInProgress     = "actions.workflow_run.in_progress"
	EventWorkflowRunCompleted      = "actions.workflow_run.completed"
	EventWorkflowDispatchCompleted = "actions.workflow_dispatch.completed"
	EventWorkflowJobQueued         = "actions.workflow_job.queued"
	EventWorkflowJobWaiting        = "actions.workflow_job.waiting"
	EventWorkflowJobInProgress     = "actions.workflow_job.in_progress"
	EventWorkflowJobCompleted      = "actions.workflow_job.completed"
	EventCheckRunChanged           = "actions.check_run.changed"
	EventCheckSuiteChanged         = "actions.check_suite.changed"
	EventDeploymentCreated         = "actions.deployment.created"
	EventDeploymentStatusCreated   = "actions.deployment_status.created"
)

// WorkflowRunCompletedArgs watches a specific run, or recent repository runs
// when RunID is omitted.
type WorkflowRunCompletedArgs struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
	RunID int64  `json:"run_id,omitempty"`
}

func (a WorkflowRunCompletedArgs) listsRepository() bool { return a.RunID == 0 }

// WorkflowRunCompletedData identifies the attempt and its outcome without
// including workflow names, branches, commit messages or actors.
type WorkflowRunCompletedData struct {
	Owner      string `json:"owner"`
	Repo       string `json:"repo"`
	RunID      int64  `json:"run_id"`
	RunAttempt int    `json:"run_attempt"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
}

// WorkflowRunCompletedEventID identifies one attempt of a run. A rerun is a new
// attempt of the same run, so it completes under a new event ID.
func WorkflowRunCompletedEventID(runID int64, attempt int) string {
	return fmt.Sprintf("actions-run:%d:%d", runID, attempt)
}

// NewWorkflowRunCompletedOccurrence builds the occurrence for a completed run
// attempt. at is when the attempt finished.
func NewWorkflowRunCompletedOccurrence(data WorkflowRunCompletedData, at time.Time) events.Occurrence {
	return events.Occurrence{
		EventID:   WorkflowRunCompletedEventID(data.RunID, data.RunAttempt),
		Name:      EventWorkflowRunCompleted,
		Timestamp: at.UTC(),
		Data:      data,
	}
}

// ActionsEventArgs identifies the repository and, for individual resources,
// the one ID required by the event's input schema.
type ActionsEventArgs struct {
	Owner        string `json:"owner"`
	Repo         string `json:"repo"`
	JobID        int64  `json:"job_id,omitempty"`
	CheckRunID   int64  `json:"check_run_id,omitempty"`
	CheckSuiteID int64  `json:"check_suite_id,omitempty"`
	DeploymentID int64  `json:"deployment_id,omitempty"`
}

func (a ActionsEventArgs) id() int64 {
	return cmp.Or(a.JobID, a.CheckRunID, a.CheckSuiteID, a.DeploymentID)
}

func (a ActionsEventArgs) listsRepository() bool { return a.id() == 0 }

// ActionsStatusData reports only the state of a job, check run or check suite.
type ActionsStatusData struct {
	ActionsEventArgs
	Status         string `json:"status"`
	PreviousStatus string `json:"previous_status,omitempty"`
	Conclusion     string `json:"conclusion,omitempty"`
}

type DeploymentEventData struct {
	Owner        string `json:"owner"`
	Repo         string `json:"repo"`
	DeploymentID int64  `json:"deployment_id"`
	StatusID     int64  `json:"status_id,omitempty"`
	State        string `json:"state,omitempty"`
}

func actionsRepoSchema() map[string]*jsonschema.Schema {
	return map[string]*jsonschema.Schema{
		"owner": withMCPHeader(&jsonschema.Schema{Type: "string"}, "owner"),
		"repo":  withMCPHeader(&jsonschema.Schema{Type: "string"}, "repo"),
	}
}

func actionsInputSchema(id string, required bool) *jsonschema.Schema {
	schema := objectSchema(actionsRepoSchema(), "owner", "repo")
	if id != "" {
		schema.Properties[id] = &jsonschema.Schema{Type: "integer", Minimum: new(float64(1))}
		if required {
			schema.Required = append(schema.Required, id)
		}
	}
	return schema
}

func workflowEventContract(name, title, description string) *events.Contract {
	props := actionsRepoSchema()
	props["run_id"] = &jsonschema.Schema{Type: "integer"}
	props["run_attempt"] = &jsonschema.Schema{Type: "integer"}
	for _, key := range []string{"status", "conclusion", "name", "branch", "head_sha", "html_url"} {
		props[key] = &jsonschema.Schema{Type: "string"}
	}
	return events.MustContract(events.Definition{
		Name: name, Title: title, Description: description,
		InputSchema: actionsInputSchema("run_id", false),
		PayloadSchema: &jsonschema.Schema{
			Type: "object", Properties: props, Required: []string{"owner", "repo", "run_id", "status"},
		},
	}, func(a WorkflowRunCompletedArgs) (WorkflowRunCompletedArgs, error) {
		return a, validateEventRepository(a.Owner, a.Repo)
	})
}

func actionsContract(name, description, id string, payload *jsonschema.Schema) *events.Contract {
	return events.MustContract(events.Definition{
		Name: name, Description: description,
		InputSchema: actionsInputSchema(id, true), PayloadSchema: payload,
	}, func(a ActionsEventArgs) (ActionsEventArgs, error) {
		return a, validateEventRepository(a.Owner, a.Repo)
	})
}

func statusEventContract(name, description, id string) *events.Contract {
	return actionsContract(name, description, id, &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"owner": {Type: "string"}, "repo": {Type: "string"}, id: {Type: "integer"},
			"status": {Type: "string"}, "previous_status": {Type: "string"}, "conclusion": {Type: "string"},
		},
		Required: []string{"owner", "repo", id, "status"},
	})
}

var (
	WorkflowRunRequestedContract      = workflowEventContract(EventWorkflowRunRequested, "Workflow run requested", "A new workflow run or rerun attempt was requested.")
	WorkflowRunInProgressContract     = workflowEventContract(EventWorkflowRunInProgress, "Workflow run in progress", "A workflow run attempt was observed in progress.")
	WorkflowRunCompletedContract      = workflowEventContract(EventWorkflowRunCompleted, "Workflow run completed", "A workflow run attempt finished. Emitted once per attempt of the run, so a rerun reports again with a higher run_attempt.")
	WorkflowDispatchCompletedContract = workflowEventContract(EventWorkflowDispatchCompleted, "Workflow dispatch completed", "An attempt of a workflow_dispatch run finished.")

	WorkflowJobQueuedContract     = statusEventContract(EventWorkflowJobQueued, "A watched workflow job entered the queue after subscription.", "job_id")
	WorkflowJobWaitingContract    = statusEventContract(EventWorkflowJobWaiting, "A watched workflow job entered the waiting state.", "job_id")
	WorkflowJobInProgressContract = statusEventContract(EventWorkflowJobInProgress, "A watched workflow job started running.", "job_id")
	WorkflowJobCompletedContract  = statusEventContract(EventWorkflowJobCompleted, "A watched workflow job finished or was cancelled.", "job_id")
	CheckRunChangedContract       = statusEventContract(EventCheckRunChanged, "A check run's status or conclusion changed.", "check_run_id")
	CheckSuiteChangedContract     = statusEventContract(EventCheckSuiteChanged, "A check suite's status changed.", "check_suite_id")

	DeploymentCreatedContract = actionsContract(EventDeploymentCreated, "A deployment was created in the repository.", "", objectSchema(map[string]*jsonschema.Schema{
		"owner": {Type: "string"}, "repo": {Type: "string"}, "deployment_id": {Type: "integer"},
	}, "owner", "repo", "deployment_id"))
	DeploymentStatusCreatedContract = actionsContract(EventDeploymentStatusCreated, "A new status was recorded for a deployment.", "deployment_id", objectSchema(map[string]*jsonschema.Schema{
		"owner": {Type: "string"}, "repo": {Type: "string"}, "deployment_id": {Type: "integer"},
		"status_id": {Type: "integer"}, "state": {Type: "string"},
	}, "owner", "repo", "deployment_id", "status_id", "state"))
)
