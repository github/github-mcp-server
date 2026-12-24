package github

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
)

const (
	automationsPerPage = 100
	// maxAutomationListPages bounds the pages one poll reads of a repository's
	// automations. A repository with more is reported as truncated.
	maxAutomationListPages = 5
	// maxAutomationRevisionPages bounds the pages one poll reads of an
	// automation's revisions; a longer backlog drains over successive polls.
	maxAutomationRevisionPages = 3
	automationResponseLimit    = 4 << 20
)

// restCopilotAutomationPollers serve the automation events from the agent
// automations API that the automation tools use.
type restCopilotAutomationPollers struct {
	client eventsClientFunc
	http   *conditionalGetter
}

type copilotAutomationItem struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type copilotAutomationRevision struct {
	ChangeType     string    `json:"change_type"`
	ChangedAt      time.Time `json:"changed_at"`
	RevisionNumber int       `json:"revision_number"`
}

// copilotAutomationCreatedCursor is the position of copilot.automation.created:
// the creation time of the newest automation already reported, in Unix
// nanoseconds, and its ID. Automations are ordered by creation time and then ID,
// so several created at the same moment are delivered in a fixed order whatever
// the batch size.
type copilotAutomationCreatedCursor struct {
	Created int64  `json:"c"`
	ID      string `json:"i,omitempty"`
}

// after reports whether the automation is later than the position.
func (c copilotAutomationCreatedCursor) after(item copilotAutomationItem) bool {
	return cmp.Or(cmp.Compare(item.CreatedAt.UnixNano(), c.Created), cmp.Compare(item.ID, c.ID)) > 0
}

// copilotAutomationChangedCursor is the position of copilot.automation.changed:
// the last revision consumed and the automation's update time when it was read,
// which lets a poll that finds it unchanged skip reading revisions. Gone is set
// once the deletion has been reported.
type copilotAutomationChangedCursor struct {
	Revision int   `json:"r"`
	Updated  int64 `json:"u"`
	Gone     bool  `json:"g,omitempty"`
}

func (p *restCopilotAutomationPollers) get(ctx context.Context, request agentAutomationRequest) (conditionalPage, *gogithub.Response, error) {
	client, err := p.client.resolve(ctx)
	if err != nil {
		return conditionalPage{}, nil, err
	}
	httpRequest, err := newAgentAutomationHTTPRequest(ctx, client, request)
	if err != nil {
		return conditionalPage{}, nil, fmt.Errorf("creating automation request: %w", err)
	}
	return p.http.get(client, httpRequest, automationResponseLimit)
}

// listPage reads one page of a repository's automations.
func (p *restCopilotAutomationPollers) listPage(ctx context.Context, owner, repo string, page, perPage int) ([]copilotAutomationItem, error) {
	query := url.Values{"per_page": {strconv.Itoa(perPage)}, "page": {strconv.Itoa(page)}}
	result, resp, err := p.get(ctx, agentAutomationRequest{method: http.MethodGet, path: automationPath(owner, repo, ""), query: query})
	if err != nil {
		return nil, eventsAPIError("listing automations", "repository automations", resp, err)
	}
	var list struct {
		Automations []copilotAutomationItem `json:"automations"`
	}
	if err := json.Unmarshal(result.Body, &list); err != nil {
		return nil, fmt.Errorf("decoding automations: %w", err)
	}
	return list.Automations, nil
}

