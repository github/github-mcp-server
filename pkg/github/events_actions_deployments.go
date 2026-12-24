package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
)

type deploymentState struct {
	actionsValidators
	ID int64 `json:"d"`
}

type deploymentRecord struct {
	ID        int64     `json:"id"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
}

// Deployments and deployment statuses are both newest-first creation logs.
// Read back to the previous ID, then consume the oldest new records first.
func (s *actionsREST) pollDeployments(ctx context.Context, args ActionsEventArgs, req events.PollRequest) (events.PollResult, error) {
	var state deploymentState
	if req.State != nil && (json.Unmarshal(req.State, &state) != nil || state.ID < 0) {
		return events.PollResult{}, events.InvalidParams("cursor does not match deployments")
	}
	client, err := s.client.resolve(ctx)
	if err != nil {
		return events.PollResult{}, err
	}
	name := EventDeploymentCreated
	path := fmt.Sprintf("repos/%s/%s/deployments", args.Owner, args.Repo)
	if args.DeploymentID != 0 {
		name = EventDeploymentStatusCreated
		path += fmt.Sprintf("/%d/statuses", args.DeploymentID)
	}
	const maxPages = 5
	var records []deploymentRecord
	var result events.PollResult
	page := 1
scan:
	for n := range maxPages {
		var batch []deploymentRecord
		var validators actionsValidators
		if page == 1 {
			validators = state.actionsValidators
		}
		read, err := s.get(ctx, client, fmt.Sprintf("%s?per_page=100&page=%d", path, page), "deployments", validators, &batch)
		if err != nil {
			return events.PollResult{}, err
		}
		if page == 1 {
			state.actionsValidators = read.actionsValidators
			result = actionsPollResult(state, read, 0)
			if read.notModified {
				return result, nil
			}
		} else {
			state.Interval = max(state.Interval, read.Interval)
			result.NextPoll = max(result.NextPoll, read.interval())
			result.Paced = state.Interval == 0
		}
		for _, record := range batch {
			if record.ID <= 0 || (args.DeploymentID != 0 && record.State == "") {
				return events.PollResult{}, errors.New("invalid deployment event response")
			}
			if req.State == nil {
				state.ID = record.ID
				break scan
			}
			if record.ID <= state.ID {
				break scan
			}
			records = append(records, record)
		}
		if read.nextPage == 0 || req.State == nil {
			break
		}
		if n == maxPages-1 {
			result.Truncated = true
		}
		page = read.nextPage
	}
	for _, record := range slices.Backward(records) {
		if record.ID <= state.ID {
			continue
		}
		if len(result.Events) == req.MaxEvents {
			state.more(&result)
			break
		}
		state.ID = record.ID
		if actionsTooOld(req, record.CreatedAt) {
			result.Truncated = true
			continue
		}
		data := DeploymentEventData{Owner: args.Owner, Repo: args.Repo, DeploymentID: record.ID}
		if args.DeploymentID != 0 {
			data.DeploymentID, data.StatusID, data.State = args.DeploymentID, record.ID, record.State
		}
		result.Events = append(result.Events, events.Occurrence{
			Name: name, EventID: fmt.Sprintf("%s:%d", name, record.ID), Timestamp: record.CreatedAt.UTC(), Data: data,
		})
	}
	result.State = encodeEventState(state)
	return result, nil
}
