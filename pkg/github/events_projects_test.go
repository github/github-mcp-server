package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	ghcontext "github.com/github/github-mcp-server/v2/pkg/context"
	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	fixtureStatusField   = uint64(900)
	fixturePriorityField = uint64(901)
	fixtureProjectID     = uint64(4242)
)

var projectsTestEpoch = time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

type fixtureItem struct {
	node     string
	id       uint64
	typ      string
	created  time.Time
	updated  time.Time
	archived bool
	deleted  bool
	// hidden items are in the project but not yet in its listing, as with the
	// index lag the real API shows.
	hidden bool
	values map[uint64]projectFieldValue
}

// projectsFixture is an in-memory Projects v2 project that behaves as the live
// API was observed to: a change bumps the project's and the item's updatedAt to
// the second, the listing omits archived items, a deleted item is absent when
// read by ID, and status updates do not touch the project's updatedAt.
type projectsFixture struct {
	now           time.Time
	pageSize      int
	missing       bool
	ownerMissing  bool
	errs          map[string]error
	itemCount     int // overrides the count when not zero
	project       projectProbe
	readme        string
	entries       []*fixtureItem
	statusUpdates []projectStatusUpdate // newest first
	nextID        uint64

	probes, walks, itemReads int
	owner                    string
	number                   int
}

func newProjectsFixture() *projectsFixture {
	return &projectsFixture{
		now:      projectsTestEpoch,
		pageSize: 100,
		errs:     map[string]error{},
		nextID:   100,
		project: projectProbe{
			NodeID: "PVT_fixture", ID: fixtureProjectID, Title: "Roadmap",
			CreatedAt: projectsTestEpoch.Add(-24 * time.Hour), UpdatedAt: projectsTestEpoch.Add(-time.Hour),
		},
	}
}

func (f *projectsFixture) advance(d time.Duration) { f.now = f.now.Add(d) }

func (f *projectsFixture) touch(items ...*fixtureItem) {
	f.project.UpdatedAt = f.now
	for _, item := range items {
		item.updated = f.now
	}
}

func (f *projectsFixture) addItem(typ string) *fixtureItem {
	f.nextID++
	item := &fixtureItem{node: fmt.Sprintf("PVTI_%d", f.nextID), id: f.nextID, typ: typ, created: f.now, updated: f.now, values: map[uint64]projectFieldValue{}}
	f.entries = append(f.entries, item)
	f.project.UpdatedAt = f.now
	return item
}

// setValue writes a value; rewriting one keeps its identifier and moves its
// timestamp, as the live API does.
func (f *projectsFixture) setValue(item *fixtureItem, field uint64) {
	value, had := item.values[field]
	if !had {
		f.nextID++
		value = projectFieldValue{ValueID: int64(f.nextID), FieldID: field, IsStatus: field == fixtureStatusField} //nolint:gosec // A small fixture counter
	}
	value.UpdatedAt = f.now
	item.values[field] = value
	f.touch(item)
}

func (f *projectsFixture) clearValue(item *fixtureItem, field uint64) {
	delete(item.values, field)
	f.touch(item)
}

func (f *projectsFixture) archive(item *fixtureItem)   { item.archived = true; f.touch(item) }
func (f *projectsFixture) unarchive(item *fixtureItem) { item.archived = false; f.touch(item) }
func (f *projectsFixture) remove(item *fixtureItem)    { item.deleted = true; f.touch(item) }
func (f *projectsFixture) convert(item *fixtureItem)   { item.typ = "ISSUE"; f.touch(item) }

func (f *projectsFixture) move(item *fixtureItem, to int) {
	f.entries = slices.DeleteFunc(f.entries, func(i *fixtureItem) bool { return i == item })
	f.entries = slices.Insert(f.entries, to, item)
	f.touch(item)
}

func (f *projectsFixture) postStatusUpdate(status string) string {
	f.nextID++
	id := fmt.Sprintf("PVTSU_%d", f.nextID)
	f.statusUpdates = append([]projectStatusUpdate{{NodeID: id, Status: status, CreatedAt: f.now, UpdatedAt: f.now}}, f.statusUpdates...)
	return id
}

func (f *projectsFixture) editStatusUpdate(id, status string) {
	for i := range f.statusUpdates {
		if f.statusUpdates[i].NodeID == id {
			f.statusUpdates[i].Status, f.statusUpdates[i].UpdatedAt = status, f.now
		}
	}
}

func (f *projectsFixture) deleteStatusUpdate(id string) {
	f.statusUpdates = slices.DeleteFunc(f.statusUpdates, func(u projectStatusUpdate) bool { return u.NodeID == id })
}

func (f *projectsFixture) listed() []*fixtureItem {
	var out []*fixtureItem
	for _, item := range f.entries {
		if !item.archived && !item.deleted && !item.hidden {
			out = append(out, item)
		}
	}
	return out
}

func (f *projectsFixture) probe(_ context.Context, owner string, number int) (*projectProbe, error) {
	f.probes++
	f.owner, f.number = owner, number
	if err := f.errs["probe"]; err != nil {
		return nil, err
	}
	if f.ownerMissing {
		return nil, errProjectsOwnerNotFound
	}
	if f.missing {
		return nil, nil
	}
	p := f.project
	p.ItemCount = len(f.listed())
	if f.itemCount != 0 {
		p.ItemCount = f.itemCount
	}
	p.StatusUpdateCount = len(f.statusUpdates)
	p.StatusUpdates = slices.Clone(f.statusUpdates[:min(projectStatusUpdateWindow, len(f.statusUpdates))])
	return &p, nil
}

