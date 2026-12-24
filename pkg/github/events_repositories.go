package github

import (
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
	"github.com/github/github-mcp-server/v2/pkg/http/transport"
	gogithub "github.com/google/go-github/v92/github"
)

func init() {
	registerEventArea(eventArea{
		definitions: repositoryEventDefinitions,
		rest:        repositoryEventBackends,
	})
}

func repositoryEventBackends(client eventsClientFunc) EventBackends {
	p := &repositoryPoller{client: client, feeds: make(map[repoFeedKey]*repoFeedPage), now: time.Now}
	backends := make(EventBackends, len(repositoryEventDefinitions))
	for _, def := range repositoryEventDefinitions {
		backends[def.contract.Definition.Name] = events.Backend{Poller: p}
	}
	return backends
}

type repositoryPoller struct {
	client eventsClientFunc
	now    func() time.Time
	mu     sync.Mutex
	feeds  map[repoFeedKey]*repoFeedPage
}

func (p *repositoryPoller) Poll(ctx context.Context, sub events.Subscription, req events.PollRequest) (events.PollResult, error) {
	args, ok := sub.Arguments.(RepositoryEventArgs)
	if !ok {
		return events.PollResult{}, events.InvalidParams("invalid repository subscription")
	}
	client, err := p.client.resolve(ctx)
	if err != nil {
		return events.PollResult{}, err
	}
	poll := repoPoll{
		client: client, event: sub.Event, args: args, request: req, now: p.now().UTC(),
		base: "repos/" + url.PathEscape(args.Owner) + "/" + url.PathEscape(args.Repo),
	}
	switch sub.Event {
	case EventBranchCreated, EventBranchDeleted, EventTagCreated, EventTagDeleted, EventBranchPushed, EventForkCreated, EventStarCreated:
		return poll.history(ctx, p.feed)
	case EventCommitAdded, EventFileChanged:
		return poll.commits(ctx)
	case EventCommitStatusChanged:
		return poll.history(ctx, readRepoHistory)
	default:
		return poll.snapshot(ctx)
	}
}

type repoPoll struct {
	client  *gogithub.Client
	event   string
	args    RepositoryEventArgs
	request events.PollRequest
	base    string
	now     time.Time
}

// repoValidator travels in the cursor so even a stateless server revalidates
// the last complete read. Never apply a validator to a partially drained list.
type repoValidator struct {
	ETag     string `json:"e,omitempty"`
	Modified string `json:"m,omitempty"`
}

type repoResponse struct {
	repoValidator
	status   int
	nextPage int
	interval time.Duration
	date     time.Time
}

func (p repoPoll) get(ctx context.Context, endpoint string, v repoValidator, dest any) (repoResponse, error) {
	req, err := p.client.NewRequest(ctx, http.MethodGet, p.base+endpoint, nil)
	if err != nil {
		return repoResponse{}, err
	}
	if v.ETag != "" {
		req.Header.Set("If-None-Match", v.ETag)
	} else if v.Modified != "" {
		req.Header.Set("If-Modified-Since", v.Modified)
	}
	resp, err := p.client.Do(req, dest)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if resp == nil || resp.Response == nil {
		return repoResponse{}, eventsAPIError("polling repository", "repository resource", resp, err)
	}
	out := repoResponse{status: resp.StatusCode, nextPage: resp.NextPage}
	if seconds, e := strconv.ParseUint(resp.Header.Get("X-Poll-Interval"), 10, 32); e == nil {
		out.interval = time.Duration(seconds) * time.Second
	}
	out.date, _ = http.ParseTime(resp.Header.Get("Date"))
	if resp.StatusCode == http.StatusNotModified && v != (repoValidator{}) {
		out.repoValidator = v
		return out, nil
	}
	if err != nil {
		return out, eventsAPIError("polling repository", "repository resource", resp, err)
	}
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("unexpected repository poll response: %d", resp.StatusCode)
	}
	if tag := resp.Header.Get("ETag"); tag != "" && len(tag) <= 128 {
		out.ETag = tag
	} else if modified := resp.Header.Get("Last-Modified"); len(modified) <= 64 {
		out.Modified = modified
	}
	return out, nil
}

