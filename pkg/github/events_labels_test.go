package github

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func labelDoc(id int, name, color, description string) issueObj {
	return issueObj{"id": id, "name": name, "color": color, "description": description}
}

func labelData(t *testing.T, o events.Occurrence) LabelLifecycleChangedData {
	t.Helper()
	assert.Equal(t, EventLabelLifecycleChange, o.Name)
	data, ok := o.Data.(LabelLifecycleChangedData)
	require.True(t, ok)
	assertMatchesSchema(t, LabelLifecycleChangedContract.Definition.PayloadSchema, data)
	return data
}

func TestLabelsAreReportedWhenCreatedEditedAndDeleted(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.set("labels", []issueObj{labelDoc(1, "bug", "d73a4a", "Broken"), labelDoc(2, "docs", "0075ca", ""), labelDoc(3, "old", "ffffff", "Retired")})
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventLabelLifecycleChange, issueRepoArgs())

	api.advance(time.Minute)
	api.set("labels", []issueObj{
		labelDoc(4, "new", "00ff00", "Fresh"),
		labelDoc(1, "defect", "b60205", "Broken"),
		labelDoc(2, "docs", "0075ca", ""),
	})
	out := sub.poll(0, 0)
	before, after := labelItem{ID: 1, Name: "bug", Color: "d73a4a", Description: "Broken"}, labelItem{ID: 1, Name: "defect", Color: "b60205", Description: "Broken"}
	assert.Equal(t, []string{"label-created:4", LabelEditedEventID(1, before.digest(), after.digest(), api.clock), "label-deleted:3"}, ids(out.Events))
	assert.False(t, out.HasMore)
	assert.False(t, out.Truncated)

	var got []LabelLifecycleChangedData
	for _, o := range out.Events {
		got = append(got, labelData(t, o))
		assert.Equal(t, api.clock, o.Timestamp, "a change is dated by GitHub's clock when it was seen")
	}
	assert.Equal(t, []LabelLifecycleChangedData{
		{Owner: "fixture", Repo: "widgets", LabelID: 4, Action: "created", Label: "new", Color: "00ff00"},
		{Owner: "fixture", Repo: "widgets", LabelID: 1, Action: "edited", Label: "defect", PreviousLabel: "bug", Color: "b60205", Changes: []string{"name", "color"}},
		{Owner: "fixture", Repo: "widgets", LabelID: 3, Action: "deleted", Label: "old"},
	}, got)
	assert.Empty(t, sub.poll(0, 0).Events, "each change is reported once")

	api.set("labels", []issueObj{labelDoc(4, "new", "00ff00", "Changed"), labelDoc(1, "defect", "b60205", "Broken"), labelDoc(2, "docs", "0075ca", "")})
	out = sub.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.Equal(t, LabelLifecycleChangedData{Owner: "fixture", Repo: "widgets", LabelID: 4, Action: "edited", Label: "new", Color: "00ff00", Changes: []string{"description"}}, labelData(t, out.Events[0]))
}

func TestAQuietLabelSetCostsNoRateLimit(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	var labels []issueObj
	for i := 1; i <= 150; i++ {
		labels = append(labels, labelDoc(i, fmt.Sprintf("label-%03d", i), "ededed", ""))
	}
	api.set("labels", labels)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventLabelLifecycleChange, issueRepoArgs())
	cursor := *sub.cursor
	api.take()

	out := sub.poll(0, 0)
	assert.Empty(t, out.Events)
	assert.Equal(t, cursor, out.Cursor, "nothing changed, so the position did not")
	requests := api.take()
	require.Len(t, requests, 2, "both pages are checked")
	for _, request := range requests {
		assert.True(t, strings.HasSuffix(request, " 304"), request)
	}

	// A change on the second page is found, and costs a full read.
	labels[120] = labelDoc(121, "renamed", "ededed", "")
	api.set("labels", labels)
	out = sub.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.Equal(t, "edited", labelData(t, out.Events[0]).Action)
	api.take()
	assert.Empty(t, sub.poll(0, 0).Events)
	for _, request := range api.take() {
		assert.True(t, strings.HasSuffix(request, " 304"), request)
	}
}

func TestALabelAddedPastAFullPageIsFound(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	var labels []issueObj
	for i := 1; i <= labelsPerPage; i++ {
		labels = append(labels, labelDoc(i, fmt.Sprintf("label-%03d", i), "ededed", ""))
	}
	api.set("labels", labels)
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventLabelLifecycleChange, issueRepoArgs())

	api.set("labels", append(labels, labelDoc(900, "zzz", "ededed", "")))
	out := sub.poll(0, 0)
	assert.Equal(t, []string{"label-created:900"}, ids(out.Events))
}