func (f *projectsFixture) walk(_ context.Context, _ string, _ int, after string) (projectItemsPage, error) {
	f.walks++
	if err := f.errs["walk"]; err != nil {
		return projectItemsPage{}, err
	}
	listed := f.listed()
	start := 0
	if after != "" {
		_, err := fmt.Sscanf(after, "page-%d", &start)
		if err != nil {
			return projectItemsPage{}, err
		}
	}
	end := min(start+f.pageSize, len(listed))
	page := projectItemsPage{}
	if after == "" {
		page.Readme = f.readme
	}
	for _, item := range listed[start:end] {
		page.Items = append(page.Items, projectItemInfo{NodeID: item.node, ID: item.id, Type: item.typ, CreatedAt: item.created, UpdatedAt: item.updated})
	}
	if end < len(listed) {
		page.Next = fmt.Sprintf("page-%d", end)
	}
	return page, nil
}

func (f *projectsFixture) items(_ context.Context, ids []string) (map[string]projectItemDetail, error) {
	f.itemReads++
	if err := f.errs["items"]; err != nil {
		return nil, err
	}
	out := map[string]projectItemDetail{}
	for _, item := range f.entries {
		if item.deleted || !slices.Contains(ids, item.node) {
			continue
		}
		info := projectItemInfo{NodeID: item.node, ID: item.id, Type: item.typ, CreatedAt: item.created, UpdatedAt: item.updated}
		out[item.node] = projectItemDetail{projectItemInfo: info, Archived: item.archived, Values: maps.Clone(item.values)}
	}
	return out, nil
}

type projectsHarness struct {
	t        *testing.T
	fx       *projectsFixture
	trackers *projectTrackers
	registry *events.Registry
	source   *projectsEventSource
}

func newProjectsHarness(t *testing.T) *projectsHarness {
	t.Helper()
	h := &projectsHarness{t: t, fx: newProjectsFixture()}
	h.restart()
	return h
}

// restart replaces the process's trackers, as a restart or another instance
// of a deployment would.
func (h *projectsHarness) restart() {
	h.trackers = newProjectTrackers()
	h.source = newProjectsEventSource(func(context.Context) (projectsReader, error) { return h.fx, nil }, h.trackers, func() time.Time { return h.fx.now })
	h.registry = projectsRegistry(h.t, h.source.backends())
}

func projectsRegistry(t *testing.T, backends EventBackends) *events.Registry {
	t.Helper()
	reg, err := NewEventsRegistry(backends, EventAccess{ToolConfigured: func(name string) bool { return name == "projects_get" }})
	require.NoError(t, err)
	return reg
}

type projectSubscription struct {
	h      *projectsHarness
	ctx    context.Context
	name   string
	args   string
	cursor *string
}

func (h *projectsHarness) subscribe(name string) *projectSubscription {
	h.t.Helper()
	return h.subscribeAs(context.Background(), name)
}

func (h *projectsHarness) subscribeAs(ctx context.Context, name string) *projectSubscription {
	h.t.Helper()
	s := &projectSubscription{h: h, ctx: ctx, name: name, args: `{"owner":"Fixture","project_number":3}`}
	out := s.poll(0, 0)
	require.Empty(h.t, out.Events, "a new subscription starts from now")
	return s
}

func (s *projectSubscription) pollErr(maxEvents int, maxAge time.Duration) (*events.PollOutcome, error) {
	out, err := s.h.registry.Poll(s.ctx, events.PollParams{Name: s.name, Arguments: json.RawMessage(s.args), Cursor: s.cursor, MaxEvents: maxEvents, MaxAge: maxAge})
	if err != nil {
		return nil, err
	}
	s.cursor = &out.Cursor
	var payload = map[string]*events.Contract{
		EventProjectsV2LifecycleChanged:    ProjectsV2LifecycleChangedContract,
		EventProjectsV2ItemChanged:         ProjectsV2ItemChangedContract,
		EventProjectsV2StatusUpdateChanged: ProjectsV2StatusUpdateChangedContract,
	}
	for _, o := range out.Events {
		assert.Equal(s.h.t, s.name, o.Name)
		assertMatchesSchema(s.h.t, payload[s.name].Definition.PayloadSchema, o.Data)
	}
	return out, nil
}

func (s *projectSubscription) poll(maxEvents int, maxAge time.Duration) *events.PollOutcome {
	s.h.t.Helper()
	out, err := s.pollErr(maxEvents, maxAge)
	require.NoError(s.h.t, err)
	return out
}

// seen polls and describes what was delivered.
func (s *projectSubscription) seen() []string {
	s.h.t.Helper()
	return describeProjectEvents(s.poll(0, 0).Events)
}

func describeProjectEvents(occurrences []events.Occurrence) []string {
	out := []string{}
	for _, o := range occurrences {
		switch d := o.Data.(type) {
		case ProjectLifecycleChangedData:
			s := d.Action
			if d.ItemID != 0 {
				s += fmt.Sprintf(" item=%d", d.ItemID)
			}
			if d.FieldID != 0 {
				s += fmt.Sprintf(" field=%d", d.FieldID)
			}
			if d.IsStatus != nil {
				s += fmt.Sprintf(" status=%t", *d.IsStatus)
			}
			out = append(out, s)
		case ProjectItemChangedData:
			out = append(out, fmt.Sprintf("item.%s item=%d", d.Action, d.ItemID))
		case ProjectStatusUpdateChangedData:
			out = append(out, fmt.Sprintf("status_update.%s %s %s", d.Action, d.StatusUpdateID, d.Status))
		}
	}
	return out
}

// change lets the probe interval pass, applies a change and reports what each
// subscription delivers.
func (h *projectsHarness) change(mutate func(), subs ...*projectSubscription) [][]string {
	h.t.Helper()
	h.fx.advance(6 * time.Second)
	mutate()
	out := make([][]string, len(subs))
	for i, s := range subs {
		out[i] = s.seen()
	}
	return out
}

