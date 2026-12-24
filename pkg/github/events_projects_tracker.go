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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/shurcooL/githubv4"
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
	// projectsMaxTrackers bounds how many projects are tracked at once by the
	// process, projectsMaxTrackersPerCredential how many of them one credential
	// may hold, and projectsTrackerIdle how long a tracker lives without a poll.
	// The per-credential bound keeps one caller, however many projects it asks
	// about, from pushing another caller's trackers out.
	projectsMaxTrackers              = 128
	projectsMaxTrackersPerCredential = 64
	projectsTrackerIdle              = 15 * time.Minute

	projectItemTypeDraft = "DRAFT_ISSUE"
)

// projectsCredential identifies who a read is made as, without keeping a
// token. A request that carries a token is identified by a digest of it. A
// reader built over a fixed client, as stdio and embedders have, is identified
// by that client: it is one credential, and holding it in the key keeps its
// address from being reused by another client while it is tracked.
type projectsCredential struct {
	token  string
	client *githubv4.Client
}

// projectTrackerKey identifies what is tracked. The credential is part of it so
// that a project is only ever read for, and its changes only ever served to, a
// caller that can read it: every read is made with the caller's own token, and
// what one credential read is never handed to another.
type projectTrackerKey struct {
	credential projectsCredential
	owner      string
	number     int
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
// forgets trackers that have been idle. A new tracker may take the place of
// another: of the same credential's once it holds its share, otherwise of the
// credential that holds the most.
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
		r.makeRoom(key.credential)
		t = &projectTracker{epoch: newProjectEpoch()}
		r.byKey[key] = t
	}
	t.usedAt = now
	return t
}

// makeRoom frees a place for a tracker of a credential. It is called with the
// registry locked. Trackers are made before GitHub has said whether the project
// can be read, so a credential asking about many projects, readable or not,
// only ever replaces its own trackers; it can replace another's only while it
// holds fewer than the credential it takes from.
func (r *projectTrackers) makeRoom(credential projectsCredential) {
	held := map[projectsCredential]int{}
	for k := range r.byKey {
		held[k.credential]++
	}
	victim := credential
	switch {
	case held[credential] >= projectsMaxTrackersPerCredential:
	case len(r.byKey) < projectsMaxTrackers:
		return
	default:
		most := 0
		for c, n := range held {
			if n > most {
				victim, most = c, n
			}
		}
	}
	var oldest projectTrackerKey
	var at time.Time
	first := true
	for k, t := range r.byKey {
		if k.credential == victim && (first || t.usedAt.Before(at)) {
			oldest, at, first = k, t.usedAt, false
		}
	}
	if !first {
		delete(r.byKey, oldest)
	}
}

// answersFromMemory reports whether a poll of a project, by any credential,
// would be answered from what a tracker already holds rather than by reading
// GitHub: within the probe interval, or, for item events, before the items may
// be read again. Webhook forwarding must not take such a poll for a read of
// GitHub, because it would then treat a delivery as handled that no read has
// seen. Nor may it answer item events without the tracker while the tracker has
// a follow-up read of the items to make, which only a poll can trigger.
func (r *projectTrackers) answersFromMemory(owner string, number int, needItems bool, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, t := range r.byKey {
		if !strings.EqualFold(k.owner, owner) || k.number != number {
			continue
		}
		view := t.view.Load()
		if view == nil {
			continue
		}
		if now.Sub(view.probedAt) < projectsProbeInterval || (needItems && (view.settling || now.Before(view.refreshAfter))) {
			return true
		}
	}
	return false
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
	// probe is what the last read of GitHub returned, nil when the project was
	// not readable. A poll that falls within the probe interval works from it,
	// so that what one event type's poll read is available to the others.
	probe *projectProbe
	// missingSeen records that the project was not readable at an earlier read,
	// so that its appearance is reported as creation.
	missingSeen bool
	gone        bool
	// goneSeq is the sequence number of the removal that made the project gone,
	// zero while it is not gone or the removal is not yet logged.
	goneSeq uint64

	lastProbe   time.Time
	nextRefresh time.Time
	// recheck asks for one more read of what changed in the last, because
	// timestamps have one-second resolution and the item list lags changes.
	recheck bool

	// view is what forwarding may know of the tracker without waiting for a poll
	// that is reading GitHub.
	view atomic.Pointer[projectTrackerView]
}

