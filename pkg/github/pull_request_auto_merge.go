package github

import (
	"context"
	"math"
	"strings"

	ghErrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/scopes"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/shurcooL/githubv4"
)

// EnablePullRequestAutoMerge creates a tool to enable auto-merge for a pull request.
func EnablePullRequestAutoMerge(t translations.TranslationHelperFunc) inventory.ServerTool {
	st := NewTool[MergePullRequestInput, *RepositoryMessageOutput](
		ToolsetMetadataPullRequests,
		mcp.Tool{
			Name:         "enable_pull_request_auto_merge",
			Description:  t("TOOL_ENABLE_PULL_REQUEST_AUTO_MERGE_DESCRIPTION", "Enable auto-merge for a pull request that cannot be merged immediately because merge requirements are pending. GitHub merges it once those requirements are met. If merge_method is omitted, GitHub defaults to merge."),
			InputSchema:  mergePullRequestInputSchema(),
			OutputSchema: pullRequestOutputSchema[RepositoryMessageOutput](),
			Annotations: &mcp.ToolAnnotations{
				Title:        t("TOOL_ENABLE_PULL_REQUEST_AUTO_MERGE_USER_TITLE", "Enable pull request auto-merge"),
				ReadOnlyHint: false,
			},
		},
		scopes.RequireAll(scopes.Repo),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, input MergePullRequestInput) (*mcp.CallToolResult, *RepositoryMessageOutput, error) {
			if input.PullNumber < 1 || input.PullNumber > math.MaxInt32 {
				return utils.NewToolResultError("pullNumber must be a positive 32-bit integer"), nil, nil
			}
			mutationInput := githubv4.EnablePullRequestAutoMergeInput{}
			if input.MergeMethod != nil {
				switch *input.MergeMethod {
				case "merge", "squash", "rebase":
					method := githubv4.PullRequestMergeMethod(strings.ToUpper(*input.MergeMethod))
					mutationInput.MergeMethod = &method
				default:
					return utils.NewToolResultError("merge_method must be merge, squash, or rebase"), nil, nil
				}
			}
			if input.CommitTitle != nil {
				title := githubv4.String(*input.CommitTitle)
				mutationInput.CommitHeadline = &title
			}
			if input.CommitMessage != nil {
				message := githubv4.String(*input.CommitMessage)
				mutationInput.CommitBody = &message
			}
			if input.ExpectedHeadSHA != nil {
				sha := githubv4.GitObjectID(*input.ExpectedHeadSHA)
				mutationInput.ExpectedHeadOid = &sha
			}

			client, err := deps.GetGQLClient(ctx)
			if err != nil {
				return utils.NewToolResultErrorFromErr("failed to get GitHub GraphQL client", err), nil, nil
			}
			id, err := resolvePullRequestNodeID(ctx, client, input.Owner, input.Repo, input.PullNumber)
			if err != nil {
				return ghErrors.NewGitHubGraphQLErrorResponse(ctx, "failed to get pull request", err), nil, nil
			}
			if id == nil || id == "" {
				return utils.NewToolResultError("pull request not found"), nil, nil
			}
			mutationInput.PullRequestID = id
			var mutation struct {
				EnablePullRequestAutoMerge struct {
					PullRequest struct {
						ID githubv4.ID
					}
				} `graphql:"enablePullRequestAutoMerge(input: $input)"`
			}
			if err := client.Mutate(ctx, &mutation, mutationInput, nil); err != nil {
				return ghErrors.NewGitHubGraphQLErrorResponse(ctx, "failed to enable pull request auto-merge", err), nil, nil
			}
			if mutation.EnablePullRequestAutoMerge.PullRequest.ID == nil || mutation.EnablePullRequestAutoMerge.PullRequest.ID == "" {
				return utils.NewToolResultError("GitHub did not return a pull request after enabling auto-merge"), nil, nil
			}
			return pullRequestMessageResult(utils.NewToolResultText("pull request auto-merge enabled"), nil)
		},
		normalizePullRequestArguments("merge"),
	)
	st.FeatureRule = pullRequestsGranularFeatureRule
	return st
}
