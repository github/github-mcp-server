package github

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/internal/githubv4mock"
	"github.com/github/github-mcp-server/v2/internal/toolsnaps"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func batchReviewThreadsMatcher(pullNumber int, first int, after any, threadID, body string) githubv4mock.Matcher {
	return githubv4mock.NewQueryMatcher(
		reviewThreadsQuery{},
		map[string]any{
			"owner":             githubv4.String("owner"),
			"repo":              githubv4.String("repo"),
			"prNum":             githubv4.Int(int32(pullNumber)), //nolint:gosec // test pull numbers are small constants
			"first":             githubv4.Int(int32(first)),      //nolint:gosec // test page sizes are small constants
			"commentsPerThread": githubv4.Int(100),
			"after":             after,
		},
		githubv4mock.DataResponse(batchReviewThreadsData(threadID, body)),
	)
}

// batchReviewThreadsData builds the GraphQL data payload for one pull
// request with a single review thread.
func batchReviewThreadsData(threadID, body string) map[string]any {
	return map[string]any{
		"repository": map[string]any{
			"pullRequest": map[string]any{
				"reviewThreads": map[string]any{
					"nodes": []map[string]any{
						{
							"id":          threadID,
							"isResolved":  false,
							"isOutdated":  false,
							"isCollapsed": false,
							"comments": map[string]any{
								"totalCount": 1,
								"nodes": []map[string]any{
									{
										"id":           "PRRC_1",
										"body":         body,
										"path":         "file.go",
										"line":         10,
										"originalLine": 10,
										"author":       map[string]any{"login": "reviewer"},
										"createdAt":    "2024-01-01T12:00:00Z",
										"updatedAt":    "2024-01-01T12:00:00Z",
										"url":          "https://github.com/owner/repo/pull/1#discussion_r1",
									},
								},
							},
						},
					},
					"pageInfo": map[string]any{
						"hasNextPage":     true,
						"hasPreviousPage": false,
						"startCursor":     "start",
						"endCursor":       "end-" + threadID,
					},
					"totalCount": 1,
				},
			},
		},
	}
}

// batchReviewThreadsTransport answers review-threads queries by pull
// request number. githubv4mock keys matchers by query string, so it cannot
// serve the same query with different variables in one client.
type batchReviewThreadsTransport struct {
	threadsByPullNumber map[int]map[string]any
	errorsByPullNumber  map[int]string
}

func (transport batchReviewThreadsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var gqlRequest struct {
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(req.Body).Decode(&gqlRequest); err != nil {
		return nil, err
	}
	pullNumber := int(gqlRequest.Variables["prNum"].(float64))

	var payload []byte
	var err error
	if message, ok := transport.errorsByPullNumber[pullNumber]; ok {
		payload, err = json.Marshal(githubv4mock.ErrorResponse(message))
	} else {
		payload, err = json.Marshal(githubv4mock.DataResponse(transport.threadsByPullNumber[pullNumber]))
	}
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(payload)),
		Request:    req,
	}, nil
}

