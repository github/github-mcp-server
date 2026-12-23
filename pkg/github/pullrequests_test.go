package github

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/internal/githubv4mock"
	"github.com/github/github-mcp-server/v2/internal/toolsnaps"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_GetPullRequest(t *testing.T) {
	// Verify tool definition once
	serverTool := PullRequestRead(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "pull_request_read", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "method")
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.ElementsMatch(t, schema.Required, []string{"method", "owner", "repo", "pullNumber"})

	// Setup mock PR for success case
	mockPR := &github.PullRequest{
		Number:  new(42),
		Title:   new("Test PR"),
		State:   new("open"),
		HTMLURL: new("https://github.com/owner/repo/pull/42"),
		Head: &github.PullRequestBranch{
			SHA: new("abcd1234"),
			Ref: new("feature-branch"),
		},
		Base: &github.PullRequestBranch{
			Ref: new("main"),
		},
		Body: new("This is a test PR"),
		User: &github.User{
			Login: new("testuser"),
		},
	}

	tests := []struct {
		name            string
		mockedClient    *http.Client
		requestArgs     map[string]any
		expectError     bool
		expectedPR      *github.PullRequest
		expectedErrMsg  string
		lockdownEnabled bool
		restPermission  string
	}{
		{
			name: "successful PR fetch",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, mockPR),
			}),
			requestArgs: map[string]any{
				"method":     "get",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectError: false,
			expectedPR:  mockPR,
		},
		{
			name: "PR fetch fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message": "Not Found"}`))
				},
			}),
			requestArgs: map[string]any{
				"method":     "get",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(999),
			},
			expectError:    true,
			expectedErrMsg: "failed to get pull request",
		},
		{
			name: "lockdown enabled - user lacks push access",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, mockPR),
			}),
			requestArgs: map[string]any{
				"method":     "get",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectError:     true,
			expectedErrMsg:  "access to pull request is restricted by lockdown mode",
			lockdownEnabled: true,
			restPermission:  "read",
		},
		{
			name: "lockdown enabled - private repository",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, mockPR),
			}),
			requestArgs: map[string]any{
				"method":     "get",
				"owner":      "owner2",
				"repo":       "repo2",
				"pullNumber": float64(42),
			},
			expectError:     false,
			expectedPR:      mockPR,
			lockdownEnabled: true,
			restPermission:  "none",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			gqlClient := githubv4.NewClient(githubv4mock.NewMockedHTTPClient())

			var restClient *github.Client
			if tc.restPermission != "" {
				restClient = mockRESTPermissionServer(t, tc.restPermission, nil)
			}

			deps := BaseDeps{
				Client:          client,
				GQLClient:       gqlClient,
				RepoAccessCache: stubRepoAccessCache(restClient, 5*time.Minute),
				Flags:           stubFeatureFlags(map[string]bool{"lockdown-mode": tc.lockdownEnabled}),
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Unmarshal and verify the minimal result
			var returnedPR MinimalPullRequest
			err = json.Unmarshal([]byte(textContent.Text), &returnedPR)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedPR.GetNumber(), returnedPR.Number)
			assert.Equal(t, tc.expectedPR.GetTitle(), returnedPR.Title)
			assert.Equal(t, tc.expectedPR.GetState(), returnedPR.State)
			assert.Equal(t, tc.expectedPR.GetHTMLURL(), returnedPR.HTMLURL)
		})
	}
}

func Test_UpdatePullRequest(t *testing.T) {
	// Verify tool definition once
	serverTool := UpdatePullRequest(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "update_pull_request", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.Contains(t, schema.Properties, "draft")
	assert.Contains(t, schema.Properties, "title")
	assert.Contains(t, schema.Properties, "body")
	assert.Contains(t, schema.Properties, "state")
	assert.Contains(t, schema.Properties, "base")
	assert.Contains(t, schema.Properties, "maintainer_can_modify")
	assert.Contains(t, schema.Properties, "reviewers")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "pullNumber"})

	// Setup mock PR for success case
	mockUpdatedPR := &github.PullRequest{
		Number:              new(42),
		Title:               new("Updated Test PR Title"),
		State:               new("open"),
		HTMLURL:             new("https://github.com/owner/repo/pull/42"),
		Body:                new("Updated test PR body."),
		MaintainerCanModify: new(false),
		Draft:               new(false),
		Base: &github.PullRequestBranch{
			Ref: new("develop"),
		},
	}

	mockClosedPR := &github.PullRequest{
		Number: new(42),
		Title:  new("Test PR"),
		State:  new("closed"), // State updated
	}

	// Mock PR for when there are no updates but we still need a response
	mockPRWithReviewers := &github.PullRequest{
		Number: new(42),
		Title:  new("Test PR"),
		State:  new("open"),
		RequestedReviewers: []*github.User{
			{Login: new("reviewer1")},
			{Login: new("reviewer2")},
		},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedPR     *github.PullRequest
		expectedErrMsg string
	}{
		{
			name: "successful PR update (title, body, base, maintainer_can_modify)",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PatchReposPullsByOwnerByRepoByPullNumber: expectRequestBody(t, map[string]any{
					"title":                 "Updated Test PR Title",
					"body":                  "Updated test PR body.",
					"base":                  "develop",
					"maintainer_can_modify": false,
				}).andThen(
					mockResponse(t, http.StatusOK, mockUpdatedPR),
				),
				GetReposPullsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, mockUpdatedPR),
			}),
			requestArgs: map[string]any{
				"owner":                 "owner",
				"repo":                  "repo",
				"pullNumber":            float64(42),
				"title":                 "Updated Test PR Title",
				"body":                  "Updated test PR body.",
				"base":                  "develop",
				"maintainer_can_modify": false,
			},
			expectError: false,
			expectedPR:  mockUpdatedPR,
		},
		{
			name: "successful PR update (state)",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PatchReposPullsByOwnerByRepoByPullNumber: expectRequestBody(t, map[string]any{
					"state": "closed",
				}).andThen(
					mockResponse(t, http.StatusOK, mockClosedPR),
				),
				GetReposPullsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, mockClosedPR),
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"state":      "closed",
			},
			expectError: false,
			expectedPR:  mockClosedPR,
		},
		{
			name: "successful PR update with reviewers",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsRequestedReviewersByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, mockPRWithReviewers),
				GetReposPullsByOwnerByRepoByPullNumber:                    mockResponse(t, http.StatusOK, mockPRWithReviewers),
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"reviewers":  []any{"reviewer1", "reviewer2"},
			},
			expectError: false,
			expectedPR:  mockPRWithReviewers,
		},
		{
			name: "successful PR update with user and team reviewers",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsRequestedReviewersByOwnerByRepoByPullNumber: expectRequestBody(t, map[string]any{
					"reviewers":      []any{"reviewer1"},
					"team_reviewers": []any{"platform"},
				}).andThen(mockResponse(t, http.StatusOK, mockPRWithReviewers)),
				GetReposPullsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, mockPRWithReviewers),
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"reviewers":  []any{"reviewer1", "owner/platform"},
			},
			expectError: false,
			expectedPR:  mockPRWithReviewers,
		},
		{
			name: "successful PR update (title only)",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PatchReposPullsByOwnerByRepoByPullNumber: expectRequestBody(t, map[string]any{
					"title": "Updated Test PR Title",
				}).andThen(
					mockResponse(t, http.StatusOK, mockUpdatedPR),
				),
				GetReposPullsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, mockUpdatedPR),
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"title":      "Updated Test PR Title",
			},
			expectError: false,
			expectedPR:  mockUpdatedPR,
		},
		{
			name:         "no update parameters provided",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{}), // No API call expected
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				// No update fields
			},
			expectError:    false, // Error is returned in the result, not as Go error
			expectedErrMsg: "No update parameters provided",
		},
		{
			name: "PR update fails (API error)",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PatchReposPullsByOwnerByRepoByPullNumber: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = w.Write([]byte(`{"message": "Validation Failed"}`))
				},
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"title":      "Invalid Title Causing Error",
			},
			expectError:    true,
			expectedErrMsg: "failed to update pull request",
		},
		{
			name: "request reviewers fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsRequestedReviewersByOwnerByRepoByPullNumber: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = w.Write([]byte(`{"message": "Invalid reviewers"}`))
				},
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"reviewers":  []any{"invalid-user"},
			},
			expectError:    true,
			expectedErrMsg: "failed to request reviewers",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			gqlClient := githubv4.NewClient(nil)
			deps := BaseDeps{
				Client:    client,
				GQLClient: gqlClient,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError || tc.expectedErrMsg != "" {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				if tc.expectedErrMsg != "" {
					assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				}
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content
			textContent := getTextResult(t, result)

			// Unmarshal and verify the minimal result
			var updateResp MinimalResponse
			err = json.Unmarshal([]byte(textContent.Text), &updateResp)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedPR.GetHTMLURL(), updateResp.URL)
		})
	}
}

func Test_UpdatePullRequest_Draft(t *testing.T) {
	// Setup mock PR for success case
	mockUpdatedPR := &github.PullRequest{
		Number:              new(42),
		Title:               new("Test PR Title"),
		State:               new("open"),
		HTMLURL:             new("https://github.com/owner/repo/pull/42"),
		Body:                new("Test PR body."),
		MaintainerCanModify: new(false),
		Draft:               new(false), // Updated to ready for review
		Base: &github.PullRequestBranch{
			Ref: new("main"),
		},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedPR     *github.PullRequest
		expectedErrMsg string
	}{
		{
			name: "successful draft update to ready for review",
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							PullRequest struct {
								ID      githubv4.ID
								IsDraft githubv4.Boolean
							} `graphql:"pullRequest(number: $prNum)"`
						} `graphql:"repository(owner: $owner, name: $repo)"`
					}{},
					map[string]any{
						"owner": githubv4.String("owner"),
						"repo":  githubv4.String("repo"),
						"prNum": githubv4.Int(42),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"pullRequest": map[string]any{
								"id":      "PR_kwDOA0xdyM50BPaO",
								"isDraft": true, // Current state is draft
							},
						},
					}),
				),
				githubv4mock.NewMutationMatcher(
					struct {
						MarkPullRequestReadyForReview struct {
							PullRequest struct {
								ID      githubv4.ID
								IsDraft githubv4.Boolean
							}
						} `graphql:"markPullRequestReadyForReview(input: $input)"`
					}{},
					githubv4.MarkPullRequestReadyForReviewInput{
						PullRequestID: "PR_kwDOA0xdyM50BPaO",
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"markPullRequestReadyForReview": map[string]any{
							"pullRequest": map[string]any{
								"id":      "PR_kwDOA0xdyM50BPaO",
								"isDraft": false,
							},
						},
					}),
				),
			),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"draft":      false,
			},
			expectError: false,
			expectedPR:  mockUpdatedPR,
		},
		{
			name: "successful convert pull request to draft",
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							PullRequest struct {
								ID      githubv4.ID
								IsDraft githubv4.Boolean
							} `graphql:"pullRequest(number: $prNum)"`
						} `graphql:"repository(owner: $owner, name: $repo)"`
					}{},
					map[string]any{
						"owner": githubv4.String("owner"),
						"repo":  githubv4.String("repo"),
						"prNum": githubv4.Int(42),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"pullRequest": map[string]any{
								"id":      "PR_kwDOA0xdyM50BPaO",
								"isDraft": false, // Current state is draft
							},
						},
					}),
				),
				githubv4mock.NewMutationMatcher(
					struct {
						ConvertPullRequestToDraft struct {
							PullRequest struct {
								ID      githubv4.ID
								IsDraft githubv4.Boolean
							}
						} `graphql:"convertPullRequestToDraft(input: $input)"`
					}{},
					githubv4.ConvertPullRequestToDraftInput{
						PullRequestID: "PR_kwDOA0xdyM50BPaO",
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"convertPullRequestToDraft": map[string]any{
							"pullRequest": map[string]any{
								"id":      "PR_kwDOA0xdyM50BPaO",
								"isDraft": true,
							},
						},
					}),
				),
			),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"draft":      true,
			},
			expectError: false,
			expectedPR:  mockUpdatedPR,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// For draft-only tests, we need to mock both GraphQL and the final REST GET call
			restClient := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, mockUpdatedPR),
			}))
			gqlClient := githubv4.NewClient(tc.mockedClient)

			serverTool := UpdatePullRequest(translations.NullTranslationHelper)
			deps := BaseDeps{
				Client:    restClient,
				GQLClient: gqlClient,
			}
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)

			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			if tc.expectError || tc.expectedErrMsg != "" {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				if tc.expectedErrMsg != "" {
					assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				}
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			textContent := getTextResult(t, result)

			// Unmarshal and verify the minimal result
			var updateResp MinimalResponse
			err = json.Unmarshal([]byte(textContent.Text), &updateResp)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedPR.GetHTMLURL(), updateResp.URL)
		})
	}
}

func Test_ListPullRequests(t *testing.T) {
	// Verify tool definition once
	serverTool := ListPullRequests(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "list_pull_requests", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "state")
	assert.Contains(t, schema.Properties, "head")
	assert.Contains(t, schema.Properties, "base")
	assert.Contains(t, schema.Properties, "sort")
	assert.Contains(t, schema.Properties, "direction")
	assert.Contains(t, schema.Properties, "perPage")
	assert.Contains(t, schema.Properties, "page")
	assert.Contains(t, schema.Properties, "fields")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	// Setup mock PRs for success case
	mockPRs := []*github.PullRequest{
		{
			Number:  new(42),
			Title:   new("First PR"),
			State:   new("open"),
			HTMLURL: new("https://github.com/owner/repo/pull/42"),
			AutoMerge: &github.PullRequestAutoMerge{
				MergeMethod: new("squash"),
				EnabledBy:   &github.User{Login: new("octocat")},
			},
		},
		{
			Number:  new(43),
			Title:   new("Second PR"),
			State:   new("closed"),
			HTMLURL: new("https://github.com/owner/repo/pull/43"),
		},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedPRs    []*github.PullRequest
		expectedErrMsg string
	}{
		{
			name: "successful PRs listing",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepo: expectQueryParams(t, map[string]string{
					"state":     "all",
					"sort":      "created",
					"direction": "desc",
					"per_page":  "30",
					"page":      "1",
				}).andThen(
					mockResponse(t, http.StatusOK, mockPRs),
				),
			}),
			requestArgs: map[string]any{
				"owner":     "owner",
				"repo":      "repo",
				"state":     "all",
				"sort":      "created",
				"direction": "desc",
				"perPage":   float64(30),
				"page":      float64(1),
			},
			expectError: false,
			expectedPRs: mockPRs,
		},
		{
			name: "PRs listing fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepo: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"message": "Invalid request"}`))
				},
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"state": "invalid",
			},
			expectError:    true,
			expectedErrMsg: "failed to list pull requests",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			serverTool := ListPullRequests(translations.NullTranslationHelper)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Unmarshal and verify the result
			assert.NotContains(t, textContent.Text, `"auto_merge"`)
			var returnedPRs []MinimalPullRequest
			err = json.Unmarshal([]byte(textContent.Text), &returnedPRs)
			require.NoError(t, err)
			assert.Len(t, returnedPRs, 2)
			assert.Equal(t, *tc.expectedPRs[0].Number, returnedPRs[0].Number)
			assert.Equal(t, *tc.expectedPRs[0].Title, returnedPRs[0].Title)
			assert.Equal(t, *tc.expectedPRs[0].State, returnedPRs[0].State)
			assert.Equal(t, *tc.expectedPRs[1].Number, returnedPRs[1].Number)
			assert.Equal(t, *tc.expectedPRs[1].Title, returnedPRs[1].Title)
			assert.Equal(t, *tc.expectedPRs[1].State, returnedPRs[1].State)
		})
	}
}

