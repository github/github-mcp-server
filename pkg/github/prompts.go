package github

import (
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
)

// AllPrompts returns all prompts with their embedded toolset metadata.
// Prompt functions return ServerPrompt directly with toolset info.
func AllPrompts(t translations.TranslationHelperFunc) []inventory.ServerPrompt {
	return PromptsForHost(t, utils.HostTypeDotcom)
}

// PromptsForHost returns prompts supported by the configured deployment.
func PromptsForHost(t translations.TranslationHelperFunc, host utils.HostType) []inventory.ServerPrompt {
	// Both workflows require assigning an issue to the Copilot coding agent.
	if host == utils.HostTypeGHES {
		return nil
	}
	return []inventory.ServerPrompt{
		// Issue prompts
		AssignCodingAgentPrompt(t),
		IssueToFixWorkflowPrompt(t),
	}
}
