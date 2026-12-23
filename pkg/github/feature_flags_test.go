package github

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/scopes"
	"github.com/github/github-mcp-server/v2/pkg/utils"
)

// RemoteMCPEnthusiasticGreeting is a dummy test feature flag .
const RemoteMCPEnthusiasticGreeting inventory.FeatureFlag = "remote_mcp_enthusiastic_greeting"

func featureCheckerFor(enabledFlags ...inventory.FeatureFlag) inventory.FeatureFlagChecker {
	enabled := make(map[string]bool, len(enabledFlags))
	for _, flag := range enabledFlags {
		enabled[string(flag)] = true
	}
	return func(_ context.Context, flagName string) (bool, error) {
		return enabled[flagName], nil
	}
}

// HelloWorld returns a simple greeting tool that demonstrates feature flag conditional behavior.
// This tool is for testing and demonstration purposes only.
func HelloWorldTool(t translations.TranslationHelperFunc) inventory.ServerTool {
	return NewTool(
		ToolsetMetadataContext, // Use existing "context" toolset
		mcp.Tool{
			Name:        "hello_world",
			Description: t("TOOL_HELLO_WORLD_DESCRIPTION", "A simple greeting tool that demonstrates feature flag conditional behavior"),
			Annotations: &mcp.ToolAnnotations{
				Title:        t("TOOL_HELLO_WORLD_TITLE", "Hello World"),
				ReadOnlyHint: true,
			},
		},
		scopes.NoScopes(),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, _ map[string]any) (*mcp.CallToolResult, any, error) {

			// Check feature flag to determine greeting style
			greeting := "Hello, world!"
			if deps.IsFeatureEnabled(ctx, string(RemoteMCPEnthusiasticGreeting)) {
				greeting += " Welcome to the future of MCP! 🎉"
			}

			// Build response
			response := map[string]any{
				"greeting": greeting,
			}

			jsonBytes, err := json.Marshal(response)
			if err != nil {
				return utils.NewToolResultError("failed to marshal response"), nil, nil
			}

			return utils.NewToolResultText(string(jsonBytes)), nil, nil
		},
	)
}

func TestHelloWorld_ConditionalBehavior_Featureflag(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		featureFlagEnabled bool
		inputName          string
		expectedGreeting   string
	}{
		{
			name:               "Feature flag disabled - default greeting",
			featureFlagEnabled: false,
			expectedGreeting:   "Hello, world!",
		},
		{
			name:               "Feature flag enabled - enthusiastic greeting",
			featureFlagEnabled: true,
			expectedGreeting:   "Hello, world! Welcome to the future of MCP! 🎉",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var enabledFlags []inventory.FeatureFlag
			if tt.featureFlagEnabled {
				enabledFlags = append(enabledFlags, RemoteMCPEnthusiasticGreeting)
			}

			// Create deps with the checker
			deps := NewBaseDeps(
				nil, nil, nil, nil,
				translations.NullTranslationHelper,
				FeatureFlags{},
				0,
				featureCheckerFor(enabledFlags...),
				stubExporters(),
			)

			// Get the tool and its handler
			tool := HelloWorldTool(translations.NullTranslationHelper)
			handler := tool.Handler(deps)

			// Call the handler with deps in context
			ctx := ContextWithDeps(context.Background(), deps)
			result, err := handler(ctx, &mcp.CallToolRequest{
				Params: &mcp.CallToolParamsRaw{
					Arguments: json.RawMessage(`{}`),
				},
			})
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Len(t, result.Content, 1)

			// Parse the response - should be TextContent
			textContent, ok := result.Content[0].(*mcp.TextContent)
			require.True(t, ok, "expected content to be TextContent")

			var response map[string]any
			err = json.Unmarshal([]byte(textContent.Text), &response)
			require.NoError(t, err)

			// Verify the greeting matches expected based on feature flag
			assert.Equal(t, tt.expectedGreeting, response["greeting"])
		})
	}
}

