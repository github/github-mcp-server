package github

import (
	"time"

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
			EventProjectsV2LifecycleChanged:    projectsForwardingTarget(defaultProjectTrackers, time.Now),
			EventProjectsV2ItemChanged:         projectsForwardingTarget(defaultProjectTrackers, time.Now),
			EventProjectsV2StatusUpdateChanged: projectsForwardingTarget(defaultProjectTrackers, time.Now),
		},
		subjects: projectsDeliverySubjects,
	})
}

// projectsSubject names every project of an owner. Project deliveries identify
// their project by node ID, and only some by number, so any of them is taken to
// concern every project subscription of the organization.
const projectsSubject = "projects"

// projectsForwardingTarget watches an owner's projects as an organization, with
// no repository. A poll the trackers would answer from memory is left out of
// forwarding, so that it is polled as it is: forwarding counts every successful
// poll as a read of GitHub, and would otherwise take a delivery as handled by a
// poll that read nothing, and then not poll the tracker again until it
// reconciles.
func projectsForwardingTarget(trackers *projectTrackers, now func() time.Time) forwardedTarget {
	return func(sub events.Subscription) (string, string, string, bool) {
		args, ok := sub.Arguments.(ProjectsV2Args)
		if !ok {
			return "", "", "", false
		}
		needItems := sub.Event != EventProjectsV2StatusUpdateChanged
		return args.Owner, "", projectsSubject, !trackers.answersFromMemory(args.Owner, args.ProjectNumber, needItems, now())
	}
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
