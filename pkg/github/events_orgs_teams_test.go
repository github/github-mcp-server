package github

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func acctMember(id int64, login string, privileged bool) map[string]any {
	return map[string]any{"id": id, "login": login, "_privileged": privileged}
}

// acctRoleFilter answers a members list asked for one role with the members
// marked privileged, as the API answers role=admin or role=maintainer.
func acctRoleFilter(role string) func(url.Values, []any) []any {
	return func(q url.Values, items []any) []any {
		if q.Get("role") != role {
			return items
		}
		var out []any
		for _, item := range items {
			if item.(map[string]any)["_privileged"] == true {
				out = append(out, item)
			}
		}
		return out
	}
}

func acctInvitation(id int64, login, role string) map[string]any {
	return map[string]any{"id": id, "login": login, "role": role}
}

func TestOrgMembershipReportsEveryChangeToTheMembersAndInvitations(t *testing.T) {
	t.Parallel()
	f, reg := acctRegistry(t)
	members := func(items ...any) { f.list("orgs/acme/members", items...).filter = acctRoleFilter("admin") }
	members(acctMember(1, "ada", true), acctMember(2, "grace", false))
	f.list("orgs/acme/invitations")
	sub := subscribe(t, reg, EventOrgsMembershipChanged, map[string]any{"org": "acme"})

	steps := []struct {
		name   string
		change func()
		want   []OrgsMembershipChangedData
	}{
		{"invited", func() { f.list("orgs/acme/invitations", acctInvitation(900, "linus", "direct_member")) },
			[]OrgsMembershipChangedData{{Org: "acme", Action: MembershipInvited, InvitationID: 900, Login: "linus", Role: "member"}}},
		{"joined", func() {
			f.list("orgs/acme/invitations")
			members(acctMember(1, "ada", true), acctMember(2, "grace", false), acctMember(3, "linus", false))
		}, []OrgsMembershipChangedData{
			{Org: "acme", Action: MembershipAdded, UserID: 3, Login: "linus", Role: "member"},
			{Org: "acme", Action: MembershipInvitationClosed, InvitationID: 900, Role: "member"},
		}},
		{"roles changed", func() {
			members(acctMember(1, "ada", false), acctMember(2, "grace", true), acctMember(3, "linus", false))
		},
			[]OrgsMembershipChangedData{
				{Org: "acme", Action: MembershipRoleChanged, UserID: 1, Login: "ada", Role: "member"},
				{Org: "acme", Action: MembershipRoleChanged, UserID: 2, Login: "grace", Role: "admin"},
			}},
		{"removed", func() { members(acctMember(1, "ada", false), acctMember(3, "linus", false)) },
			[]OrgsMembershipChangedData{{Org: "acme", Action: MembershipRemoved, UserID: 2, Role: "admin"}}},
		{"invitation withdrawn", func() { f.list("orgs/acme/invitations", acctInvitation(901, "alan", "admin")) },
			[]OrgsMembershipChangedData{{Org: "acme", Action: MembershipInvited, InvitationID: 901, Login: "alan", Role: "admin"}}},
	}
	for _, step := range steps {
		step.change()
		out := sub.poll(0, 0)
		assert.ElementsMatch(t, step.want, acctData[OrgsMembershipChangedData](t, out), step.name)
		for _, e := range out.Events {
			assertMatchesSchema(t, OrgsMembershipChangedContract.Definition.PayloadSchema, e.Data)
		}
		assert.Empty(t, sub.poll(0, 0).Events, step.name+": reported once")
	}

	f.list("orgs/acme/invitations")
	out := sub.poll(0, 0)
	assert.Equal(t, []OrgsMembershipChangedData{{Org: "acme", Action: MembershipInvitationClosed, InvitationID: 901, Role: "admin"}}, acctData[OrgsMembershipChangedData](t, out))
	assert.Regexp(t, regexp.MustCompile(`^org-membership:acme:i901:invitation_closed:\d+$`), out.Events[0].EventID)
}

