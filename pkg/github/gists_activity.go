package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	ghErrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/ifc"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/sanitize"
	"github.com/github/github-mcp-server/v2/pkg/scopes"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ListGistActivityInput selects a page of one gist's revisions, forks or comments.
type ListGistActivityInput struct {
	GistID  string `json:"gist_id"`
	Page    *int   `json:"page,omitempty"`
	PerPage *int   `json:"perPage,omitempty"`
}

// MinimalGistCommit is the trimmed output type for a gist revision.
type MinimalGistCommit struct {
	Version     string `json:"version"`
	Author      string `json:"author,omitempty"`
	CommittedAt string `json:"committed_at,omitempty"`
	Additions   int    `json:"additions"`
	Deletions   int    `json:"deletions"`
}

// MinimalGistFork is the trimmed output type for a fork of a gist.
type MinimalGistFork struct {
	ID        string `json:"id"`
	Owner     string `json:"owner,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// MinimalGistComment is the trimmed output type for a gist comment.
type MinimalGistComment struct {
	ID        int64  `json:"id"`
	Author    string `json:"author,omitempty"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at,omitempty"`
}

// ListGistCommits creates a tool to list the revisions of a gist.
func ListGistCommits(t translations.TranslationHelperFunc) inventory.ServerTool {
	return listGistActivity(
		mcp.Tool{
			Name:        "list_gist_commits",
			Description: t("TOOL_LIST_GIST_COMMITS_DESCRIPTION", "List the revisions of a gist, newest first"),
			Annotations: &mcp.ToolAnnotations{
				Title:        t("TOOL_LIST_GIST_COMMITS_USER_TITLE", "List gist revisions"),
				ReadOnlyHint: true,
			},
		},
		"failed to list gist commits",
		func(client *github.Client) gistActivityLister[*github.GistCommit] {
			return client.Gists.ListCommits
		},
		func(commit *github.GistCommit) MinimalGistCommit {
			return MinimalGistCommit{
				Version:     commit.GetVersion(),
				Author:      commit.GetUser().GetLogin(),
				CommittedAt: formatGistTime(commit.CommittedAt),
				Additions:   commit.GetChangeStatus().GetAdditions(),
				Deletions:   commit.GetChangeStatus().GetDeletions(),
			}
		},
	)
}

// ListGistForks creates a tool to list the forks of a gist.
func ListGistForks(t translations.TranslationHelperFunc) inventory.ServerTool {
	return listGistActivity(
		mcp.Tool{
			Name:        "list_gist_forks",
			Description: t("TOOL_LIST_GIST_FORKS_DESCRIPTION", "List the forks of a gist, oldest first"),
			Annotations: &mcp.ToolAnnotations{
				Title:        t("TOOL_LIST_GIST_FORKS_USER_TITLE", "List gist forks"),
				ReadOnlyHint: true,
			},
		},
		"failed to list gist forks",
		func(client *github.Client) gistActivityLister[*github.GistFork] {
			return client.Gists.ListForks
		},
		func(fork *github.GistFork) MinimalGistFork {
			return MinimalGistFork{
				ID:        fork.GetID(),
				Owner:     fork.GetUser().GetLogin(),
				CreatedAt: formatGistTime(fork.CreatedAt),
				UpdatedAt: formatGistTime(fork.UpdatedAt),
			}
		},
	)
}

// ListGistComments creates a tool to list the comments on a gist.
func ListGistComments(t translations.TranslationHelperFunc) inventory.ServerTool {
	return listGistActivity(
		mcp.Tool{
			Name:        "list_gist_comments",
			Description: t("TOOL_LIST_GIST_COMMENTS_DESCRIPTION", "List the comments on a gist, oldest first"),
			Annotations: &mcp.ToolAnnotations{
				Title:        t("TOOL_LIST_GIST_COMMENTS_USER_TITLE", "List gist comments"),
				ReadOnlyHint: true,
			},
		},
		"failed to list gist comments",
		func(client *github.Client) gistActivityLister[*github.GistComment] {
			return client.Gists.ListComments
		},
		func(comment *github.GistComment) MinimalGistComment {
			return MinimalGistComment{
				ID:        comment.GetID(),
				Author:    comment.GetUser().GetLogin(),
				Body:      sanitize.Content(comment.GetBody()),
				CreatedAt: formatGistTime(comment.CreatedAt),
			}
		},
	)
}

type gistActivityLister[Item any] func(ctx context.Context, gistID string, opts *github.ListOptions) ([]Item, *github.Response, error)

// listGistActivity builds a paginated, read-only tool over one of a gist's
// activity lists, converting each row to its minimal output.
func listGistActivity[Item comparable, Out any](tool mcp.Tool, failure string, lister func(*github.Client) gistActivityLister[Item], convert func(Item) Out) inventory.ServerTool {
	tool.InputSchema = WithPagination(&jsonschema.Schema{
		Type:       "object",
		Properties: map[string]*jsonschema.Schema{"gist_id": {Type: "string", Description: "The ID of the gist"}},
		Required:   []string{"gist_id"},
	})
	return NewTool[ListGistActivityInput, []Out](
		ToolsetMetadataGists,
		tool,
		scopes.NoScopes(),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, input ListGistActivityInput) (*mcp.CallToolResult, []Out, error) {
			if !gistIDPattern.MatchString(input.GistID) {
				return utils.NewToolResultError("gist_id must be a hexadecimal gist ID"), nil, nil
			}
			pagination := repositoryPagination(input.Page, input.PerPage)
			opts := &github.ListOptions{Page: pagination.Page, PerPage: pagination.PerPage}

			client, err := deps.GetClient(ctx)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get GitHub client: %w", err)
			}

			rows, resp, err := lister(client)(ctx, input.GistID, opts)
			if resp != nil {
				defer func() { _ = resp.Body.Close() }()
			}
			if err != nil {
				return ghErrors.NewGitHubAPIErrorResponse(ctx, failure, resp, err), nil, nil
			}
			if resp.StatusCode != http.StatusOK {
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					return nil, nil, fmt.Errorf("failed to read response body: %w", err)
				}
				return ghErrors.NewGitHubAPIStatusErrorResponse(ctx, failure, resp, body), nil, nil
			}

			var zero Item
			out := make([]Out, 0, len(rows))
			for _, row := range rows {
				if row != zero {
					out = append(out, convert(row))
				}
			}

			r, err := json.Marshal(out)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to marshal response: %w", err)
			}
			result := utils.NewToolResultText(string(r))
			result = attachStaticIFCLabel(ctx, deps, result, ifc.LabelGist())
			return result, out, nil
		},
		normalizeRepositoryArguments,
	)
}

func formatGistTime(at *github.Timestamp) string {
	if at == nil {
		return ""
	}
	return at.Format(time.RFC3339)
}
