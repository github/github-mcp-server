package github

import (
	"cmp"
	"container/list"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
)

func init() {
	registerEventArea(eventArea{
		definitions: []eventDefinition{
			{contract: LabelLifecycleChangedContract, reader: "list_label"},
		},
		rest: func(client eventsClientFunc) EventBackends {
			return EventBackends{EventLabelLifecycleChange: {Poller: newRESTLabelLifecyclePoller(client)}}
		},
	})
}

// EventLabelLifecycleChange is the event reporting changes to a repository's
// set of labels.
const EventLabelLifecycleChange = "labels.lifecycle.changed"

// Label lifecycle actions reported by labels.lifecycle.changed.
const (
	LabelActionCreated = "created"
	LabelActionEdited  = "edited"
	LabelActionDeleted = "deleted"
)

// LabelLifecycleChangedArgs are the subscription arguments of
// labels.lifecycle.changed: the repository whose labels to watch.
type LabelLifecycleChangedArgs struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
}

// LabelLifecycleChangedData is the payload of labels.lifecycle.changed. Label
// descriptions are free text written by others and are not carried; Changes
// says which of name, color and description an edit changed, and the label can
// be read for the rest.
type LabelLifecycleChangedData struct {
	Owner         string   `json:"owner"`
	Repo          string   `json:"repo"`
	LabelID       int64    `json:"label_id"`
	Action        string   `json:"action"`
	Label         string   `json:"label"`
	PreviousLabel string   `json:"previous_label,omitempty"`
	Color         string   `json:"color,omitempty"`
	Changes       []string `json:"changes,omitempty"`
}

// LabelCreatedEventID identifies the creation of a label.
func LabelCreatedEventID(labelID int64) string {
	return "label-created:" + strconv.FormatInt(labelID, 10)
}

// LabelDeletedEventID identifies the deletion of a label.
func LabelDeletedEventID(labelID int64) string {
	return "label-deleted:" + strconv.FormatInt(labelID, 10)
}

// LabelEditedEventID identifies an edit of a label by the content it replaced
// and the content that replaced it, given as the digests of each, and by the
// revision of the position it was found from. The revision moves on whenever a
// poll reports an edit, so a label changed and changed back reports each time,
// while polling again from the same position names an edit as it did before.
func LabelEditedEventID(labelID int64, before, after string, revision int) string {
	return fmt.Sprintf("label-edited:%d:%s:%s:%d", labelID, before, after, revision)
}

// NewLabelLifecycleChangedOccurrence builds the occurrence for one change to a
// label. at is when the change was seen.
func NewLabelLifecycleChangedOccurrence(eventID string, data LabelLifecycleChangedData, at time.Time) events.Occurrence {
	return events.Occurrence{
		EventID:   eventID,
		Name:      EventLabelLifecycleChange,
		Timestamp: at.UTC(),
		Data:      data,
	}
}

// LabelLifecycleChangedContract is the contract of labels.lifecycle.changed.
var LabelLifecycleChangedContract = events.MustContract(events.Definition{
	Name:        EventLabelLifecycleChange,
	Title:       "Label lifecycle changed",
	Description: "Labels created, edited (renamed, recolored or redescribed) and deleted in a repository.",
	InputSchema: objectSchema(
		map[string]*jsonschema.Schema{
			"owner": withMCPHeader(stringSchema("Repository owner"), "owner"),
			"repo":  withMCPHeader(stringSchema("Repository name"), "repo"),
		},
		"owner", "repo",
	),
	PayloadSchema: &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"owner":    {Type: "string"},
			"repo":     {Type: "string"},
			"label_id": {Type: "integer"},
			"action": {
				Type:        "string",
				Description: "What happened to the label",
				Enum:        stringsToAny([]string{LabelActionCreated, LabelActionEdited, LabelActionDeleted}),
			},
			"label":          {Type: "string", Description: "Name of the label; for an edit, its name after the change"},
			"previous_label": {Type: "string", Description: "Name before a rename"},
			"color":          {Type: "string", Description: "Hex color without the leading #; absent for a deleted label"},
			"changes": {
				Type:        "array",
				Description: "The fields an edit changed: name, color and description",
				Items:       &jsonschema.Schema{Type: "string"},
			},
		},
		Required: []string{"owner", "repo", "label_id", "action", "label"},
	},
}, func(a LabelLifecycleChangedArgs) (LabelLifecycleChangedArgs, error) {
	return a, validateEventRepository(a.Owner, a.Repo)
})