func TestOrgMembershipWithoutAccessToInvitationsStillReportsMembers(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]int{"forbidden": http.StatusForbidden, "missing": http.StatusNotFound} {
		t.Run(name, func(t *testing.T) {
			f, reg := acctRegistry(t)
			f.list("orgs/acme/members", acctMember(1, "ada", false)).filter = acctRoleFilter("admin")
			f.fail("orgs/acme/invitations", status)
			sub := subscribe(t, reg, EventOrgsMembershipChanged, map[string]any{"org": "acme"})

			f.list("orgs/acme/members", acctMember(1, "ada", false), acctMember(2, "grace", false)).filter = acctRoleFilter("admin")
			out := sub.poll(0, 0)
			assert.Equal(t, []OrgsMembershipChangedData{{Org: "acme", Action: MembershipAdded, UserID: 2, Login: "grace", Role: "member"}}, acctData[OrgsMembershipChangedData](t, out))
		})
	}
}

func TestOrgMembershipOfOnePersonWorksForAnyOrganizationSize(t *testing.T) {
	t.Parallel()
	f, reg := acctRegistry(t)
	var many []any
	for i := range 1500 {
		many = append(many, acctMember(int64(i+1), "u"+strconv.Itoa(i+1), false))
	}
	f.list("orgs/acme/members", many...)
	whole := &eventsSubscription{t: t, reg: reg, name: EventOrgsMembershipChanged, args: map[string]any{"org": "acme"}}
	_, err := whole.pollErr(0, 0)
	require.Error(t, err)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeResourceExhausted), code, "too many members to track as a set")

	// Not a member nor invited: not there, which is not an error.
	sub := subscribe(t, reg, EventOrgsMembershipChanged, map[string]any{"org": "acme", "username": "Octo"})
	f.object("orgs/acme/memberships/Octo", map[string]any{"state": "pending", "role": "member"})
	out := sub.poll(0, 0)
	assert.Equal(t, []OrgsMembershipChangedData{{Org: "acme", Action: MembershipInvited, Login: "Octo", Role: "member"}}, acctData[OrgsMembershipChangedData](t, out))
	assert.Regexp(t, regexp.MustCompile(`^org-membership:acme:octo:invited:\d+$`), out.Events[0].EventID)

	f.object("orgs/acme/memberships/Octo", map[string]any{"state": "active", "role": "member"})
	assert.Equal(t, MembershipAdded, acctData[OrgsMembershipChangedData](t, sub.poll(0, 0))[0].Action, "accepting is joining, not a role change")

	f.object("orgs/acme/memberships/Octo", map[string]any{"state": "active", "role": "admin"})
	assert.Equal(t, MembershipRoleChanged, acctData[OrgsMembershipChangedData](t, sub.poll(0, 0))[0].Action)

	f.remove("orgs/acme/memberships/Octo")
	out = sub.poll(0, 0)
	assert.Equal(t, []OrgsMembershipChangedData{{Org: "acme", Action: MembershipRemoved, Login: "Octo", Role: "admin"}}, acctData[OrgsMembershipChangedData](t, out))
}

func TestOrgsThatDoNotExistCannotBeWatched(t *testing.T) {
	t.Parallel()
	_, reg := acctRegistry(t)
	for _, tc := range []struct {
		event string
		args  map[string]any
	}{
		{EventOrgsMembershipChanged, map[string]any{"org": "ghost"}},
		{EventTeamsTeamChanged, map[string]any{"org": "ghost"}},
		{EventTeamsMembershipChanged, map[string]any{"org": "ghost", "team_slug": "core"}},
		{EventTeamsRepositoryChanged, map[string]any{"org": "ghost", "team_slug": "core"}},
	} {
		sub := &eventsSubscription{t: t, reg: reg, name: tc.event, args: tc.args}
		_, err := sub.pollErr(0, 0)
		require.Error(t, err, tc.event)
		code, _ := rpcCode(t, err)
		assert.Equal(t, int64(events.CodeNotFound), code, tc.event)
	}
}

