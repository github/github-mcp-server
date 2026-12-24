package github

import (
	"context"
	"encoding/json"
	"fmt"

	ghErrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/ifc"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/scopes"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Readers for the data behind orgs.membership.changed,
// orgs.my_membership.changed and teams.repository.changed, so that those
// events are offered next to a tool
// that returns the same information.

const (
	orgMembersStateActive  = "active"
	orgMembersStatePending = "pending"
)

type ListOrgMembersInput struct {
	Org     string `json:"org"`
	State   string `json:"state,omitempty"`
	Role    string `json:"role,omitempty"`
	Page    *int   `json:"page,omitempty"`
	PerPage *int   `json:"perPage,omitempty"`
}

// MinimalOrgMember is a member or a pending invitation of an organization.
type MinimalOrgMember struct {
	Login        string `json:"login,omitempty"`
	UserID       int64  `json:"user_id,omitempty"`
	InvitationID int64  `json:"invitation_id,omitempty"`
	Email        string `json:"email,omitempty"`
	Role         string `json:"role,omitempty"`
}

type ListOrgMembersOutput struct {
	State     string             `json:"state"`
	Items     []MinimalOrgMember `json:"items"`
	NextPage  int                `json:"nextPage"`
	PrevPage  int                `json:"prevPage"`
	FirstPage int                `json:"firstPage"`
	LastPage  int                `json:"lastPage"`
}

type ListTeamRepositoriesInput struct {
	Org      string `json:"org"`
	TeamSlug string `json:"team_slug"`
	Page     *int   `json:"page,omitempty"`
	PerPage  *int   `json:"perPage,omitempty"`
}

// MinimalTeamRepository is a repository a team has access to.
type MinimalTeamRepository struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
	Private  bool   `json:"private"`
	RoleName string `json:"role_name,omitempty"`
}

type ListTeamRepositoriesOutput struct {
	Items     []MinimalTeamRepository `json:"items"`
	NextPage  int                     `json:"nextPage"`
	PrevPage  int                     `json:"prevPage"`
	FirstPage int                     `json:"firstPage"`
	LastPage  int                     `json:"lastPage"`
}

// normalizeAccountListArguments zeroes unset pagination and drops
// differently-cased duplicates of the routing keys, as the other context tools do.
func normalizeAccountListArguments(routingKeys ...string) inventory.InputNormalizer {
	return func(raw json.RawMessage) (json.RawMessage, error) {
		args, err := normalizeRepositoryArguments(raw)
		if err != nil {
			return nil, err
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(args, &fields); err != nil {
			return nil, err
		}
		return normalizeContextRoutingKeys(args, fields, routingKeys...)
	}
}

// ListOrgMembers creates a tool to list the members or the pending invitations of an organization.
// The role filter and the tool shape are adapted from github/github-mcp-server#1508.
func ListOrgMembers(t translations.TranslationHelperFunc) inventory.ServerTool {
	schema := WithPagination(&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"org": {
				Type:        "string",
				Description: t("TOOL_LIST_ORG_MEMBERS_ORG_DESCRIPTION", "Organization login"),
			},
			"state": {
				Type:        "string",
				Description: t("TOOL_LIST_ORG_MEMBERS_STATE_DESCRIPTION", "'active' lists the members (default). 'pending' lists invitations that have not been accepted, which only organization owners can read."),
				Enum:        []any{orgMembersStateActive, orgMembersStatePending},
			},
			"role": {
				Type:        "string",
				Description: t("TOOL_LIST_ORG_MEMBERS_ROLE_DESCRIPTION", "Filter active members by role: 'admin' (owners), 'member' (non-owners) or 'all' (default). Members are then reported with that role; with 'all' no role is reported. Ignored for pending invitations."),
				Enum:        []any{"all", "admin", "member"},
			},
		},
		Required: []string{"org"},
	})

	return NewTool[ListOrgMembersInput, *ListOrgMembersOutput](
		ToolsetMetadataOrgs,
		mcp.Tool{
			Name:        "list_org_members",
			Description: t("TOOL_LIST_ORG_MEMBERS_DESCRIPTION", "List the members of an organization, or its pending invitations. If the caller is not a member of the organization, only public members are returned. Results are paginated; the response includes `nextPage`, `prevPage`, `firstPage` and `lastPage` fields. To get the next page, use the `nextPage` value as the `page` parameter."),
			Annotations: &mcp.ToolAnnotations{
				Title:        t("TOOL_LIST_ORG_MEMBERS_USER_TITLE", "List organization members"),
				ReadOnlyHint: true,
			},
			InputSchema: schema,
		},
		scopes.RequireAll(scopes.ReadOrg),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, input ListOrgMembersInput) (*mcp.CallToolResult, *ListOrgMembersOutput, error) {
			if input.Org == "" {
				return utils.NewToolResultError("missing required parameter: org"), nil, nil
			}
			state := input.State
			if state == "" {
				state = orgMembersStateActive
			}
			if state != orgMembersStateActive && state != orgMembersStatePending {
				return utils.NewToolResultError("invalid state: must be 'active' or 'pending'"), nil, nil
			}
			role := input.Role
			switch role {
			case "", "all", "admin", "member":
			default:
				return utils.NewToolResultError("invalid role: must be 'all', 'admin' or 'member'"), nil, nil
			}
			pagination := repositoryPagination(input.Page, input.PerPage)
			listOptions := github.ListOptions{Page: pagination.Page, PerPage: pagination.PerPage}

			client, err := deps.GetClient(ctx)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get GitHub client: %w", err)
			}

			output := &ListOrgMembersOutput{State: state, Items: []MinimalOrgMember{}}
			if state == orgMembersStatePending {
				invitations, resp, err := client.Organizations.ListPendingOrgInvitations(ctx, input.Org, &listOptions)
				if resp != nil {
					defer func() { _ = resp.Body.Close() }()
				}
				if err != nil {
					return ghErrors.NewGitHubAPIErrorResponse(ctx, "failed to list pending organization invitations", resp, err), nil, nil
				}
				for _, invitation := range invitations {
					output.Items = append(output.Items, MinimalOrgMember{
						Login:        invitation.GetLogin(),
						InvitationID: invitation.GetID(),
						Email:        invitation.GetEmail(),
						Role:         invitation.GetRole(),
					})
				}
				output.setPages(resp)
			} else {
				members, resp, err := client.Organizations.ListMembers(ctx, input.Org, &github.ListMembersOptions{Role: role, ListOptions: listOptions})
				if resp != nil {
					defer func() { _ = resp.Body.Close() }()
				}
				if err != nil {
					return ghErrors.NewGitHubAPIErrorResponse(ctx, "failed to list organization members", resp, err), nil, nil
				}
				reportedRole := ""
				if role == "admin" || role == "member" {
					reportedRole = role
				}
				for _, member := range members {
					output.Items = append(output.Items, MinimalOrgMember{Login: member.GetLogin(), UserID: member.GetID(), Role: reportedRole})
				}
				output.setPages(resp)
			}

			result := MarshalledTextResult(output)
			// Membership is maintained by GitHub (trusted); invitations carry
			// email addresses, so the roster is private like a team roster.
			result = attachStaticIFCLabel(ctx, deps, result, ifc.LabelTeam())
			return result, output, nil
		},
		normalizeAccountListArguments("org"),
	)
}

