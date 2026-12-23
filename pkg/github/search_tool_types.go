package github

import (
	"encoding/json"
	"slices"

	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
)

type SearchAccountsInput struct {
	Query   string `json:"query"`
	Sort    string `json:"sort,omitempty"`
	Order   string `json:"order,omitempty"`
	Page    *int   `json:"page,omitempty"`
	PerPage *int   `json:"perPage,omitempty"`
}

type SearchRepositoriesInput struct {
	SearchAccountsInput
	MinimalOutput *bool    `json:"minimal_output,omitempty"`
	Fields        []string `json:"fields,omitempty"`
}

type SearchCommitsInput struct {
	SearchAccountsInput
	Fields []string `json:"fields,omitempty"`
}

// SearchRepositoriesOutput is the structured repository search result. Minimal
// output reuses MinimalRepository; full output adds a compact set of
// repository details instead of the complete REST API object.
type SearchRepositoriesOutput struct {
	TotalCount        int                `json:"total_count"`
	IncompleteResults bool               `json:"incomplete_results"`
	Items             []SearchRepository `json:"items"`
}

type SearchCommitsOutput struct {
	TotalCount        int                      `json:"total_count"`
	IncompleteResults bool                     `json:"incomplete_results"`
	Items             []SearchCommitOutputItem `json:"items"`
}

type SearchCommitOutputItem struct {
	SHA        *string            `json:"sha,omitempty"`
	HTMLURL    *string            `json:"html_url,omitempty"`
	Commit     *MinimalCommitInfo `json:"commit,omitempty"`
	Author     *MinimalUser       `json:"author,omitempty"`
	Committer  *MinimalUser       `json:"committer,omitempty"`
	Repository *MinimalRepoRef    `json:"repository,omitempty"`
}

func structuredSearchCommitsOutput(result *MinimalSearchCommitsResult, fields []string) *SearchCommitsOutput {
	output := &SearchCommitsOutput{
		TotalCount:        result.TotalCount,
		IncompleteResults: result.IncompleteResults,
		Items:             make([]SearchCommitOutputItem, 0, len(result.Items)),
	}
	selected := func(field string) bool {
		return len(fields) == 0 || slices.Contains(fields, field)
	}
	for _, commit := range result.Items {
		item := SearchCommitOutputItem{}
		if selected("sha") {
			item.SHA = new(commit.SHA)
		}
		if selected("html_url") {
			item.HTMLURL = new(commit.HTMLURL)
		}
		if selected("commit") {
			item.Commit = commit.Commit
		}
		if selected("author") {
			item.Author = commit.Author
		}
		if selected("committer") {
			item.Committer = commit.Committer
		}
		if selected("repository") {
			item.Repository = commit.Repository
		}
		output.Items = append(output.Items, item)
	}
	return output
}