func TestInvitationsThatBecomeUnreadableAreNotReportedAsClosed(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]int{"forbidden": http.StatusForbidden, "missing": http.StatusNotFound} {
		t.Run(name, func(t *testing.T) {
			f, reg := acctRegistry(t)
			members := func(items ...any) { f.list("orgs/acme/members", items...).filter = acctRoleFilter("admin") }
			members(acctMember(1, "ada", false))
			f.list("orgs/acme/invitations", acctInvitation(900, "linus", "direct_member"))
			sub := subscribe(t, reg, EventOrgsMembershipChanged, map[string]any{"org": "acme"})

			f.fail("orgs/acme/invitations", status)
			members(acctMember(1, "ada", false), acctMember(2, "grace", false))
			out := sub.poll(0, 0)
			assert.Equal(t, []OrgsMembershipChangedData{{Org: "acme", Action: MembershipAdded, UserID: 2, Login: "grace", Role: "member"}}, acctData[OrgsMembershipChangedData](t, out),
				"the member is reported and the invitation that cannot be seen is not taken to be closed")
			assert.Empty(t, sub.poll(0, 0).Events)

			// Once they can be read again, what happened to them meanwhile is.
			f.list("orgs/acme/invitations")
			out = sub.poll(0, 0)
			assert.Equal(t, []OrgsMembershipChangedData{{Org: "acme", Action: MembershipInvitationClosed, InvitationID: 900, Role: "member"}}, acctData[OrgsMembershipChangedData](t, out))
		})
	}
}

func TestMembershipOfAnOrganizationAndTeamTogetherIsBoundedAsOne(t *testing.T) {
	t.Parallel()
	f, reg := acctRegistry(t)
	var members, invitations []any
	for i := range 600 {
		members = append(members, acctMember(int64(i+1), "u"+strconv.Itoa(i+1), false))
	}
	for i := range 450 {
		invitations = append(invitations, acctInvitation(int64(1000+i), "i"+strconv.Itoa(i), "direct_member"))
	}
	f.list("orgs/acme/members", members...)
	f.list("orgs/acme/invitations", invitations[:300]...)
	sub := subscribe(t, reg, EventOrgsMembershipChanged, map[string]any{"org": "acme"})

	f.list("orgs/acme/invitations", invitations...)
	_, err := sub.pollErr(0, 0)
	require.Error(t, err, "600 members and 450 invitations are more than the 1000 that can be tracked")
	code, data := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeResourceExhausted), code)
	assert.Contains(t, data, "tracked_set_size")
}

func TestInvitationsThatCannotBeListedCountTowardsTheTrackedLimit(t *testing.T) {
	t.Parallel()
	f, reg := acctRegistry(t)
	var members, invitations []any
	for i := range 700 {
		members = append(members, acctMember(int64(i+1), "u"+strconv.Itoa(i+1), false))
	}
	for i := range 300 {
		invitations = append(invitations, acctInvitation(int64(1000+i), "i"+strconv.Itoa(i), "direct_member"))
	}
	f.list("orgs/acme/members", members...)
	f.list("orgs/acme/invitations", invitations...)
	sub := subscribe(t, reg, EventOrgsMembershipChanged, map[string]any{"org": "acme"})

	// The invitations stay in the cursor while they cannot be read, so the
	// next member is one too many.
	f.fail("orgs/acme/invitations", http.StatusForbidden)
	f.list("orgs/acme/members", append(members, acctMember(701, "u701", false))...)
	_, err := sub.pollErr(0, 0)
	require.Error(t, err)
	code, data := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeResourceExhausted), code)
	assert.Contains(t, data, "tracked_set_size")
}

