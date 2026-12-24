package github

import (
	"cmp"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
)

const (
	issueEventsPerPage = 100
	// maxIssueEventPagesPerPoll bounds the API calls one poll spends reading
	// the issue events. A longer backlog is drained over successive polls.
	maxIssueEventPagesPerPoll = 5
	maxCommentPagesPerPoll    = 5
	maxOpenedPagesPerPoll     = 3
	// maxCommentIDsKept bounds the comments remembered as already reported
	// from the second the position is in.
	maxCommentIDsKept = 16
)

// issueFeedItem is one entry of an upstream feed, in the order the feed
// produces them. A nil occurrence is an entry that is consumed without
// being reported.
type issueFeedItem struct {
	at  time.Time
	occ *events.Occurrence
	// advance moves the feed's position in the cursor past this entry.
	advance func(*issueLifecycleState)
}

// issueFeed is what one upstream source contributes to a poll. The poll merges
// its feeds by time, and a feed whose entries were not all consumed (because
// the batch is full) keeps its position at the last one that was.
type issueFeed struct {
	items []issueFeedItem
	// done moves the position past the whole feed once every entry has been
	// consumed. It is nil for a feed that has nothing to record.
	done func(*issueLifecycleState)
	// more reports that the feed stopped before the end of its source.
	more bool
	// truncated reports that entries may have been skipped.
	truncated bool
}

// issueEventsFeed reads the events of one issue, which the API lists oldest
// first. Each poll resumes from the page the last one ended on.
func (r *issueRun) issueEventsFeed(st *issueLifecycleState, start bool) (issueFeed, error) {
	path := issueRESTPath(r.args.Owner, r.args.Repo, "issues", strconv.Itoa(r.args.IssueNumber), "events")
	budget := maxIssueEventPagesPerPoll
	etags := map[int]string{}
	list := func(page int, etag string) (issueRESTPage[issueEventWire], error) {
		budget--
		pg, resp, err := listIssueRESTPage[issueEventWire](r.ctx, r.client, path, url.Values{
			"page": {strconv.Itoa(page)}, "per_page": {strconv.Itoa(issueEventsPerPage)},
		}, etag)
		if err != nil {
			return pg, issueAPIError("listing issue events", "issue", resp, err)
		}
		etags[page] = pg.ETag
		r.see(pg.ServerTime, pg.PollEvery)
		return pg, nil
	}
	// idle is the entity tag to keep when nothing is left to read after this
	// page: only a page that has room cannot be followed by another one, and
	// the empty page after a full one is read for that reason.
	idle := func(page int, pg issueRESTPage[issueEventWire]) string {
		if pg.NextPage == 0 && len(pg.Items) < issueEventsPerPage {
			return etags[page]
		}
		return ""
	}

	if start {
		// Only the newest event matters, and it is on the last page: go to the
		// last page that any response names, and past a full page whatever its
		// links say, as a cached page can name a last page that has since moved.
		page := 1
		pg, err := list(page, "")
		if err != nil {
			return issueFeed{}, err
		}
		var newest int64
		truncated := false
		for {
			if n := len(pg.Items); n > 0 {
				newest = pg.Items[n-1].ID
			}
			next := max(followingPage(page, pg, issueEventsPerPage), pg.LastPage)
			if next <= page {
				break
			}
			if budget == 0 {
				// The end of the history is out of reach of one poll: start
				// from the newest event reached, and say that older ones, from
				// before the subscription, may still be reported.
				truncated = true
				break
			}
			page = next
			if pg, err = list(page, ""); err != nil {
				return issueFeed{}, err
			}
		}
		// The page after a full last page is empty, and its entity tag stands
		// for there being nothing newer, so a quiet issue is not read afresh.
		st.ID, st.Page, st.ETag = newest, page, idle(page, pg)
		return issueFeed{truncated: truncated}, nil
	}

	state := *st
	page := max(state.Page, 1)
	pg, err := list(page, state.ETag)
	if err != nil {
		return issueFeed{}, err
	}
	if pg.NotModified {
		return issueFeed{}, nil
	}
	feed := issueFeed{}
	// Step back until the page begins at or before the last consumed event, so
	// nothing between the hint and the cursor is skipped. A walk that the
	// budget ends is not over: the position keeps the last event consumed and
	// moves to the page reached, and the poll says more, so that the next one
	// goes on from there at once.
	for page > 1 && (len(pg.Items) == 0 || pg.Items[0].ID > state.ID) {
		if budget == 0 {
			reached := page
			return issueFeed{more: true, done: func(s *issueLifecycleState) {
				s.ID, s.Page, s.ETag = state.ID, reached, ""
			}}, nil
		}
		page--
		if pg, err = list(page, ""); err != nil {
			return issueFeed{}, err
		}
	}
	// Page 1 begins the history, so if it starts after the last consumed event,
	// continuity is unproven.
	if page == 1 && state.ID > 0 && len(pg.Items) > 0 && pg.Items[0].ID > state.ID {
		feed.truncated = true
	}

	lastID, lastPage := state.ID, page
	for {
		lastPage = page
		for i := range pg.Items {
			ev, pageOf := &pg.Items[i], page
			if ev.ID <= lastID {
				continue
			}
			item := issueFeedItem{at: ev.CreatedAt, advance: func(s *issueLifecycleState) {
				s.ID, s.Page, s.ETag = ev.ID, pageOf, ""
			}}
			if ev.Issue == nil {
				ev.Issue = r.issue
			}
			if data, ok := issueEventData(ev, r.owner, r.repo); ok {
				data.IssueNumber, data.IssueID = r.args.IssueNumber, r.issueID
				item.occ = r.eventOccurrence(ev, data)
			}
			feed.items = append(feed.items, item)
			lastID = ev.ID
		}
		next := followingPage(page, pg, issueEventsPerPage)
		if next == 0 {
			break
		}
		if budget == 0 {
			feed.more = true
			break
		}
		page = next
		if pg, err = list(page, ""); err != nil {
			return issueFeed{}, err
		}
	}
	tag := ""
	if !feed.more {
		tag = idle(lastPage, pg)
	}
	feed.done = func(s *issueLifecycleState) { s.ID, s.Page, s.ETag = lastID, lastPage, tag }
	return feed, nil
}

