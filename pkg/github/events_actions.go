package github

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
)

func init() {
	registerEventArea(eventArea{
		definitions: []eventDefinition{
			{contract: WorkflowRunRequestedContract, reader: "actions_get", lister: "actions_list"},
			{contract: WorkflowRunInProgressContract, reader: "actions_get", lister: "actions_list"},
			{contract: WorkflowRunCompletedContract, reader: "actions_get", lister: "actions_list"},
			{contract: WorkflowDispatchCompletedContract, reader: "actions_get", lister: "actions_list"},
			{contract: WorkflowJobQueuedContract, reader: "actions_get"},
			{contract: WorkflowJobWaitingContract, reader: "actions_get"},
			{contract: WorkflowJobInProgressContract, reader: "actions_get"},
			{contract: WorkflowJobCompletedContract, reader: "actions_get"},
			{contract: CheckRunChangedContract, reader: "actions_get"},
			{contract: CheckSuiteChangedContract, reader: "actions_get"},
			{contract: DeploymentCreatedContract, reader: "actions_get", lister: "actions_list"},
			{contract: DeploymentStatusCreatedContract, reader: "actions_get"},
		},
		rest: restActionsEventBackends,
	})
}

const (
	// maxRunAttemptsPerPoll bounds the API calls one poll spends catching up on
	// reruns of a run.
	maxRunAttemptsPerPoll = 10
	// workflowRunPollInterval is the recommended wait while the watched run is
	// still executing; a finished run is polled at the default rate, as it can
	// still be rerun. It is this source's own pace, not one GitHub asks for, so
	// a delivery may cut it short.
	workflowRunPollInterval = 15 * time.Second
)

func restActionsEventBackends(client eventsClientFunc) EventBackends {
	s := &actionsREST{client: client}
	return EventBackends{
		EventWorkflowRunRequested:      {Poller: s.workflowPoller(EventWorkflowRunRequested)},
		EventWorkflowRunInProgress:     {Poller: s.workflowPoller(EventWorkflowRunInProgress)},
		EventWorkflowRunCompleted:      {Poller: s.workflowPoller(EventWorkflowRunCompleted)},
		EventWorkflowDispatchCompleted: {Poller: s.workflowPoller(EventWorkflowDispatchCompleted)},
		EventWorkflowJobQueued:         {Poller: s.statusPoller(EventWorkflowJobQueued, "actions/jobs", "queued")},
		EventWorkflowJobWaiting:        {Poller: s.statusPoller(EventWorkflowJobWaiting, "actions/jobs", "waiting")},
		EventWorkflowJobInProgress:     {Poller: s.statusPoller(EventWorkflowJobInProgress, "actions/jobs", "in_progress")},
		EventWorkflowJobCompleted:      {Poller: s.statusPoller(EventWorkflowJobCompleted, "actions/jobs", "completed")},
		EventCheckRunChanged:           {Poller: s.statusPoller(EventCheckRunChanged, "check-runs", "")},
		EventCheckSuiteChanged:         {Poller: s.statusPoller(EventCheckSuiteChanged, "check-suites", "")},
		EventDeploymentCreated:         {Poller: events.TypedPoller[ActionsEventArgs](s.pollDeployments)},
		EventDeploymentStatusCreated:   {Poller: events.TypedPoller[ActionsEventArgs](s.pollDeployments)},
	}
}

type workflowRunState struct {
	actionsValidators
	Attempt int  `json:"a"`
	Active  bool `json:"b,omitempty"`
}

func (s *actionsREST) workflowPoller(name string) events.Poller {
	return events.TypedPoller[WorkflowRunCompletedArgs](func(ctx context.Context, args WorkflowRunCompletedArgs, req events.PollRequest) (events.PollResult, error) {
		client, err := s.client.resolve(ctx)
		if err != nil {
			return events.PollResult{}, err
		}
		if args.RunID == 0 {
			return s.pollRepositoryRuns(ctx, client, name, args, req)
		}
		return s.pollRun(ctx, client, name, args, req)
	})
}

