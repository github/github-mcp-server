package github

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/github/github-mcp-server/v2/internal/githubv4mock"
	"github.com/github/github-mcp-server/v2/internal/toolsnaps"
	"github.com/github/github-mcp-server/v2/pkg/http/headers"
	transportpkg "github.com/github/github-mcp-server/v2/pkg/http/transport"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func granularToolsForToolset(toolsetID inventory.ToolsetID, featureFlag string) []inventory.ServerTool {
	flag := inventory.FeatureFlag(featureFlag)
	var result []inventory.ServerTool
	for _, tool := range AllTools(translations.NullTranslationHelper) {
		features := tool.FeatureRule.Features()
		usesFeature := false
		for _, feature := range features {
			usesFeature = usesFeature || feature == flag
		}
		if tool.Toolset.ID == toolsetID && usesFeature &&
			tool.FeatureRule.Enabled(func(feature inventory.FeatureFlag) bool { return feature == flag }) {
			result = append(result, tool)
		}
	}
	return result
}

func TestGranularToolSnaps(t *testing.T) {
	// Issue snapshots are checked against modern ListTools output in the typed wire tests.
	// The remaining granular tools continue to snapshot their raw registrations here.
	toolConstructors := []func(translations.TranslationHelperFunc) inventory.ServerTool{
		GranularCreateIssue,
		GranularUpdateIssueTitle,
		GranularUpdateIssueBody,
		GranularUpdateIssueAssignees,
		GranularUpdateIssueLabels,
		GranularUpdateIssueMilestone,
		GranularUpdateIssueType,
		GranularUpdateIssueState,
		GranularAddSubIssue,
		GranularRemoveSubIssue,
		GranularReprioritizeSubIssue,
		GranularSetIssueFields,
		GranularAddIssueReaction,
		GranularRemoveIssueReaction,
		GranularAddIssueCommentReaction,
		GranularRemoveIssueCommentReaction,
		GranularHideIssueComment,
		GranularUnhideIssueComment,
		GranularHidePullRequestReviewComment,
		GranularUnhidePullRequestReviewComment,
		GranularHidePullRequestReview,
		GranularUnhidePullRequestReview,
	}

	for _, constructor := range toolConstructors {
		serverTool := constructor(translations.NullTranslationHelper)
		t.Run(serverTool.Tool.Name, func(t *testing.T) {
			if serverTool.Toolset.ID == ToolsetMetadataIssues.ID {
				return
			}
			require.NoError(t, toolsnaps.Test(serverTool.Tool.Name, serverTool.Tool))
		})
	}
}

func TestIssuesGranularToolset(t *testing.T) {
	t.Run("toolset contains expected granular tools", func(t *testing.T) {
		tools := granularToolsForToolset(ToolsetMetadataIssues.ID, FeatureFlagIssuesGranular)

		toolNames := make([]string, 0, len(tools))
		for _, tool := range tools {
			toolNames = append(toolNames, tool.Tool.Name)
		}

		expected := []string{
			"create_issue",
			"update_issue_title",
			"update_issue_body",
			"update_issue_assignees",
			"update_issue_labels",
			"update_issue_milestone",
			"update_issue_type",
			"update_issue_state",
			"add_sub_issue",
			"remove_sub_issue",
			"reprioritize_sub_issue",
			"set_issue_fields",
			"add_issue_reaction",
			"remove_issue_reaction",
			"add_issue_comment_reaction",
			"remove_issue_comment_reaction",
			"hide_issue_comment",
			"unhide_issue_comment",
		}
		for _, name := range expected {
			assert.Contains(t, toolNames, name)
		}
		assert.Len(t, tools, len(expected))
	})

	t.Run("all granular tools have correct feature flag", func(t *testing.T) {
		for _, tool := range granularToolsForToolset(ToolsetMetadataIssues.ID, FeatureFlagIssuesGranular) {
			assert.Contains(t, tool.FeatureRule.Features(), inventory.FeatureFlag(FeatureFlagIssuesGranular), "tool %s", tool.Tool.Name)
		}
	})
}

func TestPullRequestsGranularToolset(t *testing.T) {
	t.Run("toolset contains expected granular tools", func(t *testing.T) {
		tools := granularToolsForToolset(ToolsetMetadataPullRequests.ID, FeatureFlagPullRequestsGranular)

		toolNames := make([]string, 0, len(tools))
		for _, tool := range tools {
			toolNames = append(toolNames, tool.Tool.Name)
		}

		expected := []string{
			"update_pull_request_title",
			"update_pull_request_body",
			"update_pull_request_state",
			"update_pull_request_draft_state",
			"enable_pull_request_auto_merge",
			"request_pull_request_reviewers",
			"create_pull_request_review",
			"submit_pending_pull_request_review",
			"delete_pending_pull_request_review",
			"add_pull_request_review_comment",
			"resolve_review_thread",
			"unresolve_review_thread",
			"add_pull_request_review_comment_reaction",
			"remove_pull_request_review_comment_reaction",
			"hide_pull_request_review_comment",
			"unhide_pull_request_review_comment",
			"hide_pull_request_review",
			"unhide_pull_request_review",
		}
		for _, name := range expected {
			assert.Contains(t, toolNames, name)
		}
		assert.Len(t, tools, len(expected))
	})

	t.Run("all granular tools have correct feature flag", func(t *testing.T) {
		for _, tool := range granularToolsForToolset(ToolsetMetadataPullRequests.ID, FeatureFlagPullRequestsGranular) {
			assert.Contains(t, tool.FeatureRule.Features(), inventory.FeatureFlag(FeatureFlagPullRequestsGranular), "tool %s", tool.Tool.Name)
		}
	})
}

// --- Issue granular tool handler tests ---

func TestGranularCreateIssue(t *testing.T) {
	mockIssue := &gogithub.Issue{
		Number: new(1),
		Title:  new("Test Issue"),
		Body:   new("Test body"),
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectedErrMsg string
	}{
		{
			name: "successful creation",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposIssuesByOwnerByRepo: expectRequestBody(t, map[string]any{
					"title": "Test Issue",
					"body":  "Test body",
				}).andThen(mockResponse(t, http.StatusCreated, mockIssue)),
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"title": "Test Issue",
				"body":  "Test body",
			},
		},
		{
			name:         "missing required parameter",
			mockedClient: MockHTTPClientWithHandlers(nil),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			expectedErrMsg: "missing required parameter: title",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{Client: client}
			serverTool := GranularCreateIssue(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			if tc.expectedErrMsg != "" {
				textContent := getTextResult(t, result)
				assert.Contains(t, textContent.Text, tc.expectedErrMsg)
				return
			}
			assert.False(t, result.IsError)
		})
	}
}

func TestGranularUpdateIssueTitle(t *testing.T) {
	client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		PatchReposIssuesByOwnerByRepoByIssueNumber: mockResponse(t, http.StatusOK, &gogithub.Issue{
			Number: new(42),
			Title:  new("New Title"),
		}),
	}))
	deps := BaseDeps{Client: client}
	serverTool := GranularUpdateIssueTitle(translations.NullTranslationHelper)
	handler := serverTool.Handler(deps)

	request := createMCPRequest(map[string]any{
		"owner":        "owner",
		"repo":         "repo",
		"issue_number": float64(42),
		"title":        "New Title",
	})
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	assert.False(t, result.IsError)
}

func TestGranularUpdateIssueBody(t *testing.T) {
	client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		PatchReposIssuesByOwnerByRepoByIssueNumber: expectRequestBody(t, map[string]any{
			"body": "Updated body",
		}).andThen(mockResponse(t, http.StatusOK, &gogithub.Issue{
			Number: new(1),
			Body:   new("Updated body"),
		})),
	}))
	deps := BaseDeps{Client: client}
	serverTool := GranularUpdateIssueBody(translations.NullTranslationHelper)
	handler := serverTool.Handler(deps)

	request := createMCPRequest(map[string]any{
		"owner":        "owner",
		"repo":         "repo",
		"issue_number": float64(1),
		"body":         "Updated body",
	})
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	assert.False(t, result.IsError)
}

func TestGranularUpdateIssueAssignees(t *testing.T) {
	client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		PatchReposIssuesByOwnerByRepoByIssueNumber: expectRequestBody(t, map[string]any{
			"assignees": []any{"user1", "user2"},
		}).andThen(mockResponse(t, http.StatusOK, &gogithub.Issue{Number: new(1)})),
	}))
	deps := BaseDeps{Client: client}
	serverTool := GranularUpdateIssueAssignees(translations.NullTranslationHelper)
	handler := serverTool.Handler(deps)

	request := createMCPRequest(map[string]any{
		"owner":        "owner",
		"repo":         "repo",
		"issue_number": float64(1),
		"assignees":    []string{"user1", "user2"},
	})
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	assert.False(t, result.IsError)
}

func TestGranularUpdateIssueAssigneesObjectForm(t *testing.T) {
	tests := []struct {
		name        string
		requestArgs map[string]any
		expectedReq map[string]any
	}{
		{
			name: "assignee objects without intent serialize as strings",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"assignees": []any{
					map[string]any{"login": "octocat"},
					"monalisa",
				},
			},
			expectedReq: map[string]any{
				"assignees": []any{"octocat", "monalisa"},
			},
		},
		{
			name: "assignee suggested without rationale",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"assignees": []any{
					map[string]any{"login": "octocat", "is_suggestion": true},
				},
			},
			expectedReq: map[string]any{
				"assignees": []any{
					map[string]any{"login": "octocat", "suggest": true},
				},
			},
		},
		{
			name: "suggested assignee with rationale and confidence",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"assignees": []any{
					map[string]any{"login": "octocat", "rationale": "  Authored the crashing file  ", "confidence": "high", "is_suggestion": true},
				},
			},
			expectedReq: map[string]any{
				"assignees": []any{
					map[string]any{"login": "octocat", "rationale": "Authored the crashing file", "confidence": "HIGH", "suggest": true},
				},
			},
		},
		{
			name: "mix of plain and suggested assignees",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"assignees": []any{
					"monalisa",
					map[string]any{"login": "octocat", "is_suggestion": true},
				},
			},
			expectedReq: map[string]any{
				"assignees": []any{
					"monalisa",
					map[string]any{"login": "octocat", "suggest": true},
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PatchReposIssuesByOwnerByRepoByIssueNumber: expectRequestBody(t, tc.expectedReq).
					andThen(mockResponse(t, http.StatusOK, &gogithub.Issue{Number: new(1)})),
			}))
			deps := BaseDeps{Client: client}
			serverTool := GranularUpdateIssueAssignees(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			assert.False(t, result.IsError)
		})
	}
}

func TestGranularUpdateIssueAssigneesInvalidInput(t *testing.T) {
	tests := []struct {
		name            string
		requestArgs     map[string]any
		expectedErrText string
	}{
		{
			name: "rationale too long",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"assignees": []any{
					map[string]any{"login": "octocat", "rationale": strings.Repeat("a", 281)},
				},
			},
			expectedErrText: "assignee rationale must be 280 characters or less",
		},
		{
			name: "assignee object missing login",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"assignees": []any{
					map[string]any{"rationale": "no login provided"},
				},
			},
			expectedErrText: "each assignee object must have a 'login' string",
		},
		{
			name: "invalid confidence value",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"assignees": []any{
					map[string]any{"login": "octocat", "confidence": "maybe"},
				},
			},
			expectedErrText: "confidence must be one of: LOW, MEDIUM, HIGH",
		},
		{
			name: "assignee entry is neither string nor object",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"assignees":    []any{float64(123)},
			},
			expectedErrText: "each assignee must be a string or an object",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := BaseDeps{Client: mustNewGHClient(t, MockHTTPClientWithHandlers(nil))}
			serverTool := GranularUpdateIssueAssignees(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			errorContent := getErrorResult(t, result)
			assert.Contains(t, errorContent.Text, tc.expectedErrText)
		})
	}
}

