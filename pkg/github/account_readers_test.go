package github

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/github/github-mcp-server/v2/internal/toolsnaps"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// callAccountReader calls the tool's handler against a mocked REST API.
func callAccountReader(t *testing.T, tool inventory.ServerTool, args map[string]any, options ...MockBackendOption) (text string, isError bool) {
	t.Helper()
	deps := BaseDeps{Client: mustNewGHClient(t, NewMockedHTTPClient(options...))}
	request := createMCPRequest(args)
	result, err := tool.Handler(deps)(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	return getTextResult(t, result).Text, result.IsError
}

// nextPageLink answers with a page of the list and a Link header to the next page.
func nextPageLink(t *testing.T, query map[string]string, page any) http.HandlerFunc {
	return expectQueryParams(t, query).andThen(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", `<https://api.github.com/x?page=3>; rel="next", <https://api.github.com/x?page=1>; rel="prev", <https://api.github.com/x?page=1>; rel="first", <https://api.github.com/x?page=5>; rel="last"`)
		mockResponse(t, http.StatusOK, page)(w, nil)
	})
}

func Test_ListOrgMembers(t *testing.T) {
	tool := ListOrgMembers(translations.NullTranslationHelper)
	require.NoError(t, toolsnaps.Test(tool.Tool.Name, tool.Tool))
	schema, ok := tool.Tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok)
	assert.True(t, tool.Tool.Annotations.ReadOnlyHint)
	assert.ElementsMatch(t, []string{"org"}, schema.Required)
	assert.Contains(t, schema.Properties, "page")
	assert.Contains(t, schema.Properties, "perPage")

	const members, invitations = "GET /orgs/{org}/members", "GET /orgs/{org}/invitations"
	people := []map[string]any{{"login": "octocat", "id": 1}, {"login": "hubot", "id": 2}}
	invited := []map[string]any{
		{"id": 7, "login": "mona", "role": "direct_member"},
		{"id": 8, "email": "lisa@example.com", "role": "admin"},
	}

	tests := []struct {
		name  string
		args  map[string]any
		mocks []MockBackendOption
		want  ListOrgMembersOutput
		err   string
	}{
		{
			name:  "members default to every role and report none",
			args:  map[string]any{"org": "acme"},
			mocks: []MockBackendOption{WithRequestMatchHandler(members, expectQueryParams(t, map[string]string{"page": "1", "per_page": "30"}).andThen(mockResponse(t, http.StatusOK, people)))},
			want:  ListOrgMembersOutput{State: "active", Items: []MinimalOrgMember{{Login: "octocat", UserID: 1}, {Login: "hubot", UserID: 2}}},
		},
		{
			name:  "the role filter is applied by GitHub and reported",
			args:  map[string]any{"org": "acme", "role": "admin"},
			mocks: []MockBackendOption{WithRequestMatchHandler(members, expectQueryParams(t, map[string]string{"role": "admin", "page": "1", "per_page": "30"}).andThen(mockResponse(t, http.StatusOK, people[:1])))},
			want:  ListOrgMembersOutput{State: "active", Items: []MinimalOrgMember{{Login: "octocat", UserID: 1, Role: "admin"}}},
		},
		{
			name:  "pages are requested and their links returned",
			args:  map[string]any{"org": "acme", "page": 2, "perPage": 1},
			mocks: []MockBackendOption{WithRequestMatchHandler(members, nextPageLink(t, map[string]string{"page": "2", "per_page": "1"}, people[:1]))},
			want:  ListOrgMembersOutput{State: "active", Items: []MinimalOrgMember{{Login: "octocat", UserID: 1}}, NextPage: 3, PrevPage: 1, FirstPage: 1, LastPage: 5},
		},
		{
			name:  "pending invitations, by login or by email, ignore the role",
			args:  map[string]any{"org": "acme", "state": "pending", "role": "member"},
			mocks: []MockBackendOption{WithRequestMatchHandler(invitations, expectQueryParams(t, map[string]string{"page": "1", "per_page": "30"}).andThen(mockResponse(t, http.StatusOK, invited)))},
			want: ListOrgMembersOutput{State: "pending", Items: []MinimalOrgMember{
				{Login: "mona", InvitationID: 7, Role: "direct_member"},
				{InvitationID: 8, Email: "lisa@example.com", Role: "admin"},
			}},
		},
		{
			name:  "pending invitations are paged too",
			args:  map[string]any{"org": "acme", "state": "pending", "page": 2},
			mocks: []MockBackendOption{WithRequestMatchHandler(invitations, nextPageLink(t, map[string]string{"page": "2", "per_page": "30"}, invited[:1]))},
			want:  ListOrgMembersOutput{State: "pending", Items: []MinimalOrgMember{{Login: "mona", InvitationID: 7, Role: "direct_member"}}, NextPage: 3, PrevPage: 1, FirstPage: 1, LastPage: 5},
		},
		{
			name:  "an empty list is an empty array",
			args:  map[string]any{"org": "acme"},
			mocks: []MockBackendOption{WithRequestMatch(members, []any{})},
			want:  ListOrgMembersOutput{State: "active", Items: []MinimalOrgMember{}},
		},
		{
			name:  "invitations are visible to owners only",
			args:  map[string]any{"org": "acme", "state": "pending"},
			mocks: []MockBackendOption{WithRequestMatchHandler(invitations, mockResponse(t, http.StatusForbidden, map[string]string{"message": "Must be an owner"}))},
			err:   "failed to list pending organization invitations",
		},
		{name: "org is required", args: map[string]any{}, err: "missing required parameter: org"},
		{name: "state is checked", args: map[string]any{"org": "acme", "state": "all"}, err: "invalid state"},
		{name: "role is checked", args: map[string]any{"org": "acme", "role": "owner"}, err: "invalid role"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			text, isError := callAccountReader(t, tool, tc.args, tc.mocks...)
			if tc.err != "" {
				assert.True(t, isError)
				assert.Contains(t, text, tc.err)
				return
			}
			require.False(t, isError, text)
			var got ListOrgMembersOutput
			require.NoError(t, json.Unmarshal([]byte(text), &got))
			assert.Equal(t, tc.want, got)
		})
	}
}

