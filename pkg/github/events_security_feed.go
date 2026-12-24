package github

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
)

// The security events read lists that GitHub keeps ordered by when an object
// last changed, and have no history to read transitions from. A poll therefore
// derives transitions from the snapshot each object shows: its creation, fix,
// dismissal and similar timestamps date the transition, and the few
// transitions that leave no timestamp (a reopening, a change of validity) are
// found by comparing the snapshot with what the subscription last saw. What the
// subscription last saw is a small ledger kept in the cursor, so a poll is
// stateless on the server and any replica can answer it.

const (
	feedPerPage = 100
	// maxFeedPagesPerPoll bounds the API calls one poll spends reading a feed. A
	// longer backlog of changes is drained over successive polls, or, for feeds
	// read newest first, reported as a gap.
	maxFeedPagesPerPoll = 3
	// feedLedgerSize bounds how many recently updated objects a subscription
	// remembers the state of, which also bounds the cursor.
	feedLedgerSize = 40
	// feedWatermarkLag is how far behind the API's clock a poll that read
	// everything leaves its position, so a change that is dated before the poll
	// but only becomes listable after it is still reported by the next one.
	feedWatermarkLag = time.Minute
	// maxFeedCacheEntries bounds the responses kept to revalidate.
	maxFeedCacheEntries = 64
)

// feedPage identifies a page of a list: by cursor where the API pages by
// cursor, by number otherwise. The zero value is the first page.
type feedPage struct {
	After    string
	NextPage int
}

func (p feedPage) apply(query url.Values) {
	switch {
	case p.After != "":
		query.Set("after", p.After)
	case p.NextPage > 0:
		query.Set("page", strconv.Itoa(p.NextPage))
	}
}

// feedEvent is a transition read from a snapshot.
type feedEvent struct {
	action string
	at     time.Time
	// order ranks transitions of one object that share a second.
	order      int
	occurrence events.Occurrence
}

// feedItem is one object of a list, reduced to what a poll needs. Items are
// shared between subscriptions and must not be modified.
type feedItem struct {
	// key identifies the object within the feed: an alert number or advisory ID.
	key string
	// updated is the time the list is ordered by.
	updated time.Time
	// entry is what the ledger keeps of the object's state, or "" for a feed
	// that keeps none.
	entry string
	// derive returns the transitions the snapshot shows. prior is the ledger
	// entry from the last time the subscription saw the object, when known.
	derive func(prior string, known bool) []feedEvent
}

// feedRead is one page of a list.
type feedRead struct {
	items []feedItem
	// date is the API's clock when it answered.
	date         time.Time
	next         feedPage
	pollInterval time.Duration
}

// feedFetcher reads lists with conditional requests and shares the requests
// between the subscriptions of one backend. A list is only ever shared between
// reads made with the same client, so a subscription never sees what another
// caller's token could read and its own could not.
//
// The API answers a read whose ETag is unchanged with 304, which does not
// count against the rate limit, and the previous result is reused. Every read
// is answered by a request made after it was asked for: reads of one list that
// are waiting on a request in flight share the next one, and none is answered
// from an earlier request, so a read made for a webhook, or to start a
// subscription, never sees a list older than that moment.
type feedFetcher struct {
	now func() time.Time

	mu      sync.Mutex
	entries map[feedKey]*feedEntry
}

type feedKey struct {
	client *gogithub.Client
	uri    string
}

type feedEntry struct {
	// started counts the requests begun for this list, read without mu.
	started atomic.Uint64

	// mu serializes the requests of one list, and guards what follows.
	mu           sync.Mutex
	etag         string
	lastModified string
	have         bool
	result       feedRead
	// settled is the request that last finished, and settledErr how it ended.
	settled    uint64
	settledErr error

	// touched is the last use, guarded by feedFetcher.mu.
	touched time.Time
}

func newFeedFetcher() *feedFetcher {
	return &feedFetcher{now: time.Now, entries: map[feedKey]*feedEntry{}}
}

func (f *feedFetcher) entry(key feedKey) *feedEntry {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.entries[key]
	if !ok {
		if len(f.entries) >= maxFeedCacheEntries {
			var oldest feedKey
			var at time.Time
			for k, candidate := range f.entries {
				if at.IsZero() || candidate.touched.Before(at) {
					oldest, at = k, candidate.touched
				}
			}
			delete(f.entries, oldest)
		}
		e = &feedEntry{}
		f.entries[key] = e
	}
	e.touched = f.now()
	return e
}