func TestGranularUpdateIssueLabels(t *testing.T) {
	tests := []struct {
		name        string
		requestArgs map[string]any
		expectedReq map[string]any
	}{
		{
			name: "labels as plain strings",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"labels":       []any{"bug", "enhancement"},
			},
			expectedReq: map[string]any{
				"labels": []any{"bug", "enhancement"},
			},
		},
		{
			name: "label objects without rationale serialize as strings",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"labels": []any{
					map[string]any{"name": "bug"},
					"enhancement",
				},
			},
			expectedReq: map[string]any{
				"labels": []any{"bug", "enhancement"},
			},
		},
		{
			name: "mixed strings and label objects with rationale",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"labels": []any{
					"triage",
					map[string]any{"name": "bug", "rationale": "  Reports a crash when saving  "},
					map[string]any{"name": "frontend", "rationale": "Mentions the UI button"},
				},
			},
			expectedReq: map[string]any{
				"labels": []any{
					"triage",
					map[string]any{"name": "bug", "rationale": "Reports a crash when saving"},
					map[string]any{"name": "frontend", "rationale": "Mentions the UI button"},
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PatchReposIssuesByOwnerByRepoByIssueNumber: expectRequestBody(t, tc.expectedReq).
					andThen(mockResponse(t, http.StatusOK, &gogithub.Issue{Number: new(1)})),
			}))
			deps := BaseDeps{Client: client}
			serverTool := GranularUpdateIssueLabels(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			assert.False(t, result.IsError)
		})
	}
}

func TestGranularUpdateIssueLabelsSuggest(t *testing.T) {
	tests := []struct {
		name        string
		requestArgs map[string]any
		expectedReq map[string]any
	}{
		{
			name: "single label suggested without rationale",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"labels": []any{
					map[string]any{"name": "bug", "is_suggestion": true},
				},
			},
			expectedReq: map[string]any{
				"labels": []any{
					map[string]any{"name": "bug", "suggest": true},
				},
			},
		},
		{
			name: "suggested label with rationale",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"labels": []any{
					map[string]any{"name": "frontend", "rationale": "Mentions the UI button", "is_suggestion": true},
				},
			},
			expectedReq: map[string]any{
				"labels": []any{
					map[string]any{"name": "frontend", "rationale": "Mentions the UI button", "suggest": true},
				},
			},
		},
		{
			name: "mix of plain, applied-with-rationale, and suggested labels",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"labels": []any{
					"triage",
					map[string]any{"name": "bug", "rationale": "Reports a crash when saving"},
					map[string]any{"name": "needs-design", "is_suggestion": true},
				},
			},
			expectedReq: map[string]any{
				"labels": []any{
					"triage",
					map[string]any{"name": "bug", "rationale": "Reports a crash when saving"},
					map[string]any{"name": "needs-design", "suggest": true},
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PatchReposIssuesByOwnerByRepoByIssueNumber: expectRequestBody(t, tc.expectedReq).
					andThen(mockResponse(t, http.StatusOK, &gogithub.Issue{Number: new(1)})),
			}))
			deps := BaseDeps{Client: client}
			serverTool := GranularUpdateIssueLabels(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			assert.False(t, result.IsError)
		})
	}
}

func TestGranularUpdateIssueLabelsInvalidRationale(t *testing.T) {
	tests := []struct {
		name            string
		requestArgs     map[string]any
		expectedErrText string
	}{
		{
			name: "rationale too long",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"labels": []any{
					map[string]any{"name": "bug", "rationale": strings.Repeat("a", 281)},
				},
			},
			expectedErrText: "label rationale must be 280 characters or less",
		},
		{
			name: "label object missing name",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"labels": []any{
					map[string]any{"rationale": "no name provided"},
				},
			},
			expectedErrText: "each label object must have a 'name' string",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := BaseDeps{Client: mustNewGHClient(t, MockHTTPClientWithHandlers(nil))}
			serverTool := GranularUpdateIssueLabels(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			errorContent := getErrorResult(t, result)
			assert.Contains(t, errorContent.Text, tc.expectedErrText)
		})
	}
}

func TestGranularUpdateIssueLabelsConfidence(t *testing.T) {
	tests := []struct {
		name        string
		requestArgs map[string]any
		expectedReq map[string]any
	}{
		{
			name: "label with confidence triggers object form",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"labels": []any{
					map[string]any{"name": "bug", "confidence": "HIGH"},
				},
			},
			expectedReq: map[string]any{
				"labels": []any{
					map[string]any{"name": "bug", "confidence": "HIGH"},
				},
			},
		},
		{
			name: "label with confidence and rationale",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"labels": []any{
					map[string]any{"name": "bug", "rationale": "Reports a crash", "confidence": "MEDIUM"},
				},
			},
			expectedReq: map[string]any{
				"labels": []any{
					map[string]any{"name": "bug", "rationale": "Reports a crash", "confidence": "MEDIUM"},
				},
			},
		},
		{
			name: "label confidence is normalized",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"labels": []any{
					map[string]any{"name": "bug", "confidence": " high\t"},
				},
			},
			expectedReq: map[string]any{
				"labels": []any{
					map[string]any{"name": "bug", "confidence": "HIGH"},
				},
			},
		},
		{
			name: "invalid confidence value",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"labels": []any{
					map[string]any{"name": "bug", "confidence": "very_high"},
				},
			},
			expectedReq: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.expectedReq == nil {
				// Error case
				deps := BaseDeps{Client: mustNewGHClient(t, MockHTTPClientWithHandlers(nil))}
				serverTool := GranularUpdateIssueLabels(translations.NullTranslationHelper)
				handler := serverTool.Handler(deps)

				request := createMCPRequest(tc.requestArgs)
				result, err := handler(ContextWithDeps(context.Background(), deps), &request)
				require.NoError(t, err)

				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, "confidence must be one of: LOW, MEDIUM, HIGH")
				return
			}

			client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PatchReposIssuesByOwnerByRepoByIssueNumber: expectRequestBody(t, tc.expectedReq).
					andThen(mockResponse(t, http.StatusOK, &gogithub.Issue{Number: new(1)})),
			}))
			deps := BaseDeps{Client: client}
			serverTool := GranularUpdateIssueLabels(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			assert.False(t, result.IsError)
		})
	}
}

func TestGranularUpdateIssueMilestone(t *testing.T) {
	client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		PatchReposIssuesByOwnerByRepoByIssueNumber: expectRequestBody(t, map[string]any{
			"milestone": float64(5),
		}).andThen(mockResponse(t, http.StatusOK, &gogithub.Issue{Number: new(1)})),
	}))
	deps := BaseDeps{Client: client}
	serverTool := GranularUpdateIssueMilestone(translations.NullTranslationHelper)
	handler := serverTool.Handler(deps)

	request := createMCPRequest(map[string]any{
		"owner":        "owner",
		"repo":         "repo",
		"issue_number": float64(1),
		"milestone":    float64(5),
	})
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	assert.False(t, result.IsError)
}

func TestGranularUpdateIssueType(t *testing.T) {
	tests := []struct {
		name        string
		requestArgs map[string]any
		expectedReq map[string]any
	}{
		{
			name: "type only",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"issue_type":   "bug",
			},
			expectedReq: map[string]any{
				"type": "bug",
			},
		},
		{
			name: "type with rationale",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"issue_type":   "feature",
				"rationale":    "  This issue requests a new capability  ",
			},
			expectedReq: map[string]any{
				"type": map[string]any{
					"value":     "feature",
					"rationale": "This issue requests a new capability",
				},
			},
		},
		{
			name: "remove type with null",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"issue_type":   nil,
			},
			expectedReq: map[string]any{
				"type": nil,
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PatchReposIssuesByOwnerByRepoByIssueNumber: expectRequestBody(t, tc.expectedReq).
					andThen(mockResponse(t, http.StatusOK, &gogithub.Issue{Number: new(1)})),
			}))
			deps := BaseDeps{Client: client}
			serverTool := GranularUpdateIssueType(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			assert.False(t, result.IsError)
		})
	}
}

func TestGranularUpdateIssueTypeRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name      string
		args      map[string]any
		omitType  bool
		wantError string
	}{
		{name: "missing type", omitType: true, wantError: "missing required parameter: issue_type"},
		{name: "empty type", args: map[string]any{"issue_type": ""}, wantError: "parameter issue_type must not be empty"},
		{name: "null with rationale", args: map[string]any{"rationale": "live validation"}, wantError: "suggestion metadata is not supported"},
		{name: "null with confidence", args: map[string]any{"confidence": "HIGH"}, wantError: "suggestion metadata is not supported"},
		{name: "null suggestion", args: map[string]any{"is_suggestion": true}, wantError: "suggestion metadata is not supported"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := BaseDeps{}
			serverTool := GranularUpdateIssueType(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)
			args := map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"issue_type":   nil,
			}
			if tc.omitType {
				delete(args, "issue_type")
			}
			maps.Copy(args, tc.args)
			request := createMCPRequest(args)

			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			errorContent := getErrorResult(t, result)
			assert.Contains(t, errorContent.Text, tc.wantError)
		})
	}
}

func TestGranularUpdateIssueTypeSuggest(t *testing.T) {
	tests := []struct {
		name        string
		requestArgs map[string]any
		expectedReq map[string]any
	}{
		{
			name: "suggest without rationale",
			requestArgs: map[string]any{
				"owner":         "owner",
				"repo":          "repo",
				"issue_number":  float64(1),
				"issue_type":    "bug",
				"is_suggestion": true,
			},
			expectedReq: map[string]any{
				"type": map[string]any{
					"value":   "bug",
					"suggest": true,
				},
			},
		},
		{
			name: "suggest with rationale",
			requestArgs: map[string]any{
				"owner":         "owner",
				"repo":          "repo",
				"issue_number":  float64(1),
				"issue_type":    "feature",
				"rationale":     "  Asks for dark mode support  ",
				"is_suggestion": true,
			},
			expectedReq: map[string]any{
				"type": map[string]any{
					"value":     "feature",
					"rationale": "Asks for dark mode support",
					"suggest":   true,
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PatchReposIssuesByOwnerByRepoByIssueNumber: expectRequestBody(t, tc.expectedReq).
					andThen(mockResponse(t, http.StatusOK, &gogithub.Issue{Number: new(1)})),
			}))
			deps := BaseDeps{Client: client}
			serverTool := GranularUpdateIssueType(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			assert.False(t, result.IsError)
		})
	}
}

