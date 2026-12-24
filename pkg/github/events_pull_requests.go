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

func (p *pullPoll) get(path string, validator *restValidator, dst any) (*gogithub.Response, error) {
	var v restValidator
	if validator != nil {
		v = *validator
	}
	read, err := getConditional(p.ctx, p.client, p.repo+path, v, dst)
	p.result.NextPoll = max(p.result.NextPoll, read.PollInterval)
	if err != nil {
		return nil, eventsAPIError("reading pull request events", "pull request", read.Response, err)
	}
	if validator != nil {
		*validator = read.Validator
	}
	return read.Response, nil
}

func (p *pullPoll) pull(number int, validator *restValidator) (*gogithub.PullRequest, error) {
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
	restValidator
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
	pr, err := p.pull(p.number, &prev.restValidator)
	if err != nil {
		return err
	}
	if pr == nil {
		p.result.State = p.req.State
		return nil
	}
	edit := sha256.Sum256(encodeEventState([]string{pr.GetTitle(), pr.GetBody(), pr.GetBase().GetRef()}))
	next := pullSnapshot{
		restValidator:  prev.restValidator,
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
		prev.restValidator = restValidator{}
	}
	p.result.State = encodeEventState(prev)
	return nil
}
