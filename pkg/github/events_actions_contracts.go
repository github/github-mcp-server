package github

import (
	"fmt"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/google/jsonschema-go/jsonschema"
)

// EventWorkflowRunCompleted is the name of the event a workflow run attempt's
// completion is reported as. Like every event's definition, payload and event
// identifier, it is client-facing contract: any backend, polling the REST API
// here or delivering webhooks elsewhere, must produce its occurrences exactly
// as the constructors in this file do.
const EventWorkflowRunCompleted = "actions.workflow_run.completed"

// WorkflowRunCompletedArgs are the subscription arguments of
// actions.workflow_run.completed: the exact workflow run to watch.
type WorkflowRunCompletedArgs struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
	RunID int64  `json:"run_id"`
}

// WorkflowRunCompletedData is the payload of actions.workflow_run.completed.
// It identifies the run and attempt and states the outcome, and deliberately
// carries no workflow name, branch, commit message or actor: payloads are
// untrusted input to a consumer, and everything else is a read away using the
// run ID.
type WorkflowRunCompletedData struct {
	Owner      string `json:"owner"`
	Repo       string `json:"repo"`
	RunID      int64  `json:"run_id"`
	RunAttempt int    `json:"run_attempt"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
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

var (
	// WorkflowRunCompletedContract is the contract of
	// actions.workflow_run.completed.
	WorkflowRunCompletedContract = events.MustContract(events.Definition{
		Name:        EventWorkflowRunCompleted,
		Title:       "Workflow run completed",
		Description: "A workflow run attempt finished. Emitted once per attempt of the run, so a rerun reports again with a higher run_attempt.",
		InputSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"owner":  withMCPHeader(stringSchema("Repository owner"), "owner"),
				"repo":   withMCPHeader(stringSchema("Repository name"), "repo"),
				"run_id": integerSchema("ID of the workflow run to watch"),
			},
			"owner", "repo", "run_id",
		),
		PayloadSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"owner":       stringSchema("Repository owner"),
				"repo":        stringSchema("Repository name"),
				"run_id":      integerSchema("ID of the workflow run"),
				"run_attempt": integerSchema("Attempt that finished, starting at 1"),
				"status":      stringSchema("Run status; always completed"),
				"conclusion":  stringSchema("Run conclusion, such as success, failure or cancelled"),
			},
			"owner", "repo", "run_id", "run_attempt", "status", "conclusion",
		),
	}, func(a WorkflowRunCompletedArgs) (WorkflowRunCompletedArgs, error) {
		if err := validateEventRepository(a.Owner, a.Repo); err != nil {
			return a, err
		}
		if a.RunID < 1 {
			return a, fmt.Errorf("run_id must be positive")
		}
		return a, nil
	})
)