func Test_ListPullRequests_MergedState(t *testing.T) {
	for _, tc := range []struct {
		name       string
		response   string
		wantMerged bool
	}{
		{"merged list entry", `[{"number":42,"state":"closed","merged_at":"2026-10-08T11:25:51Z"}]`, true},
		{"closed unmerged", `[{"number":42,"state":"closed","merged_at":null}]`, false},
		{"open", `[{"number":42,"state":"open","merged_at":null}]`, false},
		{"explicit true", `[{"number":42,"state":"closed","merged":true}]`, true},
		{"explicit false", `[{"number":42,"state":"closed","merged":false,"merged_at":"2026-10-08T11:25:51Z"}]`, false},
		{"zero timestamp", `[{"number":42,"state":"closed","merged_at":"0001-01-01T00:00:00Z"}]`, false},
	} {
		for _, fields := range [][]string{nil, {"number", "merged", "merged_at"}} {
			name := "all fields"
			if fields != nil {
				name = "selected fields"
			}
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
					GetReposPullsByOwnerByRepo: func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						_, err := w.Write([]byte(tc.response))
						require.NoError(t, err)
					},
				})
				deps := BaseDeps{Client: mustNewGHClient(t, mockedClient)}
				serverTool := ListPullRequests(translations.NullTranslationHelper)
				handler := serverTool.Handler(deps)
				args := map[string]any{"owner": "owner", "repo": "repo", "state": "all"}
				if fields != nil {
					args["fields"] = fields
				}
				request := createMCPRequest(args)
				result, err := handler(ContextWithDeps(t.Context(), deps), &request)
				require.NoError(t, err)
				require.False(t, result.IsError)
				var textPRs []MinimalPullRequest
				require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &textPRs))
				require.Len(t, textPRs, 1)
				assert.Equal(t, tc.wantMerged, textPRs[0].Merged)

				server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.1"}, nil)
				server.AddReceivingMiddleware(InjectDepsMiddleware(deps))
				serverTool.RegisterFunc(server, deps)
				serverTransport, clientTransport := mcp.NewInMemoryTransports()
				serverSession, err := server.Connect(t.Context(), serverTransport, nil)
				require.NoError(t, err)
				t.Cleanup(func() { _ = serverSession.Close() })
				client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.1"}, nil)
				clientSession, err := client.Connect(t.Context(), clientTransport, &mcp.ClientSessionOptions{
					ProtocolVersion: inventory.ProtocolVersionMultiRoundTrip,
				})
				require.NoError(t, err)
				t.Cleanup(func() { _ = clientSession.Close() })
				result, err = clientSession.CallTool(t.Context(), &mcp.CallToolParams{
					Name:      serverTool.Tool.Name,
					Arguments: args,
					Meta:      mcp.Meta{mcp.MetaKeyProtocolVersion: inventory.ProtocolVersionMultiRoundTrip},
				})
				require.NoError(t, err)
				require.False(t, result.IsError)
				structured, err := json.Marshal(result.StructuredContent)
				require.NoError(t, err)
				var typedPRs []ListPullRequestOutput
				require.NoError(t, json.Unmarshal(structured, &typedPRs))
				require.Len(t, typedPRs, 1)
				require.NotNil(t, typedPRs[0].Merged)
				assert.Equal(t, tc.wantMerged, *typedPRs[0].Merged)
			})
		}
	}
}

func Test_MergePullRequest(t *testing.T) {
	// Verify tool definition once
	serverTool := MergePullRequest(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "merge_pull_request", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.Contains(t, schema.Properties, "commit_title")
	assert.Contains(t, schema.Properties, "commit_message")
	assert.Contains(t, schema.Properties, "merge_method")
	assert.Contains(t, schema.Properties, "expectedHeadSha")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "pullNumber"})

	// Setup mock merge result for success case
	mockMergeResult := &github.PullRequestMergeResult{
		Merged:  new(true),
		Message: new("Pull Request successfully merged"),
		SHA:     new("abcd1234efgh5678"),
	}

	tests := []struct {
		name                string
		mockedClient        *http.Client
		requestArgs         map[string]any
		expectError         bool
		expectedMergeResult *github.PullRequestMergeResult
		expectedErrMsg      string
	}{
		{
			name: "successful merge without expected head SHA",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PutReposPullsMergeByOwnerByRepoByPullNumber: expectRequestBody(t, map[string]any{
					"commit_title":   "Merge PR #42",
					"commit_message": "Merging awesome feature",
					"merge_method":   "squash",
				}).andThen(
					mockResponse(t, http.StatusOK, mockMergeResult),
				),
			}),
			requestArgs: map[string]any{
				"owner":          "owner",
				"repo":           "repo",
				"pullNumber":     float64(42),
				"commit_title":   "Merge PR #42",
				"commit_message": "Merging awesome feature",
				"merge_method":   "squash",
			},
			expectError:         false,
			expectedMergeResult: mockMergeResult,
		},
		{
			name: "merge fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PutReposPullsMergeByOwnerByRepoByPullNumber: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusMethodNotAllowed)
					_, _ = w.Write([]byte(`{"message": "Pull request cannot be merged"}`))
				},
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectError:    true,
			expectedErrMsg: "failed to merge pull request",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			serverTool := MergePullRequest(translations.NullTranslationHelper)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Unmarshal and verify the result
			var returnedResult github.PullRequestMergeResult
			err = json.Unmarshal([]byte(textContent.Text), &returnedResult)
			require.NoError(t, err)
			assert.Equal(t, *tc.expectedMergeResult.Merged, *returnedResult.Merged)
			assert.Equal(t, *tc.expectedMergeResult.Message, *returnedResult.Message)
			assert.Equal(t, *tc.expectedMergeResult.SHA, *returnedResult.SHA)
		})
	}
}

func Test_SearchPullRequests(t *testing.T) {
	serverTool := SearchPullRequests(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "search_pull_requests", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "query")
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "sort")
	assert.Contains(t, schema.Properties, "order")
	assert.Contains(t, schema.Properties, "perPage")
	assert.Contains(t, schema.Properties, "page")
	assert.Contains(t, schema.Properties, "fields")
	assert.ElementsMatch(t, schema.Required, []string{"query"})

	mockSearchResult := &github.IssuesSearchResult{
		Total:             new(2),
		IncompleteResults: new(false),
		Issues: []*github.Issue{
			{
				Number:   new(42),
				Title:    new("Test PR 1"),
				Body:     new("Updated tests."),
				State:    new("open"),
				HTMLURL:  new("https://github.com/owner/repo/pull/1"),
				Comments: new(5),
				User: &github.User{
					Login: new("user1"),
				},
			},
			{
				Number:   new(43),
				Title:    new("Test PR 2"),
				Body:     new("Updated build scripts."),
				State:    new("open"),
				HTMLURL:  new("https://github.com/owner/repo/pull/2"),
				Comments: new(3),
				User: &github.User{
					Login: new("user2"),
				},
			},
		},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedResult *github.IssuesSearchResult
		expectedErrMsg string
	}{
		{
			name: "successful pull request search with all parameters",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetSearchIssues: expectQueryParams(
					t,
					map[string]string{
						"q":        "is:pr repo:owner/repo is:open",
						"sort":     "created",
						"order":    "desc",
						"page":     "1",
						"per_page": "30",
					},
				).andThen(
					mockResponse(t, http.StatusOK, mockSearchResult),
				),
			}),
			requestArgs: map[string]any{
				"query":   "repo:owner/repo is:open",
				"sort":    "created",
				"order":   "desc",
				"page":    float64(1),
				"perPage": float64(30),
			},
			expectError:    false,
			expectedResult: mockSearchResult,
		},
		{
			name: "pull request search with owner and repo parameters",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetSearchIssues: expectQueryParams(
					t,
					map[string]string{
						"q":        "repo:test-owner/test-repo is:pr draft:false",
						"sort":     "updated",
						"order":    "asc",
						"page":     "1",
						"per_page": "30",
					},
				).andThen(
					mockResponse(t, http.StatusOK, mockSearchResult),
				),
			}),
			requestArgs: map[string]any{
				"query": "draft:false",
				"owner": "test-owner",
				"repo":  "test-repo",
				"sort":  "updated",
				"order": "asc",
			},
			expectError:    false,
			expectedResult: mockSearchResult,
		},
		{
			name: "quoted repo text preserves owner/repo scope at the API boundary",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetSearchIssues: expectQueryParams(
					t,
					map[string]string{
						"q":        `repo:github/github-mcp-server is:pr "repo:foo/bar" bug`,
						"page":     "1",
						"per_page": "30",
					},
				).andThen(
					mockResponse(t, http.StatusOK, mockSearchResult),
				),
			}),
			requestArgs: map[string]any{
				"query": `"repo:foo/bar" bug`,
				"owner": "github",
				"repo":  "github-mcp-server",
			},
			expectError:    false,
			expectedResult: mockSearchResult,
		},
		{
			name: "pull request search with only owner parameter (should ignore it)",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetSearchIssues: expectQueryParams(
					t,
					map[string]string{
						"q":        "is:pr feature",
						"page":     "1",
						"per_page": "30",
					},
				).andThen(
					mockResponse(t, http.StatusOK, mockSearchResult),
				),
			}),
			requestArgs: map[string]any{
				"query": "feature",
				"owner": "test-owner",
			},
			expectError:    false,
			expectedResult: mockSearchResult,
		},
		{
			name: "pull request search with only repo parameter (should ignore it)",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetSearchIssues: expectQueryParams(
					t,
					map[string]string{
						"q":        "is:pr review-required",
						"page":     "1",
						"per_page": "30",
					},
				).andThen(
					mockResponse(t, http.StatusOK, mockSearchResult),
				),
			}),
			requestArgs: map[string]any{
				"query": "review-required",
				"repo":  "test-repo",
			},
			expectError:    false,
			expectedResult: mockSearchResult,
		},
		{
			name: "pull request search with minimal parameters",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetSearchIssues: mockResponse(t, http.StatusOK, mockSearchResult),
			}),
			requestArgs: map[string]any{
				"query": "is:pr repo:owner/repo is:open",
			},
			expectError:    false,
			expectedResult: mockSearchResult,
		},
		{
			name: "query with existing is:pr filter - no duplication",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetSearchIssues: expectQueryParams(
					t,
					map[string]string{
						"q":        "is:pr repo:github/github-mcp-server is:open draft:false",
						"page":     "1",
						"per_page": "30",
					},
				).andThen(
					mockResponse(t, http.StatusOK, mockSearchResult),
				),
			}),
			requestArgs: map[string]any{
				"query": "is:pr repo:github/github-mcp-server is:open draft:false",
			},
			expectError:    false,
			expectedResult: mockSearchResult,
		},
		{
			name: "query with existing repo: filter and conflicting owner/repo params - uses query filter",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetSearchIssues: expectQueryParams(
					t,
					map[string]string{
						"q":        "is:pr repo:github/github-mcp-server author:octocat",
						"page":     "1",
						"per_page": "30",
					},
				).andThen(
					mockResponse(t, http.StatusOK, mockSearchResult),
				),
			}),
			requestArgs: map[string]any{
				"query": "repo:github/github-mcp-server author:octocat",
				"owner": "different-owner",
				"repo":  "different-repo",
			},
			expectError:    false,
			expectedResult: mockSearchResult,
		},
		{
			name: "complex query with existing is:pr filter and OR operators",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetSearchIssues: expectQueryParams(
					t,
					map[string]string{
						"q":        "is:pr repo:github/github-mcp-server (label:bug OR label:enhancement OR label:feature)",
						"page":     "1",
						"per_page": "30",
					},
				).andThen(
					mockResponse(t, http.StatusOK, mockSearchResult),
				),
			}),
			requestArgs: map[string]any{
				"query": "is:pr repo:github/github-mcp-server (label:bug OR label:enhancement OR label:feature)",
			},
			expectError:    false,
			expectedResult: mockSearchResult,
		},
		{
			name: "search pull requests fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetSearchIssues: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"message": "Validation Failed"}`))
				},
			}),
			requestArgs: map[string]any{
				"query": "invalid:query",
			},
			expectError:    true,
			expectedErrMsg: "failed to search pull requests",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			serverTool := SearchPullRequests(translations.NullTranslationHelper)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.NotNil(t, result)
				require.True(t, result.IsError)
				textContent := getErrorResult(t, result)
				assert.Contains(t, textContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Unmarshal and verify the result
			var returnedResult github.IssuesSearchResult
			err = json.Unmarshal([]byte(textContent.Text), &returnedResult)
			require.NoError(t, err)
			assert.Equal(t, *tc.expectedResult.Total, *returnedResult.Total)
			assert.Equal(t, *tc.expectedResult.IncompleteResults, *returnedResult.IncompleteResults)
			assert.Len(t, returnedResult.Issues, len(tc.expectedResult.Issues))
			for i, issue := range returnedResult.Issues {
				assert.Equal(t, *tc.expectedResult.Issues[i].Number, *issue.Number)
				assert.Equal(t, *tc.expectedResult.Issues[i].Title, *issue.Title)
				assert.Equal(t, *tc.expectedResult.Issues[i].State, *issue.State)
				assert.Equal(t, *tc.expectedResult.Issues[i].HTMLURL, *issue.HTMLURL)
				assert.Equal(t, *tc.expectedResult.Issues[i].User.Login, *issue.User.Login)
			}
		})
	}

}