func TestATeamThatIsDeletedHasItsMembersInvitationsAndRepositoriesRemoved(t *testing.T) {
	t.Parallel()
	f, reg := acctRegistry(t)
	f.list("orgs/acme/teams/core/members", acctMember(1, "ada", true), acctMember(2, "grace", false)).filter = acctRoleFilter("maintainer")
	f.list("orgs/acme/teams/core/invitations", acctInvitation(70, "linus", "direct_member"))
	f.list("orgs/acme/teams/core/repos", acctTeamRepo(100, "acme/widgets", "write"))
	members := subscribe(t, reg, EventTeamsMembershipChanged, map[string]any{"org": "acme", "team_slug": "core"})
	repos := subscribe(t, reg, EventTeamsRepositoryChanged, map[string]any{"org": "acme", "team_slug": "core"})

	for _, path := range []string{"orgs/acme/teams/core/members", "orgs/acme/teams/core/invitations", "orgs/acme/teams/core/repos"} {
		f.remove(path)
	}
	assert.ElementsMatch(t, []TeamsMembershipChangedData{
		{Org: "acme", TeamSlug: "core", Action: MembershipRemoved, UserID: 1, Role: "maintainer"},
		{Org: "acme", TeamSlug: "core", Action: MembershipRemoved, UserID: 2, Role: "member"},
		{Org: "acme", TeamSlug: "core", Action: MembershipInvitationClosed, InvitationID: 70},
	}, acctData[TeamsMembershipChangedData](t, members.poll(0, 0)), "the poll reports the removals, not that the team is not found")
	assert.Equal(t, []TeamsRepositoryChangedData{{Org: "acme", TeamSlug: "core", Action: TeamRepositoryRemoved, RepositoryID: 100}},
		acctData[TeamsRepositoryChangedData](t, repos.poll(0, 0)))
	assert.Empty(t, members.poll(0, 0).Events)
	assert.Empty(t, repos.poll(0, 0).Events)
}

func acctMyOrg(id int64, login, state, role string) map[string]any {
	return map[string]any{"state": state, "role": role, "organization": map[string]any{"id": id, "login": login}}
}

func TestMyOrganizationMembershipFollowsInvitationsAcceptanceAndRemoval(t *testing.T) {
	t.Parallel()
	f, reg := acctRegistry(t)
	f.list("user/memberships/orgs", acctMyOrg(5, "acme", "active", "member"))
	sub := subscribe(t, reg, EventOrgsMyMembershipChanged, map[string]any{})

	for _, step := range []struct {
		name   string
		change func()
		want   OrgsMyMembershipChangedData
	}{
		{"invited", func() {
			f.list("user/memberships/orgs", acctMyOrg(5, "acme", "active", "member"), acctMyOrg(6, "beta", "pending", "member"))
		}, OrgsMyMembershipChangedData{OrgID: 6, Org: "beta", Action: MembershipInvited, Role: "member"}},
		{"accepted", func() {
			f.list("user/memberships/orgs", acctMyOrg(5, "acme", "active", "member"), acctMyOrg(6, "beta", "active", "member"))
		}, OrgsMyMembershipChangedData{OrgID: 6, Org: "beta", Action: MembershipAdded, Role: "member"}},
		{"promoted", func() {
			f.list("user/memberships/orgs", acctMyOrg(5, "acme", "active", "admin"), acctMyOrg(6, "beta", "active", "member"))
		}, OrgsMyMembershipChangedData{OrgID: 5, Org: "acme", Action: MembershipRoleChanged, Role: "admin"}},
		{"removed", func() { f.list("user/memberships/orgs", acctMyOrg(5, "acme", "active", "admin")) },
			OrgsMyMembershipChangedData{OrgID: 6, Action: MembershipRemoved, Role: "member"}},
	} {
		step.change()
		out := sub.poll(0, 0)
		assert.Equal(t, []OrgsMyMembershipChangedData{step.want}, acctData[OrgsMyMembershipChangedData](t, out), step.name)
		assertMatchesSchema(t, OrgsMyMembershipChangedContract.Definition.PayloadSchema, out.Events[0].Data)
		assert.Regexp(t, regexp.MustCompile(`^my-org-membership:\d+:`+step.want.Action+`:\d+$`), out.Events[0].EventID, step.name)
	}
}

