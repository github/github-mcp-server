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
	// Leave room in the 2 KiB cursor for two boundaries, their HTTP
	// validators and the registry envelope, even with 19-digit IDs.
	maxPullBoundaryIDs = 24
)

type pullPosition struct {
	At int64
	ID int64
}

func (pos pullPosition) compare(other pullPosition) int {
	if c := cmp.Compare(pos.At, other.At); c != 0 {
		return c
	}
	return cmp.Compare(pos.ID, other.ID)
}

// IDs order a batch deterministically, not chronologically. In particular a
// pending review or an older comment can surface later in the same second.
type pullBoundary struct {
	At      int64   `json:"t"`
	IDs     []int64 `json:"s,omitempty"`
	Through int64   `json:"i,omitempty"`
}

func (b pullBoundary) unseen(pos pullPosition) bool {
	if pos.At != b.At {
		return pos.At > b.At
	}
	return (b.Through == 0 || pos.ID > b.Through) && !slices.Contains(b.IDs, pos.ID)
}

func (p *pullPoll) advance(b *pullBoundary, pos pullPosition) {
	if pos.At != b.At {
		*b = pullBoundary{At: pos.At}
	}
	i, found := slices.BinarySearch(b.IDs, pos.ID)
	if found {
		return
	}
	b.IDs = slices.Insert(b.IDs, i, pos.ID)
	if len(b.IDs) > maxPullBoundaryIDs {
		// Collapse only the oldest part of the ID range. Don't replay
		// discarded IDs or lose the rest of an ascending partial batch.
		b.Through, b.IDs = b.IDs[0], b.IDs[1:]
		p.result.Truncated = true
	}
}

type pullFeedPosition struct {
	restValidator
	pullBoundary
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
func (p *pullPoll) recent(path, sortBy string, pos *pullFeedPosition) ([]pullFeedItem, error) {
	var items []pullFeedItem
	cutoff := pos.At
	for page := 1; ; page++ {
		var validator *restValidator
		if page == 1 {
			validator = &pos.restValidator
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
			if p.req.State == nil && len(items) == 0 {
				cutoff = item.position.At
			}
			if item.position.At < cutoff {
				reached = true
			} else if pos.unseen(item.position) {
				items = append(items, item)
			}
		}
		if reached {
			break
		}
		// A boundary can span pages. An unchanged first page says
		// nothing about late updates tied on the next page.
		if len(batch) == 100 || resp.NextPage != 0 {
			pos.restValidator = restValidator{}
		}
		if resp.NextPage == 0 {
			break
		}
		if page == maxPullFeedPages {
			p.result.Truncated = true
			break
		}
	}
	slices.SortFunc(items, func(a, b pullFeedItem) int { return a.position.compare(b.position) })
	items = slices.CompactFunc(items, func(a, b pullFeedItem) bool { return a.position == b.position })
	if p.req.State == nil {
		for _, item := range items {
			p.advance(&pos.pullBoundary, item.position)
		}
		return nil, nil
	}
	return items, nil
}

type pullLifecyclePosition struct {
	Opened pullFeedPosition `json:"o"`
	Issues pullFeedPosition `json:"i"`
}

func pollPullLifecycle(p *pullPoll) error {
	var state pullLifecyclePosition
	if p.req.State != nil {
		if err := json.Unmarshal(p.req.State, &state); err != nil || state.Opened.Through < 0 || state.Issues.Through < 0 {
			return events.InvalidParams("invalid pull request lifecycle cursor")
		}
	}
	opened, err := p.recent("pulls?state=all&", "created", &state.Opened)
	if err != nil {
		return err
	}
	openingsTruncated := p.result.Truncated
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
			p.advance(&state.Opened.pullBoundary, pr.position)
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
				// The PR can open and change between the two feed reads.
				// Leave its transition pending so the next pull list can
				// deliver the opening first and infer its original draft flag.
				creation := pullPosition{At: pr.GetCreatedAt().Unix(), ID: pr.GetID()}
				outsideWindow := openingsTruncated && len(opened) > 0 && creation.At <= opened[0].position.At
				if !outsideWindow && state.Opened.unseen(creation) {
					state.Opened.restValidator = restValidator{}
					p.result.HasMore = true
					break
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
		p.advance(&state.Issues.pullBoundary, item.position)
		changes = changes[1:]
	}
	if len(opened) > 0 {
		state.Opened.restValidator = restValidator{}
	}
	if len(changes) > 0 {
		state.Issues.restValidator = restValidator{}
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

type pullCommentPosition struct {
	pullFeedPosition
	Start   *pullBoundary `json:"c,omitempty"`
	Created []int64       `json:"d,omitempty"`
}

func pollPullComments(p *pullPoll) error {
	var state pullCommentPosition
	if p.req.State != nil {
		if err := json.Unmarshal(p.req.State, &state); err != nil || state.Through < 0 {
			return events.InvalidParams("invalid pull request review comment cursor")
		}
	}
	comments, err := p.recent(fmt.Sprintf("pulls/%d/comments?", p.number), "updated", &state.pullFeedPosition)
	if err != nil {
		return err
	}
	if len(comments) > 0 {
		pr, err := p.pull(p.number, nil)
		if err != nil {
			return err
		}
		// Classify creations against the same cutoff across every partial
		// batch, independently of the moving update checkpoint.
		if state.Start == nil {
			start := state.pullBoundary
			start.IDs = slices.Clone(start.IDs)
			state.Start = &start
		}
		for _, comment := range comments {
			action := "updated"
			if state.Start.unseen(pullPosition{At: comment.CreatedAt.Unix(), ID: comment.ID}) && !slices.Contains(state.Created, comment.ID) {
				action = "created"
			}
			data := PullRequestReviewCommentChangedData{
				PullRequestID: pr.GetID(), CommentID: comment.ID, ReviewID: comment.ReviewID, InReplyToID: comment.InReplyToID, Action: action,
			}
			id := fmt.Sprintf("pull-comment:%d:%d", comment.ID, comment.UpdatedAt.Unix())
			if !p.emit(id, comment.UpdatedAt, data) {
				state.restValidator = restValidator{}
				break
			}
			if action == "created" {
				state.Created = append(state.Created, comment.ID)
			}
			p.advance(&state.pullBoundary, comment.position)
		}
	}
	// Allow 64 full-width IDs plus both timestamps and the cursor envelope.
	// If the drain outgrows that budget, resume from the update cutoff
	// rather than reporting previous creations again.
	if !p.result.HasMore {
		state.Start, state.Created = nil, nil
	} else if len(state.IDs)+len(state.Start.IDs)+len(state.Created) > 64 {
		p.result.Truncated = true
		state.Start, state.Created = nil, nil
	}
	p.result.State = encodeEventState(state)
	return nil
}
