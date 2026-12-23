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
	IssueActionOpened                = "opened"
	IssueActionEdited                = "edited"
	IssueActionClosed                = "closed"
	IssueActionReopened              = "reopened"
	IssueActionLabeled               = "labeled"
	IssueActionUnlabeled             = "unlabeled"
	IssueActionAssigned              = "assigned"
	IssueActionUnassigned            = "unassigned"
	IssueActionMilestoned            = "milestoned"
	IssueActionDemilestoned          = "demilestoned"
	IssueActionLocked                = "locked"
	IssueActionUnlocked              = "unlocked"
	IssueActionPinned                = "pinned"
	IssueActionUnpinned              = "unpinned"
	IssueActionMarkedAsDuplicate     = "marked_as_duplicate"
	IssueActionUnmarkedAsDuplicate   = "unmarked_as_duplicate"
	IssueActionConvertedToDiscussion = "converted_to_discussion"
	IssueActionCommented             = "commented"
	IssueActionCommentEdited         = "comment_edited"
	IssueActionTyped                 = "typed"
	IssueActionUntyped               = "untyped"
	IssueActionFieldValueChanged     = "field_value_changed"
	IssueActionStatusChanged         = "status_changed"
	IssueActionTransferredIn         = "transferred_in"
	IssueActionTransferredOut        = "transferred_out"
	IssueActionSubIssueAdded         = "sub_issue_added"
	IssueActionSubIssueRemoved       = "sub_issue_removed"
	IssueActionSubIssuesReprioritize = "sub_issues_reprioritized"
	IssueActionParentIssueAdded      = "parent_issue_added"
	IssueActionParentIssueRemoved    = "parent_issue_removed"
	IssueActionBlockedByAdded        = "blocked_by_added"
	IssueActionBlockedByRemoved      = "blocked_by_removed"
	IssueActionBlockingAdded         = "blocking_added"
	IssueActionBlockingRemoved       = "blocking_removed"
	IssueActionRelatedAdded          = "related_added"
	IssueActionRelatedRemoved        = "related_removed"
)

