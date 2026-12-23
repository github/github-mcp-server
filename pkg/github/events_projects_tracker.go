package github

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
)

const (
	// projectsProbeInterval is the shortest time between reads of one project
	// from GitHub, however many subscriptions and polls ask for it.
	projectsProbeInterval = 5 * time.Second
	// projectsPollInterval is the wait recommended to clients between polls.
	projectsPollInterval = 15 * time.Second
	// projectsRefreshGapPerPage spaces refreshes of a large project: a refresh
	// reads a page of items per hundred, so a project is read less often the
	// more it costs, which keeps a busy board from using up the rate limit.
	projectsRefreshGapPerPage = 4 * time.Second
	// projectsMaxItems is the most non-archived items of a project that are
	// watched for item changes. A refresh reads every one of them.
	projectsMaxItems = 2000
	// projectsMaxArchivedItems bounds the archived items remembered so that
	// restoring one is recognised.
	projectsMaxArchivedItems = 1000
	// projectsIndexLag is how far the item list can lag a change. An item newer
	// than the last read of the project, by this margin, was added rather than
	// restored.
	projectsIndexLag = 30 * time.Second
	// projectsMaxLog is how many changes a tracker retains for cursors to read.
	projectsMaxLog = 1000
	// projectsMaxTrackers and projectsTrackerIdle bound how many projects are
	// tracked at once and for how long without a poll.
	projectsMaxTrackers = 128
	projectsTrackerIdle = 15 * time.Minute

	projectItemTypeDraft = "DRAFT_ISSUE"
)

// projectTrackerKey identifies what is tracked. The principal is part of it so
// that a project is only ever read for, and its changes only ever served to, a
// caller that can read it: every read is made with the caller's own token, and
// what one credential read is never handed to another.
type projectTrackerKey struct {
	principal string
	owner     string
	number    int
}

// projectTrackers holds the trackers of a process. Poll state of an HTTP
// deployment lives here rather than in the per-request server, which does not
// outlive a request.
type projectTrackers struct {
	mu    sync.Mutex
	byKey map[projectTrackerKey]*projectTracker
}

func newProjectTrackers() *projectTrackers {
	return &projectTrackers{byKey: map[projectTrackerKey]*projectTracker{}}
}

// get returns the tracker for a key, creating it when there is none, and
// forgets trackers that have been idle or that exceed the bound.
func (r *projectTrackers) get(key projectTrackerKey, now time.Time) *projectTracker {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, t := range r.byKey {
		if now.Sub(t.usedAt) > projectsTrackerIdle {
			delete(r.byKey, k)
		}
	}
	t, ok := r.byKey[key]
	if !ok {
		if len(r.byKey) >= projectsMaxTrackers {
			var oldest projectTrackerKey
			var at time.Time
			first := true
			for k, candidate := range r.byKey {
				if first || candidate.usedAt.Before(at) {
					oldest, at, first = k, candidate.usedAt, false
				}
			}
			delete(r.byKey, oldest)
		}
		t = &projectTracker{epoch: newProjectEpoch()}
		r.byKey[key] = t
	}
	t.usedAt = now
	return t
}