func Test_GetPullRequestFiles(t *testing.T) {
	// Verify tool definition once
	serverTool := PullRequestRead(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "pull_request_read", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "method")
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.Contains(t, schema.Properties, "page")
	assert.Contains(t, schema.Properties, "perPage")
	assert.ElementsMatch(t, schema.Required, []string{"method", "owner", "repo", "pullNumber"})

	// Setup mock PR files for success case
	mockFiles := []*github.CommitFile{
		{
			Filename:  new("file1.go"),
			Status:    new("modified"),
			Additions: new(10),
			Deletions: new(5),
			Changes:   new(15),
			Patch:     new("@@ -1,5 +1,10 @@"),
		},
		{
			Filename:  new("file2.go"),
			Status:    new("added"),
			Additions: new(20),
			Deletions: new(0),
			Changes:   new(20),
			Patch:     new("@@ -0,0 +1,20 @@"),
		},
	}

	tests := []struct {
		name            string
		mockedClient    *http.Client
		requestArgs     map[string]any
		expectError     bool
		expectedFiles   []*github.CommitFile
		expectedErrMsg  string
		lockdownEnabled bool
		restPermission  string
	}{
		{
			name: "successful files fetch",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsFilesByOwnerByRepoByPullNumber: expectQueryParams(t, map[string]string{
					"page":     "1",
					"per_page": "30",
				}).andThen(
					mockResponse(t, http.StatusOK, mockFiles),
				),
			}),
			requestArgs: map[string]any{
				"method":     "get_files",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectError:   false,
			expectedFiles: mockFiles,
		},
		{
			name: "successful files fetch with pagination",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsFilesByOwnerByRepoByPullNumber: expectQueryParams(t, map[string]string{
					"page":     "2",
					"per_page": "10",
				}).andThen(
					mockResponse(t, http.StatusOK, mockFiles),
				),
			}),
			requestArgs: map[string]any{
				"method":     "get_files",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"page":       float64(2),
				"perPage":    float64(10),
			},
			expectError:   false,
			expectedFiles: mockFiles,
		},
		{
			name: "files fetch fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsFilesByOwnerByRepoByPullNumber: expectQueryParams(t, map[string]string{
					"page":     "1",
					"per_page": "30",
				}).andThen(
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Not Found"}`))
					}),
				),
			}),
			requestArgs: map[string]any{
				"method":     "get_files",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(999),
			},
			expectError:    true,
			expectedErrMsg: "failed to get pull request files",
		},
		{
			name: "lockdown enabled - author lacks push access",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, &github.PullRequest{
					Number: new(42),
					User:   &github.User{Login: new("reader")},
				}),
			}),
			requestArgs: map[string]any{
				"method":     "get_files",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			lockdownEnabled: true,
			restPermission:  "read",
			expectError:     true,
			expectedErrMsg:  "access to pull request is restricted by lockdown mode",
		},
		{
			name: "lockdown enabled - author has push access",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, &github.PullRequest{
					Number: new(42),
					User:   &github.User{Login: new("writer")},
				}),
				GetReposPullsFilesByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, mockFiles),
			}),
			requestArgs: map[string]any{
				"method":     "get_files",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			lockdownEnabled: true,
			restPermission:  "write",
			expectError:     false,
			expectedFiles:   mockFiles,
		},
		{
			name: "lockdown enabled - pull request fetch fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message": "Not Found"}`))
				}),
			}),
			requestArgs: map[string]any{
				"method":     "get_files",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(999),
			},
			lockdownEnabled: true,
			restPermission:  "read",
			expectError:     true,
			expectedErrMsg:  "failed to get pull request",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			serverTool := PullRequestRead(translations.NullTranslationHelper)

			var restClient *github.Client
			if tc.lockdownEnabled {
				restClient = mockRESTPermissionServer(t, tc.restPermission, nil)
			}

			deps := BaseDeps{
				Client:          client,
				RepoAccessCache: stubRepoAccessCache(restClient, 5*time.Minute),
				Flags:           stubFeatureFlags(map[string]bool{"lockdown-mode": tc.lockdownEnabled}),
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Unmarshal and verify the result
			var returnedFiles []MinimalPRFile
			err = json.Unmarshal([]byte(textContent.Text), &returnedFiles)
			require.NoError(t, err)
			assert.Len(t, returnedFiles, len(tc.expectedFiles))
			for i, file := range returnedFiles {
				assert.Equal(t, tc.expectedFiles[i].GetFilename(), file.Filename)
				assert.Equal(t, tc.expectedFiles[i].GetStatus(), file.Status)
				assert.Equal(t, tc.expectedFiles[i].GetAdditions(), file.Additions)
				assert.Equal(t, tc.expectedFiles[i].GetDeletions(), file.Deletions)
			}
		})
	}
}

func Test_GetPullRequestFilesRawPatchFeatureFlag(t *testing.T) {
	largePatch := "@@ -0,0 +1,2048 @@\n" + strings.Repeat("+large patch line\n", 2048)

	tests := []struct {
		name           string
		rawPatches     bool
		dependencyFlag bool
		requestOff     bool
		filename       string
		patch          string
		expected       string
		expectedRaw    string
	}{
		{
			name:     "disabled preserves existing JSON response byte for byte",
			patch:    "@@ -1 +1 @@\n-old\n+new\n",
			expected: `[{"filename":"large.go","status":"modified","additions":2048,"deletions":3,"changes":2051,"patch":"@@ -1 +1 @@\n-old\n+new\n"},{"filename":"binary.png","status":"modified"}]`,
		},
		{
			name:       "enabled returns raw patch and metadata without patch field",
			rawPatches: true,
			patch:      largePatch,
		},
		{
			name:        "enabled quotes control characters in raw patch filename",
			rawPatches:  true,
			filename:    "bad\nFile: forged.go\r+forged\t\x1b",
			patch:       largePatch,
			expectedRaw: "File: \"bad\\nFile: forged.go\\r+forged\\t\\x1b\"\n" + largePatch,
		},
		{
			name:           "dependency checker enables raw patches without request feature state",
			rawPatches:     true,
			dependencyFlag: true,
			patch:          largePatch,
		},
		{
			name:           "request feature state overrides dependency checker",
			dependencyFlag: true,
			requestOff:     true,
			patch:          "@@ -1 +1 @@\n-old\n+new\n",
			expected:       `[{"filename":"large.go","status":"modified","additions":2048,"deletions":3,"changes":2051,"patch":"@@ -1 +1 @@\n-old\n+new\n"},{"filename":"binary.png","status":"modified"}]`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			filename := tc.filename
			if filename == "" {
				filename = "large.go"
			}
			files := []*github.CommitFile{
				{
					Filename:  new(filename),
					Status:    new("modified"),
					Additions: new(2048),
					Deletions: new(3),
					Changes:   new(2051),
					Patch:     new(tc.patch),
				},
				{
					Filename:  new("binary.png"),
					Status:    new("modified"),
					Additions: new(0),
					Deletions: new(0),
					Changes:   new(0),
					SHA:       new("blob-sha"),
				},
			}
			client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsFilesByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, files),
			}))
			deps := BaseDeps{Client: client}
			if tc.dependencyFlag {
				deps.featureChecker = featureCheckerFor(FeatureFlagGetFilesRawPatch)
			}
			ctx := ContextWithDeps(context.Background(), deps)
			if tc.rawPatches && !tc.dependencyFlag {
				ctx = inventory.WithFeatureState(ctx, featureCheckerFor(FeatureFlagGetFilesRawPatch))
			} else if tc.requestOff {
				ctx = inventory.WithFeatureState(ctx, featureCheckerFor())
			}

			request := createMCPRequest(map[string]any{
				"method":     "get_files",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			})
			serverTool := PullRequestRead(translations.NullTranslationHelper)
			result, err := serverTool.Handler(deps)(ctx, &request)
			require.NoError(t, err)
			require.False(t, result.IsError)

			if !tc.rawPatches {
				require.Len(t, result.Content, 1)
				assert.Equal(t, tc.expected, result.Content[0].(*mcp.TextContent).Text)
				return
			}

			require.Len(t, result.Content, 2)
			metadataText := result.Content[0].(*mcp.TextContent).Text
			var metadata []map[string]any
			require.NoError(t, json.Unmarshal([]byte(metadataText), &metadata))
			require.Len(t, metadata, 2)
			assert.Equal(t, filename, metadata[0]["filename"])
			assert.Equal(t, "modified", metadata[0]["status"])
			assert.Equal(t, float64(2048), metadata[0]["additions"])
			assert.Equal(t, float64(3), metadata[0]["deletions"])
			assert.NotContains(t, metadata[0], "patch")
			assert.Equal(t, "binary.png", metadata[1]["filename"])
			assert.NotContains(t, metadata[1], "patch")

			rawPatch := result.Content[1].(*mcp.TextContent).Text
			expectedRaw := tc.expectedRaw
			if expectedRaw == "" {
				expectedRaw = "File: \"large.go\"\n" + tc.patch
			}
			assert.Equal(t, expectedRaw, rawPatch)
			assert.Contains(t, rawPatch, tc.patch)
		})
	}
}

func Test_GetPullRequestFilesRawPatchRegisteredModern(t *testing.T) {
	patch := "@@ -1 +1 @@\n-old \"quoted\"\n+new \\path\n"
	files := []*github.CommitFile{
		{Filename: new("file.go"), Status: new("modified"), Patch: &patch},
		{Filename: new("binary.png"), Status: new("modified")},
	}
	client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		GetReposPullsFilesByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, files),
	}))
	deps := BaseDeps{Client: client}
	server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v1"}, nil)
	server.AddReceivingMiddleware(InjectDepsMiddleware(deps))
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			return next(inventory.WithFeatureState(ctx, featureCheckerFor(FeatureFlagGetFilesRawPatch)), method, request)
		}
	})
	tool := PullRequestRead(translations.NullTranslationHelper)
	tool.RegisterFunc(server, deps)
	session := connectCommentVisibilityClient(t, server, inventory.ProtocolVersionMultiRoundTrip)

	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: tool.Tool.Name,
		Arguments: map[string]any{
			"method": "get_files", "owner": "owner", "repo": "repo", "pullNumber": 42,
		},
	})
	require.NoError(t, err)
	require.False(t, result.IsError)
	require.Len(t, result.Content, 2)
	metadata, ok := result.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	assert.JSONEq(t, `[{"filename":"file.go","status":"modified"},{"filename":"binary.png","status":"modified"}]`, metadata.Text)
	raw, ok := result.Content[1].(*mcp.TextContent)
	require.True(t, ok)
	assert.Equal(t, "File: \"file.go\"\n"+patch, raw.Text)
	structured, err := json.Marshal(result.StructuredContent)
	require.NoError(t, err)
	assert.JSONEq(t, `[{"filename":"file.go","status":"modified","patch":"@@ -1 +1 @@\n-old \"quoted\"\n+new \\path\n"},{"filename":"binary.png","status":"modified"}]`, string(structured))
}

func Test_GetPullRequestCommits(t *testing.T) {
	// Verify tool definition once
	serverTool := PullRequestRead(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "pull_request_read", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "method")
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.Contains(t, schema.Properties, "page")
	assert.Contains(t, schema.Properties, "perPage")
	assert.ElementsMatch(t, schema.Required, []string{"method", "owner", "repo", "pullNumber"})

	authorDate := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	mockCommits := []*github.RepositoryCommit{
		{
			SHA:     new("abc123def456"),
			HTMLURL: new("https://github.com/owner/repo/commit/abc123def456"),
			Commit: &github.Commit{
				Message: new("feat: add commit listing"),
				Author: &github.CommitAuthor{
					Name:  new("Test User"),
					Email: new("test@example.com"),
					Date:  &github.Timestamp{Time: authorDate},
				},
				Committer: &github.CommitAuthor{
					Name:  new("Merge Bot"),
					Email: new("merge@example.com"),
					Date:  &github.Timestamp{Time: authorDate.Add(30 * time.Minute)},
				},
			},
			Author: &github.User{
				Login:     new("test-user"),
				ID:        new(int64(12345)),
				HTMLURL:   new("https://github.com/test-user"),
				AvatarURL: new("https://github.com/test-user.png"),
			},
			Committer: &github.User{
				Login:     new("merge-bot"),
				ID:        new(int64(67890)),
				HTMLURL:   new("https://github.com/merge-bot"),
				AvatarURL: new("https://github.com/merge-bot.png"),
			},
		},
		{
			SHA:     new("def456abc789"),
			HTMLURL: new("https://github.com/owner/repo/commit/def456abc789"),
			Commit: &github.Commit{
				Message: new("fix: handle pagination"),
			},
		},
	}

	tests := []struct {
		name            string
		mockedClient    *http.Client
		requestArgs     map[string]any
		expectError     bool
		expectedCommits []*github.RepositoryCommit
		expectedErrMsg  string
		lockdownEnabled bool
		restPermission  string
	}{
		{
			name: "successful commits fetch",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsCommitsByOwnerByRepoByPullNumber: expectQueryParams(t, map[string]string{
					"page":     "1",
					"per_page": "30",
				}).andThen(
					mockResponse(t, http.StatusOK, mockCommits),
				),
			}),
			requestArgs: map[string]any{
				"method":     "get_commits",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectError:     false,
			expectedCommits: mockCommits,
		},
		{
			name: "successful commits fetch with pagination",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsCommitsByOwnerByRepoByPullNumber: expectQueryParams(t, map[string]string{
					"page":     "2",
					"per_page": "10",
				}).andThen(
					mockResponse(t, http.StatusOK, mockCommits),
				),
			}),
			requestArgs: map[string]any{
				"method":     "get_commits",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"page":       float64(2),
				"perPage":    float64(10),
			},
			expectError:     false,
			expectedCommits: mockCommits,
		},
		{
			name: "commits fetch fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsCommitsByOwnerByRepoByPullNumber: expectQueryParams(t, map[string]string{
					"page":     "1",
					"per_page": "30",
				}).andThen(
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Not Found"}`))
					}),
				),
			}),
			requestArgs: map[string]any{
				"method":     "get_commits",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(999),
			},
			expectError:    true,
			expectedErrMsg: "failed to get pull request commits",
		},
		{
			name: "lockdown enabled - author lacks push access",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, &github.PullRequest{
					Number: new(42),
					User:   &github.User{Login: new("reader")},
				}),
			}),
			requestArgs: map[string]any{
				"method":     "get_commits",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			lockdownEnabled: true,
			restPermission:  "read",
			expectError:     true,
			expectedErrMsg:  "access to pull request is restricted by lockdown mode",
		},
		{
			name: "lockdown enabled - author has push access",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, &github.PullRequest{
					Number: new(42),
					User:   &github.User{Login: new("writer")},
				}),
				GetReposPullsCommitsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, mockCommits),
			}),
			requestArgs: map[string]any{
				"method":     "get_commits",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			lockdownEnabled: true,
			restPermission:  "write",
			expectError:     false,
			expectedCommits: mockCommits,
		},
		{
			name: "lockdown enabled - trusted bot author lacks push access",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, &github.PullRequest{
					Number: new(42),
					User:   &github.User{Login: new("github-actions[bot]")},
				}),
				GetReposPullsCommitsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, mockCommits),
			}),
			requestArgs: map[string]any{
				"method":     "get_commits",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			lockdownEnabled: true,
			restPermission:  "read",
			expectError:     false,
			expectedCommits: mockCommits,
		},
		{
			name: "lockdown enabled - pull request fetch fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message": "Not Found"}`))
				}),
			}),
			requestArgs: map[string]any{
				"method":     "get_commits",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(999),
			},
			lockdownEnabled: true,
			restPermission:  "read",
			expectError:     true,
			expectedErrMsg:  "failed to get pull request",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			serverTool := PullRequestRead(translations.NullTranslationHelper)

			var restClient *github.Client
			if tc.lockdownEnabled {
				restClient = mockRESTPermissionServer(t, tc.restPermission, nil)
			}

			deps := BaseDeps{
				Client:          client,
				RepoAccessCache: stubRepoAccessCache(restClient, 5*time.Minute),
				Flags:           stubFeatureFlags(map[string]bool{"lockdown-mode": tc.lockdownEnabled}),
			}
			handler := serverTool.Handler(deps)
			request := createMCPRequest(tc.requestArgs)

			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			textContent := getTextResult(t, result)
			assert.NotContains(t, textContent.Text, `"committer"`)
			assert.NotContains(t, textContent.Text, `"profile_url"`)

			var returnedCommits []MinimalPullRequestCommit
			err = json.Unmarshal([]byte(textContent.Text), &returnedCommits)
			require.NoError(t, err)
			assert.Len(t, returnedCommits, len(tc.expectedCommits))
			for i, commit := range returnedCommits {
				assert.Equal(t, tc.expectedCommits[i].GetSHA(), commit.SHA)
				assert.Equal(t, tc.expectedCommits[i].GetHTMLURL(), commit.HTMLURL)
				assert.Equal(t, tc.expectedCommits[i].GetCommit().GetMessage(), commit.Message)
			}

			assert.Equal(t, authorDate.Format(time.RFC3339), returnedCommits[0].Author.Date)
		})
	}
}

func Test_ConvertToMinimalPullRequestCommitsSkipsNilCommit(t *testing.T) {
	commits := convertToMinimalPullRequestCommits([]*github.RepositoryCommit{nil})

	require.Empty(t, commits)
}

func Test_GetPullRequestStatus(t *testing.T) {
	// Verify tool definition once
	serverTool := PullRequestRead(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "pull_request_read", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "method")
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.ElementsMatch(t, schema.Required, []string{"method", "owner", "repo", "pullNumber"})

	// Setup mock PR for successful PR fetch
	mockPR := &github.PullRequest{
		Number:  new(42),
		Title:   new("Test PR"),
		HTMLURL: new("https://github.com/owner/repo/pull/42"),
		Head: &github.PullRequestBranch{
			SHA: new("abcd1234"),
			Ref: new("feature-branch"),
		},
	}

	statusCreatedAt := &github.Timestamp{Time: time.Date(2026, time.August, 11, 9, 30, 0, 0, time.UTC)}
	statusUpdatedAt := &github.Timestamp{Time: time.Date(2026, time.August, 11, 9, 35, 0, 0, time.UTC)}
	mockStatus := &github.CombinedStatus{
		Name:       new("abcd1234"),
		State:      new("success"),
		SHA:        new("abcd1234"),
		TotalCount: new(2),
		CommitURL:  new("https://api.github.com/repos/owner/repo/commits/abcd1234"),
		RepositoryURL: new(
			"https://api.github.com/repos/owner/repo",
		),
		Statuses: []*github.RepoStatus{
			{
				ID:          new(int64(101)),
				NodeID:      new("SC_kwDOStatus101"),
				URL:         new("https://api.github.com/repos/owner/repo/statuses/abcd1234"),
				State:       new("success"),
				Context:     new("continuous-integration/travis-ci"),
				Description: new("Build succeeded"),
				TargetURL:   new("https://travis-ci.org/owner/repo/builds/123"),
				AvatarURL:   new("https://avatars.githubusercontent.com/in/123"),
				Creator: &github.User{
					Login: new("ci-bot"),
				},
				CreatedAt: statusCreatedAt,
				UpdatedAt: statusUpdatedAt,
			},
			{
				State:       new("success"),
				Context:     new("codecov/patch"),
				Description: new("Coverage increased"),
				TargetURL:   new("https://codecov.io/gh/owner/repo/pull/42"),
			},
		},
	}
	emptyStatus := &github.CombinedStatus{
		State:      new("pending"),
		SHA:        new("abcd1234"),
		TotalCount: new(0),
		Statuses:   []*github.RepoStatus{nil},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedStatus *MinimalCombinedStatus
		expectedErrMsg string
	}{
		{
			name: "successful status fetch with multiple statuses",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber:  mockResponse(t, http.StatusOK, mockPR),
				GetReposCommitsStatusByOwnerByRepoByRef: mockResponse(t, http.StatusOK, mockStatus),
			}),
			requestArgs: map[string]any{
				"method":     "get_status",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectedStatus: &MinimalCombinedStatus{
				State:      "success",
				SHA:        "abcd1234",
				TotalCount: 2,
				Statuses: []MinimalRepoStatus{
					{
						State:       "success",
						Context:     "continuous-integration/travis-ci",
						Description: "Build succeeded",
						TargetURL:   "https://travis-ci.org/owner/repo/builds/123",
						CreatedAt:   "2026-08-11T09:30:00Z",
						UpdatedAt:   "2026-08-11T09:35:00Z",
					},
					{
						State:       "success",
						Context:     "codecov/patch",
						Description: "Coverage increased",
						TargetURL:   "https://codecov.io/gh/owner/repo/pull/42",
					},
				},
			},
		},
		{
			name: "successful status fetch with no statuses",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber:  mockResponse(t, http.StatusOK, mockPR),
				GetReposCommitsStatusByOwnerByRepoByRef: mockResponse(t, http.StatusOK, emptyStatus),
			}),
			requestArgs: map[string]any{
				"method":     "get_status",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectedStatus: &MinimalCombinedStatus{
				State:      "pending",
				SHA:        "abcd1234",
				TotalCount: 0,
				Statuses:   []MinimalRepoStatus{},
			},
		},
		{
			name: "PR fetch fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message": "Not Found"}`))
				}),
			}),
			requestArgs: map[string]any{
				"method":     "get_status",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(999),
			},
			expectError:    true,
			expectedErrMsg: "failed to get pull request",
		},
		{
			name: "status fetch fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, mockPR),
				GetReposCommitsStatusesByOwnerByRepoByRef: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message": "Not Found"}`))
				}),
			}),
			requestArgs: map[string]any{
				"method":     "get_status",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectError:    true,
			expectedErrMsg: "failed to get combined status",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			serverTool := PullRequestRead(translations.NullTranslationHelper)
			deps := BaseDeps{
				Client:          client,
				RepoAccessCache: stubRepoAccessCache(nil, 5*time.Minute),
				Flags:           stubFeatureFlags(map[string]bool{"lockdown-mode": false}),
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			textContent := getTextResult(t, result)

			var returnedStatus MinimalCombinedStatus
			err = json.Unmarshal([]byte(textContent.Text), &returnedStatus)
			require.NoError(t, err)
			assert.Equal(t, *tc.expectedStatus, returnedStatus)

			expectedJSON, err := json.Marshal(tc.expectedStatus)
			require.NoError(t, err)
			assert.JSONEq(t, string(expectedJSON), textContent.Text)

			var payload map[string]any
			require.NoError(t, json.Unmarshal([]byte(textContent.Text), &payload))
			assert.NotContains(t, payload, "name")
			assert.NotContains(t, payload, "commit_url")
			assert.NotContains(t, payload, "repository_url")

			statuses, ok := payload["statuses"].([]any)
			require.True(t, ok)
			for _, status := range statuses {
				statusPayload, ok := status.(map[string]any)
				require.True(t, ok)
				assert.NotContains(t, statusPayload, "id")
				assert.NotContains(t, statusPayload, "node_id")
				assert.NotContains(t, statusPayload, "url")
				assert.NotContains(t, statusPayload, "avatar_url")
				assert.NotContains(t, statusPayload, "creator")
			}
		})
	}
}