func (s *actionsREST) pollRun(ctx context.Context, client *gogithub.Client, name string, args WorkflowRunCompletedArgs, req events.PollRequest) (events.PollResult, error) {
	var state workflowRunState
	if req.State != nil && (json.Unmarshal(req.State, &state) != nil || state.Attempt < 0) {
		return events.PollResult{}, events.InvalidParams("cursor does not match this workflow run")
	}
	var run gogithub.WorkflowRun
	path := fmt.Sprintf("repos/%s/%s/actions/runs/%d", args.Owner, args.Repo, args.RunID)
	read, err := s.get(ctx, client, path, "workflow run", state.actionsValidators, &run)
	if err != nil {
		return events.PollResult{}, err
	}
	state.actionsValidators = read.actionsValidators
	if !read.notModified {
		if run.GetID() != args.RunID || run.GetStatus() == "" {
			return events.PollResult{}, errors.New("invalid workflow run response")
		}
		if name == EventWorkflowDispatchCompleted && run.GetEvent() != "workflow_dispatch" {
			return events.PollResult{}, events.NotFound("subscription", "not a workflow dispatch run")
		}
		state.Active = run.GetStatus() != "completed"
	}
	var next time.Duration
	if state.Active {
		next = workflowRunPollInterval
	}
	result := actionsPollResult(state, read, next)
	if read.notModified {
		return result, nil
	}

	latest := max(run.GetRunAttempt(), 1)
	if state.Attempt > latest {
		return events.PollResult{}, events.InvalidParams("cursor does not match this workflow run")
	}
	last := workflowPosition(name, &run)
	if req.State == nil {
		state.Attempt = last
	}
	// A finished attempt need not ever have been in progress (e.g. cancelled
	// in the queue). Do not synthesize an in-progress occurrence from it.
	if name == EventWorkflowRunInProgress && state.Attempt < last {
		if state.Attempt < latest-1 || run.GetStatus() != "in_progress" {
			result.Truncated = true
			state.Attempt = latest - 1
		}
		if run.GetStatus() == "completed" {
			state.Attempt = latest
		}
	}
	fetches := 0
	for attempt := state.Attempt + 1; attempt <= last; attempt++ {
		if len(result.Events) >= req.MaxEvents || fetches >= maxRunAttemptsPerPoll {
			state.more(&result)
			break
		}

		current := &run
		if attempt != latest {
			fetches++
			var attemptResp *gogithub.Response
			current, attemptResp, err = client.Actions.GetWorkflowRunAttempt(ctx, args.Owner, args.Repo, args.RunID, attempt, nil)
			if attemptResp != nil {
				_ = attemptResp.Body.Close()
			}
			if err != nil {
				return events.PollResult{}, eventsAPIError("reading workflow run attempt", "workflow run attempt", attemptResp, err)
			}
			state.Interval = max(state.Interval, int(restPollInterval(attemptResp.Header)/time.Second))
			result.NextPoll = max(result.NextPoll, state.interval())
			result.Paced = state.Interval == 0
			if current.GetStatus() != "completed" {
				state.restValidator = restValidator{}
				break
			}
		}
		state.Attempt = attempt
		occ := workflowOccurrence(name, args, current, attempt)
		if actionsTooOld(req, occ.Timestamp) {
			result.Truncated = true
			continue
		}
		result.Events = append(result.Events, occ)
	}
	result.State = encodeEventState(state)
	return result, nil
}

// workflowPosition is the last attempt already past the subscribed milestone.
func workflowPosition(name string, run *gogithub.WorkflowRun) int {
	attempt := max(run.GetRunAttempt(), 1)
	if name == EventWorkflowRunRequested || run.GetStatus() == "completed" ||
		(name == EventWorkflowRunInProgress && run.GetStatus() == "in_progress") {
		return attempt
	}
	return attempt - 1
}

func workflowOccurrence(name string, args WorkflowRunCompletedArgs, run *gogithub.WorkflowRun, attempt int) events.Occurrence {
	data := WorkflowRunCompletedData{
		Owner: args.Owner, Repo: args.Repo, RunID: run.GetID(), RunAttempt: attempt,
		Status: run.GetStatus(), Conclusion: run.GetConclusion(),
	}
	at := run.GetUpdatedAt().Time
	switch name {
	case EventWorkflowRunCompleted:
		return NewWorkflowRunCompletedOccurrence(data, at)
	case EventWorkflowRunRequested:
		data.Status, data.Conclusion = "requested", ""
		if attempt == 1 {
			at = cmp.Or(run.GetCreatedAt().Time, at)
		} else {
			at = cmp.Or(run.GetRunStartedAt().Time, at)
		}
	case EventWorkflowRunInProgress:
		at = cmp.Or(run.GetRunStartedAt().Time, at)
	}
	return events.Occurrence{
		Name: name, EventID: fmt.Sprintf("%s:%d:%d", name, data.RunID, attempt),
		Timestamp: at.UTC(), Data: data,
	}
}

