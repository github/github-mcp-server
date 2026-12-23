package github

import (
	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
)

func init() {
	// Projects v2 webhooks exist only for organization-owned projects, and only
	// on organization webhooks: a repository hook cannot carry them, and
	// user-owned projects have no webhooks, so those are always polled.
	registerEventForwarding(forwardedArea{
		orgWebhooks: []string{"projects_v2", "projects_v2_item", "projects_v2_status_update"},
		targets: map[string]forwardedTarget{
			EventProjectsV2LifecycleChanged:    projectsTarget,
			EventProjectsV2ItemChanged:         projectsTarget,
			EventProjectsV2StatusUpdateChanged: projectsTarget,
		},
		subjects: projectsDeliverySubjects,
	})
}

// projectsSubject names every project of an owner. Project deliveries identify
// their project by node ID, and only some by number, so any of them is taken to
// concern every project subscription of the organization.
const projectsSubject = "projects"

// projectsTarget watches an owner's projects as an organization, with no
// repository.
func projectsTarget(sub events.Subscription) (string, string, string, bool) {
	args, ok := sub.Arguments.(ProjectsV2Args)
	return args.Owner, "", projectsSubject, ok
}

// projectsDeliverySubjects names the projects a Projects v2 delivery may have
// changed. Every action of these deliveries is one of the changes reported, so
// none is ignored.
func projectsDeliverySubjects(d webhookforward.Delivery) []string {
	switch d.Event {
	case "projects_v2", "projects_v2_item", "projects_v2_status_update":
		return []string{projectsSubject}
	}
	return nil
}
