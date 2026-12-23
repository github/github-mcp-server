package github

import (
	"cmp"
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
// and the content that replaced it, given as the digests of each, and by when
// it was seen, so that a label changed and changed back reports each time.
func LabelEditedEventID(labelID int64, before, after string, at time.Time) string {
	return fmt.Sprintf("label-edited:%d:%s:%s:%d", labelID, before, after, at.Unix())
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
	// maxLabelETagPages bounds the pages whose entity tags a cursor carries.
	// Beyond it a poll reads every page, since the cursor cannot hold them.
	maxLabelETagPages = 8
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
	// ETags are the entity tags of the pages of labels as last read, when the
	// snapshot holds exactly what they returned.
	ETags []string `json:"t,omitempty"`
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
// evicting the oldest once the labels held pass a bound. A snapshot that is
// gone, because the process restarted or the poll came after many others, is
// reported as a gap rather than guessed at.
type labelSnapshotStore struct {
	mu    sync.Mutex
	order []string
	byKey map[string]*labelSnapshot
	held  int
}

var sharedLabelSnapshots = &labelSnapshotStore{byKey: map[string]*labelSnapshot{}}

func (s *labelSnapshotStore) get(repo, digest string) *labelSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byKey[repo+"#"+digest]
}

func (s *labelSnapshotStore) put(repo string, snap *labelSnapshot) {
	key := repo + "#" + snap.digest
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byKey[key]; ok {
		return
	}
	s.byKey[key] = snap
	s.order = append(s.order, key)
	s.held += len(snap.items) + 1
	for s.held > maxStoredLabels && len(s.order) > 1 {
		oldest := s.order[0]
		s.order = s.order[1:]
		s.held -= len(s.byKey[oldest].items) + 1
		delete(s.byKey, oldest)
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
	if req.State != nil {
		if err := json.Unmarshal(req.State, &state); err != nil || state.Digest == "" {
			return events.PollResult{}, events.InvalidParams("cursor does not match this subscription")
		}
		before = p.snapshots.get(repo, state.Digest)
	}

	var etags []string
	if before != nil {
		etags = state.ETags
	}
	read, err := readLabels(ctx, client, args, etags)
	if err != nil {
		return events.PollResult{}, err
	}
	if read.unchanged {
		return events.PollResult{State: req.State, NextPoll: read.pollEvery}, nil
	}

	after := newLabelSnapshot(read.items)
	p.snapshots.put(repo, after)
	result := events.PollResult{NextPoll: read.pollEvery}
	finish := func(snap *labelSnapshot, tags []string) error {
		raw, err := json.Marshal(labelState{Digest: snap.digest, ETags: tags})
		result.State = raw
		return err
	}

	switch {
	case req.State == nil:
		return result, finish(after, read.etags)
	case before == nil:
		result.Truncated = true
		return result, finish(after, read.etags)
	}

	at := issueServerNow(read.serverTime)
	changes := diffLabels(before, after, at)
	if len(changes) == 0 {
		return result, finish(after, read.etags)
	}

	reached, reachedETags := after, read.etags
	if len(changes) > req.MaxEvents {
		changes = changes[:req.MaxEvents]
		reached, reachedETags = applyLabelChanges(before, changes), nil
		p.snapshots.put(repo, reached)
		result.HasMore = true
	}
	for _, change := range changes {
		change.data.Owner, change.data.Repo = strings.ToLower(args.Owner), strings.ToLower(args.Repo)
		result.Events = append(result.Events, NewLabelLifecycleChangedOccurrence(change.eventID, change.data, at))
	}
	return result, finish(reached, reachedETags)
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
// then deletions, each by label ID.
func diffLabels(before, after *labelSnapshot, at time.Time) []labelChange {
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
				eventID: LabelEditedEventID(next.ID, prev.digest(), next.digest(), at),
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
	// etags are the entity tags of the pages, when a cursor can carry them.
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
	// complete.
	for _, page := range stale {
		pg, resp, err := listIssueRESTPage[labelWire](ctx, client, path, url.Values{
			"per_page": {strconv.Itoa(labelsPerPage)},
			"page":     {strconv.Itoa(page)},
		}, "")
		if err != nil {
			return read, eventsAPIError("reading labels", "labels", resp, err)
		}
		pages[page] = pg.Items
	}

	read.etags = make([]string, 0, last)
	for page := 1; page <= last; page++ {
		for _, wire := range pages[page] {
			read.items = append(read.items, labelItem{ID: wire.ID, Name: wire.Name, Color: wire.Color, Description: labelPtrString(wire.Description)})
		}
		read.etags = append(read.etags, fresh[page])
	}
	if last > maxLabelETagPages || slices.Contains(read.etags, "") {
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
