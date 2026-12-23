package github

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
)

const (
	maxPullFeedPages = 5
	maxPullLookups   = 5
)

// Newest-first feeds are checkpointed independently. In particular, neither
// issue event IDs nor issue IDs are pull request IDs.
type pullPosition struct {
	pullValidator
	At int64 `json:"t"`
	ID int64 `json:"i"`
}

func (pos pullPosition) compare(other pullPosition) int {
	if c := cmp.Compare(pos.At, other.At); c != 0 {
		return c
	}
	return cmp.Compare(pos.ID, other.ID)
}

type pullFeedItem struct {
	ID        int64     `json:"id"`
	Number    int       `json:"number"`
	Draft     *bool     `json:"draft"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Event     string    `json:"event"`
	Issue     struct {
		Number int `json:"number"`
		Pull   *struct {
			MergedAt *time.Time `json:"merged_at"`
		} `json:"pull_request"`
	} `json:"issue"`
	ReviewID    int64 `json:"pull_request_review_id"`
	InReplyToID int64 `json:"in_reply_to_id"`
	position    pullPosition
}

// Read back to the cursor, then deliver oldest first. If new activity has
// pushed the cursor beyond the bounded window, explicitly signal the gap.
func (p *pullPoll) recent(path, sortBy string, pos *pullPosition) ([]pullFeedItem, error) {
	var items []pullFeedItem
	for page := 1; ; page++ {
		var validator *pullValidator
		if page == 1 {
			validator = &pos.pullValidator
		}
		var batch []pullFeedItem
		resp, err := p.get(fmt.Sprintf("%ssort=%s&direction=desc&per_page=100&page=%d", path, sortBy, page), validator, &batch)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusNotModified {
			return nil, nil
		}
		reached := false
		for _, item := range batch {
			at := item.CreatedAt
			if sortBy == "updated" {
				at = item.UpdatedAt
			}
			item.position = pullPosition{At: at.Unix(), ID: item.ID}
			if item.position.compare(*pos) > 0 {
				items = append(items, item)
			} else {
				reached = true
			}
		}
		if p.req.State == nil || reached || resp.NextPage == 0 {
			break
		}
		if page == maxPullFeedPages {
			p.result.Truncated = true
			break
		}
	}
	slices.SortFunc(items, func(a, b pullFeedItem) int { return a.position.compare(b.position) })
	items = slices.CompactFunc(items, func(a, b pullFeedItem) bool { return a.position == b.position })
	if p.req.State == nil && len(items) != 0 {
		pos.advance(items[len(items)-1])
		return nil, nil
	}
	return items, nil
}

func (pos *pullPosition) advance(item pullFeedItem) {
	pos.At, pos.ID = item.position.At, item.ID
}

type pullLifecyclePosition struct {
	Opened pullPosition `json:"o"`
	Issues pullPosition `json:"i"`
}

func pollPullLifecycle(p *pullPoll) error {
	var state pullLifecyclePosition
	if p.req.State != nil {
		if err := json.Unmarshal(p.req.State, &state); err != nil || state.Opened.ID < 0 || state.Issues.ID < 0 {
			return events.InvalidParams("invalid pull request lifecycle cursor")
		}
	}
	opened, err := p.recent("pulls?state=all&", "created", &state.Opened)
	if err != nil {
		return err
	}
	changes, err := p.recent("issues/events?", "created", &state.Issues)
	if err != nil {
		return err
	}
	// The pull list includes PRs that have already closed. Reuse their IDs
	// when processing subsequent transitions in the same batch.
	pullIDs := make(map[int]int64)
	for _, pr := range opened {
		pullIDs[pr.Number] = pr.ID
	}
	// The list reports the current draft flag. If a new PR also changed
	// draft state, its first transition tells us how it opened.
	openedAsDraft := make(map[int]bool)
	for _, item := range changes {
		number := item.Issue.Number
		if _, seen := openedAsDraft[number]; !seen && item.Issue.Pull != nil {
			switch item.Event {
			case "ready_for_review":
				openedAsDraft[number] = true
			case "convert_to_draft", "converted_to_draft":
				openedAsDraft[number] = false
			}
		}
	}
	lookups := 0
	for len(opened) != 0 || len(changes) != 0 {
		if len(opened) != 0 && (len(changes) == 0 || !changes[0].CreatedAt.Before(opened[0].CreatedAt)) {
			pr := opened[0]
			data := PullRequestLifecycleChangedData{PullRequestID: pr.ID, PullNumber: pr.Number, Action: "opened", Draft: pr.Draft}
			if draft, ok := openedAsDraft[pr.Number]; ok {
				data.Draft = &draft
			}
			if !p.emit(fmt.Sprintf("pull:%d:opened", pr.ID), pr.CreatedAt, data) {
				break
			}
			state.Opened.advance(pr)
			opened = opened[1:]
			continue
		}
		item := changes[0]
		if data, ok := item.lifecycleChange(); ok && !item.CreatedAt.Before(p.floor) {
			number := data.PullNumber
			if pullIDs[number] == 0 {
				if lookups == maxPullLookups || len(p.result.Events) == p.req.MaxEvents {
					p.result.HasMore = true
					break
				}
				pr, err := p.pull(number, nil)
				if err != nil {
					return err
				}
				pullIDs[number] = pr.GetID()
				lookups++
			}
			data.PullRequestID = pullIDs[number]
			if !p.emit(fmt.Sprintf("pull-event:%d", item.ID), item.CreatedAt, data) {
				break
			}
		} else if ok {
			p.result.Truncated = true
		}
		state.Issues.advance(item)
		changes = changes[1:]
	}
	if len(opened) > 0 {
		state.Opened.pullValidator = pullValidator{}
	}
	if len(changes) > 0 {
		state.Issues.pullValidator = pullValidator{}
	}
	p.result.State = encodeEventState(state)
	return nil
}

func (item pullFeedItem) lifecycleChange() (PullRequestLifecycleChangedData, bool) {
	data := PullRequestLifecycleChangedData{PullNumber: item.Issue.Number, Action: item.Event}
	if item.Issue.Pull == nil {
		return data, false
	}
	switch item.Event {
	case "convert_to_draft", "converted_to_draft":
		data.Action, data.Draft = "converted_to_draft", new(true)
	case "ready_for_review", "merged":
		data.Draft = new(false)
	case "closed":
		// A merge generates both a merged and a closed event. An earlier
		// unmerged close, before a reopen and merge, still counts.
		if merged := item.Issue.Pull.MergedAt; merged != nil && !item.CreatedAt.Before(*merged) {
			return data, false
		}
	default:
		return data, false
	}
	return data, true
}

func pollPullComments(p *pullPoll) error {
	var state pullPosition
	if p.req.State != nil {
		if err := json.Unmarshal(p.req.State, &state); err != nil || state.ID < 0 {
			return events.InvalidParams("invalid pull request review comment cursor")
		}
	}
	comments, err := p.recent(fmt.Sprintf("pulls/%d/comments?", p.number), "updated", &state)
	if err != nil {
		return err
	}
	if len(comments) > 0 {
		pr, err := p.pull(p.number, nil)
		if err != nil {
			return err
		}
		start := state
		for _, comment := range comments {
			action := "updated"
			if (pullPosition{At: comment.CreatedAt.Unix(), ID: comment.ID}).compare(start) > 0 {
				action = "created"
			}
			data := PullRequestReviewCommentChangedData{
				PullRequestID: pr.GetID(), CommentID: comment.ID, ReviewID: comment.ReviewID, InReplyToID: comment.InReplyToID, Action: action,
			}
			id := fmt.Sprintf("pull-comment:%d:%d", comment.ID, comment.UpdatedAt.Unix())
			if !p.emit(id, comment.UpdatedAt, data) {
				state.pullValidator = pullValidator{}
				break
			}
			state.advance(comment)
		}
	}
	p.result.State = encodeEventState(state)
	return nil
}