// followingPage is the page that may come after one that was read: the one
// GitHub names or, after a full page, the next number. A page that has not
// changed can be answered from a cache with the links it had when it was last
// read, from before the page after it existed, so a full page is never taken
// to be the last on the word of its links.
func followingPage[T any](page int, pg issueRESTPage[T], perPage int) int {
	if pg.NextPage != 0 {
		return pg.NextPage
	}
	if len(pg.Items) >= perPage {
		return page + 1
	}
	return 0
}

// repositoryEventsFeed reads the events of a whole repository, which the API
// lists newest first, and attributes them to their issues.
func (r *issueRun) repositoryEventsFeed(st *issueLifecycleState, start bool) (issueFeed, error) {
	path := issueRESTPath(r.args.Owner, r.args.Repo, "issues", "events")
	list := func(page int, etag string) (issueRESTPage[issueEventWire], error) {
		pg, resp, err := listIssueRESTPage[issueEventWire](r.ctx, r.client, path, url.Values{
			"page": {strconv.Itoa(page)}, "per_page": {strconv.Itoa(issueEventsPerPage)},
		}, etag)
		if err != nil {
			return pg, issueAPIError("listing repository issue events", "repository", resp, err)
		}
		r.see(pg.ServerTime, pg.PollEvery)
		return pg, nil
	}

	if start {
		pg, err := list(1, "")
		if err != nil {
			return issueFeed{}, err
		}
		st.ID, st.ETag = 0, pg.ETag
		if len(pg.Items) > 0 {
			st.ID = pg.Items[0].ID
		}
		return issueFeed{}, nil
	}

	newer, first, truncated, err := scanNewestIssueItems(list, func(ev issueEventWire) int64 { return ev.ID }, st.ID, st.ETag, maxIssueEventPagesPerPoll)
	if err != nil || first.NotModified {
		return issueFeed{}, err
	}
	feed := issueFeed{truncated: truncated}
	lastID := st.ID
	for i := range newer {
		ev := &newer[i]
		item := issueFeedItem{at: ev.CreatedAt, advance: func(s *issueLifecycleState) { s.ID, s.ETag = ev.ID, "" }}
		if data, ok := issueEventData(ev, r.owner, r.repo); ok && ev.Issue != nil && !ev.Issue.isPullRequest() {
			data.IssueNumber, data.IssueID = ev.Issue.Number, ev.Issue.ID
			item.occ = r.eventOccurrence(ev, data)
		}
		feed.items = append(feed.items, item)
		lastID = ev.ID
	}
	// The tag of the newest page is only good once everything on it was read.
	tag := first.ETag
	feed.done = func(s *issueLifecycleState) { s.ID, s.ETag = lastID, tag }
	return feed, nil
}