func TestLabelChangesAreReportedAcrossPollsWhenThereAreMany(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.set("labels", []issueObj{})
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventLabelLifecycleChange, issueRepoArgs())

	var labels []issueObj
	for i := 1; i <= 5; i++ {
		labels = append(labels, labelDoc(i, fmt.Sprintf("l%d", i), "ededed", ""))
	}
	api.set("labels", labels)

	var got [][]string
	for range 4 {
		out := sub.poll(2, 0)
		got = append(got, ids(out.Events))
		if !out.HasMore {
			break
		}
	}
	assert.Equal(t, [][]string{{"label-created:1", "label-created:2"}, {"label-created:3", "label-created:4"}, {"label-created:5"}}, got)
	assert.Empty(t, sub.poll(0, 0).Events)
}

func TestALostLabelSnapshotIsReportedAsAGap(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.set("labels", []issueObj{labelDoc(1, "bug", "d73a4a", "")})
	clientFunc := func() eventsClientFunc {
		return func(context.Context) (*gogithub.Client, error) { return client, nil }
	}
	newPoller := func() events.Poller {
		return events.TypedPoller[LabelLifecycleChangedArgs]((&restLabelPoller{client: clientFunc(), snapshots: &labelSnapshotStore{byKey: map[string]*labelSnapshot{}}}).poll)
	}
	sub, err := LabelLifecycleChangedContract.Subscribe(json.RawMessage(`{"owner":"fixture","repo":"widgets"}`))
	require.NoError(t, err)

	first := newPoller()
	res, err := first.Poll(t.Context(), sub, events.PollRequest{MaxEvents: 10})
	require.NoError(t, err)
	assert.Empty(t, res.Events)
	assert.False(t, res.Truncated)

	api.set("labels", []issueObj{labelDoc(1, "bug", "d73a4a", ""), labelDoc(2, "new", "ededed", "")})
	// A process that never saw the earlier labels cannot say what changed.
	restarted, err := newPoller().Poll(t.Context(), sub, events.PollRequest{State: res.State, MaxEvents: 10})
	require.NoError(t, err)
	assert.True(t, restarted.Truncated)
	assert.Empty(t, restarted.Events)

	again, err := first.Poll(t.Context(), sub, events.PollRequest{State: res.State, MaxEvents: 10})
	require.NoError(t, err)
	assert.Equal(t, []string{"label-created:2"}, ids(again.Events))
	assert.False(t, again.Truncated)

	_, err = first.Poll(t.Context(), sub, events.PollRequest{State: json.RawMessage(`{"d":""}`), MaxEvents: 10})
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(jsonrpc.CodeInvalidParams), code)
}

func TestLabelUpstreamFailures(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	reg := restRegistry(t, client)

	_, err := (&eventsSubscription{t: t, reg: reg, name: EventLabelLifecycleChange, args: issueRepoArgs()}).pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code)

	var labels []issueObj
	for i := 1; i <= (maxLabelPages+1)*labelsPerPage; i++ {
		labels = append(labels, labelDoc(i, fmt.Sprintf("label-%d", i), "ededed", ""))
	}
	api.set("labels", labels)
	_, err = (&eventsSubscription{t: t, reg: reg, name: EventLabelLifecycleChange, args: issueRepoArgs()}).pollErr(0, 0)
	code, _ = rpcCode(t, err)
	assert.Equal(t, int64(events.CodeResourceExhausted), code, "more labels than can be watched")
}

func TestALabelChangedAndChangedBackReportsEachTime(t *testing.T) {
	t.Parallel()
	api, client := newScriptedIssueAPI(t)
	api.set("labels", []issueObj{labelDoc(1, "bug", "d73a4a", "")})
	reg := restRegistry(t, client)
	sub := subscribe(t, reg, EventLabelLifecycleChange, issueRepoArgs())

	seen := map[string]bool{}
	for _, color := range []string{"ffffff", "d73a4a", "ffffff"} {
		api.advance(time.Minute)
		api.set("labels", []issueObj{labelDoc(1, "bug", color, "")})
		out := sub.poll(0, 0)
		require.Len(t, out.Events, 1)
		assert.False(t, seen[out.Events[0].EventID], "event IDs are not reused: %s", out.Events[0].EventID)
		seen[out.Events[0].EventID] = true
	}
}
