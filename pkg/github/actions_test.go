package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/github/github-mcp-server/v2/internal/toolsnaps"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Tests for consolidated actions tools

func Test_ActionsList(t *testing.T) {
	// Verify tool definition once
	toolDef := ActionsList(translations.NullTranslationHelper)
	require.NoError(t, toolsnaps.Test(toolDef.Tool.Name, toolDef.Tool))

	assert.Equal(t, "actions_list", toolDef.Tool.Name)
	assert.NotEmpty(t, toolDef.Tool.Description)
	inputSchema := toolDef.Tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, inputSchema.Properties, "method")
	assert.Contains(t, inputSchema.Properties, "owner")
	assert.Contains(t, inputSchema.Properties, "repo")
	assert.ElementsMatch(t, inputSchema.Required, []string{"method", "owner", "repo"})
}

func Test_ActionsList_ListWorkflows(t *testing.T) {
	toolDef := ActionsList(translations.NullTranslationHelper)

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedErrMsg string
	}{
		{
			name: "successful workflow list",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposActionsWorkflowsByOwnerByRepo: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					workflows := &github.Workflows{
						TotalCount: new(2),
						Workflows: []*github.Workflow{
							{
								ID:    new(int64(1)),
								Name:  new("CI"),
								Path:  new(".github/workflows/ci.yml"),
								State: new("active"),
							},
							{
								ID:    new(int64(2)),
								Name:  new("Deploy"),
								Path:  new(".github/workflows/deploy.yml"),
								State: new("active"),
							},
						},
					}
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(workflows)
				}),
			}),
			requestArgs: map[string]any{
				"method": "list_workflows",
				"owner":  "owner",
				"repo":   "repo",
			},
			expectError: false,
		},
		{
			name:         "missing required parameter method",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			expectError:    true,
			expectedErrMsg: "missing required parameter: method",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := toolDef.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			require.NoError(t, err)
			require.Equal(t, tc.expectError, result.IsError)

			textContent := getTextResult(t, result)

			if tc.expectedErrMsg != "" {
				assert.Equal(t, tc.expectedErrMsg, textContent.Text)
				return
			}

			var response github.Workflows
			err = json.Unmarshal([]byte(textContent.Text), &response)
			require.NoError(t, err)
			assert.NotNil(t, response.TotalCount)
			assert.Greater(t, *response.TotalCount, 0)
		})
	}
}

func Test_ActionsList_ListWorkflowRuns(t *testing.T) {
	toolDef := ActionsList(translations.NullTranslationHelper)

	t.Run("successful workflow runs list", func(t *testing.T) {
		mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			GetReposActionsWorkflowsRunsByOwnerByRepoByWorkflowID: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				runs := &github.WorkflowRuns{
					TotalCount: new(1),
					WorkflowRuns: []*github.WorkflowRun{
						{
							ID:         new(int64(123)),
							Name:       new("CI"),
							Status:     new("completed"),
							Conclusion: new("success"),
						},
					},
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(runs)
			}),
		})

		client := mustNewGHClient(t, mockedClient)
		deps := BaseDeps{
			Client: client,
		}
		handler := toolDef.Handler(deps)

		request := createMCPRequest(map[string]any{
			"method":      "list_workflow_runs",
			"owner":       "owner",
			"repo":        "repo",
			"resource_id": "ci.yml",
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)

		require.NoError(t, err)
		require.False(t, result.IsError)

		textContent := getTextResult(t, result)
		var response MinimalWorkflowRunsResult
		err = json.Unmarshal([]byte(textContent.Text), &response)
		require.NoError(t, err)
		assert.Equal(t, 1, response.TotalCount)
		require.Len(t, response.WorkflowRuns, 1)
		assert.Equal(t, int64(123), response.WorkflowRuns[0].ID)
	})

	t.Run("list all workflow runs without resource_id", func(t *testing.T) {
		mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			GetReposActionsRunsByOwnerByRepo: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				runs := &github.WorkflowRuns{
					TotalCount: new(2),
					WorkflowRuns: []*github.WorkflowRun{
						{
							ID:         new(int64(123)),
							Name:       new("CI"),
							Status:     new("completed"),
							Conclusion: new("success"),
						},
						{
							ID:         new(int64(456)),
							Name:       new("Deploy"),
							Status:     new("in_progress"),
							Conclusion: nil,
						},
					},
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(runs)
			}),
		})

		client := mustNewGHClient(t, mockedClient)
		deps := BaseDeps{
			Client: client,
		}
		handler := toolDef.Handler(deps)

		request := createMCPRequest(map[string]any{
			"method": "list_workflow_runs",
			"owner":  "owner",
			"repo":   "repo",
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)

		require.NoError(t, err)
		require.False(t, result.IsError)

		textContent := getTextResult(t, result)
		var response MinimalWorkflowRunsResult
		err = json.Unmarshal([]byte(textContent.Text), &response)
		require.NoError(t, err)
		assert.Equal(t, 2, response.TotalCount)
		assert.Len(t, response.WorkflowRuns, 2)
	})
}