func Test_ListTeamRepositories(t *testing.T) {
	tool := ListTeamRepositories(translations.NullTranslationHelper)
	require.NoError(t, toolsnaps.Test(tool.Tool.Name, tool.Tool))
	schema, ok := tool.Tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok)
	assert.True(t, tool.Tool.Annotations.ReadOnlyHint)
	assert.ElementsMatch(t, []string{"org", "team_slug"}, schema.Required)
	assert.Contains(t, schema.Properties, "page")
	assert.Contains(t, schema.Properties, "perPage")

	const route = "GET /orgs/{org}/teams/{team_slug}/repos"
	repositories := []map[string]any{
		{"id": 10, "full_name": "acme/api", "private": true, "role_name": "maintain"},
		{"id": 11, "full_name": "acme/web", "role_name": "triage"},
	}
	args := map[string]any{"org": "acme", "team_slug": "platform"}

	tests := []struct {
		name  string
		args  map[string]any
		mocks []MockBackendOption
		want  ListTeamRepositoriesOutput
		err   string
	}{
		{
			name:  "repositories with the team's role on each",
			args:  args,
			mocks: []MockBackendOption{WithRequestMatchHandler(route, expectPath(t, "/orgs/acme/teams/platform/repos").andThen(mockResponse(t, http.StatusOK, repositories)))},
			want: ListTeamRepositoriesOutput{Items: []MinimalTeamRepository{
				{ID: 10, FullName: "acme/api", Private: true, RoleName: "maintain"},
				{ID: 11, FullName: "acme/web", RoleName: "triage"},
			}},
		},
		{
			name:  "pages are requested and their links returned",
			args:  map[string]any{"org": "acme", "team_slug": "platform", "page": 2, "perPage": 1},
			mocks: []MockBackendOption{WithRequestMatchHandler(route, nextPageLink(t, map[string]string{"page": "2", "per_page": "1"}, repositories[:1]))},
			want:  ListTeamRepositoriesOutput{Items: []MinimalTeamRepository{{ID: 10, FullName: "acme/api", Private: true, RoleName: "maintain"}}, NextPage: 3, PrevPage: 1, FirstPage: 1, LastPage: 5},
		},
		{
			name:  "an empty list is an empty array",
			args:  args,
			mocks: []MockBackendOption{WithRequestMatch(route, []any{})},
			want:  ListTeamRepositoriesOutput{Items: []MinimalTeamRepository{}},
		},
		{
			name:  "an unknown team is an error",
			args:  args,
			mocks: []MockBackendOption{WithRequestMatchHandler(route, mockResponse(t, http.StatusNotFound, map[string]string{"message": "Not Found"}))},
			err:   "failed to list team repositories",
		},
		{name: "org is required", args: map[string]any{"team_slug": "platform"}, err: "missing required parameter: org"},
		{name: "team_slug is required", args: map[string]any{"org": "acme"}, err: "missing required parameter: team_slug"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			text, isError := callAccountReader(t, tool, tc.args, tc.mocks...)
			if tc.err != "" {
				assert.True(t, isError)
				assert.Contains(t, text, tc.err)
				return
			}
			require.False(t, isError, text)
			var got ListTeamRepositoriesOutput
			require.NoError(t, json.Unmarshal([]byte(text), &got))
			assert.Equal(t, tc.want, got)
		})
	}
}