func Test_GetPullRequestCheckRuns(t *testing.T) {
	// Verify tool definition once
	serverTool := PullRequestRead(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "pull_request_read", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "method")
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.ElementsMatch(t, schema.Required, []string{"method", "owner", "repo", "pullNumber"})

	// Setup mock PR for successful PR fetch
	mockPR := &github.PullRequest{
		Number:  new(42),
		Title:   new("Test PR"),
		HTMLURL: new("https://github.com/owner/repo/pull/42"),
		Head: &github.PullRequestBranch{
			SHA: new("abcd1234"),
			Ref: new("feature-branch"),
		},
	}

	// Setup mock check runs for success case
	mockCheckRuns := &github.ListCheckRunsResults{
		Total: new(2),
		CheckRuns: []*github.CheckRun{
			{
				ID:         new(int64(1)),
				Name:       new("build"),
				Status:     new("completed"),
				Conclusion: new("success"),
				HTMLURL:    new("https://github.com/owner/repo/runs/1"),
			},
			{
				ID:         new(int64(2)),
				Name:       new("test"),
				Status:     new("completed"),
				Conclusion: new("success"),
				HTMLURL:    new("https://github.com/owner/repo/runs/2"),
			},
		},
	}

	tests := []struct {
		name              string
		mockedClient      *http.Client
		requestArgs       map[string]any
		expectError       bool
		expectedCheckRuns *github.ListCheckRunsResults
		expectedErrMsg    string
	}{
		{
			name: "successful check runs fetch",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber:     mockResponse(t, http.StatusOK, mockPR),
				GetReposCommitsCheckRunsByOwnerByRepoByRef: mockResponse(t, http.StatusOK, mockCheckRuns),
			}),
			requestArgs: map[string]any{
				"method":     "get_check_runs",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectError:       false,
			expectedCheckRuns: mockCheckRuns,
		},
		{
			name: "PR fetch fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message": "Not Found"}`))
				}),
			}),
			requestArgs: map[string]any{
				"method":     "get_check_runs",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(999),
			},
			expectError:    true,
			expectedErrMsg: "failed to get pull request",
		},
		{
			name: "check runs fetch fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, mockPR),
				GetReposCommitsCheckRunsByOwnerByRepoByRef: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message": "Not Found"}`))
				}),
			}),
			requestArgs: map[string]any{
				"method":     "get_check_runs",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectError:    true,
			expectedErrMsg: "failed to get check runs",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			serverTool := PullRequestRead(translations.NullTranslationHelper)
			deps := BaseDeps{
				Client:          client,
				RepoAccessCache: stubRepoAccessCache(nil, 5*time.Minute),
				Flags:           stubFeatureFlags(map[string]bool{"lockdown-mode": false}),
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Unmarshal and verify the result (using minimal type)
			var returnedCheckRuns MinimalCheckRunsResult
			err = json.Unmarshal([]byte(textContent.Text), &returnedCheckRuns)
			require.NoError(t, err)
			assert.Equal(t, *tc.expectedCheckRuns.Total, returnedCheckRuns.TotalCount)
			assert.Len(t, returnedCheckRuns.CheckRuns, len(tc.expectedCheckRuns.CheckRuns))
			for i, checkRun := range returnedCheckRuns.CheckRuns {
				assert.Equal(t, *tc.expectedCheckRuns.CheckRuns[i].Name, checkRun.Name)
				assert.Equal(t, *tc.expectedCheckRuns.CheckRuns[i].Status, checkRun.Status)
				assert.Equal(t, *tc.expectedCheckRuns.CheckRuns[i].Conclusion, checkRun.Conclusion)
			}
		})
	}
}

func Test_UpdatePullRequestBranch(t *testing.T) {
	// Verify tool definition once
	serverTool := UpdatePullRequestBranch(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "update_pull_request_branch", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.Contains(t, schema.Properties, "expectedHeadSha")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "pullNumber"})

	// Setup mock update result for success case
	mockUpdateResult := &github.PullRequestBranchUpdateResponse{
		Message: new("Branch was updated successfully"),
		URL:     new("https://api.github.com/repos/owner/repo/pulls/42"),
	}

	tests := []struct {
		name                 string
		mockedClient         *http.Client
		requestArgs          map[string]any
		expectError          bool
		expectedUpdateResult *github.PullRequestBranchUpdateResponse
		expectedErrMsg       string
	}{
		{
			name: "successful branch update",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PutReposPullsUpdateBranchByOwnerByRepoByPullNumber: expectRequestBody(t, map[string]any{
					"expected_head_sha": "abcd1234",
				}).andThen(
					mockResponse(t, http.StatusAccepted, mockUpdateResult),
				),
			}),
			requestArgs: map[string]any{
				"owner":           "owner",
				"repo":            "repo",
				"pullNumber":      float64(42),
				"expectedHeadSha": "abcd1234",
			},
			expectError:          false,
			expectedUpdateResult: mockUpdateResult,
		},
		{
			name: "branch update without expected SHA",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PutReposPullsUpdateBranchByOwnerByRepoByPullNumber: expectRequestBody(t, map[string]any{}).andThen(
					mockResponse(t, http.StatusAccepted, mockUpdateResult),
				),
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectError:          false,
			expectedUpdateResult: mockUpdateResult,
		},
		{
			name: "branch update fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PutReposPullsUpdateBranchByOwnerByRepoByPullNumber: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusConflict)
					_, _ = w.Write([]byte(`{"message": "Merge conflict"}`))
				}),
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectError:    true,
			expectedErrMsg: "failed to update pull request branch",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			serverTool := UpdatePullRequestBranch(translations.NullTranslationHelper)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			assert.Contains(t, textContent.Text, "is in progress")
		})
	}
}

func Test_GetPullRequestComments(t *testing.T) {
	// Verify tool definition once
	serverTool := PullRequestRead(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "pull_request_read", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "method")
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	// `after` is required for cursor-based pagination on get_review_comments
	// to be reachable from MCP clients; without it in the schema, callers
	// cannot advance past the first page (issue #2122).
	assert.Contains(t, schema.Properties, "after")
	assert.Equal(t, "string", schema.Properties["after"].Type)
	assert.ElementsMatch(t, schema.Required, []string{"method", "owner", "repo", "pullNumber"})

	tests := []struct {
		name            string
		gqlHTTPClient   *http.Client
		requestArgs     map[string]any
		expectError     bool
		expectedErrMsg  string
		lockdownEnabled bool
		validateResult  func(t *testing.T, textContent string)
	}{
		{
			name: "successful review threads fetch",
			gqlHTTPClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					reviewThreadsQuery{},
					map[string]any{
						"owner":             githubv4.String("owner"),
						"repo":              githubv4.String("repo"),
						"prNum":             githubv4.Int(42),
						"first":             githubv4.Int(30),
						"commentsPerThread": githubv4.Int(100),
						"after":             (*githubv4.String)(nil),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"pullRequest": map[string]any{
								"reviewThreads": map[string]any{
									"nodes": []map[string]any{
										{
											"id":          "RT_kwDOA0xdyM4AX1Yz",
											"isResolved":  false,
											"isOutdated":  false,
											"isCollapsed": false,
											"comments": map[string]any{
												"totalCount": 3,
												"nodes": []map[string]any{
													{
														"id":                "PRRC_kwDOA0xdyM4AX1Y0",
														"body":              "This looks good",
														"path":              "file1.go",
														"line":              86,
														"originalLine":      84,
														"startLine":         73,
														"originalStartLine": 73,
														"author": map[string]any{
															"login": "reviewer1",
														},
														"createdAt": "2024-01-01T12:00:00Z",
														"updatedAt": "2024-01-01T12:00:00Z",
														"url":       "https://github.com/owner/repo/pull/42#discussion_r101",
													},
													{
														"id":           "PRRC_kwDOA0xdyM4AX1Y1",
														"body":         "Please fix this",
														"path":         "file1.go",
														"line":         159,
														"originalLine": 157,
														"author": map[string]any{
															"login": "reviewer2",
														},
														"createdAt": "2024-01-01T13:00:00Z",
														"updatedAt": "2024-01-01T13:00:00Z",
														"url":       "https://github.com/owner/repo/pull/42#discussion_r102",
													},
													{
														"id":                "PRRC_kwDOA0xdyM4AX1Y2",
														"body":              "Comment with current coordinates unavailable",
														"path":              "file1.go",
														"line":              nil,
														"originalLine":      178,
														"startLine":         nil,
														"originalStartLine": 176,
														"author": map[string]any{
															"login": "reviewer3",
														},
														"createdAt": "2024-01-01T14:00:00Z",
														"updatedAt": "2024-01-01T14:00:00Z",
														"url":       "https://github.com/owner/repo/pull/42#discussion_r103",
													},
												},
											},
										},
									},
									"pageInfo": map[string]any{
										"hasNextPage":     false,
										"hasPreviousPage": false,
										"startCursor":     "cursor1",
										"endCursor":       "cursor2",
									},
									"totalCount": 1,
								},
							},
						},
					}),
				),
			),
			requestArgs: map[string]any{
				"method":     "get_review_comments",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectError: false,
			validateResult: func(t *testing.T, textContent string) {
				var result MinimalReviewThreadsResponse
				err := json.Unmarshal([]byte(textContent), &result)
				require.NoError(t, err)

				// Validate review threads
				assert.Len(t, result.ReviewThreads, 1)

				thread := result.ReviewThreads[0]
				assert.Equal(t, false, thread.IsResolved)
				assert.Equal(t, false, thread.IsOutdated)
				assert.Equal(t, false, thread.IsCollapsed)

				// Validate comments within thread
				assert.Len(t, thread.Comments, 3)

				// Validate first comment
				comment1 := thread.Comments[0]
				assert.Equal(t, "This looks good", comment1.Body)
				assert.Equal(t, "file1.go", comment1.Path)
				assert.Equal(t, "reviewer1", comment1.Author)
				require.NotNil(t, comment1.Line)
				assert.Equal(t, 86, *comment1.Line)
				require.NotNil(t, comment1.OriginalLine)
				assert.Equal(t, 84, *comment1.OriginalLine)
				require.NotNil(t, comment1.StartLine)
				assert.Equal(t, 73, *comment1.StartLine)
				require.NotNil(t, comment1.OriginalStartLine)
				assert.Equal(t, 73, *comment1.OriginalStartLine)

				comment2 := thread.Comments[1]
				require.NotNil(t, comment2.Line)
				assert.Equal(t, 159, *comment2.Line)
				require.NotNil(t, comment2.OriginalLine)
				assert.Equal(t, 157, *comment2.OriginalLine)
				assert.Nil(t, comment2.StartLine)
				assert.Nil(t, comment2.OriginalStartLine)

				var raw struct {
					ReviewThreads []struct {
						Comments []map[string]any `json:"comments"`
					} `json:"review_threads"`
				}
				require.NoError(t, json.Unmarshal([]byte(textContent), &raw))
				require.Len(t, raw.ReviewThreads, 1)
				require.Len(t, raw.ReviewThreads[0].Comments, 3)
				assert.Equal(t, float64(86), raw.ReviewThreads[0].Comments[0]["line"])
				assert.Equal(t, float64(84), raw.ReviewThreads[0].Comments[0]["original_line"])
				assert.Equal(t, float64(73), raw.ReviewThreads[0].Comments[0]["start_line"])
				assert.Equal(t, float64(73), raw.ReviewThreads[0].Comments[0]["original_start_line"])
				assert.NotContains(t, raw.ReviewThreads[0].Comments[1], "start_line")
				assert.NotContains(t, raw.ReviewThreads[0].Comments[1], "original_start_line")
				assert.NotContains(t, raw.ReviewThreads[0].Comments[2], "line")
				assert.NotContains(t, raw.ReviewThreads[0].Comments[2], "start_line")
				assert.Equal(t, float64(178), raw.ReviewThreads[0].Comments[2]["original_line"])
				assert.Equal(t, float64(176), raw.ReviewThreads[0].Comments[2]["original_start_line"])

				comment3 := thread.Comments[2]
				assert.Nil(t, comment3.Line)
				require.NotNil(t, comment3.OriginalLine)
				assert.Equal(t, 178, *comment3.OriginalLine)
				assert.Nil(t, comment3.StartLine)
				require.NotNil(t, comment3.OriginalStartLine)
				assert.Equal(t, 176, *comment3.OriginalStartLine)

				// Validate pagination info
				assert.Equal(t, false, result.PageInfo.HasNextPage)
				assert.Equal(t, false, result.PageInfo.HasPreviousPage)
				assert.Equal(t, "cursor1", result.PageInfo.StartCursor)
				assert.Equal(t, "cursor2", result.PageInfo.EndCursor)

				// Validate total count
				assert.Equal(t, 1, result.TotalCount)
			},
		},
		{
			name: "after cursor is forwarded to GraphQL query",
			gqlHTTPClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					reviewThreadsQuery{},
					map[string]any{
						"owner":             githubv4.String("owner"),
						"repo":              githubv4.String("repo"),
						"prNum":             githubv4.Int(42),
						"first":             githubv4.Int(30),
						"commentsPerThread": githubv4.Int(100),
						"after":             githubv4.String("cursor-page-2"),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"pullRequest": map[string]any{
								"reviewThreads": map[string]any{
									"nodes": []map[string]any{},
									"pageInfo": map[string]any{
										"hasNextPage":     false,
										"hasPreviousPage": true,
										"startCursor":     "cursor3",
										"endCursor":       "cursor4",
									},
									"totalCount": 5,
								},
							},
						},
					}),
				),
			),
			requestArgs: map[string]any{
				"method":     "get_review_comments",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"after":      "cursor-page-2",
			},
			expectError: false,
			validateResult: func(t *testing.T, textContent string) {
				var result MinimalReviewThreadsResponse
				err := json.Unmarshal([]byte(textContent), &result)
				require.NoError(t, err)
				assert.Len(t, result.ReviewThreads, 0)
				assert.Equal(t, true, result.PageInfo.HasPreviousPage)
				assert.Equal(t, "cursor4", result.PageInfo.EndCursor)
			},
		},
		{
			name: "review threads fetch fails",
			gqlHTTPClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					reviewThreadsQuery{},
					map[string]any{
						"owner":             githubv4.String("owner"),
						"repo":              githubv4.String("repo"),
						"prNum":             githubv4.Int(999),
						"first":             githubv4.Int(30),
						"commentsPerThread": githubv4.Int(100),
						"after":             (*githubv4.String)(nil),
					},
					githubv4mock.ErrorResponse("Could not resolve to a PullRequest with the number of 999."),
				),
			),
			requestArgs: map[string]any{
				"method":     "get_review_comments",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(999),
			},
			expectError:    true,
			expectedErrMsg: "failed to get pull request review threads",
		},
		{
			name: "lockdown enabled filters review comments without push access",
			gqlHTTPClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					reviewThreadsQuery{},
					map[string]any{
						"owner":             githubv4.String("owner"),
						"repo":              githubv4.String("repo"),
						"prNum":             githubv4.Int(42),
						"first":             githubv4.Int(30),
						"commentsPerThread": githubv4.Int(100),
						"after":             (*githubv4.String)(nil),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"pullRequest": map[string]any{
								"reviewThreads": map[string]any{
									"nodes": []map[string]any{
										{
											"id":          "RT_kwDOA0xdyM4AX1Yz",
											"isResolved":  false,
											"isOutdated":  false,
											"isCollapsed": false,
											"comments": map[string]any{
												"totalCount": 2,
												"nodes": []map[string]any{
													{
														"id":   "PRRC_kwDOA0xdyM4AX1Y0",
														"body": "Maintainer review comment",
														"path": "file1.go",
														"line": 5,
														"author": map[string]any{
															"login": "maintainer",
														},
														"createdAt": "2024-01-01T12:00:00Z",
														"updatedAt": "2024-01-01T12:00:00Z",
														"url":       "https://github.com/owner/repo/pull/42#discussion_r2010",
													},
													{
														"id":   "PRRC_kwDOA0xdyM4AX1Y1",
														"body": "External review comment",
														"path": "file1.go",
														"line": 10,
														"author": map[string]any{
															"login": "testuser",
														},
														"createdAt": "2024-01-01T13:00:00Z",
														"updatedAt": "2024-01-01T13:00:00Z",
														"url":       "https://github.com/owner/repo/pull/42#discussion_r2011",
													},
												},
											},
										},
									},
									"pageInfo": map[string]any{
										"hasNextPage":     false,
										"hasPreviousPage": false,
										"startCursor":     "cursor1",
										"endCursor":       "cursor2",
									},
									"totalCount": 1,
								},
							},
						},
					}),
				),
			),
			requestArgs: map[string]any{
				"method":     "get_review_comments",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectError:     false,
			lockdownEnabled: true,
			validateResult: func(t *testing.T, textContent string) {
				var result MinimalReviewThreadsResponse
				err := json.Unmarshal([]byte(textContent), &result)
				require.NoError(t, err)

				// Validate that only maintainer comment is returned
				assert.Len(t, result.ReviewThreads, 1)

				thread := result.ReviewThreads[0]

				// Should only have 1 comment (maintainer) after filtering
				assert.Equal(t, 1, thread.TotalCount)
				assert.Len(t, thread.Comments, 1)

				comment := thread.Comments[0]
				assert.Equal(t, "maintainer", comment.Author)
				assert.Equal(t, "Maintainer review comment", comment.Body)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup GraphQL client with mock
			var gqlClient *githubv4.Client
			if tc.gqlHTTPClient != nil {
				gqlClient = githubv4.NewClient(tc.gqlHTTPClient)
			} else {
				gqlClient = githubv4.NewClient(nil)
			}

			// Setup cache for lockdown mode
			var restClient *github.Client
			if tc.lockdownEnabled {
				restClient = mockRESTPermissionServer(t, "read", map[string]string{
					"maintainer":    "write",
					"external-user": "read",
					"testuser":      "read",
				})
			}
			cache := stubRepoAccessCache(restClient, 5*time.Minute)

			flags := stubFeatureFlags(map[string]bool{"lockdown-mode": tc.lockdownEnabled})
			serverTool := PullRequestRead(translations.NullTranslationHelper)
			deps := BaseDeps{
				Client:          mustNewGHClient(t, nil),
				GQLClient:       gqlClient,
				RepoAccessCache: cache,
				Flags:           flags,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Use custom validation if provided
			if tc.validateResult != nil {
				tc.validateResult(t, textContent.Text)
			}
		})
	}
}