// Only fields needed for a transition are retained, not event bodies, commit
// messages, status descriptions or user profiles.
type repoHistoryItem struct {
	ID        json.Number `json:"id"`
	Type      string      `json:"type"`
	CreatedAt time.Time   `json:"created_at"`
	Payload   struct {
		Action  string `json:"action"`
		Ref     string `json:"ref"`
		RefType string `json:"ref_type"`
		Before  string `json:"before"`
		Head    string `json:"head"`
		Forkee  struct {
			ID int64 `json:"id"`
		} `json:"forkee"`
	} `json:"payload"`
	Context string `json:"context"`
	State   string `json:"state"`
}

type repoHistoryPage struct {
	repoResponse
	items      []repoHistoryItem
	replayable bool
}

func readRepoHistory(ctx context.Context, p repoPoll, page int, v repoValidator) (repoHistoryPage, error) {
	params := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}
	endpoint := "/events"
	if p.event == EventCommitStatusChanged {
		endpoint = "/commits/" + p.args.SHA + "/statuses"
	}
	var items []repoHistoryItem
	resp, err := p.get(ctx, endpoint+"?"+params.Encode(), v, &items)
	return repoHistoryPage{repoResponse: resp, items: items}, err
}

type repoFeedKey struct {
	client *gogithub.Client
	base   string
}

type repoFeedPage struct {
	mu      sync.Mutex
	expires time.Time
	page    repoHistoryPage
}

// Only reuse the first page on a client with fixed credentials. Later pages
// shift when new items arrive and must not survive a first-page refresh.
func (p *repositoryPoller) feed(ctx context.Context, poll repoPoll, page int, v repoValidator) (repoHistoryPage, error) {
	auth, ok := poll.client.Client().Transport.(*transport.BearerAuthTransport)
	if page != 1 || !ok || auth.TokenProvider != nil || auth.Token == "" {
		return readRepoHistory(ctx, poll, page, v)
	}
	key := repoFeedKey{poll.client, poll.base}
	p.mu.Lock()
	entry := p.feeds[key]
	if entry == nil {
		const maxFeedPages = 96
		if len(p.feeds) >= maxFeedPages {
			for k := range p.feeds {
				delete(p.feeds, k)
				break
			}
		}
		entry = &repoFeedPage{}
		p.feeds[key] = entry
	}
	p.mu.Unlock()

	entry.mu.Lock()
	defer entry.mu.Unlock()
	if poll.now.Before(entry.expires) {
		cached := entry.page
		cached.interval = entry.expires.Sub(poll.now)
		return cached, nil
	}
	// A 304 can satisfy other interests (even with different cursors) only
	// when the corresponding page is still present.
	if entry.page.status == http.StatusOK {
		v = entry.page.repoValidator
	}
	got, err := readRepoHistory(ctx, poll, page, v)
	if err != nil {
		return repoHistoryPage{}, err
	}
	if got.status == http.StatusNotModified && entry.page.status == http.StatusOK {
		got.items, got.status, got.nextPage = entry.page.items, http.StatusOK, entry.page.nextPage
		if got.interval == 0 {
			got.interval = entry.page.interval
		}
	}
	if got.status == http.StatusOK {
		got.replayable = got.interval > 0
		entry.page = got
		entry.expires = poll.now.Add(got.interval)
	}
	return got, nil
}

type repoHistoryState struct {
	repoValidator
	Anchor string `json:"a"`
}