const (
	labelsPerPage = 100
	// maxLabelPages bounds the pages read in one poll: a repository's labels
	// are tracked up to this many hundred.
	maxLabelPages = 20
	// maxStoredLabels bounds the labels held across all snapshots.
	maxStoredLabels = 50_000
)

// labelState is the position of a labels.lifecycle.changed subscription, kept
// in its cursor. A repository's labels have no event feed and no timestamps,
// so changes are found by comparing the labels with a snapshot of them, which
// the cursor names by digest.
type labelState struct {
	// Digest names the snapshot of the labels as last reported.
	Digest string `json:"d"`
	// Revision moves on whenever a poll reports an edit, and is part of the
	// identity of an edit, so that it is the same when a position is polled
	// again and different when the same change is made again later.
	Revision int `json:"r,omitempty"`
}

type labelWire struct {
	ID          int64   `json:"id"`
	Name        string  `json:"name"`
	Color       string  `json:"color"`
	Description *string `json:"description"`
}

// labelItem is what a snapshot keeps of a label.
type labelItem struct {
	ID          int64
	Name        string
	Color       string
	Description string
}

func (l labelItem) digest() string {
	return issueDigest(l.Name, l.Color, l.Description)[:8]
}

// labelSnapshot is a set of labels, ordered by ID.
type labelSnapshot struct {
	items  []labelItem
	digest string
}

func newLabelSnapshot(items []labelItem) *labelSnapshot {
	items = slices.Clone(items)
	slices.SortFunc(items, func(a, b labelItem) int { return cmp.Compare(a.ID, b.ID) })
	parts := make([]string, 0, len(items)*4)
	for _, item := range items {
		parts = append(parts, strconv.FormatInt(item.ID, 10), item.Name, item.Color, item.Description)
	}
	return &labelSnapshot{items: items, digest: issueDigest(parts...)}
}

// labelSnapshotStore keeps snapshots for the pollers that compare against them,
// evicting the one used least recently once the labels held pass a bound, so a
// snapshot that is polled is kept while unused ones go. A snapshot that is
// gone, because the process restarted or the poll came after many others, is
// reported as a gap rather than guessed at.
//
// Each snapshot also holds the entity tags of the pages it was read from, when
// it holds exactly what they returned. They are kept here rather than in the
// cursor, which could carry only a few, so that every page of a quiet
// repository is read for free.
type labelSnapshotStore struct {
	mu    sync.Mutex
	order *list.List // of *storedLabels, least recently used first
	byKey map[string]*list.Element
	held  int
}

type storedLabels struct {
	key   string
	snap  *labelSnapshot
	etags []string
}

func newLabelSnapshotStore() *labelSnapshotStore {
	return &labelSnapshotStore{order: list.New(), byKey: map[string]*list.Element{}}
}

var sharedLabelSnapshots = newLabelSnapshotStore()

// get returns the snapshot a digest names and the entity tags of its pages,
// and counts it as used.
func (s *labelSnapshotStore) get(repo, digest string) (*labelSnapshot, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	elem, ok := s.byKey[repo+"#"+digest]
	if !ok {
		return nil, nil
	}
	s.order.MoveToBack(elem)
	stored := elem.Value.(*storedLabels)
	return stored.snap, stored.etags
}

// put stores a snapshot with the entity tags of its pages, or only refreshes
// the tags of one already held, and counts it as used.
func (s *labelSnapshotStore) put(repo string, snap *labelSnapshot, etags []string) {
	key := repo + "#" + snap.digest
	s.mu.Lock()
	defer s.mu.Unlock()
	if elem, ok := s.byKey[key]; ok {
		elem.Value.(*storedLabels).etags = etags
		s.order.MoveToBack(elem)
		return
	}
	s.byKey[key] = s.order.PushBack(&storedLabels{key: key, snap: snap, etags: etags})
	s.held += len(snap.items) + 1
	for s.held > maxStoredLabels && s.order.Len() > 1 {
		oldest := s.order.Front()
		stored := oldest.Value.(*storedLabels)
		s.order.Remove(oldest)
		s.held -= len(stored.snap.items) + 1
		delete(s.byKey, stored.key)
	}
}

// restLabelPoller serves labels.lifecycle.changed from the labels list of the
// GitHub REST API. Every page is read with a conditional request, so a poll in
// which no label changed costs no rate limit.
type restLabelPoller struct {
	client    eventsClientFunc
	snapshots *labelSnapshotStore
}