func TestResolveFeatureFlags(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		enabledFeatures []string
		insidersMode    bool
		expectedFlags   []string
		unexpectedFlags []string
	}{
		{
			name:            "no features, no insiders",
			enabledFeatures: nil,
			expectedFlags:   nil,
			unexpectedFlags: []string{FeatureFlagCSVOutput, FeatureFlagGetFilesRawPatch, FeatureFlagSearchCode408Retry},
		},
		{
			name:            "explicit feature enabled",
			enabledFeatures: []string{FeatureFlagCSVOutput},
			expectedFlags:   []string{FeatureFlagCSVOutput},
		},
		{
			name:            "MCP Apps form deferral can be disabled directly",
			enabledFeatures: []string{MCPAppsDisableFormDeferralFeatureFlag},
			expectedFlags:   []string{MCPAppsDisableFormDeferralFeatureFlag},
		},
		{
			name:            "insiders mode enables insiders flags",
			enabledFeatures: nil,
			insidersMode:    true,
			expectedFlags:   InsidersFeatureFlags,
		},
		{
			name:            "insiders mode does not auto-enable ifc labels",
			enabledFeatures: nil,
			insidersMode:    true,
			unexpectedFlags: []string{FeatureFlagIFCLabels},
		},
		{
			name:            "insiders mode does not disable MCP Apps form deferral",
			enabledFeatures: nil,
			insidersMode:    true,
			unexpectedFlags: []string{MCPAppsDisableFormDeferralFeatureFlag},
		},
		{
			name:            "ifc_labels can be directly enabled",
			enabledFeatures: []string{FeatureFlagIFCLabels},
			expectedFlags:   []string{FeatureFlagIFCLabels},
		},
		{
			name:            "unknown flags are filtered out",
			enabledFeatures: []string{"unknown_flag", "another_unknown"},
			unexpectedFlags: []string{"unknown_flag", "another_unknown"},
		},
		{
			name:            "mix of known and unknown flags",
			enabledFeatures: []string{FeatureFlagCSVOutput, "unknown_flag"},
			expectedFlags:   []string{FeatureFlagCSVOutput},
			unexpectedFlags: []string{"unknown_flag"},
		},
		{
			name:            "user-only flags can be enabled but are not turned on by insiders",
			enabledFeatures: []string{FeatureFlagIssuesGranular},
			insidersMode:    false,
			expectedFlags:   []string{FeatureFlagIssuesGranular},
		},
		{
			name:            "agent automations can be directly enabled",
			enabledFeatures: []string{FeatureFlagAgentAutomations},
			expectedFlags:   []string{FeatureFlagAgentAutomations},
		},
		{
			name:            "localized tool titles can be directly enabled",
			enabledFeatures: []string{FeatureFlagLocalizedToolTitles},
			expectedFlags:   []string{FeatureFlagLocalizedToolTitles},
		},
		{
			name:            "get_files raw patches can be directly enabled",
			enabledFeatures: []string{FeatureFlagGetFilesRawPatch},
			expectedFlags:   []string{FeatureFlagGetFilesRawPatch},
		},
		{
			name:            "insiders does not enable user-only allowed flags",
			enabledFeatures: nil,
			insidersMode:    true,
			unexpectedFlags: []string{FeatureFlagIssuesGranular, FeatureFlagPullRequestsGranular},
		},
		{
			name:            "insiders does not enable agent automations",
			enabledFeatures: nil,
			insidersMode:    true,
			unexpectedFlags: []string{FeatureFlagAgentAutomations},
		},
		{
			name:            "insiders does not enable localized tool titles",
			enabledFeatures: nil,
			insidersMode:    true,
			unexpectedFlags: []string{FeatureFlagLocalizedToolTitles},
		},
		{
			name:            "insiders does not enable raw pull request patches",
			enabledFeatures: nil,
			insidersMode:    true,
			unexpectedFlags: []string{FeatureFlagGetFilesRawPatch},
		},
		{
			name:            "issue-to-fix review is not enabled by default",
			unexpectedFlags: []string{FeatureFlagIssueToFixReview},
		},
		{
			name:            "insiders does not enable issue-to-fix review",
			insidersMode:    true,
			unexpectedFlags: []string{FeatureFlagIssueToFixReview},
		},
		{
			name:            "issue-to-fix review can be explicitly enabled",
			enabledFeatures: []string{FeatureFlagIssueToFixReview},
			expectedFlags:   []string{FeatureFlagIssueToFixReview},
		},
		{
			name:            "insiders mode does not enable copilot assignment approval",
			enabledFeatures: nil,
			insidersMode:    true,
			unexpectedFlags: []string{FeatureFlagCopilotAssignmentApproval},
		},
		{
			name:            "copilot assignment approval can be explicitly enabled",
			enabledFeatures: []string{FeatureFlagCopilotAssignmentApproval},
			expectedFlags:   []string{FeatureFlagCopilotAssignmentApproval},
		},
		{
			name:            "search code retry can be explicitly enabled",
			enabledFeatures: []string{FeatureFlagSearchCode408Retry},
			expectedFlags:   []string{FeatureFlagSearchCode408Retry},
		},
		{
			name:            "insiders does not enable search code retry",
			insidersMode:    true,
			unexpectedFlags: []string{FeatureFlagSearchCode408Retry},
		},
		{
			name:            "disable embedded resources can be explicitly enabled",
			enabledFeatures: []string{FeatureFlagDisableEmbeddedResources},
			expectedFlags:   []string{FeatureFlagDisableEmbeddedResources},
		},
		{
			name:            "insiders does not enable disable embedded resources",
			insidersMode:    true,
			unexpectedFlags: []string{FeatureFlagDisableEmbeddedResources},
		},
		{
			name:            "explicit plus insiders deduplicates",
			enabledFeatures: []string{FeatureFlagCSVOutput},
			insidersMode:    true,
			expectedFlags:   InsidersFeatureFlags,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := ResolveFeatureFlags(tt.enabledFeatures, tt.insidersMode)
			for _, flag := range tt.expectedFlags {
				assert.True(t, result[flag], "expected flag %q to be enabled", flag)
			}
			for _, flag := range tt.unexpectedFlags {
				assert.False(t, result[flag], "expected flag %q to not be enabled", flag)
			}
		})
	}
}

