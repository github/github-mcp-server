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

func TestWorkflowRunDeliveriesNameTheRunTheyComplete(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"run:5"}, workflowRunDeliverySubjects(runDelivery("completed", 5)))
	for _, d := range []webhookforward.Delivery{
		runDelivery("requested", 5),
		runDelivery("in_progress", 5),
		runDelivery("completed", 0),
		issueDelivery("closed", 5),
		{Event: "workflow_run", Body: []byte(`not json`)},
	} {
		assert.Empty(t, workflowRunDeliverySubjects(d), "%s %s", d.Event, d.Body)
	}
}
