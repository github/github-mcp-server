package github

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
)

// These endpoints describe current state rather than a log. Keep only the
// identifiers and fingerprints needed to compare consecutive observations.
type repoSnapshot struct {
	repoValidator
	Observed int64            `json:"t"`
	ID       int64            `json:"i,omitempty"`
	Value    string           `json:"v,omitempty"`
	Releases map[int64]string `json:"r,omitempty"`
	Partial  bool             `json:"p,omitempty"`
	Members  []int64          `json:"u,omitempty"`
	Resume   int64            `json:"a,omitempty"`
	Revision string           `json:"b,omitempty"`
	BatchAt  int64            `json:"s,omitempty"`
}

func (p repoPoll) snapshot(ctx context.Context) (events.PollResult, error) {
	var prev repoSnapshot
	if raw := p.request.State; raw != nil && (json.Unmarshal(raw, &prev) != nil || prev.Observed <= 0 || prev.Resume < 0) {
		return events.PollResult{}, events.InvalidParams("invalid repository snapshot cursor")
	}
	var next repoSnapshot
	var resp repoResponse
	var err error
	var changes []RepositoryEventData
	var truncated bool
	switch p.event {
	case EventReleaseCreated, EventReleasePublished, EventReleaseEdited, EventReleaseDeleted:
		resp, changes, truncated, err = p.releaseChanges(ctx, prev, &next)
	case EventCollaboratorAdded, EventCollaboratorRemoved:
		resp, changes, err = p.collaboratorChanges(ctx, prev, &next)
	default:
		var data *RepositoryEventData
		resp, data, err = p.resourceChange(ctx, prev, &next)
		if data != nil {
			changes = append(changes, *data)
		}
	}
	if err != nil {
		return events.PollResult{}, err
	}
	out := events.PollResult{NextPoll: resp.interval, State: p.request.State}
	if resp.status == http.StatusNotModified {
		return out, nil
	}
	next.repoValidator = resp.repoValidator
	next.Observed = p.now.UnixNano()
	if p.event == EventRepositoryCreated && !resp.date.IsZero() {
		next.Observed = resp.date.UnixNano()
	}
	out.State = encodeEventState(next)
	if p.request.State == nil {
		return out, nil
	}

	// Keep comparing against the original snapshot until the last batch.
	// Any concurrent change during that walk may have moved behind Resume.
	revision := repoFingerprint(next.Releases, next.Members)
	out.Truncated = truncated || (prev.Resume != 0 && prev.Revision != revision)
	at := p.now
	if prev.Resume != 0 && prev.Revision == revision {
		at = time.Unix(0, prev.BatchAt).UTC()
		if p.request.MaxAge > 0 && at.Before(p.now.Add(-p.request.MaxAge)) {
			out.Truncated = true
			return out, nil
		}
	}
	for _, data := range changes {
		id := max(data.ReleaseID, data.UserID)
		if prev.Resume != 0 && id <= prev.Resume {
			continue
		}
		if len(out.Events) == p.request.MaxEvents {
			out.HasMore = true
			prev.repoValidator = repoValidator{}
			prev.Revision = revision
			prev.BatchAt = at.UnixNano()
			out.State = encodeEventState(prev)
			break
		}
		// There is no delivery ID or reliable change time in a snapshot.
		// Tie the ID to the previous observation so retries deduplicate
		// without losing a subsequent repetition of the same transition.
		out.Events = append(out.Events, events.Occurrence{
			Name: p.event, Timestamp: at, Data: data,
			EventID: p.event + ":" + repoFingerprint(p.args, prev.Observed, data),
		})
		prev.Resume = id
	}
	return out, nil
}

func repoFingerprint(values ...any) string {
	sum := sha256.Sum256(encodeEventState(values))
	return fmt.Sprintf("%x", sum[:8])
}

