package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	ghcontext "github.com/github/github-mcp-server/v2/pkg/context"
	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/shurcooL/githubv4"
)

func init() {
	registerEventArea(eventArea{
		definitions: []eventDefinition{
			{contract: ProjectsV2LifecycleChangedContract, reader: "projects_get"},
			{contract: ProjectsV2ItemChangedContract, reader: "projects_get"},
			{contract: ProjectsV2StatusUpdateChangedContract, reader: "projects_get"},
		},
		graphQL: graphQLProjectsBackends,
	})
}

// graphQLProjectsBackends serves the Projects v2 events by reading the GraphQL
// API with the caller's own client, which is where Projects v2 data is
// available.
func graphQLProjectsBackends(client func(ctx context.Context) (*githubv4.Client, error)) EventBackends {
	return newProjectsEventSource(func(ctx context.Context) (projectsReader, error) {
		c, err := client(ctx)
		if err != nil {
			return nil, fmt.Errorf("creating GitHub GraphQL client: %w", err)
		}
		if c == nil {
			return nil, errors.New("no GitHub GraphQL client is available")
		}
		return gqlProjectsReader{client: c}, nil
	}, defaultProjectTrackers, time.Now).backends()
}

// defaultProjectTrackers is shared by every connection of the process: an HTTP
// deployment builds a server per request, and a poll must find what the last
// one read.
var defaultProjectTrackers = newProjectTrackers()

// projectsEventSource serves the three Projects v2 events from shared project
// trackers, so that the events, and any number of subscriptions to a project,
// cost one read of the project.
type projectsEventSource struct {
	reader   func(ctx context.Context) (projectsReader, error)
	trackers *projectTrackers
	now      func() time.Time
}

func newProjectsEventSource(reader func(ctx context.Context) (projectsReader, error), trackers *projectTrackers, now func() time.Time) *projectsEventSource {
	return &projectsEventSource{reader: reader, trackers: trackers, now: now}
}

func (s *projectsEventSource) backends() EventBackends {
	backend := func(event string) events.Backend {
		return events.Backend{Poller: events.TypedPoller[ProjectsV2Args](func(ctx context.Context, args ProjectsV2Args, req events.PollRequest) (events.PollResult, error) {
			return s.poll(ctx, event, args, req)
		})}
	}
	return EventBackends{
		EventProjectsV2LifecycleChanged:    backend(EventProjectsV2LifecycleChanged),
		EventProjectsV2ItemChanged:         backend(EventProjectsV2ItemChanged),
		EventProjectsV2StatusUpdateChanged: backend(EventProjectsV2StatusUpdateChanged),
	}
}

// projectsState is the position of a Projects v2 subscription: the tracker it
// was read from and how far into that tracker's log it has read.
type projectsState struct {
	Epoch string `json:"e"`
	Seq   uint64 `json:"s"`
}

func (s *projectsEventSource) poll(ctx context.Context, event string, args ProjectsV2Args, req events.PollRequest) (events.PollResult, error) {
	reader, err := s.reader(ctx)
	if err != nil {
		return events.PollResult{}, err
	}

	var state projectsState
	if req.State != nil {
		if err := json.Unmarshal(req.State, &state); err != nil {
			return events.PollResult{}, events.InvalidParams("cursor does not match this project")
		}
	}

	now := s.now()
	t := s.trackers.get(projectTrackerKey{credential: projectsCredentialOf(ctx, reader), owner: args.Owner, number: args.ProjectNumber}, now)
	t.mu.Lock()
	defer t.mu.Unlock()

	if err := t.sync(ctx, reader, args, now, event != EventProjectsV2StatusUpdateChanged); err != nil {
		return events.PollResult{}, err
	}
	// next is the pace this source chooses to bound what its reads cost, not an
	// interval GitHub asked for, so a backlog in the log is drained at once.
	next := max(projectsPollInterval, t.nextRefresh.Sub(now))

	// A new subscription starts from now, whether or not the project exists
	// yet: creation of a project that is not there is reported when it is.
	if req.State == nil {
		return events.PollResult{State: encodeEventState(projectsState{Epoch: t.epoch, Seq: t.seq}), NextPoll: next, Paced: true}, nil
	}
	// A project that went away is reported once, to the subscriptions that have
	// an event for it, and is not found from then on.
	if t.gone && (event != EventProjectsV2LifecycleChanged || (state.Epoch == t.epoch && state.Seq >= t.goneSeq)) {
		return events.PollResult{}, events.NotFound("subscription", "project not found or not accessible")
	}
	if state.Epoch != t.epoch {
		return events.PollResult{
			State:     encodeEventState(projectsState{Epoch: t.epoch, Seq: t.seq}),
			Truncated: true,
			NextPoll:  next,
			Paced:     true,
		}, nil
	}
	if state.Seq > t.seq {
		return events.PollResult{}, events.InvalidParams("cursor does not match this project")
	}

	var floor time.Time
	if req.MaxAge > 0 {
		floor = now.Add(-req.MaxAge)
	}
	collected := t.collect(event, state.Seq, req.MaxEvents, floor)
	return events.PollResult{
		Events:    collected.events,
		State:     encodeEventState(projectsState{Epoch: t.epoch, Seq: collected.seq}),
		Truncated: collected.truncated,
		HasMore:   collected.hasMore,
		NextPoll:  next,
		Paced:     true,
	}, nil
}

// projectsCredentialOf identifies who a poll is made as, without keeping a
// token. A request that carries one is identified by a digest of it. Those that
// do not, stdio and embedders, read with one fixed client, which identifies
// them: two such clients never share what they read.
func projectsCredentialOf(ctx context.Context, reader projectsReader) projectsCredential {
	if info, ok := ghcontext.GetTokenInfo(ctx); ok && info != nil && info.Token != "" {
		sum := sha256.Sum256([]byte(info.Token))
		return projectsCredential{token: hex.EncodeToString(sum[:8])}
	}
	if fixed, ok := reader.(interface{ graphQLClient() *githubv4.Client }); ok {
		return projectsCredential{client: fixed.graphQLClient()}
	}
	return projectsCredential{}
}