func Test_ActionsList_ListWorkflowJobs(t *testing.T) {
	toolDef := ActionsList(translations.NullTranslationHelper)
	mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		GetReposActionsRunsJobsByOwnerByRepoByRunID: mockResponse(t, http.StatusOK, &github.Jobs{
			TotalCount: new(1),
			Jobs:       []*github.WorkflowJob{actionsTestWorkflowJob()},
		}),
	})

	client := mustNewGHClient(t, mockedClient)
	deps := BaseDeps{Client: client}
	handler := toolDef.Handler(deps)
	request := createMCPRequest(map[string]any{
		"method":      "list_workflow_jobs",
		"owner":       "owner",
		"repo":        "repo",
		"resource_id": "30433642",
	})

	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	require.False(t, result.IsError)

	var response struct {
		Jobs MinimalWorkflowJobsResult `json:"jobs"`
	}
	require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &response))
	assert.Equal(t, 1, response.Jobs.TotalCount)
	require.Len(t, response.Jobs.Jobs, 1)
	assert.Equal(t, int64(399444496), response.Jobs.Jobs[0].ID)
	assert.Len(t, response.Jobs.Jobs[0].Steps, 2)
}

func Test_ActionsGet(t *testing.T) {
	// Verify tool definition once
	toolDef := ActionsGet(translations.NullTranslationHelper)
	require.NoError(t, toolsnaps.Test(toolDef.Tool.Name, toolDef.Tool))

	assert.Equal(t, "actions_get", toolDef.Tool.Name)
	assert.NotEmpty(t, toolDef.Tool.Description)
	assert.True(t, toolDef.Tool.Annotations.ReadOnlyHint)
	inputSchema := toolDef.Tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, inputSchema.Properties, "method")
	assert.Contains(t, inputSchema.Properties, "owner")
	assert.Contains(t, inputSchema.Properties, "repo")
	assert.Contains(t, inputSchema.Properties, "resource_id")
	assert.ElementsMatch(t, inputSchema.Required, []string{"method", "owner", "repo", "resource_id"})
}

func Test_ActionsGet_GetWorkflow(t *testing.T) {
	toolDef := ActionsGet(translations.NullTranslationHelper)

	t.Run("successful workflow get", func(t *testing.T) {
		mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			GetReposActionsWorkflowsByOwnerByRepoByWorkflowID: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				workflow := &github.Workflow{
					ID:    new(int64(1)),
					Name:  new("CI"),
					Path:  new(".github/workflows/ci.yml"),
					State: new("active"),
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(workflow)
			}),
		})

		client := mustNewGHClient(t, mockedClient)
		deps := BaseDeps{
			Client: client,
		}
		handler := toolDef.Handler(deps)

		request := createMCPRequest(map[string]any{
			"method":      "get_workflow",
			"owner":       "owner",
			"repo":        "repo",
			"resource_id": "ci.yml",
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)

		require.NoError(t, err)
		require.False(t, result.IsError)

		textContent := getTextResult(t, result)
		var response github.Workflow
		err = json.Unmarshal([]byte(textContent.Text), &response)
		require.NoError(t, err)
		assert.NotNil(t, response.ID)
		assert.Equal(t, "CI", *response.Name)
	})
}