// projectTrackerView is a tracker's state as webhook forwarding needs it.
type projectTrackerView struct {
	probedAt time.Time
	// refreshAfter is when the project's items may next be read, zero while
	// they have not been read at all.
	refreshAfter time.Time
	// settling reports that the last read of the items found changes, or that the
	// project moved beyond what the list showed, so that the tracker will read
	// them once more.
	settling bool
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
	// statusUpdatesCut reports that the project has more status updates than
	// the newest ones that are read.
	statusUpdatesCut bool

	// items and order are nil until the project's items are first read, which
	// happens only for events that report them.
	items  map[string]*projectItemSnap
	order  []string
	readme [sha256.Size]byte
	// observedAt is when the items were last read.
	observedAt time.Time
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

// sync brings the tracker up to date with GitHub. It reads the project only
// when the last read is older than projectsProbeInterval, but the items are
// brought up to date from the last read whenever an item event asks for it, so
// that a poll for one event type never keeps another's changes from being
// found. Changes it observes are appended to the log even when a later step
// fails, so that they are not lost.
func (t *projectTracker) sync(ctx context.Context, reader projectsReader, args ProjectsV2Args, now time.Time, needItems bool) error {
	var changes []events.Occurrence
	defer func() {
		t.commit(changes)
		t.publishView()
	}()

	if t.lastProbe.IsZero() || now.Sub(t.lastProbe) >= projectsProbeInterval {
		probe, err := reader.probe(ctx, args.Owner, args.ProjectNumber)
		if err != nil {
			return projectsAPIError("reading project", err)
		}
		t.lastProbe, t.probe = now, probe
		changes = t.applyProbe(probe, now, changes)
	}

	probe := t.probe
	if !needItems || probe == nil {
		return nil
	}
	if probe.ItemCount > projectsMaxItems {
		return events.ResourceExhausted("the project has too many items to watch for item changes", "projectItems", projectsMaxItems)
	}
	if t.snap.items == nil {
		return t.baselineItems(ctx, reader, args, probe, now)
	}
	if !t.itemsOutstanding() || now.Before(t.nextRefresh) {
		return nil
	}
	refreshed, err := t.refresh(ctx, reader, args, probe, now)
	changes = append(changes, refreshed...)
	return err
}

// applyProbe takes in a read of the project: its appearance, loss and return,
// and what changed in it that the cheap read shows.
func (t *projectTracker) applyProbe(probe *projectProbe, now time.Time, changes []events.Occurrence) []events.Occurrence {
	if probe == nil {
		switch {
		case t.snap != nil && !t.gone:
			changes = append(changes, projectOccurrence(t.snap.id, ProjectActionRemoved, now, 0, 0, nil))
			t.gone = true
		case t.snap == nil:
			t.missingSeen = true
		}
		return changes
	}

	switch {
	case t.snap == nil:
		t.snap = snapshotOfProject(probe)
		if t.missingSeen {
			changes = append(changes, projectOccurrence(probe.ID, ProjectActionCreated, probe.CreatedAt, 0, 0, nil))
			t.missingSeen = false
		}
	case t.gone:
		// Regaining access does not move the project's own timestamp, so the
		// restoration is stamped with when it was seen, as a removal is.
		changes = append(changes, projectOccurrence(probe.ID, ProjectActionRestored, now, 0, 0, nil))
		t.gone, t.goneSeq = false, 0
		t.snap = snapshotOfProject(probe)
	default:
		changes = t.diffProject(probe, changes)
		changes = t.diffStatusUpdates(probe, changes)
	}
	return changes
}

// itemsOutstanding reports that the project has changed since its items were
// last read, or that the last read of them asked for another.
func (t *projectTracker) itemsOutstanding() bool {
	if t.snap == nil || t.snap.items == nil || t.probe == nil {
		return false
	}
	return t.recheck || !t.probe.UpdatedAt.Equal(t.snap.updatedAt) || t.probe.ItemCount != t.snap.itemCount
}

func (t *projectTracker) publishView() {
	view := &projectTrackerView{probedAt: t.lastProbe}
	if t.snap != nil && t.snap.items != nil {
		view.refreshAfter, view.settling = t.nextRefresh, t.recheck
	}
	t.view.Store(view)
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
		statusUpdatesCut: p.StatusUpdateCount > len(p.StatusUpdates),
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
//
// Only the newest updates are read, so what enters or leaves the window is not
// always a creation or a deletion: deleting one of them brings an older update
// into view, and a new one pushes the oldest out. Such updates are told apart
// by creation time against the edge of the window, and one that shares its
// creation time with the edge cannot be, so it is not reported.
func (t *projectTracker) diffStatusUpdates(p *projectProbe, changes []events.Occurrence) []events.Occurrence {
	s := t.snap
	previous := make(map[string]projectStatusUpdate, len(s.statusUpdates))
	for _, u := range s.statusUpdates {
		previous[u.NodeID] = u
	}
	var previousEdge time.Time
	if s.statusUpdatesCut && len(s.statusUpdates) > 0 {
		previousEdge = s.statusUpdates[len(s.statusUpdates)-1].CreatedAt
	}
	current := make(map[string]struct{}, len(p.StatusUpdates))
	for _, u := range p.StatusUpdates {
		current[u.NodeID] = struct{}{}
		old, known := previous[u.NodeID]
		switch {
		case !known:
			if s.statusUpdatesCut && !u.CreatedAt.After(previousEdge) {
				// Older than the window reached: it was there all along.
				continue
			}
			changes = append(changes, statusUpdateOccurrence(s.id, ProjectStatusUpdateActionCreated, u, u.CreatedAt, u.CreatedAt))
		case !old.UpdatedAt.Equal(u.UpdatedAt):
			changes = append(changes, statusUpdateOccurrence(s.id, ProjectStatusUpdateActionEdited, u, u.UpdatedAt, u.UpdatedAt))
		}
	}
	windowCut := p.StatusUpdateCount > len(p.StatusUpdates) && len(p.StatusUpdates) > 0
	for _, old := range s.statusUpdates {
		if _, still := current[old.NodeID]; still {
			continue
		}
		// An update missing from a window that is cut may only have been pushed
		// out of it by newer ones.
		if windowCut && !old.CreatedAt.After(p.StatusUpdates[len(p.StatusUpdates)-1].CreatedAt) {
			continue
		}
		changes = append(changes, statusUpdateOccurrence(s.id, ProjectStatusUpdateActionDeleted, old, old.UpdatedAt, t.lastProbe))
	}
	s.statusUpdates, s.statusUpdatesCut = p.StatusUpdates, p.StatusUpdateCount > len(p.StatusUpdates)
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
	t.snap.updatedAt, t.snap.itemCount, t.snap.observedAt = probe.UpdatedAt, probe.ItemCount, now
	t.recheck = false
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
	// An item that is listed but unknown to the snapshot is either new or was
	// archived before it was last looked for. It is told apart by when it was
	// created against when the items were last read, not against the project's
	// own timestamp, which is when the project last changed and may be long
	// before it was read.
	seenUntil := prev.updatedAt
	if prev.observedAt.After(seenUntil) {
		seenUntil = prev.observedAt
	}
	// The project has moved on since the items were last read, so a change may
	// be in it that the item list has not caught up with.
	moved := !probe.UpdatedAt.Equal(prev.updatedAt) || probe.ItemCount != prev.itemCount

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
			if info.CreatedAt.Before(seenUntil.Add(-projectsIndexLag)) {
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
	prev.updatedAt, prev.itemCount, prev.observedAt = probe.UpdatedAt, probe.ItemCount, now
	t.recheck = changed || moved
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
