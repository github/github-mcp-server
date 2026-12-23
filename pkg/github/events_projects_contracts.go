package github

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/google/jsonschema-go/jsonschema"
)

// Event type names for Projects v2. Like the other events, their definitions,
// payloads and event identifiers are the client-facing contract that any
// backend must honour.
const (
	// EventProjectsV2LifecycleChanged reports project, item and field changes
	// of one project. Its definition is shared with other deployments of the
	// events, so that a client sees one contract wherever it connects.
	EventProjectsV2LifecycleChanged = "projects_v2.lifecycle.changed"
	// EventProjectsV2ItemChanged refines the item_updated action of
	// EventProjectsV2LifecycleChanged into what happened to the item.
	EventProjectsV2ItemChanged = "projects_v2.item.changed"
	// EventProjectsV2StatusUpdateChanged reports status updates posted to a
	// project.
	EventProjectsV2StatusUpdateChanged = "projects_v2.status_update.changed"
)

// Actions reported by projects_v2.lifecycle.changed.
const (
	ProjectActionCreated      = "created"
	ProjectActionEdited       = "edited"
	ProjectActionClosed       = "closed"
	ProjectActionReopened     = "reopened"
	ProjectActionRemoved      = "removed"
	ProjectActionRestored     = "restored"
	ProjectActionItemAdded    = "item_added"
	ProjectActionItemUpdated  = "item_updated"
	ProjectActionItemRemoved  = "item_removed"
	ProjectActionFieldSet     = "field_set"
	ProjectActionFieldChanged = "field_changed"
	ProjectActionFieldCleared = "field_cleared"
)

// Actions reported by projects_v2.item.changed.
const (
	ProjectItemActionArchived  = "archived"
	ProjectItemActionRestored  = "restored"
	ProjectItemActionConverted = "converted"
	ProjectItemActionReordered = "reordered"
)

// Actions reported by projects_v2.status_update.changed.
const (
	ProjectStatusUpdateActionCreated = "created"
	ProjectStatusUpdateActionEdited  = "edited"
	ProjectStatusUpdateActionDeleted = "deleted"
)

// maxProjectNumber is the largest project number the contracts accept, the
// largest value of the GraphQL Int the number is read with.
const maxProjectNumber = 2147483647

// ProjectsV2Args are the subscription arguments of every Projects v2 event:
// the one user or organization project to watch.
type ProjectsV2Args struct {
	Owner         string `json:"owner"`
	ProjectNumber int    `json:"project_number"`
}

// ProjectLifecycleChangedData is the payload of projects_v2.lifecycle.changed.
// IDs are database IDs, the ones the projects tools take. Item and field
// actions carry ItemID, and field actions also FieldID and IsStatus, which is
// true for the single-select field named Status. Field values, linked issue and
// pull request content, draft text and actors are never included: a project
// reader may be unable to read the content behind an item.
type ProjectLifecycleChangedData struct {
	ProjectID uint64 `json:"project_id"`
	Action    string `json:"action"`
	ItemID    uint64 `json:"item_id,omitempty"`
	FieldID   uint64 `json:"field_id,omitempty"`
	IsStatus  *bool  `json:"is_status,omitempty"`
}

// ProjectItemChangedData is the payload of projects_v2.item.changed.
type ProjectItemChangedData struct {
	ProjectID uint64 `json:"project_id"`
	ItemID    uint64 `json:"item_id"`
	Action    string `json:"action"`
}

// ProjectStatusUpdateChangedData is the payload of
// projects_v2.status_update.changed. StatusUpdateID is the node ID the
// projects tools take, and Status is the update's status, the only part of it
// that is neither free text nor an actor.
type ProjectStatusUpdateChangedData struct {
	ProjectID      uint64 `json:"project_id"`
	StatusUpdateID string `json:"status_update_id"`
	Action         string `json:"action"`
	Status         string `json:"status,omitempty"`
}

// Project status update statuses, as the GraphQL API names them.
var projectStatusUpdateStatuses = []string{"INACTIVE", "ON_TRACK", "AT_RISK", "OFF_TRACK", "COMPLETE"}

// ProjectEventID builds an event identifier from what an occurrence reports:
// the project, a tag naming the kind of change, the objects it concerns and the
// source timestamp of the change. Pollers derive it from the API's own data,
// so the same change has the same identifier however and whenever it is read.
func ProjectEventID(projectID uint64, tag string, parts ...string) string {
	return "projects-v2:" + strconv.FormatUint(projectID, 10) + ":" + tag + ":" + strings.Join(parts, ":")
}

// projectEventTime is the unix second in a project event identifier.
func projectEventTime(at time.Time) string {
	return strconv.FormatInt(at.Unix(), 10)
}

// NewProjectLifecycleOccurrence builds the occurrence for one lifecycle change.
func NewProjectLifecycleOccurrence(id string, data ProjectLifecycleChangedData, at time.Time) events.Occurrence {
	return events.Occurrence{EventID: id, Name: EventProjectsV2LifecycleChanged, Timestamp: at.UTC(), Data: data}
}