func TestProjectsV2ItemChangesAreReported(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	a := h.fx.addItem("DRAFT_ISSUE")
	b := h.fx.addItem("ISSUE")
	h.fx.setValue(b, fixtureStatusField)
	d := h.fx.addItem("ISSUE")
	e := h.fx.addItem("ISSUE")
	h.fx.advance(time.Minute)

	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)
	itemEvents := h.subscribe(EventProjectsV2ItemChanged)
	assert.Equal(t, "fixture", h.fx.owner, "owners are read in their canonical case")
	assert.Equal(t, 3, h.fx.number)

	step := func(name string, mutate func(), wantLifecycle, wantItems []string) {
		t.Helper()
		got := h.change(mutate, lifecycle, itemEvents)
		assert.Equal(t, wantLifecycle, got[0], name+": projects_v2.lifecycle.changed")
		assert.Equal(t, wantItems, got[1], name+": projects_v2.item.changed")
	}
	none := []string{}

	step("nothing changed", func() {}, none, none)

	var c *fixtureItem
	cID := h.fx.nextID + 1
	step("a draft is added with a status", func() {
		c = h.fx.addItem("DRAFT_ISSUE")
		h.fx.setValue(c, fixtureStatusField)
	}, []string{
		fmt.Sprintf("item_added item=%d", cID),
		fmt.Sprintf("field_set item=%d field=900 status=true", cID),
	}, none)

	step("a value is set", func() { h.fx.setValue(a, fixturePriorityField) },
		[]string{fmt.Sprintf("field_set item=%d field=901 status=false", a.id)}, none)

	step("status is changed", func() { h.fx.setValue(b, fixtureStatusField) },
		[]string{fmt.Sprintf("field_changed item=%d field=900 status=true", b.id)}, none)

	step("status is cleared", func() { h.fx.clearValue(b, fixtureStatusField) },
		[]string{fmt.Sprintf("field_cleared item=%d field=900 status=true", b.id)}, none)

	step("an item is archived", func() { h.fx.archive(b) },
		[]string{fmt.Sprintf("item_updated item=%d", b.id)},
		[]string{fmt.Sprintf("item.archived item=%d", b.id)})

	step("an item is restored", func() { h.fx.unarchive(b) },
		[]string{fmt.Sprintf("item_updated item=%d", b.id)},
		[]string{fmt.Sprintf("item.restored item=%d", b.id)})

	step("a draft is converted", func() { h.fx.convert(c) },
		[]string{fmt.Sprintf("item_updated item=%d", c.id)},
		[]string{fmt.Sprintf("item.converted item=%d", c.id)})

	step("an item is moved", func() { h.fx.move(e, 0) },
		[]string{fmt.Sprintf("item_updated item=%d", e.id)},
		[]string{fmt.Sprintf("item.reordered item=%d", e.id)})

	step("an item is deleted", func() { h.fx.remove(d) },
		[]string{fmt.Sprintf("item_removed item=%d", d.id)}, none)

	newID := h.fx.nextID + 1
	step("an item added and another deleted together", func() {
		h.fx.remove(a)
		h.fx.addItem("ISSUE")
	}, []string{
		fmt.Sprintf("item_added item=%d", newID),
		fmt.Sprintf("item_removed item=%d", a.id),
	}, none)
}

func TestProjectsV2ItemAddedOrRemovedDoesNotReorderTheRest(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	first := h.fx.addItem("ISSUE")
	second := h.fx.addItem("ISSUE")
	h.fx.addItem("ISSUE")
	h.fx.advance(time.Minute)
	itemEvents := h.subscribe(EventProjectsV2ItemChanged)

	got := h.change(func() {
		h.fx.remove(second)
		h.fx.addItem("ISSUE")
	}, itemEvents)
	assert.Equal(t, [][]string{{}}, got)

	got = h.change(func() { h.fx.move(first, 2) }, itemEvents)
	assert.Equal(t, [][]string{{fmt.Sprintf("item.reordered item=%d", first.id)}}, got)
}

func TestProjectsV2RestoredItemIsNotReportedAsAdded(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	h.fx.addItem("ISSUE")
	old := h.fx.addItem("ISSUE")
	old.created = projectsTestEpoch.Add(-72 * time.Hour)
	h.fx.archive(old)
	h.fx.advance(time.Minute)
	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)
	itemEvents := h.subscribe(EventProjectsV2ItemChanged)

	// Archived before it was first watched and restored since: it was not added.
	got := h.change(func() { h.fx.unarchive(old) }, lifecycle, itemEvents)
	assert.Equal(t, [][]string{
		{fmt.Sprintf("item_updated item=%d", old.id)},
		{fmt.Sprintf("item.restored item=%d", old.id)},
	}, got)
}

func TestProjectsV2ItemTheListingLagsBehindIsStillAdded(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	existing := h.fx.addItem("ISSUE")
	h.fx.advance(time.Minute)
	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)

	var added *fixtureItem
	got := h.change(func() {
		added = h.fx.addItem("ISSUE")
		added.hidden = true
		h.fx.setValue(existing, fixturePriorityField)
		existing.hidden = true
	}, lifecycle)
	assert.Equal(t, [][]string{{}}, got, "an item that is not listed yet is neither reported nor taken for removed")

	got = h.change(func() {
		added.hidden, existing.hidden = false, false
		h.fx.touch()
	}, lifecycle)
	assert.Equal(t, [][]string{{
		fmt.Sprintf("field_set item=%d field=901 status=false", existing.id),
		fmt.Sprintf("item_added item=%d", added.id),
	}}, got, "once the listing catches up the change is reported as it was")
}

func TestProjectsV2ChangeTheListingLagsBehindIsFoundWithoutAnotherChange(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	existing := h.fx.addItem("ISSUE")
	h.fx.advance(time.Minute)
	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)

	// The project's timestamp has moved but the listing does not show the item
	// yet, and the count the project reports has not moved either.
	h.fx.itemCount = 1
	got := h.change(func() {
		h.fx.setValue(existing, fixturePriorityField)
		existing.hidden = true
	}, lifecycle)
	assert.Equal(t, [][]string{{}}, got)

	// Nothing else about the project changes, which is all that a poll can see,
	// yet the change is found because the read that missed it is repeated.
	got = h.change(func() { existing.hidden = false }, lifecycle)
	assert.Equal(t, [][]string{{fmt.Sprintf("field_set item=%d field=901 status=false", existing.id)}}, got)
	assert.Equal(t, []string{}, lifecycle.seen())
}

