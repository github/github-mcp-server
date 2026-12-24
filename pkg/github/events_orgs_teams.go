package github

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// Event types for organization and team membership and for the teams of an
// organization. The REST API has no change feed for any of them, so each is a
// set event: the poller reads the current members (or teams) and reports what
// differs from the set in the client's cursor.
const (
	EventOrgsMembershipChanged    = "orgs.membership.changed"
	EventOrgsMyMembershipChanged  = "orgs.my_membership.changed"
	EventTeamsTeamChanged         = "teams.team.changed"
	EventTeamsMembershipChanged   = "teams.membership.changed"
	EventTeamsMyMembershipChanged = "teams.my_membership.changed"
	EventTeamsRepositoryChanged   = "teams.repository.changed"
)

// Keys within a membership set. A subscription to one person's membership has a
// single entry. A subscription to a whole organization or team has one per
// member and one per pending invitation, as an integer that holds the ID and
// whether it is an invitation, so that the set stays compact.
const (
	membershipSingleKey           = "m"
	membershipInvitationBit       = 1
	membershipUserKeyPrefix       = "u"
	membershipInvitationKeyPrefix = "i"
)

// Actions reported by orgs.membership.changed, orgs.my_membership.changed and
// teams.membership.changed.
const (
	MembershipInvited          = "invited"
	MembershipAdded            = "added"
	MembershipRemoved          = "removed"
	MembershipInvitationClosed = "invitation_closed"
	MembershipRoleChanged      = "role_changed"
)

var membershipActions = []string{
	MembershipInvited,
	MembershipAdded,
	MembershipRemoved,
	MembershipInvitationClosed,
	MembershipRoleChanged,
}

// Actions reported by teams.team.changed.
const (
	TeamCreated = "created"
	TeamUpdated = "updated"
	TeamDeleted = "deleted"
)

var teamActions = []string{TeamCreated, TeamUpdated, TeamDeleted}

// Actions reported by teams.my_membership.changed.
const (
	MyTeamAdded   = "added"
	MyTeamRemoved = "removed"
)

var myTeamActions = []string{MyTeamAdded, MyTeamRemoved}

// Actions reported by teams.repository.changed.
const (
	TeamRepositoryAdded             = "added"
	TeamRepositoryRemoved           = "removed"
	TeamRepositoryPermissionChanged = "permission_changed"
)

var teamRepositoryActions = []string{TeamRepositoryAdded, TeamRepositoryRemoved, TeamRepositoryPermissionChanged}

// OrgsMembershipChangedArgs are the subscription arguments of
// orgs.membership.changed. With Username, one person's membership is watched,
// however large the organization. Without it, every member and pending
// invitation is, which needs the organization to have no more than
// maxTrackedSetPages*accountsPerPage of them.
type OrgsMembershipChangedArgs struct {
	Org      string `json:"org"`
	Username string `json:"username,omitempty"`
}

// OrgsMembershipChangedData is the payload of orgs.membership.changed.
// UserID is set for a member and InvitationID for a pending invitation, which
// has no user ID until it is accepted. Login is set where the member or
// invitation is still listed, so not for removed. Role is the role after the
// change, or the role the member or invitation had when it was removed.
type OrgsMembershipChangedData struct {
	Org          string `json:"org"`
	Action       string `json:"action"`
	UserID       int64  `json:"user_id,omitempty"`
	InvitationID int64  `json:"invitation_id,omitempty"`
	Login        string `json:"login,omitempty"`
	Role         string `json:"role,omitempty"`
}

// OrgsMyMembershipChangedData is the payload of orgs.my_membership.changed.
// Org is set where the organization is still listed, so not for removed.
type OrgsMyMembershipChangedData struct {
	OrgID  int64  `json:"org_id"`
	Org    string `json:"org,omitempty"`
	Action string `json:"action"`
	Role   string `json:"role,omitempty"`
}

// TeamsTeamChangedArgs are the subscription arguments of teams.team.changed.
type TeamsTeamChangedArgs struct {
	Org string `json:"org"`
}

// TeamsTeamChangedData is the payload of teams.team.changed. Slug is not set
// for deleted. Names and descriptions are omitted: they are free text.
type TeamsTeamChangedData struct {
	Org    string `json:"org"`
	TeamID int64  `json:"team_id"`
	Slug   string `json:"slug,omitempty"`
	Action string `json:"action"`
}

