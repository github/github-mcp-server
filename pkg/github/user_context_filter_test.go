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
	tools := []inventory.ServerTool{
		GetMe(translations.NullTranslationHelper),
		GetTeams(translations.NullTranslationHelper),
		GetTeamMembers(translations.NullTranslationHelper),
		UIGet(translations.NullTranslationHelper),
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
	assert.ElementsMatch(t, []string{"get_team_members", "ui_get"}, names)
}

func TestCreateUserContextToolFilterKeepsRequestedTeamMembers(t *testing.T) {
	tools := []inventory.ServerTool{
		GetMe(translations.NullTranslationHelper),
		GetTeams(translations.NullTranslationHelper),
		GetTeamMembers(translations.NullTranslationHelper),
	}

	inv, err := inventory.NewBuilder().
		SetTools(tools).
		WithTools([]string{"get_team_members", "get_me"}).
		WithFilter(CreateUserContextToolFilter()).
		Build()
	require.NoError(t, err)

	var names []string
	for _, tool := range inv.AvailableTools(context.Background()) {
		names = append(names, tool.Tool.Name)
	}
	assert.Equal(t, []string{"get_team_members"}, names)
}

func TestContextToolsUserContextRequired(t *testing.T) {
	assert.True(t, GetMe(translations.NullTranslationHelper).UserContextRequired)
	assert.True(t, GetTeams(translations.NullTranslationHelper).UserContextRequired)
	assert.False(t, GetTeamMembers(translations.NullTranslationHelper).UserContextRequired)
	assert.False(t, UIGet(translations.NullTranslationHelper).UserContextRequired)
}