// created serves copilot.automation.created from the repository's automation
// list. Creation times only grow, so an automation created after the cursor is
// new; the cursor stays small however many automations the repository has. An
// automation that appears with the same creation time as one already reported,
// and a lower ID, is missed: tracking it would need the IDs consumed at that
// moment. Deletion is not tracked here: that needs the set of automations, which
// would not fit in a cursor, and is covered per automation by
// copilot.automation.changed.
func (p *restCopilotAutomationPollers) created() events.TypedPoller[CopilotAutomationCreatedArgs] {
	return func(ctx context.Context, args CopilotAutomationCreatedArgs, req events.PollRequest) (events.PollResult, error) {
		var all []copilotAutomationItem
		truncated := false
		for page := 1; ; page++ {
			if page > maxAutomationListPages {
				truncated = true
				break
			}
			items, err := p.listPage(ctx, args.Owner, args.Repo, page, automationsPerPage)
			if err != nil {
				return events.PollResult{}, err
			}
			all = append(all, items...)
			if len(items) < automationsPerPage {
				break
			}
		}

		if req.State == nil {
			var newest copilotAutomationCreatedCursor
			for _, item := range all {
				if item.ID != "" && newest.after(item) {
					newest = copilotAutomationCreatedCursor{Created: item.CreatedAt.UnixNano(), ID: item.ID}
				}
			}
			return events.PollResult{State: encodeEventState(newest)}, nil
		}
		var state copilotAutomationCreatedCursor
		if err := json.Unmarshal(req.State, &state); err != nil || state.Created < 0 {
			return events.PollResult{}, events.InvalidParams("cursor does not match this repository")
		}

		fresh := slices.DeleteFunc(slices.Clone(all), func(item copilotAutomationItem) bool {
			return item.ID == "" || !state.after(item)
		})
		slices.SortFunc(fresh, func(a, b copilotAutomationItem) int {
			return cmp.Or(cmp.Compare(a.CreatedAt.UnixNano(), b.CreatedAt.UnixNano()), cmp.Compare(a.ID, b.ID))
		})

		result := events.PollResult{Truncated: truncated}
		floor := pollFloor(req)
		for _, item := range fresh {
			if len(result.Events) >= req.MaxEvents {
				result.HasMore = true
				break
			}
			state = copilotAutomationCreatedCursor{Created: item.CreatedAt.UnixNano(), ID: item.ID}
			if !floor.IsZero() && item.CreatedAt.Before(floor) {
				result.Truncated = true
				continue
			}
			result.Events = append(result.Events, newCopilotOccurrence(EventCopilotAutomationCreated,
				CopilotAutomationCreatedEventID(item.ID), item.CreatedAt, CopilotAutomationCreatedData{AutomationID: item.ID}))
		}
		result.State = encodeEventState(state)
		return result, nil
	}
}

var automationChangeTypePattern = regexp.MustCompile(`^[a-z][a-z_]{0,31}$`)

// changed serves copilot.automation.changed for one automation. A quiet poll is
// one request for the automation, whose update time says whether anything
// happened; only a change reads its revisions, which supply one occurrence per
// edit. An automation that is no longer found while its repository still
// answers is reported as deleted, once.
func (p *restCopilotAutomationPollers) changed() events.TypedPoller[CopilotAutomationChangedArgs] {
	return func(ctx context.Context, args CopilotAutomationChangedArgs, req events.PollRequest) (events.PollResult, error) {
		var state copilotAutomationChangedCursor
		if req.State != nil {
			if err := json.Unmarshal(req.State, &state); err != nil || state.Revision < 0 || state.Updated < 0 {
				return events.PollResult{}, events.InvalidParams("cursor does not match this automation")
			}
			if state.Gone {
				return events.PollResult{State: req.State}, nil
			}
		}

		current, resp, err := p.get(ctx, agentAutomationRequest{method: http.MethodGet, path: automationPath(args.Owner, args.Repo, url.PathEscape(args.AutomationID))})
		if err != nil {
			if resp != nil && resp.StatusCode == http.StatusNotFound && req.State != nil {
				return p.deleted(ctx, args, state)
			}
			return events.PollResult{}, eventsAPIError("reading automation", "automation", resp, err)
		}
		var item copilotAutomationItem
		if err := json.Unmarshal(current.Body, &item); err != nil {
			return events.PollResult{}, fmt.Errorf("decoding automation: %w", err)
		}
		updated := item.UpdatedAt.UnixNano()

		if req.State == nil {
			revisions, _, err := p.revisions(ctx, args, 1)
			if err != nil {
				return events.PollResult{}, err
			}
			var newest int
			for _, revision := range revisions {
				newest = max(newest, revision.RevisionNumber)
			}
			return events.PollResult{State: encodeEventState(copilotAutomationChangedCursor{Revision: newest, Updated: updated})}, nil
		}
		if updated == state.Updated {
			return events.PollResult{State: req.State}, nil
		}

		revisions, more, err := p.revisions(ctx, args, maxAutomationRevisionPages)
		if err != nil {
			return events.PollResult{}, err
		}
		// Older revisions beyond the pages read are a gap only if they could
		// include ones not yet consumed.
		gap := more && len(revisions) > 0 && slices.MinFunc(revisions, func(a, b copilotAutomationRevision) int {
			return cmp.Compare(a.RevisionNumber, b.RevisionNumber)
		}).RevisionNumber > state.Revision+1
		fresh := slices.DeleteFunc(revisions, func(revision copilotAutomationRevision) bool { return revision.RevisionNumber <= state.Revision })
		slices.SortFunc(fresh, func(a, b copilotAutomationRevision) int { return cmp.Compare(a.RevisionNumber, b.RevisionNumber) })

		result := events.PollResult{Truncated: gap}
		floor := pollFloor(req)
		consumedAll := true
		for _, revision := range fresh {
			if len(result.Events) >= req.MaxEvents {
				result.HasMore, consumedAll = true, false
				break
			}
			state.Revision = revision.RevisionNumber
			if !floor.IsZero() && revision.ChangedAt.Before(floor) {
				result.Truncated = true
				continue
			}
			action := revision.ChangeType
			if !automationChangeTypePattern.MatchString(action) {
				action = "edited"
			}
			result.Events = append(result.Events, newCopilotOccurrence(EventCopilotAutomationChanged,
				CopilotAutomationRevisionEventID(args.AutomationID, revision.RevisionNumber), revision.ChangedAt,
				CopilotAutomationChangedData{AutomationID: args.AutomationID, Action: action, RevisionNumber: revision.RevisionNumber}))
		}
		if consumedAll {
			state.Updated = updated
		}
		result.State = encodeEventState(state)
		return result, nil
	}
}

