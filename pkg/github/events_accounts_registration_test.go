package github

import (
	"net/http"
	"slices"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	accountNotificationEvents = []string{
		EventNotificationsInboxUpdated, EventNotificationsInboxRead,
		EventNotificationsThreadChanged, EventNotificationsRepositorySubscriptionChanged,
	}
	accountOrgEvents  = []string{EventOrgsMembershipChanged, EventOrgsMyMembershipChanged}
	accountTeamEvents = []string{EventTeamsTeamChanged, EventTeamsMembershipChanged, EventTeamsMyMembershipChanged, EventTeamsRepositoryChanged}
	accountUserEvents = []string{EventUsersFollowerChanged, EventUsersFollowingChanged}
	// get_me, which reads the profile, belongs to the default context toolset.
	accountProfileEvents    = []string{EventUsersProfileChanged}
	accountGovernanceEvents = []string{
		EventGovernanceRulesetChanged, EventGovernanceRuleSuiteEvaluated,
		EventGovernanceCustomPropertyChanged, EventGovernanceRepositoryPropertiesChanged,
	}
)

// accountEventsOf keeps the events this area defines. Other areas may offer
// events from the same toolsets, so tests of a whole registry look only at
// their own.
func accountEventsOf(listed []string) []string {
	var own []string
	for _, def := range accountEventDefinitions {
		if name := def.contract.Definition.Name; slices.Contains(listed, name) {
			own = append(own, name)
		}
	}
	return own
}

func TestAccountEventsFollowTheToolsetsThatReadTheirData(t *testing.T) {
	t.Parallel()
	_, client := newAcctFake(t)

	tests := []struct {
		name     string
		toolsets []string
		tune     func(*MCPServerConfig, *inventory.Builder)
		want     []string
	}{
		{name: "notifications", toolsets: []string{"notifications"}, want: accountNotificationEvents},
		{name: "orgs", toolsets: []string{"orgs"}, want: accountOrgEvents},
		{name: "users", toolsets: []string{"users"}, want: accountUserEvents},
		{name: "context", toolsets: []string{"context"}, want: append(append([]string{}, accountTeamEvents...), accountProfileEvents...)},
		{name: "governance", toolsets: []string{"governance"}, want: accountGovernanceEvents},
		{name: "repositories only", toolsets: []string{"repos"}},
		{
			name: "excluding the team reader keeps the readers of the other team events", toolsets: []string{"context"},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) { b.WithExcludeTools([]string{"get_teams"}) },
			want: []string{EventTeamsMembershipChanged, EventTeamsRepositoryChanged, EventUsersProfileChanged},
		},
		{
			name: "excluding the team repository reader withdraws only its event", toolsets: []string{"context"},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) { b.WithExcludeTools([]string{"list_team_repositories"}) },
			want: []string{EventTeamsTeamChanged, EventTeamsMembershipChanged, EventTeamsMyMembershipChanged, EventUsersProfileChanged},
		},
		{
			name: "excluding the member reader withdraws only the organization's membership event", toolsets: []string{"orgs"},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) { b.WithExcludeTools([]string{"list_org_members"}) },
			want: []string{EventOrgsMyMembershipChanged},
		},
		{
			name: "excluding the own-memberships reader withdraws only the caller's membership event", toolsets: []string{"orgs"},
			tune: func(_ *MCPServerConfig, b *inventory.Builder) {
				b.WithExcludeTools([]string{"list_my_org_memberships"})
			},
			want: []string{EventOrgsMembershipChanged},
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
			assert.ElementsMatch(t, tc.want, accountEventsOf(listedEvents(t, session)))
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
		assert.ElementsMatch(t, append(append([]string{}, accountNotificationEvents...), accountGovernanceEvents...), accountEventsOf(listedEvents(t, session)))
	})
}

func TestEveryAccountEventIsRegisteredAndOffered(t *testing.T) {
	t.Parallel()
	_, client := newAcctFake(t)
	session := newEventsServer(t, client, eventsServerOptions{
		flags: []string{FeatureFlagEvents}, toolsets: []string{"notifications", "orgs", "users", "context", "governance"},
	})
	var want []string
	for _, group := range [][]string{
		accountNotificationEvents, accountOrgEvents, accountTeamEvents, accountUserEvents, accountProfileEvents, accountGovernanceEvents,
	} {
		want = append(want, group...)
	}
	assert.ElementsMatch(t, want, accountEventsOf(listedEvents(t, session)), "every event this area defines is offered once its toolset is on")
	assert.Len(t, accountEventDefinitions, len(want))
	assert.Subset(t, registeredEventNames(nil), want)
}