// read returns the page at uri, decoded by decode.
func (f *feedFetcher) read(ctx context.Context, client *gogithub.Client, uri, target string, decode func([]byte) ([]feedItem, error)) (feedRead, error) {
	e := f.entry(feedKey{client: client, uri: uri})
	arrived := e.started.Load()
	e.mu.Lock()
	defer e.mu.Unlock()

	// A request begun after this read arrived answers it. One begun before may
	// predate what the read is for, so it never does. A caller's cancellation
	// is not an answer for anyone else.
	if e.settled > arrived && !errors.Is(e.settledErr, context.Canceled) && !errors.Is(e.settledErr, context.DeadlineExceeded) {
		if e.settledErr != nil {
			return feedRead{}, e.settledErr
		}
		return e.result, nil
	}

	round := e.started.Add(1)
	result, err := f.fetch(ctx, e, client, uri, target, decode)
	e.settled, e.settledErr = round, err
	return result, err
}

// fetch makes one request for the list of e, revalidating what e holds.
func (f *feedFetcher) fetch(ctx context.Context, e *feedEntry, client *gogithub.Client, uri, target string, decode func([]byte) ([]feedItem, error)) (feedRead, error) {
	req, err := client.NewRequest(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return feedRead{}, fmt.Errorf("creating request for %s: %w", target, err)
	}
	if e.have {
		switch {
		case e.etag != "":
			req.Header.Set("If-None-Match", e.etag)
		case e.lastModified != "":
			req.Header.Set("If-Modified-Since", e.lastModified)
		}
	}
	var body json.RawMessage
	resp, err := client.Do(req, &body)
	if resp != nil && resp.Response != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil && e.have && resp != nil && resp.Response != nil && resp.StatusCode == http.StatusNotModified {
		e.result.date = responseDate(resp, f.now())
		e.result.pollInterval = pollInterval(resp)
		return e.result, nil
	}
	if err != nil {
		return feedRead{}, eventsAPIError("listing "+target, target, resp, err)
	}

	items, err := decode(body)
	if err != nil {
		return feedRead{}, fmt.Errorf("decoding %s: %w", target, err)
	}
	e.etag = resp.Header.Get("ETag")
	e.lastModified = resp.Header.Get("Last-Modified")
	e.have = true
	e.result = feedRead{
		items:        items,
		date:         responseDate(resp, f.now()),
		next:         feedPage{After: resp.After, NextPage: resp.NextPage},
		pollInterval: pollInterval(resp),
	}
	return e.result, nil
}

// responseDate is the API's clock, which positions subscriptions in the API's
// time rather than the local one.
func responseDate(resp *gogithub.Response, fallback time.Time) time.Time {
	if date, err := http.ParseTime(resp.Header.Get("Date")); err == nil {
		return date
	}
	return fallback
}

// pollInterval is the wait the API asks for with X-Poll-Interval, when it does.
func pollInterval(resp *gogithub.Response) time.Duration {
	seconds, err := strconv.Atoi(resp.Header.Get("X-Poll-Interval"))
	if err != nil || seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

// feedPosition orders transitions within a feed. A poll delivers everything
// after the position its cursor holds.
type feedPosition struct {
	At    int64
	Key   string
	Order int
}

func (p feedPosition) compare(q feedPosition) int {
	return cmp.Or(cmp.Compare(p.At, q.At), compareFeedKeys(p.Key, q.Key), cmp.Compare(p.Order, q.Order))
}

// compareFeedKeys orders numbers numerically and identifiers of equal length
// alphabetically, which is all the feeds' keys need.
func compareFeedKeys(a, b string) int {
	return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b))
}

func positionOf(key string, ev feedEvent) feedPosition {
	return feedPosition{At: ev.at.Unix(), Key: key, Order: ev.order}
}

// securityFeedState is the position of a subscription: the last transition
// delivered, or the watermark behind which a poll that read everything left it,
// and the ledger.
//
// Positions are in seconds, so a transition that becomes visible after a poll
// with the same timestamp as one already delivered, and sorting before it, is
// not seen; GitHub dates changes when it makes them, so such a gap needs the
// two to land in one second, on opposite sides of a poll. The watermark trails
// the API's clock by feedWatermarkLag for the same reason.
type securityFeedState struct {
	At     int64    `json:"t"`
	Key    string   `json:"k,omitempty"`
	Order  int      `json:"o"`
	Ledger []string `json:"l,omitempty"`
}

