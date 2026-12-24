package github

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
)

type actionsStatusState struct {
	actionsValidators
	Status     string `json:"s"`
	Conclusion string `json:"c,omitempty"`
	Stream     string `json:"k"`
	Revision   int64  `json:"r,omitempty"`
}

// Jobs and checks expose the current state rather than a transition log.
// Keep the preceding snapshot even on transitions outside the interest.
func (s *actionsREST) statusPoller(name, resource, want string) events.Poller {
	return events.TypedPoller[ActionsEventArgs](func(ctx context.Context, args ActionsEventArgs, req events.PollRequest) (events.PollResult, error) {
		var state actionsStatusState
		if req.State != nil && (json.Unmarshal(req.State, &state) != nil || state.Status == "" || state.Revision < 0) {
			return events.PollResult{}, events.InvalidParams("cursor does not match this Actions resource")
		}
		if state.Stream == "" {
			state.Stream = rand.Text()
		}
		client, err := s.client.resolve(ctx)
		if err != nil {
			return events.PollResult{}, err
		}
		var snapshot struct {
			ID          int64     `json:"id"`
			Status      string    `json:"status"`
			Conclusion  string    `json:"conclusion"`
			UpdatedAt   time.Time `json:"updated_at"`
			StartedAt   time.Time `json:"started_at"`
			CompletedAt time.Time `json:"completed_at"`
		}
		path := fmt.Sprintf("repos/%s/%s/%s/%d", args.Owner, args.Repo, resource, args.id())
		read, err := s.get(ctx, client, path, resource, state.actionsValidators, &snapshot)
		if err != nil {
			return events.PollResult{}, err
		}
		state.actionsValidators = read.actionsValidators
		if read.notModified {
			return actionsPollResult(state, read, workflowRunPollInterval), nil
		}
		if snapshot.ID != args.id() || snapshot.Status == "" {
			return events.PollResult{}, fmt.Errorf("invalid %s response", resource)
		}
		previous := state.Status
		changed := previous != snapshot.Status || (name == EventCheckRunChanged && state.Conclusion != snapshot.Conclusion)
		state.Status, state.Conclusion = snapshot.Status, snapshot.Conclusion
		if req.State == nil || !changed {
			return actionsPollResult(state, read, workflowRunPollInterval), nil
		}
		state.Revision++
		result := actionsPollResult(state, read, workflowRunPollInterval)
		if want != "" && snapshot.Status != want {
			return result, nil
		}
		at := snapshot.UpdatedAt
		if previous != snapshot.Status {
			switch snapshot.Status {
			case "in_progress":
				at = cmp.Or(at, snapshot.StartedAt)
			case "completed":
				at = cmp.Or(at, snapshot.CompletedAt)
			}
		}
		if at.IsZero() {
			at = time.Now()
		}
		if actionsTooOld(req, at) {
			result.Truncated = true
			return result, nil
		}
		data := ActionsStatusData{ActionsEventArgs: args, PreviousStatus: previous, Status: snapshot.Status}
		if name == EventCheckRunChanged || snapshot.Status == "completed" {
			data.Conclusion = snapshot.Conclusion
		}
		// Snapshot APIs have no transition IDs. A revision identifies an
		// observation within one cursor stream, even if timestamps repeat.
		result.Events = []events.Occurrence{{
			Name: name, EventID: fmt.Sprintf("%s:%d:%s:%s:%s:%d", name, snapshot.ID, data.Status, data.Conclusion, state.Stream, state.Revision),
			Timestamp: at.UTC(), Data: data,
		}}
		return result, nil
	})
}