func Test_GetPullRequestReviews(t *testing.T) {
	// Verify tool definition once
	serverTool := PullRequestRead(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "pull_request_read", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "method")
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.ElementsMatch(t, schema.Required, []string{"method", "owner", "repo", "pullNumber"})

	// Setup mock PR reviews for success case
	mockReviews := []*github.PullRequestReview{
		{
			ID:      new(int64(201)),
			State:   new("APPROVED"),
			Body:    new("LGTM"),
			HTMLURL: new("https://github.com/owner/repo/pull/42#pullrequestreview-201"),
			User: &github.User{
				Login: new("approver"),
			},
			CommitID:    new("abcdef123456"),
			SubmittedAt: &github.Timestamp{Time: time.Now().Add(-24 * time.Hour)},
		},
		{
			ID:      new(int64(202)),
			State:   new("CHANGES_REQUESTED"),
			Body:    new("Please address the following issues"),
			HTMLURL: new("https://github.com/owner/repo/pull/42#pullrequestreview-202"),
			User: &github.User{
				Login: new("reviewer"),
			},
			CommitID:    new("abcdef123456"),
			SubmittedAt: &github.Timestamp{Time: time.Now().Add(-12 * time.Hour)},
		},
	}

	tests := []struct {
		name            string
		mockedClient    *http.Client
		gqlHTTPClient   *http.Client
		requestArgs     map[string]any
		expectError     bool
		expectedReviews []*github.PullRequestReview
		expectedErrMsg  string
		lockdownEnabled bool
	}{
		{
			name: "successful reviews fetch",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsReviewsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, mockReviews),
			}),
			requestArgs: map[string]any{
				"method":     "get_reviews",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectError:     false,
			expectedReviews: mockReviews,
		},
		{
			name: "successful reviews fetch with pagination",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsReviewsByOwnerByRepoByPullNumber: expectQueryParams(t, map[string]string{
					"page":     "2",
					"per_page": "10",
				}).andThen(
					mockResponse(t, http.StatusOK, mockReviews),
				),
			}),
			requestArgs: map[string]any{
				"method":     "get_reviews",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"page":       float64(2),
				"perPage":    float64(10),
			},
			expectError:     false,
			expectedReviews: mockReviews,
		},
		{
			name: "reviews fetch fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsReviewsByOwnerByRepoByPullNumber: expectQueryParams(t, map[string]string{
					"page":     "1",
					"per_page": "30",
				}).andThen(
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Not Found"}`))
					}),
				),
			}),
			requestArgs: map[string]any{
				"method":     "get_reviews",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(999),
			},
			expectError:    true,
			expectedErrMsg: "failed to get pull request reviews",
		},
		{
			name: "lockdown enabled filters reviews without push access",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsReviewsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, []*github.PullRequestReview{
					{
						ID:    new(int64(2030)),
						State: new("APPROVED"),
						Body:  new("Maintainer review"),
						User:  &github.User{Login: new("maintainer")},
					},
					{
						ID:    new(int64(2031)),
						State: new("COMMENTED"),
						Body:  new("External reviewer"),
						User:  &github.User{Login: new("testuser")},
					},
				}),
			}),
			requestArgs: map[string]any{
				"method":     "get_reviews",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectError: false,
			expectedReviews: []*github.PullRequestReview{
				{
					ID:    new(int64(2030)),
					State: new("APPROVED"),
					Body:  new("Maintainer review"),
					User:  &github.User{Login: new("maintainer")},
				},
			},
			lockdownEnabled: true,
		},
		{
			name: "lockdown enabled filters reviews with empty author login",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsReviewsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, []*github.PullRequestReview{
					{
						ID:    new(int64(2040)),
						State: new("APPROVED"),
						Body:  new("Ghost review"),
						User:  &github.User{Login: new("")},
					},
					{
						ID:    new(int64(2041)),
						State: new("COMMENTED"),
						Body:  new("Another ghost review"),
					},
				}),
			}),
			requestArgs: map[string]any{
				"method":     "get_reviews",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			expectError:     false,
			expectedReviews: []*github.PullRequestReview{},
			lockdownEnabled: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			var restClient *github.Client
			if tc.lockdownEnabled {
				restClient = mockRESTPermissionServer(t, "read", map[string]string{
					"maintainer": "write",
					"testuser":   "read",
				})
			}
			cache := stubRepoAccessCache(restClient, 5*time.Minute)
			flags := stubFeatureFlags(map[string]bool{"lockdown-mode": tc.lockdownEnabled})
			serverTool := PullRequestRead(translations.NullTranslationHelper)
			deps := BaseDeps{
				Client:          client,
				RepoAccessCache: cache,
				Flags:           flags,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Unmarshal and verify the result
			var returnedReviews []MinimalPullRequestReview
			err = json.Unmarshal([]byte(textContent.Text), &returnedReviews)
			require.NoError(t, err)
			assert.Len(t, returnedReviews, len(tc.expectedReviews))
			for i, review := range returnedReviews {
				assert.Equal(t, tc.expectedReviews[i].GetID(), review.ID)
				assert.Equal(t, tc.expectedReviews[i].GetState(), review.State)
				assert.Equal(t, tc.expectedReviews[i].GetBody(), review.Body)
				require.NotNil(t, tc.expectedReviews[i].User)
				require.NotNil(t, review.User)
				assert.Equal(t, tc.expectedReviews[i].GetUser().GetLogin(), review.User.Login)
				assert.Equal(t, tc.expectedReviews[i].GetHTMLURL(), review.HTMLURL)
			}
		})
	}
}

func Test_CreatePullRequest(t *testing.T) {
	// Verify tool definition once
	serverTool := CreatePullRequest(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "create_pull_request", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "title")
	assert.Contains(t, schema.Properties, "body")
	assert.Contains(t, schema.Properties, "head")
	assert.Contains(t, schema.Properties, "base")
	assert.Contains(t, schema.Properties, "draft")
	assert.Contains(t, schema.Properties, "maintainer_can_modify")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "title", "head", "base"})

	// Setup mock PR for success case
	mockPR := &github.PullRequest{
		Number:  new(42),
		Title:   new("Test PR"),
		State:   new("open"),
		HTMLURL: new("https://github.com/owner/repo/pull/42"),
		Head: &github.PullRequestBranch{
			SHA: new("abcd1234"),
			Ref: new("feature-branch"),
		},
		Base: &github.PullRequestBranch{
			SHA: new("efgh5678"),
			Ref: new("main"),
		},
		Body:                new("This is a test PR"),
		Draft:               new(false),
		MaintainerCanModify: new(true),
		User: &github.User{
			Login: new("testuser"),
		},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedPR     *github.PullRequest
		expectedErrMsg string
	}{
		{
			name: "successful PR creation",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsByOwnerByRepo: expectRequestBody(t, map[string]any{
					"title":                 "Test PR",
					"body":                  "This is a test PR",
					"head":                  "feature-branch",
					"base":                  "main",
					"draft":                 false,
					"maintainer_can_modify": true,
				}).andThen(
					mockResponse(t, http.StatusCreated, mockPR),
				),
			}),
			requestArgs: map[string]any{
				"owner":                 "owner",
				"repo":                  "repo",
				"title":                 "Test PR",
				"body":                  "This is a test PR",
				"head":                  "feature-branch",
				"base":                  "main",
				"draft":                 false,
				"maintainer_can_modify": true,
			},
			expectError: false,
			expectedPR:  mockPR,
		},
		{
			name:         "missing required parameter",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				// missing title, head, base
			},
			expectError:    true,
			expectedErrMsg: "missing required parameter: title",
		},
		{
			name: "PR creation fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsByOwnerByRepo: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = w.Write([]byte(`{"message":"Validation failed","errors":[{"resource":"PullRequest","code":"invalid"}]}`))
				}),
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"title": "Test PR",
				"head":  "feature-branch",
				"base":  "main",
			},
			expectError:    true,
			expectedErrMsg: "failed to create pull request",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			serverTool := CreatePullRequest(translations.NullTranslationHelper)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				if err != nil {
					assert.Contains(t, err.Error(), tc.expectedErrMsg)
					return
				}

				// If no error returned but in the result
				textContent := getTextResult(t, result)
				assert.Contains(t, textContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Unmarshal and verify the minimal result
			var returnedPR MinimalResponse
			err = json.Unmarshal([]byte(textContent.Text), &returnedPR)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedPR.GetHTMLURL(), returnedPR.URL)
		})
	}
}