// TeamsMembershipChangedArgs are the subscription arguments of
// teams.membership.changed, with Username as in OrgsMembershipChangedArgs.
type TeamsMembershipChangedArgs struct {
	Org      string `json:"org"`
	TeamSlug string `json:"team_slug"`
	Username string `json:"username,omitempty"`
}

// TeamsMembershipChangedData is the payload of teams.membership.changed, with
// the fields of OrgsMembershipChangedData. Role is member or maintainer.
type TeamsMembershipChangedData struct {
	Org          string `json:"org"`
	TeamSlug     string `json:"team_slug"`
	Action       string `json:"action"`
	UserID       int64  `json:"user_id,omitempty"`
	InvitationID int64  `json:"invitation_id,omitempty"`
	Login        string `json:"login,omitempty"`
	Role         string `json:"role,omitempty"`
}

// TeamsMyMembershipChangedData is the payload of teams.my_membership.changed.
// Org and Slug are set where the team is still listed, so not for removed.
type TeamsMyMembershipChangedData struct {
	TeamID int64  `json:"team_id"`
	Org    string `json:"org,omitempty"`
	Slug   string `json:"slug,omitempty"`
	Action string `json:"action"`
}

// TeamsRepositoryChangedArgs are the subscription arguments of
// teams.repository.changed.
type TeamsRepositoryChangedArgs struct {
	Org      string `json:"org"`
	TeamSlug string `json:"team_slug"`
}

// TeamsRepositoryChangedData is the payload of teams.repository.changed.
// Repository (owner/name) and Permission are not set for removed.
type TeamsRepositoryChangedData struct {
	Org          string `json:"org"`
	TeamSlug     string `json:"team_slug"`
	Action       string `json:"action"`
	RepositoryID int64  `json:"repository_id"`
	Repository   string `json:"repository,omitempty"`
	Permission   string `json:"permission,omitempty"`
}

