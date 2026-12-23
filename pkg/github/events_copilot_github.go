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
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
)

const (
	copilotEventsPerPage = 100
	// maxCopilotEventPages bounds the pages one poll reads of a timeline or
	// review list. A longer backlog drains over successive polls.
	maxCopilotEventPages = 5
	// maxCopilotSeenPullRequests bounds the pull requests a cursor remembers.
	maxCopilotSeenPullRequests = 32
	copilotResponseLimit       = 8 << 20

	// copilotAgentLogin is the login the REST API reports for the Copilot
	// coding agent, and copilotReviewerLogin the one it reports for Copilot code
	// review. Both are bots.
	copilotAgentLogin    = "Copilot"
	copilotReviewerLogin = "copilot-pull-request-reviewer[bot]"
)

// restCopilotGitHubPollers serve the events about Copilot work on issues and
// pull requests from the ordinary GitHub REST API.
type restCopilotGitHubPollers struct {
	client eventsClientFunc
	http   *conditionalGetter
}

// copilotTimelineEntry is the part of an issue timeline event that identifies a
// pull request referencing the issue.
type copilotTimelineEntry struct {
	Event     string    `json:"event"`
	CreatedAt time.Time `json:"created_at"`
	Source    struct {
		Issue *struct {
			Number      int              `json:"number"`
			PullRequest *json.RawMessage `json:"pull_request"`
			User        struct {
				Login string `json:"login"`
				Type  string `json:"type"`
			} `json:"user"`
			Repository struct {
				FullName string `json:"full_name"`
			} `json:"repository"`
		} `json:"issue"`
	} `json:"source"`
}

// copilotPullRequest returns the pull request a timeline entry reports when
// the Copilot coding agent opened it in the given repository.
func (e copilotTimelineEntry) copilotPullRequest(owner, repo string) (int, bool) {
	issue := e.Source.Issue
	if e.Event != "cross-referenced" || issue == nil || issue.PullRequest == nil || issue.Number < 1 {
		return 0, false
	}
	if issue.User.Login != copilotAgentLogin || issue.User.Type != "Bot" {
		return 0, false
	}
	if !strings.EqualFold(issue.Repository.FullName, owner+"/"+repo) {
		return 0, false
	}
	return issue.Number, true
}

// copilotIssueCursor is the position of copilot.issue.pull_request_opened: the
// pull requests already seen, and the page of the timeline they were read from,
// so a poll resumes near the end of the timeline instead of rereading it. The
// page is only a hint; the pull request numbers are the position.
type copilotIssueCursor struct {
	Seen []int `json:"s"`
	Page int   `json:"p"`
}

// copilotReviewCursor is the position of copilot.code_review.completed: the
// last review consumed, and the page it was read from. Review IDs only grow.
type copilotReviewCursor struct {
	ID   int64 `json:"i"`
	Page int   `json:"p"`
}

func (p *restCopilotGitHubPollers) get(ctx context.Context, path string, query url.Values) (conditionalPage, error) {
	client, err := p.client.resolve(ctx)
	if err != nil {
		return conditionalPage{}, err
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	request, err := client.NewRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return conditionalPage{}, fmt.Errorf("creating request: %w", err)
	}
	page, resp, err := p.http.get(client, request, copilotResponseLimit)
	if err != nil {
		return conditionalPage{}, eventsAPIError("reading "+path, "resource", resp, err)
	}
	return page, nil
}

func pagedQuery(page int) url.Values {
	return url.Values{"per_page": {strconv.Itoa(copilotEventsPerPage)}, "page": {strconv.Itoa(page)}}
}

func repositoryPath(owner, repo string) string {
	return "repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
}