func (r *issueRun) eventOccurrence(ev *issueEventWire, data IssueLifecycleChangedData) *events.Occurrence {
	occurrence := NewIssueLifecycleChangedOccurrence(ev.ID, data, ev.CreatedAt)
	return &occurrence
}

// scanNewestIssueItems reads a list that is ordered newest first, from its first page
// until it reaches an entry at or before after, and returns the entries that
// are newer, oldest first. Only the first page is read conditionally. When the
// pages budget runs out before the list reaches after, the older entries are
// skipped and truncated is set.
func scanNewestIssueItems[T any](list func(page int, etag string) (issueRESTPage[T], error), key func(T) int64, after int64, etag string, pages int) (newer []T, first issueRESTPage[T], truncated bool, err error) {
	page := 1
	for {
		tag := ""
		if page == 1 {
			tag = etag
		}
		var pg issueRESTPage[T]
		if pg, err = list(page, tag); err != nil {
			return nil, first, false, err
		}
		if page == 1 {
			first = pg
			if pg.NotModified {
				return nil, first, false, nil
			}
		}
		reached := false
		// The rest of the page is read after reaching after, as it has been
		// paid for and a list need not be in the order of its keys: an issue
		// transferred in keeps its creation date under a number that is new.
		for _, entry := range pg.Items {
			if key(entry) <= after {
				reached = true
				continue
			}
			newer = append(newer, entry)
		}
		if reached || pg.NextPage == 0 {
			break
		}
		if page >= pages {
			truncated = true
			break
		}
		page = pg.NextPage
	}
	slices.Reverse(newer)
	return newer, first, truncated, nil
}

// openedPosition is where a poll resumes in the repository's issues: the
// highest issue or pull request number seen. Numbers are allocated in order of
// creation, so everything above it is new.
type openedPosition struct {
	Number int    `json:"n"`
	ETag   string `json:"e,omitempty"`
}

// openedFeed reports issues created in a repository, which have no issue event,
// by reading the repository's issues newest first.
func (r *issueRun) openedFeed(st *issueLifecycleState) (issueFeed, error) {
	path := issueRESTPath(r.args.Owner, r.args.Repo, "issues")
	list := func(page int, etag string) (issueRESTPage[issueWire], error) {
		pg, resp, err := listIssueRESTPage[issueWire](r.ctx, r.client, path, url.Values{
			"state": {"all"}, "sort": {"created"}, "direction": {"desc"},
			"page": {strconv.Itoa(page)}, "per_page": {strconv.Itoa(issueEventsPerPage)},
		}, etag)
		if err != nil {
			return pg, issueAPIError("listing repository issues", "repository", resp, err)
		}
		r.see(pg.ServerTime, pg.PollEvery)
		return pg, nil
	}

	pos := st.Opened
	if pos == nil {
		pg, err := list(1, "")
		if err != nil {
			return issueFeed{}, err
		}
		st.Opened = &openedPosition{ETag: pg.ETag}
		// The list is ordered by creation, not by number, so the newest page
		// can lead with a number below others on it.
		for _, issue := range pg.Items {
			st.Opened.Number = max(st.Opened.Number, issue.Number)
		}
		return issueFeed{}, nil
	}

	newer, first, truncated, err := scanNewestIssueItems(list, func(i issueWire) int64 { return int64(i.Number) }, int64(pos.Number), pos.ETag, maxOpenedPagesPerPoll)
	if err != nil || first.NotModified {
		return issueFeed{}, err
	}
	feed := issueFeed{truncated: truncated}
	last := pos.Number
	// The list is ordered by creation, and an issue transferred in keeps its
	// creation date under a new number, so numbers are not in order. The
	// position is a number, so everything below it must be consumed first.
	slices.SortStableFunc(newer, func(a, b issueWire) int { return cmp.Compare(a.Number, b.Number) })
	for i := range newer {
		issue := &newer[i]
		item := issueFeedItem{at: r.orNow(issue.CreatedAt), advance: func(s *issueLifecycleState) {
			s.Opened = &openedPosition{Number: issue.Number}
		}}
		if !issue.isPullRequest() {
			data := IssueLifecycleChangedData{
				Owner: r.owner, Repo: r.repo, IssueNumber: issue.Number, IssueID: issue.ID, Action: IssueActionOpened,
			}
			occurrence := NewIssueLifecycleChangedOccurrenceWithID(IssueOpenedEventID(issue.ID), data, item.at)
			item.occ = &occurrence
		}
		feed.items = append(feed.items, item)
		last = max(last, issue.Number)
	}
	tag := first.ETag
	feed.done = func(s *issueLifecycleState) { s.Opened = &openedPosition{Number: last, ETag: tag} }
	return feed, nil
}

