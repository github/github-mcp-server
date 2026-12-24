package github

import (
	"container/list"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
)

// Many things the account, team, governance and notification events report
// have no change feed in the REST API: the list of an organization's members,
// the rulesets of a repository, a user's followers. A set event reads the whole
// set on every poll and reports what differs from the set in the client's
// cursor, so a transition is reported exactly once however long ago it
// happened and however many polls were missed.
//
// What the cursor carries is a version of each entry, not the entry. That is
// enough to tell an entry was added, removed or changed, and small enough for
// the cursor: keys are delta-encoded integers where possible. A version is an
// exact code for what has only a few values (a state, a role) and, for what is
// free-form and so could be chosen to collide, a 128-bit digest. A set too
// large for a cursor is held in this process instead; a cursor whose set is no
// longer held (after a restart, or when it was evicted) is re-established from
// the current set and the poll is marked truncated, which is the extension's
// way of saying events may have been missed.

const (
	// maxTrackedSetPages bounds the pages one poll reads of a set, and so the
	// size of a set that can be tracked: maxTrackedSetEntries.
	maxTrackedSetPages   = 10
	maxTrackedSetEntries = maxTrackedSetPages * accountsPerPage

	// maxInlineSnapshotBytes is the largest encoded snapshot carried in a
	// cursor. Base64 in the cursor's state, and again around the whole cursor,
	// keeps the result under events.MaxCursorLength.
	maxInlineSnapshotBytes = 900
	// maxSpilledSnapshots and maxSpilledItems bound the sets held in memory for
	// cursors too small to carry them.
	maxSpilledSnapshots = 256
	maxSpilledItems     = 250_000
	// maxSpilledSnapshotsPerCaller and maxSpilledItemsPerCaller bound the share
	// of that one caller may hold.
	maxSpilledSnapshotsPerCaller = 64
	maxSpilledItemsPerCaller     = 100_000
	// maxRemovalChecks bounds the reads one poll spends confirming that entries
	// left a window.
	maxRemovalChecks = 20

	// setCodeMask is what an exact code may use: three bytes in a snapshot.
	setCodeMask uint32 = 1<<24 - 1
	// setDigestBytes is the length of a digest, 128 bits: the SHA-256 of what
	// it summarizes, cut short.
	setDigestBytes = 16
)

// setDigest summarizes what is too free-form to keep exactly. Zero means the
// entry has none.
type setDigest [setDigestBytes]byte

// digestOf returns the digest of parts, each length-prefixed so that where one
// ends and the next begins cannot be chosen.
func digestOf(parts ...string) setDigest {
	h := sha256.New()
	for _, p := range parts {
		_, _ = h.Write(binary.AppendUvarint(nil, uint64(len(p))))
		_, _ = h.Write([]byte(p))
	}
	var d setDigest
	copy(d[:], h.Sum(nil))
	return d
}

// setVersion is what a cursor remembers of an entry.
type setVersion struct {
	Code   uint32
	Digest setDigest
}

// setSnapshot maps each entry's key to its version.
type setSnapshot map[string]setVersion

// setEntry carries a version and whatever the occurrence reporting the entry
// needs to say about it.
type setEntry struct {
	// Version is an exact code, up to 24 bits.
	Version uint32
	// Digest covers what has no exact code.
	Digest setDigest
	Info   any
}

func (e setEntry) version() setVersion {
	return setVersion{Code: e.Version & setCodeMask, Digest: e.Digest}
}

type setFetched struct {
	Entries map[string]setEntry
	// Window reports that Entries is only the front of the set, so an entry
	// that is missing may have been pushed out rather than removed.
	Window bool
	// Missing reports that what the subscription watches does not exist. It
	// fails the first poll with NotFound; afterwards the set is empty.
	Missing bool
	// Unobserved names keys this read could not see, such as the invitations
	// of a read that was refused them. Such a key that is in the cursor is not
	// reported as removed and stays in it until a read can see it again.
	Unobserved func(key string) bool
	// PollHint is how long GitHub asks pollers to wait; zero for none.
	PollHint time.Duration
}

func (f setFetched) snapshot() setSnapshot {
	out := make(setSnapshot, len(f.Entries))
	for k, e := range f.Entries {
		out[k] = e.version()
	}
	return out
}

const (
	setAdded   = "added"
	setRemoved = "removed"
	setChanged = "changed"
)

// setChange is one difference between the set in a cursor and the current set.
type setChange struct {
	Kind string
	Key  string
	// Old is the code in the cursor, for removed and changed entries.
	Old uint32
	// New is the current entry, for added and changed entries.
	New setEntry
}