func newProjectEpoch() string {
	var b [6]byte
	// crypto/rand does not fail on supported platforms; a zero epoch would only
	// make cursors of different trackers compare equal.
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// projectLogEntry is a change a tracker observed, numbered in the order they
// were observed.
type projectLogEntry struct {
	seq        uint64
	occurrence events.Occurrence
}

// projectTracker follows one project for one caller. It reads GitHub at most
// once per projectsProbeInterval however many polls and event types use it, and
// turns the differences between what it read and what it read before into
// occurrences, numbered so that any number of cursors can follow the log.
//
// The state is in memory. A cursor names its tracker's epoch, so a poll that
// reaches a different tracker (a restart, an eviction, another process) is told
// that events may have been skipped and starts again from now.
type projectTracker struct {
	usedAt time.Time // guarded by the registry

	mu    sync.Mutex
	epoch string
	seq   uint64
	// base is the sequence number of the newest entry no longer in log.
	base uint64
	log  []projectLogEntry

	snap *projectSnapshot
	// missingSeen records that the project was not readable at an earlier read,
	// so that its appearance is reported as creation.
	missingSeen bool
	gone        bool
	goneSeq     uint64

	lastProbe   time.Time
	nextRefresh time.Time
	// recheck asks for one more read of what changed in the last, because
	// timestamps have one-second resolution and the item list lags changes.
	recheck bool
}

// projectSnapshot is what was last read of a project.
type projectSnapshot struct {
	id               uint64
	updatedAt        time.Time
	closed           bool
	title            string
	shortDescription string
	public           bool
	template         bool
	itemCount        int
	statusUpdates    []projectStatusUpdate

	// items and order are nil until the project's items are first read, which
	// happens only for events that report them.
	items  map[string]*projectItemSnap
	order  []string
	readme [sha256.Size]byte
}

type projectItemSnap struct {
	id        uint64
	typ       string
	archived  bool
	createdAt time.Time
	updatedAt time.Time
	values    map[uint64]projectFieldValue
	// recheck asks for the item's values to be read again at the next refresh.
	recheck bool
}

// projectWalk is a complete read of a project's non-archived items.
type projectWalk struct {
	items  map[string]projectItemInfo
	order  []string
	readme [sha256.Size]byte
	pages  int
}

// sync brings the tracker up to date with GitHub, reading it only when the last
// read is older than projectsProbeInterval. Changes it observes are appended to
// the log even when a later step fails, so that they are not lost.
func (t *projectTracker) sync(ctx context.Context, reader projectsReader, args ProjectsV2Args, now time.Time, needItems bool) error {
	itemsPending := needItems && t.snap != nil && t.snap.items == nil
	if !t.lastProbe.IsZero() && now.Sub(t.lastProbe) < projectsProbeInterval && !itemsPending {
		return nil
	}

	var changes []events.Occurrence
	defer func() { t.commit(changes) }()

	probe, err := reader.probe(ctx, args.Owner, args.ProjectNumber)
	if err != nil {
		return projectsAPIError("reading project", err)
	}
	t.lastProbe = now

	if probe == nil {
		switch {
		case t.snap != nil && !t.gone:
			changes = append(changes, projectOccurrence(t.snap.id, ProjectActionRemoved, now, 0, 0, nil))
			t.gone = true
		case t.snap == nil:
			t.missingSeen = true
		}
		return nil
	}

	switch {
	case t.snap == nil:
		t.snap = snapshotOfProject(probe)
		if t.missingSeen {
			changes = append(changes, projectOccurrence(probe.ID, ProjectActionCreated, probe.CreatedAt, 0, 0, nil))
			t.missingSeen = false
		}
	case t.gone:
		changes = append(changes, projectOccurrence(probe.ID, ProjectActionRestored, probe.UpdatedAt, 0, 0, nil))
		t.gone = false
		t.snap = snapshotOfProject(probe)
	default:
		changes = t.diffProject(probe, changes)
		changes = t.diffStatusUpdates(probe, changes)
	}

	if !needItems {
		return nil
	}
	if probe.ItemCount > projectsMaxItems {
		return events.ResourceExhausted("the project has too many items to watch for item changes", "projectItems", projectsMaxItems)
	}
	if t.snap.items == nil {
		return t.baselineItems(ctx, reader, args, probe, now)
	}
	if (probe.UpdatedAt.Equal(t.snap.updatedAt) && probe.ItemCount == t.snap.itemCount && !t.recheck) || now.Before(t.nextRefresh) {
		return nil
	}
	var refreshed []events.Occurrence
	refreshed, err = t.refresh(ctx, reader, args, probe, now)
	changes = append(changes, refreshed...)
	return err
}

func snapshotOfProject(p *projectProbe) *projectSnapshot {
	return &projectSnapshot{
		id:               p.ID,
		updatedAt:        p.UpdatedAt,
		closed:           p.Closed,
		title:            p.Title,
		shortDescription: p.ShortDescription,
		public:           p.Public,
		template:         p.Template,
		itemCount:        p.ItemCount,
		statusUpdates:    p.StatusUpdates,
	}
}

// commit numbers changes and appends them to the log, oldest first.
func (t *projectTracker) commit(changes []events.Occurrence) {
	if len(changes) == 0 {
		return
	}
	sort.SliceStable(changes, func(i, j int) bool { return changes[i].Timestamp.Before(changes[j].Timestamp) })
	for _, occurrence := range changes {
		if t.hasEvent(occurrence.EventID) {
			continue
		}
		t.seq++
		t.log = append(t.log, projectLogEntry{seq: t.seq, occurrence: occurrence})
		if t.gone && t.goneSeq == 0 {
			if data, ok := occurrence.Data.(ProjectLifecycleChangedData); ok && data.Action == ProjectActionRemoved {
				t.goneSeq = t.seq
			}
		}
	}
	if len(t.log) > projectsMaxLog {
		drop := len(t.log) - projectsMaxLog
		t.base = t.log[drop-1].seq
		t.log = slices.Clone(t.log[drop:])
	}
}

func (t *projectTracker) hasEvent(id string) bool {
	return slices.ContainsFunc(t.log, func(e projectLogEntry) bool { return e.occurrence.EventID == id })
}

func projectOccurrence(projectID uint64, action string, at time.Time, itemID, fieldID uint64, isStatus *bool) events.Occurrence {
	parts := []string{projectEventTime(at)}
	if itemID != 0 {
		parts = []string{strconv.FormatUint(itemID, 10)}
		if fieldID != 0 {
			parts = append(parts, strconv.FormatUint(fieldID, 10))
		}
		parts = append(parts, projectEventTime(at))
	}
	return NewProjectLifecycleOccurrence(ProjectEventID(projectID, action, parts...), ProjectLifecycleChangedData{
		ProjectID: projectID, Action: action, ItemID: itemID, FieldID: fieldID, IsStatus: isStatus,
	}, at)
}

func projectItemOccurrence(projectID, itemID uint64, action string, at time.Time) events.Occurrence {
	return NewProjectItemOccurrence(
		ProjectEventID(projectID, "item_"+action, strconv.FormatUint(itemID, 10), projectEventTime(at)),
		ProjectItemChangedData{ProjectID: projectID, ItemID: itemID, Action: action}, at)
}

// diffProject reports a project being closed, reopened or edited. Everything it
// compares is in the cheap read, so it never waits for an items refresh. The
// readme is compared by refresh, which reads it.
func (t *projectTracker) diffProject(p *projectProbe, changes []events.Occurrence) []events.Occurrence {
	s := t.snap
	if p.Closed != s.closed {
		if p.Closed {
			at := p.ClosedAt
			if at.IsZero() {
				at = p.UpdatedAt
			}
			changes = append(changes, projectOccurrence(s.id, ProjectActionClosed, at, 0, 0, nil))
		} else {
			changes = append(changes, projectOccurrence(s.id, ProjectActionReopened, p.UpdatedAt, 0, 0, nil))
		}
		s.closed = p.Closed
	}
	if p.Title != s.title || p.ShortDescription != s.shortDescription || p.Public != s.public || p.Template != s.template {
		changes = append(changes, projectOccurrence(s.id, ProjectActionEdited, p.UpdatedAt, 0, 0, nil))
		s.title, s.shortDescription, s.public, s.template = p.Title, p.ShortDescription, p.Public, p.Template
	}
	return changes
}

// diffStatusUpdates compares the newest status updates with those last read:
// an update that is new was created, one whose timestamp moved was edited, and
// one that is gone from a window that still reaches back to it was deleted.
// Status updates do not change the project's own timestamp, so this runs on
// every read.
func (t *projectTracker) diffStatusUpdates(p *projectProbe, changes []events.Occurrence) []events.Occurrence {
	s := t.snap
	previous := make(map[string]projectStatusUpdate, len(s.statusUpdates))
	for _, u := range s.statusUpdates {
		previous[u.NodeID] = u
	}
	current := make(map[string]struct{}, len(p.StatusUpdates))
	for _, u := range p.StatusUpdates {
		current[u.NodeID] = struct{}{}
		old, known := previous[u.NodeID]
		switch {
		case !known:
			changes = append(changes, statusUpdateOccurrence(s.id, ProjectStatusUpdateActionCreated, u, u.CreatedAt, u.CreatedAt))
		case !old.UpdatedAt.Equal(u.UpdatedAt):
			changes = append(changes, statusUpdateOccurrence(s.id, ProjectStatusUpdateActionEdited, u, u.UpdatedAt, u.UpdatedAt))
		}
	}
	windowFull := len(p.StatusUpdates) >= projectStatusUpdateWindow && p.StatusUpdateCount > len(p.StatusUpdates)
	for _, old := range s.statusUpdates {
		if _, still := current[old.NodeID]; still {
			continue
		}
		// An update missing from a full window may only have been pushed out
		// of it by newer ones.
		if windowFull && old.CreatedAt.Before(p.StatusUpdates[len(p.StatusUpdates)-1].CreatedAt) {
			continue
		}
		changes = append(changes, statusUpdateOccurrence(s.id, ProjectStatusUpdateActionDeleted, old, old.UpdatedAt, t.lastProbe))
	}
	s.statusUpdates = p.StatusUpdates
	return changes
}

// statusUpdateOccurrence builds the occurrence for a status update. Its event
// identifier uses idAt, the update's own timestamp, so that it is the same
// whenever the change is read; a deleted update has no timestamp of its own, so
// the occurrence is stamped with the time it was noticed.
func statusUpdateOccurrence(projectID uint64, action string, u projectStatusUpdate, idAt, at time.Time) events.Occurrence {
	data := ProjectStatusUpdateChangedData{ProjectID: projectID, StatusUpdateID: u.NodeID, Action: action}
	if slices.Contains(projectStatusUpdateStatuses, u.Status) {
		data.Status = u.Status
	}
	return NewProjectStatusUpdateOccurrence(
		ProjectEventID(projectID, "status_update_"+action, u.NodeID, projectEventTime(idAt)), data, at)
}

// walkAll reads every non-archived item of the project, in the project's order.
func (t *projectTracker) walkAll(ctx context.Context, reader projectsReader, args ProjectsV2Args) (projectWalk, error) {
	walk := projectWalk{items: map[string]projectItemInfo{}}
	after := ""
	for {
		page, err := reader.walk(ctx, args.Owner, args.ProjectNumber, after)
		if err != nil {
			return projectWalk{}, projectsAPIError("reading project items", err)
		}
		walk.pages++
		if after == "" {
			walk.readme = sha256.Sum256([]byte(page.Readme))
		}
		for _, item := range page.Items {
			if _, seen := walk.items[item.NodeID]; !seen {
				walk.order = append(walk.order, item.NodeID)
			}
			walk.items[item.NodeID] = item
		}
		if len(walk.items) > projectsMaxItems {
			return projectWalk{}, events.ResourceExhausted("the project has too many items to watch for item changes", "projectItems", projectsMaxItems)
		}
		if page.Next == "" || walk.pages > projectsMaxItems/projectItemsPageSize+2 {
			return walk, nil
		}
		after = page.Next
	}
}

// baselineItems records the project's items as they are now, so that only later
// changes are reported.
func (t *projectTracker) baselineItems(ctx context.Context, reader projectsReader, args ProjectsV2Args, probe *projectProbe, now time.Time) error {
	walk, err := t.walkAll(ctx, reader, args)
	if err != nil {
		return err
	}
	details, err := reader.items(ctx, walk.order)
	if err != nil {
		return projectsAPIError("reading project items", err)
	}
	items := make(map[string]*projectItemSnap, len(walk.order))
	for _, id := range walk.order {
		info := walk.items[id]
		items[id] = &projectItemSnap{id: info.ID, typ: info.Type, createdAt: info.CreatedAt, updatedAt: info.UpdatedAt, values: details[id].Values}
	}
	t.snap.items, t.snap.order, t.snap.readme = items, walk.order, walk.readme
	t.snap.updatedAt, t.snap.itemCount = probe.UpdatedAt, probe.ItemCount
	t.nextRefresh = now.Add(projectsRefreshGap(walk.pages))
	return nil
}

func projectsRefreshGap(pages int) time.Duration {
	return max(projectsProbeInterval, time.Duration(pages)*projectsRefreshGapPerPage)
}

// refresh reads the project's items again and reports what changed since the
// last read. It reads item lists, which are cheap, and the values of only the
// items that changed, and it applies nothing unless every read succeeds.
func (t *projectTracker) refresh(ctx context.Context, reader projectsReader, args ProjectsV2Args, probe *projectProbe, now time.Time) ([]events.Occurrence, error) {
	walk, err := t.walkAll(ctx, reader, args)
	if err != nil {
		return nil, err
	}
	prev := t.snap

	var fetch []string
	for _, id := range walk.order {
		info := walk.items[id]
		if old := prev.items[id]; old == nil || !old.updatedAt.Equal(info.UpdatedAt) || old.recheck {
			fetch = append(fetch, id)
		}
	}
	// An item that is no longer listed was archived or deleted, which reading
	// it by ID tells apart.
	var missing []string
	for id, old := range prev.items {
		if _, listed := walk.items[id]; !old.archived && !listed {
			missing = append(missing, id)
		}
	}
	slices.Sort(missing)
	details, err := reader.items(ctx, append(slices.Clone(fetch), missing...))
	if err != nil {
		return nil, projectsAPIError("reading project items", err)
	}

	pid := prev.id
	var changes []events.Occurrence
	next := make(map[string]*projectItemSnap, len(walk.items))
	bumped := map[string]bool{}
	changed := false
	emit := func(o events.Occurrence) {
		changes = append(changes, o)
		changed = true
	}

	for _, id := range walk.order {
		info := walk.items[id]
		old := prev.items[id]
		detail, haveDetail := details[id]
		switch {
		case old == nil && !haveDetail:
			// Listed but gone again, or not yet readable: seen on a later read.
			continue
		case old == nil:
			snap := &projectItemSnap{id: info.ID, typ: info.Type, createdAt: info.CreatedAt, updatedAt: info.UpdatedAt, values: detail.Values, recheck: true}
			next[id] = snap
			changed = true
			if info.CreatedAt.Before(prev.updatedAt.Add(-projectsIndexLag)) {
				// Created before the project was last read, and not seen since:
				// an item archived before it was first watched and restored.
				changes = append(changes,
					projectOccurrence(pid, ProjectActionItemUpdated, info.UpdatedAt, info.ID, 0, nil),
					projectItemOccurrence(pid, info.ID, ProjectItemActionRestored, info.UpdatedAt))
				continue
			}
			changes = append(changes, projectOccurrence(pid, ProjectActionItemAdded, info.CreatedAt, info.ID, 0, nil))
			for _, v := range sortedFieldValues(detail.Values) {
				changes = append(changes, projectOccurrence(pid, ProjectActionFieldSet, v.UpdatedAt, info.ID, v.FieldID, &v.IsStatus))
			}
		default:
			snap := *old
			snap.typ, snap.createdAt, snap.updatedAt, snap.archived = info.Type, info.CreatedAt, info.UpdatedAt, false
			before := len(changes)
			if old.archived {
				changes = append(changes,
					projectOccurrence(pid, ProjectActionItemUpdated, info.UpdatedAt, info.ID, 0, nil),
					projectItemOccurrence(pid, info.ID, ProjectItemActionRestored, info.UpdatedAt))
			}
			if old.typ == projectItemTypeDraft && info.Type != projectItemTypeDraft {
				changes = append(changes,
					projectOccurrence(pid, ProjectActionItemUpdated, info.UpdatedAt, info.ID, 0, nil),
					projectItemOccurrence(pid, info.ID, ProjectItemActionConverted, info.UpdatedAt))
			}
			if haveDetail {
				changes = diffItemValues(changes, pid, info, old.values, detail.Values)
				snap.values = detail.Values
			}
			snap.recheck = len(changes) > before
			changed = changed || snap.recheck
			bumped[id] = !old.updatedAt.Equal(info.UpdatedAt)
			next[id] = &snap
		}
	}

	for _, id := range missing {
		old := prev.items[id]
		detail, exists := details[id]
		switch {
		case !exists:
			emit(projectOccurrence(pid, ProjectActionItemRemoved, now, old.id, 0, nil))
		case detail.Archived:
			emit(projectOccurrence(pid, ProjectActionItemUpdated, detail.UpdatedAt, old.id, 0, nil))
			changes = append(changes, projectItemOccurrence(pid, old.id, ProjectItemActionArchived, detail.UpdatedAt))
			next[id] = &projectItemSnap{id: old.id, typ: detail.Type, archived: true, createdAt: detail.CreatedAt, updatedAt: detail.UpdatedAt, values: detail.Values}
		default:
			// Not listed yet but not archived: the list lags, keep what is known.
			next[id] = old
		}
	}

	archived := make([]string, 0)
	for id, old := range prev.items {
		if _, listed := walk.items[id]; old.archived && !listed {
			next[id] = old
			archived = append(archived, id)
		}
	}
	if len(archived) > projectsMaxArchivedItems {
		slices.SortFunc(archived, func(a, b string) int { return next[b].updatedAt.Compare(next[a].updatedAt) })
		for _, id := range archived[projectsMaxArchivedItems:] {
			delete(next, id)
		}
	}

	for _, id := range movedProjectItems(prev.order, walk.order, bumped) {
		info := walk.items[id]
		changes = append(changes,
			projectOccurrence(pid, ProjectActionItemUpdated, info.UpdatedAt, info.ID, 0, nil),
			projectItemOccurrence(pid, info.ID, ProjectItemActionReordered, info.UpdatedAt))
		changed = true
	}

	if walk.readme != prev.readme {
		changes = append(changes, projectOccurrence(pid, ProjectActionEdited, probe.UpdatedAt, 0, 0, nil))
		changed = true
	}

	prev.items, prev.order, prev.readme = next, walk.order, walk.readme
	prev.updatedAt, prev.itemCount = probe.UpdatedAt, probe.ItemCount
	t.recheck = changed
	t.nextRefresh = now.Add(projectsRefreshGap(walk.pages))
	return changes, nil
}

func sortedFieldValues(values map[uint64]projectFieldValue) []projectFieldValue {
	out := make([]projectFieldValue, 0, len(values))
	for _, v := range values {
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b projectFieldValue) int { return cmp.Compare(a.FieldID, b.FieldID) })
	return out
}