func Test_ActionsGet_GetPendingDeployments(t *testing.T) {
	toolDef := ActionsGet(translations.NullTranslationHelper)
	mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		GetReposActionsRunsPendingDeploymentsByOwnerByRepoByRunID: mockResponse(t, http.StatusOK, []*github.PendingDeployment{
			{
				Environment: &github.PendingDeploymentEnvironment{
					ID: new(int64(1)), Name: new("production"), HTMLURL: new("https://github.com/owner/repo/deployments"),
				},
				WaitTimer:             new(int64(30)),
				CurrentUserCanApprove: new(true),
				Reviewers: []*github.RequiredReviewer{
					{Type: new("User"), Reviewer: &github.User{ID: new(int64(42)), Login: new("octocat")}},
					{Type: new("Team"), Reviewer: &github.Team{ID: new(int64(7)), Name: new("Release"), Slug: new("release")}},
				},
			},
		}),
	})

	handler := toolDef.Handler(BaseDeps{Client: mustNewGHClient(t, mockedClient)})
	request := createMCPRequest(map[string]any{
		"method":      "get_pending_deployments",
		"owner":       "owner",
		"repo":        "repo",
		"resource_id": "12345",
	})
	result, err := handler(ContextWithDeps(context.Background(), BaseDeps{Client: mustNewGHClient(t, mockedClient)}), &request)
	require.NoError(t, err)
	require.False(t, result.IsError)

	var response []ActionsPendingDeployment
	require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &response))
	require.Len(t, response, 1)
	assert.Equal(t, int64(1), *response[0].Environment.ID)
	assert.Equal(t, "production", *response[0].Environment.Name)
	assert.True(t, *response[0].CurrentUserCanApprove)
	require.Len(t, response[0].Reviewers, 2)
	assert.Equal(t, "octocat", *response[0].Reviewers[0].Reviewer.Login)
	assert.Equal(t, "release", *response[0].Reviewers[1].Reviewer.Slug)
}

func Test_ActionsGet_GetPendingDeploymentsEmptyAndErrors(t *testing.T) {
	toolDef := ActionsGet(translations.NullTranslationHelper)
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		wantError bool
		wantText  string
	}{
		{name: "empty", status: http.StatusOK, body: `[]`, wantText: `[]`},
		{name: "API failure", status: http.StatusForbidden, body: `{"message":"Resource not accessible"}`, wantError: true, wantText: "failed to get pending deployments"},
		{name: "malformed response", status: http.StatusOK, body: `[`, wantError: true, wantText: "failed to get pending deployments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposActionsRunsPendingDeploymentsByOwnerByRepoByRunID: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				},
			}))
			deps := BaseDeps{Client: client}
			handler := toolDef.Handler(deps)
			request := createMCPRequest(map[string]any{
				"method": "get_pending_deployments", "owner": "owner", "repo": "repo", "resource_id": "12345",
			})
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			require.Equal(t, tc.wantError, result.IsError)
			assert.Contains(t, getTextResult(t, result).Text, tc.wantText)
		})
	}
}

func Test_ActionsPendingDeploymentReadOnlyAndScopeFiltering(t *testing.T) {
	tr := translations.NullTranslationHelper
	readTool, writeTool := ActionsGet(tr), ActionsRunTrigger(tr)
	require.True(t, readTool.ScopeAccess.Visible(nil))
	require.False(t, writeTool.ScopeAccess.Visible(nil))
	require.True(t, writeTool.ScopeAccess.Visible([]string{"repo"}))
	assert.Equal(t, []string{"repo"}, readTool.ScopeAccess.Challenge(nil, nil))
	assert.Equal(t, []string{"repo"}, writeTool.ScopeAccess.Challenge(nil, nil))

	reg, err := inventory.NewBuilder().
		SetTools([]inventory.ServerTool{readTool, writeTool}).
		WithToolsets([]string{"all"}).
		WithReadOnly(true).
		Build()
	require.NoError(t, err)

	var available []string
	for _, tool := range reg.AvailableTools(context.Background()) {
		available = append(available, tool.Tool.Name)
	}
	assert.Equal(t, []string{"actions_get"}, available)
}