// commentPosition is where a poll resumes in a comment feed: the latest update
// consumed, and the comments updated at that very second that were consumed,
// as the API cannot be asked for strictly later ones. ETag is the entity tag of
// the first page of the query for that time.
//
// Comments of one second are consumed in order of ID, so the ones remembered
// are the latest and the ones forgotten, at most Floor, are older: a second
// with more comments than can be remembered is still told apart.
//
// New is the time after which a comment counts as created rather than edited.
// It only moves once everything up to At has been consumed: comments are
// listed by update, so a batch cut short can stop before a comment that was
// created earlier than updates it has already passed.
type commentPosition struct {
	At    time.Time `json:"t"`
	New   time.Time `json:"n,omitzero"`
	IDs   []int64   `json:"i,omitempty"`
	Floor int64     `json:"f,omitempty"`
	ETag  string    `json:"e,omitempty"`
}

type commentWire struct {
	ID        int64     `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	IssueURL  string    `json:"issue_url"`
}

func (p *commentPosition) seen(c *commentWire) bool {
	return c.UpdatedAt.Before(p.At) || (c.UpdatedAt.Equal(p.At) && (c.ID <= p.Floor || slices.Contains(p.IDs, c.ID)))
}

// keep remembers the latest n of the comments consumed in the current second,
// and raises Floor over the ones it lets go.
func (p *commentPosition) keep(n int) {
	if len(p.IDs) <= n {
		return
	}
	cut := len(p.IDs) - n
	p.Floor = max(p.Floor, slices.Max(p.IDs[:cut]))
	p.IDs = slices.Clone(p.IDs[cut:])
}

// commentsFeed reports comments created and edited, in one issue or across the
// repository, by reading the comments updated since the position. A comment
// created and edited between two polls is reported as created.
func (r *issueRun) commentsFeed(st *issueLifecycleState) (issueFeed, error) {
	pos := st.Comments
	if pos == nil {
		now := r.now()
		st.Comments = &commentPosition{At: now, New: now}
		return issueFeed{}, nil
	}

	issueScope := r.args.IssueNumber > 0
	path := issueRESTPath(r.args.Owner, r.args.Repo, "issues", "comments")
	query := url.Values{"since": {pos.At.UTC().Format(time.RFC3339)}, "per_page": {strconv.Itoa(issueEventsPerPage)}}
	if issueScope {
		path = issueRESTPath(r.args.Owner, r.args.Repo, "issues", strconv.Itoa(r.args.IssueNumber), "comments")
	} else {
		query.Set("sort", "updated")
		query.Set("direction", "asc")
	}

	var comments []commentWire
	feed := issueFeed{}
	exhausted := false
	var first issueRESTPage[commentWire]
	for page := 1; ; {
		query.Set("page", strconv.Itoa(page))
		tag := ""
		if page == 1 {
			tag = pos.ETag
		}
		pg, resp, err := listIssueRESTPage[commentWire](r.ctx, r.client, path, query, tag)
		if err != nil {
			return issueFeed{}, issueAPIError("listing issue comments", "issue", resp, err)
		}
		r.see(pg.ServerTime, pg.PollEvery)
		if page == 1 {
			first = pg
			if pg.NotModified {
				return issueFeed{}, nil
			}
		}
		comments = append(comments, pg.Items...)
		next := followingPage(page, pg, issueEventsPerPage)
		if next == 0 || (pg.NextPage == 0 && page >= maxCommentPagesPerPoll) {
			break
		}
		if page >= maxCommentPagesPerPoll {
			// Comments of one issue are not ordered by update, so what was
			// not read cannot be assumed to be older than what was.
			feed.more, feed.truncated = !issueScope, issueScope
			exhausted = true
			break
		}
		page = next
	}

	slices.SortFunc(comments, func(a, b commentWire) int {
		if c := a.UpdatedAt.Compare(b.UpdatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	at, ids, floor := pos.At, slices.Clone(pos.IDs), pos.Floor
	mark := pos.New
	if mark.IsZero() {
		mark = pos.At
	}
	// Across a repository each comment costs a read to tell its issue from a
	// pull request, so only as many are looked at as a batch can report; the
	// rest are left for the next poll.
	reported := 0
	for i := range comments {
		c := &comments[i]
		if pos.seen(c) {
			continue
		}
		consumed := slices.Contains(pos.IDs, c.ID) || (mark.Equal(pos.At) && c.ID <= pos.Floor)
		created := c.CreatedAt.After(mark) || (c.CreatedAt.Equal(mark) && !consumed)
		item := issueFeedItem{at: c.UpdatedAt, advance: func(s *issueLifecycleState) {
			s.Comments = advanceComments(s.Comments, c)
		}}
		number, id, report, err := r.commentIssue(c)
		if err != nil {
			return issueFeed{}, err
		}
		if report {
			data := IssueLifecycleChangedData{
				Owner: r.owner, Repo: r.repo, IssueNumber: number, IssueID: id,
				Action: IssueActionCommented, CommentID: c.ID,
			}
			eventID := IssueCommentEventID(c.ID)
			item.at = c.CreatedAt
			if !created {
				data.Action, eventID, item.at = IssueActionCommentEdited, IssueCommentEditedEventID(c.ID, c.UpdatedAt), c.UpdatedAt
			}
			occurrence := NewIssueLifecycleChangedOccurrenceWithID(eventID, data, item.at)
			item.occ = &occurrence
			reported++
		}
		feed.items = append(feed.items, item)
		if c.UpdatedAt.After(at) {
			at, ids, floor = c.UpdatedAt, nil, 0
		}
		if c.UpdatedAt.Equal(at) {
			ids = append(ids, c.ID)
		}
		if !issueScope && reported >= r.req.MaxEvents && i+1 < len(comments) {
			feed.more = true
			break
		}
	}
	// A repository's comments updated in one second can outnumber the pages a
	// poll reads. When all that were read are consumed, reading on from this
	// position would repeat them for ever, so the rest of the second is skipped.
	if exhausted && !issueScope && len(feed.items) == 0 {
		feed.more, feed.truncated = false, true
		at, ids, floor = at.Add(time.Second), nil, 0
	}
	// An entity tag stands for the first page only, so it is kept only while
	// that page has room: a full page that has not changed says nothing of the
	// page after it.
	tag := ""
	if len(feed.items) == 0 && !feed.more && len(first.Items) < issueEventsPerPage {
		tag = first.ETag
	}
	newMark, more := at, feed.more
	feed.done = func(s *issueLifecycleState) {
		if more {
			newMark = mark
		}
		next := &commentPosition{At: at, New: newMark, IDs: ids, Floor: floor, ETag: tag}
		next.keep(maxCommentIDsKept)
		s.Comments = next
	}
	return feed, nil
}

// advanceComments moves a comment position past one comment.
func advanceComments(pos *commentPosition, c *commentWire) *commentPosition {
	next := &commentPosition{At: pos.At, New: pos.New, IDs: slices.Clone(pos.IDs), Floor: pos.Floor}
	if c.UpdatedAt.After(next.At) {
		next.At, next.IDs, next.Floor = c.UpdatedAt, nil, 0
	}
	next.IDs = append(next.IDs, c.ID)
	next.keep(maxCommentIDsKept)
	return next
}

// commentIssue resolves the issue a comment belongs to. Within one issue that is
// known; across a repository the comment names it by URL, and comments on pull
// requests, or on issues the caller cannot read, are not reported.
func (r *issueRun) commentIssue(c *commentWire) (number int, id int64, report bool, err error) {
	if r.args.IssueNumber > 0 {
		return r.args.IssueNumber, r.issueID, true, nil
	}
	number, err = strconv.Atoi(c.IssueURL[strings.LastIndex(c.IssueURL, "/")+1:])
	if err != nil {
		return 0, 0, false, nil
	}
	kind, err := r.issueKind(number)
	if err != nil || kind.PullRequest || kind.ID == 0 {
		return 0, 0, false, err
	}
	return number, kind.ID, true, nil
}
