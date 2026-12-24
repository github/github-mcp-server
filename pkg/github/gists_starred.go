package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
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

type ListStarredGistsInput struct {
	Page    *int `json:"page,omitempty"`
	PerPage *int `json:"perPage,omitempty"`
}

// MinimalGist is the trimmed output type for gist listings.
type MinimalGist struct {
	ID          string   `json:"id"`
	Description string   `json:"description,omitempty"`
	HTMLURL     string   `json:"html_url"`
	Owner       string   `json:"owner,omitempty"`
	Files       []string `json:"files,omitempty"`
	Comments    int      `json:"comments"`
	Public      bool     `json:"public"`
	CreatedAt   string   `json:"created_at,omitempty"`
	UpdatedAt   string   `json:"updated_at,omitempty"`
}

func convertToMinimalGist(gist *github.Gist) MinimalGist {
	minimal := MinimalGist{
		ID:          gist.GetID(),
		Description: sanitize.Content(gist.GetDescription()),
		HTMLURL:     gist.GetHTMLURL(),
		Owner:       gist.GetOwner().GetLogin(),
		Comments:    gist.GetComments(),
		Public:      gist.GetPublic(),
	}
	for name := range gist.Files {
		minimal.Files = append(minimal.Files, sanitize.Content(string(name)))
	}
	slices.Sort(minimal.Files)
	if gist.CreatedAt != nil {
		minimal.CreatedAt = gist.CreatedAt.Format(time.RFC3339)
	}
	if gist.UpdatedAt != nil {
		minimal.UpdatedAt = gist.UpdatedAt.Format(time.RFC3339)
	}
	return minimal
}

// ListStarredGists creates a tool to list the authenticated user's starred gists.
func ListStarredGists(t translations.TranslationHelperFunc) inventory.ServerTool {
	return NewTool[ListStarredGistsInput, []MinimalGist](
		ToolsetMetadataStargazers,
		mcp.Tool{
			Name:        "list_starred_gists",
			Description: t("TOOL_LIST_STARRED_GISTS_DESCRIPTION", "List the authenticated user's starred gists"),
			Annotations: &mcp.ToolAnnotations{
				Title:        t("TOOL_LIST_STARRED_GISTS_USER_TITLE", "List starred gists"),
				ReadOnlyHint: true,
			},
			InputSchema: WithPagination(&jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{}}),
		},
		scopes.NoScopes(),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, input ListStarredGistsInput) (*mcp.CallToolResult, []MinimalGist, error) {
			pagination := repositoryPagination(input.Page, input.PerPage)
			opts := &github.GistListOptions{
				Page:    pagination.Page,
				PerPage: pagination.PerPage,
			}

			client, err := deps.GetClient(ctx)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get GitHub client: %w", err)
			}

			gists, resp, err := client.Gists.ListStarred(ctx, opts)
			if resp != nil {
				defer func() { _ = resp.Body.Close() }()
			}
			if err != nil {
				return ghErrors.NewGitHubAPIErrorResponse(ctx, "failed to list starred gists", resp, err), nil, nil
			}
			if resp.StatusCode != http.StatusOK {
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					return nil, nil, fmt.Errorf("failed to read response body: %w", err)
				}
				return ghErrors.NewGitHubAPIStatusErrorResponse(ctx, "failed to list starred gists", resp, body), nil, nil
			}

			minimalGists := make([]MinimalGist, 0, len(gists))
			for _, gist := range gists {
				if gist != nil {
					minimalGists = append(minimalGists, convertToMinimalGist(gist))
				}
			}

			r, err := json.Marshal(minimalGists)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to marshal starred gists: %w", err)
			}
			result := utils.NewToolResultText(string(r))
			result = attachStaticIFCLabel(ctx, deps, result, ifc.LabelGistList())
			return result, minimalGists, nil
		},
		normalizeRepositoryArguments,
	)
}
