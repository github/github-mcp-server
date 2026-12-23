package github

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestForwardingNeverReportsPullRequests(t *testing.T) {
	t.Parallel()
	api, client := newFakeGitHub(t)
	api.setIssue(9, true, issueEvent(1, "closed"))
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)

	raw, err := json.Marshal(issueArgs(9))
	require.NoError(t, err)
	for range 2 {
		ef.onDelivery("fixture", "widgets", issueDelivery("closed", 9))
		_, err = reg.Poll(context.Background(), events.PollParams{Name: EventIssueLifecycleChange, Arguments: raw})
		code, _ := rpcCode(t, err)
		assert.Equal(t, int64(events.CodeNotFound), code)
	}
	for _, request := range api.takeRequests() {
		assert.NotContains(t, request, "/events")
	}
}

func TestIssueDeliveriesNameTheIssueOfALifecycleChange(t *testing.T) {
	t.Parallel()
	for _, action := range issueLifecycleActions {
		assert.Equal(t, []string{"issue:7"}, issueDeliverySubjects(issueDelivery(action, 7)), action)
	}
	for _, d := range []webhookforward.Delivery{
		issueDelivery("edited", 7),
		issueDelivery("opened", 7),
		issueDelivery("closed", 0),
		runDelivery("completed", 7),
		{Event: "issues", Body: []byte(`not json`)},
	} {
		assert.Empty(t, issueDeliverySubjects(d), "%s %s", d.Event, d.Body)
	}
}
