package github

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
)

func init() {
	registerEventArea(eventArea{
		definitions: []eventDefinition{
			{contract: PullRequestLifecycleChangedContract, reader: "pull_request_read", lister: "list_pull_requests", withheldInLockdown: true},
			{contract: PullRequestReviewChangedContract, reader: "pull_request_read", withheldInLockdown: true},
			{contract: PullRequestTimelineChangedContract, reader: "pull_request_read", withheldInLockdown: true},
			{contract: PullRequestStateChangedContract, reader: "pull_request_read", withheldInLockdown: true},
			{contract: PullRequestReviewCommentChangedContract, reader: "pull_request_read", withheldInLockdown: true},
		},
		rest: func(client eventsClientFunc) EventBackends {
			return EventBackends{
				EventPullRequestLifecycleChange:     {Poller: newRESTPullPoller(client, pollPullLifecycle)},
				EventPullRequestReviewChange:        {Poller: newRESTPullPoller(client, pollPullReviews)},
				EventPullRequestTimelineChange:      {Poller: newRESTPullPoller(client, pollPullTimeline)},
				EventPullRequestStateChange:         {Poller: newRESTPullPoller(client, pollPullState)},
				EventPullRequestReviewCommentChange: {Poller: newRESTPullPoller(client, pollPullComments)},
			}
		},
	})
}

// A pullPoll exists for one request. Only positions and HTTP validators, never
// cached API data or credentials, are carried between polls.
type pullPoll struct {
	ctx    context.Context
	client *gogithub.Client
	repo   string
	number int
	req    events.PollRequest
	result events.PollResult
	floor  time.Time
}

func newRESTPullPoller(client eventsClientFunc, read func(*pullPoll) error) events.Poller {
	return events.TypedPoller[PullRequestEventArgs](func(ctx context.Context, a PullRequestEventArgs, req events.PollRequest) (events.PollResult, error) {
		c, err := client.resolve(ctx)
		if err != nil {
			return events.PollResult{}, err
		}
		p := &pullPoll{ctx: ctx, client: c, repo: "repos/" + a.Owner + "/" + a.Repo + "/", number: a.PullNumber, req: req}
		if req.MaxAge > 0 {
			p.floor = time.Now().Add(-req.MaxAge)
		}
		if err := read(p); err != nil {
			return events.PollResult{}, err
		}
		return p.result, nil
	})
}

type pullValidator struct {
	ETag     string `json:"e,omitempty"`
	Modified string `json:"m,omitempty"`
}

func (p *pullPoll) get(path string, validator *pullValidator, dst any) (*gogithub.Response, error) {
	req, err := p.client.NewRequest(p.ctx, http.MethodGet, p.repo+path, nil)
	if err != nil {
		return nil, err
	}
	if validator != nil {
		if validator.ETag != "" {
			req.Header.Set("If-None-Match", validator.ETag)
		} else if validator.Modified != "" {
			req.Header.Set("If-Modified-Since", validator.Modified)
		}
	}
	resp, err := p.client.Do(req, dst)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
		if seconds, parseErr := strconv.ParseInt(resp.Header.Get("X-Poll-Interval"), 10, 32); parseErr == nil && seconds > 0 {
			p.result.NextPoll = max(p.result.NextPoll, time.Duration(seconds)*time.Second)
		}
		if resp.StatusCode == http.StatusNotModified && validator != nil && *validator != (pullValidator{}) {
			return resp, nil
		}
	}
	if err != nil {
		return nil, eventsAPIError("reading pull request events", "pull request", resp, err)
	}
	if validator != nil {
		// Bound the space reserved for validators in a 2 KiB cursor.
		*validator = pullValidator{}
		if tag := resp.Header.Get("ETag"); tag != "" && len(tag) <= 128 {
			validator.ETag = tag
		} else if modified := resp.Header.Get("Last-Modified"); len(modified) <= 64 {
			validator.Modified = modified
		}
	}
	return resp, nil
}

func (p *pullPoll) pull(number int, validator *pullValidator) (*gogithub.PullRequest, error) {
	var pr gogithub.PullRequest
	resp, err := p.get("pulls/"+strconv.Itoa(number), validator, &pr)
	if err != nil || resp.StatusCode == http.StatusNotModified {
		return nil, err
	}
	if pr.GetID() <= 0 || pr.GetNumber() != number {
		return nil, fmt.Errorf("invalid pull request response for number %d", number)
	}
	return &pr, nil
}

