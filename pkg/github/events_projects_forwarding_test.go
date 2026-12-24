package github

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// projectWebhookEvents are the organization webhook events that can change a
// project.
var projectWebhookEvents = []string{"projects_v2", "projects_v2_item", "projects_v2_status_update"}

func projectDelivery(event, action string) webhookforward.Delivery {
	return webhookforward.Delivery{Event: event, Body: []byte(fmt.Sprintf(`{"action":%q,"organization":{"login":"fixture"}}`, action))}
}

// forwardedProjectsHarness serves the Projects v2 events through webhook
// forwarding with a link the test controls.
func forwardedProjectsHarness(t *testing.T) (*projectsHarness, *EventForwarding, *fakeLink, *fixtureItem) {
	t.Helper()
	h := newProjectsHarness(t)
	item := h.fx.addItem("ISSUE")
	h.fx.advance(time.Minute)

	link := &fakeLink{}
	link.set(true, 1)
	ef := newEventForwarding(link)
	h.registry = projectsRegistry(t, ef.Wrap(h.source.backends()))
	return h, ef, link, item
}

func TestProjectDeliveriesWakeProjectSubscriptions(t *testing.T) {
	t.Parallel()
	h, ef, link, item := forwardedProjectsHarness(t)
	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)
	itemEvents := h.subscribe(EventProjectsV2ItemChanged)
	statusUpdates := h.subscribe(EventProjectsV2StatusUpdateChanged)
	assert.Contains(t, link.watched, "fixture/", "an organization's projects are watched as the organization, not a repository")

	// Nothing has been delivered, so polls are answered without reading, though
	// the project has changed.
	reads := h.fx.probes
	h.fx.advance(6 * time.Second)
	h.fx.setValue(item, fixturePriorityField)
	for _, s := range []*projectSubscription{lifecycle, itemEvents, statusUpdates} {
		assert.Equal(t, []string{}, s.seen())
	}
	assert.Equal(t, reads, h.fx.probes, "covered polls cost no reads")

	// Deliveries that are not about the organization's projects change nothing.
	ef.onDelivery("other", "", projectDelivery("projects_v2_item", "edited"))
	ef.onDelivery("fixture", "", issueDelivery("closed", 1))
	ef.onDelivery("fixture", "", projectDelivery("push", ""))
	for _, s := range []*projectSubscription{lifecycle, itemEvents, statusUpdates} {
		assert.Equal(t, []string{}, s.seen())
	}
	assert.Equal(t, reads, h.fx.probes)

	// One delivery wakes the subscriptions to every Projects v2 event, which are
	// then served by a single read.
	ef.onDelivery("Fixture", "", projectDelivery("projects_v2_item", "edited"))
	assert.Equal(t, []string{fmt.Sprintf("field_set item=%d field=901 status=false", item.id)}, lifecycle.seen(),
		"what is reported is what polling reports, whatever the delivery said")
	assert.Equal(t, []string{}, itemEvents.seen())
	assert.Equal(t, []string{}, statusUpdates.seen())
	assert.Equal(t, reads+1, h.fx.probes)

	h.fx.advance(6 * time.Second)
	for _, s := range []*projectSubscription{lifecycle, itemEvents, statusUpdates} {
		assert.Equal(t, []string{}, s.seen())
	}
	assert.Equal(t, reads+1, h.fx.probes, "covered again once the delivery has been read")
}

func TestEachKindOfProjectDeliveryWakesSubscriptions(t *testing.T) {
	t.Parallel()
	for _, event := range projectWebhookEvents {
		t.Run(event, func(t *testing.T) {
			h, ef, _, item := forwardedProjectsHarness(t)
			lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)

			h.fx.advance(6 * time.Second)
			h.fx.setValue(item, fixturePriorityField)
			assert.Equal(t, []string{}, lifecycle.seen())
			ef.onDelivery("fixture", "", projectDelivery(event, "edited"))
			assert.Len(t, lifecycle.seen(), 1)
		})
	}
}

// forwardProjectsFromTheHarness makes forwarding ask the harness's trackers, on
// its clock, whether a poll would be answered from memory.
func forwardProjectsFromTheHarness(t *testing.T, h *projectsHarness, ef *EventForwarding) {
	t.Helper()
	target := projectsForwardingTarget(h.trackers, func() time.Time { return h.fx.now })
	ef.areas = &forwardingCatalog{
		targets: map[string]forwardedTarget{
			EventProjectsV2LifecycleChanged:    target,
			EventProjectsV2ItemChanged:         target,
			EventProjectsV2StatusUpdateChanged: target,
		},
		subjects: []func(webhookforward.Delivery) []string{projectsDeliverySubjects},
	}
	h.registry = projectsRegistry(t, ef.Wrap(h.source.backends()))
}