// diffItemValues reports the values set, changed or cleared on an item. A
// value is changed when it was written again, which its identifier or
// timestamp shows, whatever it was written to.
func diffItemValues(changes []events.Occurrence, projectID uint64, item projectItemInfo, old, current map[uint64]projectFieldValue) []events.Occurrence {
	for _, v := range sortedFieldValues(current) {
		is := v.IsStatus
		previous, had := old[v.FieldID]
		switch {
		case !had:
			changes = append(changes, projectOccurrence(projectID, ProjectActionFieldSet, v.UpdatedAt, item.ID, v.FieldID, &is))
		case previous.ValueID != v.ValueID || !previous.UpdatedAt.Equal(v.UpdatedAt):
			changes = append(changes, projectOccurrence(projectID, ProjectActionFieldChanged, v.UpdatedAt, item.ID, v.FieldID, &is))
		}
	}
	for _, v := range sortedFieldValues(old) {
		if _, still := current[v.FieldID]; !still {
			is := v.IsStatus
			// Clearing a value leaves no timestamp of its own; it touches the item.
			changes = append(changes, projectOccurrence(projectID, ProjectActionFieldCleared, item.UpdatedAt, item.ID, v.FieldID, &is))
		}
	}
	return changes
}

// movedProjectItems returns the items that were moved to another position, in
// the new order. An item moved is the one whose timestamp changed and that is
// out of place relative to the items that did not move: of the items both lists
// have, those that kept their relative order and, among equals, those whose
// timestamp did not change, are taken to have stayed put.
func movedProjectItems(oldOrder, newOrder []string, bumped map[string]bool) []string {
	oldIndex := make(map[string]int, len(oldOrder))
	for i, id := range oldOrder {
		oldIndex[id] = i
	}
	type entry struct {
		id    string
		index int
	}
	var common []entry
	for _, id := range newOrder {
		if i, ok := oldIndex[id]; ok {
			common = append(common, entry{id, i})
		}
	}
	inOrder := true
	for i := 1; i < len(common); i++ {
		if common[i].index < common[i-1].index {
			inOrder = false
			break
		}
	}
	if inOrder {
		return nil
	}

	// The heaviest increasing subsequence of old positions is the items that
	// stayed put; an item that did not change weighs more than every changed
	// one together, so the changed ones are the ones left out.
	n := len(common)
	weight := func(e entry) int {
		if bumped[e.id] {
			return 1
		}
		return n + 1
	}
	best := make([]int, n)
	prev := make([]int, n)
	top := 0
	for i := range common {
		best[i], prev[i] = weight(common[i]), -1
		for j := range i {
			if common[j].index < common[i].index && best[j]+weight(common[i]) > best[i] {
				best[i], prev[i] = best[j]+weight(common[i]), j
			}
		}
		if best[i] > best[top] {
			top = i
		}
	}
	stayed := map[string]bool{}
	for i := top; i >= 0; i = prev[i] {
		stayed[common[i].id] = true
	}
	var moved []string
	for _, e := range common {
		if !stayed[e.id] && bumped[e.id] {
			moved = append(moved, e.id)
		}
	}
	return moved
}

// collect returns the logged occurrences of one event type after a position,
// and the position after them. Entries of other event types are passed over.
type projectCollected struct {
	events    []events.Occurrence
	seq       uint64
	truncated bool
	hasMore   bool
}

func (t *projectTracker) collect(name string, after uint64, limit int, floor time.Time) projectCollected {
	out := projectCollected{seq: t.seq}
	if after < t.base {
		after = t.base
		out.truncated = true
	}
	for _, entry := range t.log {
		if entry.seq <= after || entry.occurrence.Name != name {
			continue
		}
		if !floor.IsZero() && entry.occurrence.Timestamp.Before(floor) {
			out.truncated = true
			continue
		}
		if len(out.events) == limit {
			out.hasMore = true
			break
		}
		out.events = append(out.events, entry.occurrence)
		out.seq = entry.seq
	}
	if out.hasMore {
		return out
	}
	out.seq = t.seq
	return out
}