// issueLifecycleActions lists every action of the contract, the first twenty
// three being the hosted contract's. A backend produces the actions its source
// can report; the others are never emitted by it.
var issueLifecycleActions = []string{
	IssueActionOpened,
	IssueActionClosed,
	IssueActionReopened,
	IssueActionLabeled,
	IssueActionUnlabeled,
	IssueActionAssigned,
	IssueActionUnassigned,
	IssueActionCommented,
	IssueActionTyped,
	IssueActionUntyped,
	IssueActionFieldValueChanged,
	IssueActionStatusChanged,
	IssueActionTransferredIn,
	IssueActionTransferredOut,
	IssueActionSubIssueAdded,
	IssueActionSubIssueRemoved,
	IssueActionSubIssuesReprioritize,
	IssueActionBlockedByAdded,
	IssueActionBlockedByRemoved,
	IssueActionBlockingAdded,
	IssueActionBlockingRemoved,
	IssueActionRelatedAdded,
	IssueActionRelatedRemoved,
	IssueActionEdited,
	IssueActionCommentEdited,
	IssueActionMilestoned,
	IssueActionDemilestoned,
	IssueActionLocked,
	IssueActionUnlocked,
	IssueActionPinned,
	IssueActionUnpinned,
	IssueActionMarkedAsDuplicate,
	IssueActionUnmarkedAsDuplicate,
	IssueActionConvertedToDiscussion,
	IssueActionParentIssueAdded,
	IssueActionParentIssueRemoved,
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
// issues.lifecycle.changed: a repository, and optionally the one issue to watch
// in it. Without IssueNumber every issue of the repository is watched. Pull
// requests are not issues for this purpose and cannot be subscribed to.
type IssueLifecycleChangedArgs struct {
	Owner       string `json:"owner"`
	Repo        string `json:"repo"`
	IssueNumber int    `json:"issue_number,omitempty"`
}

// IssueLifecycleChangedData is the payload of issues.lifecycle.changed. The
// fields after Action are set only for the actions they describe. Titles,
// bodies and actors are omitted for the same reason as in
// WorkflowRunCompletedData; label, issue type, status and milestone names are
// the exception, as they are what a consumer filters on.
type IssueLifecycleChangedData struct {
	Owner       string `json:"owner"`
	Repo        string `json:"repo"`
	IssueNumber int    `json:"issue_number"`
	IssueID     int64  `json:"issue_id"`
	Action      string `json:"action"`

	StateReason         string   `json:"state_reason,omitempty"`
	Label               string   `json:"label,omitempty"`
	AssigneeID          int64    `json:"assignee_id,omitempty"`
	CommentID           int64    `json:"comment_id,omitempty"`
	IssueType           string   `json:"issue_type,omitempty"`
	IssueTypeID         int64    `json:"issue_type_id,omitempty"`
	PreviousIssueType   string   `json:"previous_issue_type,omitempty"`
	PreviousIssueTypeID int64    `json:"previous_issue_type_id,omitempty"`
	FieldID             int64    `json:"field_id,omitempty"`
	Operation           string   `json:"operation,omitempty"`
	Status              string   `json:"status,omitempty"`
	StatusID            int64    `json:"status_id,omitempty"`
	PreviousStatus      string   `json:"previous_status,omitempty"`
	PreviousStatusID    int64    `json:"previous_status_id,omitempty"`
	Category            string   `json:"category,omitempty"`
	RelatedIssueNumber  int      `json:"related_issue_number,omitempty"`
	RelatedIssueID      int64    `json:"related_issue_id,omitempty"`
	Milestone           string   `json:"milestone,omitempty"`
	LockReason          string   `json:"lock_reason,omitempty"`
	Changes             []string `json:"changes,omitempty"`
}

// IssueLifecycleChangedEventID is the decimal ID of the GitHub issue event the
// occurrence reports. It is distinct for every transition, so closing and
// reopening an issue repeatedly yields a new ID each time.
func IssueLifecycleChangedEventID(issueEventID int64) string {
	return strconv.FormatInt(issueEventID, 10)
}

// IssueOpenedEventID identifies the creation of an issue, which has no issue
// event of its own.
func IssueOpenedEventID(issueID int64) string {
	return "issue-opened:" + strconv.FormatInt(issueID, 10)
}

// IssueCommentEventID identifies the creation of a comment.
func IssueCommentEventID(commentID int64) string {
	return "issue-comment:" + strconv.FormatInt(commentID, 10)
}

// IssueCommentEditedEventID identifies one edit of a comment by the moment the
// comment was last updated.
func IssueCommentEditedEventID(commentID int64, updatedAt time.Time) string {
	return fmt.Sprintf("issue-comment-edited:%d:%d", commentID, updatedAt.Unix())
}

// NewIssueLifecycleChangedOccurrence builds the occurrence for one issue event.
func NewIssueLifecycleChangedOccurrence(issueEventID int64, data IssueLifecycleChangedData, at time.Time) events.Occurrence {
	return NewIssueLifecycleChangedOccurrenceWithID(IssueLifecycleChangedEventID(issueEventID), data, at)
}

// NewIssueLifecycleChangedOccurrenceWithID builds an occurrence whose
// identity is not an issue event ID, such as a creation, a comment or a change
// observed by comparing an issue with its earlier state.
func NewIssueLifecycleChangedOccurrenceWithID(eventID string, data IssueLifecycleChangedData, at time.Time) events.Occurrence {
	return events.Occurrence{
		EventID:   eventID,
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
	// Its arguments and payload are those of the hosted server's event of the
	// same name, whose action list it extends.
	IssueLifecycleChangedContract = events.MustContract(events.Definition{
		Name:  EventIssueLifecycleChange,
		Title: "Issue lifecycle changed",
		Description: "Lifecycle changes of the issues in a repository, or of one issue when issue_number is set: " +
			"opened, edited, closed, reopened, labels, assignees, milestones, locking, comments, issue type, issue field values, " +
			"native status, transfers, sub-issues and blocked-by links. Pull requests are not reported.",
		InputSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"owner": withMCPHeader(stringSchema("Repository owner"), "owner"),
				"repo":  withMCPHeader(stringSchema("Repository name"), "repo"),
				"issue_number": {
					Type:        "integer",
					Minimum:     new(float64(1)),
					Description: "Omit to receive every issue in the repository",
				},
			},
			"owner", "repo",
		),
		PayloadSchema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"owner":        {Type: "string"},
				"repo":         {Type: "string"},
				"issue_number": {Type: "integer"},
				"issue_id":     {Type: "integer"},
				"action": {
					Type:        "string",
					Description: "What happened to the issue",
					Enum:        stringsToAny(issueLifecycleActions),
				},
				"state_reason":           {Type: "string"},
				"label":                  {Type: "string"},
				"assignee_id":            {Type: "integer"},
				"comment_id":             {Type: "integer"},
				"issue_type":             {Type: "string"},
				"issue_type_id":          {Type: "integer"},
				"previous_issue_type":    {Type: "string"},
				"previous_issue_type_id": {Type: "integer"},
				"field_id":               {Type: "integer"},
				"operation":              {Type: "string"},
				"status":                 {Type: "string"},
				"status_id":              {Type: "integer"},
				"previous_status":        {Type: "string"},
				"previous_status_id":     {Type: "integer"},
				"category":               {Type: "string"},
				"related_issue_number":   {Type: "integer"},
				"related_issue_id":       {Type: "integer"},
				"milestone":              {Type: "string"},
				"lock_reason":            {Type: "string"},
				"changes": {
					Type:  "array",
					Items: &jsonschema.Schema{Type: "string"},
				},
			},
			Required: []string{"owner", "repo", "issue_id", "action"},
		},
	}, func(a IssueLifecycleChangedArgs) (IssueLifecycleChangedArgs, error) {
		if err := validateEventRepository(a.Owner, a.Repo); err != nil {
			return a, err
		}
		if a.IssueNumber < 0 {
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

// withMCPHeader marks a property to be mirrored in a request header, as the
// hosted server's schemas do for the arguments that route a request.
func withMCPHeader(schema *jsonschema.Schema, header string) *jsonschema.Schema {
	schema.Extra = map[string]any{"x-mcp-header": header}
	return schema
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