func newRESTLabelLifecyclePoller(client eventsClientFunc) events.Poller {
	p := &restLabelPoller{client: client, snapshots: sharedLabelSnapshots}
	return events.TypedPoller[LabelLifecycleChangedArgs](p.poll)
}

func (p *restLabelPoller) poll(ctx context.Context, args LabelLifecycleChangedArgs, req events.PollRequest) (events.PollResult, error) {
	client, err := p.client.resolve(ctx)
	if err != nil {
		return events.PollResult{}, err
	}
	repo := strings.ToLower(args.Owner + "/" + args.Repo)

	var state labelState
	var before *labelSnapshot
	var etags []string
	if req.State != nil {
		if err := json.Unmarshal(req.State, &state); err != nil || state.Digest == "" {
			return events.PollResult{}, events.InvalidParams("cursor does not match this subscription")
		}
		before, etags = p.snapshots.get(repo, state.Digest)
	}

	read, err := readLabels(ctx, client, args, etags)
	if err != nil {
		return events.PollResult{}, err
	}
	if read.unchanged {
		return events.PollResult{State: req.State, NextPoll: read.pollEvery}, nil
	}

	after := newLabelSnapshot(read.items)
	result := events.PollResult{NextPoll: read.pollEvery}
	finish := func(snap *labelSnapshot, revision int) error {
		raw, err := json.Marshal(labelState{Digest: snap.digest, Revision: revision})
		result.State = raw
		return err
	}

	switch {
	case req.State == nil:
		p.snapshots.put(repo, after, read.etags)
		return result, finish(after, 0)
	case before == nil:
		p.snapshots.put(repo, after, read.etags)
		result.Truncated = true
		return result, finish(after, state.Revision)
	}

	at := issueServerNow(read.serverTime)
	changes := diffLabels(before, after, state.Revision)
	if len(changes) == 0 {
		p.snapshots.put(repo, after, read.etags)
		return result, finish(after, state.Revision)
	}

	reached, reachedETags := after, read.etags
	if len(changes) > req.MaxEvents {
		changes = changes[:req.MaxEvents]
		reached, reachedETags = applyLabelChanges(before, changes), nil
		result.HasMore = true
	}
	p.snapshots.put(repo, reached, reachedETags)
	revision := state.Revision
	for _, change := range changes {
		change.data.Owner, change.data.Repo = strings.ToLower(args.Owner), strings.ToLower(args.Repo)
		result.Events = append(result.Events, NewLabelLifecycleChangedOccurrence(change.eventID, change.data, at))
		if change.data.Action == LabelActionEdited {
			revision = state.Revision + 1
		}
	}
	return result, finish(reached, revision)
}

// labelChange is one difference between two snapshots.
type labelChange struct {
	eventID string
	data    LabelLifecycleChangedData
	// before and after are the label either side of the change; before is nil
	// for a creation and after for a deletion.
	before, after *labelItem
}

// diffLabels lists what changed between two snapshots: creations, then edits,
// then deletions, each by label ID. revision is that of the position the
// changes are found from, and is part of the identity of an edit.
func diffLabels(before, after *labelSnapshot, revision int) []labelChange {
	old := make(map[int64]*labelItem, len(before.items))
	for i := range before.items {
		old[before.items[i].ID] = &before.items[i]
	}
	var created, edited, deleted []labelChange
	seen := make(map[int64]bool, len(after.items))
	for i := range after.items {
		next := &after.items[i]
		seen[next.ID] = true
		prev, ok := old[next.ID]
		switch {
		case !ok:
			created = append(created, labelChange{
				eventID: LabelCreatedEventID(next.ID),
				data:    LabelLifecycleChangedData{LabelID: next.ID, Action: LabelActionCreated, Label: next.Name, Color: next.Color},
				after:   next,
			})
		case *prev != *next:
			data := LabelLifecycleChangedData{LabelID: next.ID, Action: LabelActionEdited, Label: next.Name, Color: next.Color}
			if prev.Name != next.Name {
				data.PreviousLabel = prev.Name
				data.Changes = append(data.Changes, "name")
			}
			if prev.Color != next.Color {
				data.Changes = append(data.Changes, "color")
			}
			if prev.Description != next.Description {
				data.Changes = append(data.Changes, "description")
			}
			edited = append(edited, labelChange{
				eventID: LabelEditedEventID(next.ID, prev.digest(), next.digest(), revision),
				data:    data, before: prev, after: next,
			})
		}
	}
	for i := range before.items {
		prev := &before.items[i]
		if !seen[prev.ID] {
			deleted = append(deleted, labelChange{
				eventID: LabelDeletedEventID(prev.ID),
				data:    LabelLifecycleChangedData{LabelID: prev.ID, Action: LabelActionDeleted, Label: prev.Name},
				before:  prev,
			})
		}
	}
	return slices.Concat(created, edited, deleted)
}