// Test_CreatePullRequest_MCPAppsFeature_UIGate verifies the MCP Apps feature UI gate
// behavior: UI clients get a form message, non-UI clients execute directly.
func Test_CreatePullRequest_MCPAppsFeature_UIGate(t *testing.T) {
	t.Parallel()

	mockPR := &github.PullRequest{
		Number:  new(42),
		Title:   new("Test PR"),
		HTMLURL: new("https://github.com/owner/repo/pull/42"),
		Head:    &github.PullRequestBranch{SHA: new("abc"), Ref: new("feature")},
		Base:    &github.PullRequestBranch{SHA: new("def"), Ref: new("main")},
		User:    &github.User{Login: new("testuser")},
	}

	serverTool := CreatePullRequest(translations.NullTranslationHelper)

	client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		PostReposPullsByOwnerByRepo: mockResponse(t, http.StatusCreated, mockPR),
	}))

	deps := BaseDeps{
		Client:         client,
		GQLClient:      githubv4.NewClient(nil),
		featureChecker: featureCheckerFor(),
	}
	handler := serverTool.Handler(deps)

	t.Run("UI client without _ui_submitted returns form message", func(t *testing.T) {
		request := createMCPRequestWithSession(t, ClientNameVSCodeInsiders, true, map[string]any{
			"owner": "owner",
			"repo":  "repo",
			"title": "Test PR",
			"head":  "feature",
			"base":  "main",
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)

		textContent := getTextResult(t, result)
		assert.Contains(t, textContent.Text, "interactive form has been shown to the user for creating a new pull request")
		assert.True(t, result.IsError, "form-routing stub should be marked IsError so agents don't claim success")
	})

	t.Run("UI client with _ui_submitted executes directly", func(t *testing.T) {
		request := createMCPRequestWithSession(t, ClientNameVSCodeInsiders, true, map[string]any{
			"owner":         "owner",
			"repo":          "repo",
			"title":         "Test PR",
			"head":          "feature",
			"base":          "main",
			"_ui_submitted": true,
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)

		textContent := getTextResult(t, result)
		assert.Contains(t, textContent.Text, "https://github.com/owner/repo/pull/42",
			"tool should return the created PR URL")
	})

	t.Run("non-UI client executes directly without _ui_submitted", func(t *testing.T) {
		request := createMCPRequest(map[string]any{
			"owner": "owner",
			"repo":  "repo",
			"title": "Test PR",
			"head":  "feature",
			"base":  "main",
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)

		textContent := getTextResult(t, result)
		assert.Contains(t, textContent.Text, "https://github.com/owner/repo/pull/42",
			"non-UI client should execute directly")
	})

	t.Run("UI client with non-form param skips form and executes directly", func(t *testing.T) {
		// A parameter the form does not collect must bypass the form rather than
		// be silently dropped.
		request := createMCPRequestWithSession(t, ClientNameVSCodeInsiders, true, map[string]any{
			"owner":         "owner",
			"repo":          "repo",
			"title":         "Test PR",
			"head":          "feature",
			"base":          "main",
			"unknown_param": "value",
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)

		textContent := getTextResult(t, result)
		assert.NotContains(t, textContent.Text, "interactive form has been shown",
			"non-form param should skip UI form")
		assert.Contains(t, textContent.Text, "https://github.com/owner/repo/pull/42",
			"non-form param call should execute directly and return PR URL")
	})
}

// Test_UpdatePullRequest_MCPAppsFeature_UIGate verifies the form-routing
// behavior for update_pull_request: UI clients without _ui_submitted get a
// pending-form stub (marked IsError so agents don't claim success), UI clients
// with _ui_submitted execute directly, non-UI clients execute directly, and
// UI clients carrying non-form params bypass the form.
func Test_UpdatePullRequest_MCPAppsFeature_UIGate(t *testing.T) {
	t.Parallel()

	mockPR := &github.PullRequest{
		Number:  new(42),
		Title:   new("Updated"),
		HTMLURL: new("https://github.com/owner/repo/pull/42"),
		Head:    &github.PullRequestBranch{SHA: new("abc"), Ref: new("feature")},
		Base:    &github.PullRequestBranch{SHA: new("def"), Ref: new("main")},
		User:    &github.User{Login: new("testuser")},
	}

	serverTool := UpdatePullRequest(translations.NullTranslationHelper)

	client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		PatchReposPullsByOwnerByRepoByPullNumber: mockResponse(t, http.StatusOK, mockPR),
		GetReposPullsByOwnerByRepoByPullNumber:   mockResponse(t, http.StatusOK, mockPR),
	}))

	deps := BaseDeps{
		Client:         client,
		GQLClient:      githubv4.NewClient(nil),
		featureChecker: featureCheckerFor(),
	}
	handler := serverTool.Handler(deps)

	t.Run("UI client without _ui_submitted returns form message", func(t *testing.T) {
		request := createMCPRequestWithSession(t, ClientNameVSCodeInsiders, true, map[string]any{
			"owner":      "owner",
			"repo":       "repo",
			"pullNumber": float64(42),
			"title":      "Updated",
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)

		textContent := getTextResult(t, result)
		assert.Contains(t, textContent.Text, "interactive form has been shown to the user for editing pull request #42")
		assert.True(t, result.IsError, "form-routing stub should be marked IsError so agents don't claim success")
	})

	t.Run("UI client with _ui_submitted executes directly", func(t *testing.T) {
		request := createMCPRequestWithSession(t, ClientNameVSCodeInsiders, true, map[string]any{
			"owner":         "owner",
			"repo":          "repo",
			"pullNumber":    float64(42),
			"title":         "Updated",
			"_ui_submitted": true,
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)

		textContent := getTextResult(t, result)
		assert.False(t, result.IsError, "submitted form should execute successfully: %s", textContent.Text)
		assert.Contains(t, textContent.Text, "https://github.com/owner/repo/pull/42",
			"submitted form should return the updated PR URL")
	})

	t.Run("non-UI client executes directly without _ui_submitted", func(t *testing.T) {
		request := createMCPRequest(map[string]any{
			"owner":      "owner",
			"repo":       "repo",
			"pullNumber": float64(42),
			"title":      "Updated",
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)

		textContent := getTextResult(t, result)
		assert.False(t, result.IsError, "non-UI client should execute directly: %s", textContent.Text)
		assert.Contains(t, textContent.Text, "https://github.com/owner/repo/pull/42",
			"non-UI client should return the updated PR URL")
	})

	t.Run("UI client with non-form param skips form and executes directly", func(t *testing.T) {
		request := createMCPRequestWithSession(t, ClientNameVSCodeInsiders, true, map[string]any{
			"owner":         "owner",
			"repo":          "repo",
			"pullNumber":    float64(42),
			"title":         "Updated",
			"unknown_param": "value",
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)

		textContent := getTextResult(t, result)
		assert.NotContains(t, textContent.Text, "interactive form has been shown",
			"non-form param should skip UI form")
	})
}

func Test_pullRequestWriteHasNonFormParams(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args map[string]any
		want bool
	}{
		{name: "no params", args: map[string]any{}, want: false},
		{name: "only form params", args: map[string]any{"owner": "o", "repo": "r", "title": "t", "body": "b", "head": "h", "base": "b", "draft": true, "maintainer_can_modify": false, "reviewers": []any{"octocat"}, "_ui_submitted": true}, want: false},
		{name: "unknown param present", args: map[string]any{"title": "t", "unknown_param": "value"}, want: true},
		{name: "nil value is ignored", args: map[string]any{"reviewers": nil}, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, hasNonFormParams(tc.args, pullRequestWriteFormParams))
		})
	}
}

// Test_createPullRequestSchemaClassification fails when a schema property is
// added without classifying it as either form-resendable
// (pullRequestWriteFormParams) or known-non-form (knownNonForm below).
// Today every property is form-resendable, so knownNonForm is empty.
func Test_createPullRequestSchemaClassification(t *testing.T) {
	t.Parallel()

	knownNonForm := map[string]struct{}{}

	tool := CreatePullRequest(translations.NullTranslationHelper)
	schema, ok := tool.Tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	for prop := range schema.Properties {
		_, isForm := pullRequestWriteFormParams[prop]
		_, isNonForm := knownNonForm[prop]

		assert.Falsef(t, isForm && isNonForm,
			"property %q is classified as both form-resendable and non-form — pick one", prop)
		assert.Truef(t, isForm || isNonForm,
			"property %q in create_pull_request schema is unclassified — add it to pullRequestWriteFormParams "+
				"(pkg/github/pullrequests.go) if the MCP App form can carry it on submit, otherwise add it to "+
				"the knownNonForm allowlist in this test", prop)
	}
}

func TestCreateAndSubmitPullRequestReview(t *testing.T) {
	t.Parallel()

	// Verify tool definition once
	serverTool := PullRequestReviewWrite(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "pull_request_review_write", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "method")
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.Contains(t, schema.Properties, "body")
	assert.Contains(t, schema.Properties, "event")
	assert.Contains(t, schema.Properties, "commitID")
	assert.ElementsMatch(t, schema.Required, []string{"method", "owner", "repo", "pullNumber"})

	tests := []struct {
		name               string
		mockedClient       *http.Client
		requestArgs        map[string]any
		expectToolError    bool
		expectedToolErrMsg string
	}{
		{
			name: "successful review creation",
			mockedClient: githubv4mock.NewMockedHTTPClient(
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
						"prNum": githubv4.Int(42),
					},
					githubv4mock.DataResponse(
						map[string]any{
							"repository": map[string]any{
								"pullRequest": map[string]any{
									"id": "PR_kwDODKw3uc6WYN1T",
								},
							},
						},
					),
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
						PullRequestID: githubv4.ID("PR_kwDODKw3uc6WYN1T"),
						Body:          githubv4.NewString("This is a test review"),
						Event:         githubv4mock.Ptr(githubv4.PullRequestReviewEventComment),
						CommitOID:     githubv4.NewGitObjectID("abcd1234"),
					},
					nil,
					githubv4mock.DataResponse(map[string]any{}),
				),
			),
			requestArgs: map[string]any{
				"method":     "create",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"body":       "This is a test review",
				"event":      "COMMENT",
				"commitID":   "abcd1234",
			},
			expectToolError: false,
		},
		{
			name: "successful review creation with string pullNumber",
			mockedClient: githubv4mock.NewMockedHTTPClient(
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
						"prNum": githubv4.Int(42),
					},
					githubv4mock.DataResponse(
						map[string]any{
							"repository": map[string]any{
								"pullRequest": map[string]any{
									"id": "PR_kwDODKw3uc6WYN1T",
								},
							},
						},
					),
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
						PullRequestID: githubv4.ID("PR_kwDODKw3uc6WYN1T"),
						Body:          githubv4.NewString("This is a test review"),
						Event:         githubv4mock.Ptr(githubv4.PullRequestReviewEventComment),
						CommitOID:     githubv4.NewGitObjectID("abcd1234"),
					},
					nil,
					githubv4mock.DataResponse(map[string]any{}),
				),
			),
			requestArgs: map[string]any{
				"method":     "create",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": "42", // Some MCP clients send numeric values as strings
				"body":       "This is a test review",
				"event":      "COMMENT",
				"commitID":   "abcd1234",
			},
			expectToolError: false,
		},
		{
			name: "failure to get pull request",
			mockedClient: githubv4mock.NewMockedHTTPClient(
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
						"prNum": githubv4.Int(42),
					},
					githubv4mock.ErrorResponse("expected test failure"),
				),
			),
			requestArgs: map[string]any{
				"method":     "create",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"body":       "This is a test review",
				"event":      "COMMENT",
				"commitID":   "abcd1234",
			},
			expectToolError:    true,
			expectedToolErrMsg: "expected test failure",
		},
		{
			name: "failure to submit review",
			mockedClient: githubv4mock.NewMockedHTTPClient(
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
						"prNum": githubv4.Int(42),
					},
					githubv4mock.DataResponse(
						map[string]any{
							"repository": map[string]any{
								"pullRequest": map[string]any{
									"id": "PR_kwDODKw3uc6WYN1T",
								},
							},
						},
					),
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
						PullRequestID: githubv4.ID("PR_kwDODKw3uc6WYN1T"),
						Body:          githubv4.NewString("This is a test review"),
						Event:         githubv4mock.Ptr(githubv4.PullRequestReviewEventComment),
						CommitOID:     githubv4.NewGitObjectID("abcd1234"),
					},
					nil,
					githubv4mock.ErrorResponse("expected test failure"),
				),
			),
			requestArgs: map[string]any{
				"method":     "create",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"body":       "This is a test review",
				"event":      "COMMENT",
				"commitID":   "abcd1234",
			},
			expectToolError:    true,
			expectedToolErrMsg: "expected test failure",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Setup client with mock
			client := githubv4.NewClient(tc.mockedClient)
			serverTool := PullRequestReviewWrite(translations.NullTranslationHelper)
			deps := BaseDeps{
				GQLClient: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			textContent := getTextResult(t, result)

			if tc.expectToolError {
				require.True(t, result.IsError)
				assert.Contains(t, textContent.Text, tc.expectedToolErrMsg)
				return
			}

			// Parse the result and get the text content if no error
			require.Equal(t, textContent.Text, "pull request review submitted successfully")
		})
	}
}

func TestCreatePendingPullRequestReview(t *testing.T) {
	t.Parallel()

	// Verify tool definition once
	serverTool := PullRequestReviewWrite(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "pull_request_review_write", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "method")
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.Contains(t, schema.Properties, "commitID")
	assert.ElementsMatch(t, schema.Required, []string{"method", "owner", "repo", "pullNumber"})

	tests := []struct {
		name               string
		mockedClient       *http.Client
		requestArgs        map[string]any
		expectToolError    bool
		expectedToolErrMsg string
	}{
		{
			name: "successful review creation",
			mockedClient: githubv4mock.NewMockedHTTPClient(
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
						"prNum": githubv4.Int(42),
					},
					githubv4mock.DataResponse(
						map[string]any{
							"repository": map[string]any{
								"pullRequest": map[string]any{
									"id": "PR_kwDODKw3uc6WYN1T",
								},
							},
						},
					),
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
						PullRequestID: githubv4.ID("PR_kwDODKw3uc6WYN1T"),
						CommitOID:     githubv4.NewGitObjectID("abcd1234"),
					},
					nil,
					githubv4mock.DataResponse(map[string]any{}),
				),
			),
			requestArgs: map[string]any{
				"method":     "create",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"commitID":   "abcd1234",
			},
			expectToolError: false,
		},
		{
			name: "failure to get pull request",
			mockedClient: githubv4mock.NewMockedHTTPClient(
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
						"prNum": githubv4.Int(42),
					},
					githubv4mock.ErrorResponse("expected test failure"),
				),
			),
			requestArgs: map[string]any{
				"method":     "create",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"commitID":   "abcd1234",
			},
			expectToolError:    true,
			expectedToolErrMsg: "expected test failure",
		},
		{
			name: "failure to create pending review",
			mockedClient: githubv4mock.NewMockedHTTPClient(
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
						"prNum": githubv4.Int(42),
					},
					githubv4mock.DataResponse(
						map[string]any{
							"repository": map[string]any{
								"pullRequest": map[string]any{
									"id": "PR_kwDODKw3uc6WYN1T",
								},
							},
						},
					),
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
						PullRequestID: githubv4.ID("PR_kwDODKw3uc6WYN1T"),
						CommitOID:     githubv4.NewGitObjectID("abcd1234"),
					},
					nil,
					githubv4mock.ErrorResponse("expected test failure"),
				),
			),
			requestArgs: map[string]any{
				"method":     "create",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"commitID":   "abcd1234",
			},
			expectToolError:    true,
			expectedToolErrMsg: "expected test failure",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Setup client with mock
			client := githubv4.NewClient(tc.mockedClient)
			serverTool := PullRequestReviewWrite(translations.NullTranslationHelper)
			deps := BaseDeps{
				GQLClient: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			textContent := getTextResult(t, result)

			if tc.expectToolError {
				require.True(t, result.IsError)
				assert.Contains(t, textContent.Text, tc.expectedToolErrMsg)
				return
			}

			// Parse the result and get the text content if no error
			require.Equal(t, "pending pull request created", textContent.Text)
		})
	}
}

func TestAddPullRequestReviewCommentToPendingReview(t *testing.T) {
	t.Parallel()

	// Verify tool definition once
	serverTool := AddCommentToPendingReview(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "add_comment_to_pending_review", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.Contains(t, schema.Properties, "path")
	assert.Contains(t, schema.Properties, "body")
	assert.Contains(t, schema.Properties, "subjectType")
	assert.Contains(t, schema.Properties, "line")
	assert.Contains(t, schema.Properties, "side")
	assert.Contains(t, schema.Properties, "startLine")
	assert.Contains(t, schema.Properties, "startSide")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "pullNumber", "path", "body", "subjectType"})

	tests := []struct {
		name               string
		mockedClient       *http.Client
		requestArgs        map[string]any
		expectToolError    bool
		expectedToolErrMsg string
	}{
		{
			name: "selects viewer pending review by ID",
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"pullNumber":  float64(42),
				"path":        "file.go",
				"body":        "This is a test comment",
				"subjectType": "LINE",
				"line":        float64(10),
				"side":        "RIGHT",
				"startLine":   float64(5),
				"startSide":   "RIGHT",
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				viewerIDQuery("U_viewer"),
				getPendingReviewsQuery(getPendingReviewsQueryParams{
					owner: "owner",
					repo:  "repo",
					prNum: 42,

					reviews: []pendingReviewQueryReview{
						{
							id:       "PR_other",
							authorID: "U_other",
						},
						{
							id:          "PR_kwDODKw3uc6WYN1T",
							authorID:    "U_viewer",
							authorField: "botId",
						},
					},
				}),
				githubv4mock.NewMutationMatcher(
					struct {
						AddPullRequestReviewThread struct {
							Thread struct {
								ID githubv4.String // We don't need this, but a selector is required or GQL complains.
							}
						} `graphql:"addPullRequestReviewThread(input: $input)"`
					}{},
					githubv4.AddPullRequestReviewThreadInput{
						Path:                githubv4.NewString("file.go"),
						Body:                githubv4.String("This is a test comment"),
						SubjectType:         githubv4mock.Ptr(githubv4.PullRequestReviewThreadSubjectTypeLine),
						Line:                githubv4.NewInt(10),
						Side:                githubv4mock.Ptr(githubv4.DiffSideRight),
						StartLine:           githubv4.NewInt(5),
						StartSide:           githubv4mock.Ptr(githubv4.DiffSideRight),
						PullRequestReviewID: githubv4.NewID("PR_kwDODKw3uc6WYN1T"),
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"addPullRequestReviewThread": map[string]any{
							"thread": map[string]any{
								"id": "MDEyOlB1bGxSZXF1ZXN0UmV2aWV3VGhyZWFkMTIzNDU2",
							},
						},
					}),
				),
			),
		},
		{
			name: "successful line comment with string pullNumber and line",
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"pullNumber":  "42", // Some MCP clients send numeric values as strings
				"path":        "file.go",
				"body":        "This is a test comment",
				"subjectType": "LINE",
				"line":        "10", // string line number
				"side":        "RIGHT",
				"startLine":   "5", // string startLine
				"startSide":   "RIGHT",
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				viewerIDQuery("U_viewer"),
				getPendingReviewsQuery(getPendingReviewsQueryParams{
					owner: "owner",
					repo:  "repo",
					prNum: 42,

					reviews: []pendingReviewQueryReview{
						{
							id:       "PR_kwDODKw3uc6WYN1T",
							authorID: "U_viewer",
						},
					},
				}),
				githubv4mock.NewMutationMatcher(
					struct {
						AddPullRequestReviewThread struct {
							Thread struct {
								ID githubv4.String
							}
						} `graphql:"addPullRequestReviewThread(input: $input)"`
					}{},
					githubv4.AddPullRequestReviewThreadInput{
						Path:                githubv4.NewString("file.go"),
						Body:                githubv4.String("This is a test comment"),
						SubjectType:         githubv4mock.Ptr(githubv4.PullRequestReviewThreadSubjectTypeLine),
						Line:                githubv4.NewInt(10),
						Side:                githubv4mock.Ptr(githubv4.DiffSideRight),
						StartLine:           githubv4.NewInt(5),
						StartSide:           githubv4mock.Ptr(githubv4.DiffSideRight),
						PullRequestReviewID: githubv4.NewID("PR_kwDODKw3uc6WYN1T"),
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"addPullRequestReviewThread": map[string]any{
							"thread": map[string]any{
								"id": "MDEyOlB1bGxSZXF1ZXN0UmV2aWV3VGhyZWFkMTIzNDU2",
							},
						},
					}),
				),
			),
		},
		{
			name: "missing required parameter owner",
			requestArgs: map[string]any{
				"repo":        "gated-probe",
				"pullNumber":  float64(1),
				"path":        "f.go",
				"body":        "x",
				"subjectType": "LINE",
			},
			expectToolError:    true,
			expectedToolErrMsg: "missing required parameter: owner",
		},
		{
			name: "missing required parameter path",
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"pullNumber":  float64(42),
				"body":        "This is a test comment",
				"subjectType": "LINE",
			},
			expectToolError:    true,
			expectedToolErrMsg: "missing required parameter: path",
		},
		{
			name: "thread ID is nil - invalid line number",
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"pullNumber":  float64(42),
				"path":        "file.go",
				"body":        "Comment on non-existent line",
				"subjectType": "LINE",
				"line":        float64(999),
				"side":        "RIGHT",
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				viewerIDQuery("U_viewer"),
				getPendingReviewsQuery(getPendingReviewsQueryParams{
					owner: "owner",
					repo:  "repo",
					prNum: 42,

					reviews: []pendingReviewQueryReview{
						{
							id:       "PR_kwDODKw3uc6WYN1T",
							authorID: "U_viewer",
						},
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
						Path:                githubv4.NewString("file.go"),
						Body:                githubv4.String("Comment on non-existent line"),
						SubjectType:         githubv4mock.Ptr(githubv4.PullRequestReviewThreadSubjectTypeLine),
						Line:                githubv4.NewInt(999),
						Side:                githubv4mock.Ptr(githubv4.DiffSideRight),
						StartLine:           nil,
						StartSide:           nil,
						PullRequestReviewID: githubv4.NewID("PR_kwDODKw3uc6WYN1T"),
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"addPullRequestReviewThread": map[string]any{
							"thread": map[string]any{
								"id": nil,
							},
						},
					}),
				),
			),
			expectToolError:    true,
			expectedToolErrMsg: "Failed to add comment to pending review",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Setup client with mock
			client := githubv4.NewClient(tc.mockedClient)
			serverTool := AddCommentToPendingReview(translations.NullTranslationHelper)
			deps := BaseDeps{
				GQLClient: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			textContent := getTextResult(t, result)

			if tc.expectToolError {
				require.True(t, result.IsError)
				assert.Contains(t, textContent.Text, tc.expectedToolErrMsg)
				return
			}

			// Parse the result and get the text content if no error
			require.Equal(t, textContent.Text, "pull request review comment successfully added to pending review")
		})
	}
}

