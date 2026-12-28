package github

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	ghErrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/ifc"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/scopes"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
)

// maxBatchReviewThreadsPullRequests bounds how many pull requests one batch
// review-threads call may fetch. Each pull request costs one GraphQL query,
// so the cap keeps a single call from fanning out without limit.
const maxBatchReviewThreadsPullRequests = 20

// defaultBatchReviewThreadsPerPage matches the per-PR default of the
// get_review_comments method of pull_request_read.
const defaultBatchReviewThreadsPerPage = 30

type GetPullRequestReviewThreadsBatchInput struct {
	Owner             string            `json:"owner"`
	Repo              string            `json:"repo"`
	PullNumbers       []int             `json:"pull_numbers"`
	PerPage           *int              `json:"perPage,omitempty"`
	AfterByPullNumber map[string]string `json:"after_by_pull_number,omitempty"`
}

// PullRequestReviewThreadsBatchEntry is the per-pull-request result of a
// batch review-threads call: either the same payload the single-PR
// get_review_comments method returns, or an error for that pull request
// alone (for example when it does not exist).
type PullRequestReviewThreadsBatchEntry struct {
	ReviewThreads []MinimalReviewThread `json:"review_threads,omitzero"`
	TotalCount    *int                  `json:"totalCount,omitempty"`
	PageInfo      *MinimalPageInfo      `json:"pageInfo,omitempty"`
	Error         string                `json:"error,omitempty"`
}

// GetPullRequestReviewThreadsBatchOutput keys each result by pull request
// number (as a string, per JSON object keys).
type GetPullRequestReviewThreadsBatchOutput struct {
	Results map[string]PullRequestReviewThreadsBatchEntry `json:"results"`
}

