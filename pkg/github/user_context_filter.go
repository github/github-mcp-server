package github

import (
	"context"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
)

// CreateUserContextToolFilter creates an inventory.ToolFilter that hides tools
// depending on the authenticated user, such as get_me.
//
// Use it for server-to-server tokens (GitHub App installation tokens), which
// have no user context, instead of disabling the whole context toolset so
// context tools that never touch the authenticated user — like
// get_team_members — stay available.
func CreateUserContextToolFilter() inventory.ToolFilter {
	return func(_ context.Context, tool *inventory.ServerTool) (bool, error) {
		return !tool.UserContextRequired, nil
	}
}