func TestSubmitPendingPullRequestReview(t *testing.T) {
	t.Parallel()

	// Verify tool definition once
	serverTool := PullRequestReviewWrite(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "pull_request_review_write", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "method")
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.Contains(t, schema.Properties, "event")
	assert.Contains(t, schema.Properties, "body")
	assert.ElementsMatch(t, schema.Required, []string{"method", "owner", "repo", "pullNumber"})

	tests := []struct {
		name               string
		mockedClient       *http.Client
		requestArgs        map[string]any
		expectToolError    bool
		expectedToolErrMsg string
	}{
		{
			name: "successful review submission",
			requestArgs: map[string]any{
				"method":     "submit_pending",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"event":      "COMMENT",
				"body":       "This is a test review",
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				viewerIDQuery("U_viewer"),
				getPendingReviewsQuery(getPendingReviewsQueryParams{
					owner: "owner",
					repo:  "repo",
					prNum: 42,

					reviews: []pendingReviewQueryReview{
						{
							id:       "PR_kwDODKw3uc6WYN1T",
							authorID: "U_viewer",
						},
					},
				}),
				githubv4mock.NewMutationMatcher(
					struct {
						SubmitPullRequestReview struct {
							PullRequestReview struct {
								ID githubv4.ID
							}
						} `graphql:"submitPullRequestReview(input: $input)"`
					}{},
					githubv4.SubmitPullRequestReviewInput{
						PullRequestReviewID: githubv4.NewID("PR_kwDODKw3uc6WYN1T"),
						Event:               githubv4.PullRequestReviewEventComment,
						Body:                githubv4.NewString("This is a test review"),
					},
					nil,
					githubv4mock.DataResponse(map[string]any{}),
				),
			),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Setup client with mock
			client := githubv4.NewClient(tc.mockedClient)
			serverTool := PullRequestReviewWrite(translations.NullTranslationHelper)
			deps := BaseDeps{
				GQLClient: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			textContent := getTextResult(t, result)

			if tc.expectToolError {
				require.True(t, result.IsError)
				assert.Contains(t, textContent.Text, tc.expectedToolErrMsg)
				return
			}

			// Parse the result and get the text content if no error
			require.Equal(t, "pending pull request review successfully submitted", textContent.Text)
		})
	}
}

func TestDeletePendingPullRequestReview(t *testing.T) {
	t.Parallel()

	// Verify tool definition once
	serverTool := PullRequestReviewWrite(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "pull_request_review_write", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "method")
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.ElementsMatch(t, schema.Required, []string{"method", "owner", "repo", "pullNumber"})

	tests := []struct {
		name               string
		requestArgs        map[string]any
		mockedClient       *http.Client
		expectToolError    bool
		expectedToolErrMsg string
	}{
		{
			name: "successful review deletion",
			requestArgs: map[string]any{
				"method":     "delete_pending",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				viewerIDQuery("U_viewer"),
				getPendingReviewsQuery(getPendingReviewsQueryParams{
					owner: "owner",
					repo:  "repo",
					prNum: 42,

					reviews: []pendingReviewQueryReview{
						{
							id:       "PR_kwDODKw3uc6WYN1T",
							authorID: "U_viewer",
						},
					},
				}),
				githubv4mock.NewMutationMatcher(
					struct {
						DeletePullRequestReview struct {
							PullRequestReview struct {
								ID githubv4.ID
							}
						} `graphql:"deletePullRequestReview(input: $input)"`
					}{},
					githubv4.DeletePullRequestReviewInput{
						PullRequestReviewID: githubv4.NewID("PR_kwDODKw3uc6WYN1T"),
					},
					nil,
					githubv4mock.DataResponse(map[string]any{}),
				),
			),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Setup client with mock
			client := githubv4.NewClient(tc.mockedClient)
			serverTool := PullRequestReviewWrite(translations.NullTranslationHelper)
			deps := BaseDeps{
				GQLClient: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			textContent := getTextResult(t, result)

			if tc.expectToolError {
				require.True(t, result.IsError)
				assert.Contains(t, textContent.Text, tc.expectedToolErrMsg)
				return
			}

			// Parse the result and get the text content if no error
			require.Equal(t, "pending pull request review successfully deleted", textContent.Text)
		})
	}
}

func TestGetPendingPullRequestReviewForViewerPaginates(t *testing.T) {
	t.Parallel()

	var reviewQueries atomic.Int32
	transport := NewMockRoundTripper().OnRequest(http.MethodPost, "/graphql", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&request))

		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(request.Query, "viewer"):
			require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"viewer": map[string]any{"id": "U_viewer"},
				},
			}))
		case strings.Contains(request.Query, "reviews"):
			queryNumber := reviewQueries.Add(1)
			if queryNumber == 1 {
				assert.Nil(t, request.Variables["after"])
				require.NoError(t, json.NewEncoder(w).Encode(pendingReviewsResponse(
					[]pendingReviewQueryReview{{id: "PR_other", authorID: "U_other"}},
					true,
					"cursor-1",
				)))
				return
			}

			assert.Equal(t, "cursor-1", request.Variables["after"])
			require.NoError(t, json.NewEncoder(w).Encode(pendingReviewsResponse(
				[]pendingReviewQueryReview{{id: "PR_viewer", authorID: "U_viewer"}},
				false,
				"",
			)))
		default:
			t.Fatalf("unexpected GraphQL query: %s", request.Query)
		}
	})

	client := githubv4.NewClient(&http.Client{Transport: transport})
	reviewID, result := getPendingPullRequestReviewForViewer(context.Background(), client, "owner", "repo", 42)

	require.Nil(t, result)
	require.NotNil(t, reviewID)
	assert.Equal(t, githubv4.ID("PR_viewer"), *reviewID)
	assert.Equal(t, int32(2), reviewQueries.Load())
}

func TestGetPullRequestDiff(t *testing.T) {
	t.Parallel()

	// Verify tool definition once
	serverTool := PullRequestRead(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "pull_request_read", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "method")
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.ElementsMatch(t, schema.Required, []string{"method", "owner", "repo", "pullNumber"})

	stubbedDiff := `diff --git a/README.md b/README.md
index 5d6e7b2..8a4f5c3 100644
--- a/README.md
+++ b/README.md
@@ -1,4 +1,6 @@
 # Hello-World

 Hello World project for GitHub

+## New Section
+
+This is a new section added in the pull request.`

	// Under lockdown the diff path first fetches the PR as JSON to resolve the
	// author, then the raw diff; branch on the Accept header to serve both.
	prOrDiffHandler := func(authorLogin string) http.HandlerFunc {
		mockPR := &github.PullRequest{
			Number: new(42),
			User:   &github.User{Login: new(authorLogin)},
		}
		return func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.Header.Get("Accept"), "diff") {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(stubbedDiff))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(mockPR)
		}
	}

	tests := []struct {
		name               string
		requestArgs        map[string]any
		mockedClient       *http.Client
		lockdownEnabled    bool
		restPermission     string
		expectToolError    bool
		expectedToolErrMsg string
	}{
		{
			name: "successful diff retrieval",
			requestArgs: map[string]any{
				"method":     "get_diff",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: expectPath(t, "/repos/owner/repo/pulls/42").andThen(
					mockResponse(t, http.StatusOK, stubbedDiff),
				),
			}),
			expectToolError: false,
		},
		{
			name: "lockdown enabled - author lacks push access",
			requestArgs: map[string]any{
				"method":     "get_diff",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: prOrDiffHandler("reader"),
			}),
			lockdownEnabled:    true,
			restPermission:     "read",
			expectToolError:    true,
			expectedToolErrMsg: "access to pull request is restricted by lockdown mode",
		},
		{
			name: "lockdown enabled - author has push access",
			requestArgs: map[string]any{
				"method":     "get_diff",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposPullsByOwnerByRepoByPullNumber: prOrDiffHandler("writer"),
			}),
			lockdownEnabled: true,
			restPermission:  "write",
			expectToolError: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			serverTool := PullRequestRead(translations.NullTranslationHelper)

			var restClient *github.Client
			if tc.lockdownEnabled {
				restClient = mockRESTPermissionServer(t, tc.restPermission, nil)
			}

			deps := BaseDeps{
				Client:          client,
				RepoAccessCache: stubRepoAccessCache(restClient, 5*time.Minute),
				Flags:           stubFeatureFlags(map[string]bool{"lockdown-mode": tc.lockdownEnabled}),
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			textContent := getTextResult(t, result)

			if tc.expectToolError {
				require.True(t, result.IsError)
				assert.Contains(t, textContent.Text, tc.expectedToolErrMsg)
				return
			}

			// Parse the result and get the text content if no error
			require.Equal(t, stubbedDiff, textContent.Text)
		})
	}
}

func viewerIDQuery(id string) githubv4mock.Matcher {
	return githubv4mock.NewQueryMatcher(
		struct {
			Viewer struct {
				ID githubv4.ID
			} `graphql:"viewer"`
		}{},
		map[string]any{},
		githubv4mock.DataResponse(map[string]any{
			"viewer": map[string]any{
				"id": id,
			},
		}),
	)
}

type pendingReviewQueryReview struct {
	id          string
	authorID    string
	authorField string
}

type getPendingReviewsQueryParams struct {
	owner string
	repo  string
	prNum int32

	reviews []pendingReviewQueryReview
}

func getPendingReviewsQuery(p getPendingReviewsQueryParams) githubv4mock.Matcher {
	matcher := githubv4mock.NewQueryMatcher(
		struct {
			Repository struct {
				PullRequest struct {
					Reviews struct {
						Nodes []struct {
							ID     githubv4.ID
							Author pendingReviewAuthor
						}
						PageInfo struct {
							HasNextPage githubv4.Boolean
							EndCursor   githubv4.String
						}
					} `graphql:"reviews(first: 100, after: $after, states: $states)"`
				} `graphql:"pullRequest(number: $prNum)"`
			} `graphql:"repository(owner: $owner, name: $name)"`
		}{},
		map[string]any{
			"after":  (*githubv4.String)(nil),
			"owner":  githubv4.String(p.owner),
			"name":   githubv4.String(p.repo),
			"prNum":  githubv4.Int(p.prNum),
			"states": []githubv4.PullRequestReviewState{githubv4.PullRequestReviewStatePending},
		},
		githubv4mock.DataResponse(map[string]any{
			"repository": pendingReviewsData(p.reviews, false, "")["repository"],
		}),
	)
	matcher.Variables["states"] = []any{"PENDING"}
	return matcher
}

func pendingReviewsResponse(reviews []pendingReviewQueryReview, hasNextPage bool, endCursor string) map[string]any {
	return map[string]any{
		"data": pendingReviewsData(reviews, hasNextPage, endCursor),
	}
}

func pendingReviewsData(reviews []pendingReviewQueryReview, hasNextPage bool, endCursor string) map[string]any {
	nodes := make([]any, 0, len(reviews))
	for _, review := range reviews {
		authorField := review.authorField
		if authorField == "" {
			authorField = "userId"
		}
		nodes = append(nodes, map[string]any{
			"id": review.id,
			"author": map[string]any{
				authorField: review.authorID,
			},
		})
	}

	return map[string]any{
		"repository": map[string]any{
			"pullRequest": map[string]any{
				"reviews": map[string]any{
					"nodes": nodes,
					"pageInfo": map[string]any{
						"hasNextPage": hasNextPage,
						"endCursor":   endCursor,
					},
				},
			},
		},
	}
}

