package github

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/github/github-mcp-server/v2/internal/toolsnaps"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreatePullRequestReviewComment(t *testing.T) {
	t.Parallel()

	serverTool := CreatePullRequestReviewComment(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "create_pull_request_review_comment", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.False(t, tool.Annotations.ReadOnlyHint)
	schema := tool.InputSchema.(*jsonschema.Schema)
	for _, property := range []string{"owner", "repo", "pull_number", "body", "path", "commit_id", "subject_type", "line", "side", "start_line", "start_side"} {
		assert.Contains(t, schema.Properties, property)
	}
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "pull_number", "body", "path"})

	createdComment := map[string]any{
		"id":       int64(456),
		"body":     "Consider extracting this into a separate method.",
		"html_url": "https://github.com/owner/repo/pull/42#discussion_r456",
	}
	createdHandler := func(t *testing.T, expectedBody map[string]any) http.HandlerFunc {
		return expect(t, expectations{
			path:        "/repos/owner/repo/pulls/42/comments",
			requestBody: expectedBody,
		}).andThen(mockResponse(t, http.StatusCreated, createdComment))
	}
	commentPosted := &atomic.Bool{}
	unexpectedPost := func(w http.ResponseWriter, _ *http.Request) {
		commentPosted.Store(true)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":1}`))
	}

	tests := []struct {
		name               string
		handlers           func(t *testing.T) map[string]http.HandlerFunc
		requestArgs        map[string]any
		expectToolError    bool
		expectedToolErrMsg string
	}{
		{
			name: "single line comment on the given commit",
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"pull_number": float64(42),
				"body":        "Consider extracting this into a separate method.",
				"path":        "pkg/server.go",
				"commit_id":   "abc123",
				"line":        float64(10),
				"side":        "RIGHT",
			},
			handlers: func(t *testing.T) map[string]http.HandlerFunc {
				return map[string]http.HandlerFunc{
					PostReposPullsCommentsByOwnerByRepoByPullNumber: createdHandler(t, map[string]any{
						"body":         "Consider extracting this into a separate method.",
						"commit_id":    "abc123",
						"path":         "pkg/server.go",
						"subject_type": "line",
						"line":         float64(10),
						"side":         "RIGHT",
					}),
				}
			},
		},
		{
			name: "multi-line comment",
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"pull_number": float64(42),
				"body":        "Consider extracting this into a separate method.",
				"path":        "pkg/server.go",
				"commit_id":   "abc123",
				"line":        float64(14),
				"side":        "RIGHT",
				"start_line":  float64(10),
				"start_side":  "RIGHT",
			},
			handlers: func(t *testing.T) map[string]http.HandlerFunc {
				return map[string]http.HandlerFunc{
					PostReposPullsCommentsByOwnerByRepoByPullNumber: createdHandler(t, map[string]any{
						"body":         "Consider extracting this into a separate method.",
						"commit_id":    "abc123",
						"path":         "pkg/server.go",
						"subject_type": "line",
						"line":         float64(14),
						"side":         "RIGHT",
						"start_line":   float64(10),
						"start_side":   "RIGHT",
					}),
				}
			},
		},
		{
			name: "file comment",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"pull_number":  float64(42),
				"body":         "Consider extracting this into a separate method.",
				"path":         "pkg/server.go",
				"commit_id":    "abc123",
				"subject_type": "file",
			},
			handlers: func(t *testing.T) map[string]http.HandlerFunc {
				return map[string]http.HandlerFunc{
					PostReposPullsCommentsByOwnerByRepoByPullNumber: createdHandler(t, map[string]any{
						"body":         "Consider extracting this into a separate method.",
						"commit_id":    "abc123",
						"path":         "pkg/server.go",
						"subject_type": "file",
					}),
				}
			},
		},
		{
			name: "commit_id defaults to the pull request head commit",
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"pull_number": "42",
				"body":        "Consider extracting this into a separate method.",
				"path":        "pkg/server.go",
				"line":        "10",
			},
			handlers: func(t *testing.T) map[string]http.HandlerFunc {
				return map[string]http.HandlerFunc{
					GetReposPullsByOwnerByRepoByPullNumber: expectPath(t, "/repos/owner/repo/pulls/42").andThen(
						mockResponse(t, http.StatusOK, map[string]any{"number": 42, "head": map[string]any{"sha": "head456"}}),
					),
					PostReposPullsCommentsByOwnerByRepoByPullNumber: createdHandler(t, map[string]any{
						"body":         "Consider extracting this into a separate method.",
						"commit_id":    "head456",
						"path":         "pkg/server.go",
						"subject_type": "line",
						"line":         float64(10),
					}),
				}
			},
		},
		{
			name: "missing required parameter body",
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"pull_number": float64(42),
				"path":        "pkg/server.go",
				"line":        float64(10),
			},
			expectToolError:    true,
			expectedToolErrMsg: "missing required parameter: body",
		},
		{
			name: "missing required parameter pull_number",
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"body":  "Consider extracting this into a separate method.",
				"path":  "pkg/server.go",
				"line":  float64(10),
			},
			expectToolError:    true,
			expectedToolErrMsg: "missing required parameter: pull_number",
		},
		{
			name: "line comment without line",
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"pull_number": float64(42),
				"body":        "Consider extracting this into a separate method.",
				"path":        "pkg/server.go",
				"commit_id":   "abc123",
			},
			expectToolError:    true,
			expectedToolErrMsg: "missing required parameter: line",
		},
		{
			name: "file comment with a line",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"pull_number":  float64(42),
				"body":         "Consider extracting this into a separate method.",
				"path":         "pkg/server.go",
				"commit_id":    "abc123",
				"subject_type": "file",
				"line":         float64(10),
			},
			expectToolError:    true,
			expectedToolErrMsg: "not allowed when subject_type is file",
		},
		{
			name: "start_side without start_line",
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"pull_number": float64(42),
				"body":        "Consider extracting this into a separate method.",
				"path":        "pkg/server.go",
				"commit_id":   "abc123",
				"line":        float64(10),
				"start_side":  "RIGHT",
			},
			expectToolError:    true,
			expectedToolErrMsg: "start_side requires start_line",
		},
		{
			name: "start_line without start_side",
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"pull_number": float64(42),
				"body":        "Consider extracting this into a separate method.",
				"path":        "pkg/server.go",
				"commit_id":   "abc123",
				"line":        float64(14),
				"start_line":  float64(10),
			},
			expectToolError:    true,
			expectedToolErrMsg: "start_line requires start_side",
		},
		{
			name: "API error when creating the comment",
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"pull_number": float64(42),
				"body":        "Consider extracting this into a separate method.",
				"path":        "pkg/server.go",
				"commit_id":   "abc123",
				"line":        float64(999),
			},
			handlers: func(t *testing.T) map[string]http.HandlerFunc {
				return map[string]http.HandlerFunc{
					PostReposPullsCommentsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusUnprocessableEntity, map[string]any{
						"message": "Validation Failed",
						"errors":  []any{map[string]any{"message": "line must be part of the diff"}},
					}),
				}
			},
			expectToolError:    true,
			expectedToolErrMsg: "failed to create pull request review comment",
		},
		{
			name: "API error when reading the head commit",
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"pull_number": float64(42),
				"body":        "Consider extracting this into a separate method.",
				"path":        "pkg/server.go",
				"line":        float64(10),
			},
			handlers: func(t *testing.T) map[string]http.HandlerFunc {
				return map[string]http.HandlerFunc{
					GetReposPullsByOwnerByRepoByPullNumber:          mockResponse(t, http.StatusNotFound, map[string]any{"message": "Not Found"}),
					PostReposPullsCommentsByOwnerByRepoByPullNumber: unexpectedPost,
				}
			},
			expectToolError:    true,
			expectedToolErrMsg: "failed to get pull request head commit",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			handlers := map[string]http.HandlerFunc{}
			if tc.handlers != nil {
				handlers = tc.handlers(t)
			}
			client := mustNewGHClient(t, MockHTTPClientWithHandlers(handlers))
			deps := BaseDeps{Client: client}
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			if tc.expectToolError {
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedToolErrMsg)
				return
			}

			require.False(t, result.IsError)
			textContent := getTextResult(t, result)
			var response map[string]any
			require.NoError(t, json.Unmarshal([]byte(textContent.Text), &response))
			assert.Equal(t, map[string]any{
				"id":  "456",
				"url": "https://github.com/owner/repo/pull/42#discussion_r456",
			}, response)
		})
	}

	assert.False(t, commentPosted.Load(), "no comment may be posted when the head commit lookup fails")
}