func accountDelivery(event, body string) webhookforward.Delivery {
	return webhookforward.Delivery{Event: event, Body: []byte(body)}
}

func TestSubscriptionsToARepositoryRouteByOwnerAndRepoAsToolsDo(t *testing.T) {
	t.Parallel()
	checked := 0
	for _, def := range accountEventDefinitions {
		properties := def.contract.Definition.InputSchema.Properties
		for _, name := range []string{"owner", "repo"} {
			if property, ok := properties[name]; ok {
				assert.Equal(t, name, property.Extra["x-mcp-header"], "%s: %s", def.contract.Definition.Name, name)
				checked++
			}
		}
	}
	assert.GreaterOrEqual(t, checked, 12, "the six events that name a repository are all checked")
}

// requestedPaths are the distinct paths among the requests, in sorted order.
func requestedPaths(requests []acctRequest) []string {
	var paths []string
	for _, r := range requests {
		paths = append(paths, r.Path)
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

func TestRulesetAndPropertyDeliveriesWakeTheirSubscriptions(t *testing.T) {
	t.Parallel()
	assert.Contains(t, ForwardedWebhookEvents, "repository_ruleset")
	assert.Contains(t, ForwardedWebhookEvents, "custom_property_values")
	assert.Contains(t, ForwardedOrgWebhookEvents, "repository_ruleset")

	f, client := newAcctFake(t)
	f.list("repos/acme/widgets/rulesets")
	f.list("repos/acme/widgets/properties/values")
	f.list("orgs/acme/rulesets")
	f.list("enterprises/globex/rulesets")
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)

	rulesets := subscribe(t, reg, EventGovernanceRulesetChanged, map[string]any{"level": "repository", "owner": "acme", "repo": "widgets"})
	properties := subscribe(t, reg, EventGovernanceRepositoryPropertiesChanged, map[string]any{"owner": "acme", "repo": "widgets"})
	orgRulesets := subscribe(t, reg, EventGovernanceRulesetChanged, map[string]any{"level": "organization", "org": "acme"})
	enterpriseRulesets := subscribe(t, reg, EventGovernanceRulesetChanged, map[string]any{"level": "enterprise", "enterprise": "globex"})
	f.take()

	for range 2 {
		assert.Empty(t, rulesets.poll(0, 0).Events)
		assert.Empty(t, properties.poll(0, 0).Events)
		assert.Empty(t, orgRulesets.poll(0, 0).Events)
	}
	assert.Empty(t, f.take(), "while forwarding vouches for them, repository and organization polls cost no API requests")
	assert.Contains(t, link.watched, "acme/widgets")
	assert.Contains(t, link.watched, "acme/", "an organization's rulesets are watched through its own hook")

	assert.Empty(t, enterpriseRulesets.poll(0, 0).Events)
	assert.Equal(t, []string{"enterprises/globex/rulesets"}, requestedPaths(f.take()), "enterprise webhooks are not forwarded, so they are read on every poll")

	f.listRulesets("repos/acme/widgets/rulesets", acctRuleset(1, "active", eventsTestEpoch, eventsTestEpoch))
	f.list("repos/acme/widgets/properties/values", map[string]any{"property_name": "environment", "value": "prod"})

	// Deliveries that cannot concern these subscriptions do not cause a read.
	ef.onDelivery("acme", "other", accountDelivery("repository_ruleset", `{"action":"created"}`))
	ef.onDelivery("acme", "widgets", accountDelivery("repository_ruleset", `not json`))
	ef.onDelivery("acme", "widgets", accountDelivery("push", `{}`))
	assert.Empty(t, rulesets.poll(0, 0).Events)
	assert.Empty(t, properties.poll(0, 0).Events)
	assert.Empty(t, f.take())

	ef.onDelivery("Acme", "Widgets", accountDelivery("repository_ruleset", `{"action":"created"}`))
	out := rulesets.poll(0, 0)
	assert.Equal(t, []RulesetChangedData{{Level: "repository", Scope: "acme/widgets", RulesetID: 1, Action: RulesetCreated, Enforcement: "active"}}, acctData[RulesetChangedData](t, out))
	assert.Empty(t, properties.poll(0, 0).Events, "a ruleset delivery does not wake the property subscription")
	assert.Empty(t, orgRulesets.poll(0, 0).Events)
	assert.Equal(t, []string{"repos/acme/widgets/rulesets", "repos/acme/widgets/rulesets/1"}, requestedPaths(f.take()), "nor the organization's, which hears its own hook")

	ef.onDelivery("acme", "", accountDelivery("repository_ruleset", `{"action":"edited"}`))
	assert.Empty(t, rulesets.poll(0, 0).Events)
	assert.Empty(t, orgRulesets.poll(0, 0).Events)
	assert.Equal(t, []string{"orgs/acme/rulesets"}, requestedPaths(f.take()), "an organization delivery wakes the organization's rulesets only")

	ef.onDelivery("acme", "widgets", accountDelivery("custom_property_values", `{"action":"updated"}`))
	out = properties.poll(0, 0)
	assert.Equal(t, []RepositoryPropertiesChangedData{{Owner: "acme", Repo: "widgets", PropertyName: "environment", Action: RepositoryPropertySet}}, acctData[RepositoryPropertiesChangedData](t, out))

	polled := subscribe(t, restRegistry(t, client), EventGovernanceRepositoryPropertiesChanged, map[string]any{"owner": "acme", "repo": "widgets"})
	f.list("repos/acme/widgets/properties/values", map[string]any{"property_name": "environment", "value": "prod"}, map[string]any{"property_name": "tier", "value": "gold"})
	ef.onDelivery("acme", "widgets", accountDelivery("custom_property_values", `{"action":"updated"}`))
	want := polled.poll(0, 0)
	got := properties.poll(0, 0)
	assert.Equal(t, acctData[RepositoryPropertiesChangedData](t, want), acctData[RepositoryPropertiesChangedData](t, got), "a forwarded read yields what polling yields")
	assert.Len(t, got.Events, 1)

	// Nothing the extension reports comes from a delivery's content.
	ef.onDelivery("acme", "widgets", accountDelivery("repository_ruleset", `{"action":"deleted","repository_ruleset":{"id":99}}`))
	assert.Empty(t, rulesets.poll(0, 0).Events, "the read found nothing new, so nothing is reported")
}

func TestOrganizationDeliveriesWakeOnlyTheSubscriptionsTheyConcern(t *testing.T) {
	t.Parallel()
	for _, hook := range []string{"custom_property", "membership", "organization", "repository_ruleset", "team"} {
		assert.Contains(t, ForwardedOrgWebhookEvents, hook)
	}

	f, client := newAcctFake(t)
	for _, path := range []string{
		"orgs/acme/members", "orgs/acme/invitations", "orgs/acme/teams", "orgs/acme/teams/core/members",
		"orgs/acme/teams/core/invitations", "orgs/acme/teams/core/repos", "orgs/acme/properties/schema",
	} {
		f.list(path)
	}
	link := &fakeLink{}
	link.set(true, 1)
	reg, ef := newForwardedRegistry(t, client, link)
	subs := []*eventsSubscription{
		subscribe(t, reg, EventOrgsMembershipChanged, map[string]any{"org": "acme"}),
		subscribe(t, reg, EventTeamsTeamChanged, map[string]any{"org": "acme"}),
		subscribe(t, reg, EventTeamsMembershipChanged, map[string]any{"org": "acme", "team_slug": "core"}),
		subscribe(t, reg, EventTeamsRepositoryChanged, map[string]any{"org": "acme", "team_slug": "core"}),
		subscribe(t, reg, EventGovernanceCustomPropertyChanged, map[string]any{"level": "organization", "org": "acme"}),
	}
	f.take()

	// Each subscription is read through one path that no other reads.
	const (
		members = "orgs/acme/members"
		teams   = "orgs/acme/teams"
		inTeam  = "orgs/acme/teams/core/members"
		repos   = "orgs/acme/teams/core/repos"
		schema  = "orgs/acme/properties/schema"
	)
	pollAll := func() []string {
		for _, sub := range subs {
			sub.poll(0, 0)
		}
		var read []string
		for _, path := range requestedPaths(f.take()) {
			if slices.Contains([]string{members, teams, inTeam, repos, schema}, path) {
				read = append(read, path)
			}
		}
		return read
	}
	require.Empty(t, pollAll(), "forwarding vouches for every one of them")

	tests := []struct {
		name     string
		owner    string
		repo     string
		delivery webhookforward.Delivery
		want     []string
	}{
		{"a member is added", "acme", "", accountDelivery("organization", `{"action":"member_added"}`), []string{members}},
		{"a member is invited", "acme", "", accountDelivery("organization", `{"action":"member_invited"}`), []string{members}},
		{"a member is removed", "acme", "", accountDelivery("organization", `{"action":"member_removed"}`), []string{members}},
		{"the organization is renamed", "acme", "", accountDelivery("organization", `{"action":"renamed"}`), nil},
		{"a team is created", "acme", "", accountDelivery("team", `{"action":"created","team":{"slug":"docs"}}`), []string{teams, inTeam}},
		{"a team is edited", "acme", "", accountDelivery("team", `{"action":"edited","team":{"slug":"core"}}`), []string{teams, inTeam, repos}},
		{"another team is edited, perhaps into this one", "acme", "", accountDelivery("team", `{"action":"edited","team":{"slug":"docs"}}`), []string{teams, inTeam}},
		{"a team is deleted", "acme", "", accountDelivery("team", `{"action":"deleted","team":{"slug":"core"}}`), []string{teams, inTeam, repos}},
		{"a team gains a repository", "acme", "", accountDelivery("team", `{"action":"added_to_repository","team":{"slug":"core"}}`), []string{repos}},
		{"another team loses a repository", "acme", "", accountDelivery("team", `{"action":"removed_from_repository","team":{"slug":"docs"}}`), nil},
		{"a team gains a member", "acme", "", accountDelivery("membership", `{"action":"added","scope":"team","team":{"slug":"Core"}}`), []string{inTeam}},
		{"a child team gains a member, who is then one of its ancestors' members too", "acme", "", accountDelivery("membership", `{"action":"added","scope":"team","team":{"slug":"docs"}}`), []string{inTeam}},
		{"a team delivery names no team", "acme", "", accountDelivery("team", `{"action":"edited"}`), nil},
		{"a property is defined", "acme", "", accountDelivery("custom_property", `{"action":"created"}`), []string{schema}},
		{"a property is promoted", "acme", "", accountDelivery("custom_property", `{"action":"promoted_to_enterprise"}`), []string{schema}},
		{"another organization", "other", "", accountDelivery("organization", `{"action":"member_added"}`), nil},
		{"a repository of the organization", "acme", "widgets", accountDelivery("organization", `{"action":"member_added"}`), nil},
		{"not JSON", "acme", "", accountDelivery("team", `not json`), nil},
		{"an event no subscription concerns", "acme", "", accountDelivery("push", `{}`), nil},
	}
	for _, tc := range tests {
		ef.onDelivery(tc.owner, tc.repo, tc.delivery)
		assert.ElementsMatch(t, tc.want, pollAll(), tc.name)
	}
	assert.Contains(t, link.watched, "acme/")
}

func TestEventsWithNoWebhookAreAlwaysPolled(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		EventNotificationsInboxUpdated, EventNotificationsInboxRead, EventNotificationsThreadChanged,
		EventNotificationsRepositorySubscriptionChanged, EventOrgsMyMembershipChanged, EventTeamsMyMembershipChanged,
		EventGovernanceRuleSuiteEvaluated, EventUsersFollowerChanged, EventUsersFollowingChanged, EventUsersProfileChanged,
	} {
		assert.NotContains(t, registeredForwarding.targets, name)
	}
	for _, name := range []string{
		EventOrgsMembershipChanged, EventTeamsTeamChanged, EventTeamsMembershipChanged, EventTeamsRepositoryChanged,
		EventGovernanceRulesetChanged, EventGovernanceCustomPropertyChanged, EventGovernanceRepositoryPropertiesChanged,
	} {
		assert.Contains(t, registeredForwarding.targets, name)
	}

	// An enterprise has no hook to forward, so its events have no target.
	for name, args := range map[string]any{
		EventGovernanceRulesetChanged:        RulesetChangedArgs{Level: GovernanceLevelEnterprise, Enterprise: "globex"},
		EventGovernanceCustomPropertyChanged: CustomPropertyChangedArgs{Level: GovernanceLevelEnterprise, Enterprise: "globex"},
	} {
		_, _, _, ok := registeredForwarding.targets[name](events.Subscription{Arguments: args})
		assert.False(t, ok, name)
	}
	owner, repo, subject, ok := registeredForwarding.targets[EventGovernanceRulesetChanged](events.Subscription{Arguments: RulesetChangedArgs{Level: GovernanceLevelOrganization, Org: "acme"}})
	assert.True(t, ok)
	assert.Equal(t, [3]string{"acme", "", accountSubjectRulesets}, [3]string{owner, repo, subject}, "an organization is watched with no repository")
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