func Test_ActionsGet_GetWorkflowRun(t *testing.T) {
	toolDef := ActionsGet(translations.NullTranslationHelper)

	t.Run("successful workflow run get", func(t *testing.T) {
		run := actionsTestWorkflowRun()
		mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			GetReposActionsRunsByOwnerByRepoByRunID: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(run)
			}),
		})

		client := mustNewGHClient(t, mockedClient)
		deps := BaseDeps{
			Client: client,
		}
		handler := toolDef.Handler(deps)

		request := createMCPRequest(map[string]any{
			"method":      "get_workflow_run",
			"owner":       "owner",
			"repo":        "repo",
			"resource_id": "12345",
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)

		require.NoError(t, err)
		require.False(t, result.IsError)

		textContent := getTextResult(t, result)
		var response MinimalWorkflowRun
		err = json.Unmarshal([]byte(textContent.Text), &response)
		require.NoError(t, err)

		expected := convertToMinimalWorkflowRun(run)
		assert.Equal(t, expected, response)

		var payload map[string]any
		require.NoError(t, json.Unmarshal([]byte(textContent.Text), &payload))
		assert.Equal(t, marshalActionsObject(t, expected), payload)
		assert.NotContains(t, payload, "node_id")
		assert.NotContains(t, payload, "repository")
		assert.NotContains(t, payload, "head_repository")
		assert.NotContains(t, payload, "url")
		assert.NotContains(t, payload, "jobs_url")
	})
}

func Test_ActionsRunTrigger(t *testing.T) {
	// Verify tool definition once
	toolDef := ActionsRunTrigger(translations.NullTranslationHelper)
	require.NoError(t, toolsnaps.Test(toolDef.Tool.Name, toolDef.Tool))

	assert.Equal(t, "actions_run_trigger", toolDef.Tool.Name)
	assert.NotEmpty(t, toolDef.Tool.Description)
	assert.False(t, toolDef.Tool.Annotations.ReadOnlyHint)
	inputSchema := toolDef.Tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, inputSchema.Properties, "method")
	assert.Contains(t, inputSchema.Properties, "owner")
	assert.Contains(t, inputSchema.Properties, "repo")
	assert.Contains(t, inputSchema.Properties, "workflow_id")
	assert.Contains(t, inputSchema.Properties, "ref")
	assert.Contains(t, inputSchema.Properties, "run_id")
	assert.ElementsMatch(t, inputSchema.Required, []string{"method", "owner", "repo"})
}

func Test_ActionsRunTrigger_RunWorkflow(t *testing.T) {
	toolDef := ActionsRunTrigger(translations.NullTranslationHelper)

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedErrMsg string
	}{
		{
			name: "successful workflow run",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposActionsWorkflowsDispatchesByOwnerByRepoByWorkflowID: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNoContent)
				}),
			}),
			requestArgs: map[string]any{
				"method":      "run_workflow",
				"owner":       "owner",
				"repo":        "repo",
				"workflow_id": "12345",
				"ref":         "main",
			},
			expectError: false,
		},
		{
			name:         "missing required parameter workflow_id",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{}),
			requestArgs: map[string]any{
				"method": "run_workflow",
				"owner":  "owner",
				"repo":   "repo",
				"ref":    "main",
			},
			expectError:    true,
			expectedErrMsg: "workflow_id is required for run_workflow action",
		},
		{
			name:         "missing required parameter ref",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{}),
			requestArgs: map[string]any{
				"method":      "run_workflow",
				"owner":       "owner",
				"repo":        "repo",
				"workflow_id": "12345",
			},
			expectError:    true,
			expectedErrMsg: "ref is required for run_workflow action",
		},
		{
			name: "successful workflow run with inputs",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposActionsWorkflowsDispatchesByOwnerByRepoByWorkflowID: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNoContent)
				}),
			}),
			requestArgs: map[string]any{
				"method":      "run_workflow",
				"owner":       "owner",
				"repo":        "repo",
				"workflow_id": "12345",
				"ref":         "main",
				"inputs":      map[string]any{"FIELD1": "value1", "FIELD2": "value2"},
			},
			expectError: false,
		},
		{
			name:         "invalid inputs type returns error",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{}),
			requestArgs: map[string]any{
				"method":      "run_workflow",
				"owner":       "owner",
				"repo":        "repo",
				"workflow_id": "12345",
				"ref":         "main",
				"inputs":      "not a map",
			},
			expectError:    true,
			expectedErrMsg: "parameter inputs is not of type map[string]interface {}, is string",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := toolDef.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			require.NoError(t, err)
			require.Equal(t, tc.expectError, result.IsError)

			textContent := getTextResult(t, result)

			if tc.expectedErrMsg != "" {
				assert.Equal(t, tc.expectedErrMsg, textContent.Text)
				return
			}

			var response map[string]any
			err = json.Unmarshal([]byte(textContent.Text), &response)
			require.NoError(t, err)
			assert.Equal(t, "Workflow run has been queued", response["message"])
		})
	}
}

