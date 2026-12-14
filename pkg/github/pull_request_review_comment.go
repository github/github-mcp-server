package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

	ghErrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/scopes"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type CreatePullRequestReviewCommentInput struct {
	Owner       string  `json:"owner"`
	Repo        string  `json:"repo"`
	PullNumber  int     `json:"pull_number"`
	Body        string  `json:"body"`
	Path        string  `json:"path"`
	CommitID    *string `json:"commit_id,omitempty"`
	SubjectType *string `json:"subject_type,omitempty"`
	Line        *int    `json:"line,omitempty"`
	Side        *string `json:"side,omitempty"`
	StartLine   *int    `json:"start_line,omitempty"`
	StartSide   *string `json:"start_side,omitempty"`
}

// createPullRequestReviewCommentRequest is the REST request body for
// POST /repos/{owner}/{repo}/pulls/{pull_number}/comments.
type createPullRequestReviewCommentRequest struct {
	Body        string  `json:"body"`
	CommitID    string  `json:"commit_id"`
	Path        string  `json:"path"`
	SubjectType string  `json:"subject_type"`
	Line        *int    `json:"line,omitempty"`
	Side        *string `json:"side,omitempty"`
	StartLine   *int    `json:"start_line,omitempty"`
	StartSide   *string `json:"start_side,omitempty"`
}

// CreatePullRequestReviewComment creates a tool that posts a single inline
// review comment on a pull request, without a pending review.
func CreatePullRequestReviewComment(t translations.TranslationHelperFunc) inventory.ServerTool {
	return NewTool[CreatePullRequestReviewCommentInput, *PullRequestMutationReference](
		ToolsetMetadataPullRequests,
		mcp.Tool{
			Name: "create_pull_request_review_comment",
			Description: t("TOOL_CREATE_PULL_REQUEST_REVIEW_COMMENT_DESCRIPTION",
				"Post a single inline review comment on a line, a range of lines, or a file of a pull request. "+
					"The comment is published immediately, like \"Add single comment\" in the GitHub UI. "+
					"It does not create or need a pending review. "+
					"To group several comments into one review with a verdict, use a pending review instead."),
			OutputSchema: pullRequestOutputSchema[PullRequestMutationReference](),
			Annotations: &mcp.ToolAnnotations{
				Title:        t("TOOL_CREATE_PULL_REQUEST_REVIEW_COMMENT_USER_TITLE", "Create Pull Request Review Comment"),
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
					"body": {
						Type:        "string",
						Description: "The text of the review comment",
					},
					"path": {
						Type:        "string",
						Description: "The relative path to the file to comment on",
					},
					"commit_id": {
						Type:        "string",
						Description: "SHA of the commit to comment on. Defaults to the head commit of the pull request.",
					},
					"subject_type": {
						Type:        "string",
						Description: "The level at which the comment is targeted. Defaults to line. Use file to comment on the whole file; line, side, start_line and start_side are then not allowed.",
						Enum:        []any{"line", "file"},
					},
					"line": {
						Type:        "number",
						Description: "The line of the blob in the pull request diff that the comment applies to. For multi-line comments, the last line of the range. Required when subject_type is line.",
						Minimum:     new(1.0),
					},
					"side": {
						Type:        "string",
						Description: "The side of the diff to comment on. LEFT indicates the previous state, RIGHT indicates the new state",
						Enum:        []any{"LEFT", "RIGHT"},
					},
					"start_line": {
						Type:        "number",
						Description: "For multi-line comments, the first line of the range that the comment applies to",
						Minimum:     new(1.0),
					},
					"start_side": {
						Type:        "string",
						Description: "For multi-line comments, the starting side of the diff that the comment applies to. LEFT indicates the previous state, RIGHT indicates the new state",
						Enum:        []any{"LEFT", "RIGHT"},
					},
				},
				Required: []string{"owner", "repo", "pull_number", "body", "path"},
			},
		},
		scopes.RequireAll(scopes.Repo),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, input CreatePullRequestReviewCommentInput) (*mcp.CallToolResult, *PullRequestMutationReference, error) {
			request, errMessage := buildPullRequestReviewCommentRequest(input)
			if errMessage != "" {
				return utils.NewToolResultError(errMessage), nil, nil
			}

			client, err := deps.GetClient(ctx)
			if err != nil {
				return utils.NewToolResultErrorFromErr("failed to get GitHub client", err), nil, nil
			}

			if request.CommitID == "" {
				pr, resp, err := client.PullRequests.Get(ctx, input.Owner, input.Repo, input.PullNumber)
				if err != nil {
					return ghErrors.NewGitHubAPIErrorResponse(ctx, "failed to get pull request head commit", resp, err), nil, nil
				}
				_ = resp.Body.Close()
				request.CommitID = pr.GetHead().GetSHA()
				if request.CommitID == "" {
					return utils.NewToolResultError("failed to get pull request head commit: GitHub returned no head SHA"), nil, nil
				}
			}

			path := fmt.Sprintf("repos/%s/%s/pulls/%d/comments", url.PathEscape(input.Owner), url.PathEscape(input.Repo), input.PullNumber)
			req, err := client.NewRequest(ctx, http.MethodPost, path, request)
			if err != nil {
				return utils.NewToolResultErrorFromErr("failed to create pull request review comment request", err), nil, nil
			}
			var comment struct {
				ID      int64  `json:"id"`
				HTMLURL string `json:"html_url"`
			}
			resp, err := client.Do(req, &comment)
			if err != nil {
				return ghErrors.NewGitHubAPIErrorResponse(ctx, "failed to create pull request review comment", resp, err), nil, nil
			}
			defer func() { _ = resp.Body.Close() }()

			if resp.StatusCode != http.StatusCreated {
				bodyBytes, err := io.ReadAll(resp.Body)
				if err != nil {
					return utils.NewToolResultErrorFromErr("failed to read response body", err), nil, nil
				}
				return ghErrors.NewGitHubAPIStatusErrorResponse(ctx, "failed to create pull request review comment", resp, bodyBytes), nil, nil
			}

			minimal := MinimalResponse{
				ID:  fmt.Sprintf("%d", comment.ID),
				URL: comment.HTMLURL,
			}
			r, err := json.Marshal(minimal)
			if err != nil {
				return utils.NewToolResultErrorFromErr("failed to marshal response", err), nil, nil
			}
			return utils.NewToolResultText(string(r)), pullRequestMutationReference(minimal), nil
		},
		normalizePullRequestArguments("review_comment"),
	)
}

