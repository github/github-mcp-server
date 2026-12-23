package github

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
)

func init() {
	registerEventArea(eventArea{
		definitions: []eventDefinition{
			{contract: IssueLifecycleChangedContract, reader: "issue_read", withheldInLockdown: true},
		},
		rest: func(client eventsClientFunc) EventBackends {
			return EventBackends{EventIssueLifecycleChange: {Poller: newRESTIssueLifecyclePoller(client)}}
		},
	})
}

const (
	issueEventsPerPage = 100
	// maxIssueEventPagesPerPoll bounds the API calls one poll spends reading an
	// issue's event history. A longer backlog is drained over successive polls.
	maxIssueEventPagesPerPoll = 5
)

// issueEventsState is the position of an issues.lifecycle.changed
// subscription: the last issue event consumed, and the page of the event list
// it was read from, so a poll resumes near the end of the history instead of
// rereading it. The page is only a hint; the event ID is the position.
type issueEventsState struct {
	ID   int64 `json:"i"`
	Page int   `json:"p"`
}

// restIssueLifecyclePoller serves issues.lifecycle.changed from an issue's
// event list in the GitHub REST API.
//
// The list is chronological and issue event IDs only grow, so everything after
// the last consumed ID is new. Each poll first confirms the target is still an
// issue, since the same endpoint also serves pull requests.
type restIssueLifecyclePoller struct {
	client eventsClientFunc
}

func newRESTIssueLifecyclePoller(client eventsClientFunc) events.Poller {
	p := &restIssueLifecyclePoller{client: client}
	return events.TypedPoller[IssueLifecycleChangedArgs](p.poll)
}

func (p *restIssueLifecyclePoller) poll(ctx context.Context, args IssueLifecycleChangedArgs, req events.PollRequest) (events.PollResult, error) {
	client, err := p.client.resolve(ctx)
	if err != nil {
		return events.PollResult{}, err
	}

	issue, resp, err := client.Issues.Get(ctx, args.Owner, args.Repo, args.IssueNumber)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		return events.PollResult{}, eventsAPIError("reading issue", "issue", resp, err)
	}
	// A pull request shares the number space and the event list of an issue.
	// It is reported as missing so that nothing about it crosses this contract.
	if issue.IsPullRequest() {
		return events.PollResult{}, events.NotFound("subscription", "issue not found")
	}

	budget := maxIssueEventPagesPerPoll
	list := func(page int) ([]*gogithub.IssueEvent, *gogithub.Response, error) {
		budget--
		batch, listResp, err := client.Issues.ListIssueEvents(ctx, args.Owner, args.Repo, args.IssueNumber,
			&gogithub.ListOptions{Page: page, PerPage: issueEventsPerPage})
		if listResp != nil {
			_ = listResp.Body.Close()
		}
		if err != nil {
			return nil, nil, eventsAPIError("listing issue events", "issue", listResp, err)
		}
		return batch, listResp, nil
	}

	if req.State == nil {
		return p.startFromNow(list)
	}

	var state issueEventsState
	if err := json.Unmarshal(req.State, &state); err != nil || state.ID < 0 {
		return events.PollResult{}, events.InvalidParams("cursor does not match this issue")
	}
	page := max(state.Page, 1)

	var floor time.Time
	if req.MaxAge > 0 {
		floor = time.Now().Add(-req.MaxAge)
	}

	result := events.PollResult{}
	batch, listResp, err := list(page)
	if err != nil {
		return events.PollResult{}, err
	}
	// Step back until the page begins at or before the last consumed event, so
	// nothing between the hint and the cursor is skipped. If the hint cannot be
	// reconciled within budget, resume from where the walk stopped and say that
	// events may have been missed.
	for page > 1 && (len(batch) == 0 || batch[0].GetID() > state.ID) {
		if budget == 0 {
			result.Truncated = true
			break
		}
		page--
		if batch, listResp, err = list(page); err != nil {
			return events.PollResult{}, err
		}
	}

	lastID, lastPage := state.ID, page
scan:
	for {
		lastPage = page
		for _, ev := range batch {
			id := ev.GetID()
			if id <= lastID {
				continue
			}
			if occurrence, ok := issueLifecycleOccurrence(args.IssueNumber, ev); ok {
				if !floor.IsZero() && occurrence.Timestamp.Before(floor) {
					result.Truncated = true
				} else {
					if len(result.Events) == req.MaxEvents {
						result.HasMore = true
						break scan
					}
					result.Events = append(result.Events, occurrence)
				}
			}
			lastID = id
		}
		if listResp.NextPage == 0 {
			break
		}
		if budget == 0 {
			result.HasMore = true
			break
		}
		page = listResp.NextPage
		if batch, listResp, err = list(page); err != nil {
			return events.PollResult{}, err
		}
	}

	result.State = encodeEventState(issueEventsState{ID: lastID, Page: lastPage})
	return result, nil
}

// startFromNow positions a new subscription after the issue's newest event.
func (p *restIssueLifecyclePoller) startFromNow(list func(int) ([]*gogithub.IssueEvent, *gogithub.Response, error)) (events.PollResult, error) {
	batch, resp, err := list(1)
	if err != nil {
		return events.PollResult{}, err
	}
	page := 1
	if resp.LastPage > 1 {
		page = resp.LastPage
		if batch, _, err = list(page); err != nil {
			return events.PollResult{}, err
		}
	}
	var newest int64
	if len(batch) > 0 {
		newest = batch[len(batch)-1].GetID()
	}
	return events.PollResult{State: encodeEventState(issueEventsState{ID: newest, Page: page})}, nil
}

// issueLifecycleOccurrence maps an issue event to the contract's occurrence.
// Events outside the lifecycle the contract describes, such as renames or
// subscriptions, are not reported.
func issueLifecycleOccurrence(issueNumber int, ev *gogithub.IssueEvent) (events.Occurrence, bool) {
	action := ev.GetEvent()
	if !slices.Contains(issueLifecycleActions, action) {
		return events.Occurrence{}, false
	}
	data := IssueLifecycleChangedData{IssueNumber: issueNumber, Action: action}
	switch action {
	case IssueActionLabeled, IssueActionUnlabeled:
		data.Label = ev.GetLabel().GetName()
	case IssueActionAssigned, IssueActionUnassigned:
		data.AssigneeID = ev.GetAssignee().GetID()
	}
	return NewIssueLifecycleChangedOccurrence(ev.GetID(), data, ev.GetCreatedAt().Time), true
}