func Test_ActionsRunTrigger_ReviewPendingDeploymentsValidation(t *testing.T) {
	toolDef := ActionsRunTrigger(translations.NullTranslationHelper)
	deps := BaseDeps{Client: mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{}))}

	for _, tc := range []struct {
		name      string
		args      map[string]any
		wantError string
	}{
		{
			name:      "missing environment IDs",
			args:      map[string]any{"method": "review_pending_deployments", "owner": "owner", "repo": "repo", "run_id": float64(123), "state": "approved"},
			wantError: "environment_ids is required",
		},
		{
			name:      "missing run ID",
			args:      map[string]any{"method": "review_pending_deployments", "owner": "owner", "repo": "repo", "environment_ids": []any{float64(1)}, "state": "approved"},
			wantError: "missing required parameter: run_id",
		},
		{
			name:      "invalid state",
			args:      map[string]any{"method": "review_pending_deployments", "owner": "owner", "repo": "repo", "run_id": float64(123), "environment_ids": []any{float64(1)}, "state": "pending"},
			wantError: "state must be either approved or rejected",
		},
		{
			name:      "missing state",
			args:      map[string]any{"method": "review_pending_deployments", "owner": "owner", "repo": "repo", "run_id": float64(123), "environment_ids": []any{float64(1)}},
			wantError: "state must be either approved or rejected",
		},
		{
			name:      "non-positive run ID",
			args:      map[string]any{"method": "review_pending_deployments", "owner": "owner", "repo": "repo", "run_id": float64(-1), "environment_ids": []any{float64(1)}, "state": "approved"},
			wantError: "run_id must be a positive integer",
		},
		{
			name:      "non-positive environment ID",
			args:      map[string]any{"method": "review_pending_deployments", "owner": "owner", "repo": "repo", "run_id": float64(123), "environment_ids": []any{float64(0)}, "state": "approved"},
			wantError: "environment_ids must contain only positive integers",
		},
		{
			name:      "duplicate environment IDs",
			args:      map[string]any{"method": "review_pending_deployments", "owner": "owner", "repo": "repo", "run_id": float64(123), "environment_ids": []any{float64(1), float64(1)}, "state": "approved"},
			wantError: "environment_ids must not contain duplicates",
		},
		{
			name:      "fractional environment ID",
			args:      map[string]any{"method": "review_pending_deployments", "owner": "owner", "repo": "repo", "run_id": float64(123), "environment_ids": []any{float64(1.5)}, "state": "approved"},
			wantError: "environment_ids",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := toolDef.Handler(deps)
			request := createMCPRequest(tc.args)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			require.True(t, result.IsError)
			assert.Contains(t, getTextResult(t, result).Text, tc.wantError)
		})
	}
}

func Test_ActionsRunTrigger_ReviewPendingDeployments(t *testing.T) {
	toolDef := ActionsRunTrigger(translations.NullTranslationHelper)
	mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		PostReposActionsRunsPendingDeploymentsByOwnerByRepoByRunID: func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodPost, r.Method)
			var body github.PendingDeploymentsRequest
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			assert.Equal(t, []int64{1, 2}, body.EnvironmentIDs)
			assert.Equal(t, "approved", body.State)
			assert.Equal(t, "Release reviewed", body.Comment)
			w.WriteHeader(http.StatusCreated)
			require.NoError(t, json.NewEncoder(w).Encode([]*github.Deployment{{ID: new(int64(10)), Environment: new("production")}}))
		},
	})

	deps := BaseDeps{Client: mustNewGHClient(t, mockedClient)}
	handler := toolDef.Handler(deps)
	request := createMCPRequest(map[string]any{
		"method":          "review_pending_deployments",
		"owner":           "owner",
		"repo":            "repo",
		"run_id":          float64(12345),
		"environment_ids": []any{float64(1), float64(2)},
		"state":           "approved",
		"comment":         "Release reviewed",
	})
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	require.False(t, result.IsError)

	var response []ActionsReviewedDeployment
	require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &response))
	require.Len(t, response, 1)
	assert.Equal(t, int64(10), *response[0].ID)
}