// revisions reads an automation's revisions, newest first, following the
// cursor for up to pages pages. more reports that older revisions remain.
func (p *restCopilotAutomationPollers) revisions(ctx context.Context, args CopilotAutomationChangedArgs, pages int) ([]copilotAutomationRevision, bool, error) {
	client, err := p.client.resolve(ctx)
	if err != nil {
		return nil, false, err
	}
	var all []copilotAutomationRevision
	cursor := ""
	for range pages {
		query := url.Values{"per_page": {strconv.Itoa(automationsPerPage)}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		httpRequest, err := newAgentAutomationHTTPRequest(ctx, client, agentAutomationRequest{
			method: http.MethodGet,
			path:   automationPath(args.Owner, args.Repo, url.PathEscape(args.AutomationID)+"/revisions"),
			query:  query,
		})
		if err != nil {
			return nil, false, fmt.Errorf("creating automation revisions request: %w", err)
		}
		page, resp, err := p.http.get(client, httpRequest, automationResponseLimit)
		if err != nil {
			return nil, false, eventsAPIError("listing automation revisions", "automation", resp, err)
		}
		var list struct {
			Revisions []copilotAutomationRevision `json:"revisions"`
		}
		if err := json.Unmarshal(page.Body, &list); err != nil {
			return nil, false, fmt.Errorf("decoding automation revisions: %w", err)
		}
		all = append(all, list.Revisions...)
		if page.Cursor == "" {
			return all, false, nil
		}
		cursor = page.Cursor
	}
	return all, true, nil
}

// deleted confirms that an automation which can no longer be read is gone by
// checking that its repository still lists automations. A repository that is
// no longer readable is an access error, not a deletion.
func (p *restCopilotAutomationPollers) deleted(ctx context.Context, args CopilotAutomationChangedArgs, state copilotAutomationChangedCursor) (events.PollResult, error) {
	if _, err := p.listPage(ctx, args.Owner, args.Repo, 1, 1); err != nil {
		return events.PollResult{}, err
	}
	state.Gone = true
	at := time.Now().UTC()
	return events.PollResult{
		State: encodeEventState(state),
		Events: []events.Occurrence{newCopilotOccurrence(EventCopilotAutomationChanged,
			CopilotAutomationDeletedEventID(args.AutomationID), at,
			CopilotAutomationChangedData{AutomationID: args.AutomationID, Action: CopilotAutomationDeleted})},
	}, nil
}