// diffSets lists what differs between the cursor's set and the current one,
// ordered by key so that the same two sets always give the same changes in the
// same order.
func diffSets(prev setSnapshot, cur map[string]setEntry) []setChange {
	var changes []setChange
	for key, entry := range cur {
		old, ok := prev[key]
		switch {
		case !ok:
			changes = append(changes, setChange{Kind: setAdded, Key: key, New: entry})
		case old != entry.version():
			changes = append(changes, setChange{Kind: setChanged, Key: key, Old: old.Code, New: entry})
		}
	}
	for key, old := range prev {
		if _, ok := cur[key]; !ok {
			changes = append(changes, setChange{Kind: setRemoved, Key: key, Old: old.Code})
		}
	}
	keys := make([]string, 0, len(changes))
	for _, c := range changes {
		keys = append(keys, c.Key)
	}
	order := orderedSetKeys(keys)
	rank := make(map[string]int, len(order))
	for i, k := range order {
		rank[k] = i
	}
	slices.SortFunc(changes, func(a, b setChange) int { return rank[a.Key] - rank[b.Key] })
	return changes
}

func applySetChange(next setSnapshot, c setChange) {
	if c.Kind == setRemoved {
		delete(next, c.Key)
		return
	}
	next[c.Key] = c.New.version()
}

// parseSetKey returns the integer a key spells, if it spells one canonically.
func parseSetKey(key string) (int64, bool) {
	n, err := strconv.ParseInt(key, 10, 64)
	return n, err == nil && n >= 0 && strconv.FormatInt(n, 10) == key
}

// orderedSetKeys sorts keys numerically when every key is an integer and
// lexically otherwise.
func orderedSetKeys(keys []string) []string {
	out := slices.Clone(keys)
	numeric := true
	for _, k := range out {
		if _, ok := parseSetKey(k); !ok {
			numeric = false
			break
		}
	}
	if numeric {
		slices.SortFunc(out, func(a, b string) int {
			x, _ := parseSetKey(a)
			y, _ := parseSetKey(b)
			switch {
			case x < y:
				return -1
			case x > y:
				return 1
			}
			return 0
		})
	} else {
		slices.Sort(out)
	}
	return out
}

const (
	snapshotNumeric   = 1
	snapshotVersioned = 2
	snapshotDigested  = 4
)

// encodeSetSnapshot packs a snapshot: a flags byte, the entry count, then each
// key (a varint distance from the previous integer key, or a length-prefixed
// string) and, when any entry has a code, every entry's code in three bytes
// and, when any has a digest, every entry's digest.
func encodeSetSnapshot(s setSnapshot) []byte {
	keys := make([]string, 0, len(s))
	for k := range s {
		keys = append(keys, k)
	}
	keys = orderedSetKeys(keys)

	var flags byte
	numeric := true
	for _, k := range keys {
		if _, ok := parseSetKey(k); !ok {
			numeric = false
		}
		if s[k].Code != 0 {
			flags |= snapshotVersioned
		}
		if s[k].Digest != (setDigest{}) {
			flags |= snapshotDigested
		}
	}
	if numeric {
		flags |= snapshotNumeric
	}

	out := []byte{flags}
	out = binary.AppendUvarint(out, uint64(len(keys)))
	var previous int64
	for _, k := range keys {
		if numeric {
			n, _ := parseSetKey(k)
			out = binary.AppendVarint(out, n-previous)
			previous = n
		} else {
			out = binary.AppendVarint(out, int64(len(k)))
			out = append(out, k...)
		}
		if flags&snapshotVersioned != 0 {
			var code [4]byte
			binary.BigEndian.PutUint32(code[:], s[k].Code)
			out = append(out, code[1:]...)
		}
		if flags&snapshotDigested != 0 {
			digest := s[k].Digest
			out = append(out, digest[:]...)
		}
	}
	return out
}

var errSnapshotCorrupt = errors.New("snapshot is not valid")

