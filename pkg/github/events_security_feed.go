package github

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	// feedShareWindow is how long a response is reused by the subscriptions
	// that read the same list, before the API is asked again.
	feedShareWindow = 2 * time.Second
	// maxFeedCacheEntries bounds the responses kept to share and revalidate.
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

// feedFetcher reads lists with conditional requests and shares the results
// between the subscriptions of one backend. A list is only ever shared between
// reads made with the same client, so a subscription never sees what another
// caller's token could read and its own could not.
//
// The API answers a read whose ETag is unchanged with 304, which does not
// count against the rate limit, and the previous result is reused. Reads of
// the same list within feedShareWindow of each other do not reach the API at
// all.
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
	// mu serializes reads of one list, so concurrent subscriptions share one
	// request.
	mu           sync.Mutex
	etag         string
	lastModified string
	fetched      time.Time
	have         bool
	result       feedRead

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
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.have && f.now().Sub(e.fetched) < feedShareWindow {
		return e.result, nil
	}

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
		e.fetched = f.now()
		e.result.date = responseDate(resp, e.fetched)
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
	e.fetched = f.now()
	e.etag = resp.Header.Get("ETag")
	e.lastModified = resp.Header.Get("Last-Modified")
	e.have = true
	e.result = feedRead{
		items:        items,
		date:         responseDate(resp, e.fetched),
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

// securityFeedState is the position of a subscription: the last transition delivered,
// and the ledger.
//
// Positions are in seconds, so a transition that becomes visible after a poll
// with the same timestamp as one already delivered, and sorting before it, is
// not seen; GitHub dates changes when it makes them, so such a gap needs the
// two to land in one second, on opposite sides of a poll.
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

// feedLedger remembers the state of the objects most recently seen, as
// "<key>.<entry>", most recent first.
type feedLedger []string

func (l feedLedger) lookup(key string) (string, bool) {
	for _, record := range l {
		if k, entry, ok := strings.Cut(record, "."); ok && k == key {
			return entry, true
		}
	}
	return "", false
}

// with records the entry for key as the most recent.
func (l feedLedger) with(key, entry string) feedLedger {
	out := make(feedLedger, 0, min(len(l)+1, feedLedgerSize))
	out = append(out, key+"."+entry)
	for _, record := range l {
		if k, _, _ := strings.Cut(record, "."); k != key && len(out) < feedLedgerSize {
			out = append(out, record)
		}
	}
	return out
}

// ledgerOf seeds a ledger from the first page of a feed read newest first.
func ledgerOf(items []feedItem) feedLedger {
	var ledger feedLedger
	for _, it := range items {
		if it.entry != "" && len(ledger) < feedLedgerSize {
			ledger = append(ledger, it.key+"."+it.entry)
		}
	}
	return ledger
}

// scanFeedSpec is what differs between the feeds that scan a list: the lists
// themselves and how their objects read as transitions.
type scanFeedSpec[A any] struct {
	// target names what is read, for errors.
	target string
	// list is the request for a page of the list, newest update first.
	list func(args A, page feedPage) string
	// listSince, when set, is the same list restricted to what changed since a
	// time, for feeds whose API can filter by update time. It spares reading
	// what a position has already passed, so a quiet list is a short,
	// revalidatable response.
	listSince func(args A, since time.Time, page feedPage) string
	// decode turns a page of the list into items.
	decode func(args A, body []byte) ([]feedItem, error)
	// actions are the actions the subscription asked for; empty means all.
	actions func(args A) []string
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

	var (
		items    []feedItem
		interval time.Duration
		reached  bool
		more     bool
		seen     = map[string]bool{}
		page     feedPage
	)
	for n := 1; ; n++ {
		uri := s.spec.list(args, page)
		if s.spec.listSince != nil {
			uri = s.spec.listSince(args, time.Unix(start.At, 0).UTC(), page)
		}
		pageRead, err := read(uri)
		if err != nil {
			return events.PollResult{}, err
		}
		interval = max(interval, pageRead.pollInterval)
		for _, it := range pageRead.items {
			switch {
			case it.updated.Unix() < start.At:
				reached = true
			case !seen[it.key]:
				seen[it.key] = true
				items = append(items, it)
			}
		}
		if reached || pageRead.next == (feedPage{}) {
			break
		}
		if n == maxFeedPagesPerPoll {
			more = true
			break
		}
		page = pageRead.next
	}

	ledger := feedLedger(state.Ledger)
	var cands []feedCand
	for _, it := range items {
		prior, known := ledger.lookup(it.key)
		for _, ev := range it.derive(prior, known) {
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

	// Reading newest first, the transitions between the cursor and the oldest
	// object read are out of reach when the budget runs out. An object's
	// transitions can be older than the update that put it in this list, so
	// reading from the other end could not tell what a position had passed.
	result := events.PollResult{NextPoll: interval, Truncated: more}
	pending := map[string]bool{}
	position := start
walk:
	for i, c := range cands {
		switch {
		case !floor.IsZero() && c.event.at.Before(floor):
			result.Truncated = true
		case len(wanted) > 0 && !slices.Contains(wanted, c.event.action):
		case len(result.Events) == req.MaxEvents:
			result.HasMore = true
			for _, rest := range cands[i:] {
				pending[rest.pos.Key] = true
			}
			break walk
		default:
			result.Events = append(result.Events, c.event.occurrence)
		}
		position = c.pos
	}

	// The ledger takes what each object shows now, except where transitions are
	// still to be delivered, which a later poll needs to derive again.
	for _, it := range slices.Backward(items) {
		if it.entry != "" && !pending[it.key] {
			ledger = ledger.with(it.key, it.entry)
		}
	}
	result.State = encodeEventState(securityFeedState{At: position.At, Key: position.Key, Order: position.Order, Ledger: ledger})
	return result, nil
}

// startFromNow positions a new subscription after everything the list already
// shows, in the API's own time.
func (s *scanFeed[A]) startFromNow(args A, read func(string) (feedRead, error)) (events.PollResult, error) {
	first, err := read(s.spec.list(args, feedPage{}))
	if err != nil {
		return events.PollResult{}, err
	}
	now := first.date.Unix()
	position := feedPosition{At: now, Order: -1}
	for _, it := range first.items {
		for _, ev := range it.derive("", false) {
			if pos := positionOf(it.key, ev); pos.At >= now && pos.compare(position) > 0 {
				position = pos
			}
		}
	}
	state := securityFeedState{At: position.At, Key: position.Key, Order: position.Order, Ledger: ledgerOf(first.items)}
	return events.PollResult{State: encodeEventState(state), NextPoll: first.pollInterval}, nil
}