func (s securityFeedState) position() feedPosition {
	return feedPosition{At: s.At, Key: s.Key, Order: s.Order}
}

func (s securityFeedState) valid() bool {
	if s.At < 0 || len(s.Key) > 64 || s.Order < -1 || s.Order > 100 || len(s.Ledger) > feedLedgerSize {
		return false
	}
	for _, entry := range s.Ledger {
		if len(entry) > 48 {
			return false
		}
	}
	return true
}

// feedLedger remembers the state of the objects most recently seen, most
// recent first, as records "<key>.<prior>". prior is what the object showed
// when the subscription last finished with it, which is what a reopening or a
// change of validity is found by comparing with.
//
// An object whose transitions were read but not all delivered, because the
// poll was full, has a record "<key>.<prior>/<observed>" instead. Its prior is
// kept, so the next poll derives the same transitions again, and observed is
// what it showed when they were read: if it shows something else by then, the
// transitions that were pending can no longer be told, and the poll reports a
// gap.
type feedLedger []string

// ledgerUnknown is the prior of an object the subscription had not seen.
const ledgerUnknown = "-"

type ledgerRecord struct {
	key, prior, observed string
}

func (r ledgerRecord) String() string {
	if r.observed == "" {
		return r.key + "." + r.prior
	}
	return r.key + "." + r.prior + "/" + r.observed
}

func parseLedgerRecord(record string) (ledgerRecord, bool) {
	key, rest, ok := strings.Cut(record, ".")
	if !ok {
		return ledgerRecord{}, false
	}
	prior, observed, _ := strings.Cut(rest, "/")
	return ledgerRecord{key: key, prior: prior, observed: observed}, true
}

func (l feedLedger) lookup(key string) (ledgerRecord, bool) {
	for _, record := range l {
		if rec, ok := parseLedgerRecord(record); ok && rec.key == key {
			return rec, true
		}
	}
	return ledgerRecord{}, false
}

// with records rec as the most recent, replacing the record of its object.
func (l feedLedger) with(rec ledgerRecord) feedLedger {
	out := make(feedLedger, 0, len(l)+1)
	out = append(out, rec.String())
	for _, record := range l {
		if k, _, _ := strings.Cut(record, "."); k != rec.key {
			out = append(out, record)
		}
	}
	return out
}

// without drops the record of the object with key.
func (l feedLedger) without(key string) feedLedger {
	out := make(feedLedger, 0, len(l))
	for _, record := range l {
		if k, _, _ := strings.Cut(record, "."); k != key {
			out = append(out, record)
		}
	}
	return out
}

// pendingKeys are the objects with transitions that were read and not
// delivered.
func (l feedLedger) pendingKeys() []string {
	var keys []string
	for _, record := range l {
		if rec, ok := parseLedgerRecord(record); ok && rec.observed != "" {
			keys = append(keys, rec.key)
		}
	}
	return keys
}

// trimmed keeps the ledger within feedLedgerSize, dropping the oldest records
// first and those of objects awaiting delivery last. lost reports that even
// those did not fit, so the prior of some object was dropped.
func (l feedLedger) trimmed() (kept feedLedger, lost bool) {
	pending := len(l.pendingKeys())
	if pending > feedLedgerSize {
		pending, lost = feedLedgerSize, true
	}
	room := feedLedgerSize - pending
	for _, record := range l {
		rec, _ := parseLedgerRecord(record)
		switch {
		case rec.observed != "":
			if pending > 0 {
				pending--
				kept = append(kept, record)
			}
		case room > 0:
			room--
			kept = append(kept, record)
		}
	}
	return kept, lost
}

// ledgerOf seeds a ledger from the first page of a feed read newest first.
func ledgerOf(items []feedItem) feedLedger {
	var ledger feedLedger
	for _, it := range items {
		if it.entry != "" && len(ledger) < feedLedgerSize {
			ledger = append(ledger, ledgerRecord{key: it.key, prior: it.entry}.String())
		}
	}
	return ledger
}

