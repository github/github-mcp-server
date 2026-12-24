package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
)

// Keep both ends of a comparison fixed while delivering a partial batch.
// A side-branch commit isn't a safe replacement for the previous ref tip.
type repoCommitState struct {
	repoValidator
	Base string `json:"a"`
	Head string `json:"h,omitempty"`
	Skip int    `json:"s,omitempty"`
}

type repoCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Committer struct {
			Date time.Time `json:"date"`
		} `json:"committer"`
	} `json:"commit"`
}

func (p repoPoll) commits(ctx context.Context) (events.PollResult, error) {
	var state repoCommitState
	if raw := p.request.State; raw != nil && (json.Unmarshal(raw, &state) != nil || !looksLikeSHA(state.Base) ||
		state.Skip < 0 || (state.Head == "") != (state.Skip == 0) || (state.Head != "" && !looksLikeSHA(state.Head))) {
		return events.PollResult{}, events.InvalidParams("invalid commit history cursor")
	}
	out := events.PollResult{State: p.request.State}
	if state.Head == "" {
		var tip []repoCommit
		resp, err := p.get(ctx, "/commits?per_page=1&sha="+url.QueryEscape(p.args.Ref), state.repoValidator, &tip)
		if err != nil {
			return events.PollResult{}, err
		}
		out.NextPoll = resp.interval
		if resp.status == http.StatusNotModified {
			return out, nil
		}
		if len(tip) == 0 || !looksLikeSHA(tip[0].SHA) {
			return events.PollResult{}, fmt.Errorf("missing commit SHA for watched ref")
		}
		state.Head, state.repoValidator = tip[0].SHA, resp.repoValidator
	}
	out.State = encodeEventState(repoCommitState{Base: state.Head, repoValidator: state.repoValidator})
	if state.Base == "" || state.Base == state.Head {
		return out, nil
	}

	commits, err := p.compareCommits(ctx, state, &out)
	if err != nil {
		return events.PollResult{}, err
	}
	if state.Skip > len(commits) {
		return events.PollResult{}, events.InvalidParams("invalid commit history offset")
	}
	var matches map[string]bool
	if p.event == EventFileChanged && len(commits) > 0 {
		matches, err = p.pathCommits(ctx, state.Head, &out)
		if err != nil {
			return events.PollResult{}, err
		}
	}
	for index := state.Skip; index < len(commits); index++ {
		commit := commits[index]
		if matches != nil && !matches[commit.SHA] {
			continue
		}
		at := commit.Commit.Committer.Date.UTC()
		if p.request.MaxAge > 0 && at.Before(p.now.Add(-p.request.MaxAge)) {
			out.Truncated = true
			continue
		}
		if len(out.Events) == p.request.MaxEvents {
			state.Skip = index
			out.State, out.HasMore = encodeEventState(state), true
			break
		}
		out.Events = append(out.Events, events.Occurrence{
			EventID: p.event + ":" + commit.SHA, Name: p.event, Timestamp: at,
			Data: RepositoryEventData{SHA: commit.SHA},
		})
	}
	return out, nil
}

// A merge may put newly reachable commits *after* the old tip in
// /commits. Compare returns the set difference, oldest first.
func (p repoPoll) compareCommits(ctx context.Context, state repoCommitState, out *events.PollResult) ([]repoCommit, error) {
	var commits []repoCommit
	for page := 1; page <= 3; page++ {
		var comparison struct {
			Status  string       `json:"status"`
			Commits []repoCommit `json:"commits"`
		}
		path := "/compare/" + state.Base + "..." + state.Head + "?per_page=100&page=" + strconv.Itoa(page)
		resp, err := p.get(ctx, path, repoValidator{}, &comparison)
		if err != nil {
			if resp.status == http.StatusNotFound && state.Skip == 0 {
				// The ref was just read, but an unrelated history may
				// have no merge base. Resume at the new tip, not its past.
				out.Truncated = true
				return nil, nil
			}
			return nil, err
		}
		out.NextPoll = max(out.NextPoll, resp.interval)
		if comparison.Status != "ahead" {
			out.Truncated = true
		}
		commits = append(commits, comparison.Commits...)
		if resp.nextPage == 0 {
			return commits, nil
		}
	}
	out.Truncated = true
	return commits, nil
}

// Compare's file list describes the whole diff, not individual commits.
// Intersect the comparison with path history pinned to the same head.
func (p repoPoll) pathCommits(ctx context.Context, head string, out *events.PollResult) (map[string]bool, error) {
	matches := make(map[string]bool)
	params := url.Values{"sha": {head}, "path": {p.args.Path}, "per_page": {"100"}}
	for page := 1; page <= 3; page++ {
		params.Set("page", strconv.Itoa(page))
		var items []repoCommit
		resp, err := p.get(ctx, "/commits?"+params.Encode(), repoValidator{}, &items)
		if err != nil {
			return nil, err
		}
		out.NextPoll = max(out.NextPoll, resp.interval)
		for _, item := range items {
			matches[item.SHA] = true
		}
		if resp.nextPage == 0 {
			return matches, nil
		}
	}
	out.Truncated = true
	return matches, nil
}