type SearchRepository struct {
	ID             *int64                       `json:"id,omitempty"`
	Name           *string                      `json:"name,omitempty"`
	FullName       *string                      `json:"full_name,omitempty"`
	Description    string                       `json:"description,omitempty"`
	HTMLURL        *string                      `json:"html_url,omitempty"`
	Language       string                       `json:"language,omitempty"`
	Stars          *int                         `json:"stargazers_count,omitempty"`
	Forks          *int                         `json:"forks_count,omitempty"`
	OpenIssues     *int                         `json:"open_issues_count,omitempty"`
	UpdatedAt      string                       `json:"updated_at,omitempty"`
	CreatedAt      string                       `json:"created_at,omitempty"`
	Topics         []string                     `json:"topics,omitempty"`
	Private        *bool                        `json:"private,omitempty"`
	Fork           *bool                        `json:"fork,omitempty"`
	Archived       *bool                        `json:"archived,omitempty"`
	DefaultBranch  string                       `json:"default_branch,omitempty"`
	Homepage       string                       `json:"homepage,omitempty" jsonschema:"Repository homepage URL"`
	Visibility     string                       `json:"visibility,omitempty" jsonschema:"Repository visibility"`
	PushedAt       string                       `json:"pushed_at,omitempty" jsonschema:"Last push time as an ISO 8601 UTC timestamp"`
	WatchersCount  *int                         `json:"watchers_count,omitempty" jsonschema:"Number of watchers"`
	Size           *int                         `json:"size,omitempty" jsonschema:"Repository size in kilobytes"`
	Disabled       *bool                        `json:"disabled,omitempty" jsonschema:"Whether the repository is disabled"`
	IsTemplate     *bool                        `json:"is_template,omitempty" jsonschema:"Whether the repository is a template"`
	HasIssues      *bool                        `json:"has_issues,omitempty"`
	HasProjects    *bool                        `json:"has_projects,omitempty"`
	HasWiki        *bool                        `json:"has_wiki,omitempty"`
	HasDiscussions *bool                        `json:"has_discussions,omitempty"`
	License        *SearchRepositoryLicense     `json:"license,omitempty" jsonschema:"Repository license"`
	Permissions    *SearchRepositoryPermissions `json:"permissions,omitempty" jsonschema:"Authenticated user's repository permissions"`
}

type SearchRepositoryLicense struct {
	Key    string `json:"key,omitempty"`
	Name   string `json:"name,omitempty"`
	SPDXID string `json:"spdx_id,omitempty" jsonschema:"SPDX license identifier"`
}

type SearchRepositoryPermissions struct {
	Admin    *bool `json:"admin,omitempty"`
	Maintain *bool `json:"maintain,omitempty"`
	Push     *bool `json:"push,omitempty"`
	Triage   *bool `json:"triage,omitempty"`
	Pull     *bool `json:"pull,omitempty"`
}

var searchRepositoryVisibilityEnum = []any{"public", "private", "internal"}

func searchRepositoriesOutputSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[SearchRepositoriesOutput](nil)
	if err != nil {
		panic(err)
	}
	schema.Properties["items"].Items.Properties["visibility"].Enum = searchRepositoryVisibilityEnum
	return schema
}

func minimalSearchRepository(repo *github.Repository) MinimalRepository {
	minimalRepo := MinimalRepository{
		ID:            repo.GetID(),
		Name:          repo.GetName(),
		FullName:      repo.GetFullName(),
		Description:   repo.GetDescription(),
		HTMLURL:       repo.GetHTMLURL(),
		Language:      repo.GetLanguage(),
		Stars:         repo.GetStargazersCount(),
		Forks:         repo.GetForksCount(),
		OpenIssues:    repo.GetOpenIssuesCount(),
		Private:       repo.GetPrivate(),
		Fork:          repo.GetFork(),
		Archived:      repo.GetArchived(),
		DefaultBranch: repo.GetDefaultBranch(),
	}
	if repo.UpdatedAt != nil {
		minimalRepo.UpdatedAt = repo.UpdatedAt.Format("2006-01-02T15:04:05Z")
	}
	if repo.CreatedAt != nil {
		minimalRepo.CreatedAt = repo.CreatedAt.Format("2006-01-02T15:04:05Z")
	}
	if repo.Topics != nil {
		minimalRepo.Topics = repo.Topics
	}
	return minimalRepo
}

func searchRepositoryFromMinimal(minimal MinimalRepository) SearchRepository {
	return SearchRepository{
		ID:            new(minimal.ID),
		Name:          new(minimal.Name),
		FullName:      new(minimal.FullName),
		Description:   minimal.Description,
		HTMLURL:       new(minimal.HTMLURL),
		Language:      minimal.Language,
		Stars:         new(minimal.Stars),
		Forks:         new(minimal.Forks),
		OpenIssues:    new(minimal.OpenIssues),
		UpdatedAt:     minimal.UpdatedAt,
		CreatedAt:     minimal.CreatedAt,
		Topics:        minimal.Topics,
		Private:       new(minimal.Private),
		Fork:          new(minimal.Fork),
		Archived:      new(minimal.Archived),
		DefaultBranch: minimal.DefaultBranch,
	}
}

