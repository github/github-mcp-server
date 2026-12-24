package github

import (
	"context"
	"encoding/json"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
)

func init() {
	registerEventArea(eventArea{
		definitions: []eventDefinition{
			{contract: WorkflowRunCompletedContract, reader: "actions_get"},
		},
		rest: func(client eventsClientFunc) EventBackends {
			return EventBackends{EventWorkflowRunCompleted: {Poller: newRESTWorkflowRunPoller(client)}}
		},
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

// workflowRunState is the position of an actions.workflow_run.completed
// subscription: the highest attempt already reported or deliberately skipped.
type workflowRunState struct {
	Attempt int `json:"a"`
}

// restWorkflowRunPoller serves actions.workflow_run.completed by reading the
// run, and its earlier attempts, from the GitHub REST API.
type restWorkflowRunPoller struct {
	client eventsClientFunc
}

func newRESTWorkflowRunPoller(client eventsClientFunc) events.Poller {
	p := &restWorkflowRunPoller{client: client}
	return events.TypedPoller[WorkflowRunCompletedArgs](p.poll)
}

func (p *restWorkflowRunPoller) poll(ctx context.Context, args WorkflowRunCompletedArgs, req events.PollRequest) (events.PollResult, error) {
	client, err := p.client.resolve(ctx)
	if err != nil {
		return events.PollResult{}, err
	}

	run, resp, err := client.Actions.GetWorkflowRunByID(ctx, args.Owner, args.Repo, args.RunID)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		return events.PollResult{}, eventsAPIError("reading workflow run", "workflow run", resp, err)
	}

	latest := max(run.GetRunAttempt(), 1)
	latestDone := run.GetStatus() == "completed"
	next := workflowRunPollInterval
	if latestDone {
		next = 0
	}

	// Starting from now reports nothing that has already finished. Everything
	// up to the newest finished attempt is behind the cursor.
	if req.State == nil {
		finished := latest
		if !latestDone {
			finished--
		}
		return events.PollResult{State: encodeEventState(workflowRunState{Attempt: finished}), NextPoll: next, Paced: true}, nil
	}

	var state workflowRunState
	if err := json.Unmarshal(req.State, &state); err != nil || state.Attempt < 0 || state.Attempt > latest {
		return events.PollResult{}, events.InvalidParams("cursor does not match this workflow run")
	}

	var floor time.Time
	if req.MaxAge > 0 {
		floor = time.Now().Add(-req.MaxAge)
	}

	result := events.PollResult{NextPoll: next, Paced: true}
	fetches := 0
	for attempt := state.Attempt + 1; attempt <= latest; attempt++ {
		if attempt == latest && !latestDone {
			break
		}
		if len(result.Events) >= req.MaxEvents || fetches >= maxRunAttemptsPerPoll {
			result.HasMore = true
			break
		}

		finished := run
		if attempt != latest {
			fetches++
			var attemptResp *gogithub.Response
			finished, attemptResp, err = client.Actions.GetWorkflowRunAttempt(ctx, args.Owner, args.Repo, args.RunID, attempt, nil)
			if attemptResp != nil {
				_ = attemptResp.Body.Close()
			}
			if err != nil {
				return events.PollResult{}, eventsAPIError("reading workflow run attempt", "workflow run attempt", attemptResp, err)
			}
			if finished.GetStatus() != "completed" {
				break
			}
		}
		state.Attempt = attempt

		at := finished.GetUpdatedAt().Time
		if !floor.IsZero() && at.Before(floor) {
			result.Truncated = true
			continue
		}
		result.Events = append(result.Events, NewWorkflowRunCompletedOccurrence(WorkflowRunCompletedData{
			Owner:      args.Owner,
			Repo:       args.Repo,
			RunID:      args.RunID,
			RunAttempt: attempt,
			Status:     finished.GetStatus(),
			Conclusion: finished.GetConclusion(),
		}, at))
	}
	result.State = encodeEventState(state)
	if result.HasMore {
		result.NextPoll = 0
	}
	return result, nil
}
