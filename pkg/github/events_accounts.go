package github

// This file registers the events for notifications, organizations, teams,
// users and governance: which tool gates each and which pollers serve them.
// Which webhook deliveries can wake the pollers is registered in
// events_accounts_forwarding.go.

// accountEventDefinitions gate each event on the tool that reads the same data,
// so a connection that cannot read it is never offered the event.
// orgs.my_membership.changed is the exception: no tool lists the caller's own
// organization memberships, so it follows search_orgs, the closest organization
// reader.
var accountEventDefinitions = []eventDefinition{
	{contract: NotificationsInboxUpdatedContract, reader: "list_notifications"},
	{contract: NotificationsInboxReadContract, reader: "list_notifications"},
	{contract: NotificationsThreadChangedContract, reader: "get_notification_details"},
	{contract: NotificationsRepositorySubscriptionChangedContract, reader: "list_notifications"},
	{contract: OrgsMembershipChangedContract, reader: "list_org_members"},
	{contract: OrgsMyMembershipChangedContract, reader: "search_orgs"},
	{contract: TeamsTeamChangedContract, reader: "get_teams"},
	{contract: TeamsMembershipChangedContract, reader: "get_team_members"},
	{contract: TeamsMyMembershipChangedContract, reader: "get_teams"},
	{contract: TeamsRepositoryChangedContract, reader: "list_team_repositories"},
	{contract: RulesetChangedContract, reader: "repository_ruleset_read"},
	{contract: RuleSuiteEvaluatedContract, reader: "repository_ruleset_read"},
	{contract: CustomPropertyChangedContract, reader: "custom_properties_read"},
	{contract: RepositoryPropertiesChangedContract, reader: "custom_properties_read"},
	{contract: UsersFollowerChangedContract, reader: "search_users"},
	{contract: UsersFollowingChangedContract, reader: "search_users"},
	{contract: UsersProfileChangedContract, reader: "get_me"},
}

func init() {
	registerEventArea(eventArea{
		definitions: accountEventDefinitions,
		rest:        accountRESTBackends,
	})
}

// accountRESTBackends are the REST pollers for these events.
func accountRESTBackends(client eventsClientFunc) EventBackends {
	return EventBackends{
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
	}
}