func TestProjectsV2ItemRestoredLongAfterItWasArchivedIsNotAddedWhateverTheProjectsTimestamp(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	h.fx.advance(time.Hour)
	item := h.fx.addItem("ISSUE")
	h.fx.advance(5 * time.Second)
	h.fx.archive(item)

	// The project's timestamp is that of the archiving, a few seconds after the
	// item was created, and long before the project is first watched.
	h.fx.advance(2 * time.Hour)
	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)
	itemEvents := h.subscribe(EventProjectsV2ItemChanged)

	got := h.change(func() { h.fx.unarchive(item) }, lifecycle, itemEvents)
	assert.Equal(t, [][]string{
		{fmt.Sprintf("item_updated item=%d", item.id)},
		{fmt.Sprintf("item.restored item=%d", item.id)},
	}, got)
}

func TestProjectsV2PollingOneEventNeverHidesAnotherEventsChanges(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	item := h.fx.addItem("ISSUE")
	h.fx.advance(time.Minute)
	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)
	statusUpdates := h.subscribe(EventProjectsV2StatusUpdateChanged)

	// The status update poll makes the read of the day, which is then within the
	// probe interval of the item event's poll.
	h.fx.advance(6 * time.Second)
	h.fx.setValue(item, fixturePriorityField)
	probes := h.fx.probes
	assert.Equal(t, []string{}, statusUpdates.seen())
	assert.Equal(t, []string{fmt.Sprintf("field_set item=%d field=901 status=false", item.id)}, lifecycle.seen())
	assert.Equal(t, probes+1, h.fx.probes, "and it is the only read of the project")

	// Status updates polled more often than the probe interval, as the client of
	// a busy project does, do not keep the project's items from being read.
	for range 4 {
		h.fx.advance(3 * time.Second)
		statusUpdates.seen()
	}
	h.fx.setValue(item, fixtureStatusField)
	h.fx.advance(6 * time.Second)
	statusUpdates.seen()
	assert.Equal(t, []string{fmt.Sprintf("field_set item=%d field=900 status=true", item.id)}, lifecycle.seen())
}

func TestProjectsV2ProjectChangesAreReported(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	h.fx.addItem("ISSUE")
	h.fx.advance(time.Minute)
	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)

	tests := []struct {
		name   string
		mutate func()
		want   []string
	}{
		{"title edited", func() { h.fx.project.Title = "Renamed"; h.fx.touch() }, []string{"edited"}},
		{"description edited", func() { h.fx.project.ShortDescription = "About"; h.fx.touch() }, []string{"edited"}},
		{"visibility changed", func() { h.fx.project.Public = true; h.fx.touch() }, []string{"edited"}},
		{"readme edited", func() { h.fx.readme = "# Plan"; h.fx.touch() }, []string{"edited"}},
		{"closed", func() { h.fx.project.Closed, h.fx.project.ClosedAt = true, h.fx.now; h.fx.touch() }, []string{"closed"}},
		{"reopened", func() { h.fx.project.Closed = false; h.fx.touch() }, []string{"reopened"}},
		{"an unchanged project", func() {}, []string{}},
	}
	for _, tc := range tests {
		got := h.change(tc.mutate, lifecycle)
		assert.Equal(t, [][]string{tc.want}, got, tc.name)
	}
}

func TestProjectsV2StatusUpdatesAreReported(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	h.fx.addItem("ISSUE")
	h.fx.advance(time.Minute)
	statusUpdates := h.subscribe(EventProjectsV2StatusUpdateChanged)

	var id string
	got := h.change(func() { id = h.fx.postStatusUpdate("ON_TRACK") }, statusUpdates)
	assert.Equal(t, [][]string{{"status_update.created " + id + " ON_TRACK"}}, got)

	got = h.change(func() { h.fx.editStatusUpdate(id, "AT_RISK") }, statusUpdates)
	assert.Equal(t, [][]string{{"status_update.edited " + id + " AT_RISK"}}, got)

	got = h.change(func() { h.fx.deleteStatusUpdate(id) }, statusUpdates)
	assert.Equal(t, [][]string{{"status_update.deleted " + id + " AT_RISK"}}, got)

	var odd string
	got = h.change(func() { odd = h.fx.postStatusUpdate("A_STATUS_FROM_THE_FUTURE") }, statusUpdates)
	assert.Equal(t, [][]string{{"status_update.created " + odd + " "}}, got, "a status the contract does not know is left out, not delivered")

	assert.Zero(t, h.fx.walks, "status updates are read without reading the project's items")
	assert.Zero(t, h.fx.itemReads)
}

func TestProjectsV2StatusUpdatePushedOutOfTheWindowIsNotDeleted(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	for range projectStatusUpdateWindow {
		h.fx.advance(time.Second)
		h.fx.postStatusUpdate("ON_TRACK")
	}
	h.fx.advance(time.Minute)
	statusUpdates := h.subscribe(EventProjectsV2StatusUpdateChanged)

	var id string
	got := h.change(func() { id = h.fx.postStatusUpdate("AT_RISK") }, statusUpdates)
	assert.Equal(t, [][]string{{"status_update.created " + id + " AT_RISK"}}, got, "the oldest update leaving the window is not a deletion")
}

