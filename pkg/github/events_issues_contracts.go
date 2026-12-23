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
	// IssueLifecycleChangedContract is the contract of issues.lifecycle.changed.
	IssueLifecycleChangedContract = events.MustContract(events.Definition{
		Name:        EventIssueLifecycleChange,
		Title:       "Issue lifecycle changed",
		Description: "An issue was closed, reopened, labeled, unlabeled, assigned or unassigned. Pull requests are not reported.",
		InputSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"owner":        withMCPHeader(stringSchema("Repository owner"), "owner"),
				"repo":         withMCPHeader(stringSchema("Repository name"), "repo"),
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
