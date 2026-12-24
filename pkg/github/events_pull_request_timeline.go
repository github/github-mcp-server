package github

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
)

type pullTimelinePosition struct {
	pullFeedPosition
	Page         int    `json:"p"`
	Anchor       string `json:"a,omitempty"`
	PendingPages []int  `json:"r,omitempty"`
}

type pullTimelineItem struct {
	ID                int64                     `json:"id"`
	SHA               string                    `json:"sha"`
	Event             string                    `json:"event"`
	State             string                    `json:"state"`
	CreatedAt         time.Time                 `json:"created_at"`
	SubmittedAt       time.Time                 `json:"submitted_at"`
	DismissedReview   *gogithub.DismissedReview `json:"dismissed_review"`
	RequestedReviewer *gogithub.User            `json:"requested_reviewer"`
	RequestedTeam     *gogithub.Team            `json:"requested_team"`
	page              int
}

func (item pullTimelineItem) position() pullPosition {
	if item.Event == "reviewed" {
		// Submissions have their own ID namespace. Sort them before
		// dismissals when both happen in the same second.
		return pullPosition{At: item.SubmittedAt.Unix(), ID: math.MinInt64 + item.ID}
	}
	return pullPosition{At: item.CreatedAt.Unix(), ID: item.ID}
}

func (item pullTimelineItem) anchor() string {
	if item.ID > 0 {
		return fmt.Sprintf("%s:%d", item.Event, item.ID)
	}
	return item.SHA
}

type pullTimelinePage struct {
	number, next, last int
	validator          restValidator
	anchor             string
	oldest, newest     int64
	anchored, pending  bool
	items              []pullTimelineItem
}

func (page *pullTimelinePage) mayHaveEarlierTies(at int64) bool {
	return page.number > 1 && (page.oldest == 0 || page.oldest >= at)
}

func pollPullReviews(p *pullPoll) error {
	return p.timeline(true)
}

func pollPullTimeline(p *pullPoll) error {
	return p.timeline(false)
}

func (p *pullPoll) timelinePage(number int, state pullTimelinePosition, reviews bool) (*pullTimelinePage, error) {
	page := &pullTimelinePage{number: number}
	if number == state.Page {
		page.validator = state.restValidator
	}
	var batch []pullTimelineItem
	path := fmt.Sprintf("issues/%d/timeline?per_page=100&page=%d", p.number, number)
	resp, err := p.get(path, &page.validator, &batch)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotModified {
		return nil, nil
	}
	page.next, page.last = resp.NextPage, resp.LastPage
	if page.next != 0 && page.next <= number {
		return nil, fmt.Errorf("invalid pull request timeline next page %d after %d", page.next, number)
	}
	if len(batch) == 100 || page.next != 0 || (len(batch) == 0 && number > 1) {
		// Full and out-of-range pages can stay unchanged as the tail moves.
		page.validator = restValidator{}
	}
	for _, item := range batch {
		// Also anchor quiet pages containing only unrelated activity.
		if anchor := item.anchor(); anchor != "" {
			page.anchor = anchor
			if anchor == state.Anchor {
				page.anchored = true
			}
		}
		pos := item.position()
		if pos.At > 0 {
			if page.oldest == 0 || pos.At < page.oldest {
				page.oldest = pos.At
			}
			page.newest = max(page.newest, pos.At)
		}
		if reviews {
			if item.Event == "reviewed" && item.SubmittedAt.IsZero() {
				page.pending = true
				continue
			}
			if item.Event != "review_dismissed" && item.Event != "reviewed" {
				continue
			}
		} else if !slices.Contains(pullTimelineActions, item.Event) {
			continue
		}
		item.page = number
		page.items = append(page.items, item)
	}
	return page, nil
}