// scanFeedSpec is what differs between the feeds that scan a list: the lists
// themselves and how their objects read as transitions.
type scanFeedSpec[A any] struct {
	// target names what is read, for errors.
	target string
	// views name the lists that together hold the objects, for feeds whose API
	// lists them by a filter, such as the state. Feeds with one list leave it
	// empty, and list and listSince are then given the view "".
	views []string
	// list is the request for a page of a list, newest update first.
	list func(args A, view string, page feedPage) string
	// listSince, when set, is the same list restricted to what changed since a
	// time, for feeds whose API can filter by update time. It spares reading
	// what a position has already passed, so a quiet list is a short,
	// revalidatable response.
	listSince func(args A, view string, since time.Time, page feedPage) string
	// decode turns a page of the list into items.
	decode func(args A, body []byte) ([]feedItem, error)
	// actions are the actions the subscription asked for; empty means all.
	actions func(args A) []string
}

func (s scanFeedSpec[A]) lists() []string {
	if len(s.views) == 0 {
		return []string{""}
	}
	return s.views
}

// scanFeed serves a subscription by reading a list that is ordered by update
// time.
type scanFeed[A any] struct {
	spec    scanFeedSpec[A]
	client  eventsClientFunc
	fetcher *feedFetcher
}

func newScanFeed[A any](spec scanFeedSpec[A], client eventsClientFunc, fetcher *feedFetcher) events.Poller {
	return events.TypedPoller[A]((&scanFeed[A]{spec: spec, client: client, fetcher: fetcher}).poll)
}

type feedCand struct {
	pos   feedPosition
	event feedEvent
}

func (s *scanFeed[A]) poll(ctx context.Context, args A, req events.PollRequest) (events.PollResult, error) {
	client, err := s.client.resolve(ctx)
	if err != nil {
		return events.PollResult{}, err
	}
	decode := func(body []byte) ([]feedItem, error) { return s.spec.decode(args, body) }
	read := func(uri string) (feedRead, error) {
		return s.fetcher.read(ctx, client, uri, s.spec.target, decode)
	}

	if req.State == nil {
		return s.startFromNow(args, read)
	}
	var state securityFeedState
	if err := json.Unmarshal(req.State, &state); err != nil || !state.valid() {
		return events.PollResult{}, events.InvalidParams("cursor does not match this subscription")
	}
	start := state.position()

	scan, err := s.scan(args, start, read)
	if err != nil {
		return events.PollResult{}, err
	}

	// An object that changed again after some of its transitions were read and
	// before they were delivered can no longer be told them from, so the poll
	// reports a gap rather than passing over them silently.
	ledger := feedLedger(state.Ledger)
	gap := scan.more
	readKeys := map[string]bool{}
	var cands []feedCand
	for _, it := range scan.items {
		readKeys[it.key] = true
		rec, found := ledger.lookup(it.key)
		if found && rec.observed != "" && rec.observed != it.entry {
			gap = true
		}
		for _, ev := range it.derive(rec.prior, found && rec.prior != ledgerUnknown) {
			if pos := positionOf(it.key, ev); pos.compare(start) > 0 {
				cands = append(cands, feedCand{pos: pos, event: ev})
			}
		}
	}
	slices.SortFunc(cands, func(a, b feedCand) int { return a.pos.compare(b.pos) })

	var floor time.Time
	if req.MaxAge > 0 {
		floor = time.Now().Add(-req.MaxAge)
	}
	wanted := s.spec.actions(args)
	deliverable := func(c feedCand) bool {
		return len(wanted) == 0 || slices.Contains(wanted, c.event.action)
	}

	// Reading newest first, the transitions between the cursor and the oldest
	// object read are out of reach when the budget runs out. An object's
	// transitions can be older than the update that put it in this list, so
	// reading from the other end could not tell what a position had passed.
	result := events.PollResult{NextPoll: scan.interval}
	pending := map[string]bool{}
	position := start
walk:
	for i, c := range cands {
		switch {
		case !deliverable(c):
		case !floor.IsZero() && c.event.at.Before(floor):
			result.Truncated = true
		case len(result.Events) == req.MaxEvents:
			result.HasMore = true
			for _, rest := range cands[i:] {
				if deliverable(rest) {
					pending[rest.pos.Key] = true
				}
			}
			break walk
		default:
			result.Events = append(result.Events, c.event.occurrence)
		}
		position = c.pos
	}

	// The ledger takes what each object shows now. An object with transitions
	// still to be delivered keeps what it showed before, which a later poll
	// needs to derive them again, and is marked with what it shows now. A
	// record of such an object that was not read again is of one that vanished.
	next := ledger
	for _, key := range ledger.pendingKeys() {
		if !readKeys[key] {
			gap = true
			next = next.without(key)
		}
	}
	for _, it := range slices.Backward(scan.items) {
		if it.entry == "" {
			continue
		}
		rec := ledgerRecord{key: it.key, prior: it.entry}
		if pending[it.key] {
			prior, found := ledger.lookup(it.key)
			rec = ledgerRecord{key: it.key, prior: ledgerUnknown, observed: it.entry}
			if found {
				rec.prior = prior.prior
			}
		}
		next = next.with(rec)
	}
	next, lost := next.trimmed()

	// With nothing left to deliver, the position moves up to where the poll has
	// read to, so that a quiet period, or a run of updates that are not
	// transitions, is not read again and again.
	if !result.HasMore {
		if resume := (feedPosition{At: scan.resume.Unix(), Order: -1}); resume.compare(position) > 0 {
			position = resume
		}
	}
	result.Truncated = result.Truncated || gap || lost
	result.State = encodeEventState(securityFeedState{At: position.At, Key: position.Key, Order: position.Order, Ledger: next})
	return result, nil
}

