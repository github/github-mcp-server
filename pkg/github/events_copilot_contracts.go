package github

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/google/jsonschema-go/jsonschema"
)

// Copilot event types offered by the events extension. As with the other
// events, the definitions, payloads and event identifiers here are the
// client-facing contract that any backend must honour.
//
// The task and session events describe one Copilot cloud agent task, which is
// not the same thing as its sessions: a session can end, or wait for a user,
// while the task goes on, and a task can be idle without being finished. Each
// event therefore reports exactly one of those, and states are passed through
// as the API reports them rather than interpreted.
const (
	// EventCopilotTaskUpdated reports every observed change of a task's state.
	EventCopilotTaskUpdated = "copilot.task.updated"
	// EventCopilotTaskCompleted reports a task reaching a terminal state.
	EventCopilotTaskCompleted = "copilot.task.completed"
	// EventCopilotTaskPullRequestOpened reports a pull request appearing among
	// a task's artifacts.
	EventCopilotTaskPullRequestOpened = "copilot.task.pull_request_opened"
	// EventCopilotSessionActivity reports a session starting or failing.
	EventCopilotSessionActivity = "copilot.session.activity"
	// EventCopilotSessionCompleted reports a session of a task reaching a
	// terminal state.
	EventCopilotSessionCompleted = "copilot.session.completed"
	// EventCopilotIssuePullRequestOpened reports the Copilot coding agent
	// opening a pull request that references an issue.
	EventCopilotIssuePullRequestOpened = "copilot.issue.pull_request_opened"
	// EventCopilotCodeReviewCompleted reports a Copilot code review arriving on
	// a pull request.
	EventCopilotCodeReviewCompleted = "copilot.code_review.completed"
	// EventCopilotAutomationCreated reports a new Copilot automation in a
	// repository.
	EventCopilotAutomationCreated = "copilot.automation.created"
	// EventCopilotAutomationChanged reports an edit to, or the deletion of, one
	// Copilot automation.
	EventCopilotAutomationChanged = "copilot.automation.changed"
)

// Task and session states reported by the agent tasks API.
const (
	CopilotStateQueued         = "queued"
	CopilotStateInProgress     = "in_progress"
	CopilotStateWaitingForUser = "waiting_for_user"
	CopilotStateIdle           = "idle"
	CopilotStateCompleted      = "completed"
	CopilotStateFailed         = "failed"
	CopilotStateTimedOut       = "timed_out"
	CopilotStateCancelled      = "cancelled"
)

// Activities reported by copilot.session.activity.
const (
	CopilotActivityStarted   = "started"
	CopilotActivityTurnEnded = "turn_ended"
	CopilotActivityFailed    = "failed"
)

// Actions reported by copilot.automation.changed. An edit is reported with the
// change type of the automation revision it created, which is "edited" today.
const CopilotAutomationDeleted = "deleted"

// isTerminalCopilotState reports whether no further work is expected without a
// new request: the task or session has finished, failed, timed out or been
// cancelled. Idle and waiting_for_user are deliberately not terminal: they mean
// the agent is paused until someone responds, and archiving is not a state at
// all (the API reports it as a separate archived_at time). The API spells the
// last state "cancelled"; the American spelling and any letter case are
// accepted so that a change of spelling cannot hide a cancellation.
func isTerminalCopilotState(state string) bool {
	switch strings.ToLower(state) {
	case CopilotStateCompleted, CopilotStateFailed, CopilotStateTimedOut, CopilotStateCancelled, "canceled":
		return true
	}
	return false
}

var copilotSessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// CopilotTaskArgs are the subscription arguments of the task events: the exact
// task to watch, as returned by get_copilot_task_status or run_automation.
type CopilotTaskArgs struct {
	TaskID string `json:"task_id"`
}

// CopilotSessionActivityArgs are the subscription arguments of
// copilot.session.activity: one exact session of a task.
type CopilotSessionActivityArgs struct {
	TaskID    string `json:"task_id"`
	SessionID string `json:"session_id"`
}

// CopilotIssuePullRequestOpenedArgs are the subscription arguments of
// copilot.issue.pull_request_opened.
type CopilotIssuePullRequestOpenedArgs struct {
	Owner       string `json:"owner"`
	Repo        string `json:"repo"`
	IssueNumber int    `json:"issue_number"`
}

// CopilotCodeReviewCompletedArgs are the subscription arguments of
// copilot.code_review.completed.
type CopilotCodeReviewCompletedArgs struct {
	Owner      string `json:"owner"`
	Repo       string `json:"repo"`
	PullNumber int    `json:"pull_number"`
}