func TestProjectsV2DeletingAStatusUpdateDoesNotCreateAnOlderOne(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	var ids []string
	for range projectStatusUpdateWindow + 2 {
		h.fx.advance(time.Minute)
		ids = append(ids, h.fx.postStatusUpdate("ON_TRACK"))
	}
	h.fx.advance(time.Minute)
	statusUpdates := h.subscribe(EventProjectsV2StatusUpdateChanged)

	newest := ids[len(ids)-1]
	got := h.change(func() { h.fx.deleteStatusUpdate(newest) }, statusUpdates)
	assert.Equal(t, [][]string{{"status_update.deleted " + newest + " ON_TRACK"}}, got,
		"the older update that comes into view was there all along, it was not created")

	var created string
	got = h.change(func() { created = h.fx.postStatusUpdate("AT_RISK") }, statusUpdates)
	assert.Equal(t, [][]string{{"status_update.created " + created + " AT_RISK"}}, got, "creations are still reported once the window has shifted")
}

func TestProjectsV2StatusUpdatesCreatedInTheSameSecondAreNotTakenForDeleted(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	for i := range projectStatusUpdateWindow {
		if i != 1 {
			h.fx.advance(time.Second)
		}
		h.fx.postStatusUpdate("ON_TRACK")
	}
	h.fx.advance(time.Minute)
	statusUpdates := h.subscribe(EventProjectsV2StatusUpdateChanged)

	// The oldest update leaves the window, and shares its creation second with
	// the one that is now the oldest in it, so that it cannot be told from a
	// deletion by time.
	var id string
	got := h.change(func() { id = h.fx.postStatusUpdate("AT_RISK") }, statusUpdates)
	assert.Equal(t, [][]string{{"status_update.created " + id + " AT_RISK"}}, got)
}

func TestProjectsV2ProjectRemovedAndRestored(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	h.fx.addItem("ISSUE")
	h.fx.advance(time.Minute)
	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)
	itemEvents := h.subscribe(EventProjectsV2ItemChanged)
	statusUpdates := h.subscribe(EventProjectsV2StatusUpdateChanged)

	h.fx.advance(6 * time.Second)
	h.fx.missing = true
	assert.Equal(t, []string{"removed"}, lifecycle.seen(), "removal is reported once")
	for _, s := range []*projectSubscription{itemEvents, statusUpdates} {
		_, err := s.pollErr(0, 0)
		code, _ := rpcCode(t, err)
		assert.Equal(t, int64(events.CodeNotFound), code, "events that have nothing to report for a removal end with it")
	}
	_, err := lifecycle.pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code, "once reported, the project is not found")

	h.fx.advance(6 * time.Second)
	h.fx.missing = false
	h.fx.touch()
	assert.Equal(t, []string{"restored"}, lifecycle.seen(), "a project that becomes readable again is restored")
	assert.Equal(t, []string{}, itemEvents.seen())
}

func TestProjectsV2ProjectCanBeRemovedAndRestoredRepeatedly(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	h.fx.addItem("ISSUE")
	h.fx.advance(time.Minute)
	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)

	// Regaining access does not change the project's own timestamp.
	for round := 1; round <= 3; round++ {
		h.fx.advance(10 * time.Minute)
		h.fx.missing = true
		assert.Equal(t, []string{"removed"}, lifecycle.seen(), "removal %d", round)
		_, err := lifecycle.pollErr(0, 0)
		code, _ := rpcCode(t, err)
		assert.Equal(t, int64(events.CodeNotFound), code, "once reported, removal %d ends the subscription's view of the project", round)

		h.fx.advance(10 * time.Minute)
		h.fx.missing = false
		got := describeProjectEvents(lifecycle.poll(0, time.Minute).Events)
		assert.Equal(t, []string{"restored"}, got, "restoration %d is reported, and is recent whatever the project's timestamp says", round)
	}
}

func TestProjectsV2ProjectCreatedWhileWatched(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	h.fx.missing = true
	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)
	assert.Equal(t, []string{}, lifecycle.seen())

	h.fx.advance(10 * time.Second)
	h.fx.missing = false
	h.fx.project.CreatedAt = h.fx.now
	h.fx.addItem("ISSUE")
	assert.Equal(t, []string{"created"}, lifecycle.seen(), "what the project already holds when it appears is not reported")

	var added *fixtureItem
	got := h.change(func() { added = h.fx.addItem("ISSUE") }, lifecycle)
	assert.Equal(t, [][]string{{fmt.Sprintf("item_added item=%d", added.id)}}, got)
}

func TestProjectsV2UnknownOwnerIsNotFound(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	h.fx.ownerMissing = true
	_, err := h.registry.Poll(context.Background(), events.PollParams{Name: EventProjectsV2LifecycleChanged, Arguments: json.RawMessage(`{"owner":"nobody","project_number":1}`)})
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code)
}

func TestProjectsV2ReadsAreSharedAndThrottled(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	item := h.fx.addItem("ISSUE")
	h.fx.advance(time.Minute)

	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)
	itemEvents := h.subscribe(EventProjectsV2ItemChanged)
	statusUpdates := h.subscribe(EventProjectsV2StatusUpdateChanged)
	assert.Equal(t, 1, h.fx.probes, "three subscriptions to one project are one read")
	assert.Equal(t, 1, h.fx.walks)
	assert.Equal(t, 1, h.fx.itemReads)

	h.fx.advance(2 * time.Second)
	h.fx.setValue(item, fixturePriorityField)
	for _, s := range []*projectSubscription{lifecycle, itemEvents, statusUpdates} {
		assert.Equal(t, []string{}, s.seen())
	}
	assert.Equal(t, 1, h.fx.probes, "polls within the probe interval read nothing")

	h.fx.advance(4 * time.Second)
	assert.Equal(t, []string{fmt.Sprintf("field_set item=%d field=901 status=false", item.id)}, lifecycle.seen())
	assert.Equal(t, []string{}, itemEvents.seen())
	assert.Equal(t, []string{}, statusUpdates.seen())
	assert.Equal(t, 2, h.fx.probes, "and one read serves every event type after it")
	assert.Equal(t, 2, h.fx.walks)
	assert.Equal(t, 2, h.fx.itemReads)

	// A refresh that found changes is repeated once, for changes the item list
	// was too slow to show; after that an unchanged project costs one read.
	h.fx.advance(6 * time.Second)
	assert.Equal(t, []string{}, lifecycle.seen())
	assert.Equal(t, 3, h.fx.probes)
	assert.Equal(t, 3, h.fx.walks)
	h.fx.advance(6 * time.Second)
	assert.Equal(t, []string{}, lifecycle.seen())
	assert.Equal(t, 4, h.fx.probes)
	assert.Equal(t, 3, h.fx.walks, "an unchanged project costs the one cheap read")
}