// feedScan is what one poll read of a feed.
type feedScan struct {
	items []feedItem
	// more reports that the budget ran out before the position was reached.
	more     bool
	interval time.Duration
	// resume is how far the read reached: behind the API's clock when it read
	// everything the position had not passed, and at the oldest update it read
	// when it did not.
	resume time.Time
}

// scan reads the lists of the feed, newest update first, down to the position.
func (s *scanFeed[A]) scan(args A, start feedPosition, read func(string) (feedRead, error)) (feedScan, error) {
	var (
		out   feedScan
		date  time.Time
		seen  = map[string]bool{}
		since = time.Unix(start.At, 0).UTC()
	)
	for _, view := range s.spec.lists() {
		var page feedPage
		oldest := time.Time{}
		for n := 1; ; n++ {
			uri := s.spec.list(args, view, page)
			if s.spec.listSince != nil {
				uri = s.spec.listSince(args, view, since, page)
			}
			pageRead, err := read(uri)
			if err != nil {
				return feedScan{}, err
			}
			if date.IsZero() || pageRead.date.Before(date) {
				date = pageRead.date
			}
			out.interval = max(out.interval, pageRead.pollInterval)
			reached := false
			for _, it := range pageRead.items {
				if oldest.IsZero() || it.updated.Before(oldest) {
					oldest = it.updated
				}
				switch {
				case it.updated.Unix() < start.At:
					reached = true
				case !seen[it.key]:
					seen[it.key] = true
					out.items = append(out.items, it)
				}
			}
			if reached || pageRead.next == (feedPage{}) {
				break
			}
			if n == maxFeedPagesPerPoll {
				out.more = true
				// Everything updated after the oldest object read was read, and
				// what is older was not.
				out.resume = laterOf(out.resume, minTime(oldest.Add(time.Second), date))
				break
			}
			page = pageRead.next
		}
	}
	if !out.more {
		out.resume = date.Add(-feedWatermarkLag)
	}
	return out, nil
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// startFromNow positions a new subscription after everything the lists already
// show, in the API's own time.
func (s *scanFeed[A]) startFromNow(args A, read func(string) (feedRead, error)) (events.PollResult, error) {
	var (
		items    []feedItem
		interval time.Duration
		date     time.Time
	)
	for _, view := range s.spec.lists() {
		first, err := read(s.spec.list(args, view, feedPage{}))
		if err != nil {
			return events.PollResult{}, err
		}
		if date.IsZero() || first.date.Before(date) {
			date = first.date
		}
		interval = max(interval, first.pollInterval)
		items = append(items, first.items...)
	}
	now := date.Unix()
	position := feedPosition{At: now, Order: -1}
	for _, it := range items {
		for _, ev := range it.derive("", false) {
			if pos := positionOf(it.key, ev); pos.At >= now && pos.compare(position) > 0 {
				position = pos
			}
		}
	}
	state := securityFeedState{At: position.At, Key: position.Key, Order: position.Order, Ledger: ledgerOf(items)}
	return events.PollResult{State: encodeEventState(state), NextPoll: interval}, nil
}