// Repository runs are newest-created first, not ordered by the time of the
// last transition. Track each recent run separately so out-of-order finishes
// and reruns are visible. The window must fit in a 2 KiB extension cursor.
const repositoryRunWindow = 30

type repositoryRunState struct {
	actionsValidators
	Runs map[int64]runPosition `json:"r"`
}

type runPosition struct {
	Attempt int  `json:"a"`
	Pending bool `json:"p,omitempty"`
}

func (s *actionsREST) pollRepositoryRuns(ctx context.Context, client *gogithub.Client, name string, args WorkflowRunCompletedArgs, req events.PollRequest) (events.PollResult, error) {
	var prev repositoryRunState
	if req.State != nil && (json.Unmarshal(req.State, &prev) != nil || prev.Runs == nil) {
		return events.PollResult{}, events.InvalidParams("cursor does not match repository workflow runs")
	}
	path := fmt.Sprintf("repos/%s/%s/actions/runs?per_page=%d", args.Owner, args.Repo, repositoryRunWindow)
	if name == EventWorkflowDispatchCompleted {
		path += "&event=workflow_dispatch"
	}
	var batch gogithub.WorkflowRuns
	read, err := s.get(ctx, client, path, "workflow runs", prev.actionsValidators, &batch)
	if err != nil {
		return events.PollResult{}, err
	}
	if read.notModified {
		prev.actionsValidators = read.actionsValidators
		return actionsPollResult(prev, read, workflowRunPollInterval), nil
	}
	state := repositoryRunState{actionsValidators: read.actionsValidators, Runs: make(map[int64]runPosition)}
	result := actionsPollResult(state, read, workflowRunPollInterval)
	var high int64
	for id := range prev.Runs {
		high = max(high, id)
	}
	if req.State != nil && high == 0 && read.nextPage != 0 {
		result.Truncated = true
	}
	var changes []events.Occurrence
	for _, run := range batch.WorkflowRuns {
		id, attempt := run.GetID(), max(run.GetRunAttempt(), 1)
		if id <= 0 || run.GetStatus() == "" {
			return events.PollResult{}, errors.New("invalid workflow run in repository response")
		}
		if name == EventWorkflowDispatchCompleted && run.GetEvent() != "workflow_dispatch" {
			continue
		}
		last := workflowPosition(name, run)
		old, known := prev.Runs[id]
		if known && old.Attempt >= last {
			state.Runs[id] = runPosition{Attempt: old.Attempt, Pending: old.Attempt < attempt}
			continue
		}
		state.Runs[id] = runPosition{Attempt: last, Pending: last < attempt}
		if req.State == nil || (!known && id <= high) || last == 0 {
			continue
		}
		if old.Attempt < attempt-1 {
			result.Truncated = true
		}
		if last < attempt || (name == EventWorkflowRunInProgress && run.GetStatus() != "in_progress") {
			result.Truncated = true
			continue
		}
		occ := workflowOccurrence(name, args, run, attempt)
		if actionsTooOld(req, occ.Timestamp) {
			result.Truncated = true
			continue
		}
		changes = append(changes, occ)
	}
	for id, pos := range prev.Runs {
		if _, ok := state.Runs[id]; !ok && (pos.Pending || (id == high && read.nextPage != 0)) {
			result.Truncated = true
		}
	}
	slices.SortFunc(changes, func(a, b events.Occurrence) int {
		return cmp.Or(a.Timestamp.Compare(b.Timestamp), cmp.Compare(a.EventID, b.EventID))
	})
	if len(changes) > req.MaxEvents {
		for _, occ := range changes[req.MaxEvents:] {
			data := occ.Data.(WorkflowRunCompletedData)
			state.Runs[data.RunID] = runPosition{Attempt: data.RunAttempt - 1, Pending: true}
		}
		changes = changes[:req.MaxEvents]
		state.more(&result)
	}
	result.Events = changes
	result.State = encodeEventState(state)
	return result, nil
}