func TestGranularUpdateIssueTypeInvalidRationale(t *testing.T) {
	tests := []struct {
		name            string
		requestArgs     map[string]any
		expectedErrText string
	}{
		{
			name: "rationale wrong type",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"issue_type":   "feature",
				"rationale":    float64(123),
			},
			expectedErrText: "parameter rationale is not of type string, is float64",
		},
		{
			name: "rationale too long",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"issue_type":   "feature",
				"rationale":    strings.Repeat("a", 281),
			},
			expectedErrText: "parameter rationale must be 280 characters or less",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := BaseDeps{Client: mustNewGHClient(t, MockHTTPClientWithHandlers(nil))}
			serverTool := GranularUpdateIssueType(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			errorContent := getErrorResult(t, result)
			assert.Contains(t, errorContent.Text, tc.expectedErrText)
		})
	}
}

func TestGranularUpdateIssueTypeConfidence(t *testing.T) {
	tests := []struct {
		name        string
		requestArgs map[string]any
		expectedReq map[string]any
	}{
		{
			name: "type with confidence only",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"issue_type":   "bug",
				"confidence":   "HIGH",
			},
			expectedReq: map[string]any{
				"type": map[string]any{
					"value":      "bug",
					"confidence": "HIGH",
				},
			},
		},
		{
			name: "type with confidence and rationale",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"issue_type":   "feature",
				"rationale":    "Asks for dark mode support",
				"confidence":   "MEDIUM",
			},
			expectedReq: map[string]any{
				"type": map[string]any{
					"value":      "feature",
					"rationale":  "Asks for dark mode support",
					"confidence": "MEDIUM",
				},
			},
		},
		{
			name: "type with low confidence triggers object form",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"issue_type":   "bug",
				"confidence":   "LOW",
			},
			expectedReq: map[string]any{
				"type": map[string]any{
					"value":      "bug",
					"confidence": "LOW",
				},
			},
		},
		{
			name: "type confidence is normalized",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"issue_type":   "bug",
				"confidence":   " medium ",
			},
			expectedReq: map[string]any{
				"type": map[string]any{
					"value":      "bug",
					"confidence": "MEDIUM",
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PatchReposIssuesByOwnerByRepoByIssueNumber: expectRequestBody(t, tc.expectedReq).
					andThen(mockResponse(t, http.StatusOK, &gogithub.Issue{Number: new(1)})),
			}))
			deps := BaseDeps{Client: client}
			serverTool := GranularUpdateIssueType(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			assert.False(t, result.IsError)
		})
	}
}

func TestGranularUpdateIssueTypeInvalidConfidence(t *testing.T) {
	tests := []struct {
		name            string
		requestArgs     map[string]any
		expectedErrText string
	}{
		{
			name: "invalid confidence value",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"issue_type":   "bug",
				"confidence":   "very_high",
			},
			expectedErrText: "confidence must be one of: LOW, MEDIUM, HIGH",
		},
		{
			name: "confidence wrong type",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"issue_type":   "bug",
				"confidence":   float64(85),
			},
			expectedErrText: "parameter confidence is not of type string",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := BaseDeps{Client: mustNewGHClient(t, MockHTTPClientWithHandlers(nil))}
			serverTool := GranularUpdateIssueType(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			errorContent := getErrorResult(t, result)
			assert.Contains(t, errorContent.Text, tc.expectedErrText)
		})
	}
}

func TestGranularUpdateIssueState(t *testing.T) {
	tests := []struct {
		name        string
		requestArgs map[string]any
		expectedReq map[string]any
	}{
		{
			name: "close with reason",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"state":        "closed",
				"state_reason": "completed",
			},
			expectedReq: map[string]any{
				"state":        "closed",
				"state_reason": "completed",
			},
		},
		{
			name: "reopen without reason",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"state":        "open",
			},
			expectedReq: map[string]any{
				"state": "open",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PatchReposIssuesByOwnerByRepoByIssueNumber: expectRequestBody(t, tc.expectedReq).
					andThen(mockResponse(t, http.StatusOK, &gogithub.Issue{
						Number: new(1),
						State:  new(tc.requestArgs["state"].(string)),
					})),
			}))
			deps := BaseDeps{Client: client}
			serverTool := GranularUpdateIssueState(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			assert.False(t, result.IsError)
		})
	}
}

func TestUpdateIssueStatus(t *testing.T) {
	cases := []struct {
		status        string
		category      string
		statusID      int
		duplicateCode int
		updateCode    int
		wantError     string
	}{
		{"Draft", "backlog", 0, 0, http.StatusOK, ""},
		{"Backlog", "backlog", 4, 0, http.StatusOK, ""},
		{"Todo", "planned", 4, 0, http.StatusOK, ""},
		{"In progress", "started", 4, 0, http.StatusOK, ""},
		{"In review", "started", 4, 0, http.StatusOK, ""},
		{"Done", "completed", 4, 0, http.StatusOK, ""},
		{"Not planned", "not_planned", 4, 0, http.StatusOK, ""},
		{"Duplicate", "duplicate", 4, http.StatusOK, http.StatusOK, ""},
		{"Duplicate", "duplicate", 4, http.StatusNotFound, 0, "failed to get duplicate issue"},
		{"Todo", "planned", 4, 0, http.StatusForbidden, "failed to update issue"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%s/%d/%d", tc.status, tc.duplicateCode, tc.updateCode), func(t *testing.T) {
			gets, patches := 0, 0
			rest := &http.Client{Transport: recorderTransport{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet {
					gets++
					assert.Equal(t, "/repos/owner/repo/issues/7", r.URL.Path)
					w.WriteHeader(tc.duplicateCode)
					_, _ = w.Write([]byte(`{"id":987,"message":"Not Found"}`))
					return
				}
				patches++
				assert.Equal(t, http.MethodPatch, r.Method)
				assert.Equal(t, "/repos/owner/repo/issues/42", r.URL.Path)
				var body map[string]any
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				expected := map[string]any{"status": tc.status}
				if tc.status == "Duplicate" {
					expected["duplicate_issue_id"] = float64(987)
				}
				assert.Equal(t, expected, body, "only the status and resolved duplicate ID should be sent")
				w.WriteHeader(tc.updateCode)
				_, _ = fmt.Fprintf(w, `{"id":123,"html_url":"https://github.com/owner/repo/issues/42","status":{"id":%d,"name":%q,"category":%q},"message":"Forbidden"}`, tc.statusID, tc.status, tc.category)
			})}}
			session, _ := issueStatusSession(t, BaseDeps{Client: mustNewGHClient(t, rest)}, inventory.ProtocolVersionMultiRoundTrip)
			args := map[string]any{"owner": "owner", "repo": "repo", "issue_number": "42", "status": strings.ToLower(tc.status)}
			if tc.status == "Duplicate" {
				args["duplicate_of"] = "7"
			}
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "update_issue_status", Arguments: args})
			require.NoError(t, err)
			if tc.wantError != "" {
				require.True(t, result.IsError)
				assert.Contains(t, getTextResult(t, result).Text, tc.wantError)
			} else {
				require.False(t, result.IsError, "%s", getTextResult(t, result).Text)
				assert.JSONEq(t, fmt.Sprintf(`{"id":"123","url":"https://github.com/owner/repo/issues/42","status":{"id":%d,"name":%q,"category":%q}}`, tc.statusID, tc.status, tc.category), getTextResult(t, result).Text)
				assert.JSONEq(t, mustMarshalJSON(t, result.StructuredContent), getTextResult(t, result).Text)
			}
			if tc.status == "Duplicate" {
				assert.Equal(t, 1, gets)
			} else {
				assert.Zero(t, gets)
			}
			if tc.updateCode == 0 {
				assert.Zero(t, patches, "failed duplicate lookup must prevent the mutation")
			} else {
				assert.Equal(t, 1, patches)
			}
		})
	}
}

func TestIssuePlanningStatusInvalidInput(t *testing.T) {
	translate := translations.NullTranslationHelper
	cases := []struct {
		tool inventory.ServerTool
		args map[string]any
		want string
	}{
		{UpdateIssueStatus(translate), map[string]any{"status": "Duplicate"}, "duplicate_of is required"},
		{UpdateIssueStatus(translate), map[string]any{"status": "Duplicate", "duplicate_of": 0}, "duplicate_of must be positive"},
		{UpdateIssueStatus(translate), map[string]any{"status": "Todo", "duplicate_of": 7}, "duplicate_of can only be used"},
		{UpdateIssueStatus(translate), map[string]any{"status": "unknown"}, "status must be one of"},
		{UpdateIssueStatus(translate), map[string]any{"status": nil}, "status"},
		{UpdateIssueStatus(translate), map[string]any{"status": "Todo", "issue_number": -1}, "issue_number must be positive"},
		{UpdateIssueStatus(translate), map[string]any{"status": "Todo", "repo": "repo/../../user"}, "repository path segments"},
		{UpdateIssueStatus(translate), map[string]any{"status": "Todo", "owner": ".."}, "repository path segments"},
		{GranularCreateIssue(translate), map[string]any{"status": "Todo", "owner": `owner\x`}, "repository path segments"},
		{IssueWrite(translate), map[string]any{"status": "Todo", "repo": "."}, "repository path segments"},
		{GranularCreateIssue(translate), map[string]any{"status": "Done"}, "status must be one of: Draft, Backlog, Todo, In progress, In review"},
		{IssueWrite(translate), map[string]any{"method": "update", "status": "Todo"}, "status is only supported with the create method"},
		{IssueWrite(translate), map[string]any{"status": "Todo", "state": "closed"}, "status cannot be combined with state"},
	}
	for i, tc := range cases {
		t.Run(fmt.Sprintf("%s/%d", tc.tool.Tool.Name, i), func(t *testing.T) {
			args := map[string]any{"owner": "owner", "repo": "repo", "issue_number": 42, "title": "Subject", "method": "create"}
			maps.Copy(args, tc.args)
			req := createMCPRequest(args)
			result, err := tc.tool.Handler(BaseDeps{})(ContextWithDeps(context.Background(), BaseDeps{}), &req)
			require.NoError(t, err)
			require.True(t, result.IsError)
			assert.Contains(t, getTextResult(t, result).Text, tc.want)
		})
	}
}

func TestIssuePlanningStatusCreationNotApplied(t *testing.T) {
	for _, tool := range []inventory.ServerTool{
		IssueWrite(translations.NullTranslationHelper), GranularCreateIssue(translations.NullTranslationHelper),
	} {
		t.Run(tool.Tool.Name, func(t *testing.T) {
			client := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposIssuesByOwnerByRepo: mockResponse(t, http.StatusCreated, map[string]any{
					"id": 123, "number": 42, "html_url": "https://github.com/owner/repo/issues/42",
					"status": map[string]any{"id": 1, "name": "Backlog", "category": "backlog"},
				}),
			})
			deps := BaseDeps{Client: mustNewGHClient(t, client), GQLClient: defaultGQLClient}
			req := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo", "title": "Subject", "method": "create", "status": "Todo"})
			result, err := tool.Handler(deps)(ContextWithDeps(context.Background(), deps), &req)
			require.NoError(t, err)
			require.False(t, result.IsError)
			var output map[string]any
			require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &output))
			assert.Equal(t, "123", output["id"])
			assert.Equal(t, "https://github.com/owner/repo/issues/42", output["url"])
			warning, ok := output["status_warning"].(map[string]any)
			require.True(t, ok)
			assert.Equal(t, "Todo", warning["requested"])
			assert.Equal(t, "Backlog", warning["applied"])
			assert.Contains(t, warning["message"], "update_issue_status")
		})
	}
}