func TestProjectsV2StatusUpdatesNeverReadItemsUntilAnItemEventIsWanted(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	item := h.fx.addItem("ISSUE")
	h.fx.advance(time.Minute)
	statusUpdates := h.subscribe(EventProjectsV2StatusUpdateChanged)
	h.change(func() { h.fx.setValue(item, fixturePriorityField) }, statusUpdates)
	assert.Zero(t, h.fx.walks)

	h.fx.advance(6 * time.Second)
	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)
	assert.Equal(t, 1, h.fx.walks, "items are read when an item event is first subscribed to")
	h.fx.advance(6 * time.Second)
	assert.Equal(t, []string{}, lifecycle.seen(), "and what was there then is not reported")
}

func TestProjectsV2ChangesInTheSameSecondAreNotMissed(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	item := h.fx.addItem("ISSUE")
	h.fx.advance(time.Minute)
	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)

	h.fx.advance(6 * time.Second)
	h.fx.setValue(item, fixturePriorityField)
	assert.Equal(t, []string{fmt.Sprintf("field_set item=%d field=901 status=false", item.id)}, lifecycle.seen())

	// Timestamps have a resolution of a second, so a second change in the same
	// second leaves them as they were.
	h.fx.setValue(item, fixtureStatusField)
	h.fx.advance(6 * time.Second)
	assert.Equal(t, []string{fmt.Sprintf("field_set item=%d field=900 status=true", item.id)}, lifecycle.seen())

	h.fx.advance(6 * time.Second)
	assert.Equal(t, []string{}, lifecycle.seen())
	walks := h.fx.walks
	h.fx.advance(6 * time.Second)
	assert.Equal(t, []string{}, lifecycle.seen())
	assert.Equal(t, walks, h.fx.walks, "the extra reads stop once nothing more is found")
}

func TestProjectsV2LargeProjectsArePagedAndPacedByCost(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	h.fx.pageSize = 2
	for range 7 {
		h.fx.addItem("ISSUE")
	}
	h.fx.advance(time.Minute)
	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)
	assert.Equal(t, 4, h.fx.walks, "every page of the listing is read")

	// A project is read less often the more pages it takes to read.
	h.fx.advance(6 * time.Second)
	added := h.fx.addItem("ISSUE")
	assert.Equal(t, []string{}, lifecycle.seen(), "a refresh is not made before the project's gap has passed")
	assert.Equal(t, 4, h.fx.walks)

	h.fx.advance(projectsRefreshGap(4))
	assert.Equal(t, []string{fmt.Sprintf("item_added item=%d", added.id)}, lifecycle.seen())
	assert.Equal(t, 8, h.fx.walks, "every page of the listing is read again")
}

func TestProjectsV2RefusesProjectsTooLargeToWatch(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	h.fx.itemCount = projectsMaxItems + 1

	for _, name := range []string{EventProjectsV2LifecycleChanged, EventProjectsV2ItemChanged} {
		_, err := h.registry.Poll(context.Background(), events.PollParams{Name: name, Arguments: json.RawMessage(`{"owner":"fixture","project_number":3}`)})
		code, _ := rpcCode(t, err)
		assert.Equal(t, int64(events.CodeResourceExhausted), code, name)
	}
	statusUpdates := h.subscribe(EventProjectsV2StatusUpdateChanged)
	assert.Equal(t, []string{}, statusUpdates.seen(), "status updates do not depend on the number of items")
}

func TestProjectsV2FailedReadsLoseNothing(t *testing.T) {
	t.Parallel()
	h := newProjectsHarness(t)
	item := h.fx.addItem("ISSUE")
	h.fx.advance(time.Minute)
	lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)

	for i, failing := range []string{"items", "walk"} {
		h.fx.advance(6 * time.Second)
		h.fx.setValue(item, fixturePriorityField)
		h.fx.errs[failing] = errors.New("boom")
		_, err := lifecycle.pollErr(0, 0)
		require.Error(t, err, failing)

		delete(h.fx.errs, failing)
		h.fx.advance(6 * time.Second)
		action := []string{"field_set", "field_changed"}[i]
		assert.Equal(t, []string{fmt.Sprintf("%s item=%d field=901 status=false", action, item.id)}, lifecycle.seen(), "the change is reported once the read works: "+failing)
		assert.Equal(t, []string{}, lifecycle.seen(), "and only once: "+failing)
	}
}

// githubMessage is an error as GitHub words it, capitalized and with a full
// stop, which is how the error classification has to recognise it.
func githubMessage(message string) error { return errors.New(message) }

