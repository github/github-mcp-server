package github

import (
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
	"github.com/stretchr/testify/assert"
)

func TestForwardedWorkflowRunCompletionsMatchPolling(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setRun(5, workflowRun(5, 1, "in_progress", ""))
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)
	forwarded := subscribe(t, reg, EventWorkflowRunCompleted, runArgs(5))
	polled := subscribe(t, restRegistry(t, client), EventWorkflowRunCompleted, runArgs(5))
	api.takeRequests()

	api.setRun(5, workflowRun(5, 1, "completed", "success"))
	ef.onDelivery("fixture", "widgets", runDelivery("requested", 5))
	ef.onDelivery("fixture", "widgets", runDelivery("in_progress", 5))
	assert.Empty(t, forwarded.poll(0, 0).Events, "only a completion is a reason to read")
	assert.Empty(t, api.takeRequests())

	ef.onDelivery("fixture", "widgets", runDelivery("completed", 5))
	out := forwarded.poll(0, 0)
	assert.Equal(t, []string{"actions-run:5:1"}, ids(out.Events))
	assert.JSONEq(t, occurrencesJSON(t, polled.poll(0, 0)), occurrencesJSON(t, out))

	// A rerun completes under the same run ID with a higher attempt.
	api.setRun(5, workflowRun(5, 1, "completed", "success"), workflowRun(5, 2, "completed", "failure"))
	ef.onDelivery("fixture", "widgets", runDelivery("completed", 5))
	out = forwarded.poll(0, 0)
	assert.Equal(t, []string{"actions-run:5:2"}, ids(out.Events))
	assert.JSONEq(t, occurrencesJSON(t, polled.poll(0, 0)), occurrencesJSON(t, out))
}

func TestWorkflowRunDeliveriesWakeEarlierMilestonesAndRepositoryWatches(t *testing.T) {
	t.Parallel()
	want := []string{"actions.workflow_run.requested:0", "actions.workflow_run.requested:5"}
	assert.ElementsMatch(t, want, actionsDeliverySubjects(runDelivery("requested", 5)))
	want = append(want, "actions.workflow_run.in_progress:0", "actions.workflow_run.in_progress:5")
	assert.ElementsMatch(t, want, actionsDeliverySubjects(runDelivery("in_progress", 5)))
	want = append(want, "actions.workflow_run.completed:0", "actions.workflow_run.completed:5",
		"actions.workflow_dispatch.completed:0", "actions.workflow_dispatch.completed:5")
	assert.ElementsMatch(t, want, actionsDeliverySubjects(runDelivery("completed", 5)))
	for _, d := range []webhookforward.Delivery{
		runDelivery("unknown", 5),
		runDelivery("completed", 0),
		{Event: "ping", Body: runDelivery("completed", 5).Body},
		{Event: "workflow_run", Body: []byte(`not json`)},
	} {
		assert.Empty(t, actionsDeliverySubjects(d), "%s %s", d.Event, d.Body)
	}
}

func TestForwardedJobTracksIntermediateStates(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	const path = "/repos/fixture/widgets/actions/jobs/7"
	api.fail(path, actionsResponse(`{"id":7,"status":"queued"}`))
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)
	sub := subscribe(t, reg, EventWorkflowJobQueued, actionsArgs("job_id"))
	api.fail(path, actionsResponse(`{"id":7,"status":"waiting"}`))
	ef.onDelivery("fixture", "widgets", webhookforward.Delivery{Event: "workflow_job", Body: []byte(`{"action":"waiting","workflow_job":{"id":7}}`)})
	assert.Empty(t, sub.poll(0, 0).Events)
	api.fail(path, actionsResponse(`{"id":7,"status":"queued"}`))
	ef.onDelivery("fixture", "widgets", webhookforward.Delivery{Event: "workflow_job", Body: []byte(`{"action":"queued","workflow_job":{"id":7}}`)})
	out := sub.poll(0, 0)
	if assert.Len(t, out.Events, 1) {
		assert.Equal(t, "waiting", out.Events[0].Data.(ActionsStatusData).PreviousStatus)
	}
}