func acctTeam(id int64, slug, name string) map[string]any {
	return map[string]any{"id": id, "slug": slug, "name": name, "privacy": "closed", "permission": "pull", "organization": map[string]any{"login": "acme"}}
}

func TestTeamsAreReportedWhenCreatedEditedAndDeleted(t *testing.T) {
	t.Parallel()
	f, reg := acctRegistry(t)
	f.list("orgs/acme/teams", acctTeam(1, "core", "Core"), acctTeam(2, "docs", "Docs"))
	sub := subscribe(t, reg, EventTeamsTeamChanged, map[string]any{"org": "acme"})

	renamed := acctTeam(1, "core", "Core team")
	reparented := acctTeam(3, "infra", "Infra")
	reparented["parent"] = map[string]any{"id": 1}
	f.list("orgs/acme/teams", renamed, acctTeam(3, "infra", "Infra"))
	out := sub.poll(0, 0)
	assert.Equal(t, []TeamsTeamChangedData{
		{Org: "acme", TeamID: 1, Slug: "core", Action: TeamUpdated},
		{Org: "acme", TeamID: 2, Action: TeamDeleted},
		{Org: "acme", TeamID: 3, Slug: "infra", Action: TeamCreated},
	}, acctData[TeamsTeamChangedData](t, out))
	for _, e := range out.Events {
		assertMatchesSchema(t, TeamsTeamChangedContract.Definition.PayloadSchema, e.Data)
	}
	assert.Empty(t, sub.poll(0, 0).Events)

	f.list("orgs/acme/teams", renamed, reparented)
	out = sub.poll(0, 0)
	assert.Equal(t, []TeamsTeamChangedData{{Org: "acme", TeamID: 3, Slug: "infra", Action: TeamUpdated}}, acctData[TeamsTeamChangedData](t, out), "a new parent is an update")
}

func TestTeamMembershipReportsMembersMaintainersAndInvitations(t *testing.T) {
	t.Parallel()
	f, reg := acctRegistry(t)
	members := func(items ...any) {
		f.list("orgs/acme/teams/core/members", items...).filter = acctRoleFilter("maintainer")
	}
	members(acctMember(1, "ada", true))
	f.list("orgs/acme/teams/core/invitations")
	sub := subscribe(t, reg, EventTeamsMembershipChanged, map[string]any{"org": "acme", "team_slug": "core"})

	f.list("orgs/acme/teams/core/invitations", acctInvitation(70, "linus", "member"))
	members(acctMember(1, "ada", false), acctMember(2, "grace", true))
	out := sub.poll(0, 0)
	assert.ElementsMatch(t, []TeamsMembershipChangedData{
		{Org: "acme", TeamSlug: "core", Action: MembershipRoleChanged, UserID: 1, Login: "ada", Role: "member"},
		{Org: "acme", TeamSlug: "core", Action: MembershipAdded, UserID: 2, Login: "grace", Role: "maintainer"},
		{Org: "acme", TeamSlug: "core", Action: MembershipInvited, InvitationID: 70, Login: "linus"},
	}, acctData[TeamsMembershipChangedData](t, out))
	for _, e := range out.Events {
		assertMatchesSchema(t, TeamsMembershipChangedContract.Definition.PayloadSchema, e.Data)
	}

	members(acctMember(2, "grace", true))
	out = sub.poll(0, 0)
	assert.Equal(t, []TeamsMembershipChangedData{{Org: "acme", TeamSlug: "core", Action: MembershipRemoved, UserID: 1, Role: "member"}}, acctData[TeamsMembershipChangedData](t, out))
}