var (
	// OrgsMembershipChangedContract is the contract of orgs.membership.changed.
	OrgsMembershipChangedContract = events.MustContract(events.Definition{
		Name:        EventOrgsMembershipChanged,
		Title:       "Organization membership changed",
		Description: "Someone was invited to the organization, joined it, left or was removed, had an invitation withdrawn or declined, or had their role changed. With username, one person's membership is watched; without it, the whole organization is, up to 1000 members and invitations. Pending invitations are only visible to organization owners. An accepted invitation is reported as an invitation_closed and an added, in the same poll and in no fixed order.",
		InputSchema: objectSchema(map[string]*jsonschema.Schema{
			"org":      stringSchema("Organization login"),
			"username": stringSchema("Only watch this person's membership"),
		}, "org"),
		PayloadSchema: objectSchema(map[string]*jsonschema.Schema{
			"org":           stringSchema("Organization login"),
			"action":        acctEnumSchema("What happened", membershipActions),
			"user_id":       integerSchema("ID of the member, for a member"),
			"invitation_id": integerSchema("ID of the invitation, for a pending invitation"),
			"login":         stringSchema("Login, where the member or invitation is still listed"),
			"role":          stringSchema("Role after the change, or the role it had when removed: member, admin or billing_manager"),
		}, "org", "action"),
	}, func(a OrgsMembershipChangedArgs) (OrgsMembershipChangedArgs, error) {
		if err := validateAccountName("org", a.Org, true); err != nil {
			return a, err
		}
		return a, validateAccountName("username", a.Username, false)
	})

	// OrgsMyMembershipChangedContract is the contract of
	// orgs.my_membership.changed.
	OrgsMyMembershipChangedContract = events.MustContract(events.Definition{
		Name:        EventOrgsMyMembershipChanged,
		Title:       "My organization membership changed",
		Description: "The authenticated user was invited to an organization, joined one, left or was removed from one, had an invitation withdrawn or declined, or had their role changed.",
		InputSchema: objectSchema(map[string]*jsonschema.Schema{}),
		PayloadSchema: objectSchema(map[string]*jsonschema.Schema{
			"org_id": integerSchema("ID of the organization"),
			"org":    stringSchema("Organization login, where the organization is still listed"),
			"action": acctEnumSchema("What happened", membershipActions),
			"role":   stringSchema("Role after the change, or the role it had when removed: member, admin or billing_manager"),
		}, "org_id", "action"),
	}, func(a struct{}) (struct{}, error) { return a, nil })

	// TeamsTeamChangedContract is the contract of teams.team.changed.
	TeamsTeamChangedContract = events.MustContract(events.Definition{
		Name:        EventTeamsTeamChanged,
		Title:       "Organization teams changed",
		Description: "A team of the organization was created, deleted, or had its name, description, privacy, notification setting, permission or parent changed. Only teams the caller can see are watched, up to 1000.",
		InputSchema: objectSchema(map[string]*jsonschema.Schema{
			"org": stringSchema("Organization login"),
		}, "org"),
		PayloadSchema: objectSchema(map[string]*jsonschema.Schema{
			"org":     stringSchema("Organization login"),
			"team_id": integerSchema("ID of the team"),
			"slug":    stringSchema("Slug of the team, unless it was deleted"),
			"action":  acctEnumSchema("What happened to the team", teamActions),
		}, "org", "team_id", "action"),
	}, func(a TeamsTeamChangedArgs) (TeamsTeamChangedArgs, error) {
		return a, validateAccountName("org", a.Org, true)
	})

	// TeamsMembershipChangedContract is the contract of
	// teams.membership.changed.
	TeamsMembershipChangedContract = events.MustContract(events.Definition{
		Name:        EventTeamsMembershipChanged,
		Title:       "Team membership changed",
		Description: "Someone was invited to a team, joined it, left or was removed, had an invitation withdrawn or declined, or became or stopped being a maintainer. With username, one person's membership is watched; without it, the whole team is, up to 1000 members and invitations. Members of child teams count as members.",
		InputSchema: objectSchema(map[string]*jsonschema.Schema{
			"org":       stringSchema("Organization login"),
			"team_slug": stringSchema("Team slug"),
			"username":  stringSchema("Only watch this person's membership"),
		}, "org", "team_slug"),
		PayloadSchema: objectSchema(map[string]*jsonschema.Schema{
			"org":           stringSchema("Organization login"),
			"team_slug":     stringSchema("Team slug"),
			"action":        acctEnumSchema("What happened", membershipActions),
			"user_id":       integerSchema("ID of the member, for a member"),
			"invitation_id": integerSchema("ID of the invitation, for a pending invitation"),
			"login":         stringSchema("Login, where the member or invitation is still listed"),
			"role":          stringSchema("Role after the change, or the role it had when removed: member or maintainer"),
		}, "org", "team_slug", "action"),
	}, func(a TeamsMembershipChangedArgs) (TeamsMembershipChangedArgs, error) {
		if err := validateAccountName("org", a.Org, true); err != nil {
			return a, err
		}
		if err := validateAccountName("team_slug", a.TeamSlug, true); err != nil {
			return a, err
		}
		return a, validateAccountName("username", a.Username, false)
	})

	// TeamsMyMembershipChangedContract is the contract of
	// teams.my_membership.changed.
	TeamsMyMembershipChangedContract = events.MustContract(events.Definition{
		Name:        EventTeamsMyMembershipChanged,
		Title:       "My team membership changed",
		Description: "The authenticated user was added to or removed from a team. Up to 1000 teams are watched. Pending team invitations are not visible to the user and are not reported.",
		InputSchema: objectSchema(map[string]*jsonschema.Schema{}),
		PayloadSchema: objectSchema(map[string]*jsonschema.Schema{
			"team_id": integerSchema("ID of the team"),
			"org":     stringSchema("Organization login, where the team is still listed"),
			"slug":    stringSchema("Team slug, where the team is still listed"),
			"action":  acctEnumSchema("What happened", myTeamActions),
		}, "team_id", "action"),
	}, func(a struct{}) (struct{}, error) { return a, nil })

	// TeamsRepositoryChangedContract is the contract of
	// teams.repository.changed.
	TeamsRepositoryChangedContract = events.MustContract(events.Definition{
		Name:        EventTeamsRepositoryChanged,
		Title:       "Team repository access changed",
		Description: "A team was given access to a repository, lost it, or had its permission on one changed. Up to 1000 repositories are watched.",
		InputSchema: objectSchema(map[string]*jsonschema.Schema{
			"org":       stringSchema("Organization login"),
			"team_slug": stringSchema("Team slug"),
		}, "org", "team_slug"),
		PayloadSchema: objectSchema(map[string]*jsonschema.Schema{
			"org":           stringSchema("Organization login"),
			"team_slug":     stringSchema("Team slug"),
			"action":        acctEnumSchema("What happened", teamRepositoryActions),
			"repository_id": integerSchema("ID of the repository"),
			"repository":    stringSchema("Repository as owner/name, unless access was removed"),
			"permission":    stringSchema("The team's permission after the change, unless access was removed"),
		}, "org", "team_slug", "action", "repository_id"),
	}, func(a TeamsRepositoryChangedArgs) (TeamsRepositoryChangedArgs, error) {
		if err := validateAccountName("org", a.Org, true); err != nil {
			return a, err
		}
		return a, validateAccountName("team_slug", a.TeamSlug, true)
	})
)

