package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestActionsEventDiscovery(t *testing.T) {
	t.Parallel()
	_, client := newFakeGitHub(t)
	names := []string{
		EventWorkflowRunRequested, EventWorkflowRunInProgress, EventWorkflowRunCompleted, EventWorkflowDispatchCompleted,
		EventWorkflowJobQueued, EventWorkflowJobWaiting, EventWorkflowJobInProgress, EventWorkflowJobCompleted,
		EventCheckRunChanged, EventCheckSuiteChanged, EventDeploymentCreated, EventDeploymentStatusCreated,
	}
	opts := eventsServerOptions{
		flags: []string{FeatureFlagEvents}, toolsets: []string{"actions"},
		tune: onlyEvents(client, nil, names...),
	}
	assert.ElementsMatch(t, names, listedEvents(t, newEventsServer(t, client, opts)))
	opts.tune = onlyEvents(client, func(_ *MCPServerConfig, builder *inventory.Builder) {
		builder.WithExcludeTools([]string{"actions_get"})
	}, names...)
	assert.Empty(t, listedEvents(t, newEventsServer(t, client, opts)))
	for _, name := range []string{EventWorkflowRunRequested, EventWorkflowRunInProgress, EventWorkflowRunCompleted, EventWorkflowDispatchCompleted, EventDeploymentCreated} {
		reader, ok := EventReader(name, json.RawMessage(`{"owner":"o","repo":"r"}`))
		require.True(t, ok)
		assert.Equal(t, "actions_list", reader, name)
	}
	reader, _ := EventReader(EventWorkflowRunCompleted, json.RawMessage(`{"owner":"o","repo":"r","run_id":7}`))
	assert.Equal(t, "actions_get", reader)
	for _, def := range registeredEvents.definitions {
		d := def.contract.Definition
		if !slices.Contains(names, d.Name) {
			continue
		}
		for _, key := range []string{"owner", "repo"} {
			assert.Equal(t, key, d.InputSchema.Properties[key].Extra["x-mcp-header"], d.Name)
		}
	}
}

func actionsArgs(id string) map[string]any {
	args := map[string]any{"owner": "fixture", "repo": "widgets"}
	if id != "" {
		args[id] = 7
	}
	return args
}

func actionsResponse(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}
}

func TestActionsConcurrentInterestsShareOnlyInflightReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		httpClient, transport := NewMockHTTPClient()
		var reads atomic.Int32
		release := make(chan struct{})
		transport.OnRequest("GET", "/repos/fixture/widgets/actions/jobs/7", func(w http.ResponseWriter, _ *http.Request) {
			reads.Add(1)
			<-release
			_, _ = w.Write([]byte(`{"id":7,"status":"queued"}`))
		})
		reg := restRegistry(t, mustNewGHClient(t, httpClient))
		args := json.RawMessage(`{"owner":"fixture","repo":"widgets","job_id":7}`)
		for _, name := range []string{EventWorkflowJobCompleted, EventWorkflowJobInProgress, EventWorkflowJobWaiting} {
			go func() {
				_, err := reg.Poll(t.Context(), events.PollParams{Name: name, Arguments: args})
				assert.NoError(t, err)
			}()
		}
		synctest.Wait()
		assert.EqualValues(t, 1, reads.Load())
		close(release)
		synctest.Wait()
		subscribe(t, reg, EventWorkflowJobQueued, actionsArgs("job_id"))
		assert.EqualValues(t, 2, reads.Load(), "a later poll must revalidate access")
	})
}

func TestActionsCanceledReaderDoesNotCancelOtherInterests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		httpClient, transport := NewMockHTTPClient()
		transport.On("RoundTrip", mock.Anything).Run(func(args mock.Arguments) {
			<-args.Get(0).(*http.Request).Context().Done()
		}).Return(nil, context.Canceled).Once()
		reg := restRegistry(t, mustNewGHClient(t, httpClient))
		poll := func(ctx context.Context, name string) <-chan error {
			done := make(chan error, 1)
			go func() {
				_, err := reg.Poll(ctx, events.PollParams{
					Name: name, Arguments: json.RawMessage(`{"owner":"fixture","repo":"widgets","job_id":7}`),
				})
				done <- err
			}()
			synctest.Wait()
			return done
		}
		ctx, cancel := context.WithCancel(t.Context())
		first := poll(ctx, EventWorkflowJobQueued)
		other := poll(t.Context(), EventWorkflowJobCompleted)
		transport.OnRequest("GET", "/repos/fixture/widgets/actions/jobs/7", actionsResponse(`{"id":7,"status":"queued"}`))
		cancel()
		assert.ErrorIs(t, <-first, context.Canceled)
		assert.NoError(t, <-other)
	})
}

