package github

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnablePullRequestAutoMerge(t *testing.T) {
	tests := []struct {
		name        string
		args        map[string]any
		queryResult string
		mergeResult string
		wantInput   string
		wantError   string
		wantCalls   int
	}{
		{
			name:      "defaults",
			args:      map[string]any{"owner": "owner", "repo": "repo", "pull_number": 42},
			wantInput: `{"pullRequestId":"PR_1"}`,
			wantCalls: 2,
		},
		{
			name:      "numeric string number",
			args:      map[string]any{"owner": "owner", "repo": "repo", "pull_number": "42"},
			wantInput: `{"pullRequestId":"PR_1"}`,
			wantCalls: 2,
		},
		{
			name: "all options",
			args: map[string]any{"owner": "owner", "repo": "repo", "pull_number": 42,
				"merge_method": "squash", "commit_title": "Title", "commit_message": "Body", "expected_head_sha": "abc"},
			wantInput: `{"pullRequestId":"PR_1","mergeMethod":"SQUASH","commitHeadline":"Title","commitBody":"Body","expectedHeadOid":"abc"}`,
			wantCalls: 2,
		},
		{
			name: "lookup failure", args: map[string]any{"owner": "owner", "repo": "repo", "pull_number": 42},
			queryResult: `{"errors":[{"message":"Could not resolve pull request"}]}`, wantError: "Could not resolve pull request", wantCalls: 1,
		},
		{
			name: "missing pull request", args: map[string]any{"owner": "owner", "repo": "repo", "pull_number": 42},
			queryResult: `{"data":{"repository":{"pullRequest":null}}}`, wantError: "pull request not found", wantCalls: 1,
		},
		{
			name: "mutation failure", args: map[string]any{"owner": "owner", "repo": "repo", "pull_number": 42},
			mergeResult: `{"errors":[{"message":"Head branch was modified"}]}`, wantError: "Head branch was modified", wantCalls: 2,
		},
		{
			name: "empty mutation result", args: map[string]any{"owner": "owner", "repo": "repo", "pull_number": 42},
			mergeResult: `{"data":{"enablePullRequestAutoMerge":{"pullRequest":null}}}`, wantError: "did not return a pull request", wantCalls: 2,
		},
		{
			name: "invalid merge method", args: map[string]any{"owner": "owner", "repo": "repo", "pull_number": 42, "merge_method": "invalid"},
			wantError: "merge_method must be", wantCalls: 0,
		},
		{
			name: "out of range number", args: map[string]any{"owner": "owner", "repo": "repo", "pull_number": 2147483648},
			wantError: "positive 32-bit integer", wantCalls: 0,
		},
		{
			name: "missing snake case number", args: map[string]any{"owner": "owner", "repo": "repo", "pullNumber": 42},
			wantError: "missing required parameter: pull_number", wantCalls: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: recorderTransport{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				var request struct {
					Query     string         `json:"query"`
					Variables map[string]any `json:"variables"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
				w.Header().Set("Content-Type", "application/json")
				if strings.HasPrefix(request.Query, "query") {
					assert.Equal(t, map[string]any{"owner": "owner", "repo": "repo", "prNumber": float64(42)}, request.Variables)
					body := tc.queryResult
					if body == "" {
						body = `{"data":{"repository":{"pullRequest":{"id":"PR_1"}}}}`
					}
					_, _ = w.Write([]byte(body))
					return
				}
				require.Contains(t, request.Query, "enablePullRequestAutoMerge(")
				if tc.wantInput != "" {
					assert.JSONEq(t, tc.wantInput, mustMarshalJSON(t, request.Variables["input"]))
				}
				body := tc.mergeResult
				if body == "" {
					body = `{"data":{"enablePullRequestAutoMerge":{"pullRequest":{"id":"PR_1"}}}}`
				}
				_, _ = w.Write([]byte(body))
			})}}
			deps := BaseDeps{GQLClient: githubv4.NewClient(client)}
			request := createMCPRequest(tc.args)
			tool := EnablePullRequestAutoMerge(translations.NullTranslationHelper)
			result, err := tool.Handler(deps)(
				ContextWithDeps(context.Background(), deps), &request,
			)
			require.NoError(t, err)
			assert.Equal(t, tc.wantCalls, calls)
			if tc.wantError != "" {
				require.True(t, result.IsError)
				assert.Contains(t, getErrorResult(t, result).Text, tc.wantError)
			} else {
				require.False(t, result.IsError)
				assert.Equal(t, "pull request auto-merge enabled", getTextResult(t, result).Text)
			}
		})
	}
}

func TestEnablePullRequestAutoMergeFeatureGate(t *testing.T) {
	tool := EnablePullRequestAutoMerge(translations.NullTranslationHelper)
	flag := inventory.FeatureFlag(FeatureFlagPullRequestsGranular)
	assert.False(t, tool.FeatureRule.Enabled(func(inventory.FeatureFlag) bool { return false }))
	assert.True(t, tool.FeatureRule.Enabled(func(f inventory.FeatureFlag) bool { return f == flag }))
}

func TestDisablePullRequestAutoMerge(t *testing.T) {
	tests := []struct {
		name        string
		args        map[string]any
		queryResult string
		mutateErr   string
		wantInput   string
		wantError   string
		wantCalls   int
	}{
		{
			name:      "success",
			args:      map[string]any{"owner": "owner", "repo": "repo", "pull_number": 42},
			wantInput: `{"pullRequestId":"PR_1"}`,
			wantCalls: 2,
		},
		{
			name:      "numeric string number",
			args:      map[string]any{"owner": "owner", "repo": "repo", "pull_number": "42"},
			wantInput: `{"pullRequestId":"PR_1"}`,
			wantCalls: 2,
		},
		{
			name: "lookup failure", args: map[string]any{"owner": "owner", "repo": "repo", "pull_number": 42},
			queryResult: `{"errors":[{"message":"Could not resolve pull request"}]}`, wantError: "Could not resolve pull request", wantCalls: 1,
		},
		{
			name: "missing pull request", args: map[string]any{"owner": "owner", "repo": "repo", "pull_number": 42},
			queryResult: `{"data":{"repository":{"pullRequest":null}}}`, wantError: "pull request not found", wantCalls: 1,
		},
		{
			name: "mutation failure", args: map[string]any{"owner": "owner", "repo": "repo", "pull_number": 42},
			mutateErr: `{"errors":[{"message":"Auto-merge is not enabled"}]}`, wantError: "Auto-merge is not enabled", wantCalls: 2,
		},
		{
			name: "empty mutation result", args: map[string]any{"owner": "owner", "repo": "repo", "pull_number": 42},
			mutateErr: `{"data":{"disablePullRequestAutoMerge":{"pullRequest":null}}}`, wantError: "did not return a pull request", wantCalls: 2,
		},
		{
			name: "out of range number", args: map[string]any{"owner": "owner", "repo": "repo", "pull_number": 2147483648},
			wantError: "positive 32-bit integer", wantCalls: 0,
		},
		{
			name: "missing snake case number", args: map[string]any{"owner": "owner", "repo": "repo", "pullNumber": 42},
			wantError: "missing required parameter: pull_number", wantCalls: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: recorderTransport{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				var request struct {
					Query     string         `json:"query"`
					Variables map[string]any `json:"variables"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
				w.Header().Set("Content-Type", "application/json")
				if strings.HasPrefix(request.Query, "query") {
					assert.Equal(t, map[string]any{"owner": "owner", "repo": "repo", "prNumber": float64(42)}, request.Variables)
					body := tc.queryResult
					if body == "" {
						body = `{"data":{"repository":{"pullRequest":{"id":"PR_1"}}}}`
					}
					_, _ = w.Write([]byte(body))
					return
				}
				require.Contains(t, request.Query, "disablePullRequestAutoMerge(")
				if tc.wantInput != "" {
					assert.JSONEq(t, tc.wantInput, mustMarshalJSON(t, request.Variables["input"]))
				}
				body := tc.mutateErr
				if body == "" {
					body = `{"data":{"disablePullRequestAutoMerge":{"pullRequest":{"id":"PR_1"}}}}`
				}
				_, _ = w.Write([]byte(body))
			})}}
			deps := BaseDeps{GQLClient: githubv4.NewClient(client)}
			request := createMCPRequest(tc.args)
			tool := DisablePullRequestAutoMerge(translations.NullTranslationHelper)
			result, err := tool.Handler(deps)(
				ContextWithDeps(context.Background(), deps), &request,
			)
			require.NoError(t, err)
			assert.Equal(t, tc.wantCalls, calls)
			if tc.wantError != "" {
				require.True(t, result.IsError)
				assert.Contains(t, getErrorResult(t, result).Text, tc.wantError)
			} else {
				require.False(t, result.IsError)
				assert.Equal(t, "pull request auto-merge disabled", getTextResult(t, result).Text)
			}
		})
	}
}

func TestDisablePullRequestAutoMergeFeatureGate(t *testing.T) {
	tool := DisablePullRequestAutoMerge(translations.NullTranslationHelper)
	flag := inventory.FeatureFlag(FeatureFlagPullRequestsGranular)
	assert.False(t, tool.FeatureRule.Enabled(func(inventory.FeatureFlag) bool { return false }))
	assert.True(t, tool.FeatureRule.Enabled(func(f inventory.FeatureFlag) bool { return f == flag }))
}