// Membership versions pack the state (pending or active) above the role, so a
// change can be told apart: a pending member becoming active is an acceptance,
// not a role change.
const (
	membershipStatePending uint32 = 1
	membershipStateActive  uint32 = 2
	membershipStateOther   uint32 = 3
)

var membershipRoles = []string{"", "member", "admin", "billing_manager", "maintainer"}

func membershipVersion(state, role string) uint32 {
	var s uint32
	switch state {
	case "pending":
		s = membershipStatePending
	case "active":
		s = membershipStateActive
	default:
		s = membershipStateOther
	}
	r := uint32(255)
	switch role {
	case "member", "direct_member":
		r = 1
	case "admin":
		r = 2
	case "billing_manager":
		r = 3
	case "maintainer":
		r = 4
	}
	return s<<8 | r
}

func membershipRole(version uint32) string {
	if r := int(version & 0xff); r < len(membershipRoles) {
		return membershipRoles[r]
	}
	return ""
}

// membershipAction names what a change to a membership means.
func membershipAction(c setChange) string {
	oldState, newState := c.Old>>8, c.New.Version>>8
	switch c.Kind {
	case setAdded:
		if newState == membershipStatePending {
			return MembershipInvited
		}
		return MembershipAdded
	case setRemoved:
		if oldState == membershipStatePending {
			return MembershipInvitationClosed
		}
		return MembershipRemoved
	}
	switch {
	case oldState == membershipStatePending && newState != membershipStatePending:
		return MembershipAdded
	case oldState != membershipStatePending && newState == membershipStatePending:
		return MembershipInvited
	}
	return MembershipRoleChanged
}

// membershipKey keys a member by user ID and a pending invitation by its own
// ID, in one integer so that a set of both stays compact.
func membershipKey(id int64, invitation bool) string {
	key := id << 1
	if invitation {
		key |= membershipInvitationBit
	}
	return strconv.FormatInt(key, 10)
}

func parseMembershipKey(key string) (id int64, invitation bool) {
	n, ok := parseSetKey(key)
	if !ok {
		return 0, false
	}
	return n >> 1, n&membershipInvitationBit == 1
}

func membershipKeyLabel(key string) string {
	id, invitation := parseMembershipKey(key)
	prefix := membershipUserKeyPrefix
	if invitation {
		prefix = membershipInvitationKeyPrefix
	}
	return prefix + strconv.FormatInt(id, 10)
}

func isForbiddenEventError(err error) bool {
	var rpc *jsonrpc.Error
	return errors.As(err, &rpc) && rpc.Code == events.CodeForbidden
}

func isMissingEventError(err error) bool {
	var rpc *jsonrpc.Error
	return errors.As(err, &rpc) && rpc.Code == events.CodeNotFound
}

// membershipBody is the part of a membership response the pollers read.
type membershipBody struct {
	State string `json:"state"`
	Role  string `json:"role"`
	User  struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	} `json:"user"`
}

// membershipInvitation is the part of an invitation the pollers read.
type membershipInvitation struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
	Role  string `json:"role"`
}

