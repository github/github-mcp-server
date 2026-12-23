package github

import "github.com/github/github-mcp-server/v2/pkg/events"

var repositoryWebhookEvents = []string{"create", "delete", "push", "fork", "star", "member", "repository", "release", "status"}

// The repository and hook type suffice to invalidate a watch. In particular
// push deliveries can omit touched paths, so never filter on their file list.
func repositoryForwardedTarget(name string) (forwardedTarget, bool) {
	var hook string
	switch name {
	case EventBranchCreated, EventTagCreated:
		hook = "create"
	case EventBranchDeleted, EventTagDeleted:
		hook = "delete"
	case EventBranchPushed, EventRefChanged, EventCommitAdded, EventFileChanged:
		hook = "push"
	case EventCommitStatusChanged:
		hook = "status"
	case EventForkCreated:
		hook = "fork"
	case EventStarCreated, EventStarRemoved:
		hook = "star"
	case EventReleaseCreated, EventReleasePublished, EventReleaseEdited, EventReleaseDeleted:
		hook = "release"
	case EventCollaboratorAdded, EventCollaboratorRemoved:
		hook = "member"
	case EventRepositoryArchived, EventRepositoryUnarchived, EventRepositoryTransferred, EventRepositoryRenamed, EventRepositoryVisibilityChanged:
		hook = "repository"
	default:
		// A not-yet-created repository cannot have a forwarding hook.
		return nil, false
	}
	return func(sub events.Subscription) (string, string, string, bool) {
		a, ok := sub.Arguments.(RepositoryEventArgs)
		return a.Owner, a.Repo, "repo:" + hook, ok
	}, true
}