func TestActionsStatusEvents(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, id, path, from, to, conclusion string
	}{
		{"actions.workflow_job.queued", "job_id", "actions/jobs", "waiting", "queued", ""},
		{"actions.workflow_job.waiting", "job_id", "actions/jobs", "queued", "waiting", ""},
		{"actions.workflow_job.in_progress", "job_id", "actions/jobs", "queued", "in_progress", ""},
		{"actions.workflow_job.completed", "job_id", "actions/jobs", "in_progress", "completed", "cancelled"},
		{"actions.check_run.changed", "check_run_id", "check-runs", "completed", "completed", "success"},
		{"actions.check_suite.changed", "check_suite_id", "check-suites", "queued", "completed", "failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, client := newFakeGitHub(t)
			reg := restRegistry(t, client)
			path := "/repos/fixture/widgets/" + tc.path + "/7"
			api.fail(path, actionsResponse(fmt.Sprintf(`{"id":7,"status":%q}`, tc.from)))
			sub := subscribe(t, reg, tc.name, actionsArgs(tc.id))
			assert.Empty(t, sub.poll(0, 0).Events)
			api.fail(path, actionsResponse(fmt.Sprintf(`{"id":7,"status":%q,"conclusion":%q,"name":"private","output":"private"}`, tc.to, tc.conclusion)))
			out := sub.poll(0, 0)
			require.Len(t, out.Events, 1)
			want := actionsArgs(tc.id)
			want["status"], want["previous_status"] = tc.to, tc.from
			if tc.conclusion != "" {
				want["conclusion"] = tc.conclusion
			}
			expected, err := json.Marshal(want)
			require.NoError(t, err)
			got, err := json.Marshal(out.Events[0].Data)
			require.NoError(t, err)
			assert.JSONEq(t, string(expected), string(got))
			assert.Empty(t, sub.poll(0, 0).Events)
			for _, d := range reg.Descriptors(events.ModePoll) {
				if d.Name != tc.name {
					continue
				}
				assertMatchesSchema(t, d.PayloadSchema, out.Events[0].Data)
				assert.Equal(t, []string{"owner", "repo", tc.id}, d.InputSchema.Required)
				assert.Equal(t, []string{"owner", "repo", tc.id, "status"}, d.PayloadSchema.Required)
			}
			for _, args := range []string{`{}`, `{"owner":"o","repo":"r"}`, fmt.Sprintf(`{"owner":"o","repo":"r","%s":0}`, tc.id), fmt.Sprintf(`{"owner":"o","repo":"r","%s":7,"ref":"main"}`, tc.id)} {
				_, err := reg.Poll(t.Context(), events.PollParams{Name: tc.name, Arguments: json.RawMessage(args)})
				require.Error(t, err)
			}
		})
	}
}

func TestActionsJobPollRevalidatesAndTracksOtherTransitions(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	const path = "/repos/fixture/widgets/actions/jobs/7"
	const modified = "Mon, 02 Jan 2006 15:04:05 GMT"
	api.fail(path, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Last-Modified", modified)
		w.Header().Set("X-Poll-Interval", "60")
		_, _ = w.Write([]byte(`{"id":7,"status":"queued"}`))
	})
	sub := subscribe(t, restRegistry(t, client), EventWorkflowJobWaiting, actionsArgs("job_id"))
	api.fail(path, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, modified, r.Header.Get("If-Modified-Since"))
		w.WriteHeader(http.StatusNotModified)
	})
	out := sub.poll(0, 0)
	assert.Empty(t, out.Events)
	assert.Equal(t, time.Minute, out.NextPoll)
	api.fail(path, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `W/"wait"`)
		_, _ = w.Write([]byte(`{"id":7,"status":"waiting"}`))
	})
	first := sub.poll(0, 0)
	require.Len(t, first.Events, 1)
	api.fail(path, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, `W/"wait"`, r.Header.Get("If-None-Match"))
		w.Header().Set("X-Poll-Interval", "90")
		w.WriteHeader(http.StatusNotModified)
	})
	out = sub.poll(0, 0)
	assert.Empty(t, out.Events)
	assert.Equal(t, 90*time.Second, out.NextPoll)
	api.fail(path, actionsResponse(`{"id":7,"status":"queued"}`))
	assert.Empty(t, sub.poll(0, 0).Events)
	api.fail(path, actionsResponse(`{"id":7,"status":"waiting"}`))
	second := sub.poll(0, 0)
	require.Len(t, second.Events, 1)
	assert.NotEqual(t, first.Events[0].EventID, second.Events[0].EventID)
	api.fail(path, status(http.StatusForbidden))
	_, err := sub.pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeForbidden), code)
}