func TestUpdateIssueStatusNotApplied(t *testing.T) {
	for _, protocol := range []string{inventory.ProtocolVersionMultiRoundTrip, "2025-11-25"} {
		for _, status := range []string{
			`{"id":9,"name":"Blocked","category":"started"}`,
			`{"id":9,"name":"Todo","category":"custom"}`,
			`{"id":1,"name":"Backlog","category":"backlog"}`,
			`"Todo"`, `null`, "",
		} {
			t.Run(protocol+"/"+status, func(t *testing.T) {
				patches := 0
				rest := &http.Client{Transport: recorderTransport{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					patches++
					assert.Equal(t, http.MethodPatch, r.Method)
					payload := `{"id":123,"html_url":"https://github.com/owner/repo/issues/42"}`
					if status != "" {
						payload = strings.TrimSuffix(payload, "}") + `,"status":` + status + "}"
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(payload))
				})}}
				session, _ := issueStatusSession(t, BaseDeps{Client: mustNewGHClient(t, rest)}, protocol)
				result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "update_issue_status", Arguments: map[string]any{
					"owner": "owner", "repo": "repo", "issue_number": 42, "status": "Todo",
				}})
				require.NoError(t, err)
				require.True(t, result.IsError)
				assert.Contains(t, getTextResult(t, result).Text, `requested status "Todo" was not applied`)
				assert.Nil(t, result.StructuredContent)
				assert.Equal(t, 1, patches, "unapplied status updates must not be retried")
			})
		}
	}
}

func TestGranularUpdateIssueStateSuggest(t *testing.T) {
	tests := []struct {
		name        string
		requestArgs map[string]any
		expectedReq map[string]any
	}{
		{
			name: "suggest without rationale",
			requestArgs: map[string]any{
				"owner":         "owner",
				"repo":          "repo",
				"issue_number":  float64(1),
				"state":         "closed",
				"is_suggestion": true,
			},
			expectedReq: map[string]any{
				"state": map[string]any{
					"value":   "closed",
					"suggest": true,
				},
			},
		},
		{
			name: "suggest with rationale and state_reason",
			requestArgs: map[string]any{
				"owner":         "owner",
				"repo":          "repo",
				"issue_number":  float64(1),
				"state":         "closed",
				"state_reason":  "not_planned",
				"rationale":     "  No activity in 6 months  ",
				"is_suggestion": true,
			},
			expectedReq: map[string]any{
				"state": map[string]any{
					"value":     "closed",
					"rationale": "No activity in 6 months",
					"suggest":   true,
				},
				"state_reason": "not_planned",
			},
		},
		{
			name: "rationale applied directly (no suggestion)",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"state":        "closed",
				"rationale":    "The reported crash is fixed in v2.1",
				"confidence":   "HIGH",
			},
			expectedReq: map[string]any{
				"state": map[string]any{
					"value":      "closed",
					"rationale":  "The reported crash is fixed in v2.1",
					"confidence": "HIGH",
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PatchReposIssuesByOwnerByRepoByIssueNumber: expectRequestBody(t, tc.expectedReq).
					andThen(mockResponse(t, http.StatusOK, &gogithub.Issue{Number: new(1)})),
			}))
			deps := BaseDeps{Client: client}
			serverTool := GranularUpdateIssueState(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			assert.False(t, result.IsError)
		})
	}
}

func TestGranularUpdateIssueStateDuplicate(t *testing.T) {
	const duplicateIssueID = int64(99999)

	tests := []struct {
		name        string
		requestArgs map[string]any
		expectedReq map[string]any
	}{
		{
			name: "suggestion duplicate close",
			requestArgs: map[string]any{
				"owner":         "owner",
				"repo":          "repo",
				"issue_number":  float64(1),
				"state":         "closed",
				"state_reason":  "duplicate",
				"is_suggestion": true,
				"duplicate_of":  float64(42),
			},
			expectedReq: map[string]any{
				"state": map[string]any{
					"value":   "closed",
					"suggest": true,
				},
				"state_reason":       "duplicate",
				"duplicate_issue_id": float64(duplicateIssueID),
			},
		},
		{
			name: "direct duplicate close",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"state":        "closed",
				"state_reason": "duplicate",
				"duplicate_of": float64(42),
			},
			expectedReq: map[string]any{
				"state":              map[string]any{"value": "closed"},
				"state_reason":       "duplicate",
				"duplicate_issue_id": float64(duplicateIssueID),
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposIssuesByOwnerByRepoByIssueNumber: mockResponse(t, http.StatusOK, &gogithub.Issue{
					ID:     new(duplicateIssueID),
					Number: new(42),
				}),
				PatchReposIssuesByOwnerByRepoByIssueNumber: expectRequestBody(t, tc.expectedReq).
					andThen(mockResponse(t, http.StatusOK, &gogithub.Issue{Number: new(1)})),
			}))
			deps := BaseDeps{Client: client}
			serverTool := GranularUpdateIssueState(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			assert.False(t, result.IsError)
		})
	}
}

func TestGranularUpdateIssueStateInvalidRationale(t *testing.T) {
	tests := []struct {
		name            string
		requestArgs     map[string]any
		expectedErrText string
	}{
		{
			name: "rationale too long",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"state":        "closed",
				"rationale":    strings.Repeat("a", 281),
			},
			expectedErrText: "parameter rationale must be 280 characters or less",
		},
		{
			name: "duplicate_of without state_reason duplicate",
			requestArgs: map[string]any{
				"owner":         "owner",
				"repo":          "repo",
				"issue_number":  float64(1),
				"state":         "closed",
				"state_reason":  "not_planned",
				"is_suggestion": true,
				"duplicate_of":  float64(42),
			},
			expectedErrText: "duplicate_of can only be used when state_reason is 'duplicate'",
		},
		{
			name: "suggestion duplicate without duplicate_of",
			requestArgs: map[string]any{
				"owner":         "owner",
				"repo":          "repo",
				"issue_number":  float64(1),
				"state":         "closed",
				"state_reason":  "duplicate",
				"is_suggestion": true,
			},
			expectedErrText: "duplicate_of is required when suggesting a close as duplicate",
		},
		{
			name: "state_reason with open state",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(1),
				"state":        "open",
				"state_reason": "completed",
			},
			expectedErrText: "state_reason can only be used when state is 'closed'",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := BaseDeps{Client: mustNewGHClient(t, MockHTTPClientWithHandlers(nil))}
			serverTool := GranularUpdateIssueState(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			errorContent := getErrorResult(t, result)
			assert.Contains(t, errorContent.Text, tc.expectedErrText)
		})
	}
}

func TestGranularUpdateIssueStateInvalidConfidence(t *testing.T) {
	deps := BaseDeps{Client: mustNewGHClient(t, MockHTTPClientWithHandlers(nil))}
	serverTool := GranularUpdateIssueState(translations.NullTranslationHelper)
	handler := serverTool.Handler(deps)

	request := createMCPRequest(map[string]any{
		"owner":        "owner",
		"repo":         "repo",
		"issue_number": float64(1),
		"state":        "closed",
		"confidence":   "VERY_HIGH",
	})
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)

	errorContent := getErrorResult(t, result)
	assert.Contains(t, errorContent.Text, "confidence must be one of: LOW, MEDIUM, HIGH")
}

// --- Pull request granular tool handler tests ---

func TestGranularUpdatePullRequestTitle(t *testing.T) {
	client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		PatchReposPullsByOwnerByRepoByPullNumber: expectRequestBody(t, map[string]any{
			"title": "New PR Title",
		}).andThen(mockResponse(t, http.StatusOK, &gogithub.PullRequest{
			Number: new(1),
			Title:  new("New PR Title"),
		})),
	}))
	deps := BaseDeps{Client: client}
	serverTool := GranularUpdatePullRequestTitle(translations.NullTranslationHelper)
	handler := serverTool.Handler(deps)

	request := createMCPRequest(map[string]any{
		"owner":      "owner",
		"repo":       "repo",
		"pullNumber": float64(1),
		"title":      "New PR Title",
	})
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	assert.False(t, result.IsError)
}

func TestGranularUpdatePullRequestBody(t *testing.T) {
	client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		PatchReposPullsByOwnerByRepoByPullNumber: expectRequestBody(t, map[string]any{
			"body": "Updated description",
		}).andThen(mockResponse(t, http.StatusOK, &gogithub.PullRequest{
			Number: new(1),
			Body:   new("Updated description"),
		})),
	}))
	deps := BaseDeps{Client: client}
	serverTool := GranularUpdatePullRequestBody(translations.NullTranslationHelper)
	handler := serverTool.Handler(deps)

	request := createMCPRequest(map[string]any{
		"owner":      "owner",
		"repo":       "repo",
		"pullNumber": float64(1),
		"body":       "Updated description",
	})
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	assert.False(t, result.IsError)
}

func TestGranularUpdatePullRequestState(t *testing.T) {
	client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		PatchReposPullsByOwnerByRepoByPullNumber: expectRequestBody(t, map[string]any{
			"state": "closed",
		}).andThen(mockResponse(t, http.StatusOK, &gogithub.PullRequest{
			Number: new(1),
			State:  new("closed"),
		})),
	}))
	deps := BaseDeps{Client: client}
	serverTool := GranularUpdatePullRequestState(translations.NullTranslationHelper)
	handler := serverTool.Handler(deps)

	request := createMCPRequest(map[string]any{
		"owner":      "owner",
		"repo":       "repo",
		"pullNumber": float64(1),
		"state":      "closed",
	})
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	assert.False(t, result.IsError)
}

func TestGranularRequestPullRequestReviewers(t *testing.T) {
	client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		PostReposPullsRequestedReviewersByOwnerByRepoByPullNumber: expectRequestBody(t, map[string]any{
			"reviewers":      []any{"user1"},
			"team_reviewers": []any{"team1"},
		}).andThen(mockResponse(t, http.StatusOK, &gogithub.PullRequest{Number: new(1)})),
	}))
	deps := BaseDeps{Client: client}
	serverTool := GranularRequestPullRequestReviewers(translations.NullTranslationHelper)
	handler := serverTool.Handler(deps)

	request := createMCPRequest(map[string]any{
		"owner":      "owner",
		"repo":       "repo",
		"pullNumber": float64(1),
		"reviewers":  []string{"user1", "owner/team1"},
	})
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	assert.False(t, result.IsError)
}

func TestGranularCreatePullRequestReview(t *testing.T) {
	mockedClient := githubv4mock.NewMockedHTTPClient(
		githubv4mock.NewQueryMatcher(
			struct {
				Repository struct {
					PullRequest struct {
						ID githubv4.ID
					} `graphql:"pullRequest(number: $prNum)"`
				} `graphql:"repository(owner: $owner, name: $repo)"`
			}{},
			map[string]any{
				"owner": githubv4.String("owner"),
				"repo":  githubv4.String("repo"),
				"prNum": githubv4.Int(1),
			},
			githubv4mock.DataResponse(map[string]any{
				"repository": map[string]any{
					"pullRequest": map[string]any{
						"id": "PR_123",
					},
				},
			}),
		),
		githubv4mock.NewMutationMatcher(
			struct {
				AddPullRequestReview struct {
					PullRequestReview struct {
						ID githubv4.ID
					}
				} `graphql:"addPullRequestReview(input: $input)"`
			}{},
			githubv4.AddPullRequestReviewInput{
				PullRequestID: githubv4.ID("PR_123"),
				Body:          githubv4.NewString("LGTM"),
				Event:         githubv4mock.Ptr(githubv4.PullRequestReviewEventApprove),
			},
			nil,
			githubv4mock.DataResponse(map[string]any{}),
		),
	)
	gqlClient := githubv4.NewClient(mockedClient)
	deps := BaseDeps{GQLClient: gqlClient}
	serverTool := GranularCreatePullRequestReview(translations.NullTranslationHelper)
	handler := serverTool.Handler(deps)

	request := createMCPRequest(map[string]any{
		"owner":      "owner",
		"repo":       "repo",
		"pullNumber": float64(1),
		"body":       "LGTM",
		"event":      "APPROVE",
	})
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	assert.False(t, result.IsError)
}