// applyLabelChanges returns the snapshot reached by applying changes to
// before, so that a poll which delivers only some of the changes can leave the
// rest to be found by the next.
func applyLabelChanges(before *labelSnapshot, changes []labelChange) *labelSnapshot {
	items := make(map[int64]labelItem, len(before.items)+len(changes))
	for _, item := range before.items {
		items[item.ID] = item
	}
	for _, change := range changes {
		switch {
		case change.after != nil:
			items[change.after.ID] = *change.after
		default:
			delete(items, change.before.ID)
		}
	}
	out := make([]labelItem, 0, len(items))
	for _, item := range items {
		out = append(out, item)
	}
	return newLabelSnapshot(out)
}

// labelRead is the outcome of reading every page of a repository's labels.
type labelRead struct {
	items []labelItem
	// etags are the entity tags of the pages, set only when every page has one.
	etags      []string
	unchanged  bool
	serverTime time.Time
	pollEvery  time.Duration
}

// readLabels reads the pages of a repository's labels. When etags are those of
// the pages as last read, a page that has not changed is answered without
// cost, and if none changed there is nothing to report.
func readLabels(ctx context.Context, client *gogithub.Client, args LabelLifecycleChangedArgs, etags []string) (labelRead, error) {
	var read labelRead
	path := issueRESTPath(args.Owner, args.Repo, "labels")
	pages := map[int][]labelWire{}
	fresh := map[int]string{}
	var stale []int

	for page := 1; ; page++ {
		etag := ""
		if page <= len(etags) {
			etag = etags[page-1]
		}
		pg, resp, err := listIssueRESTPage[labelWire](ctx, client, path, url.Values{
			"per_page": {strconv.Itoa(labelsPerPage)},
			"page":     {strconv.Itoa(page)},
		}, etag)
		if err != nil {
			return read, eventsAPIError("reading labels", "labels", resp, err)
		}
		read.serverTime = pg.ServerTime
		read.pollEvery = max(read.pollEvery, pg.PollEvery)
		fresh[page] = pg.ETag

		if pg.NotModified {
			stale = append(stale, page)
			if page < len(etags) {
				continue
			}
			break
		}
		if page > maxLabelPages && len(pg.Items) > 0 {
			return read, events.ResourceExhausted("the repository has more labels than can be watched", "labels_per_repository", maxLabelPages*labelsPerPage)
		}
		pages[page] = pg.Items
		// A full page is followed by one more read even when GitHub names no
		// next page: if the page was unchanged, a label added after it would
		// otherwise go unseen, and the empty page after it has an entity tag
		// like any other.
		if pg.NextPage == 0 && len(pg.Items) < labelsPerPage {
			break
		}
	}

	last := len(fresh)
	if len(stale) == last {
		read.unchanged = true
		return read, nil
	}
	// Pages that did not change are read again, in full, so that the labels are
	// complete. The entity tag kept for a page is that of the read whose items
	// are kept, as the page may have changed since the first.
	for _, page := range stale {
		pg, resp, err := listIssueRESTPage[labelWire](ctx, client, path, url.Values{
			"per_page": {strconv.Itoa(labelsPerPage)},
			"page":     {strconv.Itoa(page)},
		}, "")
		if err != nil {
			return read, eventsAPIError("reading labels", "labels", resp, err)
		}
		pages[page] = pg.Items
		fresh[page] = pg.ETag
	}

	read.etags = make([]string, 0, last)
	for page := 1; page <= last; page++ {
		for _, wire := range pages[page] {
			read.items = append(read.items, labelItem{ID: wire.ID, Name: wire.Name, Color: wire.Color, Description: labelPtrString(wire.Description)})
		}
		read.etags = append(read.etags, fresh[page])
	}
	if slices.Contains(read.etags, "") {
		read.etags = nil
	}
	return read, nil
}

func labelPtrString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