func TestTeamMembershipOfOnePerson(t *testing.T) {
	t.Parallel()
	f, reg := acctRegistry(t)
	sub := subscribe(t, reg, EventTeamsMembershipChanged, map[string]any{"org": "acme", "team_slug": "core", "username": "octo"})

	f.object("orgs/acme/teams/core/memberships/octo", map[string]any{"state": "active", "role": "member"})
	out := sub.poll(0, 0)
	assert.Equal(t, []TeamsMembershipChangedData{{Org: "acme", TeamSlug: "core", Action: MembershipAdded, Login: "octo", Role: "member"}}, acctData[TeamsMembershipChangedData](t, out))
	assert.Regexp(t, regexp.MustCompile(`^team-membership:acme/core:octo:added:\d+$`), out.Events[0].EventID)

	f.object("orgs/acme/teams/core/memberships/octo", map[string]any{"state": "active", "role": "maintainer"})
	assert.Equal(t, MembershipRoleChanged, acctData[TeamsMembershipChangedData](t, sub.poll(0, 0))[0].Action)

	f.remove("orgs/acme/teams/core/memberships/octo")
	assert.Equal(t, MembershipRemoved, acctData[TeamsMembershipChangedData](t, sub.poll(0, 0))[0].Action)
}

func TestMyTeamsAreReportedWhenJoinedAndLeft(t *testing.T) {
	t.Parallel()
	f, reg := acctRegistry(t)
	f.list("user/teams", acctTeam(1, "core", "Core"))
	sub := subscribe(t, reg, EventTeamsMyMembershipChanged, map[string]any{})

	renamed := acctTeam(1, "core", "Renamed")
	f.list("user/teams", renamed, acctTeam(2, "docs", "Docs"))
	out := sub.poll(0, 0)
	assert.Equal(t, []TeamsMyMembershipChangedData{{TeamID: 2, Org: "acme", Slug: "docs", Action: MyTeamAdded}}, acctData[TeamsMyMembershipChangedData](t, out), "a team being edited is not a membership change")
	assertMatchesSchema(t, TeamsMyMembershipChangedContract.Definition.PayloadSchema, out.Events[0].Data)

	f.list("user/teams", acctTeam(2, "docs", "Docs"))
	out = sub.poll(0, 0)
	assert.Equal(t, []TeamsMyMembershipChangedData{{TeamID: 1, Action: MyTeamRemoved}}, acctData[TeamsMyMembershipChangedData](t, out))
	assert.Regexp(t, regexp.MustCompile(`^my-team-membership:1:removed:\d+$`), out.Events[0].EventID)
}

func acctTeamRepo(id int64, fullName, role string) map[string]any {
	return map[string]any{"id": id, "full_name": fullName, "role_name": role}
}

func TestTeamRepositoryAccessIsReportedWhenGrantedChangedAndRemoved(t *testing.T) {
	t.Parallel()
	f, reg := acctRegistry(t)
	f.list("orgs/acme/teams/core/repos", acctTeamRepo(100, "acme/widgets", "read"))
	sub := subscribe(t, reg, EventTeamsRepositoryChanged, map[string]any{"org": "acme", "team_slug": "core"})

	f.list("orgs/acme/teams/core/repos", acctTeamRepo(100, "acme/widgets", "write"), acctTeamRepo(101, "acme/gadgets", "admin"))
	out := sub.poll(0, 0)
	assert.Equal(t, []TeamsRepositoryChangedData{
		{Org: "acme", TeamSlug: "core", Action: TeamRepositoryPermissionChanged, RepositoryID: 100, Repository: "acme/widgets", Permission: "write"},
		{Org: "acme", TeamSlug: "core", Action: TeamRepositoryAdded, RepositoryID: 101, Repository: "acme/gadgets", Permission: "admin"},
	}, acctData[TeamsRepositoryChangedData](t, out))
	for _, e := range out.Events {
		assertMatchesSchema(t, TeamsRepositoryChangedContract.Definition.PayloadSchema, e.Data)
	}

	f.list("orgs/acme/teams/core/repos", acctTeamRepo(101, "acme/gadgets", "admin"))
	out = sub.poll(0, 0)
	assert.Equal(t, []TeamsRepositoryChangedData{{Org: "acme", TeamSlug: "core", Action: TeamRepositoryRemoved, RepositoryID: 100}}, acctData[TeamsRepositoryChangedData](t, out))
}