func (p repoPoll) history(ctx context.Context, read func(context.Context, repoPoll, int, repoValidator) (repoHistoryPage, error)) (events.PollResult, error) {
	var state repoHistoryState
	if raw := p.request.State; raw != nil && (json.Unmarshal(raw, &state) != nil || raw[0] != '{') {
		return events.PollResult{}, events.InvalidParams("invalid repository history cursor")
	}
	first, err := read(ctx, p, 1, state.repoValidator)
	if err != nil {
		return events.PollResult{}, err
	}
	out := events.PollResult{NextPoll: first.interval, State: p.request.State}
	if first.status == http.StatusNotModified {
		return out, nil
	}
	next := repoHistoryState{repoValidator: first.repoValidator}
	if len(first.items) > 0 {
		next.Anchor = first.items[0].ID.String()
		if next.Anchor == "" {
			return events.PollResult{}, fmt.Errorf("repository history item has no identifier")
		}
	}
	out.State = encodeEventState(next)
	if p.request.State == nil {
		return out, nil
	}

	// Both endpoints return newest first. Find the previous anchor
	// before reversing; page numbers shift as items arrive.
	const maxPages = 3
	var pending []repoHistoryItem
	seen := make(map[string]bool)
	batch := first
scan:
	for page := 1; ; page++ {
		for _, item := range batch.items {
			key := item.ID.String()
			if key == "" {
				return events.PollResult{}, fmt.Errorf("repository history item has no identifier")
			}
			if key == state.Anchor {
				break scan
			}
			if !seen[key] {
				seen[key] = true
				pending = append(pending, item)
			}
		}
		if batch.nextPage == 0 || page == maxPages {
			out.Truncated = state.Anchor != "" || batch.nextPage != 0
			break
		}
		batch, err = read(ctx, p, batch.nextPage, repoValidator{})
		if err != nil {
			return events.PollResult{}, err
		}
		out.NextPoll = max(out.NextPoll, batch.interval)
	}
	last := state.Anchor
	for _, item := range slices.Backward(pending) {
		if event, ok := p.occurrence(item); ok {
			switch {
			case p.request.MaxAge > 0 && event.Timestamp.Before(p.now.Add(-p.request.MaxAge)):
				out.Truncated = true
			case len(out.Events) == p.request.MaxEvents:
				out.HasMore = true
				if batch.replayable {
					out.NextPoll = 0
				}
				out.State = encodeEventState(repoHistoryState{Anchor: last})
				return out, nil
			default:
				out.Events = append(out.Events, event)
			}
		}
		last = item.ID.String()
	}
	return out, nil
}

func (p repoPoll) occurrence(i repoHistoryItem) (events.Occurrence, bool) {
	data := RepositoryEventData{}
	name := ""
	if p.event == EventCommitStatusChanged {
		name, data.SHA, data.Context, data.State = p.event, p.args.SHA, i.Context, i.State
		data.StatusID, _ = i.ID.Int64()
	} else {
		switch i.Type {
		case "CreateEvent", "DeleteEvent":
			switch i.Payload.RefType {
			case "branch":
				name, data.Ref = EventBranchCreated, "refs/heads/"+i.Payload.Ref
				if i.Type == "DeleteEvent" {
					name = EventBranchDeleted
				}
			case "tag":
				name, data.Ref = EventTagCreated, "refs/tags/"+i.Payload.Ref
				if i.Type == "DeleteEvent" {
					name = EventTagDeleted
				}
			}
		case "PushEvent":
			if strings.HasPrefix(i.Payload.Ref, "refs/heads/") {
				name = EventBranchPushed
				data.Ref, data.SHA, data.Before = i.Payload.Ref, i.Payload.Head, i.Payload.Before
			}
		case "ForkEvent":
			name, data.RepositoryID = EventForkCreated, i.Payload.Forkee.ID
		case "WatchEvent":
			if i.Payload.Action == "started" {
				name, data.Count = EventStarCreated, 1
			}
		}
		if p.args.Ref != "" && p.args.Ref != data.Ref {
			return events.Occurrence{}, false
		}
	}
	return events.Occurrence{EventID: name + ":" + i.ID.String(), Name: name, Timestamp: i.CreatedAt.UTC(), Data: data}, name == p.event
}
