package webhookforward

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOrganizationsAreForwardedThroughTheirOwnHooks(t *testing.T) {
	gh, client := newFakeGitHub(t)
	rec := &recorder{}
	fw := newTestForwarder(t, client, rec, func(f *Forwarder) { f.cfg.OrgEvents = []string{"projects_v2", "projects_v2_item"} })

	assert.Equal(t, Status{}, fw.Watch("octo", ""), "Watch reports the link down while it connects")
	conn := gh.conn(t)
	assert.Equal(t, Status{Up: true, Epoch: 1}, waitUp(t, fw, ""))

	gh.mu.Lock()
	assert.Equal(t, [][]string{{"projects_v2", "projects_v2_item"}}, gh.created, "an organization hook subscribes to the organization events")
	require.Len(t, gh.patched, 1)
	assert.Equal(t, []any{"projects_v2", "projects_v2_item"}, gh.patched[0]["events"])
	gh.mu.Unlock()
	assert.Equal(t, 1, gh.count("POST /orgs/octo/hooks"))
	assert.Zero(t, gh.count("POST /repos/octo"), "no repository hook is made for an organization")

	reply := gh.send(t, conn, "projects_v2_item", "d-1", `{"action":"edited"}`)
	assert.EqualValues(t, 200, reply["Status"])
	assert.Equal(t, []string{`octo/ projects_v2_item d-1 {"action":"edited"}`}, rec.waitFor(t, 1), "an organization's deliveries have no repository")

	require.NoError(t, fw.Close(context.Background()))
	assert.Equal(t, 0, gh.hookCount(), "closing removes the organization's hook")
}

func TestRepositoryAndOrganizationLinksAreSeparate(t *testing.T) {
	gh, client := newFakeGitHub(t)
	rec := &recorder{}
	fw := newTestForwarder(t, client, rec, func(f *Forwarder) { f.cfg.OrgEvents = []string{"projects_v2_item"} })

	fw.Watch("octo", "widgets")
	fw.Watch("octo", "")
	gh.conn(t)
	gh.conn(t)
	waitUp(t, fw, "widgets")
	waitUp(t, fw, "")

	gh.mu.Lock()
	assert.ElementsMatch(t, [][]string{{"issues", "workflow_run"}, {"projects_v2_item"}}, gh.created, "each hook subscribes to the events of its own kind")
	gh.mu.Unlock()
	assert.Equal(t, 2, gh.hookCount())
}

func TestOrganizationsAreNotForwardedWithoutOrganizationEvents(t *testing.T) {
	gh, client := newFakeGitHub(t)
	fw := newTestForwarder(t, client, &recorder{}, nil)

	assert.Equal(t, Status{}, fw.Watch("octo", ""))
	require.Never(t, func() bool { return gh.count("POST /orgs/octo/hooks") > 0 }, 100*time.Millisecond, 10*time.Millisecond,
		"a hook with no events is not created")
}

func TestRepositoriesAreNotForwardedWithoutRepositoryEvents(t *testing.T) {
	gh, client := newFakeGitHub(t)
	fw := newTestForwarder(t, client, &recorder{}, func(f *Forwarder) { f.cfg.Events, f.cfg.OrgEvents = nil, []string{"projects_v2_item"} })

	assert.Equal(t, Status{}, fw.Watch("octo", "widgets"))
	fw.Watch("octo", "")
	gh.conn(t)
	waitUp(t, fw, "")
	assert.Equal(t, 0, gh.count("POST /repos/octo/widgets/hooks"), "a token that can manage only organization hooks forwards only organizations")
}

func TestOrganizationHooksNeedMoreThanRepositoryAdminRights(t *testing.T) {
	gh, client := newFakeGitHub(t)
	gh.forceError["POST"] = 404 // what GitHub answers when the token lacks admin:org_hook
	fw := newTestForwarder(t, client, &recorder{}, func(f *Forwarder) { f.cfg.OrgEvents = []string{"projects_v2_item"} })

	fw.Watch("octo", "")
	require.Eventually(t, func() bool { return gh.count("POST /orgs/octo/hooks") >= 1 }, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, Status{}, fw.Watch("octo", ""), "forwarding stays unavailable, and polling carries on")
}