func decodeSetSnapshot(b []byte) (setSnapshot, error) {
	if len(b) < 2 {
		return nil, errSnapshotCorrupt
	}
	flags := b[0]
	count, n := binary.Uvarint(b[1:])
	if n <= 0 || count > maxSpilledItems {
		return nil, errSnapshotCorrupt
	}
	b = b[1+n:]
	// Every entry takes at least its key and what the flags add, so a count
	// beyond what is left is a cursor lying about its size, and must not be
	// allocated for.
	minEntry := 1
	if flags&snapshotVersioned != 0 {
		minEntry += 3
	}
	if flags&snapshotDigested != 0 {
		minEntry += setDigestBytes
	}
	if count > uint64(len(b)/minEntry) {
		return nil, errSnapshotCorrupt
	}
	out := make(setSnapshot, count)
	var previous int64
	for range count {
		var key string
		if flags&snapshotNumeric != 0 {
			delta, n := binary.Varint(b)
			if n <= 0 || delta < 0 || delta > 1<<62 {
				return nil, errSnapshotCorrupt
			}
			b = b[n:]
			previous += delta
			key = strconv.FormatInt(previous, 10)
		} else {
			length, n := binary.Varint(b)
			if n <= 0 || length < 0 || length > int64(len(b)-n) {
				return nil, errSnapshotCorrupt
			}
			end := n + int(length)
			key = string(b[n:end])
			b = b[end:]
		}
		var version setVersion
		if flags&snapshotVersioned != 0 {
			if len(b) < 3 {
				return nil, errSnapshotCorrupt
			}
			version.Code = uint32(b[0])<<16 | uint32(b[1])<<8 | uint32(b[2])
			b = b[3:]
		}
		if flags&snapshotDigested != 0 {
			if len(b) < setDigestBytes {
				return nil, errSnapshotCorrupt
			}
			copy(version.Digest[:], b)
			b = b[setDigestBytes:]
		}
		out[key] = version
	}
	if len(b) != 0 {
		return nil, errSnapshotCorrupt
	}
	return out, nil
}

// setSpill holds the sets of cursors too small to carry them. A cursor names
// its entry with a random reference, so one caller cannot read another's set
// without holding the cursor, and the entry is also tied to its subscription.
// Entries are immutable, so repeating a poll with an old cursor still finds
// the set that cursor described.
//
// The least recently used set is the first to go, and each caller, told apart
// by its token as the conditional cache does, may hold only part of the store:
// a caller that polls often or starts a great many subscriptions then evicts
// its own oldest sets, not another caller's.
type setSpill struct {
	mu      sync.Mutex
	entries map[string]*list.Element // of *spilledSet
	order   *list.List               // most recently used first
	items   int
	callers map[string]*spillUse
}

type spilledSet struct {
	ref          string
	caller       string
	subscription string
	snapshot     setSnapshot
}

// spillUse is what one caller holds of the store.
type spillUse struct{ snapshots, items int }

func newSetSpill() *setSpill {
	return &setSpill{entries: map[string]*list.Element{}, order: list.New(), callers: map[string]*spillUse{}}
}

var setSpillStore = newSetSpill()

func (s *setSpill) put(caller, subscription string, snapshot setSnapshot) string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	ref := base64.RawURLEncoding.EncodeToString(buf)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries[ref] = s.order.PushFront(&spilledSet{ref: ref, caller: caller, subscription: subscription, snapshot: snapshot})
	s.items += len(snapshot)
	use := s.callers[caller]
	if use == nil {
		use = &spillUse{}
		s.callers[caller] = use
	}
	use.snapshots++
	use.items += len(snapshot)

	for use.snapshots > 1 && (use.snapshots > maxSpilledSnapshotsPerCaller || use.items > maxSpilledItemsPerCaller) {
		s.evictOldest(func(e *spilledSet) bool { return e.caller == caller })
	}
	for s.order.Len() > 1 && (s.order.Len() > maxSpilledSnapshots || s.items > maxSpilledItems) {
		s.evictOldest(func(*spilledSet) bool { return true })
	}
	return ref
}

// evictOldest drops the least recently used set that match accepts. The most
// recent set is never dropped, so the cursor just issued always resolves.
func (s *setSpill) evictOldest(match func(*spilledSet) bool) {
	for el := s.order.Back(); el != nil && el != s.order.Front(); el = el.Prev() {
		entry := el.Value.(*spilledSet)
		if !match(entry) {
			continue
		}
		s.order.Remove(el)
		delete(s.entries, entry.ref)
		s.items -= len(entry.snapshot)
		use := s.callers[entry.caller]
		use.snapshots--
		use.items -= len(entry.snapshot)
		if use.snapshots == 0 {
			delete(s.callers, entry.caller)
		}
		return
	}
}

func (s *setSpill) get(ref, subscription string) (setSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	el, ok := s.entries[ref]
	if !ok || el.Value.(*spilledSet).subscription != subscription {
		return nil, false
	}
	s.order.MoveToFront(el)
	return el.Value.(*spilledSet).snapshot, true
}

