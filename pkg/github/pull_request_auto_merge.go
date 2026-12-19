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
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/shurcooL/githubv4"
)

type EnablePullRequestAutoMergeInput struct {
	Owner           string  `json:"owner"`
	Repo            string  `json:"repo"`
	PullNumber      int     `json:"pull_number"`
	CommitTitle     *string `json:"commit_title,omitempty"`
	CommitMessage   *string `json:"commit_message,omitempty"`
	MergeMethod     *string `json:"merge_method,omitempty"`
	ExpectedHeadSHA *string `json:"expected_head_sha,omitempty"`
}

// EnablePullRequestAutoMerge creates a tool to enable auto-merge for a pull request.
func EnablePullRequestAutoMerge(t translations.TranslationHelperFunc) inventory.ServerTool {
	st := NewTool[EnablePullRequestAutoMergeInput, *RepositoryMessageOutput](
		ToolsetMetadataPullRequests,
		mcp.Tool{
			Name:         "enable_pull_request_auto_merge",
			Description:  t("TOOL_ENABLE_PULL_REQUEST_AUTO_MERGE_DESCRIPTION", "Enable auto-merge for a pull request that cannot be merged immediately because merge requirements are pending. GitHub merges it once those requirements are met. Returns an error if auto-merge is not enabled for the repository."),
			OutputSchema: pullRequestOutputSchema[RepositoryMessageOutput](),
			Annotations: &mcp.ToolAnnotations{
				Title:        t("TOOL_ENABLE_PULL_REQUEST_AUTO_MERGE_USER_TITLE", "Enable Pull Request Auto-Merge"),
				ReadOnlyHint: false,
			},
			InputSchema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"owner": {
						Type:        "string",
						Description: "Repository owner",
					},
					"repo": {
						Type:        "string",
						Description: "Repository name",
					},
					"pull_number": {
						Type:        "number",
						Description: "Pull request number",
					},
					"commit_title": {
						Type:        "string",
						Description: "Title for merge commit",
					},
					"commit_message": {
						Type:        "string",
						Description: "Extra detail for merge commit",
					},
					"merge_method": {
						Type:        "string",
						Description: "Merge method. Defaults to merge when omitted.",
						Enum:        []any{"merge", "squash", "rebase"},
					},
					"expected_head_sha": {
						Type:        "string",
						Description: "The expected SHA of the pull request's HEAD ref",
					},
				},
				Required: []string{"owner", "repo", "pull_number"},
			},
		},
		scopes.RequireAll(scopes.Repo),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, input EnablePullRequestAutoMergeInput) (*mcp.CallToolResult, *RepositoryMessageOutput, error) {
			if input.PullNumber < 1 || input.PullNumber > math.MaxInt32 {
				return utils.NewToolResultError("pull_number must be a positive 32-bit integer"), nil, nil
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
		normalizePullRequestArguments("auto_merge"),
	)
	st.FeatureRule = pullRequestsGranularFeatureRule
	return st
}

type DisablePullRequestAutoMergeInput struct {
	Owner      string `json:"owner"`
	Repo       string `json:"repo"`
	PullNumber int    `json:"pull_number"`
}

// DisablePullRequestAutoMerge creates a tool to disable auto-merge for a pull request.
func DisablePullRequestAutoMerge(t translations.TranslationHelperFunc) inventory.ServerTool {
	st := NewTool[DisablePullRequestAutoMergeInput, *RepositoryMessageOutput](
		ToolsetMetadataPullRequests,
		mcp.Tool{
			Name:         "disable_pull_request_auto_merge",
			Description:  t("TOOL_DISABLE_PULL_REQUEST_AUTO_MERGE_DESCRIPTION", "Disable auto-merge for a pull request so it no longer merges automatically when merge requirements are met. Returns an error if auto-merge is not enabled for the repository or pull request."),
			OutputSchema: pullRequestOutputSchema[RepositoryMessageOutput](),
			Annotations: &mcp.ToolAnnotations{
				Title:        t("TOOL_DISABLE_PULL_REQUEST_AUTO_MERGE_USER_TITLE", "Disable Pull Request Auto-Merge"),
				ReadOnlyHint: false,
			},
			InputSchema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"owner": {
						Type:        "string",
						Description: "Repository owner",
					},
					"repo": {
						Type:        "string",
						Description: "Repository name",
					},
					"pull_number": {
						Type:        "number",
						Description: "Pull request number",
					},
				},
				Required: []string{"owner", "repo", "pull_number"},
			},
		},
		scopes.RequireAll(scopes.Repo),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, input DisablePullRequestAutoMergeInput) (*mcp.CallToolResult, *RepositoryMessageOutput, error) {
			if input.PullNumber < 1 || input.PullNumber > math.MaxInt32 {
				return utils.NewToolResultError("pull_number must be a positive 32-bit integer"), nil, nil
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
			mutationInput := githubv4.DisablePullRequestAutoMergeInput{
				PullRequestID: id,
			}
			var mutation struct {
				DisablePullRequestAutoMerge struct {
					PullRequest struct {
						ID githubv4.ID
					}
				} `graphql:"disablePullRequestAutoMerge(input: $input)"`
			}
			if err := client.Mutate(ctx, &mutation, mutationInput, nil); err != nil {
				return ghErrors.NewGitHubGraphQLErrorResponse(ctx, "failed to disable pull request auto-merge", err), nil, nil
			}
			if mutation.DisablePullRequestAutoMerge.PullRequest.ID == nil || mutation.DisablePullRequestAutoMerge.PullRequest.ID == "" {
				return utils.NewToolResultError("GitHub did not return a pull request after disabling auto-merge"), nil, nil
			}
			return pullRequestMessageResult(utils.NewToolResultText("pull request auto-merge disabled"), nil)
		},
		normalizePullRequestArguments("auto_merge"),
	)
	st.FeatureRule = pullRequestsGranularFeatureRule
	return st
}