func TestProjectsV2UpstreamFailuresAreClassified(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		code int64
	}{
		{"project not found", githubMessage("Could not resolve to a ProjectV2 with the number 3."), events.CodeNotFound},
		{"owner not found", errProjectsOwnerNotFound, events.CodeNotFound},
		{"rate limit", githubMessage("API rate limit already exceeded for user ID 1."), events.CodeResourceExhausted},
		{"secondary rate limit", errors.New("You have exceeded a secondary rate limit"), events.CodeResourceExhausted},
		{"bad credentials", errors.New("non-200 OK status code: 401 Unauthorized body: \"Bad credentials\""), events.CodeForbidden},
		{"forbidden", errors.New("non-200 OK status code: 403 Forbidden body: \"\""), events.CodeForbidden},
		{"missing scope", githubMessage("Your token has not been granted the required scopes to execute this query."), events.CodeForbidden},
		{"integration access", errors.New("Resource not accessible by integration"), events.CodeForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newProjectsHarness(t)
			h.fx.errs["probe"] = tc.err
			_, err := h.registry.Poll(context.Background(), events.PollParams{Name: EventProjectsV2LifecycleChanged, Arguments: json.RawMessage(`{"owner":"fixture","project_number":3}`)})
			code, _ := rpcCode(t, err)
			assert.Equal(t, tc.code, code)
		})
	}

	t.Run("anything else is an internal error that says what failed", func(t *testing.T) {
		h := newProjectsHarness(t)
		h.fx.errs["probe"] = errors.New("connection reset")
		_, err := h.registry.Poll(context.Background(), events.PollParams{Name: EventProjectsV2LifecycleChanged, Arguments: json.RawMessage(`{"owner":"fixture","project_number":3}`)})
		require.Error(t, err)
		var rpc *jsonrpc.Error
		assert.False(t, errors.As(err, &rpc))
		assert.Contains(t, err.Error(), "reading project")
	})
}

func TestProjectsV2PositionsAreHandledAsTheyAreIssued(t *testing.T) {
	t.Parallel()

	t.Run("a position from another tracker reports a gap and starts again from now", func(t *testing.T) {
		h := newProjectsHarness(t)
		item := h.fx.addItem("ISSUE")
		h.fx.advance(time.Minute)
		lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)

		h.restart()
		h.fx.advance(6 * time.Second)
		h.fx.setValue(item, fixturePriorityField)
		out := lifecycle.poll(0, 0)
		assert.True(t, out.Truncated, "events may have been skipped")
		assert.Empty(t, out.Events)

		got := h.change(func() { h.fx.setValue(item, fixtureStatusField) }, lifecycle)
		assert.Equal(t, [][]string{{fmt.Sprintf("field_set item=%d field=900 status=true", item.id)}}, got)
	})

	t.Run("a state that is not this tracker's is refused", func(t *testing.T) {
		h := newProjectsHarness(t)
		h.fx.addItem("ISSUE")
		h.fx.advance(time.Minute)
		h.subscribe(EventProjectsV2LifecycleChanged)
		var epoch string
		for _, tr := range h.trackers.byKey {
			epoch = tr.epoch
		}
		args := ProjectsV2Args{Owner: "fixture", ProjectNumber: 3}
		for _, state := range []string{`{`, fmt.Sprintf(`{"e":%q,"s":99}`, epoch)} {
			_, err := h.source.poll(context.Background(), EventProjectsV2LifecycleChanged, args, events.PollRequest{State: json.RawMessage(state)})
			code, _ := rpcCode(t, err)
			assert.Equal(t, int64(jsonrpc.CodeInvalidParams), code, state)
		}
	})
}

func TestProjectsV2BatchesAndAgeLimits(t *testing.T) {
	t.Parallel()

	t.Run("max events pages through a burst without repeats", func(t *testing.T) {
		h := newProjectsHarness(t)
		h.fx.addItem("ISSUE")
		h.fx.advance(time.Minute)
		lifecycle := h.subscribe(EventProjectsV2LifecycleChanged)

		h.fx.advance(6 * time.Second)
		var want []string
		for range 5 {
			want = append(want, fmt.Sprintf("item_added item=%d", h.fx.addItem("ISSUE").id))
		}
		var got []string
		for i, wantMore := range []bool{true, true, false} {
			out := lifecycle.poll(2, 0)
			assert.Equal(t, wantMore, out.HasMore, "batch %d", i)
			got = append(got, describeProjectEvents(out.Events)...)
		}
		assert.Equal(t, want, got)
	})

	t.Run("max age skips what is older and says so", func(t *testing.T) {
		h := newProjectsHarness(t)
		item := h.fx.addItem("ISSUE")
		h.fx.advance(time.Minute)
		reader := h.subscribe(EventProjectsV2LifecycleChanged)
		other := h.subscribe(EventProjectsV2LifecycleChanged)

		h.fx.advance(6 * time.Second)
		h.fx.setValue(item, fixturePriorityField)
		assert.Len(t, reader.poll(0, 0).Events, 1)

		h.fx.advance(10 * time.Minute)
		h.fx.setValue(item, fixtureStatusField)
		out := other.poll(0, time.Minute)
		assert.True(t, out.Truncated)
		assert.Equal(t, []string{fmt.Sprintf("field_set item=%d field=900 status=true", item.id)}, describeProjectEvents(out.Events))
	})
}

// fixedClientReader is a reader over one GraphQL client, as stdio and embedders
// have, which carry no token in the context of their polls.
type fixedClientReader struct {
	*projectsFixture
	client *githubv4.Client
}

func (r fixedClientReader) graphQLClient() *githubv4.Client { return r.client }

type projectsTestWho struct{}