func TestActionsCheckEditsUseObservationTimeAndDistinctRevisions(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	const path = "/repos/fixture/widgets/check-runs/7"
	setConclusion := func(conclusion string, updatedAt *time.Time) {
		api.fail(path, func(w http.ResponseWriter, _ *http.Request) {
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"id": 7, "status": "completed", "completed_at": "2020-01-01T00:00:00Z",
				"conclusion": conclusion, "updated_at": updatedAt,
			}))
		})
	}
	setConclusion("failure", nil)
	sub := subscribe(t, restRegistry(t, client), EventCheckRunChanged, actionsArgs("check_run_id"))
	start := time.Now()
	setConclusion("success", nil)
	replay := *sub
	first := sub.poll(0, time.Minute)
	require.Len(t, first.Events, 1)
	assert.False(t, first.Truncated)
	assert.False(t, first.Events[0].Timestamp.Before(start))
	assert.Equal(t, ids(first.Events), ids(replay.poll(0, time.Minute).Events))
	updated := start.UTC().Truncate(time.Second)
	var changes []string
	for _, conclusion := range []string{"failure", "success", "failure"} {
		setConclusion(conclusion, &updated)
		out := sub.poll(0, time.Minute)
		require.Len(t, out.Events, 1)
		assert.Equal(t, updated, out.Events[0].Timestamp)
		changes = append(changes, out.Events[0].EventID)
	}
	assert.NotEqual(t, changes[0], changes[2])
}

func TestActionsJobIDsDistinguishCursorStreams(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)
	const path = "/repos/fixture/widgets/actions/jobs/7"
	observe := func() string {
		api.fail(path, actionsResponse(`{"id":7,"status":"waiting"}`))
		sub := subscribe(t, reg, EventWorkflowJobQueued, actionsArgs("job_id"))
		api.fail(path, actionsResponse(`{"id":7,"status":"queued"}`))
		out := sub.poll(0, 0)
		require.Len(t, out.Events, 1)
		return out.Events[0].EventID
	}
	first := observe()
	assert.NotEqual(t, first, observe())
}

func TestActionsRunBacklogOnlyWaitsForUpstreamInterval(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	const path = "/repos/fixture/widgets/actions/runs"
	api.fail(path, actionsResponse(`{"workflow_runs":[]}`))
	base := subscribe(t, restRegistry(t, client), EventWorkflowRunCompleted, actionsArgs(""))
	for _, seconds := range []int{0, 8, 60} {
		api.fail(path, func(w http.ResponseWriter, _ *http.Request) {
			if seconds != 0 {
				w.Header().Set("X-Poll-Interval", fmt.Sprint(seconds))
			}
			_, _ = w.Write([]byte(`{"workflow_runs":[{"id":2,"status":"completed"},{"id":1,"status":"completed"}]}`))
		})
		sub := *base
		out := sub.poll(1, 0)
		assert.Equal(t, seconds == 0, out.HasMore)
		assert.Equal(t, time.Duration(seconds)*time.Second, out.NextPoll)
	}
}

