package github

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/google/jsonschema-go/jsonschema"
)

const (
	EventBranchPushed                = "git.branch.pushed"
	EventBranchCreated               = "git.branch.created"
	EventBranchDeleted               = "git.branch.deleted"
	EventTagCreated                  = "git.tag.created"
	EventTagDeleted                  = "git.tag.deleted"
	EventRefChanged                  = "git.ref.changed"
	EventCommitAdded                 = "git.commit.added"
	EventCommitStatusChanged         = "git.commit_status.changed"
	EventFileChanged                 = "repos.file.changed"
	EventForkCreated                 = "repos.fork.created"
	EventStarCreated                 = "stargazers.star.created"
	EventStarRemoved                 = "stargazers.star.removed"
	EventReleaseCreated              = "repos.release.created"
	EventReleasePublished            = "repos.release.published"
	EventReleaseEdited               = "repos.release.edited"
	EventReleaseDeleted              = "repos.release.deleted"
	EventRepositoryCreated           = "repos.repository.created"
	EventRepositoryArchived          = "repos.repository.archived"
	EventRepositoryUnarchived        = "repos.repository.unarchived"
	EventRepositoryRenamed           = "repos.repository.renamed"
	EventRepositoryTransferred       = "repos.repository.transferred"
	EventRepositoryVisibilityChanged = "repos.repository.visibility_changed"
	EventCollaboratorAdded           = "repos.collaborator.added"
	EventCollaboratorRemoved         = "repos.collaborator.removed"
)

// RepositoryEventArgs identifies a repository and, for targeted watches, the
// exact ref, path or commit. Each contract admits only its own fields.
type RepositoryEventArgs struct {
	Owner     string `json:"owner"`
	Repo      string `json:"repo"`
	Ref       string `json:"ref,omitempty"`
	Path      string `json:"path,omitempty"`
	SHA       string `json:"sha,omitempty"`
	ReleaseID int64  `json:"release_id,omitempty"`
}

// RepositoryEventData carries identifiers and outcomes only. The contract
// for each transition below specifies which fields are present.
type RepositoryEventData struct {
	Ref          string `json:"ref,omitempty"`
	SHA          string `json:"sha,omitempty"`
	Before       string `json:"before,omitempty"`
	StatusID     int64  `json:"status_id,omitempty"`
	Context      string `json:"context,omitempty"`
	State        string `json:"state,omitempty"`
	ReleaseID    int64  `json:"release_id,omitempty"`
	RepositoryID int64  `json:"repository_id,omitempty"`
	Owner        string `json:"owner,omitempty"`
	Repo         string `json:"repo,omitempty"`
	Visibility   string `json:"visibility,omitempty"`
	UserID       int64  `json:"user_id,omitempty"`
	Count        int    `json:"count,omitempty"`
}

var repositoryEventDefinitions = []eventDefinition{
	repositoryEvent(EventBranchPushed, "list_branches", "A push updated a branch. Optionally filter by full ref (refs/heads/...).", "ref", "before", "sha"),
	repositoryEvent(EventBranchCreated, "list_branches", "A branch was created.", "ref"),
	repositoryEvent(EventBranchDeleted, "list_branches", "A branch was deleted.", "ref"),
	repositoryEvent(EventTagCreated, "list_tags", "A tag was created.", "ref"),
	repositoryEvent(EventTagDeleted, "list_tags", "A tag was deleted.", "ref"),
	repositoryEvent(EventRefChanged, "get_repository_tree", "The object at an existing branch or tag changed, including force pushes.", "ref", "before", "sha"),
	repositoryEvent(EventCommitAdded, "list_commits", "A commit appeared in the watched ref's history.", "sha"),
	repositoryEvent(EventCommitStatusChanged, "pull_request_read", "A commit status was posted for the watched commit.", "sha", "status_id", "context", "state"),
	repositoryEvent(EventFileChanged, "get_file_contents", "A commit touched the watched path on a ref, including creation or deletion.", "sha"),
	repositoryEvent(EventForkCreated, "search_repositories", "A repository was forked.", "repository_id"),
	repositoryEvent(EventStarCreated, "list_starred_repositories", "A star was added. Each occurrence counts one star without identifying the user.", "count"),
	repositoryEvent(EventStarRemoved, "list_starred_repositories", "The star count decreased. Count is the net loss, not individual users.", "count"),
	repositoryEvent(EventReleaseCreated, "list_releases", "A new release appeared, including a draft visible to the caller.", "release_id"),
	repositoryEvent(EventReleasePublished, "list_releases", "A published release appeared or a draft was published.", "release_id"),
	repositoryEvent(EventReleaseEdited, "list_releases", "An existing release's details changed.", "release_id"),
	repositoryEvent(EventReleaseDeleted, "list_releases", "A previously visible release disappeared from the release list.", "release_id"),
	repositoryEvent(EventRepositoryCreated, "search_repositories", "A new repository appeared at the watched owner and name.", "repository_id"),
	repositoryEvent(EventRepositoryArchived, "search_repositories", "The repository was archived.", "repository_id"),
	repositoryEvent(EventRepositoryUnarchived, "search_repositories", "The repository was unarchived.", "repository_id"),
	repositoryEvent(EventRepositoryRenamed, "search_repositories", "The repository changed name.", "repository_id", "repo"),
	repositoryEvent(EventRepositoryTransferred, "search_repositories", "The repository changed owners.", "repository_id", "owner"),
	repositoryEvent(EventRepositoryVisibilityChanged, "search_repositories", "The repository's visibility changed.", "repository_id", "visibility"),
	repositoryEvent(EventCollaboratorAdded, "list_repository_collaborators", "A direct collaborator gained access.", "user_id"),
	repositoryEvent(EventCollaboratorRemoved, "list_repository_collaborators", "A direct collaborator lost access.", "user_id"),
}