func TestGranularUpdatePullRequestDraftState(t *testing.T) {
	tests := []struct {
		name  string
		draft bool
	}{
		{name: "convert to draft", draft: true},
		{name: "mark ready for review", draft: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var matchers []githubv4mock.Matcher

			matchers = append(matchers, githubv4mock.NewQueryMatcher(
				struct {
					Repository struct {
						PullRequest struct {
							ID githubv4.ID
						} `graphql:"pullRequest(number: $number)"`
					} `graphql:"repository(owner: $owner, name: $name)"`
				}{},
				map[string]any{
					"owner":  githubv4.String("owner"),
					"name":   githubv4.String("repo"),
					"number": githubv4.Int(1),
				},
				githubv4mock.DataResponse(map[string]any{
					"repository": map[string]any{
						"pullRequest": map[string]any{"id": "PR_123"},
					},
				}),
			))

			if tc.draft {
				matchers = append(matchers, githubv4mock.NewMutationMatcher(
					struct {
						ConvertPullRequestToDraft struct {
							PullRequest struct {
								ID      githubv4.ID
								IsDraft githubv4.Boolean
							}
						} `graphql:"convertPullRequestToDraft(input: $input)"`
					}{},
					githubv4.ConvertPullRequestToDraftInput{PullRequestID: githubv4.ID("PR_123")},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"convertPullRequestToDraft": map[string]any{
							"pullRequest": map[string]any{"id": "PR_123", "isDraft": true},
						},
					}),
				))
			} else {
				matchers = append(matchers, githubv4mock.NewMutationMatcher(
					struct {
						MarkPullRequestReadyForReview struct {
							PullRequest struct {
								ID      githubv4.ID
								IsDraft githubv4.Boolean
							}
						} `graphql:"markPullRequestReadyForReview(input: $input)"`
					}{},
					githubv4.MarkPullRequestReadyForReviewInput{PullRequestID: githubv4.ID("PR_123")},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"markPullRequestReadyForReview": map[string]any{
							"pullRequest": map[string]any{"id": "PR_123", "isDraft": false},
						},
					}),
				))
			}

			gqlClient := githubv4.NewClient(githubv4mock.NewMockedHTTPClient(matchers...))
			deps := BaseDeps{GQLClient: gqlClient}
			serverTool := GranularUpdatePullRequestDraftState(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)

			request := createMCPRequest(map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(1),
				"draft":      tc.draft,
			})
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			assert.False(t, result.IsError)
		})
	}
}

func TestGranularAddPullRequestReviewComment(t *testing.T) {
	mockedClient := githubv4mock.NewMockedHTTPClient(
		viewerIDQuery("U_testuser"),
		getPendingReviewsQuery(getPendingReviewsQueryParams{
			owner: "owner",
			repo:  "repo",
			prNum: 1,
			reviews: []pendingReviewQueryReview{
				{id: "PRR_123", authorID: "U_testuser"},
			},
		}),
		githubv4mock.NewMutationMatcher(
			struct {
				AddPullRequestReviewThread struct {
					Thread struct {
						ID githubv4.ID
					}
				} `graphql:"addPullRequestReviewThread(input: $input)"`
			}{},
			githubv4.AddPullRequestReviewThreadInput{
				Path:                githubv4.NewString("src/main.go"),
				Body:                githubv4.String("This needs a fix"),
				SubjectType:         githubv4mock.Ptr(githubv4.PullRequestReviewThreadSubjectTypeLine),
				Line:                githubv4mock.Ptr(githubv4.Int(42)),
				Side:                githubv4mock.Ptr(githubv4.DiffSideRight),
				PullRequestReviewID: githubv4mock.Ptr(githubv4.ID("PRR_123")),
			},
			nil,
			githubv4mock.DataResponse(map[string]any{
				"addPullRequestReviewThread": map[string]any{
					"thread": map[string]any{"id": "PRRT_456"},
				},
			}),
		),
	)
	gqlClient := githubv4.NewClient(mockedClient)
	deps := BaseDeps{GQLClient: gqlClient}
	serverTool := GranularAddPullRequestReviewComment(translations.NullTranslationHelper)
	handler := serverTool.Handler(deps)

	request := createMCPRequest(map[string]any{
		"owner":       "owner",
		"repo":        "repo",
		"pullNumber":  float64(1),
		"path":        "src/main.go",
		"body":        "This needs a fix",
		"subjectType": "LINE",
		"line":        float64(42),
		"side":        "RIGHT",
	})
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	assert.False(t, result.IsError)
}

func TestGranularResolveReviewThread(t *testing.T) {
	tests := []struct {
		name             string
		ghes             bool
		resolutionReason *string
		expectedReason   *string
	}{
		{
			name:             "enabled variant forwards resolution reason",
			resolutionReason: new("addressed"),
			expectedReason:   new("ADDRESSED"),
		},
		{name: "GHES omits resolution reason", ghes: true, resolutionReason: new("addressed")},
		{name: "without resolution reason"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockedClient := githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewMutationMatcher(
					struct {
						ResolveReviewThread struct {
							Thread struct {
								ID         githubv4.ID
								IsResolved githubv4.Boolean
							}
						} `graphql:"resolveReviewThread(input: $input)"`
					}{},
					ResolveReviewThreadInput{
						ThreadID:         githubv4.ID("PRRT_123"),
						ResolutionReason: newGQLStringlikePtr[githubv4.String](tc.expectedReason),
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"resolveReviewThread": map[string]any{
							"thread": map[string]any{"id": "PRRT_123", "isResolved": true},
						},
					}),
				),
			)
			gqlClient := githubv4.NewClient(mockedClient)
			deps := BaseDeps{GQLClient: gqlClient}
			serverTool := GranularResolveReviewThread(translations.NullTranslationHelper)
			if tc.ghes {
				serverTool = GranularResolveReviewThread(translations.NullTranslationHelper, WithHost(utils.HostTypeGHES))
			}
			handler := serverTool.Handler(deps)

			args := map[string]any{"threadID": "PRRT_123"}
			if tc.resolutionReason != nil {
				args["resolutionReason"] = *tc.resolutionReason
			}
			request := createMCPRequest(args)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			assert.False(t, result.IsError)
		})
	}
}

func TestGranularUnresolveReviewThread(t *testing.T) {
	mockedClient := githubv4mock.NewMockedHTTPClient(
		githubv4mock.NewMutationMatcher(
			struct {
				UnresolveReviewThread struct {
					Thread struct {
						ID         githubv4.ID
						IsResolved githubv4.Boolean
					}
				} `graphql:"unresolveReviewThread(input: $input)"`
			}{},
			githubv4.UnresolveReviewThreadInput{
				ThreadID: githubv4.ID("PRRT_123"),
			},
			nil,
			githubv4mock.DataResponse(map[string]any{
				"unresolveReviewThread": map[string]any{
					"thread": map[string]any{"id": "PRRT_123", "isResolved": false},
				},
			}),
		),
	)
	gqlClient := githubv4.NewClient(mockedClient)
	deps := BaseDeps{GQLClient: gqlClient}
	serverTool := GranularUnresolveReviewThread(translations.NullTranslationHelper)
	handler := serverTool.Handler(deps)

	request := createMCPRequest(map[string]any{
		"threadID": "PRRT_123",
	})
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	assert.False(t, result.IsError)
}