func (o *ListOrgMembersOutput) setPages(resp *github.Response) {
	o.NextPage, o.PrevPage, o.FirstPage, o.LastPage = resp.NextPage, resp.PrevPage, resp.FirstPage, resp.LastPage
}

type ListMyOrgMembershipsInput struct {
	State   string `json:"state,omitempty"`
	Page    *int   `json:"page,omitempty"`
	PerPage *int   `json:"perPage,omitempty"`
}

// MinimalOrgMembership is the authenticated user's membership of an organization.
type MinimalOrgMembership struct {
	OrgID int64  `json:"org_id"`
	Org   string `json:"org"`
	State string `json:"state"`
	Role  string `json:"role"`
}

type ListMyOrgMembershipsOutput struct {
	Items     []MinimalOrgMembership `json:"items"`
	NextPage  int                    `json:"nextPage"`
	PrevPage  int                    `json:"prevPage"`
	FirstPage int                    `json:"firstPage"`
	LastPage  int                    `json:"lastPage"`
}

// ListMyOrgMemberships creates a tool to list the authenticated user's organization memberships.
func ListMyOrgMemberships(t translations.TranslationHelperFunc) inventory.ServerTool {
	schema := WithPagination(&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"state": {
				Type:        "string",
				Description: t("TOOL_LIST_MY_ORG_MEMBERSHIPS_STATE_DESCRIPTION", "Only memberships in this state: 'active', or 'pending' for invitations the user has not accepted. Both by default."),
				Enum:        []any{orgMembersStateActive, orgMembersStatePending},
			},
		},
	})

	return NewTool[ListMyOrgMembershipsInput, *ListMyOrgMembershipsOutput](
		ToolsetMetadataOrgs,
		mcp.Tool{
			Name:        "list_my_org_memberships",
			Description: t("TOOL_LIST_MY_ORG_MEMBERSHIPS_DESCRIPTION", "List the organizations the authenticated user belongs to or has been invited to, with their state and role in each. Results are paginated; the response includes `nextPage`, `prevPage`, `firstPage` and `lastPage` fields. To get the next page, use the `nextPage` value as the `page` parameter."),
			Annotations: &mcp.ToolAnnotations{
				Title:        t("TOOL_LIST_MY_ORG_MEMBERSHIPS_USER_TITLE", "List my organization memberships"),
				ReadOnlyHint: true,
			},
			InputSchema: schema,
		},
		scopes.RequireAll(scopes.ReadOrg),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, input ListMyOrgMembershipsInput) (*mcp.CallToolResult, *ListMyOrgMembershipsOutput, error) {
			if input.State != "" && input.State != orgMembersStateActive && input.State != orgMembersStatePending {
				return utils.NewToolResultError("invalid state: must be 'active' or 'pending'"), nil, nil
			}
			pagination := repositoryPagination(input.Page, input.PerPage)

			client, err := deps.GetClient(ctx)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get GitHub client: %w", err)
			}

			memberships, resp, err := client.Organizations.ListOrgMemberships(ctx, &github.ListOrgMembershipsOptions{
				State:   input.State,
				Page:    pagination.Page,
				PerPage: pagination.PerPage,
			})
			if resp != nil {
				defer func() { _ = resp.Body.Close() }()
			}
			if err != nil {
				return ghErrors.NewGitHubAPIErrorResponse(ctx, "failed to list organization memberships", resp, err), nil, nil
			}

			output := &ListMyOrgMembershipsOutput{
				Items:    make([]MinimalOrgMembership, 0, len(memberships)),
				NextPage: resp.NextPage, PrevPage: resp.PrevPage, FirstPage: resp.FirstPage, LastPage: resp.LastPage,
			}
			for _, membership := range memberships {
				output.Items = append(output.Items, MinimalOrgMembership{
					OrgID: membership.GetOrganization().GetID(),
					Org:   membership.GetOrganization().GetLogin(),
					State: membership.GetState(),
					Role:  membership.GetRole(),
				})
			}

			result := MarshalledTextResult(output)
			// The caller's own memberships, maintained by GitHub (trusted); an
			// invitation is visible only to the invited user.
			result = attachStaticIFCLabel(ctx, deps, result, ifc.LabelTeam())
			return result, output, nil
		},
		normalizeAccountListArguments(),
	)
}