func (p *pullPoll) emit(id string, at time.Time, data any) bool {
	if at.Before(p.floor) {
		p.result.Truncated = true
		return true
	}
	if len(p.result.Events) == p.req.MaxEvents {
		p.result.HasMore = true
		return false
	}
	p.result.Events = append(p.result.Events, events.Occurrence{EventID: id, Timestamp: at.UTC(), Data: data})
	return true
}

// These fields have no complete REST event history. Compare a single snapshot
// for all of them; a title, body or base ref never needs to leave the poller.
type pullSnapshot struct {
	pullValidator
	Edit           string `json:"d"`
	Head           string `json:"h"`
	AutoMerge      bool   `json:"a"`
	Mergeable      *bool  `json:"b,omitempty"`
	MergeableState string `json:"s,omitempty"`
	MergeRevision  int64  `json:"r,omitempty"`
}

func pollPullState(p *pullPoll) error {
	var prev pullSnapshot
	if p.req.State != nil {
		if err := json.Unmarshal(p.req.State, &prev); err != nil || prev.Edit == "" {
			return events.InvalidParams("invalid pull request state cursor")
		}
	}
	pr, err := p.pull(p.number, &prev.pullValidator)
	if err != nil {
		return err
	}
	if pr == nil {
		p.result.State = p.req.State
		return nil
	}
	edit := sha256.Sum256(encodeEventState([]string{pr.GetTitle(), pr.GetBody(), pr.GetBase().GetRef()}))
	next := pullSnapshot{
		pullValidator:  prev.pullValidator,
		Edit:           fmt.Sprintf("%x", edit[:16]),
		Head:           pr.GetHead().GetSHA(),
		AutoMerge:      pr.AutoMerge != nil,
		Mergeable:      pr.Mergeable,
		MergeableState: pr.GetMergeableState(),
	}
	if p.req.State == nil {
		p.result.State = encodeEventState(next)
		return nil
	}

	emit := func(data PullRequestStateChangedData) bool {
		data.PullRequestID = pr.GetID()
		at := pr.GetUpdatedAt().Time
		revision := int64(0)
		if data.Action == "mergeability_changed" {
			revision = prev.MergeRevision
			// Checks can change mergeability without touching updated_at.
			// Date it at observation, but keep the clock out of its replay ID.
			at = time.Now().UTC()
		}
		key := sha256.Sum256(encodeEventState([]any{data, next.Edit, next.Head, pr.GetUpdatedAt().Time, revision}))
		return p.emit(fmt.Sprintf("pull:%d:%s:%x", pr.GetID(), data.Action, key[:12]), at, data)
	}
	// Advance only the fields that fit this batch. A partial batch must
	// re-read the representation even if the resource itself hasn't changed.
	if next.Edit != prev.Edit && emit(PullRequestStateChangedData{Action: "edited"}) {
		prev.Edit = next.Edit
	}
	if next.Head != prev.Head && emit(PullRequestStateChangedData{Action: "synchronize", HeadSHA: next.Head}) {
		prev.Head = next.Head
	}
	if next.AutoMerge != prev.AutoMerge {
		action := "auto_merge_disabled"
		if next.AutoMerge {
			action = "auto_merge_enabled"
		}
		if emit(PullRequestStateChangedData{Action: action}) {
			prev.AutoMerge = next.AutoMerge
		}
	}
	// GitHub returns null while computing mergeability. Keep the last known
	// value until a result is available.
	if pr.Mergeable != nil && (prev.Mergeable == nil || *prev.Mergeable != *pr.Mergeable || next.MergeableState != prev.MergeableState) {
		if emit(PullRequestStateChangedData{Action: "mergeability_changed", Mergeable: pr.Mergeable, MergeableState: next.MergeableState}) {
			prev.Mergeable, prev.MergeableState = pr.Mergeable, next.MergeableState
			prev.MergeRevision++
		}
	}
	if p.result.HasMore {
		prev.pullValidator = pullValidator{}
	}
	p.result.State = encodeEventState(prev)
	return nil
}
