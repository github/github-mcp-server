package github

import (
	"context"
	"strings"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestAssignCodingAgentPromptApprovalFeatureFlag(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		featureEnabled     bool
		wantPromptText     string
		unwantedPromptText string
	}{
		{
			name:               "disabled preserves the existing prompt",
			wantPromptText:     "Then assign each of the identified issues to Copilot.",
			unwantedPromptText: "Wait for approval before assigning any issues.",
		},
		{
			name:               "enabled requires approval",
			featureEnabled:     true,
			wantPromptText:     "Wait for approval before assigning any issues.",
			unwantedPromptText: "Then assign each of the identified issues to Copilot.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var enabledFlags []inventory.FeatureFlag
			if tt.featureEnabled {
				enabledFlags = append(enabledFlags, inventory.FeatureFlag(FeatureFlagCopilotAssignmentApproval))
			}
			ctx := inventory.WithFeatureState(context.Background(), featureCheckerFor(enabledFlags...))
			prompt := AssignCodingAgentPrompt(translations.NullTranslationHelper)
			result, err := prompt.Handler(ctx, &mcp.GetPromptRequest{
				Params: &mcp.GetPromptParams{
					Arguments: map[string]string{"repo": "owner/repo"},
				},
			})

			require.NoError(t, err)
			var text strings.Builder
			for _, message := range result.Messages {
				content, ok := message.Content.(*mcp.TextContent)
				require.True(t, ok)
				text.WriteString(content.Text)
			}
			require.Contains(t, text.String(), tt.wantPromptText)
			require.NotContains(t, text.String(), tt.unwantedPromptText)
		})
	}
}
