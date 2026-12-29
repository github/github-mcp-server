package github

import (
	"context"
	"fmt"
	"io"
	"net/http"

	ghErrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/ifc"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/scopes"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ListMilestones creates a tool to list milestones in a GitHub repository.
func ListMilestones(t translations.TranslationHelperFunc) inventory.ServerTool {
	return NewTool[ListMilestonesInput, *ListMilestonesOutput](
		ToolsetMetadataIssues,
		mcp.Tool{
			Name:        "list_milestones",
			Description: t("TOOL_LIST_MILESTONES_DESCRIPTION", "List milestones in a GitHub repository. Each milestone includes its number, which is the value issue_write and update_issue_milestone expect. Results are paginated; the response includes `nextPage`, `prevPage`, `firstPage`, and `lastPage` fields. To get the next page, use the `nextPage` value as the `page` parameter."),
			Annotations: &mcp.ToolAnnotations{
				Title:        t("TOOL_LIST_MILESTONES_USER_TITLE", "List milestones"),
				ReadOnlyHint: true,
			},
			InputSchema: func() *jsonschema.Schema {
				schema := WithPagination(&jsonschema.Schema{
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
						"state": {
							Type:        "string",
							Description: "Filter by state. Default: 'open'",
							Enum:        []any{"open", "closed", "all"},
						},
						"sort": {
							Type:        "string",
							Description: "Sort by due date or completeness. Default: 'due_on'",
							Enum:        []any{"due_on", "completeness"},
						},
						"direction": {
							Type:        "string",
							Description: "Sort direction. Default: 'asc'",
							Enum:        []any{"asc", "desc"},
						},
					},
					Required: []string{"owner", "repo"},
				})
				schema.Properties["page"].Description = "Page number for pagination (default 1, min 1)"
				schema.Properties["perPage"].Description = "Results per page for pagination (default 30, min 1, max 100)"
				return schema
			}(),
			OutputSchema: issueOutputSchema[*ListMilestonesOutput](),
		},
		scopes.PublicRead(scopes.Repo),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, input ListMilestonesInput) (*mcp.CallToolResult, *ListMilestonesOutput, error) {
			owner := input.Owner
			if owner == "" {
				return utils.NewToolResultError("missing required parameter: owner"), nil, nil
			}
			repo := input.Repo
			if repo == "" {
				return utils.NewToolResultError("missing required parameter: repo"), nil, nil
			}
			pagination := repositoryPagination(input.Page, input.PerPage)

			client, err := deps.GetClient(ctx)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get GitHub client: %w", err)
			}

			opts := &github.MilestoneListOptions{
				State:     input.State,
				Sort:      input.Sort,
				Direction: input.Direction,
				Page:      pagination.Page,
				PerPage:   pagination.PerPage,
			}

			milestones, resp, err := client.Issues.ListMilestones(ctx, owner, repo, opts)
			if err != nil {
				return ghErrors.NewGitHubAPIErrorResponse(ctx, "failed to list milestones", resp, err), nil, nil
			}
			defer func() { _ = resp.Body.Close() }()

			if resp.StatusCode != http.StatusOK {
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					return nil, nil, fmt.Errorf("failed to read response body: %w", err)
				}
				return ghErrors.NewGitHubAPIStatusErrorResponse(ctx, "failed to list milestones", resp, body), nil, nil
			}

			items := make([]MinimalMilestone, 0, len(milestones))
			for _, milestone := range milestones {
				if milestone != nil {
					items = append(items, convertToMinimalMilestone(milestone))
				}
			}

			response := &ListMilestonesOutput{
				Items: items, NextPage: resp.NextPage, PrevPage: resp.PrevPage,
				FirstPage: resp.FirstPage, LastPage: resp.LastPage,
			}

			result := MarshalledTextResult(response)
			// Milestones are structural repo metadata maintained by collaborators
			// with triage access (trusted); confidentiality follows repo visibility.
			result = attachRepoVisibilityIFCLabelLazy(ctx, deps, owner, repo, result, ifc.LabelRepoMetadata)
			return result, response, nil
		},
		normalizeRepositoryArguments,
	)
}
