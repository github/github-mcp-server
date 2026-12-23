package github

import (
	"encoding/json"
	"maps"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
)

// This file registers the events for notifications, organizations, teams,
// users and governance: which tool gates each, which backend serves it, and
// which webhook deliveries can wake its poller.

// accountEventDefinitions gate each event on the tool that reads the same data,
// so a connection that cannot read it is never offered the event. The
// organization events have no read tool of their own, so they follow the
// toolset that reads organizations and teams.
var accountEventDefinitions = []eventDefinition{
	{contract: NotificationsInboxUpdatedContract, reader: "list_notifications"},
	{contract: NotificationsInboxReadContract, reader: "list_notifications"},
	{contract: NotificationsThreadChangedContract, reader: "get_notification_details"},
	{contract: NotificationsRepositorySubscriptionChangedContract, reader: "list_notifications"},
	{contract: OrgsMembershipChangedContract, reader: "search_orgs"},
	{contract: OrgsMyMembershipChangedContract, reader: "search_orgs"},
	{contract: TeamsTeamChangedContract, reader: "get_teams"},
	{contract: TeamsMembershipChangedContract, reader: "get_team_members"},
	{contract: TeamsMyMembershipChangedContract, reader: "get_teams"},
	{contract: TeamsRepositoryChangedContract, reader: "get_teams"},
	{contract: RulesetChangedContract, reader: "repository_ruleset_read"},
	{contract: RuleSuiteEvaluatedContract, reader: "repository_ruleset_read"},
	{contract: CustomPropertyChangedContract, reader: "custom_properties_read"},
	{contract: RepositoryPropertiesChangedContract, reader: "custom_properties_read"},
	{contract: UsersFollowerChangedContract, reader: "search_users"},
	{contract: UsersFollowingChangedContract, reader: "search_users"},
	{contract: UsersProfileChangedContract, reader: "get_me"},
}

// addAccountEventBackends adds the REST pollers for these events.
func addAccountEventBackends(backends EventBackends, client eventsClientFunc) {
	maps.Copy(backends, EventBackends{
		EventNotificationsInboxUpdated:                  {Poller: newRESTNotificationInboxPoller(client)},
		EventNotificationsInboxRead:                     {Poller: newSetPoller(client, newNotificationInboxReadSource())},
		EventNotificationsThreadChanged:                 {Poller: newSetPoller(client, newNotificationThreadSource())},
		EventNotificationsRepositorySubscriptionChanged: {Poller: newSetPoller(client, newNotificationRepositorySubscriptionSource())},
		EventOrgsMembershipChanged:                      {Poller: newSetPoller(client, newOrgsMembershipSource())},
		EventOrgsMyMembershipChanged:                    {Poller: newSetPoller(client, newOrgsMyMembershipSource())},
		EventTeamsTeamChanged:                           {Poller: newSetPoller(client, newTeamsTeamSource())},
		EventTeamsMembershipChanged:                     {Poller: newSetPoller(client, newTeamsMembershipSource())},
		EventTeamsMyMembershipChanged:                   {Poller: newSetPoller(client, newTeamsMyMembershipSource())},
		EventTeamsRepositoryChanged:                     {Poller: newSetPoller(client, newTeamsRepositorySource())},
		EventGovernanceRulesetChanged:                   {Poller: newSetPoller(client, newRulesetSource())},
		EventGovernanceRuleSuiteEvaluated:               {Poller: newRESTRuleSuitePoller(client)},
		EventGovernanceCustomPropertyChanged:            {Poller: newSetPoller(client, newCustomPropertySource())},
		EventGovernanceRepositoryPropertiesChanged:      {Poller: newSetPoller(client, newRepositoryPropertiesSource())},
		EventUsersFollowerChanged:                       {Poller: newSetPoller(client, newFollowSource("followers", EventUsersFollowerChanged, FollowerGained, FollowerLost))},
		EventUsersFollowingChanged:                      {Poller: newSetPoller(client, newFollowSource("following", EventUsersFollowingChanged, FollowingFollowed, FollowingUnfollowed))},
		EventUsersProfileChanged:                        {Poller: newSetPoller(client, newProfileSource())},
	})
}

// Webhook events that can wake a poller early. A repository's forwarding hook
// receives the repository's own events only: the organization, team,
// membership and custom_property events exist only on organization and
// enterprise webhooks, which the repository-scoped forwarder cannot create,
// and notifications and followers have no webhook at all. Those events are
// polled.
const (
	webhookRepositoryRuleset      = "repository_ruleset"
	webhookCustomPropertyValues   = "custom_property_values"
	forwardedSubjectRulesets      = "rulesets"
	forwardedSubjectRepoProperies = "properties"
)

func init() {
	eventDefinitions = append(eventDefinitions, accountEventDefinitions...)
	ForwardedWebhookEvents = append(ForwardedWebhookEvents, webhookRepositoryRuleset, webhookCustomPropertyValues)

	forwardedTargets[EventGovernanceRulesetChanged] = func(sub events.Subscription) (string, string, string, bool) {
		args, ok := sub.Arguments.(RulesetChangedArgs)
		if !ok || args.Level != GovernanceLevelRepository {
			return "", "", "", false
		}
		return args.Owner, args.Repo, forwardedSubjectRulesets, true
	}
	forwardedTargets[EventGovernanceRepositoryPropertiesChanged] = func(sub events.Subscription) (string, string, string, bool) {
		args, ok := sub.Arguments.(RepositoryPropertiesChangedArgs)
		return args.Owner, args.Repo, forwardedSubjectRepoProperies, ok
	}
}

// accountsDeliverySubject names what a delivery may have changed, for the
// deliveries that matter to these events. A ruleset delivery is for a ruleset
// defined on the repository, whatever the action.
func accountsDeliverySubject(d webhookforward.Delivery) (string, bool) {
	switch d.Event {
	case webhookRepositoryRuleset:
		if json.Valid(d.Body) {
			return forwardedSubjectRulesets, true
		}
	case webhookCustomPropertyValues:
		if json.Valid(d.Body) {
			return forwardedSubjectRepoProperies, true
		}
	}
	return "", false
}