func TestGranularSetIssueFields(t *testing.T) {
	t.Run("mutation selects only issue identity", func(t *testing.T) {
		transport := &sequencedGraphQLTransport{
			t: t,
			responses: []func(capturedGraphQLRequest) (int, string){
				func(req capturedGraphQLRequest) (int, string) {
					assert.Contains(t, req.Query, "issue{id,url}")
					assert.NotContains(t, req.Query, "issueFieldValues")
					assert.NotContains(t, req.Query, "number")
					return http.StatusOK, `{"data":{"setIssueFieldValue":{"issue":{"id":"ISSUE_123","url":"https://github.com/owner/repo/issues/5"}}}}`
				},
			},
		}
		_, err := SetIssueFieldValues(context.Background(), githubv4.NewClient(&http.Client{Transport: transport}), SetIssueFieldValueInput{
			IssueID: githubv4.ID("ISSUE_123"),
			IssueFields: []IssueFieldCreateOrUpdateInput{{
				FieldID: githubv4.ID("FIELD_1"), TextValue: githubv4.NewString("hello"),
			}},
		})
		require.NoError(t, err)
	})

	t.Run("successful set with text value", func(t *testing.T) {
		matchers := []githubv4mock.Matcher{
			// Mock the issue ID query
			githubv4mock.NewQueryMatcher(
				struct {
					Repository struct {
						Issue struct {
							ID githubv4.ID
						} `graphql:"issue(number: $issueNumber)"`
					} `graphql:"repository(owner: $owner, name: $repo)"`
				}{},
				map[string]any{
					"owner":       githubv4.String("owner"),
					"repo":        githubv4.String("repo"),
					"issueNumber": githubv4.Int(5),
				},
				githubv4mock.DataResponse(map[string]any{
					"repository": map[string]any{
						"issue": map[string]any{"id": "ISSUE_123"},
					},
				}),
			),
			// Mock the setIssueFieldValue mutation
			githubv4mock.NewMutationMatcher(
				setIssueFieldValueMutation{},
				SetIssueFieldValueInput{
					IssueID: githubv4.ID("ISSUE_123"),
					IssueFields: []IssueFieldCreateOrUpdateInput{
						{
							FieldID:   githubv4.ID("FIELD_1"),
							TextValue: githubv4.NewString(githubv4.String("hello")),
						},
					},
				},
				nil,
				githubv4mock.DataResponse(map[string]any{
					"setIssueFieldValue": map[string]any{
						"issue": map[string]any{
							"id":  "ISSUE_123",
							"url": "https://github.com/owner/repo/issues/5",
						},
					},
				}),
			),
		}

		gqlClient := githubv4.NewClient(githubv4mock.NewMockedHTTPClient(matchers...))
		deps := BaseDeps{GQLClient: gqlClient}
		serverTool := GranularSetIssueFields(translations.NullTranslationHelper)
		handler := serverTool.Handler(deps)

		request := createMCPRequest(map[string]any{
			"owner":        "owner",
			"repo":         "repo",
			"issue_number": float64(5),
			"fields": []any{
				map[string]any{"field_id": "FIELD_1", "text_value": "hello"},
			},
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		assert.False(t, result.IsError)
	})

	t.Run("missing required parameter fields", func(t *testing.T) {
		deps := BaseDeps{}
		serverTool := GranularSetIssueFields(translations.NullTranslationHelper)
		handler := serverTool.Handler(deps)

		request := createMCPRequest(map[string]any{
			"owner":        "owner",
			"repo":         "repo",
			"issue_number": float64(5),
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		textContent := getTextResult(t, result)
		assert.Contains(t, textContent.Text, "missing required parameter: fields")
	})

	t.Run("empty fields array", func(t *testing.T) {
		deps := BaseDeps{}
		serverTool := GranularSetIssueFields(translations.NullTranslationHelper)
		handler := serverTool.Handler(deps)

		request := createMCPRequest(map[string]any{
			"owner":        "owner",
			"repo":         "repo",
			"issue_number": float64(5),
			"fields":       []any{},
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		textContent := getTextResult(t, result)
		assert.Contains(t, textContent.Text, "fields array must not be empty")
	})

	t.Run("field missing value", func(t *testing.T) {
		deps := BaseDeps{}
		serverTool := GranularSetIssueFields(translations.NullTranslationHelper)
		handler := serverTool.Handler(deps)

		request := createMCPRequest(map[string]any{
			"owner":        "owner",
			"repo":         "repo",
			"issue_number": float64(5),
			"fields": []any{
				map[string]any{"field_id": "FIELD_1"},
			},
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		textContent := getTextResult(t, result)
		assert.Contains(t, textContent.Text, "each field must have a value")
	})

	t.Run("multiple value keys returns error", func(t *testing.T) {
		deps := BaseDeps{}
		serverTool := GranularSetIssueFields(translations.NullTranslationHelper)
		handler := serverTool.Handler(deps)

		request := createMCPRequest(map[string]any{
			"owner":        "owner",
			"repo":         "repo",
			"issue_number": float64(5),
			"fields": []any{
				map[string]any{"field_id": "FIELD_1", "text_value": "hello", "number_value": float64(42)},
			},
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		textContent := getTextResult(t, result)
		assert.Contains(t, textContent.Text, "each field must have exactly one value")
	})

	t.Run("value key with delete returns error", func(t *testing.T) {
		deps := BaseDeps{}
		serverTool := GranularSetIssueFields(translations.NullTranslationHelper)
		handler := serverTool.Handler(deps)

		request := createMCPRequest(map[string]any{
			"owner":        "owner",
			"repo":         "repo",
			"issue_number": float64(5),
			"fields": []any{
				map[string]any{"field_id": "FIELD_1", "text_value": "hello", "delete": true},
			},
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		textContent := getTextResult(t, result)
		assert.Contains(t, textContent.Text, "each field must have exactly one value")
	})

	t.Run("successful set with text value and rationale", func(t *testing.T) {
		matchers := []githubv4mock.Matcher{
			githubv4mock.NewQueryMatcher(
				struct {
					Repository struct {
						Issue struct {
							ID githubv4.ID
						} `graphql:"issue(number: $issueNumber)"`
					} `graphql:"repository(owner: $owner, name: $repo)"`
				}{},
				map[string]any{
					"owner":       githubv4.String("owner"),
					"repo":        githubv4.String("repo"),
					"issueNumber": githubv4.Int(5),
				},
				githubv4mock.DataResponse(map[string]any{
					"repository": map[string]any{
						"issue": map[string]any{"id": "ISSUE_123"},
					},
				}),
			),
			githubv4mock.NewMutationMatcher(
				setIssueFieldValueMutation{},
				SetIssueFieldValueInput{
					IssueID: githubv4.ID("ISSUE_123"),
					IssueFields: []IssueFieldCreateOrUpdateInput{
						{
							FieldID:   githubv4.ID("FIELD_1"),
							TextValue: githubv4.NewString(githubv4.String("hello")),
							Rationale: githubv4.NewString(githubv4.String("Reflects the reported severity")),
						},
					},
				},
				nil,
				githubv4mock.DataResponse(map[string]any{
					"setIssueFieldValue": map[string]any{
						"issue": map[string]any{
							"id":  "ISSUE_123",
							"url": "https://github.com/owner/repo/issues/5",
						},
					},
				}),
			),
		}

		gqlClient := githubv4.NewClient(githubv4mock.NewMockedHTTPClient(matchers...))
		deps := BaseDeps{GQLClient: gqlClient}
		serverTool := GranularSetIssueFields(translations.NullTranslationHelper)
		handler := serverTool.Handler(deps)

		request := createMCPRequest(map[string]any{
			"owner":        "owner",
			"repo":         "repo",
			"issue_number": float64(5),
			"fields": []any{
				map[string]any{
					"field_id":   "FIELD_1",
					"text_value": "hello",
					"rationale":  "  Reflects the reported severity  ",
				},
			},
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		assert.False(t, result.IsError)
	})

	t.Run("rationale too long returns error", func(t *testing.T) {
		deps := BaseDeps{}
		serverTool := GranularSetIssueFields(translations.NullTranslationHelper)
		handler := serverTool.Handler(deps)

		request := createMCPRequest(map[string]any{
			"owner":        "owner",
			"repo":         "repo",
			"issue_number": float64(5),
			"fields": []any{
				map[string]any{
					"field_id":   "FIELD_1",
					"text_value": "hello",
					"rationale":  strings.Repeat("a", 281),
				},
			},
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		textContent := getTextResult(t, result)
		assert.Contains(t, textContent.Text, "field rationale must be 280 characters or less")
	})

	t.Run("successful set with confidence", func(t *testing.T) {
		confidence := "HIGH"
		matchers := []githubv4mock.Matcher{
			githubv4mock.NewQueryMatcher(
				struct {
					Repository struct {
						Issue struct {
							ID githubv4.ID
						} `graphql:"issue(number: $issueNumber)"`
					} `graphql:"repository(owner: $owner, name: $repo)"`
				}{},
				map[string]any{
					"owner":       githubv4.String("owner"),
					"repo":        githubv4.String("repo"),
					"issueNumber": githubv4.Int(5),
				},
				githubv4mock.DataResponse(map[string]any{
					"repository": map[string]any{
						"issue": map[string]any{"id": "ISSUE_123"},
					},
				}),
			),
			githubv4mock.NewMutationMatcher(
				setIssueFieldValueMutation{},
				SetIssueFieldValueInput{
					IssueID: githubv4.ID("ISSUE_123"),
					IssueFields: []IssueFieldCreateOrUpdateInput{
						{
							FieldID:    githubv4.ID("FIELD_1"),
							TextValue:  githubv4.NewString(githubv4.String("hello")),
							Confidence: &confidence,
						},
					},
				},
				nil,
				githubv4mock.DataResponse(map[string]any{
					"setIssueFieldValue": map[string]any{
						"issue": map[string]any{
							"id":  "ISSUE_123",
							"url": "https://github.com/owner/repo/issues/5",
						},
					},
				}),
			),
		}

		gqlClient := githubv4.NewClient(githubv4mock.NewMockedHTTPClient(matchers...))
		deps := BaseDeps{GQLClient: gqlClient}
		serverTool := GranularSetIssueFields(translations.NullTranslationHelper)
		handler := serverTool.Handler(deps)

		request := createMCPRequest(map[string]any{
			"owner":        "owner",
			"repo":         "repo",
			"issue_number": float64(5),
			"fields": []any{
				map[string]any{
					"field_id":   "FIELD_1",
					"text_value": "hello",
					"confidence": " high ",
				},
			},
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		assert.False(t, result.IsError)
	})

	t.Run("invalid confidence value returns error", func(t *testing.T) {
		deps := BaseDeps{}
		serverTool := GranularSetIssueFields(translations.NullTranslationHelper)
		handler := serverTool.Handler(deps)

		request := createMCPRequest(map[string]any{
			"owner":        "owner",
			"repo":         "repo",
			"issue_number": float64(5),
			"fields": []any{
				map[string]any{
					"field_id":   "FIELD_1",
					"text_value": "hello",
					"confidence": "very_high",
				},
			},
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		textContent := getTextResult(t, result)
		assert.Contains(t, textContent.Text, "confidence must be one of: LOW, MEDIUM, HIGH")
	})

	t.Run("confidence is sent when supplied", func(t *testing.T) {
		confidence := "HIGH"
		matchers := []githubv4mock.Matcher{
			githubv4mock.NewQueryMatcher(
				struct {
					Repository struct {
						Issue struct {
							ID githubv4.ID
						} `graphql:"issue(number: $issueNumber)"`
					} `graphql:"repository(owner: $owner, name: $repo)"`
				}{},
				map[string]any{
					"owner":       githubv4.String("owner"),
					"repo":        githubv4.String("repo"),
					"issueNumber": githubv4.Int(5),
				},
				githubv4mock.DataResponse(map[string]any{
					"repository": map[string]any{
						"issue": map[string]any{"id": "ISSUE_123"},
					},
				}),
			),
			githubv4mock.NewMutationMatcher(
				setIssueFieldValueMutation{},
				SetIssueFieldValueInput{
					IssueID: githubv4.ID("ISSUE_123"),
					IssueFields: []IssueFieldCreateOrUpdateInput{
						{
							FieldID:    githubv4.ID("FIELD_1"),
							TextValue:  githubv4.NewString(githubv4.String("hello")),
							Confidence: &confidence,
						},
					},
				},
				nil,
				githubv4mock.DataResponse(map[string]any{
					"setIssueFieldValue": map[string]any{
						"issue": map[string]any{
							"id":  "ISSUE_123",
							"url": "https://github.com/owner/repo/issues/5",
						},
					},
				}),
			),
		}

		gqlClient := githubv4.NewClient(githubv4mock.NewMockedHTTPClient(matchers...))
		deps := BaseDeps{GQLClient: gqlClient}
		serverTool := GranularSetIssueFields(translations.NullTranslationHelper)
		handler := serverTool.Handler(deps)

		request := createMCPRequest(map[string]any{
			"owner":        "owner",
			"repo":         "repo",
			"issue_number": float64(5),
			"fields": []any{
				map[string]any{
					"field_id":   "FIELD_1",
					"text_value": "hello",
					"confidence": "HIGH",
				},
			},
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		assert.False(t, result.IsError, getTextResult(t, result).Text)
	})

	t.Run("successful set with suggest flag", func(t *testing.T) {
		suggestTrue := githubv4.Boolean(true)
		matchers := []githubv4mock.Matcher{
			githubv4mock.NewQueryMatcher(
				struct {
					Repository struct {
						Issue struct {
							ID githubv4.ID
						} `graphql:"issue(number: $issueNumber)"`
					} `graphql:"repository(owner: $owner, name: $repo)"`
				}{},
				map[string]any{
					"owner":       githubv4.String("owner"),
					"repo":        githubv4.String("repo"),
					"issueNumber": githubv4.Int(5),
				},
				githubv4mock.DataResponse(map[string]any{
					"repository": map[string]any{
						"issue": map[string]any{"id": "ISSUE_123"},
					},
				}),
			),
			githubv4mock.NewMutationMatcher(
				setIssueFieldValueMutation{},
				SetIssueFieldValueInput{
					IssueID: githubv4.ID("ISSUE_123"),
					IssueFields: []IssueFieldCreateOrUpdateInput{
						{
							FieldID:   githubv4.ID("FIELD_1"),
							TextValue: githubv4.NewString(githubv4.String("hello")),
							Rationale: githubv4.NewString(githubv4.String("Reflects the reported severity")),
							Suggest:   &suggestTrue,
						},
					},
				},
				nil,
				githubv4mock.DataResponse(map[string]any{
					"setIssueFieldValue": map[string]any{
						"issue": map[string]any{
							"id":  "ISSUE_123",
							"url": "https://github.com/owner/repo/issues/5",
						},
					},
				}),
			),
		}

		gqlClient := githubv4.NewClient(githubv4mock.NewMockedHTTPClient(matchers...))
		deps := BaseDeps{GQLClient: gqlClient}
		serverTool := GranularSetIssueFields(translations.NullTranslationHelper)
		handler := serverTool.Handler(deps)

		request := createMCPRequest(map[string]any{
			"owner":        "owner",
			"repo":         "repo",
			"issue_number": float64(5),
			"fields": []any{
				map[string]any{
					"field_id":      "FIELD_1",
					"text_value":    "hello",
					"rationale":     "Reflects the reported severity",
					"is_suggestion": true,
				},
			},
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		assert.False(t, result.IsError)
	})

	t.Run("sends GraphQL-Features: update_issue_suggestions header on mutation", func(t *testing.T) {
		matchers := []githubv4mock.Matcher{
			githubv4mock.NewQueryMatcher(
				struct {
					Repository struct {
						Issue struct {
							ID githubv4.ID
						} `graphql:"issue(number: $issueNumber)"`
					} `graphql:"repository(owner: $owner, name: $repo)"`
				}{},
				map[string]any{
					"owner":       githubv4.String("owner"),
					"repo":        githubv4.String("repo"),
					"issueNumber": githubv4.Int(5),
				},
				githubv4mock.DataResponse(map[string]any{
					"repository": map[string]any{
						"issue": map[string]any{"id": "ISSUE_123"},
					},
				}),
			),
			githubv4mock.NewMutationMatcher(
				setIssueFieldValueMutation{},
				SetIssueFieldValueInput{
					IssueID: githubv4.ID("ISSUE_123"),
					IssueFields: []IssueFieldCreateOrUpdateInput{
						{
							FieldID:   githubv4.ID("FIELD_1"),
							TextValue: githubv4.NewString(githubv4.String("hello")),
						},
					},
				},
				nil,
				githubv4mock.DataResponse(map[string]any{
					"setIssueFieldValue": map[string]any{
						"issue": map[string]any{
							"id":  "ISSUE_123",
							"url": "https://github.com/owner/repo/issues/5",
						},
					},
				}),
			),
		}

		// Build a transport chain matching production: GraphQLFeaturesTransport
		// wraps a header-capturing spy, which forwards to the mock's RoundTripper.
		// This verifies the mutation request sets the update_issue_suggestions
		// feature flag so the rationale/suggest input fields are accepted.
		mockClient := githubv4mock.NewMockedHTTPClient(matchers...)
		spy := &headerCaptureTransport{inner: mockClient.Transport}
		httpClient := &http.Client{
			Transport: &transportpkg.GraphQLFeaturesTransport{Transport: spy},
		}
		gqlClient := githubv4.NewClient(httpClient)
		deps := BaseDeps{GQLClient: gqlClient}
		serverTool := GranularSetIssueFields(translations.NullTranslationHelper)
		handler := serverTool.Handler(deps)

		request := createMCPRequest(map[string]any{
			"owner":        "owner",
			"repo":         "repo",
			"issue_number": float64(5),
			"fields": []any{
				map[string]any{"field_id": "FIELD_1", "text_value": "hello"},
			},
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.False(t, result.IsError, getTextResult(t, result).Text)
		// The last request captured is the mutation; the preceding issue ID
		// query does not require the feature flag.
		assert.Equal(t, "update_issue_suggestions", spy.captured.Get(headers.GraphQLFeaturesHeader))
	})
}

// --- Reaction granular tool handler tests ---

func TestGranularAddIssueReaction(t *testing.T) {
	mockReaction := &gogithub.Reaction{
		ID:      new(int64(12345)),
		Content: new("+1"),
	}

	tests := []struct {
		name         string
		mockedClient *http.Client
		args         map[string]any
		expectErr    bool
	}{
		{
			name: "add reaction to issue successfully",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposIssuesReactionsByOwnerByRepoByIssueNumber: mockResponse(t, http.StatusCreated, mockReaction),
			}),
			args: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(42),
				"content":      "+1",
			},
			expectErr: false,
		},
		{
			name:         "missing owner returns error",
			mockedClient: MockHTTPClientWithHandlers(nil),
			args: map[string]any{
				"repo":         "repo",
				"issue_number": float64(42),
				"content":      "+1",
			},
			expectErr: true,
		},
		{
			name:         "missing content returns error",
			mockedClient: MockHTTPClientWithHandlers(nil),
			args: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(42),
			},
			expectErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{Client: client}
			serverTool := GranularAddIssueReaction(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)
			request := createMCPRequest(tc.args)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			if tc.expectErr {
				assert.True(t, result.IsError)
			} else {
				assert.False(t, result.IsError)
				textContent := getTextResult(t, result)
				var response MinimalResponse
				require.NoError(t, json.Unmarshal([]byte(textContent.Text), &response))
				assert.Equal(t, "12345", response.ID)
				assert.Equal(t, "https://api.github.com/repos/owner/repo/issues/42/reactions/12345", response.URL)
			}
		})
	}
}

func TestGranularRemoveIssueReaction(t *testing.T) {
	tests := []struct {
		name           string
		mockedClient   *http.Client
		args           map[string]any
		expectedErrMsg string
	}{
		{
			name: "remove reaction from issue successfully",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				DeleteReposIssuesReactionsByOwnerByRepoByIssueNumber: mockResponse(t, http.StatusNoContent, nil),
			}),
			args: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(42),
				"reaction_id":  float64(12345),
			},
		},
		{
			name:         "missing reaction_id returns error",
			mockedClient: MockHTTPClientWithHandlers(nil),
			args: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(42),
			},
			expectedErrMsg: "missing required parameter: reaction_id",
		},
		{
			name: "API error",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				DeleteReposIssuesReactionsByOwnerByRepoByIssueNumber: mockResponse(t, http.StatusNotFound, `{"message":"Not Found"}`),
			}),
			args: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(42),
				"reaction_id":  float64(12345),
			},
			expectedErrMsg: "failed to remove reaction from issue",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{Client: client}
			serverTool := GranularRemoveIssueReaction(translations.NullTranslationHelper)
			require.NotNil(t, serverTool.Tool.Annotations.DestructiveHint)
			assert.True(t, *serverTool.Tool.Annotations.DestructiveHint)
			handler := serverTool.Handler(deps)
			request := createMCPRequest(tc.args)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			if tc.expectedErrMsg != "" {
				require.True(t, result.IsError)
				assert.Contains(t, getErrorResult(t, result).Text, tc.expectedErrMsg)
				return
			}
			require.False(t, result.IsError)
			assert.Equal(t, "reaction successfully removed from issue", getTextResult(t, result).Text)
		})
	}
}

func TestGranularAddIssueCommentReaction(t *testing.T) {
	mockReaction := &gogithub.Reaction{
		ID:      new(int64(67890)),
		Content: new("heart"),
	}

	tests := []struct {
		name         string
		mockedClient *http.Client
		args         map[string]any
		expectErr    bool
	}{
		{
			name: "add reaction to issue comment successfully",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposIssuesCommentsReactionsByOwnerByRepoByCommentID: mockResponse(t, http.StatusCreated, mockReaction),
			}),
			args: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"comment_id": float64(999),
				"content":    "heart",
			},
			expectErr: false,
		},
		{
			name:         "missing comment_id returns error",
			mockedClient: MockHTTPClientWithHandlers(nil),
			args: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"content": "heart",
			},
			expectErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{Client: client}
			serverTool := GranularAddIssueCommentReaction(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)
			request := createMCPRequest(tc.args)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			if tc.expectErr {
				assert.True(t, result.IsError)
			} else {
				assert.False(t, result.IsError)
				textContent := getTextResult(t, result)
				var response MinimalResponse
				require.NoError(t, json.Unmarshal([]byte(textContent.Text), &response))
				assert.Equal(t, "67890", response.ID)
				assert.Equal(t, "https://api.github.com/repos/owner/repo/issues/comments/999/reactions/67890", response.URL)
			}
		})
	}
}

func TestGranularRemoveIssueCommentReaction(t *testing.T) {
	tests := []struct {
		name           string
		mockedClient   *http.Client
		args           map[string]any
		expectedErrMsg string
	}{
		{
			name: "remove reaction from issue comment successfully",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				DeleteReposIssuesCommentsReactionsByOwnerByRepoByCommentID: mockResponse(t, http.StatusNoContent, nil),
			}),
			args: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"comment_id":  float64(999),
				"reaction_id": float64(67890),
			},
		},
		{
			name:         "missing comment_id returns error",
			mockedClient: MockHTTPClientWithHandlers(nil),
			args: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"reaction_id": float64(67890),
			},
			expectedErrMsg: "missing required parameter: comment_id",
		},
		{
			name: "API error",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				DeleteReposIssuesCommentsReactionsByOwnerByRepoByCommentID: mockResponse(t, http.StatusNotFound, `{"message":"Not Found"}`),
			}),
			args: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"comment_id":  float64(999),
				"reaction_id": float64(67890),
			},
			expectedErrMsg: "failed to remove reaction from issue comment",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{Client: client}
			serverTool := GranularRemoveIssueCommentReaction(translations.NullTranslationHelper)
			require.NotNil(t, serverTool.Tool.Annotations.DestructiveHint)
			assert.True(t, *serverTool.Tool.Annotations.DestructiveHint)
			handler := serverTool.Handler(deps)
			request := createMCPRequest(tc.args)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			if tc.expectedErrMsg != "" {
				require.True(t, result.IsError)
				assert.Contains(t, getErrorResult(t, result).Text, tc.expectedErrMsg)
				return
			}
			require.False(t, result.IsError)
			assert.Equal(t, "reaction successfully removed from issue comment", getTextResult(t, result).Text)
		})
	}
}