func Test_GetPullRequestReviewThreadsBatch(t *testing.T) {
	serverTool := GetPullRequestReviewThreadsBatch(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "get_pull_request_review_threads_batch", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pull_numbers")
	assert.Contains(t, schema.Properties, "perPage")
	assert.Contains(t, schema.Properties, "after_by_pull_number")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "pull_numbers"})
	require.NotNil(t, schema.Properties["pull_numbers"].MaxItems)
	assert.Equal(t, maxBatchReviewThreadsPullRequests, *schema.Properties["pull_numbers"].MaxItems)

	tests := []struct {
		name           string
		gqlHTTPClient  *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedErrMsg string
		validateResult func(t *testing.T, output GetPullRequestReviewThreadsBatchOutput)
	}{
		{
			name: "multiple pull requests keyed by number with per-PR cursor",
			gqlHTTPClient: githubv4mock.NewMockedHTTPClient(
				batchReviewThreadsMatcher(42, 30, githubv4.String("cursor-42"), "RT_42", "thread on 42"),
				batchReviewThreadsMatcher(43, 30, (*githubv4.String)(nil), "RT_43", "thread on 43"),
			),
			requestArgs: map[string]any{
				"owner":                "owner",
				"repo":                 "repo",
				"pull_numbers":         []any{float64(42), float64(43)},
				"after_by_pull_number": map[string]any{"42": "cursor-42"},
			},
			validateResult: func(t *testing.T, output GetPullRequestReviewThreadsBatchOutput) {
				require.Len(t, output.Results, 2)
				entry42 := output.Results["42"]
				assert.Empty(t, entry42.Error)
				require.Len(t, entry42.ReviewThreads, 1)
				assert.Equal(t, "RT_42", entry42.ReviewThreads[0].ID)
				require.Len(t, entry42.ReviewThreads[0].Comments, 1)
				assert.Equal(t, "thread on 42", entry42.ReviewThreads[0].Comments[0].Body)
				require.NotNil(t, entry42.TotalCount)
				assert.Equal(t, 1, *entry42.TotalCount)
				require.NotNil(t, entry42.PageInfo)
				assert.Equal(t, "end-RT_42", entry42.PageInfo.EndCursor)

				entry43 := output.Results["43"]
				assert.Empty(t, entry43.Error)
				require.Len(t, entry43.ReviewThreads, 1)
				assert.Equal(t, "thread on 43", entry43.ReviewThreads[0].Comments[0].Body)
			},
		},
		{
			name: "missing pull request is a per-entry error, batch still succeeds",
			gqlHTTPClient: &http.Client{Transport: batchReviewThreadsTransport{
				threadsByPullNumber: map[int]map[string]any{42: batchReviewThreadsData("RT_42", "thread on 42")},
				errorsByPullNumber:  map[int]string{999: "Could not resolve to a PullRequest with the number of 999."},
			}},
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"pull_numbers": []any{float64(42), float64(999)},
			},
			validateResult: func(t *testing.T, output GetPullRequestReviewThreadsBatchOutput) {
				require.Len(t, output.Results, 2)
				assert.Empty(t, output.Results["42"].Error)
				assert.Len(t, output.Results["42"].ReviewThreads, 1)
				assert.Contains(t, output.Results["999"].Error, "Could not resolve to a PullRequest with the number of 999")
				assert.Empty(t, output.Results["999"].ReviewThreads)
			},
		},
		{
			name: "duplicate pull numbers are fetched once",
			gqlHTTPClient: githubv4mock.NewMockedHTTPClient(
				batchReviewThreadsMatcher(42, 5, (*githubv4.String)(nil), "RT_42", "thread on 42"),
			),
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"pull_numbers": []any{float64(42), float64(42)},
				"perPage":      float64(5),
			},
			validateResult: func(t *testing.T, output GetPullRequestReviewThreadsBatchOutput) {
				require.Len(t, output.Results, 1)
				assert.Len(t, output.Results["42"].ReviewThreads, 1)
			},
		},
		{
			name: "more than the maximum pull requests is rejected",
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"pull_numbers": func() []any {
					numbers := make([]any, 0, maxBatchReviewThreadsPullRequests+1)
					for i := 1; i <= maxBatchReviewThreadsPullRequests+1; i++ {
						numbers = append(numbers, float64(i))
					}
					return numbers
				}(),
			},
			expectError:    true,
			expectedErrMsg: "at most 20 pull requests",
		},
		{
			name: "empty pull_numbers is rejected",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"pull_numbers": []any{},
			},
			expectError:    true,
			expectedErrMsg: "pull_numbers",
		},
		{
			name: "non-positive pull number is rejected",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"pull_numbers": []any{float64(0)},
			},
			expectError:    true,
			expectedErrMsg: "pull request numbers between 1 and 2147483647",
		},
		{
			name: "perPage above maximum is rejected",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"pull_numbers": []any{float64(42)},
				"perPage":      float64(101),
			},
			expectError:    true,
			expectedErrMsg: "perPage must be between 1 and 100",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gqlClient *githubv4.Client
			if tc.gqlHTTPClient != nil {
				gqlClient = githubv4.NewClient(tc.gqlHTTPClient)
			} else {
				gqlClient = githubv4.NewClient(githubv4mock.NewMockedHTTPClient())
			}
			deps := BaseDeps{
				Client:          mustNewGHClient(t, nil),
				GQLClient:       gqlClient,
				RepoAccessCache: stubRepoAccessCache(nil, 5*time.Minute),
				Flags:           stubFeatureFlags(map[string]bool{}),
			}
			handler := serverTool.Handler(deps)
			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			if tc.expectError {
				require.True(t, result.IsError)
				assert.Contains(t, getErrorResult(t, result).Text, tc.expectedErrMsg)
				return
			}

			require.False(t, result.IsError)
			var output GetPullRequestReviewThreadsBatchOutput
			require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &output))
			tc.validateResult(t, output)
		})
	}
}
