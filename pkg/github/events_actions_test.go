package github

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkflowRunCompletedWireFormat(t *testing.T) {
	t.Parallel()
	occurrence := NewWorkflowRunCompletedOccurrence(WorkflowRunCompletedData{
		Owner: "fixture", Repo: "widgets", RunID: 1234, RunAttempt: 2, Status: "completed", Conclusion: "success",
	}, eventsTestEpoch)
	assert.Equal(t, "actions-run:1234:2", occurrence.EventID)
	assert.Equal(t, "actions.workflow_run.completed", occurrence.Name)
	raw, err := json.Marshal(occurrence.Data)
	require.NoError(t, err)
	assert.JSONEq(t, `{"owner":"fixture","repo":"widgets","run_id":1234,"run_attempt":2,"status":"completed","conclusion":"success"}`, string(raw))
	assertMatchesSchema(t, WorkflowRunCompletedContract.Definition.PayloadSchema, occurrence.Data)

	properties := WorkflowRunCompletedContract.Definition.InputSchema.Properties
	assert.Equal(t, "owner", properties["owner"].Extra["x-mcp-header"], "subscriptions route by owner and repo as tools do")
	assert.Equal(t, "repo", properties["repo"].Extra["x-mcp-header"])
}

func TestWorkflowRunCompletedSubscriptionArguments(t *testing.T) {
	t.Parallel()
	assertSubscriptionArguments(t, WorkflowRunCompletedContract, []subscriptionArgumentsCase{
		{"run", `{"owner":"o","repo":"r","run_id":1}`, true},
		{"run with a large ID", `{"owner":"o","repo":"r","run_id":9007199254740993}`, true},
		{"repository runs", `{"owner":"o","repo":"r"}`, true},
		{"run id zero", `{"owner":"o","repo":"r","run_id":0}`, false},
		{"run id as string", `{"owner":"o","repo":"r","run_id":"1"}`, false},
		{"run unknown argument", `{"owner":"o","repo":"r","run_id":1,"branch":"main"}`, false},
		{"owner with path delimiter", `{"owner":"o/x","repo":"r","run_id":1}`, false},
		{"repo dot-dot", `{"owner":"o","repo":"..","run_id":1}`, false},
		{"empty owner", `{"owner":"","repo":"r","run_id":1}`, false},
	})
}

func TestWorkflowRunCompletedFollowsReruns(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)

	// The first attempt is executing when the subscription starts.
	api.setRun(1234, workflowRun(1234, 1, "in_progress", ""))
	sub := subscribe(t, reg, EventWorkflowRunCompleted, runArgs(1234))

	out := sub.poll(0, 0)
	assert.Empty(t, out.Events)
	assert.Equal(t, 15*time.Second, out.NextPoll, "a run still executing is polled sooner")

	api.setRun(1234, workflowRun(1234, 1, "completed", "failure"))
	out = sub.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.Equal(t, "actions-run:1234:1", out.Events[0].EventID)
	assert.Equal(t, WorkflowRunCompletedData{Owner: "fixture", Repo: "widgets", RunID: 1234, RunAttempt: 1, Status: "completed", Conclusion: "failure"}, out.Events[0].Data)

	// Nothing new: the same completion is not delivered twice.
	assert.Empty(t, sub.poll(0, 0).Events)

	// A rerun is attempt 2 of the same run and completes under its own ID.
	api.setRun(1234, workflowRun(1234, 1, "completed", "failure"), workflowRun(1234, 2, "in_progress", ""))
	assert.Empty(t, sub.poll(0, 0).Events)

	api.setRun(1234, workflowRun(1234, 1, "completed", "failure"), workflowRun(1234, 2, "completed", "success"))
	out = sub.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.Equal(t, "actions-run:1234:2", out.Events[0].EventID)
	raw, err := json.Marshal(out.Events[0].Data)
	require.NoError(t, err)
	assert.JSONEq(t, `{"owner":"fixture","repo":"widgets","run_id":1234,"run_attempt":2,"status":"completed","conclusion":"success"}`, string(raw))
	assert.Equal(t, eventsTestEpoch.Add(2*time.Hour), out.Events[0].Timestamp)
}

