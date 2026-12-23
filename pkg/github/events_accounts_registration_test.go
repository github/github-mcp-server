package github

import (
	"net/http"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	notificationEvents = []string{
		EventNotificationsInboxUpdated, EventNotificationsInboxRead,
		EventNotificationsThreadChanged, EventNotificationsRepositorySubscriptionChanged,
	}
	orgEvents  = []string{EventOrgsMembershipChanged, EventOrgsMyMembershipChanged}
	teamEvents = []string{EventTeamsTeamChanged, EventTeamsMembershipChanged, EventTeamsMyMembershipChanged, EventTeamsRepositoryChanged}
	userEvents = []string{EventUsersFollowerChanged, EventUsersFollowingChanged}
	// get_me, which reads the profile, belongs to the default context toolset.
	profileEvents = []string{EventUsersProfileChanged}
	govEvents     = []string{
		EventGovernanceRulesetChanged, EventGovernanceRuleSuiteEvaluated,
		EventGovernanceCustomPropertyChanged, EventGovernanceRepositoryPropertiesChanged,
	}
)

func TestAccountEventsFollowTheToolsetsThatReadTheirData(t *testing.T) {
	t.Parallel()
	_, client := newAcctFake(t)

	tests := []struct {
		name     string
		toolsets []string
		tune     func(*MCPServerConfig, *inventory.Builder)
		want     []string
	}{
		{name: "notifications", toolsets: []string{"notifications"}, want: notificationEvents},
		{name: "orgs", toolsets: []string{"orgs"}, want: orgEvents},
		{name: "users", toolsets: []string{"users"}, want: userEvents},
		{name: "context", toolsets: []string{"context"}, want: append(append([]string{}, teamEvents...), profileEvents...)},
		{name: "governance", toolsets: []string{"governance"}, want: govEvents},
		{name: "repositories only", toolsets: []string{"repos"}},
		{
			name: "excluding the team reader keeps the member reader's event", toolsets: []string{"context"},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) { b.WithExcludeTools([]string{"get_teams"}) },
			want: []string{EventTeamsMembershipChanged, EventUsersProfileChanged},
		},
		{
			name: "excluding the notification list withdraws three of its events", toolsets: []string{"notifications"},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) { b.WithExcludeTools([]string{"list_notifications"}) },
			want: []string{EventNotificationsThreadChanged},
		},
		{
			name: "an allowlist naming the reader offers its events", toolsets: []string{},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) { b.WithTools([]string{"custom_properties_read"}) },
			want: []string{EventGovernanceCustomPropertyChanged, EventGovernanceRepositoryPropertiesChanged},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			session := newEventsServer(t, client, eventsServerOptions{flags: []string{FeatureFlagEvents}, toolsets: tc.toolsets, tune: tc.tune})
			assert.ElementsMatch(t, tc.want, listedEvents(t, session))
		})
	}

	t.Run("without the flag", func(t *testing.T) {
		t.Parallel()
		session := newEventsServer(t, client, eventsServerOptions{toolsets: []string{"notifications", "orgs", "users", "context", "governance"}})
		assert.Empty(t, listedEvents(t, session))
	})

	t.Run("lockdown does not hide events that carry no repository content", func(t *testing.T) {
		t.Parallel()
		session := newEventsServer(t, client, eventsServerOptions{flags: []string{FeatureFlagEvents}, toolsets: []string{"notifications", "governance"}, lockdown: true})
		assert.ElementsMatch(t, append(append([]string{}, notificationEvents...), govEvents...), listedEvents(t, session))
	})
}

func TestEveryAccountEventHasABackendAndAReaderTool(t *testing.T) {
	t.Parallel()
	_, client := newAcctFake(t)
	session := newEventsServer(t, client, eventsServerOptions{
		flags: []string{FeatureFlagEvents}, toolsets: []string{"notifications", "orgs", "users", "context", "governance"},
	})
	var want []string
	for _, group := range [][]string{notificationEvents, orgEvents, teamEvents, userEvents, profileEvents, govEvents} {
		want = append(want, group...)
	}
	assert.Subset(t, listedEvents(t, session), want, "every event this area defines is offered once its toolset is on")
	assert.Len(t, accountEventDefinitions, len(want))
}

func webhookDelivery(event, body string) webhookforward.Delivery {
	return webhookforward.Delivery{Event: event, Body: []byte(body)}
}