// membershipPeople lists who belongs to something and who is invited to it:
// the people, the administrators (or maintainers) among them to give their
// role, and the pending invitations. Invitations are optional because only
// owners and maintainers can see them.
type membershipPeople struct {
	peoplePath     string
	privilegedPath string
	privilegedRole string
	invitationPath string
	// invitationRole is whether an invitation's role is the role it offers. A
	// team invitation's is the person's role in the organization, which says
	// nothing of their role in the team, so it is not reported.
	invitationRole bool
	what           string
	target         string
}

func (m membershipPeople) fetch(ctx context.Context, client *gogithub.Client) (setFetched, error) {
	read := func(path string, allowMissing bool) ([]*gogithub.User, accountsPage, bool, error) {
		users, first, found, more, err := accountsListAll[*gogithub.User](ctx, client, path, maxTrackedSetPages, "listing "+m.what, m.target, allowMissing)
		if err == nil && more {
			err = errSetTooLarge(m.what)
		}
		return users, first, found, err
	}
	// What is watched can be gone: a deleted team's members are listed as not
	// found. That is for the poller to read as everyone having left.
	people, first, found, err := read(m.peoplePath, true)
	if err != nil {
		return setFetched{}, err
	}
	if !found {
		return setFetched{Missing: true, PollHint: first.PollInterval}, nil
	}
	entries := make(map[string]setEntry, len(people))
	for _, user := range people {
		entries[membershipKey(user.GetID(), false)] = setEntry{Version: membershipVersion("active", "member"), Info: user.GetLogin()}
	}
	privileged, _, _, err := read(m.privilegedPath, false)
	if err != nil {
		return setFetched{}, err
	}
	for _, user := range privileged {
		key := membershipKey(user.GetID(), false)
		if entry, ok := entries[key]; ok {
			entry.Version = membershipVersion("active", m.privilegedRole)
			entries[key] = entry
		}
	}

	var unobserved func(key string) bool
	invitations, _, listed, more, err := accountsListAll[membershipInvitation](ctx, client, m.invitationPath, maxTrackedSetPages, "listing invitations", m.target, true)
	switch {
	case err != nil && !isForbiddenEventError(err) && !isMissingEventError(err):
		return setFetched{}, err
	case err == nil && more:
		return setFetched{}, errSetTooLarge(m.what)
	case err != nil || !listed:
		// Only owners and maintainers can list invitations. Those that were
		// pending when the list was last readable stay pending until it is.
		invitations = nil
		unobserved = func(key string) bool {
			_, invitation := parseMembershipKey(key)
			return invitation
		}
	}
	for _, invitation := range invitations {
		role := invitation.Role
		if !m.invitationRole {
			role = ""
		}
		entries[membershipKey(invitation.ID, true)] = setEntry{Version: membershipVersion("pending", role), Info: invitation.Login}
	}
	// The members and the invitations are each read up to the limit, so the
	// two together can pass it.
	if len(entries) > maxTrackedSetPages*accountsPerPage {
		return setFetched{}, errSetTooLarge(m.what)
	}
	return setFetched{Entries: entries, Unobserved: unobserved, PollHint: first.PollInterval}, nil
}

// membershipParts are the fields of a membership occurrence that the
// organization and team events share.
type membershipParts struct {
	Action       string
	UserID       int64
	InvitationID int64
	Login        string
	Role         string
}

// membershipPartsOf describes a change to a membership. A watched person's
// login is the one the subscription names; in a whole set, it is the one the
// listing gave, which a removed entry no longer has.
func membershipPartsOf(username string, c setChange) membershipParts {
	parts := membershipParts{Action: membershipAction(c), Role: membershipRole(c.Old)}
	if c.Kind != setRemoved {
		parts.Role = membershipRole(c.New.Version)
		parts.Login, _ = c.New.Info.(string)
	}
	if c.Key == membershipSingleKey {
		parts.Login = username
		return parts
	}
	if id, invitation := parseMembershipKey(c.Key); invitation {
		parts.InvitationID = id
	} else {
		parts.UserID = id
	}
	return parts
}

func orgMembersPeople(org string) membershipPeople {
	base := fmt.Sprintf("orgs/%s/", accountsSegments(org)...)
	return membershipPeople{
		peoplePath:     accountsPath(base+"members", "role", "all"),
		privilegedPath: accountsPath(base+"members", "role", "admin"),
		privilegedRole: "admin",
		invitationPath: base + "invitations",
		invitationRole: true,
		what:           "the organization's membership",
		target:         "organization",
	}
}

