package github

import (
	"context"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestIssueToFixWorkflowPromptReview(t *testing.T) {
	t.Parallel()

	common := []string{
		"You are a development workflow assistant helping to create GitHub issues and generate corresponding pull requests to fix them. You should: 1) Create a well-structured issue with clear problem description, 2) Assign it to Copilot coding agent to generate a solution, and 3) Monitor the PR creation process.",
		"I need to create an issue titled 'Title' in owner/repo and then have a PR generated to fix it. The issue description is: Description\n\nLabels to apply: bug\nAssignees: alice",
	}
	original := []string{
		"I'll help you create the issue 'Title' in owner/repo and then coordinate with Copilot to generate a fix. Let me start by creating the issue with the provided details.",
		"Perfect! Please:\n1. Create the issue with the title, description, labels, and assignees\n2. Once created, assign it to Copilot coding agent to generate a solution\n3. Monitor the process and let me know when the PR is ready for review",
		"Excellent plan! Here's what I'll do:\n\n1. ✅ Create the issue with all specified details\n2. 🤖 Assign to Copilot coding agent for automated fix\n3. 📋 Monitor progress and notify when PR is created\n4. 🔍 Provide PR details for your review\n\nLet me start by creating the issue.",
	}
	reviewed := []string{
		"I'll help you create the issue 'Title' in owner/repo and then coordinate with Copilot to generate a fix. Let me start by drafting the issue from the provided details so you can review it.",
		"Please:\n1. Show me the full issue (title, description, labels, and assignees) and the Copilot launch details (base branch and full custom instructions), and wait for my agreement\n2. Once I agree, create the issue and assign it to Copilot coding agent to generate a solution\n3. Monitor the process and let me know when the PR is ready for review",
		"I will:\n\n1. Show you the full issue and the Copilot launch details, and wait for your agreement\n2. Create the issue with the agreed details\n3. Assign it to Copilot coding agent\n4. Monitor progress and notify when a PR is created\n5. Provide PR details for your review\n\nI will start by drafting the issue.",
	}
	tests := []struct {
		name     string
		features []string
		insiders bool
		want     []string
	}{
		{name: "default", want: original},
		{name: "insiders", insiders: true, want: original},
		{name: "explicit opt-in", features: []string{FeatureFlagIssueToFixReview}, want: reviewed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			flags := ResolveFeatureFlags(tt.features, tt.insiders)
			ctx := inventory.WithFeatureState(context.Background(), func(_ context.Context, flag string) (bool, error) {
				return flags[flag], nil
			})
			result, err := IssueToFixWorkflowPrompt(translations.NullTranslationHelper).Handler(ctx, &mcp.GetPromptRequest{
				Params: &mcp.GetPromptParams{Arguments: map[string]string{
					"owner": "owner", "repo": "repo", "title": "Title", "description": "Description", "labels": "bug", "assignees": "alice",
				}},
			})
			require.NoError(t, err)
			require.Len(t, result.Messages, 5)
			want := append(append([]string{}, common...), tt.want...)
			roles := []mcp.Role{"user", "user", "assistant", "user", "assistant"}
			for i, message := range result.Messages {
				require.Equal(t, roles[i], message.Role)
				content, ok := message.Content.(*mcp.TextContent)
				require.True(t, ok)
				require.Equal(t, want[i], content.Text)
			}
		})
	}
}
