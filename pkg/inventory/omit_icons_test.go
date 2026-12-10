package inventory

import (
	"context"
	"fmt"
	"testing"

	ghcontext "github.com/github/github-mcp-server/v2/pkg/context"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// omitIconsChecker reports omit_icons as *omit and every other flag as off,
// and counts the omit_icons checks.
func omitIconsChecker(omit *bool, calls *int) FeatureFlagChecker {
	return func(_ context.Context, flag string) (bool, error) {
		if flag != string(FeatureFlagOmitIcons) {
			return false, nil
		}
		*calls++
		return *omit, nil
	}
}

// iconItems returns a tool that inherits the toolset icon, a tool with its own
// icons, a resource template and a prompt, all in a toolset with an icon.
func iconItems() ([]ServerTool, []ServerResourceTemplate, []ServerPrompt) {
	toolset := testToolsetMetadata("toolset1")
	toolset.Icon = "repo"
	tool := mockTool("tool", "toolset1", true)
	tool.Toolset = toolset
	ownIcons := mockTool("own_icons", "toolset1", true)
	ownIcons.Toolset = toolset
	ownIcons.Tool.Icons = []mcp.Icon{{Source: "data:image/png;base64,AA==", MIMEType: "image/png"}}
	template := mockResource("template", "toolset1", "test://{id}")
	template.Toolset = toolset
	prompt := mockPrompt("prompt", "toolset1")
	prompt.Toolset = toolset
	return []ServerTool{tool, ownIcons}, []ServerResourceTemplate{template}, []ServerPrompt{prompt}
}

func connectClient(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(context.Background(), serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.1"}, nil)
	clientSession, err := client.Connect(context.Background(), clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = clientSession.Close() })
	return clientSession
}

func TestOmitIconsFeatureFlag(t *testing.T) {
	tools, templates, prompts := iconItems()
	for _, omit := range []bool{false, true} {
		t.Run(fmt.Sprintf("omit_icons=%t", omit), func(t *testing.T) {
			calls := 0
			inv := mustBuild(t, NewBuilder().
				SetTools(tools).
				SetResources(templates).
				SetPrompts(prompts).
				WithToolsets([]string{"all"}).
				WithFeatureChecker(omitIconsChecker(&omit, &calls)))
			require.Contains(t, inv.RequiredFeatures(), FeatureFlagOmitIcons)
			server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.1"}, nil)
			inv.RegisterAll(context.Background(), server, nil)
			require.Equal(t, 1, calls, "one omit_icons check per RegisterAll")

			session := connectClient(t, server)
			listedTools, err := session.ListTools(context.Background(), nil)
			require.NoError(t, err)
			require.Len(t, listedTools.Tools, 2)
			for _, listed := range listedTools.Tools {
				require.Equal(t, !omit, len(listed.Icons) > 0, listed.Name)
			}
			listedTemplates, err := session.ListResourceTemplates(context.Background(), nil)
			require.NoError(t, err)
			require.Len(t, listedTemplates.ResourceTemplates, 1)
			require.Equal(t, !omit, len(listedTemplates.ResourceTemplates[0].Icons) > 0)
			listedPrompts, err := session.ListPrompts(context.Background(), nil)
			require.NoError(t, err)
			require.Len(t, listedPrompts.Prompts, 1)
			require.Equal(t, !omit, len(listedPrompts.Prompts[0].Icons) > 0)
		})
	}
}

func TestOmitIconsAppliesToRegisterFunc(t *testing.T) {
	tools, _, _ := iconItems()
	omit, calls := true, 0
	inv := mustBuild(t, NewBuilder().
		SetTools(tools).
		WithToolsets([]string{"all"}).
		WithFeatureChecker(omitIconsChecker(&omit, &calls)))
	server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.1"}, nil)
	for _, tool := range inv.ToolsForRegistration(context.Background()) {
		tool.RegisterFunc(server, nil)
	}
	listed, err := connectClient(t, server).ListTools(context.Background(), nil)
	require.NoError(t, err)
	require.Len(t, listed.Tools, 2)
	for _, tool := range listed.Tools {
		require.Empty(t, tool.Icons, tool.Name)
	}
}

func TestOmitIconsNotResolvedForToolCalls(t *testing.T) {
	tools, _, _ := iconItems()
	omit, calls := true, 0
	inv := mustBuild(t, NewBuilder().
		SetTools(tools).
		WithToolsets([]string{"all"}).
		WithFeatureChecker(omitIconsChecker(&omit, &calls)))
	ctx := ghcontext.WithMCPMethodInfo(context.Background(), &ghcontext.MCPMethodInfo{Method: MCPMethodToolsCall})
	server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.1"}, nil)
	narrowed := inv.ForMCPRequest(MCPMethodToolsCall, "tool")
	narrowed.RegisterTools(ctx, server, nil)
	require.Equal(t, 0, calls)
	require.NotContains(t, narrowed.RequiredFeatures(), FeatureFlagOmitIcons)
	require.Contains(t, inv.ForMCPRequest(MCPMethodToolsList, "").RequiredFeatures(), FeatureFlagOmitIcons)
}

func TestOmitIconsNotResolvedWithoutIcons(t *testing.T) {
	omit, calls := true, 0
	inv := mustBuild(t, NewBuilder().
		SetTools([]ServerTool{mockTool("tool", "toolset1", true)}).
		SetResources([]ServerResourceTemplate{mockResource("template", "toolset1", "test://{id}")}).
		SetPrompts([]ServerPrompt{mockPrompt("prompt", "toolset1")}).
		WithToolsets([]string{"all"}).
		WithFeatureChecker(omitIconsChecker(&omit, &calls)))
	require.NotContains(t, inv.RequiredFeatures(), FeatureFlagOmitIcons)
	server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.1"}, nil)
	inv.RegisterAll(context.Background(), server, nil)
	require.Equal(t, 0, calls)
}

func TestOmitIconsForListRequests(t *testing.T) {
	tools, templates, prompts := iconItems()
	for _, method := range []string{MCPMethodToolsList, MCPMethodResourcesTemplatesList, MCPMethodPromptsList} {
		t.Run(method, func(t *testing.T) {
			omit, calls := true, 0
			inv := mustBuild(t, NewBuilder().
				SetTools(tools).
				SetResources(templates).
				SetPrompts(prompts).
				WithToolsets([]string{"all"}).
				WithFeatureChecker(omitIconsChecker(&omit, &calls)))
			ctx := ghcontext.WithMCPMethodInfo(context.Background(), &ghcontext.MCPMethodInfo{Method: method})
			server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.1"}, nil)
			inv.ForMCPRequest(method, "").RegisterAll(ctx, server, nil)
			session := connectClient(t, server)

			var icons [][]mcp.Icon
			switch method {
			case MCPMethodToolsList:
				listed, err := session.ListTools(context.Background(), nil)
				require.NoError(t, err)
				for _, tool := range listed.Tools {
					icons = append(icons, tool.Icons)
				}
			case MCPMethodResourcesTemplatesList:
				listed, err := session.ListResourceTemplates(context.Background(), nil)
				require.NoError(t, err)
				for _, template := range listed.ResourceTemplates {
					icons = append(icons, template.Icons)
				}
			case MCPMethodPromptsList:
				listed, err := session.ListPrompts(context.Background(), nil)
				require.NoError(t, err)
				for _, prompt := range listed.Prompts {
					icons = append(icons, prompt.Icons)
				}
			}
			require.NotEmpty(t, icons)
			for _, itemIcons := range icons {
				require.Empty(t, itemIcons)
			}
			require.Equal(t, 1, calls)
		})
	}
}

func TestOmitIconsKeepsDefinitions(t *testing.T) {
	tools, _, _ := iconItems()
	omit, calls := true, 0
	inv := mustBuild(t, NewBuilder().
		SetTools(tools).
		WithToolsets([]string{"all"}).
		WithFeatureChecker(omitIconsChecker(&omit, &calls)))
	for _, tool := range inv.ToolsForRegistration(context.Background()) {
		require.Empty(t, tool.Tool.Icons, tool.Tool.Name)
		require.Empty(t, tool.Toolset.Icon, tool.Tool.Name)
	}
	omit = false
	byName := map[string]ServerTool{}
	for _, tool := range inv.ToolsForRegistration(context.Background()) {
		byName[tool.Tool.Name] = tool
	}
	require.Equal(t, "repo", byName["tool"].Toolset.Icon)
	require.Len(t, byName["own_icons"].Tool.Icons, 1)
}