func teamMembersPeople(org, slug string) membershipPeople {
	base := fmt.Sprintf("orgs/%s/teams/%s/", accountsSegments(org, slug)...)
	return membershipPeople{
		peoplePath:     accountsPath(base+"members", "role", "all"),
		privilegedPath: accountsPath(base+"members", "role", "maintainer"),
		privilegedRole: "maintainer",
		invitationPath: base + "invitations",
		what:           "the team's membership",
		target:         "team",
	}
}

// fetchSingleMembership reads one person's membership of an organization or a
// team. A person who is neither a member nor invited, and one whose membership
// the caller cannot see, read the same way: as not there.
func fetchSingleMembership(ctx context.Context, client *gogithub.Client, path, target string) (setFetched, error) {
	var membership membershipBody
	page, found, err := accountsFetch(ctx, client, path, &membership, "reading membership", target, true)
	if err != nil {
		return setFetched{}, err
	}
	entries := map[string]setEntry{}
	if found {
		entries[membershipSingleKey] = setEntry{Version: membershipVersion(membership.State, membership.Role)}
	}
	return setFetched{Entries: entries, PollHint: page.PollInterval}, nil
}

func newOrgsMembershipSource() setSource[OrgsMembershipChangedArgs] {
	return setSource[OrgsMembershipChangedArgs]{
		fetch: func(ctx context.Context, client *gogithub.Client, args OrgsMembershipChangedArgs) (setFetched, error) {
			if args.Username != "" {
				return fetchSingleMembership(ctx, client, fmt.Sprintf("orgs/%s/memberships/%s", accountsSegments(args.Org, args.Username)...), "organization membership")
			}
			return orgMembersPeople(args.Org).fetch(ctx, client)
		},
		occur: func(args OrgsMembershipChangedArgs, c setChange, b setBatch) (events.Occurrence, bool) {
			parts := membershipPartsOf(args.Username, c)
			label := strings.ToLower(args.Username)
			if args.Username == "" {
				label = membershipKeyLabel(c.Key)
			}
			return events.Occurrence{
				EventID:   "org-membership:" + strings.ToLower(args.Org) + ":" + label + ":" + parts.Action + ":" + strconv.FormatInt(b.Number, 10),
				Name:      EventOrgsMembershipChanged,
				Timestamp: b.At.UTC(),
				Data: OrgsMembershipChangedData{
					Org: args.Org, Action: parts.Action, UserID: parts.UserID, InvitationID: parts.InvitationID, Login: parts.Login, Role: parts.Role,
				},
			}, true
		},
	}
}

func newTeamsMembershipSource() setSource[TeamsMembershipChangedArgs] {
	return setSource[TeamsMembershipChangedArgs]{
		fetch: func(ctx context.Context, client *gogithub.Client, args TeamsMembershipChangedArgs) (setFetched, error) {
			if args.Username != "" {
				return fetchSingleMembership(ctx, client, fmt.Sprintf("orgs/%s/teams/%s/memberships/%s", accountsSegments(args.Org, args.TeamSlug, args.Username)...), "team membership")
			}
			return teamMembersPeople(args.Org, args.TeamSlug).fetch(ctx, client)
		},
		occur: func(args TeamsMembershipChangedArgs, c setChange, b setBatch) (events.Occurrence, bool) {
			parts := membershipPartsOf(args.Username, c)
			label := strings.ToLower(args.Username)
			if args.Username == "" {
				label = membershipKeyLabel(c.Key)
			}
			return events.Occurrence{
				EventID:   "team-membership:" + strings.ToLower(args.Org+"/"+args.TeamSlug) + ":" + label + ":" + parts.Action + ":" + strconv.FormatInt(b.Number, 10),
				Name:      EventTeamsMembershipChanged,
				Timestamp: b.At.UTC(),
				Data: TeamsMembershipChangedData{
					Org: args.Org, TeamSlug: args.TeamSlug, Action: parts.Action, UserID: parts.UserID, InvitationID: parts.InvitationID, Login: parts.Login, Role: parts.Role,
				},
			}, true
		},
	}
}

// myOrgMembership is the part of a membership in the user's list of
// organizations the pollers read.
type myOrgMembership struct {
	State        string `json:"state"`
	Role         string `json:"role"`
	Organization struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	} `json:"organization"`
}