func TestAddReplyToPullRequestComment(t *testing.T) {
	t.Parallel()

	// Verify tool definition once
	serverTool := AddReplyToPullRequestComment(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "add_reply_to_pull_request_comment", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.Contains(t, schema.Properties, "commentId")
	assert.Contains(t, schema.Properties, "body")
	assert.Contains(t, schema.Properties, "reaction")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "commentId"})

	// Setup mock reply comment for success case
	mockReplyComment := &github.PullRequestComment{
		ID:        new(int64(456)),
		Body:      new("This is a reply to the comment"),
		InReplyTo: new(int64(123)),
		HTMLURL:   new("https://github.com/owner/repo/pull/42#discussion_r456"),
		User: &github.User{
			Login: new("responder"),
		},
		CreatedAt: &github.Timestamp{Time: time.Now()},
		UpdatedAt: &github.Timestamp{Time: time.Now()},
	}
	mockReaction := &github.Reaction{
		ID:      new(int64(789)),
		Content: new("rocket"),
	}
	replyCreatedAfterReactionFailure := &atomic.Bool{}

	assertMinimalResponse := func(t *testing.T, response map[string]any, expectedID, expectedURL string) {
		t.Helper()
		assert.Len(t, response, 2)
		assert.Equal(t, expectedID, response["id"])
		assert.Equal(t, expectedURL, response["url"])
	}

	tests := []struct {
		name               string
		mockedClient       *http.Client
		requestArgs        map[string]any
		expectToolError    bool
		expectedToolErrMsg string
		unexpectedCall     *atomic.Bool
	}{
		{
			name: "successful reply to pull request comment",
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"commentId":  float64(123),
				"body":       "This is a reply to the comment",
			},
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsCommentsByOwnerByRepoByPullNumber: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusCreated)
					responseData, _ := json.Marshal(mockReplyComment)
					_, _ = w.Write(responseData)
				},
			}),
		},
		{
			name: "missing required parameter owner",
			requestArgs: map[string]any{
				"repo":       "repo",
				"pullNumber": float64(42),
				"commentId":  float64(123),
				"body":       "This is a reply to the comment",
			},
			expectToolError:    true,
			expectedToolErrMsg: "missing required parameter: owner",
		},
		{
			name: "missing required parameter repo",
			requestArgs: map[string]any{
				"owner":      "owner",
				"pullNumber": float64(42),
				"commentId":  float64(123),
				"body":       "This is a reply to the comment",
			},
			expectToolError:    true,
			expectedToolErrMsg: "missing required parameter: repo",
		},
		{
			name: "missing required parameter pullNumber when replying",
			requestArgs: map[string]any{
				"owner":     "owner",
				"repo":      "repo",
				"commentId": float64(123),
				"body":      "This is a reply to the comment",
			},
			expectToolError:    true,
			expectedToolErrMsg: "missing required parameter: pullNumber",
		},
		{
			name: "missing required parameter pullNumber when replying with reaction",
			requestArgs: map[string]any{
				"owner":     "owner",
				"repo":      "repo",
				"commentId": float64(123),
				"body":      "This is a reply to the comment",
				"reaction":  "rocket",
			},
			expectToolError:    true,
			expectedToolErrMsg: "missing required parameter: pullNumber",
		},
		{
			name: "missing required parameter commentId",
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"body":       "This is a reply to the comment",
			},
			expectToolError:    true,
			expectedToolErrMsg: "missing required parameter: commentId",
		},
		{
			name: "negative commentId",
			requestArgs: map[string]any{
				"owner":     "owner",
				"repo":      "repo",
				"commentId": float64(-123),
				"reaction":  "rocket",
			},
			expectToolError:    true,
			expectedToolErrMsg: "commentId must be greater than 0",
		},
		{
			name: "missing body and reaction",
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"commentId":  float64(123),
			},
			expectToolError:    true,
			expectedToolErrMsg: "at least one of body or reaction is required",
		},
		{
			name: "successful reaction to pull request comment",
			requestArgs: map[string]any{
				"owner":     "owner",
				"repo":      "repo",
				"commentId": float64(123),
				"reaction":  "rocket",
			},
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsCommentsReactionsByOwnerByRepoByCommentID: mockResponse(t, http.StatusCreated, mockReaction),
			}),
		},
		{
			name: "successful reply and reaction to pull request comment",
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"commentId":  float64(123),
				"body":       "This is a reply to the comment",
				"reaction":   "rocket",
			},
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsCommentsByOwnerByRepoByPullNumber: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusCreated)
					responseData, _ := json.Marshal(mockReplyComment)
					_, _ = w.Write(responseData)
				},
				PostReposPullsCommentsReactionsByOwnerByRepoByCommentID: mockResponse(t, http.StatusCreated, mockReaction),
			}),
		},
		{
			name: "API error when adding reply",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsCommentsByOwnerByRepoByPullNumber: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message": "Not Found"}`))
				},
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"commentId":  float64(123),
				"body":       "This is a reply to the comment",
			},
			expectToolError:    true,
			expectedToolErrMsg: "failed to add reply to pull request comment",
		},
		{
			name: "does not create reply when reaction fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsCommentsReactionsByOwnerByRepoByCommentID: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"message": "server error"}`))
				},
				PostReposPullsCommentsByOwnerByRepoByPullNumber: func(w http.ResponseWriter, _ *http.Request) {
					replyCreatedAfterReactionFailure.Store(true)
					w.WriteHeader(http.StatusCreated)
					responseData, _ := json.Marshal(mockReplyComment)
					_, _ = w.Write(responseData)
				},
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"commentId":  float64(123),
				"body":       "This is a reply to the comment",
				"reaction":   "rocket",
			},
			expectToolError:    true,
			expectedToolErrMsg: "failed to add reaction to pull request review comment",
			unexpectedCall:     replyCreatedAfterReactionFailure,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			serverTool := AddReplyToPullRequestComment(translations.NullTranslationHelper)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			if tc.expectToolError {
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedToolErrMsg)
				if tc.unexpectedCall != nil {
					assert.False(t, tc.unexpectedCall.Load())
				}
				return
			}

			require.False(t, result.IsError)
			textContent := getTextResult(t, result)

			var response map[string]any
			require.NoError(t, json.Unmarshal([]byte(textContent.Text), &response))

			_, hasBody := tc.requestArgs["body"]
			_, hasReaction := tc.requestArgs["reaction"]
			reactionURL := client.BaseURL() + "repos/owner/repo/pulls/comments/123/reactions/789"

			switch {
			case hasBody && hasReaction:
				assert.Len(t, response, 2)
				commentResponse, ok := response["comment"].(map[string]any)
				require.True(t, ok)
				assertMinimalResponse(t, commentResponse, "456", "https://github.com/owner/repo/pull/42#discussion_r456")
				reactionResponse, ok := response["reaction"].(map[string]any)
				require.True(t, ok)
				assertMinimalResponse(t, reactionResponse, "789", reactionURL)
			case hasBody:
				assertMinimalResponse(t, response, "456", "https://github.com/owner/repo/pull/42#discussion_r456")
			default:
				assertMinimalResponse(t, response, "789", reactionURL)
			}
		})
	}
}

func TestResolveReviewThread(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		requestArgs        map[string]any
		mockedClient       *http.Client
		ghes               bool
		expectToolError    bool
		expectedToolErrMsg string
		expectedResult     string
	}{
		{
			name: "successful resolve thread",
			requestArgs: map[string]any{
				"method":     "resolve_thread",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"threadId":   "PRRT_kwDOTest123",
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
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
						ThreadID: githubv4.ID("PRRT_kwDOTest123"),
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"resolveReviewThread": map[string]any{
							"thread": map[string]any{
								"id":         "PRRT_kwDOTest123",
								"isResolved": true,
							},
						},
					}),
				),
			),
			expectedResult: "review thread resolved successfully",
		},
		{
			name: "successful resolve thread with resolution reason",
			requestArgs: map[string]any{
				"method":           "resolve_thread",
				"owner":            "owner",
				"repo":             "repo",
				"pullNumber":       float64(42),
				"threadId":         "PRRT_kwDOTest123",
				"resolutionReason": "wont-fix",
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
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
						ThreadID:         githubv4.ID("PRRT_kwDOTest123"),
						ResolutionReason: newGQLStringlike[githubv4.String]("WONT_FIX"),
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"resolveReviewThread": map[string]any{
							"thread": map[string]any{
								"id":         "PRRT_kwDOTest123",
								"isResolved": true,
							},
						},
					}),
				),
			),
			expectedResult: "review thread resolved successfully",
		},
		{
			name: "GHES omits resolution reason",
			ghes: true,
			requestArgs: map[string]any{
				"method":           "resolve_thread",
				"owner":            "owner",
				"repo":             "repo",
				"pullNumber":       float64(42),
				"threadId":         "PRRT_kwDOTest123",
				"resolutionReason": "wont-fix",
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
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
						ThreadID: githubv4.ID("PRRT_kwDOTest123"),
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"resolveReviewThread": map[string]any{
							"thread": map[string]any{
								"id":         "PRRT_kwDOTest123",
								"isResolved": true,
							},
						},
					}),
				),
			),
			expectedResult: "review thread resolved successfully",
		},
		{
			name: "successful unresolve thread",
			requestArgs: map[string]any{
				"method":     "unresolve_thread",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"threadId":   "PRRT_kwDOTest123",
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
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
						ThreadID: githubv4.ID("PRRT_kwDOTest123"),
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"unresolveReviewThread": map[string]any{
							"thread": map[string]any{
								"id":         "PRRT_kwDOTest123",
								"isResolved": false,
							},
						},
					}),
				),
			),
			expectedResult: "review thread unresolved successfully",
		},
		{
			name: "empty threadId for resolve",
			requestArgs: map[string]any{
				"method":     "resolve_thread",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"threadId":   "",
			},
			mockedClient:       githubv4mock.NewMockedHTTPClient(),
			expectToolError:    true,
			expectedToolErrMsg: "threadId is required",
		},
		{
			name: "empty threadId for unresolve",
			requestArgs: map[string]any{
				"method":     "unresolve_thread",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"threadId":   "",
			},
			mockedClient:       githubv4mock.NewMockedHTTPClient(),
			expectToolError:    true,
			expectedToolErrMsg: "threadId is required",
		},
		{
			name: "omitted threadId for resolve",
			requestArgs: map[string]any{
				"method":     "resolve_thread",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			mockedClient:       githubv4mock.NewMockedHTTPClient(),
			expectToolError:    true,
			expectedToolErrMsg: "threadId is required",
		},
		{
			name: "omitted threadId for unresolve",
			requestArgs: map[string]any{
				"method":     "unresolve_thread",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
			},
			mockedClient:       githubv4mock.NewMockedHTTPClient(),
			expectToolError:    true,
			expectedToolErrMsg: "threadId is required",
		},
		{
			name: "thread not found",
			requestArgs: map[string]any{
				"method":     "resolve_thread",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"threadId":   "PRRT_invalid",
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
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
						ThreadID: githubv4.ID("PRRT_invalid"),
					},
					nil,
					githubv4mock.ErrorResponse("Could not resolve to a PullRequestReviewThread with the id of 'PRRT_invalid'"),
				),
			),
			expectToolError:    true,
			expectedToolErrMsg: "Could not resolve to a PullRequestReviewThread",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Setup client with mock
			client := githubv4.NewClient(tc.mockedClient)
			serverTool := PullRequestReviewWrite(translations.NullTranslationHelper)
			if tc.ghes {
				serverTool = PullRequestReviewWrite(translations.NullTranslationHelper, WithHost(utils.HostTypeGHES))
			}
			deps := BaseDeps{
				GQLClient: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			textContent := getTextResult(t, result)

			if tc.expectToolError {
				require.True(t, result.IsError)
				assert.Contains(t, textContent.Text, tc.expectedToolErrMsg)
				return
			}

			require.False(t, result.IsError)
			assert.Equal(t, tc.expectedResult, textContent.Text)
		})
	}
}

func Test_GetPullRequestReviewThreadComments(t *testing.T) {
	tests := []struct {
		name             string
		repository       string
		pullNumber       int
		missingThread    bool
		lockdown         bool
		allFiltered      bool
		hasNextPage      bool
		after            string
		expectedComments int
		expectError      bool
	}{
		{
			name:             "first comment page",
			repository:       "owner/repo",
			pullNumber:       42,
			hasNextPage:      true,
			expectedComments: 2,
		},
		{
			name:             "subsequent comment page",
			repository:       "owner/repo",
			pullNumber:       42,
			after:            "cursor1",
			expectedComments: 2,
		},
		{
			name:        "repository mismatch",
			repository:  "other/repo",
			pullNumber:  42,
			expectError: true,
		},
		{
			name:        "pull request mismatch",
			repository:  "owner/repo",
			pullNumber:  99,
			expectError: true,
		},
		{
			name:          "missing review thread",
			missingThread: true,
			expectError:   true,
		},
		{
			name:             "lockdown filters external comments",
			repository:       "owner/repo",
			pullNumber:       42,
			lockdown:         true,
			hasNextPage:      true,
			expectedComments: 1,
		},
		{
			name:             "lockdown final page",
			repository:       "owner/repo",
			pullNumber:       42,
			lockdown:         true,
			after:            "cursor1",
			expectedComments: 1,
		},
		{
			name:             "lockdown complete thread",
			repository:       "owner/repo",
			pullNumber:       42,
			lockdown:         true,
			expectedComments: 1,
		},
		{
			name:             "lockdown complete thread with no visible comments",
			repository:       "owner/repo",
			pullNumber:       42,
			lockdown:         true,
			allFiltered:      true,
			expectedComments: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			vars := map[string]any{
				"threadID": githubv4.ID("T_1"),
				"first":    githubv4.Int(2),
				"after":    (*githubv4.String)(nil),
			}

			if tc.after != "" {
				vars["after"] = githubv4.String(tc.after)
			}

			totalCount := 4
			if tc.after == "" && !tc.hasNextPage {
				totalCount = 2
			}

			var node any

			if !tc.missingThread {
				node = map[string]any{
					"id":          "T_1",
					"isResolved":  false,
					"isOutdated":  false,
					"isCollapsed": false,
					"pullRequest": map[string]any{
						"number": tc.pullNumber,
						"repository": map[string]any{
							"nameWithOwner": tc.repository,
						},
					},
					"comments": map[string]any{
						"totalCount": totalCount,
						"pageInfo": map[string]any{
							"hasNextPage":     tc.hasNextPage,
							"hasPreviousPage": tc.after != "",
							"startCursor":     "start",
							"endCursor":       "cursor2",
						},
						"nodes": []map[string]any{
							{
								"id":   "C_1",
								"body": "Maintainer comment",
								"path": "file.go",
								"author": map[string]any{
									"login": "maintainer",
								},
								"createdAt": "2026-01-01T00:00:00Z",
								"updatedAt": "2026-01-01T00:00:00Z",
								"url":       "https://github.com/owner/repo/pull/42#discussion_r1",
							},
							{
								"id":   "C_2",
								"body": "External comment",
								"path": "file.go",
								"author": map[string]any{
									"login": "external-user",
								},
								"createdAt": "2026-01-01T00:00:00Z",
								"updatedAt": "2026-01-01T00:00:00Z",
								"url":       "https://github.com/owner/repo/pull/42#discussion_r2",
							},
						},
					},
				}
			}

			gqlHTTPClient := githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					reviewThreadCommentsQuery{},
					vars,
					githubv4mock.DataResponse(map[string]any{
						"node": node,
					}),
				),
			)

			var restClient *github.Client

			if tc.lockdown {
				maintainerPermission := "write"
				if tc.allFiltered {
					maintainerPermission = "read"
				}

				restClient = mockRESTPermissionServer(t, "read", map[string]string{
					"maintainer":    maintainerPermission,
					"external-user": "read",
				})
			}

			deps := BaseDeps{
				Client:          mustNewGHClient(t, nil),
				GQLClient:       githubv4.NewClient(gqlHTTPClient),
				RepoAccessCache: stubRepoAccessCache(restClient, 5*time.Minute),
				Flags: stubFeatureFlags(map[string]bool{
					"lockdown-mode": tc.lockdown,
				}),
			}

			args := map[string]any{
				"method":     "get_review_thread_comments",
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(42),
				"threadId":   "T_1",
				"perPage":    float64(2),
			}

			if tc.after != "" {
				args["after"] = tc.after
			}

			tool := PullRequestRead(translations.NullTranslationHelper)
			handler := tool.Handler(deps)
			request := createMCPRequest(args)

			result, err := handler(
				ContextWithDeps(context.Background(), deps),
				&request,
			)

			require.NoError(t, err)
			require.NotNil(t, result)

			if tc.expectError {
				require.True(t, result.IsError)
				assert.Contains(t, getErrorResult(t, result).Text,
					"review thread does not belong")
				return
			}

			require.False(t, result.IsError)

			var thread MinimalReviewThreadCommentsResponse
			require.NoError(t, json.Unmarshal(
				[]byte(getTextResult(t, result).Text),
				&thread,
			))

			assert.Equal(t, "T_1", thread.ID)
			assert.Len(t, thread.Comments, tc.expectedComments)
			assert.Equal(t, tc.hasNextPage, thread.PageInfo.HasNextPage)
			assert.Equal(t, tc.after != "", thread.PageInfo.HasPreviousPage)
			assert.Equal(t, "cursor2", thread.PageInfo.EndCursor)

			var payload map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(
				[]byte(getTextResult(t, result).Text),
				&payload,
			))

			if tc.lockdown {
				if tc.hasNextPage || tc.after != "" {
					assert.Nil(t, thread.TotalCount)
					assert.NotContains(t, payload, "total_count")
				} else {
					require.NotNil(t, thread.TotalCount)
					assert.Equal(t, tc.expectedComments, *thread.TotalCount)
					assert.Contains(t, payload, "total_count")
				}

				if tc.expectedComments > 0 {
					assert.Equal(t, "maintainer", thread.Comments[0].Author)
				}
			} else {
				require.NotNil(t, thread.TotalCount)
				assert.Equal(t, totalCount, *thread.TotalCount)
				assert.Contains(t, payload, "total_count")
			}
		})
	}
}

func Test_ReviewThreadCommentsInvalidPagination(t *testing.T) {
	tests := []struct {
		name          string
		perPage       int
		threadID      string
		expectedError string
	}{
		{"zero page size", 0, "T_1", "greater than 0"},
		{"negative page size", -1, "T_1", "cannot be negative"},
		{"excessive page size", 101, "T_1", "exceeds maximum"},
		{"empty thread ID", 30, "", "threadId must not be empty"},
		{"whitespace thread ID", 30, "   ", "threadId must not be empty"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deps := BaseDeps{
				Client:          mustNewGHClient(t, nil),
				RepoAccessCache: stubRepoAccessCache(nil, 5*time.Minute),
				Flags:           stubFeatureFlags(map[string]bool{}),
			}

			result, output, err := getPullRequestReviewThreadComments(
				ContextWithDeps(context.Background(), deps),
				nil,
				deps,
				"owner",
				"repo",
				42,
				tc.threadID,
				CursorPaginationParams{
					PerPage: tc.perPage,
				},
			)

			require.NoError(t, err)
			require.NotNil(t, result)
			require.True(t, result.IsError)
			require.Nil(t, output)
			assert.Contains(t, getErrorResult(t, result).Text,
				tc.expectedError)
		})
	}
}