func TestGHESExplicitCopilotReview(t *testing.T) {
	inv, err := NewInventory(translations.NullTranslationHelper, WithHost(utils.HostTypeGHES)).
		WithToolsets([]string{}).
		WithTools([]string{"get_me", "request_copilot_review"}).
		Build()
	require.NoError(t, err)
	tools := inv.AvailableTools(context.Background())
	require.Len(t, tools, 1)
	assert.Equal(t, "get_me", tools[0].Tool.Name)
}

func TestCopilotReviewAvailabilityByHost(t *testing.T) {
	for _, host := range []utils.HostType{utils.HostTypeDotcom, utils.HostTypeGHEC, utils.HostTypeGHES} {
		for _, granular := range []bool{false, true} {
			var flags []inventory.FeatureFlag
			if granular {
				flags = append(flags, inventory.FeatureFlag(FeatureFlagPullRequestsGranular))
			}
			inv, err := NewInventory(translations.NullTranslationHelper, WithHost(host)).
				WithToolsets([]string{"all"}).
				WithFeatureChecker(featureCheckerFor(flags...)).
				Build()
			require.NoError(t, err)
			var names []string
			for _, tool := range inv.AvailableTools(context.Background()) {
				names = append(names, tool.Tool.Name)
			}
			assert.Contains(t, names, "get_me")
			if host == utils.HostTypeGHES {
				assert.NotContains(t, names, "request_copilot_review")
			} else {
				assert.Contains(t, names, "request_copilot_review")
			}
		}
	}
}

func TestThreadResolutionReasonToolVariants(t *testing.T) {
	tests := []struct {
		name      string
		flags     []inventory.FeatureFlag
		host      utils.HostType
		toolName  string
		hasReason bool
	}{
		{
			name:      "consolidated flag on",
			toolName:  "pull_request_review_write",
			hasReason: true,
		},
		{
			name:      "granular flag on",
			flags:     []inventory.FeatureFlag{inventory.FeatureFlag(FeatureFlagPullRequestsGranular)},
			toolName:  "resolve_review_thread",
			hasReason: true,
		},
		{
			name:     "consolidated flag on GHES",
			host:     utils.HostTypeGHES,
			toolName: "pull_request_review_write",
		},
		{
			name:     "granular flag on GHES",
			flags:    []inventory.FeatureFlag{inventory.FeatureFlag(FeatureFlagPullRequestsGranular)},
			host:     utils.HostTypeGHES,
			toolName: "resolve_review_thread",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inv, err := NewInventory(translations.NullTranslationHelper, WithHost(tt.host)).
				WithToolsets([]string{"all"}).
				WithFeatureChecker(featureCheckerFor(tt.flags...)).
				Build()
			require.NoError(t, err)

			var matches []inventory.ServerTool
			for _, tool := range inv.AvailableTools(context.Background()) {
				if tool.Tool.Name == tt.toolName {
					matches = append(matches, tool)
				}
			}
			require.Len(t, matches, 1)
			schema := matches[0].Tool.InputSchema.(*jsonschema.Schema)
			_, hasReason := schema.Properties["resolutionReason"]
			assert.Equal(t, tt.hasReason, hasReason)
		})
	}
}
