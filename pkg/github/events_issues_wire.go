package github

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

// issueWire is the part of an issue the issue pollers read. They decode the
// REST response themselves because the go-github types lack the status and
// the newer issue events.
type issueWire struct {
	ID          int64           `json:"id"`
	Number      int             `json:"number"`
	State       string          `json:"state"`
	StateReason string          `json:"state_reason"`
	Body        string          `json:"body"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
	PullRequest json.RawMessage `json:"pull_request"`
	Status      *struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		Category string `json:"category"`
	} `json:"status"`
	SubIssuesSummary *struct {
		Total int `json:"total"`
	} `json:"sub_issues_summary"`
}

// isPullRequest reports whether the issue is a pull request, which shares the
// number space and the endpoints of issues.
func (i *issueWire) isPullRequest() bool {
	return i != nil && len(i.PullRequest) > 0 && string(i.PullRequest) != "null"
}

func (i *issueWire) subIssueCount() int {
	if i.SubIssuesSummary == nil {
		return 0
	}
	return i.SubIssuesSummary.Total
}

type issueTypeWire struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type issueRefWire struct {
	Number     int `json:"number"`
	Repository *struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

// issueEventWire is an entry of the issue events list. The list serves a
// single issue and a whole repository alike; only the latter repeats the issue
// with each event, which is how it attributes them.
type issueEventWire struct {
	ID          int64     `json:"id"`
	Event       string    `json:"event"`
	CreatedAt   time.Time `json:"created_at"`
	StateReason string    `json:"state_reason"`
	LockReason  string    `json:"lock_reason"`
	Label       *struct {
		Name string `json:"name"`
	} `json:"label"`
	Assignee *struct {
		ID int64 `json:"id"`
	} `json:"assignee"`
	Milestone *struct {
		Title string `json:"title"`
	} `json:"milestone"`
	IssueType     *issueTypeWire `json:"issue_type"`
	PrevIssueType *issueTypeWire `json:"prev_issue_type"`
	SubIssue      *issueRefWire  `json:"sub_issue"`
	ParentIssue   *issueRefWire  `json:"parent_issue"`
	BlockedBy     *issueRefWire  `json:"blocked_by"`
	Blocking      *issueRefWire  `json:"blocking"`
	Issue         *issueWire     `json:"issue"`
}

// issueEventData maps an issue event to the contract's payload. Events outside
// the lifecycle the contract describes, such as subscriptions, mentions,
// cross-references and project changes, are not reported. owner and repo are
// the lower-case repository the event was read from.
func issueEventData(ev *issueEventWire, owner, repo string) (IssueLifecycleChangedData, bool) {
	data := IssueLifecycleChangedData{Owner: owner, Repo: repo}
	switch ev.Event {
	case "closed":
		data.Action = IssueActionClosed
		data.StateReason = closedReason(ev)
	case "reopened":
		data.Action = IssueActionReopened
	case "labeled", "unlabeled":
		data.Action = ev.Event
		if ev.Label != nil {
			data.Label = ev.Label.Name
		}
	case "assigned", "unassigned":
		data.Action = ev.Event
		if ev.Assignee != nil {
			data.AssigneeID = ev.Assignee.ID
		}
	case "milestoned", "demilestoned":
		data.Action = ev.Event
		if ev.Milestone != nil {
			data.Milestone = ev.Milestone.Title
		}
	case "renamed":
		data.Action, data.Changes = IssueActionEdited, []string{"title"}
	case "locked":
		data.Action, data.LockReason = IssueActionLocked, ev.LockReason
	case "unlocked", "pinned", "unpinned", "marked_as_duplicate", "unmarked_as_duplicate", "converted_to_discussion":
		data.Action = ev.Event
	case "transferred":
		data.Action = IssueActionTransferredIn
	case "issue_type_added", "issue_type_changed", "issue_type_removed":
		data.Action = IssueActionTyped
		if ev.Event == "issue_type_removed" {
			data.Action = IssueActionUntyped
		}
		if ev.IssueType != nil {
			data.IssueType, data.IssueTypeID = ev.IssueType.Name, ev.IssueType.ID
		}
		if ev.PrevIssueType != nil {
			data.PreviousIssueType, data.PreviousIssueTypeID = ev.PrevIssueType.Name, ev.PrevIssueType.ID
		}
	case "sub_issue_added", "sub_issue_removed":
		data.Action = ev.Event
		data.RelatedIssueNumber = sameRepositoryNumber(ev.SubIssue, owner, repo)
	case "parent_issue_added", "parent_issue_removed":
		data.Action = ev.Event
		data.RelatedIssueNumber = sameRepositoryNumber(ev.ParentIssue, owner, repo)
	case "blocked_by_added", "blocked_by_removed":
		data.Action = ev.Event
		data.RelatedIssueNumber = sameRepositoryNumber(ev.BlockedBy, owner, repo)
	case "blocking_added", "blocking_removed":
		data.Action = ev.Event
		data.RelatedIssueNumber = sameRepositoryNumber(ev.Blocking, owner, repo)
	default:
		return IssueLifecycleChangedData{}, false
	}
	return data, true
}

// closedReason is why the issue was closed: the event's own state reason, and
// for events that do not carry one, the issue's current one while it is closed.
// The latter can be stale for an event that is not the issue's latest.
func closedReason(ev *issueEventWire) string {
	if ev.StateReason != "" {
		return ev.StateReason
	}
	if ev.Issue != nil && ev.Issue.State == "closed" {
		return ev.Issue.StateReason
	}
	return ""
}

// sameRepositoryNumber is the number of a linked issue, only when it is in the
// repository being watched: the caller was checked for access to that
// repository, not to the other one.
func sameRepositoryNumber(ref *issueRefWire, owner, repo string) int {
	if ref == nil || ref.Repository == nil || !strings.EqualFold(ref.Repository.FullName, owner+"/"+repo) {
		return 0
	}
	return ref.Number
}

// issueDigest is a short stable fingerprint of a value, kept in a cursor to notice
// that the value has changed without keeping it.
func issueDigest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:8])
}