func TestActionsRunMilestonesAndDispatch(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)
	run := func(n int, status, conclusion string) *gogithub.WorkflowRun {
		r := workflowRun(7, n, status, conclusion)
		r.Event = new("workflow_dispatch")
		return r
	}
	api.setRun(7, run(1, "queued", ""))
	requested := subscribe(t, reg, EventWorkflowRunRequested, runArgs(7))
	progress := subscribe(t, reg, EventWorkflowRunInProgress, runArgs(7))
	dispatch := subscribe(t, reg, EventWorkflowDispatchCompleted, runArgs(7))
	api.setRun(7, run(1, "in_progress", ""))
	assert.Empty(t, requested.poll(0, 0).Events)
	assert.Equal(t, []string{"actions.workflow_run.in_progress:7:1"}, ids(progress.poll(0, 0).Events))
	assert.Empty(t, dispatch.poll(0, 0).Events)

	api.setRun(7, run(1, "completed", "failure"), run(2, "completed", "cancelled"), run(3, "in_progress", ""))
	assert.Equal(t, []string{"actions.workflow_run.requested:7:2", "actions.workflow_run.requested:7:3"}, ids(requested.poll(0, 0).Events))
	out := progress.poll(0, 0)
	assert.True(t, out.Truncated)
	assert.Equal(t, []string{"actions.workflow_run.in_progress:7:3"}, ids(out.Events))
	out = dispatch.poll(1, 0)
	assert.True(t, out.HasMore)
	require.Len(t, out.Events, 1)
	assert.Equal(t, "failure", out.Events[0].Data.(WorkflowRunCompletedData).Conclusion)
	assert.Equal(t, []string{"actions.workflow_dispatch.completed:7:2"}, ids(dispatch.poll(1, 0).Events))
	assert.Empty(t, dispatch.poll(0, 0).Events)
	api.setRun(8, workflowRun(8, 1, "completed", "success"))
	_, err := (&eventsSubscription{t: t, reg: reg, name: EventWorkflowDispatchCompleted, args: runArgs(8)}).pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code)
}

func TestActionsRepositoryRunInterests(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)
	const path = "/repos/fixture/widgets/actions/runs"
	api.fail(path, actionsResponse(`{"workflow_runs":[{"id":7,"status":"in_progress","event":"workflow_dispatch"},{"id":6,"status":"completed"}]}`))
	requested := subscribe(t, reg, EventWorkflowRunRequested, actionsArgs(""))
	completed := subscribe(t, reg, EventWorkflowRunCompleted, actionsArgs(""))
	dispatch := subscribe(t, reg, EventWorkflowDispatchCompleted, actionsArgs(""))
	api.fail(path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"new"`)
		if r.Header.Get("If-None-Match") == `"new"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write([]byte(`{"workflow_runs":[
			{"id":8,"status":"completed","event":"push","updated_at":"2026-12-01T10:00:01Z"},
			{"id":7,"status":"completed","event":"workflow_dispatch","conclusion":"success","updated_at":"2026-12-01T10:00:02Z"},
			{"id":6,"run_attempt":2,"status":"queued"}]}`))
	})
	assert.ElementsMatch(t, []string{"actions.workflow_run.requested:8:1", "actions.workflow_run.requested:6:2"}, ids(requested.poll(0, 0).Events))
	out := completed.poll(1, 0)
	assert.True(t, out.HasMore)
	assert.Equal(t, []string{"actions-run:8:1"}, ids(out.Events))
	assert.Equal(t, []string{"actions-run:7:1"}, ids(completed.poll(1, 0).Events))
	assert.Empty(t, completed.poll(1, 0).Events)
	assert.Equal(t, []string{"actions.workflow_dispatch.completed:7:1"}, ids(dispatch.poll(0, 0).Events))
	assert.Contains(t, api.takeRequests(), path+"?per_page=30&event=workflow_dispatch")
}

