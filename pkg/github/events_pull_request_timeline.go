package github

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
)

type pullTimelinePosition struct {
	pullPosition
	Page int `json:"p"`
}

type pullTimelineItem struct {
	ID                int64                     `json:"id"`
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
	at := item.CreatedAt
	if item.Event == "reviewed" {
		at = item.SubmittedAt
	}
	return pullPosition{At: at.Unix(), ID: item.ID}
}

func pollPullReviews(p *pullPoll) error {
	return p.timeline(true)
}

func pollPullTimeline(p *pullPoll) error {
	return p.timeline(false)
}

// The timeline is chronological. Jump to its tail on subscription and resume
// on the last consumed page. Review IDs are assigned before submission, so a
// high-water mark on review ID alone would miss late submissions.
func (p *pullPoll) timeline(reviews bool) error {
	state := pullTimelinePosition{Page: 1}
	if p.req.State != nil {
		if err := json.Unmarshal(p.req.State, &state); err != nil || state.Page < 1 || state.ID < 0 {
			return events.InvalidParams("invalid pull request timeline cursor")
		}
	}
	var items []pullTimelineItem
	page := state.Page
	for i := range maxPullFeedPages {
		var batch []pullTimelineItem
		path := fmt.Sprintf("issues/%d/timeline?per_page=100&page=%d", p.number, page)
		resp, err := p.get(path, &state.pullValidator, &batch)
		if err != nil {
			return err
		}
		if resp.StatusCode == http.StatusNotModified {
			p.result.State = p.req.State
			return nil
		}
		if p.req.State == nil && resp.LastPage > page {
			page = resp.LastPage
			state.pullValidator = pullValidator{}
			continue
		}
		if len(batch) == 0 && page > 1 && len(items) == 0 {
			// A force push can shrink the timeline.
			page--
			p.result.Truncated = true
			state.pullValidator = pullValidator{}
			continue
		}
		for _, item := range batch {
			// Don't let an unrelated (and often much larger) issue event
			// ID hide a review submitted in the same second.
			if reviews {
				if item.Event != "reviewed" && item.Event != "review_dismissed" {
					continue
				}
			} else if !slices.Contains(pullTimelineActions, item.Event) {
				continue
			}
			if item.position().compare(state.pullPosition) > 0 {
				item.page = page
				items = append(items, item)
			}
		}
		// A full page can stay byte-for-byte unchanged as a new page
		// appears, so don't rely on its validator for the next poll.
		if len(batch) == 100 || resp.NextPage != 0 {
			state.pullValidator = pullValidator{}
		}
		if resp.NextPage == 0 {
			break
		}
		if i == maxPullFeedPages-1 {
			p.result.HasMore = true
			break
		}
		page = resp.NextPage
	}
	// The timeline also serves issues. Check the PR and obtain its actual
	// ID before accepting a subscription or emitting anything. An unchanged
	// timeline (304 above) needs no second read.
	pr, err := p.pull(p.number, nil)
	if err != nil {
		return err
	}
	state.Page = page
	slices.SortStableFunc(items, func(a, b pullTimelineItem) int { return a.position().compare(b.position()) })
	// Once dismissed, a reviewed record shows only "dismissed". The
	// corresponding dismissal retains the original submitted state.
	beforeDismissal := make(map[int64]string)
	for _, item := range items {
		if item.Event == "review_dismissed" {
			beforeDismissal[item.DismissedReview.GetReviewID()] = item.DismissedReview.GetState()
		}
	}
	for _, item := range items {
		if p.req.State != nil && !p.emitTimelineItem(pr.GetID(), item, reviews, beforeDismissal) {
			state.Page = item.page
			state.pullValidator = pullValidator{}
			break
		}
		state.At, state.ID = item.position().At, item.ID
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