func Test_ActionsRunTrigger_CancelWorkflowRun(t *testing.T) {
	toolDef := ActionsRunTrigger(translations.NullTranslationHelper)

	t.Run("successful workflow run cancellation", func(t *testing.T) {
		mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			PostReposActionsRunsCancelByOwnerByRepoByRunID: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusAccepted)
			}),
		})

		client := mustNewGHClient(t, mockedClient)
		deps := BaseDeps{
			Client: client,
		}
		handler := toolDef.Handler(deps)

		request := createMCPRequest(map[string]any{
			"method": "cancel_workflow_run",
			"owner":  "owner",
			"repo":   "repo",
			"run_id": float64(12345),
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)

		require.NoError(t, err)
		require.False(t, result.IsError)

		textContent := getTextResult(t, result)
		var response map[string]any
		err = json.Unmarshal([]byte(textContent.Text), &response)
		require.NoError(t, err)
		assert.Equal(t, "Workflow run has been cancelled", response["message"])
	})

	t.Run("conflict when cancelling a workflow run", func(t *testing.T) {
		mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			PostReposActionsRunsCancelByOwnerByRepoByRunID: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusConflict)
			}),
		})

		client := mustNewGHClient(t, mockedClient)
		deps := BaseDeps{
			Client: client,
		}
		handler := toolDef.Handler(deps)

		request := createMCPRequest(map[string]any{
			"method": "cancel_workflow_run",
			"owner":  "owner",
			"repo":   "repo",
			"run_id": float64(12345),
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)

		require.NoError(t, err)
		require.True(t, result.IsError)

		textContent := getTextResult(t, result)
		assert.Contains(t, textContent.Text, "failed to cancel workflow run")
	})

	t.Run("missing run_id for non-run_workflow methods", func(t *testing.T) {
		mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{})

		client := mustNewGHClient(t, mockedClient)
		deps := BaseDeps{
			Client: client,
		}
		handler := toolDef.Handler(deps)

		request := createMCPRequest(map[string]any{
			"method": "cancel_workflow_run",
			"owner":  "owner",
			"repo":   "repo",
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)

		require.NoError(t, err)
		require.True(t, result.IsError)

		textContent := getTextResult(t, result)
		assert.Equal(t, "missing required parameter: run_id", textContent.Text)
	})
}

func Test_ActionsGetJobLogs(t *testing.T) {
	// Verify tool definition once
	toolDef := ActionsGetJobLogs(translations.NullTranslationHelper)

	// The legacy individual tool has a different contract under the same name.
	require.NoError(t, toolsnaps.Test("get_job_logs_actions", toolDef.Tool))
	assert.Equal(t, "get_job_logs", toolDef.Tool.Name)
	assert.NotEmpty(t, toolDef.Tool.Description)
	inputSchema := toolDef.Tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, inputSchema.Properties, "owner")
	assert.Contains(t, inputSchema.Properties, "repo")
	assert.Contains(t, inputSchema.Properties, "job_id")
	assert.Contains(t, inputSchema.Properties, "run_id")
	assert.Contains(t, inputSchema.Properties, "failed_only")
	assert.Contains(t, inputSchema.Properties, "return_content")
	assert.ElementsMatch(t, inputSchema.Required, []string{"owner", "repo"})
}

