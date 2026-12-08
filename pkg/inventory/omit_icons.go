package inventory

import (
	"context"
	"slices"

	ghcontext "github.com/github/github-mcp-server/v2/pkg/context"
)

// FeatureFlagOmitIcons removes the icons from the tools, resource templates
// and prompts the inventory registers. Toolset icons are base64 PNG data URIs
// that every item of the toolset repeats.
const FeatureFlagOmitIcons FeatureFlag = "omit_icons"

// shouldOmitIcons reports whether items that carry icons are registered
// without them. Icons appear only in list results, so when the context names
// the request method, the flag is resolved for list requests only. Callers
// check that an item carries icons first, so that inventories without icons
// resolve no additional flag.
func shouldOmitIcons(ctx context.Context, checker FeatureFlagChecker) bool {
	if info, ok := ghcontext.MCPMethod(ctx); ok && info != nil {
		switch info.Method {
		case MCPMethodToolsList, MCPMethodResourcesTemplatesList, MCPMethodPromptsList:
		default:
			return false
		}
	}
	return ResolveFeature(ctx, checker, FeatureFlagOmitIcons)
}

// listsItems reports whether the inventory can serve list results, where icons
// appear: it was not narrowed by ForMCPRequest, or it was narrowed for a list
// method.
func (r *Inventory) listsItems() bool {
	switch r.mcpMethod {
	case "", MCPMethodToolsList, MCPMethodResourcesTemplatesList, MCPMethodPromptsList:
		return true
	}
	return false
}

// toolsHaveIcons reports whether a tool sets its own icons or inherits the
// icon of its toolset.
func toolsHaveIcons(tools []ServerTool) bool {
	return slices.ContainsFunc(tools, func(tool ServerTool) bool {
		return len(tool.Tool.Icons) > 0 || tool.Toolset.Icon != ""
	})
}

// resourceTemplatesHaveIcons reports whether a resource template sets its own
// icons or inherits the icon of its toolset.
func resourceTemplatesHaveIcons(templates []ServerResourceTemplate) bool {
	return slices.ContainsFunc(templates, func(res ServerResourceTemplate) bool {
		return len(res.Template.Icons) > 0 || res.Toolset.Icon != ""
	})
}

// promptsHaveIcons reports whether a prompt sets its own icons or inherits
// the icon of its toolset.
func promptsHaveIcons(prompts []ServerPrompt) bool {
	return slices.ContainsFunc(prompts, func(prompt ServerPrompt) bool {
		return len(prompt.Prompt.Icons) > 0 || prompt.Toolset.Icon != ""
	})
}

// withoutToolIcons returns copies of the tools with their own icons and their
// toolset icon removed, so that every registration path, including
// ServerTool.RegisterFunc, emits them without icons.
func withoutToolIcons(tools []ServerTool) []ServerTool {
	result := make([]ServerTool, len(tools))
	for i, tool := range tools {
		tool.Tool.Icons = nil
		tool.Toolset.Icon = ""
		result[i] = tool
	}
	return result
}
