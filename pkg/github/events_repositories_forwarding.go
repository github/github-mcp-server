package github

import (
	"slices"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
)

func init() {
	webhooks := []string{"create", "delete", "push", "fork", "star", "member", "repository", "release", "status"}
	registerEventForwarding(forwardedArea{
		webhooks: webhooks,
		targets: map[string]forwardedTarget{
			EventBranchCreated:       repositoryForwardedTarget("create"),
			EventTagCreated:          repositoryForwardedTarget("create"),
			EventBranchDeleted:       repositoryForwardedTarget("delete"),
			EventTagDeleted:          repositoryForwardedTarget("delete"),
			EventBranchPushed:        repositoryForwardedTarget("push"),
			EventRefChanged:          repositoryForwardedTarget("push"),
			EventCommitAdded:         repositoryForwardedTarget("push"),
			EventFileChanged:         repositoryForwardedTarget("push"),
			EventCommitStatusChanged: repositoryForwardedTarget("status"),
			EventForkCreated:         repositoryForwardedTarget("fork"),
			EventStarCreated:         repositoryForwardedTarget("star"),
			EventStarRemoved:         repositoryForwardedTarget("star"),
			EventReleaseCreated:      repositoryForwardedTarget("release"),
			EventReleasePublished:    repositoryForwardedTarget("release"),
			EventReleaseEdited:       repositoryForwardedTarget("release"),
			EventReleaseDeleted:      repositoryForwardedTarget("release"),
			EventCollaboratorAdded:   repositoryForwardedTarget("member"),
			EventCollaboratorRemoved: repositoryForwardedTarget("member"),
			// A not-yet-created repository cannot have a forwarding hook.
			EventRepositoryArchived:          repositoryForwardedTarget("repository"),
			EventRepositoryUnarchived:        repositoryForwardedTarget("repository"),
			EventRepositoryTransferred:       repositoryForwardedTarget("repository"),
			EventRepositoryRenamed:           repositoryForwardedTarget("repository"),
			EventRepositoryVisibilityChanged: repositoryForwardedTarget("repository"),
		},
		subjects: func(d webhookforward.Delivery) []string {
			if !slices.Contains(webhooks, d.Event) {
				return nil
			}
			return []string{"repo:" + d.Event}
		},
	})
}

// The repository and hook type suffice to invalidate a watch. In particular
// push deliveries can omit touched paths, so never filter on their file list.
func repositoryForwardedTarget(hook string) forwardedTarget {
	return func(sub events.Subscription) (string, string, string, bool) {
		a, ok := sub.Arguments.(RepositoryEventArgs)
		return a.Owner, a.Repo, "repo:" + hook, ok
	}
}