func Test_ActionsGetJobLogs_SingleJob(t *testing.T) {
	toolDef := ActionsGetJobLogs(translations.NullTranslationHelper)

	t.Run("successful single job logs with URL", func(t *testing.T) {
		mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			GetReposActionsJobsLogsByOwnerByRepoByJobID: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", "https://github.com/logs/job/123")
				w.WriteHeader(http.StatusFound)
			}),
		})

		client := mustNewGHClient(t, mockedClient)
		deps := BaseDeps{
			Client:            client,
			ContentWindowSize: 5000,
		}
		handler := toolDef.Handler(deps)

		request := createMCPRequest(map[string]any{
			"owner":  "owner",
			"repo":   "repo",
			"job_id": float64(123),
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)

		require.NoError(t, err)
		require.False(t, result.IsError)

		textContent := getTextResult(t, result)
		var response map[string]any
		err = json.Unmarshal([]byte(textContent.Text), &response)
		require.NoError(t, err)
		assert.Equal(t, float64(123), response["job_id"])
		assert.Contains(t, response, "logs_url")
		assert.Equal(t, "Job logs are available for download", response["message"])
	})
}

func TestGetJobLogData_DownloadTransportErrorReturnsNilResponse(t *testing.T) {
	logServer := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	logURL := logServer.URL
	logServer.Close()

	client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		GetReposActionsJobsLogsByOwnerByRepoByJobID: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", logURL)
			w.WriteHeader(http.StatusFound)
		},
	}))

	_, resp, err := getJobLogData(t.Context(), client, "owner", "repo", 123, "", true, 100, 5000)

	require.Error(t, err)
	assert.Nil(t, resp)
	assert.Contains(t, err.Error(), "failed to download log content for job 123")
}

func Test_ActionsGetJobLogs_FailedJobs(t *testing.T) {
	toolDef := ActionsGetJobLogs(translations.NullTranslationHelper)

	t.Run("successful failed jobs logs", func(t *testing.T) {
		mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			GetReposActionsRunsJobsByOwnerByRepoByRunID: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				jobs := &github.Jobs{
					TotalCount: new(3),
					Jobs: []*github.WorkflowJob{
						{
							ID:         new(int64(1)),
							Name:       new("test-job-1"),
							Conclusion: new("success"),
						},
						{
							ID:         new(int64(2)),
							Name:       new("test-job-2"),
							Conclusion: new("failure"),
						},
						{
							ID:         new(int64(3)),
							Name:       new("test-job-3"),
							Conclusion: new("failure"),
						},
					},
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(jobs)
			}),
			GetReposActionsJobsLogsByOwnerByRepoByJobID: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", "https://github.com/logs/job/"+r.URL.Path[len(r.URL.Path)-1:])
				w.WriteHeader(http.StatusFound)
			}),
		})

		client := mustNewGHClient(t, mockedClient)
		deps := BaseDeps{
			Client:            client,
			ContentWindowSize: 5000,
		}
		handler := toolDef.Handler(deps)

		request := createMCPRequest(map[string]any{
			"owner":       "owner",
			"repo":        "repo",
			"run_id":      float64(456),
			"failed_only": true,
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)

		require.NoError(t, err)
		require.False(t, result.IsError)

		textContent := getTextResult(t, result)
		var response map[string]any
		err = json.Unmarshal([]byte(textContent.Text), &response)
		require.NoError(t, err)
		assert.Equal(t, float64(456), response["run_id"])
		assert.Contains(t, response, "logs")
		assert.Contains(t, response["message"], "Retrieved logs for")
	})

	t.Run("no failed jobs found", func(t *testing.T) {
		mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			GetReposActionsRunsJobsByOwnerByRepoByRunID: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				jobs := &github.Jobs{
					TotalCount: new(2),
					Jobs: []*github.WorkflowJob{
						{
							ID:         new(int64(1)),
							Name:       new("test-job-1"),
							Conclusion: new("success"),
						},
						{
							ID:         new(int64(2)),
							Name:       new("test-job-2"),
							Conclusion: new("success"),
						},
					},
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(jobs)
			}),
		})

		client := mustNewGHClient(t, mockedClient)
		deps := BaseDeps{
			Client:            client,
			ContentWindowSize: 5000,
		}
		handler := toolDef.Handler(deps)

		request := createMCPRequest(map[string]any{
			"owner":       "owner",
			"repo":        "repo",
			"run_id":      float64(456),
			"failed_only": true,
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)

		require.NoError(t, err)
		require.False(t, result.IsError)

		textContent := getTextResult(t, result)
		var response map[string]any
		err = json.Unmarshal([]byte(textContent.Text), &response)
		require.NoError(t, err)
		assert.Equal(t, "No failed jobs found in this workflow run", response["message"])
	})
}