func repositoryEvent(name, reader, description string, fields ...string) eventDefinition {
	input := objectSchema(map[string]*jsonschema.Schema{
		"owner": withMCPHeader(stringSchema("Repository owner"), "owner"),
		"repo":  withMCPHeader(stringSchema("Repository name"), "repo"),
	}, "owner", "repo")
	switch name {
	case EventBranchPushed, EventBranchCreated, EventBranchDeleted:
		input.Properties["ref"] = stringSchema("Optional full branch ref, e.g. refs/heads/main")
	case EventTagCreated, EventTagDeleted:
		input.Properties["ref"] = stringSchema("Optional full tag ref, e.g. refs/tags/v1")
	case EventRefChanged, EventCommitAdded, EventFileChanged:
		input.Properties["ref"] = stringSchema("Full ref, e.g. refs/heads/main or refs/tags/v1")
		input.Required = append(input.Required, "ref")
		if name == EventFileChanged {
			input.Properties["path"] = stringSchema("File path relative to the repository root")
			input.Required = append(input.Required, "path")
		}
	case EventCommitStatusChanged:
		input.Properties["sha"] = stringSchema("Full commit SHA")
		input.Required = append(input.Required, "sha")
	case EventReleaseEdited, EventReleasePublished, EventReleaseDeleted:
		input.Properties["release_id"] = integerSchema("Watch one release by ID instead of the latest 30")
		input.Properties["release_id"].Minimum = new(1.0)
	}
	payload := objectSchema(map[string]*jsonschema.Schema{}, fields...)
	for _, field := range fields {
		if strings.HasSuffix(field, "_id") || field == "count" {
			payload.Properties[field] = integerSchema(strings.ReplaceAll(field, "_", " "))
		} else {
			payload.Properties[field] = stringSchema(field)
		}
	}
	contract := events.MustContract(events.Definition{
		Name: name, Description: description, InputSchema: input, PayloadSchema: payload,
	}, func(a RepositoryEventArgs) (RepositoryEventArgs, error) {
		if err := validateEventRepository(a.Owner, a.Repo); err != nil {
			return a, err
		}
		if name == EventCommitStatusChanged {
			if len(a.SHA) != 40 || !looksLikeSHA(a.SHA) {
				return a, fmt.Errorf("sha must be a full commit SHA")
			}
			a.SHA = strings.ToLower(a.SHA)
		}
		if name == EventFileChanged {
			path, err := validateRelativePath(a.Path)
			if err != nil {
				return a, err
			}
			a.Path = path
		}
		if name == EventRefChanged || name == EventCommitAdded || name == EventFileChanged || a.Ref != "" {
			branch, tag := strings.HasPrefix(a.Ref, "refs/heads/"), strings.HasPrefix(a.Ref, "refs/tags/")
			switch name {
			case EventBranchPushed, EventBranchCreated, EventBranchDeleted:
				tag = false
			case EventTagCreated, EventTagDeleted:
				branch = false
			}
			if !branch && !tag {
				return a, fmt.Errorf("expected a full ref of the watched type")
			}
			for part := range strings.SplitSeq(a.Ref, "/") {
				if part == "" || strings.HasPrefix(part, ".") || strings.Contains(part, "..") ||
					strings.HasSuffix(part, ".lock") || strings.Contains(part, "@{") ||
					strings.ContainsAny(part, ` ~^:?*[\`) || strings.ContainsFunc(part, unicode.IsControl) {
					return a, fmt.Errorf("invalid git ref")
				}
			}
		}
		return a, nil
	})
	return eventDefinition{contract: contract, reader: reader}
}