func newOrgsMyMembershipSource() setSource[struct{}] {
	return setSource[struct{}]{
		fetch: func(ctx context.Context, client *gogithub.Client, _ struct{}) (setFetched, error) {
			entries, first, _, err := accountsReadSet(ctx, client, "user/memberships/orgs", "the user's organization memberships", "listing organization memberships", "organization memberships", false,
				func(m myOrgMembership) (string, setEntry, bool) {
					return strconv.FormatInt(m.Organization.ID, 10), setEntry{Version: membershipVersion(m.State, m.Role), Info: m.Organization.Login}, m.Organization.ID > 0
				})
			if err != nil {
				return setFetched{}, err
			}
			return setFetched{Entries: entries, PollHint: first.PollInterval}, nil
		},
		occur: func(_ struct{}, c setChange, b setBatch) (events.Occurrence, bool) {
			orgID, _ := parseSetKey(c.Key)
			action := membershipAction(c)
			data := OrgsMyMembershipChangedData{OrgID: orgID, Action: action}
			if c.Kind != setRemoved {
				data.Role = membershipRole(c.New.Version)
				data.Org, _ = c.New.Info.(string)
			} else {
				data.Role = membershipRole(c.Old)
			}
			return events.Occurrence{
				EventID:   "my-org-membership:" + c.Key + ":" + action + ":" + strconv.FormatInt(b.Number, 10),
				Name:      EventOrgsMyMembershipChanged,
				Timestamp: b.At.UTC(),
				Data:      data,
			}, true
		},
	}
}

// teamSummary is the part of a team the pollers read.
type teamSummary struct {
	ID                  int64  `json:"id"`
	Slug                string `json:"slug"`
	Name                string `json:"name"`
	Description         string `json:"description"`
	Privacy             string `json:"privacy"`
	NotificationSetting string `json:"notification_setting"`
	Permission          string `json:"permission"`
	Parent              *struct {
		ID int64 `json:"id"`
	} `json:"parent"`
	Organization struct {
		Login string `json:"login"`
	} `json:"organization"`
}

func (t teamSummary) version() uint32 {
	var parent int64
	if t.Parent != nil {
		parent = t.Parent.ID
	}
	return fingerprint24(t.Slug, t.Name, t.Description, t.Privacy, t.NotificationSetting, t.Permission, strconv.FormatInt(parent, 10))
}

func newTeamsTeamSource() setSource[TeamsTeamChangedArgs] {
	return setSource[TeamsTeamChangedArgs]{
		fetch: func(ctx context.Context, client *gogithub.Client, args TeamsTeamChangedArgs) (setFetched, error) {
			entries, first, _, err := accountsReadSet(ctx, client, fmt.Sprintf("orgs/%s/teams", accountsSegments(args.Org)...), "the organization's teams", "listing teams", "organization", false,
				func(t teamSummary) (string, setEntry, bool) {
					return strconv.FormatInt(t.ID, 10), setEntry{Version: t.version(), Info: t.Slug}, t.ID > 0
				})
			if err != nil {
				return setFetched{}, err
			}
			return setFetched{Entries: entries, PollHint: first.PollInterval}, nil
		},
		occur: func(args TeamsTeamChangedArgs, c setChange, b setBatch) (events.Occurrence, bool) {
			teamID, _ := parseSetKey(c.Key)
			data := TeamsTeamChangedData{Org: args.Org, TeamID: teamID}
			switch c.Kind {
			case setAdded:
				data.Action = TeamCreated
			case setRemoved:
				data.Action = TeamDeleted
			default:
				data.Action = TeamUpdated
			}
			if c.Kind != setRemoved {
				data.Slug, _ = c.New.Info.(string)
			}
			return events.Occurrence{
				EventID:   "team:" + strings.ToLower(args.Org) + ":" + c.Key + ":" + data.Action + ":" + strconv.FormatInt(b.Number, 10),
				Name:      EventTeamsTeamChanged,
				Timestamp: b.At.UTC(),
				Data:      data,
			}, true
		},
	}
}

