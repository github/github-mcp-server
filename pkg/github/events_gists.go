package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
)

func init() {
	registerEventArea(eventArea{
		definitions: gistEventDefinitions,
		rest:        gistEventBackends,
	})
}

const (
	EventGistCreated   = "gists.gist.created"
	EventGistUpdated   = "gists.gist.updated"
	EventGistStarred   = "gists.gist.starred"
	EventGistForked    = "gists.gist.forked"
	EventGistCommented = "gists.gist.commented"
)

type GistEventArgs struct {
	Username string `json:"username,omitempty"`
	GistID   string `json:"gist_id,omitempty"`
}

type GistEventData struct {
	GistID    string `json:"gist_id"`
	Revision  string `json:"revision,omitempty"`
	ForkID    string `json:"fork_id,omitempty"`
	CommentID int64  `json:"comment_id,omitempty"`
}

// NewGistOccurrence constructs an occurrence from a gist activity list.
func NewGistOccurrence(name string, data GistEventData, at time.Time) events.Occurrence {
	id := name + ":" + data.GistID
	switch name {
	case EventGistUpdated:
		id += ":" + data.Revision
	case EventGistForked:
		id += ":" + data.ForkID
	case EventGistCommented:
		id += ":" + strconv.FormatInt(data.CommentID, 10)
	}
	return events.Occurrence{EventID: id, Name: name, Timestamp: at.UTC(), Data: data}
}

// NewGistStarOccurrence identifies an observed star within a cursor history.
func NewGistStarOccurrence(id string, sequence uint64, at time.Time) events.Occurrence {
	return events.Occurrence{
		EventID: EventGistStarred + ":" + id + ":" + strconv.FormatUint(sequence, 10),
		Name:    EventGistStarred, Timestamp: at.UTC(), Data: GistEventData{GistID: id},
	}
}

var gistEventDefinitions = []eventDefinition{
	gistDefinition(EventGistCreated, "New gist created by a user"),
	gistDefinition(EventGistUpdated, "New revision committed to a gist"),
	gistDefinition(EventGistStarred, "Authenticated user starred a gist since the previous observation"),
	gistDefinition(EventGistForked, "New fork of a gist"),
	gistDefinition(EventGistCommented, "New comment on a gist"),
}

var gistIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{1,64}$`)

func gistDefinition(name, description string) eventDefinition {
	// Each event is offered only with the tool that reads the same list, so a
	// subscriber can always re-read what an occurrence names.
	var reader string
	input := objectSchema(map[string]*jsonschema.Schema{"gist_id": stringSchema("Gist ID to watch")}, "gist_id")
	output := objectSchema(map[string]*jsonschema.Schema{"gist_id": stringSchema("Gist ID")}, "gist_id")
	switch name {
	case EventGistCreated:
		reader = "list_gists"
		input = objectSchema(map[string]*jsonschema.Schema{"username": stringSchema("GitHub login; omit for the authenticated user")})
	case EventGistStarred:
		reader = "list_starred_gists"
	case EventGistUpdated:
		reader = "list_gist_commits"
		output.Properties["revision"] = stringSchema("Revision SHA")
		output.Required = append(output.Required, "revision")
	case EventGistForked:
		reader = "list_gist_forks"
		output.Properties["fork_id"] = stringSchema("ID of the fork")
		output.Required = append(output.Required, "fork_id")
	case EventGistCommented:
		reader = "list_gist_comments"
		output.Properties["comment_id"] = integerSchema("ID of the new comment")
		output.Required = append(output.Required, "comment_id")
	}
	contract := events.MustContract(events.Definition{
		Name: name, Title: description, Description: description + ".", InputSchema: input, PayloadSchema: output,
	}, func(a GistEventArgs) (GistEventArgs, error) {
		if name == EventGistCreated {
			return a, ValidateRepositoryIdentifier(a.Username)
		}
		if !gistIDPattern.MatchString(a.GistID) {
			return a, fmt.Errorf("gist_id must be a hexadecimal gist ID")
		}
		a.GistID = strings.ToLower(a.GistID)
		return a, nil
	})
	return eventDefinition{contract: contract, reader: reader}
}

func gistEventBackends(client eventsClientFunc) EventBackends {
	backends := EventBackends{}
	for _, def := range gistEventDefinitions {
		name := def.contract.Definition.Name
		backends[name] = events.Backend{Poller: events.TypedPoller[GistEventArgs](func(ctx context.Context, a GistEventArgs, req events.PollRequest) (events.PollResult, error) {
			c, err := client.resolve(ctx)
			if err != nil {
				return events.PollResult{}, err
			}
			var state gistEventState
			if req.State != nil && (json.Unmarshal(req.State, &state) != nil || state.Page < 1 || state.At < 0 || len(state.Seen) > maxActivityTies+1) {
				return events.PollResult{}, events.InvalidParams("invalid gist cursor")
			}
			if name == EventGistStarred {
				return state.pollStar(ctx, c, a.GistID, req)
			}
			return state.pollList(ctx, c, a, name, req)
		})}
	}
	return backends
}

type gistEventState struct {
	activityPosition
	Page     int    `json:"p"`
	ETag     string `json:"e,omitempty"`
	Modified string `json:"m,omitempty"`
	Revision string `json:"r,omitempty"`
	Starred  bool   `json:"b,omitempty"`
	Stars    uint64 `json:"q,omitempty"`
}

// get revalidates only the page whose entire contents the cursor consumed.
func (s *gistEventState) get(ctx context.Context, c *gogithub.Client, path string, page int, dst any) (*gogithub.Response, error) {
	r, err := c.NewRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if s.Page == page {
		if s.ETag != "" {
			r.Header.Set("If-None-Match", s.ETag)
		} else if s.Modified != "" {
			r.Header.Set("If-Modified-Since", s.Modified)
		}
	}
	resp, err := c.Do(r, dst)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode == http.StatusNotModified {
			return resp, nil
		}
	}
	if err != nil {
		return nil, eventsAPIError("reading gist activity", "gist", resp, err)
	}
	return resp, nil
}

func (s *gistEventState) remember(resp *gogithub.Response, page int) {
	s.Page, s.ETag, s.Modified = page, "", ""
	if tag := resp.Header.Get("ETag"); tag != "" && len(tag) <= 128 {
		s.ETag = tag
	} else if modified := resp.Header.Get("Last-Modified"); modified != "" {
		if _, err := http.ParseTime(modified); err == nil {
			s.Modified = modified
		}
	}
}

func gistPollInterval(resp *gogithub.Response) time.Duration {
	seconds, err := strconv.ParseInt(resp.Header.Get("X-Poll-Interval"), 10, 32)
	if err != nil || seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

func (s *gistEventState) pollStar(ctx context.Context, c *gogithub.Client, id string, req events.PollRequest) (events.PollResult, error) {
	starred, resp, err := c.Gists.IsStarred(ctx, id)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		return events.PollResult{}, eventsAPIError("checking gist star", "gist", resp, err)
	}
	result := events.PollResult{NextPoll: gistPollInterval(resp)}
	if !starred {
		// The star endpoint returns 404 for both an unstarred and an
		// inaccessible gist. Confirm visibility before recording a transition.
		check, err := s.get(ctx, c, "gists/"+id, 1, nil)
		if err != nil {
			return events.PollResult{}, err
		}
		result.NextPoll = max(result.NextPoll, gistPollInterval(check))
		if check.StatusCode != http.StatusNotModified {
			s.remember(check, 1)
		}
	} else if req.State != nil && !s.Starred {
		// This is a new observation, not a timestamped item of REST history.
		s.Stars++
		result.Events = []events.Occurrence{NewGistStarOccurrence(id, s.Stars, time.Now())}
	}
	s.Page, s.Starred = 1, starred
	result.State = encodeEventState(s)
	return result, nil
}

// Only decode the identifiers and timestamps, never gist files or comments.
type gistActivity struct {
	ID          json.RawMessage `json:"id"`
	CreatedAt   time.Time       `json:"created_at"`
	Version     string          `json:"version"`
	CommittedAt time.Time       `json:"committed_at"`
}

func (row gistActivity) occurrence(name, id string) (events.Occurrence, error) {
	data := GistEventData{GistID: id}
	at := row.CreatedAt
	switch name {
	case EventGistUpdated:
		data.Revision, at = row.Version, row.CommittedAt
	case EventGistCreated:
		if err := json.Unmarshal(row.ID, &data.GistID); err != nil {
			return events.Occurrence{}, err
		}
	case EventGistForked:
		if err := json.Unmarshal(row.ID, &data.ForkID); err != nil {
			return events.Occurrence{}, err
		}
	case EventGistCommented:
		if err := json.Unmarshal(row.ID, &data.CommentID); err != nil {
			return events.Occurrence{}, err
		}
	}
	if at.IsZero() || data.GistID == "" || name == EventGistUpdated && data.Revision == "" ||
		name == EventGistForked && data.ForkID == "" || name == EventGistCommented && data.CommentID <= 0 {
		return events.Occurrence{}, fmt.Errorf("incomplete GitHub record for %s", name)
	}
	return NewGistOccurrence(name, data, at), nil
}

func (s *gistEventState) pollList(ctx context.Context, c *gogithub.Client, a GistEventArgs, name string, req events.PollRequest) (events.PollResult, error) {
	path := "gists/" + a.GistID
	switch name {
	case EventGistCreated:
		path = "gists"
		if a.Username != "" {
			path = "users/" + a.Username + "/gists"
		}
	case EventGistUpdated:
		path += "/commits"
	case EventGistCommented:
		path += "/comments"
	case EventGistForked:
		path += "/forks"
	}

	// Gists and commits are newest first. Comments and forks are appended
	// instead: start at the tail and keep the last page as a hint.
	ascending := name == EventGistCommented || name == EventGistForked
	page := 1
	if ascending {
		page = max(1, s.Page)
	}
	startPage := page
	var records []events.Occurrence
	var next time.Duration
	var truncated, more bool
	revisionFound := s.Revision == ""
	const maxPages = 5
	for i := range maxPages {
		var rows []gistActivity
		resp, err := s.get(ctx, c, fmt.Sprintf("%s?per_page=100&page=%d", path, page), page, &rows)
		if err != nil {
			return events.PollResult{}, err
		}
		next = max(next, gistPollInterval(resp))
		if resp.StatusCode == http.StatusNotModified {
			return events.PollResult{State: req.State, NextPoll: next}, nil
		}
		if ascending && req.State == nil && resp.LastPage > 2 && i == 0 {
			// Include the preceding page in the baseline for same-second ties.
			page = resp.LastPage - 1
			continue
		}
		if ascending && page > 1 && len(records) == 0 && s.shifted(rows) {
			// Deletions can shift new records onto the previous page.
			if i == maxPages-1 {
				truncated = true
				s.Page, s.ETag, s.Modified = page-1, "", ""
				break
			}
			s.Page, s.ETag, s.Modified = 0, "", ""
			page--
			startPage = page
			continue
		}
		if ascending || page == 1 {
			s.remember(resp, page)
			// A full page may stay unchanged when a new page appears.
			if ascending && len(rows) == 100 {
				s.ETag, s.Modified = "", ""
			}
		}
		for _, row := range rows {
			if name == EventGistUpdated && row.Version == s.Revision && s.Revision != "" {
				revisionFound = true
				break
			}
			record, err := row.occurrence(name, a.GistID)
			if err != nil {
				return events.PollResult{}, err
			}
			records = append(records, record)
		}
		if resp.NextPage == 0 || !ascending && (req.State == nil || name == EventGistUpdated && revisionFound ||
			name == EventGistCreated && len(records) > 0 && records[len(records)-1].Timestamp.Unix() < s.At) {
			break
		}
		if i == maxPages-1 {
			more, truncated = ascending, !ascending
			break
		}
		page = resp.NextPage
	}
	if !ascending {
		slices.Reverse(records)
	}
	var result events.PollResult
	if name == EventGistUpdated {
		result = s.consumeRevisions(records, req)
		truncated = truncated || !revisionFound
	} else {
		result = s.consume(records, req)
	}
	if result.HasMore {
		// Re-read from the previous page until the batch is drained.
		s.Page, s.ETag, s.Modified = startPage, "", ""
	} else if more {
		result.HasMore = true
		s.ETag, s.Modified = "", ""
	}

	result.Truncated = result.Truncated || truncated
	result.NextPoll = next
	result.State = encodeEventState(s)
	return result, nil
}

// shifted reports whether deletions may have moved unread records onto the
// page before rows. Rows tied at an overflowed cursor second cannot be told
// apart, so backtracking over them would only stall the forward drain.
func (s *gistEventState) shifted(rows []gistActivity) bool {
	if len(rows) == 0 {
		return true
	}
	first := rows[0].CreatedAt.Unix()
	return s.At > 0 && (first > s.At || first == s.At && len(s.Seen) <= maxActivityTies)
}

// Git commit dates can run backwards. Resume by revision, not timestamp.
func (s *gistEventState) consumeRevisions(records []events.Occurrence, req events.PollRequest) events.PollResult {
	var result events.PollResult
	var floor time.Time
	if req.MaxAge > 0 {
		floor = time.Now().Add(-req.MaxAge)
	}
	for _, record := range records {
		if req.State != nil && !record.Timestamp.Before(floor) && len(result.Events) == req.MaxEvents {
			result.HasMore = true
			break
		}
		s.Revision = record.Data.(GistEventData).Revision
		if req.State == nil {
			continue
		}
		if record.Timestamp.Before(floor) {
			result.Truncated = true
			continue
		}
		result.Events = append(result.Events, record)
	}
	slices.SortStableFunc(result.Events, func(a, b events.Occurrence) int {
		return a.Timestamp.Compare(b.Timestamp)
	})
	return result
}
