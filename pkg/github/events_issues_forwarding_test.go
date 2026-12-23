package github

import (
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func delivery(event, body string) webhookforward.Delivery {
	return webhookforward.Delivery{Event: event, Body: []byte(body)}
}

func TestDeliveriesNameWhatTheyMayHaveChanged(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		delivery webhookforward.Delivery
		want     []string
	}{
		{"issue action", delivery("issues", `{"action":"labeled","issue":{"number":7}}`), []string{"issues", "issue:7"}},
		{"issue field added", delivery("issues", `{"action":"field_added","issue":{"number":7}}`), []string{"issues", "issue:7"}},
		{"issue status changed", delivery("issues", `{"action":"status_changed","issue":{"number":7}}`), []string{"issues", "issue:7"}},
		{"issue deleted", delivery("issues", `{"action":"deleted","issue":{"number":7}}`), nil},
		{"issue without a number", delivery("issues", `{"action":"closed","issue":{}}`), nil},
		{"comment created", delivery("issue_comment", `{"action":"created","issue":{"number":7}}`), []string{"issues", "issue:7"}},
		{"comment edited", delivery("issue_comment", `{"action":"edited","issue":{"number":7}}`), []string{"issues", "issue:7"}},
		{"comment deleted", delivery("issue_comment", `{"action":"deleted","issue":{"number":7}}`), nil},
		{"comment on a pull request", delivery("issue_comment", `{"action":"created","issue":{"number":7,"pull_request":{"url":"x"}}}`), nil},
		{"sub-issue linked", delivery("sub_issues", `{"action":"sub_issue_added","parent_issue":{"number":7},"sub_issue":{"number":9}}`), []string{"issues", "issue:7", "issue:9"}},
		{"blocked by linked", delivery("issue_dependencies", `{"action":"blocked_by_added","blocked_issue":{"number":7},"blocking_issue":{"number":9}}`), []string{"issues", "issue:7", "issue:9"}},
		{"label created", delivery("label", `{"action":"created","label":{"name":"bug"}}`), []string{"labels"}},
		{"label deleted", delivery("label", `{"action":"deleted","label":{"name":"bug"}}`), []string{"labels"}},
		{"unknown label action", delivery("label", `{"action":"archived"}`), nil},
		{"not json", delivery("issues", `not json`), nil},
		{"another event", delivery("pull_request", `{"action":"opened","issue":{"number":7}}`), nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := deliverySubjects(tc.delivery)
			assert.Equal(t, tc.want != nil, ok)
			assert.Equal(t, tc.want, got)
		})
	}
	assert.Contains(t, ForwardedWebhookEvents, "issues")
	assert.Contains(t, ForwardedWebhookEvents, "issue_comment")
	assert.Contains(t, ForwardedWebhookEvents, "sub_issues")
	assert.Contains(t, ForwardedWebhookEvents, "issue_dependencies")
	assert.Contains(t, ForwardedWebhookEvents, "label")
}

func TestDeliveriesWakeOnlyTheSubscriptionsTheyConcern(t *testing.T) {
	t.Parallel()
	api, client := newScriptedAPI(t)
	api.scriptIssue(7)
	api.scriptIssue(8)
	api.set("issues/events", []obj{})
	api.set("issues", []obj{})
	api.set("issues/comments", []obj{})
	api.set("labels", []obj{})
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)

	subs := map[string]*eventsSubscription{
		"issue 7":    subscribe(t, reg, EventIssueLifecycleChange, issueArgs(7)),
		"issue 8":    subscribe(t, reg, EventIssueLifecycleChange, issueArgs(8)),
		"repository": subscribe(t, reg, EventIssueLifecycleChange, repoArgs()),
		"labels":     subscribe(t, reg, EventLabelLifecycleChange, repoArgs()),
	}
	// woken polls every subscription, and returns the ones that read the API.
	woken := func() []string {
		var out []string
		for name, sub := range subs {
			api.take()
			sub.poll(0, 0)
			if len(api.take()) > 0 {
				out = append(out, name)
			}
		}
		return out
	}
	require.Empty(t, woken(), "forwarding covers every subscription")

	ef.onDelivery("fixture", "widgets", delivery("issue_comment", `{"action":"created","issue":{"number":7}}`))
	assert.ElementsMatch(t, []string{"issue 7", "repository"}, woken())

	ef.onDelivery("fixture", "widgets", delivery("issue_comment", `{"action":"created","issue":{"number":7,"pull_request":{"url":"x"}}}`))
	assert.Empty(t, woken(), "a comment on a pull request concerns no subscription")

	ef.onDelivery("fixture", "widgets", delivery("sub_issues", `{"action":"sub_issue_added","parent_issue":{"number":7},"sub_issue":{"number":8}}`))
	assert.ElementsMatch(t, []string{"issue 7", "issue 8", "repository"}, woken())

	ef.onDelivery("fixture", "widgets", delivery("label", `{"action":"edited","label":{"name":"bug"}}`))
	assert.ElementsMatch(t, []string{"labels"}, woken())

	ef.onDelivery("fixture", "other", delivery("label", `{"action":"edited","label":{"name":"bug"}}`))
	assert.Empty(t, woken(), "another repository's deliveries are not this one's")
}