func newTeamsMyMembershipSource() setSource[struct{}] {
	return setSource[struct{}]{
		fetch: func(ctx context.Context, client *gogithub.Client, _ struct{}) (setFetched, error) {
			entries, first, _, err := accountsReadSet(ctx, client, "user/teams", "the user's teams", "listing the user's teams", "teams", false,
				func(t teamSummary) (string, setEntry, bool) {
					return strconv.FormatInt(t.ID, 10), setEntry{Info: [2]string{t.Organization.Login, t.Slug}}, t.ID > 0
				})
			if err != nil {
				return setFetched{}, err
			}
			return setFetched{Entries: entries, PollHint: first.PollInterval}, nil
		},
		occur: func(_ struct{}, c setChange, b setBatch) (events.Occurrence, bool) {
			if c.Kind == setChanged {
				return events.Occurrence{}, false
			}
			teamID, _ := parseSetKey(c.Key)
			data := TeamsMyMembershipChangedData{TeamID: teamID, Action: MyTeamAdded}
			if c.Kind == setRemoved {
				data.Action = MyTeamRemoved
			} else if names, ok := c.New.Info.([2]string); ok {
				data.Org, data.Slug = names[0], names[1]
			}
			return events.Occurrence{
				EventID:   "my-team-membership:" + c.Key + ":" + data.Action + ":" + strconv.FormatInt(b.Number, 10),
				Name:      EventTeamsMyMembershipChanged,
				Timestamp: b.At.UTC(),
				Data:      data,
			}, true
		},
	}
}

// teamRepository is the part of a repository listed for a team the pollers
// read.
type teamRepository struct {
	ID          int64  `json:"id"`
	FullName    string `json:"full_name"`
	RoleName    string `json:"role_name"`
	Permissions struct {
		Admin    bool `json:"admin"`
		Maintain bool `json:"maintain"`
		Push     bool `json:"push"`
		Triage   bool `json:"triage"`
		Pull     bool `json:"pull"`
	} `json:"permissions"`
}

func (r teamRepository) permission() string {
	switch {
	case r.RoleName != "":
		return r.RoleName
	case r.Permissions.Admin:
		return "admin"
	case r.Permissions.Maintain:
		return "maintain"
	case r.Permissions.Push:
		return "write"
	case r.Permissions.Triage:
		return "triage"
	case r.Permissions.Pull:
		return "read"
	}
	return ""
}

func newTeamsRepositorySource() setSource[TeamsRepositoryChangedArgs] {
	return setSource[TeamsRepositoryChangedArgs]{
		fetch: func(ctx context.Context, client *gogithub.Client, args TeamsRepositoryChangedArgs) (setFetched, error) {
			path := fmt.Sprintf("orgs/%s/teams/%s/repos", accountsSegments(args.Org, args.TeamSlug)...)
			entries, first, found, err := accountsReadSet(ctx, client, path, "the team's repositories", "listing team repositories", "team", true,
				func(r teamRepository) (string, setEntry, bool) {
					return strconv.FormatInt(r.ID, 10), setEntry{Version: fingerprint24(r.permission()), Info: r}, r.ID > 0
				})
			if err != nil {
				return setFetched{}, err
			}
			// A deleted team's repositories are listed as not found, which is
			// the team having none.
			return setFetched{Entries: entries, Missing: !found, PollHint: first.PollInterval}, nil
		},
		occur: func(args TeamsRepositoryChangedArgs, c setChange, b setBatch) (events.Occurrence, bool) {
			repoID, _ := parseSetKey(c.Key)
			data := TeamsRepositoryChangedData{Org: args.Org, TeamSlug: args.TeamSlug, RepositoryID: repoID}
			switch c.Kind {
			case setAdded:
				data.Action = TeamRepositoryAdded
			case setRemoved:
				data.Action = TeamRepositoryRemoved
			default:
				data.Action = TeamRepositoryPermissionChanged
			}
			if repo, ok := c.New.Info.(teamRepository); ok && c.Kind != setRemoved {
				data.Repository, data.Permission = repo.FullName, repo.permission()
			}
			return events.Occurrence{
				EventID:   "team-repository:" + strings.ToLower(args.Org+"/"+args.TeamSlug) + ":" + c.Key + ":" + data.Action + ":" + strconv.FormatInt(b.Number, 10),
				Name:      EventTeamsRepositoryChanged,
				Timestamp: b.At.UTC(),
				Data:      data,
			}, true
		},
	}
}
