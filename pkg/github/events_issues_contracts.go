package github

import (
	"fmt"
	"strconv"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/google/jsonschema-go/jsonschema"
)

// EventIssueLifecycleChange is the name of the event an issue's lifecycle
// transitions are reported as. Like every event's definition, payload and event
// identifier, it is client-facing contract: any backend must produce its
// occurrences exactly as the constructors in this file do.
const EventIssueLifecycleChange = "issues.lifecycle.changed"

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

// IssueLifecycleChangedArgs are the subscription arguments of
// issues.lifecycle.changed: a repository, and optionally the one issue to watch
// in it. Without IssueNumber every issue of the repository is watched. Pull
// requests are not issues for this purpose and cannot be subscribed to.
type IssueLifecycleChangedArgs struct {
	Owner       string `json:"owner"`
	Repo        string `json:"repo"`
	IssueNumber int    `json:"issue_number,omitempty"`
}

// listsRepository reports a subscription to every issue of the repository,
// which reads what list_issues lists.
func (a IssueLifecycleChangedArgs) listsRepository() bool { return a.IssueNumber == 0 }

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