func (p repoPoll) resourceChange(ctx context.Context, prev repoSnapshot, next *repoSnapshot) (repoResponse, *RepositoryEventData, error) {
	if p.event == EventRefChanged {
		parts := strings.Split(strings.TrimPrefix(p.args.Ref, "refs/"), "/")
		for i := range parts {
			parts[i] = url.PathEscape(parts[i])
		}
		var ref struct {
			Object struct {
				SHA string `json:"sha"`
			} `json:"object"`
		}
		resp, err := p.get(ctx, "/git/ref/"+strings.Join(parts, "/"), prev.repoValidator, &ref)
		if err != nil || resp.status == http.StatusNotModified {
			return resp, nil, err
		}
		next.Value = ref.Object.SHA
		if next.Value == "" {
			return resp, nil, fmt.Errorf("git reference has no object SHA")
		}
		if next.Value == prev.Value {
			return resp, nil, nil
		}
		return resp, &RepositoryEventData{Ref: p.args.Ref, Before: prev.Value, SHA: next.Value}, nil
	}
	var repo struct {
		ID         int64     `json:"id"`
		Name       string    `json:"name"`
		CreatedAt  time.Time `json:"created_at"`
		Archived   bool      `json:"archived"`
		Visibility string    `json:"visibility"`
		Stars      int       `json:"stargazers_count"`
		Owner      struct {
			ID    int64  `json:"id"`
			Login string `json:"login"`
		} `json:"owner"`
	}
	resp, err := p.get(ctx, "", prev.repoValidator, &repo)
	if p.event == EventRepositoryCreated && resp.status == http.StatusNotFound {
		// Missing and inaccessible are indistinguishable. Only a resource
		// created after this observation can satisfy a creation watch.
		return resp, nil, nil
	}
	if err != nil || resp.status == http.StatusNotModified {
		return resp, nil, err
	}
	if repo.ID <= 0 {
		return resp, nil, fmt.Errorf("repository response has no ID")
	}
	next.ID = repo.ID
	data := &RepositoryEventData{RepositoryID: repo.ID}
	if p.event == EventRepositoryCreated {
		if repo.ID != prev.ID && repo.CreatedAt.Unix() > time.Unix(0, prev.Observed).Unix() {
			return resp, data, nil
		}
		return resp, nil, nil
	}
	if prev.ID != 0 && repo.ID != prev.ID {
		return resp, nil, events.NotFound("subscription", "the watched repository was replaced")
	}
	switch p.event {
	case EventRepositoryArchived, EventRepositoryUnarchived:
		next.Value = strconv.FormatBool(repo.Archived)
		if repo.Archived != (p.event == EventRepositoryArchived) {
			return resp, nil, nil
		}
	case EventRepositoryRenamed:
		next.Value, data.Repo = repo.Name, repo.Name
	case EventRepositoryTransferred:
		next.Value, data.Owner = strconv.FormatInt(repo.Owner.ID, 10), repo.Owner.Login
	case EventRepositoryVisibilityChanged:
		next.Value, data.Visibility = repo.Visibility, repo.Visibility
	case EventStarRemoved:
		next.Value = strconv.Itoa(repo.Stars)
		if prev.ID == 0 {
			return resp, nil, nil
		}
		before, err := strconv.Atoi(prev.Value)
		if err != nil || before < 0 {
			return resp, nil, events.InvalidParams("invalid star count cursor")
		}
		if before <= repo.Stars {
			return resp, nil, nil
		}
		data = &RepositoryEventData{Count: before - repo.Stars}
	default:
		return resp, nil, fmt.Errorf("unrecognized repository event %q", p.event)
	}
	if next.Value == prev.Value {
		return resp, nil, nil
	}
	return resp, data, nil
}