func TestProjectsV2NeverSharesWhatOneCredentialReadWithAnother(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"tokens", "fixed clients"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			allowed, denied := newProjectsFixture(), newProjectsFixture()
			denied.missing = true
			item := allowed.addItem("ISSUE")
			allowed.advance(time.Minute)

			clients := map[string]*githubv4.Client{"can-read": githubv4.NewClient(nil), "cannot-read": githubv4.NewClient(nil)}
			trackers := newProjectTrackers()
			source := newProjectsEventSource(func(ctx context.Context) (projectsReader, error) {
				who, _ := ctx.Value(projectsTestWho{}).(string)
				fx := denied
				if who == "can-read" {
					fx = allowed
				} else {
					denied.now = allowed.now
				}
				return fixedClientReader{projectsFixture: fx, client: clients[who]}, nil
			}, trackers, func() time.Time { return allowed.now })
			h := &projectsHarness{t: t, fx: allowed, trackers: trackers, source: source, registry: projectsRegistry(t, source.backends())}

			as := func(who string) context.Context {
				ctx := context.WithValue(context.Background(), projectsTestWho{}, who)
				if mode == "tokens" {
					ctx = ghcontext.WithTokenInfo(ctx, &ghcontext.TokenInfo{Token: who})
				}
				return ctx
			}
			reader := h.subscribeAs(as("can-read"), EventProjectsV2LifecycleChanged)
			outsider := h.subscribeAs(as("cannot-read"), EventProjectsV2LifecycleChanged)

			allowed.advance(6 * time.Second)
			allowed.setValue(item, fixturePriorityField)
			assert.Equal(t, []string{fmt.Sprintf("field_set item=%d field=901 status=false", item.id)}, reader.seen())
			assert.Equal(t, []string{}, outsider.seen(), "a caller that cannot read the project is told nothing of it")
			assert.Positive(t, denied.probes, "access is checked with the caller's own credential")
			assert.Len(t, trackers.byKey, 2, "each credential has its own tracker")
			for key := range trackers.byKey {
				assert.NotContains(t, key.credential.token, "can-read", "credentials are not kept")
				if mode == "tokens" {
					assert.NotEmpty(t, key.credential.token)
					assert.Nil(t, key.credential.client)
				} else {
					assert.Empty(t, key.credential.token)
					assert.NotNil(t, key.credential.client, "a connection without a token is told apart by its client")
				}
			}
		})
	}
}

func TestProjectsV2TrackersAreBounded(t *testing.T) {
	t.Parallel()
	credential := func(name string) projectsCredential { return projectsCredential{token: name} }
	key := func(c projectsCredential, number int) projectTrackerKey {
		return projectTrackerKey{credential: c, owner: "o", number: number}
	}
	held := func(trackers *projectTrackers, c projectsCredential) int {
		n := 0
		for k := range trackers.byKey {
			if k.credential == c {
				n++
			}
		}
		return n
	}

	t.Run("a credential replaces its own least recently used", func(t *testing.T) {
		trackers := newProjectTrackers()
		now := projectsTestEpoch
		for i := range projectsMaxTrackersPerCredential + 10 {
			now = now.Add(time.Second)
			trackers.get(key(credential("a"), i+1), now)
		}
		assert.Equal(t, projectsMaxTrackersPerCredential, held(trackers, credential("a")))
		assert.NotContains(t, trackers.byKey, key(credential("a"), 1), "the least recently used goes first")
		assert.Contains(t, trackers.byKey, key(credential("a"), projectsMaxTrackersPerCredential+10))
	})

	t.Run("asking about many projects cannot push out another credential's", func(t *testing.T) {
		trackers := newProjectTrackers()
		now := projectsTestEpoch
		victim := key(credential("victim"), 1)
		trackers.get(victim, now)
		for i := range 4 * projectsMaxTrackers {
			now = now.Add(time.Second)
			trackers.get(key(credential("attacker"), i+1), now)
		}
		assert.Contains(t, trackers.byKey, victim)
		assert.Equal(t, projectsMaxTrackersPerCredential, held(trackers, credential("attacker")))
	})

	t.Run("a full process gives up the share of the credential holding the most", func(t *testing.T) {
		trackers := newProjectTrackers()
		now := projectsTestEpoch
		for c, n := range map[string]int{"big": projectsMaxTrackersPerCredential, "middle": 50, "small": projectsMaxTrackers - projectsMaxTrackersPerCredential - 50} {
			for i := range n {
				now = now.Add(time.Second)
				trackers.get(key(credential(c), i+1), now)
			}
		}
		require.Len(t, trackers.byKey, projectsMaxTrackers)

		now = now.Add(time.Second)
		trackers.get(key(credential("newcomer"), 1), now)
		assert.Len(t, trackers.byKey, projectsMaxTrackers)
		assert.Equal(t, 1, held(trackers, credential("newcomer")))
		assert.Equal(t, projectsMaxTrackersPerCredential-1, held(trackers, credential("big")))
		assert.Equal(t, 50, held(trackers, credential("middle")))
	})

	t.Run("idle trackers are forgotten", func(t *testing.T) {
		trackers := newProjectTrackers()
		trackers.get(key(credential("a"), 1), projectsTestEpoch)
		trackers.get(key(credential("b"), 1), projectsTestEpoch.Add(projectsTrackerIdle+time.Second))
		assert.Len(t, trackers.byKey, 1)
	})
}

func TestProjectsV2MovedItems(t *testing.T) {
	t.Parallel()
	bumped := func(ids ...string) map[string]bool {
		m := map[string]bool{}
		for _, id := range ids {
			m[id] = true
		}
		return m
	}
	tests := []struct {
		name     string
		old, new string
		bumped   map[string]bool
		want     string
	}{
		{"unchanged", "abcd", "abcd", nil, ""},
		{"an item moved to the front", "abcde", "eabcd", bumped("e"), "e"},
		{"an item moved to the back", "abcd", "bcda", bumped("a"), "a"},
		{"an item moved to the middle", "abcde", "bcade", bumped("a"), "a"},
		{"removal is not movement", "abcd", "abd", nil, ""},
		{"addition is not movement", "abcd", "abxcd", bumped("x"), ""},
		{"edited items that stayed are not moved", "abcd", "abcd", bumped("b", "c"), ""},
		{"only an item that changed can have moved", "abcd", "bcda", nil, ""},
		{"two moves", "abcdef", "cdefab", bumped("a", "b"), "ab"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			split := func(s string) []string { return strings.Split(s, "") }
			got := strings.Join(movedProjectItems(split(tc.old), split(tc.new), tc.bumped), "")
			assert.Equal(t, tc.want, got)
		})
	}

	t.Run("a swap is one move", func(t *testing.T) {
		got := movedProjectItems([]string{"a", "b", "c"}, []string{"b", "a", "c"}, bumped("a", "b"))
		assert.Len(t, got, 1)
	})
}