func TestGranularAddPullRequestReviewCommentReaction(t *testing.T) {
	mockReaction := &gogithub.Reaction{
		ID:      new(int64(54321)),
		Content: new("rocket"),
	}

	tests := []struct {
		name         string
		mockedClient *http.Client
		args         map[string]any
		expectErr    bool
	}{
		{
			name: "add reaction to PR review comment successfully",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsCommentsReactionsByOwnerByRepoByCommentID: mockResponse(t, http.StatusCreated, mockReaction),
			}),
			args: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"comment_id": float64(888),
				"content":    "rocket",
			},
			expectErr: false,
		},
		{
			name:         "missing repo returns error",
			mockedClient: MockHTTPClientWithHandlers(nil),
			args: map[string]any{
				"owner":      "owner",
				"comment_id": float64(888),
				"content":    "rocket",
			},
			expectErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{Client: client}
			serverTool := GranularAddPullRequestReviewCommentReaction(translations.NullTranslationHelper)
			handler := serverTool.Handler(deps)
			request := createMCPRequest(tc.args)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			if tc.expectErr {
				assert.True(t, result.IsError)
			} else {
				assert.False(t, result.IsError)
				textContent := getTextResult(t, result)
				var response MinimalResponse
				require.NoError(t, json.Unmarshal([]byte(textContent.Text), &response))
				assert.Equal(t, "54321", response.ID)
				assert.Equal(t, "https://api.github.com/repos/owner/repo/pulls/comments/888/reactions/54321", response.URL)
			}
		})
	}
}