func Test_ListMyOrgMemberships(t *testing.T) {
	tool := ListMyOrgMemberships(translations.NullTranslationHelper)
	require.NoError(t, toolsnaps.Test(tool.Tool.Name, tool.Tool))
	schema, ok := tool.Tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok)
	assert.True(t, tool.Tool.Annotations.ReadOnlyHint)
	assert.Empty(t, schema.Required)

	const route = "GET /user/memberships/orgs"
	memberships := []map[string]any{
		{"state": "active", "role": "admin", "organization": map[string]any{"id": 5, "login": "acme"}},
		{"state": "pending", "role": "member", "organization": map[string]any{"id": 6, "login": "globex"}},
	}
	want := []MinimalOrgMembership{
		{OrgID: 5, Org: "acme", State: "active", Role: "admin"},
		{OrgID: 6, Org: "globex", State: "pending", Role: "member"},
	}

	tests := []struct {
		name  string
		args  map[string]any
		mocks []MockBackendOption
		want  ListMyOrgMembershipsOutput
		err   string
	}{
		{
			name:  "memberships in every state by default",
			args:  map[string]any{},
			mocks: []MockBackendOption{WithRequestMatchHandler(route, expectQueryParams(t, map[string]string{"page": "1", "per_page": "30"}).andThen(mockResponse(t, http.StatusOK, memberships)))},
			want:  ListMyOrgMembershipsOutput{Items: want},
		},
		{
			name:  "the state filter and the page are passed on, with the page links returned",
			args:  map[string]any{"state": "pending", "page": 2, "perPage": 1},
			mocks: []MockBackendOption{WithRequestMatchHandler(route, nextPageLink(t, map[string]string{"state": "pending", "page": "2", "per_page": "1"}, memberships[1:]))},
			want:  ListMyOrgMembershipsOutput{Items: want[1:], NextPage: 3, PrevPage: 1, FirstPage: 1, LastPage: 5},
		},
		{
			name:  "an empty list is an empty array",
			args:  map[string]any{},
			mocks: []MockBackendOption{WithRequestMatch(route, []any{})},
			want:  ListMyOrgMembershipsOutput{Items: []MinimalOrgMembership{}},
		},
		{
			name:  "a rejected token is an error",
			args:  map[string]any{},
			mocks: []MockBackendOption{WithRequestMatchHandler(route, mockResponse(t, http.StatusForbidden, map[string]string{"message": "Resource not accessible"}))},
			err:   "failed to list organization memberships",
		},
		{name: "state is checked", args: map[string]any{"state": "all"}, err: "invalid state"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			text, isError := callAccountReader(t, tool, tc.args, tc.mocks...)
			if tc.err != "" {
				assert.True(t, isError)
				assert.Contains(t, text, tc.err)
				return
			}
			require.False(t, isError, text)
			var got ListMyOrgMembershipsOutput
			require.NoError(t, json.Unmarshal([]byte(text), &got))
			assert.Equal(t, tc.want, got)
		})
	}
}