// A force push can renumber even nonempty timeline pages. Cache pages only
// for this poll so walking back to the boundary doesn't cost a second read
// when we then walk forward in chronological order.
func (p *pullPoll) timeline(reviews bool) error {
	state := pullTimelinePosition{Page: 1}
	if p.req.State != nil {
		if err := json.Unmarshal(p.req.State, &state); err != nil || state.Page < 1 {
			return events.InvalidParams("invalid pull request timeline cursor")
		}
	}
	pages := make(map[int]*pullTimelinePage)
	atLimit := func(number int) bool {
		return len(pages) == maxPullFeedPages && pages[number] == nil
	}
	read := func(number int) (*pullTimelinePage, error) {
		if page := pages[number]; page != nil {
			return page, nil
		}
		if len(pages) == maxPullFeedPages {
			return nil, events.ResourceExhausted("cannot establish the pull request timeline boundary", "timelinePages", maxPullFeedPages)
		}
		page, err := p.timelinePage(number, state, reviews)
		if err != nil {
			return nil, err
		}
		pages[number] = page
		return page, nil
	}
	page, err := read(state.Page)
	if err != nil {
		return err
	}
	if page == nil {
		p.result.State = p.req.State
		return nil
	}
	if p.req.State == nil {
		// Never hand out a cursor from partway through existing history.
		for page.next != 0 || page.last > page.number {
			page, err = read(max(page.next, page.last))
			if err != nil {
				return err
			}
		}
		// Establish the full timestamp boundary before spending the
		// remaining budget on pending reviews.
		previous := page
		state.At = page.newest
		for previous.mayHaveEarlierTies(state.At) {
			previous, err = read(previous.number - 1)
			if err != nil {
				return err
			}
			state.At = max(state.At, previous.newest)
		}
		// A pending review can be submitted in place on an older page.
		// Page one was already read to find the tail.
		for n := previous.number - 1; reviews && n > 1; n-- {
			if atLimit(n) {
				p.result.Truncated = true
				break
			}
			if _, err := read(n); err != nil {
				return err
			}
		}
	} else {
		for page.mayHaveEarlierTies(state.At) && !page.anchored {
			if atLimit(page.number - 1) {
				p.result.Truncated = true
				break
			}
			page, err = read(page.number - 1)
			if err != nil {
				return err
			}
		}
		for page.next != 0 {
			if atLimit(page.next) {
				p.result.HasMore = true
				break
			}
			page, err = read(page.next)
			if err != nil {
				return err
			}
		}
		missingPending := false
		for _, number := range state.PendingPages {
			if !reviews || number < 1 || number >= state.Page {
				return events.InvalidParams("invalid pending review page")
			}
			if atLimit(number) {
				p.result.Truncated = true
				continue
			}
			tracked, err := read(number)
			if err != nil {
				return err
			}
			missingPending = missingPending || !tracked.pending
		}
		// A force push can shift a pending review onto an unread page.
		// Count up to the original hint even if the tail moved earlier.
		if missingPending && (page.next != 0 || len(pages) < max(state.Page, page.number)) {
			p.result.Truncated = true
		}
	}
	var items []pullTimelineItem
	for _, number := range slices.Sorted(maps.Keys(pages)) {
		for _, item := range pages[number].items {
			if state.unseen(item.position()) {
				items = append(items, item)
			}
		}
	}
	// The timeline also serves issues. Check the PR and obtain its actual
	// ID before accepting a subscription or emitting anything. An unchanged
	// timeline (304 above) needs no second read.
	pr, err := p.pull(p.number, nil)
	if err != nil {
		return err
	}
	state.Page, state.Anchor, state.restValidator = page.number, "", page.validator
	slices.SortFunc(items, func(a, b pullTimelineItem) int { return a.position().compare(b.position()) })
	items = slices.CompactFunc(items, func(a, b pullTimelineItem) bool { return a.position() == b.position() })
	// Once dismissed, a reviewed record shows only "dismissed". The
	// corresponding dismissal retains the original submitted state.
	beforeDismissal := make(map[int64]string)
	for _, item := range items {
		if item.Event == "review_dismissed" {
			beforeDismissal[item.DismissedReview.GetReviewID()] = item.DismissedReview.GetState()
		}
	}
	for i, item := range items {
		if p.req.State != nil && !p.emitTimelineItem(pr.GetID(), item, reviews, beforeDismissal) {
			// A tie sorted by ID can straddle pages in either order.
			state.Page = item.page
			for _, pending := range items[i+1:] {
				state.Page = min(state.Page, pending.page)
			}
			state.restValidator = restValidator{}
			break
		}
		p.advance(&state.pullBoundary, item.position())
	}
	// A tail validator cannot vouch for ties on earlier pages. Resume at
	// the page containing a strictly older timestamp, even on quiet polls.
	resume := pages[state.Page]
	for resume.mayHaveEarlierTies(state.At) && pages[resume.number-1] != nil {
		resume = pages[resume.number-1]
	}
	if resume.number != page.number || resume.mayHaveEarlierTies(state.At) {
		state.restValidator = restValidator{}
		if resume.mayHaveEarlierTies(state.At) || (page.next != 0 && page.number-resume.number == maxPullFeedPages-1) {
			// Keep the tail hint when the tie won't fit in one poll.
			p.result.Truncated = true
			if p.result.HasMore {
				state.Anchor = pages[state.Page].anchor
			}
		} else {
			state.Page = resume.number
		}
	}
	// Keep hints we couldn't recheck this time. The normal scan already
	// covers the resume page onward, so reserve one read for it.
	state.PendingPages = slices.DeleteFunc(state.PendingPages, func(n int) bool {
		return n >= state.Page || pages[n] != nil
	})
	for number, seen := range pages {
		if seen.pending && number < state.Page {
			state.PendingPages = append(state.PendingPages, number)
		}
	}
	if len(state.PendingPages) > 0 {
		state.restValidator = restValidator{}
		slices.Sort(state.PendingPages)
		if len(state.PendingPages) >= maxPullFeedPages {
			state.PendingPages = state.PendingPages[:maxPullFeedPages-1]
			p.result.Truncated = true
		}
	}
	p.result.State = encodeEventState(state)
	return nil
}

func (p *pullPoll) emitTimelineItem(prID int64, item pullTimelineItem, reviews bool, beforeDismissal map[int64]string) bool {
	id := fmt.Sprintf("pull-event:%d", item.ID)
	if !reviews {
		return p.emit(id, item.CreatedAt, PullRequestTimelineChangedData{
			PullRequestID: prID, Action: item.Event,
			ReviewerID: item.RequestedReviewer.GetID(), TeamID: item.RequestedTeam.GetID(),
		})
	}
	switch item.Event {
	case "reviewed":
		state := strings.ToLower(item.State)
		if state == "dismissed" {
			state = strings.ToLower(beforeDismissal[item.ID])
			if state == "" {
				p.result.Truncated = true
				return true
			}
		}
		if !slices.Contains(pullReviewStates, state) || state == "dismissed" || item.SubmittedAt.IsZero() {
			return true
		}
		return p.emit(fmt.Sprintf("pull-review:%d", item.ID), item.SubmittedAt, PullRequestReviewChangedData{
			PullRequestID: prID, ReviewID: item.ID, Action: "submitted", State: state,
		})
	case "review_dismissed":
		if item.DismissedReview.GetReviewID() <= 0 {
			p.result.Truncated = true
			return true
		}
		return p.emit(id, item.CreatedAt, PullRequestReviewChangedData{
			PullRequestID: prID, ReviewID: item.DismissedReview.GetReviewID(), Action: "dismissed", State: "dismissed",
		})
	}
	return true
}