// CopilotAutomationCreatedArgs are the subscription arguments of
// copilot.automation.created.
type CopilotAutomationCreatedArgs struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
}

// CopilotAutomationChangedArgs are the subscription arguments of
// copilot.automation.changed: the one automation to watch.
type CopilotAutomationChangedArgs struct {
	Owner        string `json:"owner"`
	Repo         string `json:"repo"`
	AutomationID string `json:"automation_id"`
}

// CopilotTaskUpdatedData is the payload of copilot.task.updated: the task, the
// state it reported and whether it is archived.
type CopilotTaskUpdatedData struct {
	TaskID   string `json:"task_id"`
	State    string `json:"state"`
	Archived bool   `json:"archived"`
}

// CopilotTaskCompletedData is the payload of copilot.task.completed: the task
// and the terminal state it reported.
type CopilotTaskCompletedData struct {
	TaskID string `json:"task_id"`
	State  string `json:"state"`
}

// CopilotSessionCompletedData is the payload of copilot.session.completed.
type CopilotSessionCompletedData struct {
	TaskID    string `json:"task_id"`
	SessionID string `json:"session_id"`
	State     string `json:"state"`
}

// CopilotSessionActivityData is the payload of copilot.session.activity.
type CopilotSessionActivityData struct {
	SessionID string `json:"session_id"`
	Activity  string `json:"activity"`
}

// CopilotTaskPullRequestOpenedData is the payload of
// copilot.task.pull_request_opened. The identifiers are the ones the task's
// artifact carries: the pull request's database ID and its GraphQL node ID.
type CopilotTaskPullRequestOpenedData struct {
	TaskID            string `json:"task_id"`
	PullRequestID     int64  `json:"pull_request_id"`
	PullRequestNodeID string `json:"pull_request_node_id,omitempty"`
}

// CopilotIssuePullRequestOpenedData is the payload of
// copilot.issue.pull_request_opened.
type CopilotIssuePullRequestOpenedData struct {
	IssueNumber int `json:"issue_number"`
	PullNumber  int `json:"pull_number"`
}

// CopilotCodeReviewCompletedData is the payload of copilot.code_review.completed.
type CopilotCodeReviewCompletedData struct {
	PullNumber int    `json:"pull_number"`
	ReviewID   int64  `json:"review_id"`
	State      string `json:"state"`
}

// CopilotAutomationCreatedData is the payload of copilot.automation.created.
type CopilotAutomationCreatedData struct {
	AutomationID string `json:"automation_id"`
}

// CopilotAutomationChangedData is the payload of copilot.automation.changed.
// RevisionNumber is set for edits and absent for a deletion.
type CopilotAutomationChangedData struct {
	AutomationID   string `json:"automation_id"`
	Action         string `json:"action"`
	RevisionNumber int    `json:"revision_number,omitempty"`
}

func copilotTimestamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// CopilotTaskEventID identifies one state a task reached and when the API last
// updated it, shared by copilot.task.updated and copilot.task.completed.
func CopilotTaskEventID(taskID, state string, at time.Time) string {
	return fmt.Sprintf("%s:task:%s:%s", taskID, state, copilotTimestamp(at))
}

// CopilotTaskArchiveEventID identifies a task being archived or restored while
// its state stayed the same, so it cannot collide with the event of the state.
func CopilotTaskArchiveEventID(taskID, state string, at time.Time, archived bool) string {
	suffix := "unarchived"
	if archived {
		suffix = "archived"
	}
	return CopilotTaskEventID(taskID, state, at) + ":" + suffix
}

// CopilotSessionCompletedEventID identifies one terminal state of a session.
func CopilotSessionCompletedEventID(taskID, sessionID, state string, at time.Time) string {
	return fmt.Sprintf("%s:session:%s:%s:%s", taskID, sessionID, state, copilotTimestamp(at))
}

// CopilotSessionActivityEventID identifies one activity of a session.
func CopilotSessionActivityEventID(sessionID, activity string, at time.Time) string {
	return fmt.Sprintf("%s:activity:%s:%s", sessionID, activity, copilotTimestamp(at))
}

// CopilotTaskPullRequestEventID identifies a pull request among a task's
// artifacts.
func CopilotTaskPullRequestEventID(taskID string, pullRequestID int64) string {
	return fmt.Sprintf("%s:pull:%d", taskID, pullRequestID)
}

