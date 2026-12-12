package github

import (
	"context"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateUserContextToolFilter(t *testing.T) {
	// The context toolset mixes tools that need the authenticated user
	// (get_me, get_teams without a user argument) with tools that never
	// touch it (get_team_members). A server-to-server token must keep
	// listing the latter.
	tools := []inventory.ServerTool{
		GetMe(translations.NullTranslationHelper),
		GetTeams(translations.NullTranslationHelper),
		GetTeamMembers(translations.NullTranslationHelper),
	}

	inv, err := inventory.NewBuilder().
		SetTools(tools).
		WithToolsets([]string{"context"}).
		WithFilter(CreateUserContextToolFilter()).
		Build()
	require.NoError(t, err)

	var names []string
	for _, tool := range inv.AvailableTools(context.Background()) {
		names = append(names, tool.Tool.Name)
	}
	assert.ElementsMatch(t, []string{"get_team_members"}, names,
		"get_team_members must remain available for server-to-server tokens while get_me and get_teams are filtered out")
}

func Test_ContextTools_UserContextRequired(t *testing.T) {
	assert.True(t, GetMe(translations.NullTranslationHelper).UserContextRequired)
	assert.True(t, GetTeams(translations.NullTranslationHelper).UserContextRequired)
	assert.False(t, GetTeamMembers(translations.NullTranslationHelper).UserContextRequired,
		"get_team_members queries organization(login).team(slug).members and never the authenticated user")
}