// NewProjectItemOccurrence builds the occurrence for one item change.
func NewProjectItemOccurrence(id string, data ProjectItemChangedData, at time.Time) events.Occurrence {
	return events.Occurrence{EventID: id, Name: EventProjectsV2ItemChanged, Timestamp: at.UTC(), Data: data}
}

// NewProjectStatusUpdateOccurrence builds the occurrence for one status update
// change.
func NewProjectStatusUpdateOccurrence(id string, data ProjectStatusUpdateChangedData, at time.Time) events.Occurrence {
	return events.Occurrence{EventID: id, Name: EventProjectsV2StatusUpdateChanged, Timestamp: at.UTC(), Data: data}
}

// projectsV2InputSchema is shared by every Projects v2 event. Its definition,
// including the Mcp-Param header annotation of owner, is the one every
// deployment of the events serves.
const projectsV2InputSchema = `{
	"type":"object","additionalProperties":false,"required":["owner","project_number"],
	"properties":{
		"owner":{"type":"string","minLength":1,"x-mcp-header":"owner"},
		"project_number":{"type":"integer","minimum":1,"maximum":2147483647}
	}
}`

const projectLifecyclePayloadSchema = `{
	"type":"object","additionalProperties":false,"required":["project_id","action"],
	"properties":{
		"project_id":{"type":"integer","minimum":1},
		"action":{"enum":["created","edited","closed","reopened","removed","restored","item_added","item_updated","item_removed","field_set","field_changed","field_cleared"]},
		"item_id":{"type":"integer","minimum":1},
		"field_id":{"type":"integer","minimum":1},
		"is_status":{"type":"boolean"}
	}
}`

const projectItemPayloadSchema = `{
	"type":"object","additionalProperties":false,"required":["project_id","item_id","action"],
	"properties":{
		"project_id":{"type":"integer","minimum":1},
		"item_id":{"type":"integer","minimum":1},
		"action":{"enum":["archived","restored","converted","reordered"]}
	}
}`

const projectStatusUpdatePayloadSchema = `{
	"type":"object","additionalProperties":false,"required":["project_id","status_update_id","action"],
	"properties":{
		"project_id":{"type":"integer","minimum":1},
		"status_update_id":{"type":"string","minLength":1},
		"action":{"enum":["created","edited","deleted"]},
		"status":{"enum":["INACTIVE","ON_TRACK","AT_RISK","OFF_TRACK","COMPLETE"]}
	}
}`

func mustProjectSchema(raw string) *jsonschema.Schema {
	var schema jsonschema.Schema
	if err := json.Unmarshal([]byte(raw), &schema); err != nil {
		panic(fmt.Sprintf("invalid Projects v2 event schema: %v", err))
	}
	return &schema
}

var (
	// ProjectsV2LifecycleChangedContract is the contract of
	// projects_v2.lifecycle.changed. item_updated covers an item being archived,
	// restored, converted from a draft or reordered; projects_v2.item.changed
	// says which.
	ProjectsV2LifecycleChangedContract = events.MustContract(events.Definition{
		Name:          EventProjectsV2LifecycleChanged,
		Description:   "Project, item and field changes for one readable user or organization project. Field changes identify the field, not its values.",
		InputSchema:   mustProjectSchema(projectsV2InputSchema),
		PayloadSchema: mustProjectSchema(projectLifecyclePayloadSchema),
	}, normalizeProjectsV2Args)

	// ProjectsV2ItemChangedContract is the contract of projects_v2.item.changed.
	ProjectsV2ItemChangedContract = events.MustContract(events.Definition{
		Name:          EventProjectsV2ItemChanged,
		Title:         "Project item changed",
		Description:   "A project item was archived, restored, converted from a draft issue or moved to another position. Each is also reported as item_updated by projects_v2.lifecycle.changed.",
		InputSchema:   mustProjectSchema(projectsV2InputSchema),
		PayloadSchema: mustProjectSchema(projectItemPayloadSchema),
	}, normalizeProjectsV2Args)

	// ProjectsV2StatusUpdateChangedContract is the contract of
	// projects_v2.status_update.changed.
	ProjectsV2StatusUpdateChangedContract = events.MustContract(events.Definition{
		Name:          EventProjectsV2StatusUpdateChanged,
		Title:         "Project status update changed",
		Description:   "A status update was posted to, edited on or deleted from one readable user or organization project. Only the status is reported, not the text.",
		InputSchema:   mustProjectSchema(projectsV2InputSchema),
		PayloadSchema: mustProjectSchema(projectStatusUpdatePayloadSchema),
	}, normalizeProjectsV2Args)
)

// normalizeProjectsV2Args lower-cases the owner, whose login is not case
// sensitive, so that equivalent subscriptions share a key and their upstream
// reads.
func normalizeProjectsV2Args(a ProjectsV2Args) (ProjectsV2Args, error) {
	if a.Owner == "" {
		return a, fmt.Errorf("owner is required")
	}
	if err := ValidateRepositoryIdentifier(a.Owner); err != nil {
		return a, fmt.Errorf("invalid owner: %w", err)
	}
	if a.ProjectNumber < 1 || a.ProjectNumber > maxProjectNumber {
		return a, fmt.Errorf("project_number must be between 1 and %d", maxProjectNumber)
	}
	a.Owner = strings.ToLower(a.Owner)
	return a, nil
}