func (p repoPoll) collaboratorChanges(ctx context.Context, prev repoSnapshot, next *repoSnapshot) (repoResponse, []RepositoryEventData, error) {
	var members []struct {
		ID int64 `json:"id"`
	}
	resp, err := p.get(ctx, "/collaborators?affiliation=direct&per_page=100", prev.repoValidator, &members)
	if err != nil || resp.status == http.StatusNotModified {
		return resp, nil, err
	}
	if resp.nextPage != 0 {
		// Never interpret a page boundary as a removal.
		return resp, nil, events.ResourceExhausted("too many direct collaborators for a snapshot", "directCollaborators", 100)
	}
	for _, member := range members {
		next.Members = append(next.Members, member.ID)
	}
	slices.Sort(next.Members)
	from, to := prev.Members, next.Members
	if p.event == EventCollaboratorRemoved {
		from, to = to, from
	}
	var changes []RepositoryEventData
	for _, id := range to {
		if !slices.Contains(from, id) {
			changes = append(changes, RepositoryEventData{UserID: id})
		}
	}
	return resp, changes, nil
}

type observedRelease struct {
	ID         int64  `json:"id"`
	Draft      bool   `json:"draft"`
	Tag        string `json:"tag_name"`
	Target     string `json:"target_commitish"`
	Name       string `json:"name"`
	Body       string `json:"body"`
	Prerelease bool   `json:"prerelease"`
}

func (p repoPoll) releaseChanges(ctx context.Context, prev repoSnapshot, next *repoSnapshot) (repoResponse, []RepositoryEventData, bool, error) {
	var releases []observedRelease
	var resp repoResponse
	var err error
	if p.args.ReleaseID == 0 {
		resp, err = p.get(ctx, "/releases?per_page=30", prev.repoValidator, &releases)
	} else {
		var release observedRelease
		resp, err = p.get(ctx, "/releases/"+strconv.FormatInt(p.args.ReleaseID, 10), prev.repoValidator, &release)
		// A missing repository is not a deleted release. Verify continued
		// access to the list before reporting the disappearance.
		if resp.status == http.StatusNotFound && p.event == EventReleaseDeleted && p.request.State != nil {
			var list repoResponse
			list, err = p.get(ctx, "/releases?per_page=1", repoValidator{}, nil)
			resp.interval = max(resp.interval, list.interval)
		} else {
			releases = append(releases, release)
		}
	}
	if err != nil || resp.status == http.StatusNotModified {
		return resp, nil, false, err
	}
	next.Partial = resp.nextPage != 0
	next.Releases = make(map[int64]string, len(releases))
	for _, r := range releases {
		state := "p"
		if r.Draft {
			state = "d"
		}
		next.Releases[r.ID] = state + repoFingerprint(r.Tag, r.Target, r.Name, r.Body, r.Prerelease)
	}
	var changes []RepositoryEventData
	var truncated bool
	ids := next.Releases
	if p.event == EventReleaseDeleted {
		ids = prev.Releases
	}
	var newest int64
	for id := range prev.Releases {
		newest = max(newest, id)
	}
	confirmations := 3
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		old, current := prev.Releases[id], next.Releases[id]
		var changed bool
		switch p.event {
		case EventReleaseCreated:
			changed = old == ""
		case EventReleasePublished:
			changed = strings.HasPrefix(current, "p") && !strings.HasPrefix(old, "p")
		case EventReleaseEdited:
			changed = len(old) > 0 && old[1:] != current[1:]
		case EventReleaseDeleted:
			if current == "" && next.Partial {
				// Distinguish deletion from rolling off the page. Keep
				// the number of extra API requests bounded even on churn.
				if confirmations == 0 {
					truncated = true
					continue
				}
				confirmations--
				check, err := p.get(ctx, "/releases/"+strconv.FormatInt(id, 10), repoValidator{}, nil)
				resp.interval = max(resp.interval, check.interval)
				if check.status != http.StatusNotFound {
					if err != nil {
						return resp, nil, false, err
					}
					continue
				}
			}
			changed = current == ""
		}
		if changed && old == "" && prev.Partial && id < newest {
			// An older release entering the window is not a creation.
			truncated = true
			continue
		}
		if changed {
			changes = append(changes, RepositoryEventData{ReleaseID: id})
		}
	}
	return resp, changes, truncated, nil
}