// buildPullRequestReviewCommentRequest checks how the comment is anchored and
// returns the REST request body, or a message that explains the problem.
func buildPullRequestReviewCommentRequest(input CreatePullRequestReviewCommentInput) (createPullRequestReviewCommentRequest, string) {
	request := createPullRequestReviewCommentRequest{
		Body:        input.Body,
		Path:        input.Path,
		SubjectType: "line",
		Line:        input.Line,
		Side:        input.Side,
		StartLine:   input.StartLine,
		StartSide:   input.StartSide,
	}
	if input.PullNumber < 1 {
		return request, "pull_number must be greater than 0"
	}
	if input.CommitID != nil {
		request.CommitID = *input.CommitID
	}
	if input.SubjectType != nil {
		request.SubjectType = *input.SubjectType
	}

	switch request.SubjectType {
	case "file":
		if input.Line != nil || input.Side != nil || input.StartLine != nil || input.StartSide != nil {
			return request, "line, side, start_line and start_side are not allowed when subject_type is file"
		}
	case "line":
		if input.Line == nil {
			return request, "missing required parameter: line (required when subject_type is line)"
		}
		if *input.Line < 1 {
			return request, "line must be greater than 0"
		}
		if input.StartLine != nil && *input.StartLine < 1 {
			return request, "start_line must be greater than 0"
		}
		if input.StartSide != nil && input.StartLine == nil {
			return request, "start_side requires start_line"
		}
		if input.StartLine != nil && input.StartSide == nil {
			return request, "start_line requires start_side"
		}
	default:
		return request, "subject_type must be line or file"
	}
	return request, ""
}
