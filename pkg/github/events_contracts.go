package github

import (
	"fmt"
	"strconv"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/google/jsonschema-go/jsonschema"
)

// Event type names offered by the events extension. Their definitions, payloads
// and event identifiers are the client-facing contract: any backend, polling
// the REST API here or delivering webhooks elsewhere, must produce occurrences
// exactly as the constructors in this file do.
const (
	EventWorkflowRunCompleted = "actions.workflow_run.completed"
	EventIssueLifecycleChange = "issues.lifecycle.changed"
)

// Issue lifecycle actions reported by issues.lifecycle.changed.
const (
	IssueActionClosed     = "closed"
	IssueActionReopened   = "reopened"
	IssueActionLabeled    = "labeled"
	IssueActionUnlabeled  = "unlabeled"
	IssueActionAssigned   = "assigned"
	IssueActionUnassigned = "unassigned"
)

var issueLifecycleActions = []string{
	IssueActionClosed,
	IssueActionReopened,
	IssueActionLabeled,
	IssueActionUnlabeled,
	IssueActionAssigned,
	IssueActionUnassigned,
}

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

// IssueLifecycleChangedArgs are the subscription arguments of
// issues.lifecycle.changed: the one issue to watch. Pull requests are not
// issues for this purpose and cannot be subscribed to.
type IssueLifecycleChangedArgs struct {
	Owner       string `json:"owner"`
	Repo        string `json:"repo"`
	IssueNumber int    `json:"issue_number"`
}

// IssueLifecycleChangedData is the payload of issues.lifecycle.changed. Label
// is set for labeled and unlabeled, and AssigneeID for assigned and unassigned.
// Titles, bodies and actors are omitted for the same reason as in
// WorkflowRunCompletedData.
type IssueLifecycleChangedData struct {
	IssueNumber int    `json:"issue_number"`
	Action      string `json:"action"`
	Label       string `json:"label,omitempty"`
	AssigneeID  int64  `json:"assignee_id,omitempty"`
}

// IssueLifecycleChangedEventID is the decimal ID of the GitHub issue event the
// occurrence reports. It is distinct for every transition, so closing and
// reopening an issue repeatedly yields a new ID each time.
func IssueLifecycleChangedEventID(issueEventID int64) string {
	return strconv.FormatInt(issueEventID, 10)
}

// NewIssueLifecycleChangedOccurrence builds the occurrence for one issue event.
func NewIssueLifecycleChangedOccurrence(issueEventID int64, data IssueLifecycleChangedData, at time.Time) events.Occurrence {
	return events.Occurrence{
		EventID:   IssueLifecycleChangedEventID(issueEventID),
		Name:      EventIssueLifecycleChange,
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
				"owner":  stringSchema("Repository owner"),
				"repo":   stringSchema("Repository name"),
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

	// IssueLifecycleChangedContract is the contract of issues.lifecycle.changed.
	IssueLifecycleChangedContract = events.MustContract(events.Definition{
		Name:        EventIssueLifecycleChange,
		Title:       "Issue lifecycle changed",
		Description: "An issue was closed, reopened, labeled, unlabeled, assigned or unassigned. Pull requests are not reported.",
		InputSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"owner":        stringSchema("Repository owner"),
				"repo":         stringSchema("Repository name"),
				"issue_number": integerSchema("Number of the issue to watch"),
			},
			"owner", "repo", "issue_number",
		),
		PayloadSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"issue_number": integerSchema("Number of the issue"),
				"action": {
					Type:        "string",
					Description: "What happened to the issue",
					Enum:        stringsToAny(issueLifecycleActions),
				},
				"label":       stringSchema("Name of the label, for labeled and unlabeled"),
				"assignee_id": integerSchema("ID of the user, for assigned and unassigned"),
			},
			"issue_number", "action",
		),
	}, func(a IssueLifecycleChangedArgs) (IssueLifecycleChangedArgs, error) {
		if err := validateEventRepository(a.Owner, a.Repo); err != nil {
			return a, err
		}
		if a.IssueNumber < 1 {
			return a, fmt.Errorf("issue_number must be positive")
		}
		return a, nil
	})
)

func validateEventRepository(owner, repo string) error {
	if owner == "" || repo == "" {
		return fmt.Errorf("owner and repo are required")
	}
	if err := ValidateRepositoryIdentifier(owner); err != nil {
		return fmt.Errorf("invalid owner: %w", err)
	}
	if err := ValidateRepositoryIdentifier(repo); err != nil {
		return fmt.Errorf("invalid repo: %w", err)
	}
	return nil
}

func objectSchema(properties map[string]*jsonschema.Schema, required ...string) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:                 "object",
		Properties:           properties,
		Required:             required,
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}

func stringSchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Description: description}
}

func integerSchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "integer", Description: description}
}

func stringsToAny(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}