// CopilotIssuePullRequestEventID identifies a pull request opened for an issue.
func CopilotIssuePullRequestEventID(owner, repo string, issueNumber, pullNumber int) string {
	return fmt.Sprintf("copilot-pr:%s/%s#%d:%d", strings.ToLower(owner), strings.ToLower(repo), issueNumber, pullNumber)
}

// CopilotCodeReviewEventID identifies a Copilot review by its GitHub review ID.
func CopilotCodeReviewEventID(reviewID int64) string {
	return "copilot-review:" + strconv.FormatInt(reviewID, 10)
}

// CopilotAutomationCreatedEventID identifies a created automation.
func CopilotAutomationCreatedEventID(automationID string) string {
	return "automation:" + automationID + ":created"
}

// CopilotAutomationRevisionEventID identifies one edit by its revision number.
func CopilotAutomationRevisionEventID(automationID string, revision int) string {
	return fmt.Sprintf("automation:%s:revision:%d", automationID, revision)
}

// CopilotAutomationDeletedEventID identifies the deletion of an automation.
func CopilotAutomationDeletedEventID(automationID string) string {
	return "automation:" + automationID + ":deleted"
}

func newCopilotOccurrence(name, eventID string, at time.Time, data any) events.Occurrence {
	return events.Occurrence{EventID: eventID, Name: name, Timestamp: at.UTC(), Data: data}
}

// copilotEventDefinitions are registered with the events registry alongside the
// core definitions. Each is gated by a read tool of the data it reports, so the
// events follow the same toolset, read-only, allowlist, exclusion and scope
// rules as the tools that read it, and are offered to read-only connections.
var copilotEventDefinitions = []eventDefinition{
	{contract: CopilotTaskUpdatedContract, reader: "get_copilot_task_status"},
	{contract: CopilotTaskCompletedContract, reader: "get_copilot_task_status"},
	{contract: CopilotTaskPullRequestOpenedContract, reader: "get_copilot_task_status"},
	{contract: CopilotSessionActivityContract, reader: "get_copilot_task_status"},
	{contract: CopilotSessionCompletedContract, reader: "get_copilot_task_status"},
	{contract: CopilotAutomationCreatedContract, reader: "list_automations"},
	{contract: CopilotAutomationChangedContract, reader: "get_automation"},
	// No tool reads an issue's timeline or a pull request's reviews as such, so
	// each event is gated by the read tool of the issue or pull request it
	// follows (the same reader the issue lifecycle event uses). Both read data
	// that lockdown mode restricts by author, and the pollers cannot apply that
	// filter, so lockdown connections do not get them.
	{contract: CopilotIssuePullRequestOpenedContract, reader: "issue_read", withheldInLockdown: true},
	{contract: CopilotCodeReviewCompletedContract, reader: "pull_request_read", withheldInLockdown: true},
}

func init() {
	eventDefinitions = append(eventDefinitions, copilotEventDefinitions...)
}

// withMCPHeader marks a schema property for mirroring into an HTTP header, so a
// front end can route a poll without parsing its body.
func withMCPHeader(schema *jsonschema.Schema, header string) *jsonschema.Schema {
	schema.Extra = map[string]any{"x-mcp-header": header}
	return schema
}

func repositoryProperties() map[string]*jsonschema.Schema {
	return map[string]*jsonschema.Schema{
		"owner": withMCPHeader(stringSchema("Repository owner"), "owner"),
		"repo":  withMCPHeader(stringSchema("Repository name"), "repo"),
	}
}

func uuidSchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Format: "uuid", Description: description}
}

func normalizeCopilotTaskID(taskID string) (string, error) {
	if !copilotTaskIDPattern.MatchString(taskID) {
		return "", fmt.Errorf("task_id must be a hyphenated UUID")
	}
	taskID = strings.ToLower(taskID)
	if taskID == "00000000-0000-0000-0000-000000000000" {
		return "", fmt.Errorf("task_id must not be the nil UUID")
	}
	return taskID, nil
}