func TestGranularRemovePullRequestReviewCommentReaction(t *testing.T) {
	tests := []struct {
		name           string
		mockedClient   *http.Client
		args           map[string]any
		expectedErrMsg string
	}{
		{
			name: "remove reaction from PR review comment successfully",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				DeleteReposPullsCommentsReactionsByOwnerByRepoByCommentID: mockResponse(t, http.StatusNoContent, nil),
			}),
			args: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"comment_id":  float64(888),
				"reaction_id": float64(54321),
			},
		},
		{
			name:         "missing repo returns error",
			mockedClient: MockHTTPClientWithHandlers(nil),
			args: map[string]any{
				"owner":       "owner",
				"comment_id":  float64(888),
				"reaction_id": float64(54321),
			},
			expectedErrMsg: "missing required parameter: repo",
		},
		{
			name: "API error",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				DeleteReposPullsCommentsReactionsByOwnerByRepoByCommentID: mockResponse(t, http.StatusNotFound, `{"message":"Not Found"}`),
			}),
			args: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"comment_id":  float64(888),
				"reaction_id": float64(54321),
			},
			expectedErrMsg: "failed to remove reaction from pull request review comment",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{Client: client}
			serverTool := GranularRemovePullRequestReviewCommentReaction(translations.NullTranslationHelper)
			require.NotNil(t, serverTool.Tool.Annotations.DestructiveHint)
			assert.True(t, *serverTool.Tool.Annotations.DestructiveHint)
			handler := serverTool.Handler(deps)
			request := createMCPRequest(tc.args)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			if tc.expectedErrMsg != "" {
				require.True(t, result.IsError)
				assert.Contains(t, getErrorResult(t, result).Text, tc.expectedErrMsg)
				return
			}
			require.False(t, result.IsError)
			assert.Equal(t, "reaction successfully removed from pull request review comment", getTextResult(t, result).Text)
		})
	}
}

func labelsIssue(names ...string) *gogithub.Issue {
	labels := make([]*gogithub.Label, len(names))
	for i, name := range names {
		labels[i] = &gogithub.Label{Name: name}
	}
	return &gogithub.Issue{
		ID:      new(int64(42)),
		Number:  new(1),
		HTMLURL: new("https://github.com/owner/repo/issues/1"),
		Labels:  labels,
	}
}

func callUpdateIssueLabels(t *testing.T, httpClient *http.Client, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	deps := BaseDeps{Client: mustNewGHClient(t, httpClient)}
	serverTool := GranularUpdateIssueLabels(translations.NullTranslationHelper)
	handler := serverTool.Handler(deps)
	request := createMCPRequest(args)
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	return result
}

func labelsArgs(method string, labels ...any) map[string]any {
	if labels == nil {
		labels = []any{}
	}
	args := map[string]any{
		"owner":        "owner",
		"repo":         "repo",
		"issue_number": float64(1),
		"labels":       labels,
	}
	if method != "" {
		args["method"] = method
	}
	return args
}

func decodeLabelsResponse(t *testing.T, result *mcp.CallToolResult) GranularIssueLabelsResponse {
	t.Helper()
	require.False(t, result.IsError, "unexpected error: %v", result.Content)
	var out GranularIssueLabelsResponse
	require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &out))
	return out
}

func TestGranularUpdateIssueLabelsReplace(t *testing.T) {
	t.Run("omitted method defaults to replace and returns id, url and labels", func(t *testing.T) {
		result := callUpdateIssueLabels(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			PatchReposIssuesByOwnerByRepoByIssueNumber: expectRequestBody(t, map[string]any{"labels": []any{"bug", "enhancement"}}).
				andThen(mockResponse(t, http.StatusOK, labelsIssue("bug", "enhancement"))),
		}), labelsArgs("", "bug", "enhancement"))

		out := decodeLabelsResponse(t, result)
		assert.Equal(t, "42", out.ID)
		assert.Equal(t, "https://github.com/owner/repo/issues/1", out.URL)
		assert.Equal(t, []string{"bug", "enhancement"}, out.Labels)
	})

	t.Run("label names are trimmed", func(t *testing.T) {
		result := callUpdateIssueLabels(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			PatchReposIssuesByOwnerByRepoByIssueNumber: expectRequestBody(t, map[string]any{"labels": []any{"bug", "enhancement"}}).
				andThen(mockResponse(t, http.StatusOK, labelsIssue("bug", "enhancement"))),
		}), labelsArgs("replace", "  bug  ", map[string]any{"name": "  enhancement  "}))
		assert.False(t, result.IsError)
	})

	t.Run("empty list clears all labels", func(t *testing.T) {
		result := callUpdateIssueLabels(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			PatchReposIssuesByOwnerByRepoByIssueNumber: expectRequestBody(t, map[string]any{"labels": []any{}}).
				andThen(mockResponse(t, http.StatusOK, labelsIssue())),
		}), labelsArgs("replace"))
		assert.Equal(t, []string{}, decodeLabelsResponse(t, result).Labels)
	})

	for _, labels := range [][]any{{"   "}, {map[string]any{"name": "   "}}} {
		t.Run(fmt.Sprintf("whitespace-only name rejected: %v", labels), func(t *testing.T) {
			result := callUpdateIssueLabels(t, MockHTTPClientWithHandlers(nil), labelsArgs("replace", labels...))
			assert.Contains(t, getErrorResult(t, result).Text, "label name cannot be empty")
		})
	}
}

func TestGranularUpdateIssueLabelsAdd(t *testing.T) {
	t.Run("adds labels without replacing existing ones", func(t *testing.T) {
		result := callUpdateIssueLabels(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			PostReposIssuesLabelsByOwnerByRepoByIssueNumber: expectRequestBody(t, []any{"enhancement"}).
				andThen(mockResponse(t, http.StatusOK, []*gogithub.Label{{Name: "bug"}, {Name: "enhancement"}})),
			GetReposIssuesByOwnerByRepoByIssueNumber: mockResponse(t, http.StatusOK, labelsIssue("bug", "enhancement")),
		}), labelsArgs("add", "enhancement"))

		out := decodeLabelsResponse(t, result)
		assert.Equal(t, "42", out.ID)
		assert.Equal(t, []string{"bug", "enhancement"}, out.Labels)
	})

	t.Run("uses only the name of label objects and de-duplicates", func(t *testing.T) {
		result := callUpdateIssueLabels(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			PostReposIssuesLabelsByOwnerByRepoByIssueNumber: expectRequestBody(t, []any{"enhancement"}).
				andThen(mockResponse(t, http.StatusOK, []*gogithub.Label{{Name: "enhancement"}})),
			GetReposIssuesByOwnerByRepoByIssueNumber: mockResponse(t, http.StatusOK, labelsIssue("enhancement")),
		}), labelsArgs("add",
			map[string]any{"name": "enhancement", "rationale": "ignored for add"},
			"enhancement", " enhancement "))
		assert.False(t, result.IsError)
	})

	t.Run("method is trimmed and case-folded", func(t *testing.T) {
		result := callUpdateIssueLabels(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			PostReposIssuesLabelsByOwnerByRepoByIssueNumber: mockResponse(t, http.StatusOK, []*gogithub.Label{{Name: "bug"}}),
			GetReposIssuesByOwnerByRepoByIssueNumber:        mockResponse(t, http.StatusOK, labelsIssue("bug")),
		}), labelsArgs("  ADD  ", "bug"))
		assert.False(t, result.IsError)
	})

	t.Run("requires at least one label", func(t *testing.T) {
		result := callUpdateIssueLabels(t, MockHTTPClientWithHandlers(nil), labelsArgs("add"))
		assert.Contains(t, getErrorResult(t, result).Text, "at least one label is required")
	})
}

func TestGranularUpdateIssueLabelsRemove(t *testing.T) {
	t.Run("removes a label and returns the remaining labels", func(t *testing.T) {
		result := callUpdateIssueLabels(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			DeleteReposIssuesLabelsByOwnerByRepoByIssueNumberByName: mockResponse(t, http.StatusOK, []*gogithub.Label{{Name: "enhancement"}}),
			GetReposIssuesByOwnerByRepoByIssueNumber:                mockResponse(t, http.StatusOK, labelsIssue("enhancement")),
		}), labelsArgs("remove", "bug"))
		assert.Equal(t, []string{"enhancement"}, decodeLabelsResponse(t, result).Labels)
	})

	t.Run("de-duplicates labels before issuing deletes", func(t *testing.T) {
		var deleteCount int
		result := callUpdateIssueLabels(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			DeleteReposIssuesLabelsByOwnerByRepoByIssueNumberByName: func(w http.ResponseWriter, r *http.Request) {
				deleteCount++
				mockResponse(t, http.StatusOK, []*gogithub.Label{})(w, r)
			},
			GetReposIssuesByOwnerByRepoByIssueNumber: mockResponse(t, http.StatusOK, labelsIssue()),
		}), labelsArgs("remove", "bug", "bug", " bug "))
		require.False(t, result.IsError)
		assert.Equal(t, 1, deleteCount, "duplicate labels should collapse to a single DELETE")
	})

	for _, tc := range []struct{ label, wantPath string }{
		{"good first issue", "labels/good%20first%20issue"},
		{"status/blocked", "labels/status%2Fblocked"},
	} {
		t.Run("escapes label name in path: "+tc.label, func(t *testing.T) {
			// Catch-all handler: the keyed router matches decoded paths, where %2F becomes a separator.
			var deletePath string
			result := callUpdateIssueLabels(t, MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					deletePath = r.URL.EscapedPath()
					mockResponse(t, http.StatusOK, []*gogithub.Label{})(w, r)
					return
				}
				mockResponse(t, http.StatusOK, labelsIssue())(w, r)
			}), labelsArgs("remove", tc.label))
			require.False(t, result.IsError)
			assert.True(t, strings.HasSuffix(deletePath, tc.wantPath), "got path %q", deletePath)
		})
	}

	t.Run("surfaces API error and reports labels already removed", func(t *testing.T) {
		result := callUpdateIssueLabels(t, MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/labels/missing") {
				mockResponse(t, http.StatusNotFound, map[string]any{"message": "Label does not exist"})(w, r)
				return
			}
			mockResponse(t, http.StatusOK, []*gogithub.Label{})(w, r)
		}), labelsArgs("remove", "bug", "missing"))
		text := getErrorResult(t, result).Text
		assert.Contains(t, text, `failed to remove label "missing" from issue`)
		assert.Contains(t, text, "already removed: bug")
	})

	t.Run("rejects whitespace-only label names", func(t *testing.T) {
		result := callUpdateIssueLabels(t, MockHTTPClientWithHandlers(nil), labelsArgs("remove", "   "))
		assert.Contains(t, getErrorResult(t, result).Text, "label name cannot be empty")
	})
}

func TestGranularUpdateIssueLabelsInvalidMethod(t *testing.T) {
	result := callUpdateIssueLabels(t, MockHTTPClientWithHandlers(nil), labelsArgs("toggle", "bug"))
	assert.Contains(t, getErrorResult(t, result).Text, "method must be one of: replace, add, remove")
}

func TestGranularUpdateIssueLabelsIsDestructive(t *testing.T) {
	tool := GranularUpdateIssueLabels(translations.NullTranslationHelper).Tool
	require.NotNil(t, tool.Annotations)
	require.NotNil(t, tool.Annotations.DestructiveHint)
	assert.True(t, *tool.Annotations.DestructiveHint)
	assert.Contains(t, tool.Description, "replaces")
}
