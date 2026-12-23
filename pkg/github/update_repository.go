package github

import (
	"context"
	"encoding/json"
	"fmt"

	ghErrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/scopes"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// UpdateRepositoryInput uses pointers so that omitted fields stay unchanged
// and an explicit empty value (such as "" or []) clears the field.
type UpdateRepositoryInput struct {
	Owner         string    `json:"owner"`
	Repo          string    `json:"repo"`
	Description   *string   `json:"description,omitempty"`
	Homepage      *string   `json:"homepage,omitempty"`
	Topics        *[]string `json:"topics,omitempty"`
	Visibility    *string   `json:"visibility,omitempty"`
	DefaultBranch *string   `json:"default_branch,omitempty"`
	Archived      *bool     `json:"archived,omitempty"`
	HasIssues     *bool     `json:"has_issues,omitempty"`
	HasWiki       *bool     `json:"has_wiki,omitempty"`
	HasProjects   *bool     `json:"has_projects,omitempty"`
}

// settingsPatch returns the PATCH /repos/{owner}/{repo} body, or nil when the
// input changes no repository settings.
func (input UpdateRepositoryInput) settingsPatch() *github.Repository {
	if input.Description == nil && input.Homepage == nil && input.Visibility == nil &&
		input.DefaultBranch == nil && input.Archived == nil &&
		input.HasIssues == nil && input.HasWiki == nil && input.HasProjects == nil {
		return nil
	}
	return &github.Repository{
		Description:   input.Description,
		Homepage:      input.Homepage,
		Visibility:    input.Visibility,
		DefaultBranch: input.DefaultBranch,
		Archived:      input.Archived,
		HasIssues:     input.HasIssues,
		HasWiki:       input.HasWiki,
		HasProjects:   input.HasProjects,
	}
}

// UpdateRepository creates a tool to update the settings and topics of a GitHub repository.
func UpdateRepository(t translations.TranslationHelperFunc) inventory.ServerTool {
	return NewTool[UpdateRepositoryInput, *MinimalResponse](
		ToolsetMetadataRepos,
		mcp.Tool{
			Name: "update_repository",
			Description: t("TOOL_UPDATE_REPOSITORY_DESCRIPTION",
				"Update the settings of a GitHub repository. Only the fields you provide are changed. "+
					"topics replaces all topics of the repository; send an empty list to remove them. "+
					"Changing visibility or archived has a large effect, so confirm these changes with the user first."),
			Annotations: &mcp.ToolAnnotations{
				Title:           t("TOOL_UPDATE_REPOSITORY_USER_TITLE", "Update repository"),
				ReadOnlyHint:    false,
				DestructiveHint: new(true),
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
					"description": {
						Type:        "string",
						Description: "Short description of the repository. An empty string clears it.",
					},
					"homepage": {
						Type:        "string",
						Description: "URL with more information about the repository. An empty string clears it.",
					},
					"topics": {
						Type:        "array",
						Items:       &jsonschema.Schema{Type: "string"},
						Description: "Topics for the repository. Replaces all existing topics. An empty list removes all topics.",
					},
					"visibility": {
						Type:        "string",
						Enum:        []any{"public", "private"},
						Description: "Repository visibility",
					},
					"default_branch": {
						Type:        "string",
						Description: "Name of an existing branch to make the default branch",
					},
					"archived": {
						Type:        "boolean",
						Description: "Set true to archive the repository (it becomes read-only) or false to unarchive it",
					},
					"has_issues": {
						Type:        "boolean",
						Description: "Enable or disable issues",
					},
					"has_wiki": {
						Type:        "boolean",
						Description: "Enable or disable the wiki",
					},
					"has_projects": {
						Type:        "boolean",
						Description: "Enable or disable projects",
					},
				},
				Required: []string{"owner", "repo"},
			},
		},
		scopes.RequireAll(scopes.Repo),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, input UpdateRepositoryInput) (*mcp.CallToolResult, *MinimalResponse, error) {
			if input.Owner == "" {
				return utils.NewToolResultError("missing required parameter: owner"), nil, nil
			}
			if input.Repo == "" {
				return utils.NewToolResultError("missing required parameter: repo"), nil, nil
			}
			if input.Visibility != nil && *input.Visibility != "public" && *input.Visibility != "private" {
				return utils.NewToolResultError("visibility must be public or private"), nil, nil
			}
			patch := input.settingsPatch()
			if patch == nil && input.Topics == nil {
				return utils.NewToolResultError("provide at least one field to update"), nil, nil
			}

			client, err := deps.GetClient(ctx)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get GitHub client: %w", err)
			}

			// PATCH /repos ignores topics, so topics use their own endpoint.
			// GitHub rejects writes to an archived repository, so replace the
			// topics after an unarchive and before any other settings change.
			topicsFirst := input.Archived == nil || *input.Archived
			if input.Topics != nil && topicsFirst {
				if result := replaceRepositoryTopics(ctx, client, input, "failed to update repository topics"); result != nil {
					return result, nil, nil
				}
			}

			var repository *github.Repository
			if patch != nil {
				updated, resp, err := client.Repositories.Edit(ctx, input.Owner, input.Repo, patch)
				if err != nil {
					message := "failed to update repository"
					if input.Topics != nil && topicsFirst {
						message = "repository topics were updated, but failed to update the other repository settings"
					}
					return ghErrors.NewGitHubAPIErrorResponse(ctx, message, resp, err), nil, nil
				}
				_ = resp.Body.Close()
				repository = updated
			}

			if input.Topics != nil && !topicsFirst {
				if result := replaceRepositoryTopics(ctx, client, input, "repository settings were updated, but failed to update repository topics"); result != nil {
					return result, nil, nil
				}
			}

			if repository == nil {
				fetched, resp, err := client.Repositories.Get(ctx, input.Owner, input.Repo)
				if err != nil {
					return ghErrors.NewGitHubAPIErrorResponse(ctx, "repository topics were updated, but failed to get the repository", resp, err), nil, nil
				}
				_ = resp.Body.Close()
				repository = fetched
			}

			minimalResponse := MinimalResponse{
				ID:  fmt.Sprintf("%d", repository.GetID()),
				URL: repository.GetHTMLURL(),
			}
			r, err := json.Marshal(minimalResponse)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to marshal response: %w", err)
			}
			return utils.NewToolResultText(string(r)), &minimalResponse, nil
		},
	)
}

// replaceRepositoryTopics replaces all topics of the repository and returns an
// error result when GitHub rejects the request.
func replaceRepositoryTopics(ctx context.Context, client *github.Client, input UpdateRepositoryInput, failureMessage string) *mcp.CallToolResult {
	_, resp, err := client.Repositories.ReplaceAllTopics(ctx, input.Owner, input.Repo, *input.Topics)
	if err != nil {
		return ghErrors.NewGitHubAPIErrorResponse(ctx, failureMessage, resp, err)
	}
	_ = resp.Body.Close()
	return nil
}