// GetPullRequestReviewThreadsBatch creates a tool that fetches review
// threads for an explicit list of pull requests in one call, instead of one
// pull_request_read get_review_comments call per pull request.
func GetPullRequestReviewThreadsBatch(t translations.TranslationHelperFunc) inventory.ServerTool {
	schema := &jsonschema.Schema{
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
			"pull_numbers": {
				Type:        "array",
				Description: fmt.Sprintf("Explicit list of pull request numbers to fetch review threads for. At most %d pull requests per call; duplicates are fetched once. Results are keyed by pull request number. If a pull request does not exist or cannot be read, its entry contains an error and the remaining pull requests still return their threads (partial success).", maxBatchReviewThreadsPullRequests),
				MinItems:    new(1),
				MaxItems:    new(maxBatchReviewThreadsPullRequests),
				Items: &jsonschema.Schema{
					Type:    "integer",
					Minimum: new(1.0),
				},
			},
			"perPage": {
				Type:        "integer",
				Description: "Number of review threads to return per pull request (default 30, maximum 100), consistent with the get_review_comments method of pull_request_read.",
				Minimum:     new(1.0),
				Maximum:     new(100.0),
			},
			"after_by_pull_number": {
				Type:                 "object",
				Description:          "Optional pagination cursors keyed by pull request number (as a string). Pass the endCursor from a pull request's previous pageInfo to fetch its next page; pull requests without an entry start from their first page.",
				AdditionalProperties: &jsonschema.Schema{Type: "string"},
			},
		},
		Required: []string{"owner", "repo", "pull_numbers"},
	}

	return NewTool[GetPullRequestReviewThreadsBatchInput, *GetPullRequestReviewThreadsBatchOutput](
		ToolsetMetadataPullRequests,
		mcp.Tool{
			Name:        "get_pull_request_review_threads_batch",
			Description: t("TOOL_GET_PULL_REQUEST_REVIEW_THREADS_BATCH_DESCRIPTION", "Get review threads for multiple pull requests in a GitHub repository in one call. Takes an explicit list of pull request numbers (maximum 20) and returns the same structured review threads as pull_request_read with method get_review_comments for each, keyed by pull request number. A pull request that does not exist or cannot be read gets an error entry without failing the rest of the batch."),
			Annotations: &mcp.ToolAnnotations{
				Title:        t("TOOL_GET_PULL_REQUEST_REVIEW_THREADS_BATCH_USER_TITLE", "Get review threads for multiple pull requests"),
				ReadOnlyHint: true,
			},
			InputSchema: schema,
		},
		scopes.PublicRead(scopes.Repo),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, input GetPullRequestReviewThreadsBatchInput) (*mcp.CallToolResult, *GetPullRequestReviewThreadsBatchOutput, error) {
			if input.Owner == "" {
				return utils.NewToolResultError("missing required parameter: owner"), nil, nil
			}
			if input.Repo == "" {
				return utils.NewToolResultError("missing required parameter: repo"), nil, nil
			}
			if len(input.PullNumbers) == 0 {
				return utils.NewToolResultError("missing required parameter: pull_numbers"), nil, nil
			}
			if len(input.PullNumbers) > maxBatchReviewThreadsPullRequests {
				return utils.NewToolResultError(fmt.Sprintf("pull_numbers accepts at most %d pull requests per call, got %d", maxBatchReviewThreadsPullRequests, len(input.PullNumbers))), nil, nil
			}
			perPage := defaultBatchReviewThreadsPerPage
			if input.PerPage != nil {
				perPage = *input.PerPage
			}
			if perPage < 1 || perPage > 100 {
				return utils.NewToolResultError(fmt.Sprintf("perPage must be between 1 and 100, got %d", perPage)), nil, nil
			}

			// Deduplicate while preserving first-seen order so a repeated
			// number costs one query and appears once in the results.
			seen := make(map[int]bool, len(input.PullNumbers))
			pullNumbers := make([]int, 0, len(input.PullNumbers))
			for _, pullNumber := range input.PullNumbers {
				if pullNumber < 1 || pullNumber > 2147483647 {
					return utils.NewToolResultError(fmt.Sprintf("pull_numbers must contain pull request numbers between 1 and 2147483647, got %d", pullNumber)), nil, nil
				}
				if !seen[pullNumber] {
					seen[pullNumber] = true
					pullNumbers = append(pullNumbers, pullNumber)
				}
			}

			gqlClient, err := deps.GetGQLClient(ctx)
			if err != nil {
				return utils.NewToolResultErrorFromErr("failed to get GitHub GQL client", err), nil, nil
			}
			client, err := deps.GetClient(ctx)
			if err != nil {
				return utils.NewToolResultErrorFromErr("failed to get GitHub client", err), nil, nil
			}

			results := make(map[string]PullRequestReviewThreadsBatchEntry, len(pullNumbers))
			for _, pullNumber := range pullNumbers {
				key := strconv.Itoa(pullNumber)
				pagination := CursorPaginationParams{
					PerPage: perPage,
					After:   input.AfterByPullNumber[key],
				}
				threads, err := fetchPullRequestReviewThreads(ctx, gqlClient, deps, input.Owner, input.Repo, pullNumber, pagination)
				if err != nil {
					if gqlErr, ok := errors.AsType[*reviewThreadsGraphQLError](err); ok {
						// Partial success: one missing or unreadable pull
						// request must not sink the rest of the batch.
						_, _ = ghErrors.NewGitHubGraphQLErrorToCtx(ctx, "failed to get pull request review threads", gqlErr.err)
						results[key] = PullRequestReviewThreadsBatchEntry{Error: gqlErr.Error()}
						continue
					}
					return nil, nil, err
				}
				totalCount := threads.TotalCount
				pageInfo := threads.PageInfo
				results[key] = PullRequestReviewThreadsBatchEntry{
					ReviewThreads: threads.ReviewThreads,
					TotalCount:    &totalCount,
					PageInfo:      &pageInfo,
				}
			}

			output := &GetPullRequestReviewThreadsBatchOutput{Results: results}
			result := MarshalledTextResult(output)
			// Review thread comments are user-authored (untrusted);
			// confidentiality follows repo visibility, as in pull_request_read.
			result = attachRepoVisibilityIFCLabel(ctx, deps, client, input.Owner, input.Repo, result, ifc.LabelRepoUserContent)
			return result, output, nil
		})
}
