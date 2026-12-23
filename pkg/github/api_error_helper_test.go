package github

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	ghErrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_RESTAPIFailuresUseGitHubAPIErrorResponse(t *testing.T) {
	tools := []struct {
		name      string
		tool      inventory.ServerTool
		endpoint  EndpointPattern
		args      map[string]any
		errPrefix string
	}{
		{
			name:      "list_tags (control)",
			tool:      ListTags(translations.NullTranslationHelper),
			endpoint:  GetReposTagsByOwnerByRepo,
			args:      map[string]any{"owner": "owner", "repo": "repo"},
			errPrefix: "failed to list tags",
		},
		{
			name:      "list_releases",
			tool:      ListReleases(translations.NullTranslationHelper),
			endpoint:  GetReposReleasesByOwnerByRepo,
			args:      map[string]any{"owner": "owner", "repo": "repo"},
			errPrefix: "failed to list releases",
		},
		{
			name:      "get_latest_release",
			tool:      GetLatestRelease(translations.NullTranslationHelper),
			endpoint:  GetReposReleasesLatestByOwnerByRepo,
			args:      map[string]any{"owner": "owner", "repo": "repo"},
			errPrefix: "failed to get latest release",
		},
		{
			name:      "list_global_security_advisories",
			tool:      ListGlobalSecurityAdvisories(translations.NullTranslationHelper),
			endpoint:  GetAdvisories,
			args:      map[string]any{},
			errPrefix: "failed to list global security advisories",
		},
		{
			name:      "list_repository_security_advisories",
			tool:      ListRepositorySecurityAdvisories(translations.NullTranslationHelper),
			endpoint:  GetReposSecurityAdvisoriesByOwnerByRepo,
			args:      map[string]any{"owner": "owner", "repo": "repo"},
			errPrefix: "failed to list repository security advisories",
		},
		{
			name:      "get_global_security_advisory",
			tool:      GetGlobalSecurityAdvisory(translations.NullTranslationHelper),
			endpoint:  GetAdvisoriesByGhsaID,
			args:      map[string]any{"ghsaId": "GHSA-xxxx-xxxx-xxxx"},
			errPrefix: "failed to get advisory",
		},
		{
			name:      "list_org_repository_security_advisories",
			tool:      ListOrgRepositorySecurityAdvisories(translations.NullTranslationHelper),
			endpoint:  GetOrgsSecurityAdvisoriesByOrg,
			args:      map[string]any{"org": "org"},
			errPrefix: "failed to list organization repository security advisories",
		},
		{
			name:      "search_issues",
			tool:      SearchIssues(translations.NullTranslationHelper),
			endpoint:  GetSearchIssues,
			args:      map[string]any{"query": "bug"},
			errPrefix: "failed to search issues",
		},
		{
			name:      "search_pull_requests",
			tool:      SearchPullRequests(translations.NullTranslationHelper),
			endpoint:  GetSearchIssues,
			args:      map[string]any{"query": "bug"},
			errPrefix: "failed to search pull requests",
		},
		{
			name:      "list_issue_types",
			tool:      ListIssueTypes(translations.NullTranslationHelper),
			endpoint:  GetOrgsIssueTypesByOrg,
			args:      map[string]any{"owner": "org"},
			errPrefix: "failed to list issue types",
		},
	}

	failures := []struct {
		name         string
		handler      http.HandlerFunc
		expectedText string
	}{
		{
			name: "not found",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message": "Not Found"}`))
			},
			expectedText: "Not Found",
		},
		{
			name: "primary rate limit",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-RateLimit-Limit", "60")
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message": "API rate limit exceeded"}`))
			},
			expectedText: "GitHub API rate limit exceeded. Retry after",
		},
	}

	for _, tc := range tools {
		t.Run(tc.name, func(t *testing.T) {
			assert.NotEmpty(t, tc.tool.Tool.Name)
			require.True(t, tc.tool.Tool.Annotations.ReadOnlyHint)

			for _, failure := range failures {
				t.Run(failure.name, func(t *testing.T) {
					deps := BaseDeps{
						Client: mustNewGHClient(t, NewMockedHTTPClient(
							WithRequestMatchHandler(tc.endpoint, failure.handler),
						)),
					}
					ctx := ghErrors.ContextWithGitHubErrors(context.Background())
					ctx = ContextWithDeps(ctx, deps)
					request := createMCPRequest(tc.args)

					result, err := tc.tool.Handler(deps)(ctx, &request)

					require.NoError(t, err, "API failure must be a tool error result, not a handler error")
					require.NotNil(t, result)
					require.True(t, result.IsError)
					text := getErrorResult(t, result).Text
					assert.Contains(t, text, tc.errPrefix)
					assert.Contains(t, text, failure.expectedText)

					recorded, err := ghErrors.GetGitHubAPIErrors(ctx)
					require.NoError(t, err)
					require.Len(t, recorded, 1, "GitHubAPIError must be recorded in context")
					assert.Equal(t, tc.errPrefix, recorded[0].Message)
					require.NotNil(t, recorded[0].Response)
				})
			}
		})
	}
}