// setState is the position of a set subscription.
type setState struct {
	// Inline is the encoded snapshot, when it fits in a cursor.
	Inline string `json:"s,omitempty"`
	// Ref names the snapshot held in this process, when it does not.
	Ref string `json:"r,omitempty"`
	// Seq numbers the batches of changes reported so far. It starts from the
	// time the subscription began, so event IDs differ between subscriptions to
	// the same set, and it is the same however often one cursor is polled.
	Seq int64 `json:"q"`
}

func newSetState(caller, subscription string, snapshot setSnapshot, seq int64) json.RawMessage {
	state := setState{Seq: seq}
	if encoded := encodeSetSnapshot(snapshot); len(encoded) <= maxInlineSnapshotBytes {
		state.Inline = base64.RawURLEncoding.EncodeToString(encoded)
	} else {
		state.Ref = setSpillStore.put(caller, subscription, snapshot)
	}
	return encodeEventState(state)
}

// loadSetState returns the snapshot a cursor describes. held is false when the
// cursor names a snapshot this process no longer has.
func loadSetState(raw json.RawMessage, subscription string) (snapshot setSnapshot, seq int64, held bool, err error) {
	var state setState
	if err := json.Unmarshal(raw, &state); err != nil || (state.Inline == "") == (state.Ref == "") {
		return nil, 0, false, errSnapshotCorrupt
	}
	if state.Ref != "" {
		snapshot, held = setSpillStore.get(state.Ref, subscription)
		return snapshot, state.Seq, held, nil
	}
	encoded, err := base64.RawURLEncoding.DecodeString(state.Inline)
	if err != nil {
		return nil, 0, false, errSnapshotCorrupt
	}
	snapshot, err = decodeSetSnapshot(encoded)
	return snapshot, state.Seq, err == nil, err
}

// setBatch is the batch of changes one poll reports.
type setBatch struct {
	// Number identifies the batch within the subscription: the same cursor
	// always yields the same number, and each batch that reports something has
	// a higher one.
	Number int64
	// At is when the set was read.
	At      time.Time
	changes map[string]setChange
}

// Change returns the change to key in this batch, if there is one.
func (b setBatch) Change(key string) (setChange, bool) {
	c, ok := b.changes[key]
	return c, ok
}

// setSource is what a set event supplies: how to read its set and how to turn
// a difference into an occurrence.
type setSource[A any] struct {
	// fetch reads the whole current set, or a window of it.
	fetch func(ctx context.Context, client *gogithub.Client, args A) (setFetched, error)
	// occur builds the occurrence for a change. ok is false for a change that
	// is tracked but not reported.
	occur func(args A, change setChange, batch setBatch) (occurrence events.Occurrence, ok bool)
	// confirmRemoved, for a windowed set, reports which of the entries missing
	// from the window really left the set. The rest were pushed out of the
	// window and are dropped without an occurrence.
	confirmRemoved func(ctx context.Context, client *gogithub.Client, args A, keys []string) (gone map[string]bool, err error)
}

type setPoller[A any] struct {
	client eventsClientFunc
	source setSource[A]
}

func newSetPoller[A any](client eventsClientFunc, source setSource[A]) events.Poller {
	return &setPoller[A]{client: client, source: source}
}