func projectSearchRepository(repo SearchRepository, fields []string) SearchRepository {
	if len(fields) == 0 {
		return repo
	}
	selected := func(field string) bool {
		return slices.Contains(fields, field)
	}
	var out SearchRepository
	if selected("id") {
		out.ID = repo.ID
	}
	if selected("name") {
		out.Name = repo.Name
	}
	if selected("full_name") {
		out.FullName = repo.FullName
	}
	if selected("description") {
		out.Description = repo.Description
	}
	if selected("html_url") {
		out.HTMLURL = repo.HTMLURL
	}
	if selected("language") {
		out.Language = repo.Language
	}
	if selected("stargazers_count") {
		out.Stars = repo.Stars
	}
	if selected("forks_count") {
		out.Forks = repo.Forks
	}
	if selected("open_issues_count") {
		out.OpenIssues = repo.OpenIssues
	}
	if selected("updated_at") {
		out.UpdatedAt = repo.UpdatedAt
	}
	if selected("created_at") {
		out.CreatedAt = repo.CreatedAt
	}
	if selected("topics") {
		out.Topics = repo.Topics
	}
	if selected("private") {
		out.Private = repo.Private
	}
	if selected("fork") {
		out.Fork = repo.Fork
	}
	if selected("archived") {
		out.Archived = repo.Archived
	}
	if selected("default_branch") {
		out.DefaultBranch = repo.DefaultBranch
	}
	return out
}

func fullSearchRepository(repo *github.Repository) SearchRepository {
	out := searchRepositoryFromMinimal(minimalSearchRepository(repo))
	out.Homepage = repo.GetHomepage()
	out.Visibility = repo.GetVisibility()
	out.WatchersCount = repo.WatchersCount
	out.Size = repo.Size
	out.Disabled = repo.Disabled
	out.IsTemplate = repo.IsTemplate
	out.HasIssues = repo.HasIssues
	out.HasProjects = repo.HasProjects
	out.HasWiki = repo.HasWiki
	out.HasDiscussions = repo.HasDiscussions
	if repo.PushedAt != nil {
		out.PushedAt = repo.PushedAt.Format("2006-01-02T15:04:05Z")
	}
	if license := repo.License; license != nil {
		out.License = &SearchRepositoryLicense{Key: license.GetKey(), Name: license.GetName(), SPDXID: license.GetSPDXID()}
	}
	if permissions := repo.Permissions; permissions != nil {
		out.Permissions = &SearchRepositoryPermissions{
			Admin: permissions.Admin, Maintain: permissions.Maintain, Push: permissions.Push,
			Triage: permissions.Triage, Pull: permissions.Pull,
		}
	}
	return out
}

func normalizeSearchArguments(minimalOutput bool) func(json.RawMessage) (json.RawMessage, error) {
	return func(raw json.RawMessage) (json.RawMessage, error) {
		var args map[string]any
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, err
		}
		if _, err := RequiredParam[string](args, "query"); err != nil {
			return nil, err
		}
		for _, field := range []string{"sort", "order"} {
			if _, err := OptionalParam[string](args, field); err != nil {
				return nil, err
			}
		}
		if _, err := OptionalPaginationParams(args); err != nil {
			return nil, err
		}
		if minimalOutput {
			if _, err := OptionalBoolParamWithDefault(args, "minimal_output", true); err != nil {
				return nil, err
			}
		}
		if fields, present := args["fields"]; present && fields == nil {
			delete(args, "fields")
			var err error
			raw, err = json.Marshal(args)
			if err != nil {
				return nil, err
			}
		}
		if _, err := OptionalStringArrayParam(args, "fields"); err != nil {
			return nil, err
		}
		return normalizeRepositoryArguments(raw)
	}
}