func TestWorkflowRunCompletedDoesNotReplayWhatAlreadyFinished(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)

	api.setRun(7, workflowRun(7, 1, "completed", "success"), workflowRun(7, 2, "completed", "success"))
	sub := subscribe(t, reg, EventWorkflowRunCompleted, runArgs(7))
	assert.Empty(t, sub.poll(0, 0).Events)

	api.setRun(7, workflowRun(7, 1, "completed", "success"), workflowRun(7, 2, "completed", "success"), workflowRun(7, 3, "completed", "cancelled"))
	assert.Equal(t, []string{"actions-run:7:3"}, ids(sub.poll(0, 0).Events))
}

func TestWorkflowRunCompletedCatchesUpOnMissedAttempts(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)

	api.setRun(9, workflowRun(9, 1, "in_progress", ""))
	sub := subscribe(t, reg, EventWorkflowRunCompleted, runArgs(9))

	// Two reruns finish before the next poll.
	api.setRun(9,
		workflowRun(9, 1, "completed", "failure"),
		workflowRun(9, 2, "completed", "failure"),
		workflowRun(9, 3, "completed", "success"))
	api.takeRequests()

	out := sub.poll(2, 0)
	assert.Equal(t, []string{"actions-run:9:1", "actions-run:9:2"}, ids(out.Events))
	assert.True(t, out.HasMore)
	assert.Zero(t, out.NextPoll)

	api.takeRequests()
	out = sub.poll(2, 0)
	assert.Equal(t, []string{"actions-run:9:3"}, ids(out.Events))
	assert.False(t, out.HasMore)
	for _, request := range api.takeRequests() {
		assert.NotContains(t, request, "/attempts/", "the newest attempt is read from the run itself")
	}
}

func TestWorkflowRunCompletedMaxAgeSkipsOldCompletions(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)

	api.setRun(5, workflowRun(5, 1, "in_progress", ""))
	sub := subscribe(t, reg, EventWorkflowRunCompleted, runArgs(5))

	// Attempt timestamps in the fixture are in the past, outside the window.
	api.setRun(5, workflowRun(5, 1, "completed", "success"))
	out := sub.poll(0, time.Minute)
	assert.Empty(t, out.Events)
	assert.True(t, out.Truncated, "skipping events is reported as a gap")
	assert.Empty(t, sub.poll(0, time.Minute).Events)
	assert.False(t, sub.poll(0, 0).Truncated)
}

func TestWorkflowRunCompletedUpstreamFailures(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)
	api.setRun(1, workflowRun(1, 1, "completed", "success"))

	_, err := (&eventsSubscription{t: t, reg: reg, name: EventWorkflowRunCompleted, args: runArgs(404)}).pollErr(0, 0)
	code, data := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code)
	assert.JSONEq(t, `{"kind":"subscription"}`, data)

	api.fail("/repos/fixture/widgets/actions/runs/1", status(http.StatusForbidden))
	_, err = (&eventsSubscription{t: t, reg: reg, name: EventWorkflowRunCompleted, args: runArgs(1)}).pollErr(0, 0)
	code, _ = rpcCode(t, err)
	assert.Equal(t, int64(events.CodeForbidden), code)

	api.fail("/repos/fixture/widgets/actions/runs/1", rateLimited)
	_, err = (&eventsSubscription{t: t, reg: reg, name: EventWorkflowRunCompleted, args: runArgs(1)}).pollErr(0, 0)
	code, data = rpcCode(t, err)
	assert.Equal(t, int64(events.CodeResourceExhausted), code)
	assert.JSONEq(t, `{"limit":"github_api_rate_limit","max":5000}`, data)
}

func TestWorkflowRunCompletedRejectsAForeignPosition(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setRun(1, workflowRun(1, 1, "completed", "success"))

	poller := restActionsEventBackends(func(context.Context) (*gogithub.Client, error) { return client, nil })[EventWorkflowRunCompleted].Poller
	sub, err := WorkflowRunCompletedContract.Subscribe(json.RawMessage(`{"owner":"fixture","repo":"widgets","run_id":1}`))
	require.NoError(t, err)

	for _, state := range []string{`{"a":5}`, `{"a":-1}`, `"x"`} {
		_, err := poller.Poll(context.Background(), sub, events.PollRequest{State: json.RawMessage(state), MaxEvents: 10})
		code, _ := rpcCode(t, err)
		assert.Equal(t, int64(jsonrpc.CodeInvalidParams), code, state)
	}
}