func TestRulesetAndPropertyDeliveriesWakeTheirSubscriptions(t *testing.T) {
	t.Parallel()
	assert.Contains(t, ForwardedWebhookEvents, "repository_ruleset")
	assert.Contains(t, ForwardedWebhookEvents, "custom_property_values")

	f, client := newAcctFake(t)
	f.list("repos/acme/widgets/rulesets")
	f.list("repos/acme/widgets/properties/values")
	f.list("orgs/acme/rulesets")
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)

	rulesets := subscribe(t, reg, EventGovernanceRulesetChanged, map[string]any{"level": "repository", "owner": "acme", "repo": "widgets"})
	properties := subscribe(t, reg, EventGovernanceRepositoryPropertiesChanged, map[string]any{"owner": "acme", "repo": "widgets"})
	orgRulesets := subscribe(t, reg, EventGovernanceRulesetChanged, map[string]any{"level": "organization", "org": "acme"})
	f.take()

	for range 2 {
		assert.Empty(t, rulesets.poll(0, 0).Events)
		assert.Empty(t, properties.poll(0, 0).Events)
	}
	assert.Empty(t, f.take(), "while forwarding vouches for them, repository polls cost no API requests")
	assert.Empty(t, orgRulesets.poll(0, 0).Events)
	assert.NotEmpty(t, f.take(), "an organization's rulesets have no repository hook to hear about them, so they are read on every poll")

	f.list("repos/acme/widgets/rulesets", acctRuleset(1, "active", eventsTestEpoch, eventsTestEpoch))
	f.list("repos/acme/widgets/properties/values", map[string]any{"property_name": "environment", "value": "prod"})

	// Deliveries that cannot concern these subscriptions do not cause a read.
	ef.onDelivery("acme", "other", webhookDelivery("repository_ruleset", `{"action":"created"}`))
	ef.onDelivery("acme", "widgets", webhookDelivery("repository_ruleset", `not json`))
	ef.onDelivery("acme", "widgets", webhookDelivery("push", `{}`))
	assert.Empty(t, rulesets.poll(0, 0).Events)
	assert.Empty(t, properties.poll(0, 0).Events)
	assert.Empty(t, f.take())

	ef.onDelivery("Acme", "Widgets", webhookDelivery("repository_ruleset", `{"action":"created"}`))
	out := rulesets.poll(0, 0)
	assert.Equal(t, []RulesetChangedData{{Level: "repository", Scope: "acme/widgets", RulesetID: 1, Action: RulesetCreated, Enforcement: "active"}}, acctData[RulesetChangedData](t, out))
	assert.Empty(t, properties.poll(0, 0).Events, "a ruleset delivery does not wake the property subscription")

	ef.onDelivery("acme", "widgets", webhookDelivery("custom_property_values", `{"action":"updated"}`))
	out = properties.poll(0, 0)
	assert.Equal(t, []RepositoryPropertiesChangedData{{Owner: "acme", Repo: "widgets", PropertyName: "environment", Action: RepositoryPropertySet}}, acctData[RepositoryPropertiesChangedData](t, out))

	polled := subscribe(t, restRegistry(t, client), EventGovernanceRepositoryPropertiesChanged, map[string]any{"owner": "acme", "repo": "widgets"})
	f.list("repos/acme/widgets/properties/values", map[string]any{"property_name": "environment", "value": "prod"}, map[string]any{"property_name": "tier", "value": "gold"})
	ef.onDelivery("acme", "widgets", webhookDelivery("custom_property_values", `{"action":"updated"}`))
	want := polled.poll(0, 0)
	got := properties.poll(0, 0)
	assert.Equal(t, acctData[RepositoryPropertiesChangedData](t, want), acctData[RepositoryPropertiesChangedData](t, got), "a forwarded read yields what polling yields")
	assert.Len(t, got.Events, 1)

	// Nothing the extension reports comes from a delivery's content.
	ef.onDelivery("acme", "widgets", webhookDelivery("repository_ruleset", `{"action":"deleted","repository_ruleset":{"id":99}}`))
	assert.Empty(t, rulesets.poll(0, 0).Events, "the read found nothing new, so nothing is reported")
}

func TestUnreachableDeliveriesAreNotMistakenForSubjects(t *testing.T) {
	t.Parallel()
	for _, d := range []webhookforward.Delivery{
		webhookDelivery("team", `{"action":"created"}`),
		webhookDelivery("membership", `{"action":"added"}`),
		webhookDelivery("organization", `{"action":"member_added"}`),
		webhookDelivery("custom_property", `{"action":"created"}`),
		webhookDelivery("member", `{"action":"added"}`),
	} {
		_, ok := deliverySubject(d)
		assert.False(t, ok, d.Event)
	}
	subject, ok := deliverySubject(webhookDelivery("repository_ruleset", `{"action":"edited"}`))
	assert.True(t, ok)
	assert.Equal(t, forwardedSubjectRulesets, subject)

	// Wake-ups only name subscriptions whose events can be forwarded.
	for _, name := range []string{EventGovernanceRulesetChanged, EventGovernanceRepositoryPropertiesChanged} {
		_, ok := forwardedTargets[name]
		assert.True(t, ok, name)
	}
	target := forwardedTargets[EventGovernanceRulesetChanged]
	_, _, _, ok = target(events.Subscription{Arguments: RulesetChangedArgs{Level: GovernanceLevelOrganization, Org: "acme"}})
	assert.False(t, ok)
	_, _, _, ok = target(events.Subscription{Arguments: RulesetChangedArgs{Level: GovernanceLevelRepository, Owner: "acme", Repo: "widgets"}})
	assert.True(t, ok)
}

func TestAForwardedSubscriptionReadsEveryPollWhileTheLinkIsDown(t *testing.T) {
	t.Parallel()
	f, client := newAcctFake(t)
	f.list("repos/acme/widgets/properties/values", map[string]any{"property_name": "environment", "value": "dev"})
	link := &fakeLink{}
	link.set(false, 0)
	reg, _ := newForwardedRegistry(t, client, link)
	sub := subscribe(t, reg, EventGovernanceRepositoryPropertiesChanged, map[string]any{"owner": "acme", "repo": "widgets"})

	f.list("repos/acme/widgets/properties/values", map[string]any{"property_name": "environment", "value": "prod"})
	out := sub.poll(0, 0)
	require.Len(t, out.Events, 1, "with the link down, every poll reads")
	assert.Equal(t, http.StatusOK, f.take()[0].Status)
}