// Poll implements events.Poller.
func (p *setPoller[A]) Poll(ctx context.Context, sub events.Subscription, req events.PollRequest) (events.PollResult, error) {
	args, ok := sub.Arguments.(A)
	if !ok {
		return events.PollResult{}, fmt.Errorf("event %q: backend expects %T arguments, got %T", sub.Event, *new(A), sub.Arguments)
	}
	client, err := p.client.resolve(ctx)
	if err != nil {
		return events.PollResult{}, err
	}
	fetched, err := p.source.fetch(ctx, client, args)
	if err != nil {
		return events.PollResult{}, err
	}
	now := time.Now()
	caller := accountsScope(ctx)

	baseline := func(seq int64, truncated bool) events.PollResult {
		return events.PollResult{
			State:     newSetState(caller, sub.Key, fetched.snapshot(), seq),
			Truncated: truncated,
			NextPoll:  fetched.PollHint,
		}
	}
	if req.State == nil {
		if fetched.Missing {
			return events.PollResult{}, events.NotFound("subscription", "subscription target not found or not accessible")
		}
		return baseline(now.Unix(), false), nil
	}
	prev, seq, held, err := loadSetState(req.State, sub.Key)
	if err != nil {
		return events.PollResult{}, events.InvalidParams("cursor does not match this subscription")
	}
	if !held {
		// The position was held in a process that no longer has it, so what
		// changed since is unknown. Resume from the current set.
		return baseline(seq, true), nil
	}

	changes := diffSets(prev, fetched.Entries)
	if fetched.Unobserved != nil {
		// What the read could not see stays in the cursor, so it counts
		// against what a cursor can track like what it could.
		kept := 0
		changes = slices.DeleteFunc(changes, func(c setChange) bool {
			unseen := c.Kind == setRemoved && fetched.Unobserved(c.Key)
			if unseen {
				kept++
			}
			return unseen
		})
		if len(fetched.Entries)+kept > maxTrackedSetEntries {
			return events.PollResult{}, errSetTooLarge("the set, with the entries kept from an earlier read,")
		}
	}
	if len(changes) == 0 {
		return events.PollResult{State: req.State, NextPoll: fetched.PollHint}, nil
	}

	// An entry missing from a window may only have been pushed out of it.
	deferred := map[string]bool{}
	dropped := map[string]bool{}
	if fetched.Window && p.source.confirmRemoved != nil {
		var removed []string
		for _, c := range changes {
			if c.Kind == setRemoved {
				removed = append(removed, c.Key)
			}
		}
		if len(removed) > maxRemovalChecks {
			for _, key := range removed[maxRemovalChecks:] {
				deferred[key] = true
			}
			removed = removed[:maxRemovalChecks]
		}
		gone, err := p.source.confirmRemoved(ctx, client, args, removed)
		if err != nil {
			return events.PollResult{}, err
		}
		for _, key := range removed {
			if !gone[key] {
				dropped[key] = true
			}
		}
	}

	result := events.PollResult{NextPoll: fetched.PollHint}
	next := maps.Clone(prev)
	batch := setBatch{Number: seq + 1, At: now, changes: make(map[string]setChange, len(changes))}
	for _, c := range changes {
		batch.changes[c.Key] = c
	}
	var floor time.Time
	if req.MaxAge > 0 {
		floor = now.Add(-req.MaxAge)
	}
	type reported struct {
		change     setChange
		occurrence events.Occurrence
	}
	var pending []reported
	for _, c := range changes {
		switch {
		case deferred[c.Key]:
			result.HasMore = true
			continue
		case dropped[c.Key]:
			applySetChange(next, c)
			continue
		}
		occurrence, report := p.source.occur(args, c, batch)
		switch {
		case !report:
			applySetChange(next, c)
		case !floor.IsZero() && occurrence.Timestamp.Before(floor):
			result.Truncated = true
			applySetChange(next, c)
		default:
			pending = append(pending, reported{c, occurrence})
		}
	}
	// Oldest first, so that what a full poll leaves for the next is the newest.
	// Changes arrive in key order, which breaks ties.
	slices.SortStableFunc(pending, func(a, b reported) int {
		return a.occurrence.Timestamp.Compare(b.occurrence.Timestamp)
	})
	for _, r := range pending {
		if len(result.Events) == req.MaxEvents {
			result.HasMore = true
			break
		}
		result.Events = append(result.Events, r.occurrence)
		applySetChange(next, r.change)
	}
	if len(result.Events) > 0 {
		seq = batch.Number
	}
	result.State = newSetState(caller, sub.Key, next, seq)
	return result, nil
}

// errSetTooLarge reports a set bigger than a poll can read.
func errSetTooLarge(what string) error {
	limit := maxTrackedSetEntries
	return events.ResourceExhausted(
		fmt.Sprintf("%s has more than %d entries, which is too many to track by polling", what, limit),
		"tracked_set_size", limit)
}

// accountsReadSet reads every page of a list, failing when it is longer than a
// poll can track, and returns the entries keyed by key.
func accountsReadSet[T any](ctx context.Context, client *gogithub.Client, path string, what, operation, target string, allowMissing bool, entry func(T) (key string, e setEntry, ok bool)) (entries map[string]setEntry, first accountsPage, found bool, err error) {
	items, first, found, more, err := accountsListAll[T](ctx, client, path, maxTrackedSetPages, operation, target, allowMissing)
	if err != nil {
		return nil, accountsPage{}, false, err
	}
	if more {
		return nil, accountsPage{}, false, errSetTooLarge(what)
	}
	entries = make(map[string]setEntry, len(items))
	for _, item := range items {
		if key, e, ok := entry(item); ok {
			entries[key] = e
		}
	}
	return entries, first, found, nil
}