// issuePullRequestOpened serves copilot.issue.pull_request_opened from the
// issue's timeline, where a pull request that references the issue appears as a
// cross-reference. It is the REST counterpart of the lookup assign_copilot_to_issue
// makes after assigning Copilot.
func (p *restCopilotGitHubPollers) issuePullRequestOpened() events.TypedPoller[CopilotIssuePullRequestOpenedArgs] {
	return func(ctx context.Context, args CopilotIssuePullRequestOpenedArgs, req events.PollRequest) (events.PollResult, error) {
		base := repositoryPath(args.Owner, args.Repo) + "/issues/" + strconv.Itoa(args.IssueNumber)

		issuePage, err := p.get(ctx, base, url.Values{})
		if err != nil {
			return events.PollResult{}, err
		}
		var issue struct {
			PullRequest *json.RawMessage `json:"pull_request"`
		}
		if err := json.Unmarshal(issuePage.Body, &issue); err != nil {
			return events.PollResult{}, fmt.Errorf("decoding issue: %w", err)
		}
		// A pull request shares the number space of issues; it is reported as
		// missing so that nothing about it crosses this contract.
		if issue.PullRequest != nil {
			return events.PollResult{}, events.NotFound("subscription", "issue not found")
		}

		timeline := base + "/timeline"
		if req.State == nil {
			return p.issueBaseline(ctx, args, timeline)
		}
		var state copilotIssueCursor
		if err := json.Unmarshal(req.State, &state); err != nil || len(state.Seen) > maxCopilotSeenPullRequests || state.Page < 0 {
			return events.PollResult{}, events.InvalidParams("cursor does not match this issue")
		}

		floor := pollFloor(req)
		result := events.PollResult{}
		// Step back one page: entries removed from the timeline can move a
		// reference into the page before the one it was last read from.
		page := max(state.Page-1, 1)
		lastPage := page
	scan:
		for budget := maxCopilotEventPages; ; budget-- {
			read, err := p.get(ctx, timeline, pagedQuery(page))
			if err != nil {
				return events.PollResult{}, err
			}
			var entries []copilotTimelineEntry
			if err := json.Unmarshal(read.Body, &entries); err != nil {
				return events.PollResult{}, fmt.Errorf("decoding issue timeline: %w", err)
			}
			lastPage = page
			for _, entry := range entries {
				number, ok := entry.copilotPullRequest(args.Owner, args.Repo)
				if !ok || slices.Contains(state.Seen, number) {
					continue
				}
				if !floor.IsZero() && entry.CreatedAt.Before(floor) {
					result.Truncated = true
				} else {
					if len(result.Events) >= req.MaxEvents {
						result.HasMore = true
						break scan
					}
					result.Events = append(result.Events, newCopilotOccurrence(EventCopilotIssuePullRequestOpened,
						CopilotIssuePullRequestEventID(args.Owner, args.Repo, args.IssueNumber, number), entry.CreatedAt,
						CopilotIssuePullRequestOpenedData{IssueNumber: args.IssueNumber, PullNumber: number}))
				}
				state.Seen = append(state.Seen, number)
			}
			if read.NextPage == 0 {
				break
			}
			if budget == 1 {
				result.HasMore = true
				break
			}
			page = read.NextPage
		}
		if len(state.Seen) > maxCopilotSeenPullRequests {
			state.Seen = state.Seen[len(state.Seen)-maxCopilotSeenPullRequests:]
		}
		state.Page = lastPage
		result.State = encodeEventState(state)
		return result, nil
	}
}

// issueBaseline positions a new subscription after the pull requests the issue
// already has, reading the end of its timeline.
func (p *restCopilotGitHubPollers) issueBaseline(ctx context.Context, args CopilotIssuePullRequestOpenedArgs, timeline string) (events.PollResult, error) {
	first, err := p.get(ctx, timeline, pagedQuery(1))
	if err != nil {
		return events.PollResult{}, err
	}
	last := max(first.LastPage, 1)
	state := copilotIssueCursor{Page: last}
	pages := map[int]conditionalPage{1: first}
	for page := max(last-1, 1); page <= last; page++ {
		read, ok := pages[page]
		if !ok {
			if read, err = p.get(ctx, timeline, pagedQuery(page)); err != nil {
				return events.PollResult{}, err
			}
		}
		var entries []copilotTimelineEntry
		if err := json.Unmarshal(read.Body, &entries); err != nil {
			return events.PollResult{}, fmt.Errorf("decoding issue timeline: %w", err)
		}
		for _, entry := range entries {
			if number, ok := entry.copilotPullRequest(args.Owner, args.Repo); ok && !slices.Contains(state.Seen, number) {
				state.Seen = append(state.Seen, number)
			}
		}
	}
	if len(state.Seen) > maxCopilotSeenPullRequests {
		state.Seen = state.Seen[len(state.Seen)-maxCopilotSeenPullRequests:]
	}
	return events.PollResult{State: encodeEventState(state)}, nil
}

type copilotReviewEntry struct {
	ID          int64     `json:"id"`
	State       string    `json:"state"`
	SubmittedAt time.Time `json:"submitted_at"`
	User        struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
}

func (r copilotReviewEntry) byCopilot() bool {
	return r.User.Login == copilotReviewerLogin && r.User.Type == "Bot" && r.State != "PENDING"
}

