package github

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
)

// Webhooks can only wake these events' pollers early, and only some of them
// have one:
//
//   - A repository's hook receives repository_ruleset and
//     custom_property_values for that repository.
//   - An organization's hook receives the organization-only events: team,
//     membership, organization and custom_property, and repository_ruleset for
//     rulesets defined on the organization. Organizations are only forwarded
//     with an owner's token that has admin:org_hook; without it these events
//     are polled.
//   - Notifications, subscriptions, followers, profiles, a user's own
//     memberships and rule suites have no webhook, and enterprise webhooks are
//     not forwarded, so those events are always polled.
const (
	webhookRepositoryRuleset    = "repository_ruleset"
	webhookCustomPropertyValues = "custom_property_values"
	webhookCustomProperty       = "custom_property"
	webhookOrganization         = "organization"
	webhookMembership           = "membership"
	webhookTeam                 = "team"
)

// The subjects a delivery can name, as the targets below name what a
// subscription watches. They are matched within one repository or
// organization.
const (
	accountSubjectRulesets            = "governance:rulesets"
	accountSubjectRepositoryProps     = "governance:repository-properties"
	accountSubjectPropertyDefinitions = "governance:property-definitions"
	accountSubjectOrgMembers          = "orgs:members"
	accountSubjectTeams               = "teams:list"
	// accountSubjectTeamMembers is shared by every team in an organization: a
	// team's members include those of its child teams, so a change to one
	// team's membership can change the membership of its ancestors, which a
	// delivery does not name.
	accountSubjectTeamMembers = "teams:members"
)

func accountSubjectTeamRepositories(slug string) string {
	return "teams:repositories:" + strings.ToLower(slug)
}

func init() {
	registerEventForwarding(forwardedArea{
		webhooks:    []string{webhookRepositoryRuleset, webhookCustomPropertyValues},
		orgWebhooks: []string{webhookCustomProperty, webhookMembership, webhookOrganization, webhookRepositoryRuleset, webhookTeam},
		targets: map[string]forwardedTarget{
			EventOrgsMembershipChanged: func(sub events.Subscription) (string, string, string, bool) {
				args, ok := sub.Arguments.(OrgsMembershipChangedArgs)
				return args.Org, "", accountSubjectOrgMembers, ok
			},
			EventTeamsTeamChanged: func(sub events.Subscription) (string, string, string, bool) {
				args, ok := sub.Arguments.(TeamsTeamChangedArgs)
				return args.Org, "", accountSubjectTeams, ok
			},
			EventTeamsMembershipChanged: func(sub events.Subscription) (string, string, string, bool) {
				args, ok := sub.Arguments.(TeamsMembershipChangedArgs)
				return args.Org, "", accountSubjectTeamMembers, ok
			},
			EventTeamsRepositoryChanged: func(sub events.Subscription) (string, string, string, bool) {
				args, ok := sub.Arguments.(TeamsRepositoryChangedArgs)
				return args.Org, "", accountSubjectTeamRepositories(args.TeamSlug), ok
			},
			EventGovernanceRulesetChanged: func(sub events.Subscription) (string, string, string, bool) {
				args, ok := sub.Arguments.(RulesetChangedArgs)
				switch {
				case !ok:
					return "", "", "", false
				case args.Level == GovernanceLevelRepository:
					return args.Owner, args.Repo, accountSubjectRulesets, true
				case args.Level == GovernanceLevelOrganization:
					return args.Org, "", accountSubjectRulesets, true
				}
				return "", "", "", false
			},
			EventGovernanceCustomPropertyChanged: func(sub events.Subscription) (string, string, string, bool) {
				args, ok := sub.Arguments.(CustomPropertyChangedArgs)
				return args.Org, "", accountSubjectPropertyDefinitions, ok && args.Level == GovernanceLevelOrganization
			},
			EventGovernanceRepositoryPropertiesChanged: func(sub events.Subscription) (string, string, string, bool) {
				args, ok := sub.Arguments.(RepositoryPropertiesChangedArgs)
				return args.Owner, args.Repo, accountSubjectRepositoryProps, ok
			},
		},
		subjects: accountDeliverySubjects,
	})
}

// accountDeliverySubjects names what a delivery may have changed, for the
// deliveries that matter to these events. Rulesets and properties are named
// whatever the action, as every action changes them; membership and team
// deliveries only for the actions that can change what the events report.
func accountDeliverySubjects(d webhookforward.Delivery) []string {
	var payload struct {
		Action string `json:"action"`
		Team   struct {
			Slug string `json:"slug"`
		} `json:"team"`
	}
	switch d.Event {
	case webhookRepositoryRuleset, webhookCustomPropertyValues, webhookCustomProperty,
		webhookOrganization, webhookMembership, webhookTeam:
		if json.Unmarshal(d.Body, &payload) != nil {
			return nil
		}
	default:
		return nil
	}

	switch d.Event {
	case webhookRepositoryRuleset:
		return []string{accountSubjectRulesets}
	case webhookCustomPropertyValues:
		return []string{accountSubjectRepositoryProps}
	case webhookCustomProperty:
		return []string{accountSubjectPropertyDefinitions}
	case webhookOrganization:
		if slices.Contains([]string{"member_added", "member_removed", "member_invited"}, payload.Action) {
			return []string{accountSubjectOrgMembers}
		}
	case webhookMembership:
		if slices.Contains([]string{"added", "removed"}, payload.Action) {
			return []string{accountSubjectTeamMembers}
		}
	case webhookTeam:
		return accountTeamSubjects(payload.Action, payload.Team.Slug)
	}
	return nil
}

// accountTeamSubjects names what a team delivery changed. An edit can change
// the permission a team has on its repositories and, by moving the team, the
// members of its ancestors; a deletion removes the team's repositories and
// members along with it, and its child teams' too.
func accountTeamSubjects(action, slug string) []string {
	if slug == "" {
		return nil
	}
	switch action {
	case "created":
		return []string{accountSubjectTeams, accountSubjectTeamMembers}
	case "edited":
		return []string{accountSubjectTeams, accountSubjectTeamMembers, accountSubjectTeamRepositories(slug)}
	case "deleted":
		return []string{accountSubjectTeams, accountSubjectTeamMembers, accountSubjectTeamRepositories(slug)}
	case "added_to_repository", "removed_from_repository":
		return []string{accountSubjectTeamRepositories(slug)}
	}
	return nil
}
