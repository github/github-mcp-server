package github

import (
	"context"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
)

// CreateUserContextToolFilter creates an inventory.ToolFilter that hides tools
// which depend on the authenticated user, such as get_me and get_teams.
//
// Server-to-server tokens, including GitHub App installation tokens, have no
// user context. Filtering those tools individually keeps context tools that
// never look up the authenticated user, such as get_team_members, available.
func CreateUserContextToolFilter() inventory.ToolFilter {
	return func(_ context.Context, tool *inventory.ServerTool) (bool, error) {
		return !tool.UserContextRequired, nil
	}
}