// codeReviewCompleted serves copilot.code_review.completed from the pull
// request's reviews. They are listed oldest first and their IDs only grow, so
// every Copilot review after the last consumed ID is new.
func (p *restCopilotGitHubPollers) codeReviewCompleted() events.TypedPoller[CopilotCodeReviewCompletedArgs] {
	return func(ctx context.Context, args CopilotCodeReviewCompletedArgs, req events.PollRequest) (events.PollResult, error) {
		path := repositoryPath(args.Owner, args.Repo) + "/pulls/" + strconv.Itoa(args.PullNumber) + "/reviews"
		readPage := func(page int) ([]copilotReviewEntry, conditionalPage, error) {
			read, err := p.get(ctx, path, pagedQuery(page))
			if err != nil {
				return nil, conditionalPage{}, err
			}
			var entries []copilotReviewEntry
			if err := json.Unmarshal(read.Body, &entries); err != nil {
				return nil, conditionalPage{}, fmt.Errorf("decoding reviews: %w", err)
			}
			return entries, read, nil
		}

		if req.State == nil {
			entries, read, err := readPage(1)
			if err != nil {
				return events.PollResult{}, err
			}
			page := max(read.LastPage, 1)
			if page > 1 {
				if entries, _, err = readPage(page); err != nil {
					return events.PollResult{}, err
				}
			}
			var newest int64
			for _, entry := range entries {
				newest = max(newest, entry.ID)
			}
			return events.PollResult{State: encodeEventState(copilotReviewCursor{ID: newest, Page: page})}, nil
		}

		var state copilotReviewCursor
		if err := json.Unmarshal(req.State, &state); err != nil || state.ID < 0 || state.Page < 0 {
			return events.PollResult{}, events.InvalidParams("cursor does not match this pull request")
		}

		floor := pollFloor(req)
		result := events.PollResult{}
		page := max(state.Page-1, 1)
		lastPage, lastID := page, state.ID
	scan:
		for budget := maxCopilotEventPages; ; budget-- {
			entries, read, err := readPage(page)
			if err != nil {
				return events.PollResult{}, err
			}
			lastPage = page
			for _, entry := range entries {
				if entry.ID <= lastID {
					continue
				}
				if entry.byCopilot() {
					if !floor.IsZero() && entry.SubmittedAt.Before(floor) {
						result.Truncated = true
					} else {
						if len(result.Events) >= req.MaxEvents {
							result.HasMore = true
							break scan
						}
						result.Events = append(result.Events, newCopilotOccurrence(EventCopilotCodeReviewCompleted,
							CopilotCodeReviewEventID(entry.ID), entry.SubmittedAt,
							CopilotCodeReviewCompletedData{PullNumber: args.PullNumber, ReviewID: entry.ID, State: entry.State}))
					}
				}
				lastID = entry.ID
			}
			if read.NextPage == 0 {
				break
			}
			if budget == 1 {
				result.HasMore = true
				break
			}
			page = read.NextPage
		}
		result.State = encodeEventState(copilotReviewCursor{ID: lastID, Page: lastPage})
		return result, nil
	}
}

// restCopilotEventBackends are the REST backends of the Copilot events. The
// agent tasks API, the automations API and the GitHub REST API each have their
// own poller; the task events share one read of a task, and all of them
// revalidate with ETags where the API supplies them.
func restCopilotEventBackends(client eventsClientFunc) EventBackends {
	return buildCopilotEventBackends(client, copilotTaskReadTTL)
}

// buildCopilotEventBackends is restCopilotEventBackends with the time a task
// read is shared chosen by the caller.
func buildCopilotEventBackends(client eventsClientFunc, taskReadTTL time.Duration) EventBackends {
	getter := newConditionalGetter()
	tasks := &copilotTaskPollers{reader: newCopilotTaskReader(client, getter, taskReadTTL)}
	automations := &restCopilotAutomationPollers{client: client, http: getter}
	github := &restCopilotGitHubPollers{client: client, http: getter}
	return EventBackends{
		EventCopilotTaskUpdated:            {Poller: tasks.updated()},
		EventCopilotTaskCompleted:          {Poller: tasks.completed()},
		EventCopilotTaskPullRequestOpened:  {Poller: tasks.pullRequestOpened()},
		EventCopilotSessionActivity:        {Poller: tasks.sessionActivity()},
		EventCopilotSessionCompleted:       {Poller: tasks.sessionCompleted()},
		EventCopilotAutomationCreated:      {Poller: automations.created()},
		EventCopilotAutomationChanged:      {Poller: automations.changed()},
		EventCopilotIssuePullRequestOpened: {Poller: github.issuePullRequestOpened()},
		EventCopilotCodeReviewCompleted:    {Poller: github.codeReviewCompleted()},
	}
}
