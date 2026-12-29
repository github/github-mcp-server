package github

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/internal/toolsnaps"
	"github.com/github/github-mcp-server/v2/pkg/sanitize"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_ListMilestones(t *testing.T) {
	// Verify tool definition once
	serverTool := ListMilestones(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "list_milestones", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.True(t, tool.Annotations.ReadOnlyHint)
	assert.Equal(t, ToolsetMetadataIssues.ID, serverTool.Toolset.ID)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "state")
	assert.Contains(t, schema.Properties, "sort")
	assert.Contains(t, schema.Properties, "direction")
	assert.Contains(t, schema.Properties, "page")
	assert.Contains(t, schema.Properties, "perPage")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	dueOn := time.Date(2026, time.December, 31, 8, 0, 0, 0, time.UTC)
	mockMilestones := []*github.Milestone{
		{
			Number:       new(3),
			Title:        new("v1.0"),
			Description:  new("First stable release"),
			State:        new("open"),
			OpenIssues:   new(4),
			ClosedIssues: new(8),
			DueOn:        &github.Timestamp{Time: dueOn},
			HTMLURL:      new("https://github.com/owner/repo/milestone/3"),
		},
		{
			Number:       new(5),
			Title:        new("Backlog"),
			State:        new("open"),
			OpenIssues:   new(12),
			ClosedIssues: new(0),
		},
	}

	tests := []struct {
		name          string
		args          map[string]any
		mockResponses []MockBackendOption
		expectError   bool
		errContains   string
		expectedCount int
	}{
		{
			name: "success with defaults",
			args: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			mockResponses: []MockBackendOption{
				WithRequestMatchHandler(
					GetReposMilestonesByOwnerByRepo,
					expectQueryParams(t, map[string]string{
						"page":     "1",
						"per_page": "30",
					}).andThen(mockResponse(t, http.StatusOK, mockMilestones)),
				),
			},
			expectedCount: 2,
		},
		{
			name: "passes state, sort, direction and pagination",
			args: map[string]any{
				"owner":     "owner",
				"repo":      "repo",
				"state":     "all",
				"sort":      "completeness",
				"direction": "desc",
				"page":      float64(2),
				"perPage":   float64(10),
			},
			mockResponses: []MockBackendOption{
				WithRequestMatchHandler(
					GetReposMilestonesByOwnerByRepo,
					expectQueryParams(t, map[string]string{
						"state":     "all",
						"sort":      "completeness",
						"direction": "desc",
						"page":      "2",
						"per_page":  "10",
					}).andThen(mockResponse(t, http.StatusOK, mockMilestones)),
				),
			},
			expectedCount: 2,
		},
		{
			name: "empty milestones returns empty array",
			args: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			mockResponses: []MockBackendOption{
				WithRequestMatch(GetReposMilestonesByOwnerByRepo, []*github.Milestone{}),
			},
			expectedCount: 0,
		},
		{
			name: "missing owner",
			args: map[string]any{
				"repo": "repo",
			},
			expectError: true,
			errContains: "missing required parameter: owner",
		},
		{
			name: "missing repo",
			args: map[string]any{
				"owner": "owner",
			},
			expectError: true,
			errContains: "missing required parameter: repo",
		},
		{
			name: "API error",
			args: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			mockResponses: []MockBackendOption{
				WithRequestMatchHandler(
					GetReposMilestonesByOwnerByRepo,
					mockResponse(t, http.StatusNotFound, `{"message": "Not Found"}`),
				),
			},
			expectError: true,
			errContains: "failed to list milestones",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, NewMockedHTTPClient(tc.mockResponses...))
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.args)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			require.NotNil(t, result)

			textContent := getTextResult(t, result)
			if tc.expectError {
				assert.True(t, result.IsError)
				assert.Contains(t, textContent.Text, tc.errContains)
				return
			}
			require.False(t, result.IsError)

			var response ListMilestonesOutput
			require.NoError(t, json.Unmarshal([]byte(textContent.Text), &response))
			require.Len(t, response.Items, tc.expectedCount)
			if tc.expectedCount == 0 {
				return
			}

			assert.Equal(t, MinimalMilestone{
				Number:       3,
				Title:        "v1.0",
				Description:  "First stable release",
				State:        "open",
				DueOn:        "2026-12-31T08:00:00Z",
				OpenIssues:   4,
				ClosedIssues: 8,
				HTMLURL:      "https://github.com/owner/repo/milestone/3",
			}, response.Items[0])
			assert.Equal(t, 5, response.Items[1].Number)
			assert.Equal(t, "Backlog", response.Items[1].Title)
			assert.Empty(t, response.Items[1].DueOn)
		})
	}
}

func Test_ListMilestones_SanitizesTitleAndDescription(t *testing.T) {
	serverTool := ListMilestones(translations.NullTranslationHelper)

	title := "v1.0\u200b <b>release</b>"
	description := "Ship it\u200b soon"
	mockMilestones := []*github.Milestone{
		{
			Number:      new(1),
			Title:       new(title),
			Description: new(description),
			State:       new("open"),
		},
	}

	client := mustNewGHClient(t, NewMockedHTTPClient(
		WithRequestMatch(GetReposMilestonesByOwnerByRepo, mockMilestones),
	))
	deps := BaseDeps{Client: client}
	handler := serverTool.Handler(deps)

	request := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo"})
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	require.False(t, result.IsError)

	var response ListMilestonesOutput
	require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &response))
	require.Len(t, response.Items, 1)
	assert.Equal(t, sanitize.PlainText(title), response.Items[0].Title)
	assert.Equal(t, sanitize.Content(description), response.Items[0].Description)
	assert.NotContains(t, response.Items[0].Title, "\u200b")
	assert.NotContains(t, response.Items[0].Description, "\u200b")
}