// ListTeamRepositories creates a tool to list the repositories a team has access to.
func ListTeamRepositories(t translations.TranslationHelperFunc) inventory.ServerTool {
	schema := WithPagination(&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"org": {
				Type:        "string",
				Description: t("TOOL_LIST_TEAM_REPOSITORIES_ORG_DESCRIPTION", "Organization login (owner) that contains the team."),
			},
			"team_slug": {
				Type:        "string",
				Description: t("TOOL_LIST_TEAM_REPOSITORIES_TEAM_SLUG_DESCRIPTION", "Team slug"),
			},
		},
		Required: []string{"org", "team_slug"},
	})

	return NewTool[ListTeamRepositoriesInput, *ListTeamRepositoriesOutput](
		ToolsetMetadataContext,
		mcp.Tool{
			Name:        "list_team_repositories",
			Description: t("TOOL_LIST_TEAM_REPOSITORIES_DESCRIPTION", "List the repositories a team in an organization has access to, with the team's role on each. Limited to organizations accessible with current credentials. Results are paginated; the response includes `nextPage`, `prevPage`, `firstPage` and `lastPage` fields. To get the next page, use the `nextPage` value as the `page` parameter."),
			Annotations: &mcp.ToolAnnotations{
				Title:        t("TOOL_LIST_TEAM_REPOSITORIES_USER_TITLE", "List team repositories"),
				ReadOnlyHint: true,
			},
			InputSchema: schema,
		},
		scopes.RequireAll(scopes.ReadOrg),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, input ListTeamRepositoriesInput) (*mcp.CallToolResult, *ListTeamRepositoriesOutput, error) {
			if input.Org == "" {
				return utils.NewToolResultError("missing required parameter: org"), nil, nil
			}
			if input.TeamSlug == "" {
				return utils.NewToolResultError("missing required parameter: team_slug"), nil, nil
			}
			pagination := repositoryPagination(input.Page, input.PerPage)

			client, err := deps.GetClient(ctx)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get GitHub client: %w", err)
			}

			repositories, resp, err := client.Teams.ListTeamReposBySlug(ctx, input.Org, input.TeamSlug, &github.ListOptions{Page: pagination.Page, PerPage: pagination.PerPage})
			if resp != nil {
				defer func() { _ = resp.Body.Close() }()
			}
			if err != nil {
				return ghErrors.NewGitHubAPIErrorResponse(ctx, "failed to list team repositories", resp, err), nil, nil
			}

			output := &ListTeamRepositoriesOutput{
				Items:    make([]MinimalTeamRepository, 0, len(repositories)),
				NextPage: resp.NextPage, PrevPage: resp.PrevPage, FirstPage: resp.FirstPage, LastPage: resp.LastPage,
			}
			for _, repository := range repositories {
				output.Items = append(output.Items, MinimalTeamRepository{
					ID:       repository.GetID(),
					FullName: repository.GetFullName(),
					Private:  repository.GetPrivate(),
					RoleName: repository.GetRoleName(),
				})
			}

			result := MarshalledTextResult(output)
			// Team access is maintained by GitHub (trusted) and visible only to
			// organization members, so it is labeled like the team roster.
			result = attachStaticIFCLabel(ctx, deps, result, ifc.LabelTeam())
			return result, output, nil
		},
		normalizeAccountListArguments("org", "team_slug"),
	)
}