func TestActionsDeploymentLogs(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	reg := restRegistry(t, client)
	const path = "/repos/fixture/widgets/deployments"
	api.fail(path, actionsResponse(`[]`))
	created := subscribe(t, reg, EventDeploymentCreated, actionsArgs(""))
	api.fail(path, actionsResponse(`[{"id":7,"created_at":"2026-01-01T00:00:00Z","payload":"private"}]`))
	out := created.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.Equal(t, DeploymentEventData{Owner: "fixture", Repo: "widgets", DeploymentID: 7}, out.Events[0].Data)
	assertMatchesSchema(t, DeploymentCreatedContract.Definition.PayloadSchema, out.Events[0].Data)
	const statuses = path + "/7/statuses"
	api.fail(statuses, actionsResponse(`[{"id":10,"state":"queued"}]`))
	changed := subscribe(t, reg, EventDeploymentStatusCreated, actionsArgs("deployment_id"))
	api.fail(statuses, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			w.Header().Set("X-Poll-Interval", "90")
			_, _ = w.Write([]byte(`[{"id":11,"state":"in_progress"},{"id":10,"state":"queued"}]`))
			return
		}
		w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?page=2>; rel="next"`, r.Host, r.URL.Path))
		_, _ = w.Write([]byte(`[{"id":13,"state":"inactive","created_at":"2026-01-01T00:00:00Z"},{"id":12,"state":"success"}]`))
	})
	all := *changed
	assert.Equal(t, 90*time.Second, all.poll(0, 0).NextPoll, "respect the second page's interval")
	out = changed.poll(1, 0)
	assert.False(t, out.HasMore)
	assert.Equal(t, 90*time.Second, out.NextPoll)
	require.Len(t, out.Events, 1)
	assert.Equal(t, DeploymentEventData{Owner: "fixture", Repo: "widgets", DeploymentID: 7, StatusID: 11, State: "in_progress"}, out.Events[0].Data)
	assertMatchesSchema(t, DeploymentStatusCreatedContract.Definition.PayloadSchema, out.Events[0].Data)
	assert.Equal(t, []string{"actions.deployment_status.created:12"}, ids(changed.poll(1, 0).Events))
	out = changed.poll(0, time.Minute)
	assert.True(t, out.Truncated)
	assert.Empty(t, out.Events)
	assert.Empty(t, changed.poll(0, 0).Events)
}

func TestActionsForwardingWakesOnlyMatchingRESTPolls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, id, event, path, body, hint string
	}{
		{EventWorkflowRunRequested, "", "workflow_run", "actions/runs", `{"workflow_runs":[]}`, `{"action":"in_progress","workflow_run":{"id":7}}`},
		{EventWorkflowRunInProgress, "run_id", "workflow_run", "actions/runs/7", `{"id":7,"status":"queued"}`, `{"action":"in_progress","workflow_run":{"id":7}}`},
		{EventWorkflowDispatchCompleted, "run_id", "workflow_run", "actions/runs/7", `{"id":7,"status":"queued","event":"workflow_dispatch"}`, `{"action":"completed","workflow_run":{"id":7}}`},
		{EventWorkflowJobCompleted, "job_id", "workflow_job", "actions/jobs/7", `{"id":7,"status":"queued"}`, `{"action":"completed","workflow_job":{"id":7}}`},
		{EventDeploymentCreated, "", "deployment", "deployments", `[]`, `{"action":"created","deployment":{"id":7}}`},
		{EventDeploymentStatusCreated, "deployment_id", "deployment_status", "deployments/7/statuses", `[]`, `{"action":"created","deployment":{"id":7}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, client := newFakeGitHub(t)
			api.fail("/repos/fixture/widgets/"+tc.path, actionsResponse(tc.body))
			link := &fakeLink{}
			link.set(true, 1)
			reg, ef := newForwardedRegistry(t, client, link)
			sub := subscribe(t, reg, tc.name, actionsArgs(tc.id))
			api.takeRequests()
			assert.Contains(t, ForwardedWebhookEvents, tc.event)
			hint := webhookforward.Delivery{Event: tc.event, Body: []byte(tc.hint)}
			ef.onDelivery("other", "widgets", hint)
			ef.onDelivery("fixture", "widgets", webhookforward.Delivery{Event: tc.event, Body: []byte(`{}`)})
			assert.Empty(t, sub.poll(0, 0).Events)
			assert.Empty(t, api.takeRequests())
			ef.onDelivery("fixture", "widgets", hint)
			assert.Empty(t, sub.poll(0, 0).Events, "an unconfirmed webhook must not emit an occurrence")
			assert.Len(t, api.takeRequests(), 1)
		})
	}
}

func TestActionsChecksKeepPollingWithoutWebhookDeliveries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, id, path string }{
		{EventCheckRunChanged, "check_run_id", "check-runs/7"},
		{EventCheckSuiteChanged, "check_suite_id", "check-suites/7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, client := newFakeGitHub(t)
			link := &fakeLink{}
			link.set(true, 1)
			reg, _ := newForwardedRegistry(t, client, link)
			path := "/repos/fixture/widgets/" + tc.path
			api.fail(path, actionsResponse(`{"id":7,"status":"queued"}`))
			sub := subscribe(t, reg, tc.name, actionsArgs(tc.id))
			api.fail(path, actionsResponse(`{"id":7,"status":"in_progress"}`))
			out := sub.poll(0, 0)
			require.Len(t, out.Events, 1)
			assert.Equal(t, "in_progress", out.Events[0].Data.(ActionsStatusData).Status)
			assert.Equal(t, workflowRunPollInterval, out.NextPoll)
		})
	}
}