var (
	// CopilotTaskCompletedContract is the contract of copilot.task.completed.
	CopilotTaskCompletedContract = events.MustContract(events.Definition{
		Name:        EventCopilotTaskCompleted,
		Description: "Fires when the Copilot task itself reaches a terminal state; a session ending does not imply the task ended.",
		InputSchema: objectSchema(
			map[string]*jsonschema.Schema{"task_id": uuidSchema("Exact task UUID, matching get_copilot_task_status")},
			"task_id",
		),
		PayloadSchema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"task_id": {Type: "string"},
				"state":   {Type: "string"},
			},
			Required: []string{"task_id", "state"},
		},
	}, normalizeCopilotTaskArgs)

	// CopilotSessionCompletedContract is the contract of copilot.session.completed.
	CopilotSessionCompletedContract = events.MustContract(events.Definition{
		Name:        EventCopilotSessionCompleted,
		Description: "Fires when a session belonging to a Copilot task reaches a terminal state.",
		InputSchema: objectSchema(
			map[string]*jsonschema.Schema{"task_id": uuidSchema("Exact task UUID, matching get_copilot_task_status")},
			"task_id",
		),
		PayloadSchema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"task_id":    {Type: "string"},
				"session_id": {Type: "string"},
				"state":      {Type: "string"},
			},
			Required: []string{"task_id", "session_id", "state"},
		},
	}, normalizeCopilotTaskArgs)

	// CopilotSessionActivityContract is the contract of copilot.session.activity.
	CopilotSessionActivityContract = events.MustContract(events.Definition{
		Name: EventCopilotSessionActivity,
		Description: "Activity of one session of a Copilot task. A turn ending or failing is not a task or session completion verdict. " +
			"Polling the REST API reports started and failed; it cannot observe turn_ended.",
		InputSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"task_id":    uuidSchema(""),
				"session_id": {Type: "string"},
			},
			"task_id", "session_id",
		),
		PayloadSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"session_id": {Type: "string"},
				"activity":   {Enum: stringsToAny([]string{CopilotActivityStarted, CopilotActivityTurnEnded, CopilotActivityFailed})},
			},
			"session_id", "activity",
		),
	}, func(a CopilotSessionActivityArgs) (CopilotSessionActivityArgs, error) {
		taskID, err := normalizeCopilotTaskID(a.TaskID)
		if err != nil {
			return a, err
		}
		if !copilotSessionIDPattern.MatchString(a.SessionID) {
			return a, fmt.Errorf("session_id must be 1 to 128 letters, digits, dots, dashes or underscores")
		}
		a.TaskID = taskID
		return a, nil
	})

	// CopilotTaskUpdatedContract is the contract of copilot.task.updated.
	CopilotTaskUpdatedContract = events.MustContract(events.Definition{
		Name:  EventCopilotTaskUpdated,
		Title: "Copilot task state changed",
		Description: "The state of a Copilot task changed, or the task was archived or restored, as the agent tasks API reports it: queued, in_progress, waiting_for_user, idle, completed, failed, timed_out or cancelled. " +
			"idle and waiting_for_user mean the agent is paused for a person, not that the task is done; use copilot.task.completed for a terminal state. " +
			"Archiving is not a state and not a completion: the state stays as it was and archived turns true. " +
			"The state is sampled when polled, so a short-lived state between two polls can be missed.",
		InputSchema: objectSchema(
			map[string]*jsonschema.Schema{"task_id": uuidSchema("Exact task UUID, matching get_copilot_task_status or the task_id returned by run_automation")},
			"task_id",
		),
		PayloadSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"task_id":  stringSchema("ID of the task"),
				"state":    stringSchema("State the task reported"),
				"archived": {Type: "boolean", Description: "Whether the task is archived"},
			},
			"task_id", "state", "archived",
		),
	}, normalizeCopilotTaskArgs)

	// CopilotTaskPullRequestOpenedContract is the contract of
	// copilot.task.pull_request_opened.
	CopilotTaskPullRequestOpenedContract = events.MustContract(events.Definition{
		Name:        EventCopilotTaskPullRequestOpened,
		Title:       "Copilot task opened a pull request",
		Description: "A pull request appeared among the artifacts of a Copilot task. The identifiers are those the task reports; the pull request itself is a read away.",
		InputSchema: objectSchema(
			map[string]*jsonschema.Schema{"task_id": uuidSchema("Exact task UUID, matching get_copilot_task_status")},
			"task_id",
		),
		PayloadSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"task_id":              stringSchema("ID of the task"),
				"pull_request_id":      integerSchema("Database ID of the pull request, as the task reports it"),
				"pull_request_node_id": stringSchema("GraphQL node ID of the pull request, when the task reports one"),
			},
			"task_id", "pull_request_id",
		),
	}, normalizeCopilotTaskArgs)

	// CopilotIssuePullRequestOpenedContract is the contract of
	// copilot.issue.pull_request_opened.
	CopilotIssuePullRequestOpenedContract = events.MustContract(events.Definition{
		Name:        EventCopilotIssuePullRequestOpened,
		Title:       "Copilot opened a pull request for an issue",
		Description: "The Copilot coding agent opened a pull request in the same repository that references the issue, such as after assign_copilot_to_issue. Pull requests are not valid targets.",
		InputSchema: objectSchema(
			withProperties(repositoryProperties(), "issue_number", integerSchema("Number of the issue Copilot was assigned to")),
			"owner", "repo", "issue_number",
		),
		PayloadSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"issue_number": integerSchema("Number of the issue"),
				"pull_number":  integerSchema("Number of the pull request Copilot opened"),
			},
			"issue_number", "pull_number",
		),
	}, func(a CopilotIssuePullRequestOpenedArgs) (CopilotIssuePullRequestOpenedArgs, error) {
		if err := validateEventRepository(a.Owner, a.Repo); err != nil {
			return a, err
		}
		if a.IssueNumber < 1 {
			return a, fmt.Errorf("issue_number must be positive")
		}
		return a, nil
	})

	// CopilotCodeReviewCompletedContract is the contract of
	// copilot.code_review.completed.
	CopilotCodeReviewCompletedContract = events.MustContract(events.Definition{
		Name:        EventCopilotCodeReviewCompleted,
		Title:       "Copilot code review completed",
		Description: "Copilot code review submitted a review on the pull request, such as after request_copilot_review. Emitted once per review, so a new review requested later reports again.",
		InputSchema: objectSchema(
			withProperties(repositoryProperties(), "pull_number", integerSchema("Number of the pull request under review")),
			"owner", "repo", "pull_number",
		),
		PayloadSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"pull_number": integerSchema("Number of the pull request"),
				"review_id":   integerSchema("ID of the review Copilot submitted"),
				"state":       stringSchema("Review state, such as COMMENTED"),
			},
			"pull_number", "review_id", "state",
		),
	}, func(a CopilotCodeReviewCompletedArgs) (CopilotCodeReviewCompletedArgs, error) {
		if err := validateEventRepository(a.Owner, a.Repo); err != nil {
			return a, err
		}
		if a.PullNumber < 1 {
			return a, fmt.Errorf("pull_number must be positive")
		}
		return a, nil
	})

	// CopilotAutomationCreatedContract is the contract of
	// copilot.automation.created.
	CopilotAutomationCreatedContract = events.MustContract(events.Definition{
		Name:        EventCopilotAutomationCreated,
		Title:       "Copilot automation created",
		Description: "A Copilot automation visible to you was created in the repository.",
		InputSchema: objectSchema(repositoryProperties(), "owner", "repo"),
		PayloadSchema: objectSchema(
			map[string]*jsonschema.Schema{"automation_id": stringSchema("ID of the new automation")},
			"automation_id",
		),
	}, func(a CopilotAutomationCreatedArgs) (CopilotAutomationCreatedArgs, error) {
		return a, validateAutomationRepository(a.Owner, a.Repo)
	})

	// CopilotAutomationChangedContract is the contract of
	// copilot.automation.changed.
	CopilotAutomationChangedContract = events.MustContract(events.Definition{
		Name:  EventCopilotAutomationChanged,
		Title: "Copilot automation changed",
		Description: "A Copilot automation was edited or deleted. Each edit is its own occurrence, identified by the revision it created; " +
			"a deletion is inferred from the automation no longer being found in a repository that can still be read.",
		InputSchema: objectSchema(
			withProperties(repositoryProperties(), "automation_id", stringSchema("ID of the automation to watch")),
			"owner", "repo", "automation_id",
		),
		PayloadSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"automation_id":   stringSchema("ID of the automation"),
				"action":          stringSchema("What happened: the change type of the revision, such as edited, or deleted"),
				"revision_number": integerSchema("Number of the revision an edit created; absent for a deletion"),
			},
			"automation_id", "action",
		),
	}, func(a CopilotAutomationChangedArgs) (CopilotAutomationChangedArgs, error) {
		if err := validateAutomationRepository(a.Owner, a.Repo); err != nil {
			return a, err
		}
		return a, requireAutomationID(a.AutomationID)
	})
)

func normalizeCopilotTaskArgs(a CopilotTaskArgs) (CopilotTaskArgs, error) {
	taskID, err := normalizeCopilotTaskID(a.TaskID)
	a.TaskID = taskID
	return a, err
}

func validateAutomationRepository(owner, repo string) error {
	if err := validateEventRepository(owner, repo); err != nil {
		return err
	}
	return requireAutomationRepository(owner, repo)
}

func withProperties(base map[string]*jsonschema.Schema, name string, schema *jsonschema.Schema) map[string]*jsonschema.Schema {
	base[name] = schema
	return base
}