func TestProjectDeliveriesAreNotSpentOnPollsThatReadNothing(t *testing.T) {
	t.Parallel()
	h, ef, _, item := forwardedProjectsHarness(t)
	forwardProjectsFromTheHarness(t, h, ef)
	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)
	statusUpdates := h.subscribe(EventProjectsV2StatusUpdateChanged)

	// A delivery has the status updates read the project.
	h.fx.advance(6 * time.Second)
	ef.onDelivery("fixture", "", projectDelivery("projects_v2_status_update", "created"))
	assert.Equal(t, []string{}, statusUpdates.seen())

	// A second delivery, for a change made just after that read, finds the
	// item event's poll within the probe interval, which the project's tracker
	// answers from what it holds. That is not a read of GitHub, so the delivery
	// must still be waiting for one.
	h.fx.advance(time.Second)
	h.fx.setValue(item, fixturePriorityField)
	ef.onDelivery("fixture", "", projectDelivery("projects_v2_item", "edited"))
	assert.Equal(t, []string{}, lifecycle.seen())

	h.fx.advance(5 * time.Second)
	assert.Equal(t, []string{fmt.Sprintf("field_set item=%d field=901 status=false", item.id)}, lifecycle.seen(),
		"the change is read at the next poll the tracker answers from GitHub, not at the next reconciliation")

	h.fx.advance(6 * time.Second)
	assert.Equal(t, []string{}, lifecycle.seen(), "the read that found a change is repeated once, in case the listing lagged")

	h.fx.advance(6 * time.Second)
	reads := h.fx.probes
	assert.Equal(t, []string{}, lifecycle.seen())
	assert.Equal(t, reads, h.fx.probes, "and once the project has settled, polls are covered again")
}

func TestProjectsAreReadEveryTimeWithoutALink(t *testing.T) {
	t.Parallel()
	h, _, link, item := forwardedProjectsHarness(t)
	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)

	// User-owned projects and organizations whose hook cannot be made have no
	// link: polling is unchanged.
	link.set(false, 0)
	h.fx.advance(6 * time.Second)
	h.fx.setValue(item, fixturePriorityField)
	assert.Equal(t, []string{fmt.Sprintf("field_set item=%d field=901 status=false", item.id)}, lifecycle.seen())

	link.set(true, 2)
	h.fx.advance(6 * time.Second)
	h.fx.setValue(item, fixtureStatusField)
	assert.Equal(t, []string{fmt.Sprintf("field_set item=%d field=900 status=true", item.id)}, lifecycle.seen(), "a new connection may have missed deliveries, so it is read")
}

func TestProjectEventsAreWatchedAsOrganizations(t *testing.T) {
	t.Parallel()
	for _, contract := range []*events.Contract{ProjectsV2LifecycleChangedContract, ProjectsV2ItemChangedContract, ProjectsV2StatusUpdateChangedContract} {
		sub, err := contract.Subscribe(json.RawMessage(`{"owner":"Octo","project_number":3}`))
		require.NoError(t, err)
		target, registered := registeredForwarding.targets[contract.Definition.Name]
		require.True(t, registered, contract.Definition.Name)
		owner, repo, subject, ok := target(sub)
		assert.True(t, ok, contract.Definition.Name)
		assert.Equal(t, "octo", owner)
		assert.Empty(t, repo, "a project's webhooks are the organization's, not a repository's")
		assert.Equal(t, projectsSubject, subject)
	}
	for _, event := range projectWebhookEvents {
		assert.Contains(t, ForwardedOrgWebhookEvents, event)
		assert.NotContains(t, ForwardedWebhookEvents, event, "a repository hook cannot carry the organization events")
	}
}

func TestProjectDeliveriesNameEveryProjectOfTheOrganization(t *testing.T) {
	t.Parallel()
	for _, event := range projectWebhookEvents {
		assert.Equal(t, []string{projectsSubject}, projectsDeliverySubjects(projectDelivery(event, "edited")), event)
	}
	for _, d := range []webhookforward.Delivery{
		issueDelivery("closed", 1),
		runDelivery("completed", 5),
		{Event: "push"},
	} {
		assert.Empty(t, projectsDeliverySubjects(d), d.Event)
	}
}
