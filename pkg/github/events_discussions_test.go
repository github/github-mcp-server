package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiscussionAndGistEventReaders(t *testing.T) {
	t.Parallel()
	_, client := newFakeGitHub(t)
	tools := []string{"discussions", "gists", "stargazers"}
	var names []string
	for _, def := range slices.Concat(discussionEventDefinitions, gistEventDefinitions) {
		names = append(names, def.contract.Definition.Name)
	}
	off := newEventsServer(t, client, eventsServerOptions{toolsets: tools, tune: onlyEvents(client, nil, names...)})
	assert.False(t, advertisesEvents(off))
	on := newEventsServer(t, client, eventsServerOptions{toolsets: tools, flags: []string{FeatureFlagEvents}, tune: onlyEvents(client, func(_ *MCPServerConfig, b *inventory.Builder) {
		b.WithReadOnly(true).WithExcludeTools([]string{"get_discussion", "list_gists"})
	}, names...)})
	assert.ElementsMatch(t, []string{EventDiscussionCreated, EventDiscussionCommentCreated, EventDiscussionCommentEdited, EventDiscussionCommentDeleted,
		EventGistUpdated, EventGistStarred, EventGistForked, EventGistCommented}, listedEvents(t, on))
	withoutStars := newEventsServer(t, client, eventsServerOptions{toolsets: []string{"gists"}, flags: []string{FeatureFlagEvents}, tune: onlyEvents(client, nil, names...)})
	listed := listedEvents(t, withoutStars)
	assert.Contains(t, listed, EventGistUpdated)
	assert.NotContains(t, listed, EventGistStarred, "get_gist does not expose star status")
}

func TestDiscussionAndGistEventArguments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, args string
	}{
		{EventDiscussionCreated, `{"owner":"o","repo":"r","discussion_number":1}`},
		{EventDiscussionClosed, `{"owner":"o","repo":"r","discussion_number":2147483648}`},
		{EventDiscussionCommentEdited, `{"owner":"o","repo":"r","discussion_number":0}`},
		{EventGistCreated, `{"username":"../other"}`},
		{EventGistUpdated, `{"gist_id":"ab/comments"}`},
		{EventGistStarred, `{"gist_id":""}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, def := range slices.Concat(discussionEventDefinitions, gistEventDefinitions) {
				if def.contract.Definition.Name == tc.name {
					_, err := def.contract.Subscribe(json.RawMessage(tc.args))
					require.Error(t, err)
					return
				}
			}
			t.Fatal("event not registered")
		})
	}
}

func TestDiscussionDeliverySubjects(t *testing.T) {
	t.Parallel()
	assert.Contains(t, ForwardedWebhookEvents, "discussion")
	assert.Contains(t, ForwardedWebhookEvents, "discussion_comment")
	for _, def := range gistEventDefinitions {
		assert.NotContains(t, registeredForwarding.targets, def.contract.Definition.Name)
	}
	for _, tc := range []struct {
		event, body, want string
	}{
		{"discussion", `{"action":"created","discussion":{"number":7}}`, "discussion:created"},
		{"discussion", `{"action":"transferred","discussion":{"number":7}}`, "discussion:7"},
		{"discussion_comment", `{"action":"created","discussion":{"number":7}}`, "discussion_comment:7"},
		{"other", `{"action":"edited","discussion":{"number":7}}`, ""},
		{"discussion", `{"action":"edited","discussion":{"number":0}}`, ""},
		{"discussion_comment", `not json`, ""},
	} {
		got := discussionDeliverySubjects(webhookforward.Delivery{Event: tc.event, Body: []byte(tc.body)})
		if tc.want == "" {
			assert.Empty(t, got)
		} else {
			assert.Equal(t, []string{tc.want}, got)
		}
	}
}

func discussionRegistry(t *testing.T, forwarding *EventForwarding, response func(string) string) *events.Registry {
	t.Helper()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Query string }
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		assert.NotContains(t, request.Query, "body")
		_, _ = fmt.Fprint(w, response(request.Query))
	}))
	t.Cleanup(api.Close)
	c := githubv4.NewEnterpriseClient(api.URL, api.Client())
	backends := GraphQLEventBackends(func(context.Context) (*githubv4.Client, error) { return c, nil })
	if forwarding != nil {
		backends = forwarding.Wrap(backends)
	}
	reg, err := NewEventsRegistry(backends, EventAccess{ToolConfigured: func(string) bool { return true }})
	require.NoError(t, err)
	return reg
}

func TestDiscussionTransitions(t *testing.T) {
	t.Parallel()
	const open = `{"data":{"repository":{"discussion":{"id":"D","repository":{"id":"R"},"updatedAt":"2026-01-01T00:00:01Z","answer":null,"answerChosenAt":null,"closedAt":null,"lastEditedAt":null,"closed":false,"locked":false,"category":{"id":"A"},"labels":{"totalCount":0,"nodes":[]}}}}}`
	const closed = `{"data":{"repository":{"discussion":{"id":"D","repository":{"id":"R"},"updatedAt":"2026-01-01T00:00:05Z","answer":{"id":"C"},"answerChosenAt":"2026-01-01T00:00:04Z","closedAt":"2026-01-01T00:00:03Z","lastEditedAt":"2026-01-01T00:00:02Z","closed":true,"locked":true,"category":{"id":"B"},"labels":{"totalCount":1,"nodes":[{"id":"L"}]}}}}}`
	for _, tc := range []struct {
		name    string
		reverse bool
		second  int
	}{
		{EventDiscussionEdited, false, 2},
		{EventDiscussionAnswered, false, 4},
		{EventDiscussionUnanswered, true, 1},
		{EventDiscussionClosed, false, 3},
		{EventDiscussionReopened, true, 1},
		{EventDiscussionCategoryChanged, false, 5},
		{EventDiscussionLabeled, false, 5},
		{EventDiscussionUnlabeled, true, 1},
		{EventDiscussionLocked, false, 5},
		{EventDiscussionUnlocked, true, 1},
		{EventDiscussionTransferred, false, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			link := &fakeLink{}
			link.set(true, 1)
			ef := newEventForwarding(link)
			reg := discussionRegistry(t, ef, func(query string) string {
				initial := calls.Add(1) == 1
				if strings.Contains(query, "node(id:") {
					return `{"data":{"node":{"id":"D","repository":{"id":"R2"},"updatedAt":"2026-01-01T00:00:06Z"}}}`
				}
				if initial != tc.reverse {
					return open
				}
				return closed
			})
			sub := subscribe(t, reg, tc.name, map[string]any{"owner": "o", "repo": "r", "discussion_number": 7})
			ef.onDelivery("o", "r", webhookforward.Delivery{Event: "discussion", Body: []byte(`{"discussion":{"number":8},"action":"edited"}`)})
			assert.Empty(t, sub.poll(0, 0).Events)
			assert.Equal(t, int32(1), calls.Load())
			ef.onDelivery("o", "r", webhookforward.Delivery{Event: "discussion", Body: []byte(`{"discussion":{"number":7},"action":"edited"}`)})
			out := sub.poll(0, 0)
			require.Len(t, out.Events, 1)
			assert.Equal(t, tc.second, out.Events[0].Timestamp.Second())
			assert.Equal(t, DiscussionEventData{DiscussionNumber: 7, DiscussionID: "D"}, out.Events[0].Data)
			link.set(false, 0)
			assert.Empty(t, sub.poll(0, 0).Events)
		})
	}
}

func TestDiscussionActivity(t *testing.T) {
	t.Parallel()
	for _, name := range []string{EventDiscussionCreated, EventDiscussionCommentCreated, EventDiscussionCommentEdited, EventDiscussionCommentDeleted} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			link := &fakeLink{}
			link.set(true, 1)
			ef := newEventForwarding(link)
			reg := discussionRegistry(t, ef, func(query string) string {
				initial := calls.Add(1) == 1
				if strings.Contains(query, "discussions(") {
					nodes := `[]`
					if !initial {
						nodes = `[{"number":7,"id":"D","createdAt":"2026-01-01T00:00:01Z"}]`
					}
					return `{"data":{"repository":{"id":"R","discussions":{"nodes":` + nodes + `}}}}`
				}
				assert.Contains(t, query, "deletedAt")
				nodes := `[]`
				if !initial {
					nodes = `[{"id":"C","createdAt":"2026-01-01T00:00:01Z","lastEditedAt":"2026-01-01T00:00:02Z","deletedAt":"2026-01-01T00:00:03Z","replies":{"nodes":[{"id":"reply","createdAt":"2026-01-01T00:00:01Z","lastEditedAt":null,"deletedAt":null}]}}]`
				}
				return `{"data":{"repository":{"discussion":{"id":"D","comments":{"nodes":` + nodes + `}}}}}`
			})
			args := map[string]any{"owner": "o", "repo": "r"}
			hook := "discussion"
			if name != EventDiscussionCreated {
				args["discussion_number"] = 7
				hook = "discussion_comment"
			}
			sub := subscribe(t, reg, name, args)
			ef.onDelivery("o", "r", webhookforward.Delivery{Event: hook, Body: []byte(`{"action":"created","discussion":{"number":7}}`)})
			out := sub.poll(1, 0)
			require.Len(t, out.Events, 1)
			assert.Equal(t, name == EventDiscussionCommentCreated, out.HasMore)
			if out.HasMore {
				next := sub.poll(1, 0)
				require.Len(t, next.Events, 1)
				assert.Equal(t, "reply", next.Events[0].Data.(DiscussionEventData).CommentID)
			}
			link.set(false, 0)
			assert.Empty(t, sub.poll(1, 0).Events)
		})
	}
}

func TestDiscussionMissingIsNotDeletion(t *testing.T) {
	t.Parallel()
	reg := discussionRegistry(t, nil, func(string) string {
		return `{"data":{"repository":{"discussion":null}},"errors":[{"message":"Could not resolve to a Discussion with the number of 7."}]}`
	})
	sub := eventsSubscription{t: t, reg: reg, name: EventDiscussionClosed, args: map[string]any{"owner": "o", "repo": "r", "discussion_number": 7}}
	_, err := sub.pollErr(1, time.Minute)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code)
}

func TestDiscussionAuthenticationFailures(t *testing.T) {
	t.Parallel()
	for _, message := range []string{"401 Unauthorized", "Bad credentials"} {
		reg := discussionRegistry(t, nil, func(string) string {
			return fmt.Sprintf(`{"errors":[{"message":%q}]}`, message)
		})
		sub := eventsSubscription{t: t, reg: reg, name: EventDiscussionCreated, args: map[string]any{"owner": "o", "repo": "r"}}
		_, err := sub.pollErr(1, 0)
		code, _ := rpcCode(t, err)
		assert.Equal(t, int64(events.CodeForbidden), code)
	}
}

func TestDiscussionConcurrentPollsReadIndependently(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	reg := discussionRegistry(t, nil, func(string) string {
		if calls.Add(1) == 1 {
			close(started)
			<-release
			return `{"data":{"repository":{"id":"R","discussions":{"nodes":[]}}}}`
		}
		return `{"data":{"repository":{"id":"R","discussions":{"nodes":[{"number":7,"id":"D","createdAt":"2026-01-01T00:00:01Z"}]}}}}`
	})
	defer close(release)
	params := events.PollParams{Name: EventDiscussionCreated, Arguments: json.RawMessage(`{"owner":"o","repo":"r"}`)}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := reg.Poll(ctx, params)
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("first poll ended before the read: %v", err)
	}
	out, err := reg.Poll(t.Context(), params)
	require.NoError(t, err)
	cancel()
	require.Error(t, <-done)
	assert.Equal(t, int32(2), calls.Load())
	params.Cursor = &out.Cursor
	next, err := reg.Poll(t.Context(), params)
	require.NoError(t, err)
	assert.Empty(t, next.Events)
}

func TestDiscussionTransitionReplay(t *testing.T) {
	t.Parallel()
	args := DiscussionEventArgs{DiscussionNumber: 7}
	s := discussionSnapshot{state: discussionState{ID: "D", Repository: "R", Category: "A"}, updated: eventsTestEpoch}
	poll := func(state json.RawMessage) events.PollResult {
		out, err := s.transition(EventDiscussionCategoryChanged, args, events.PollRequest{State: state})
		require.NoError(t, err)
		return out
	}
	start := poll(nil)
	s.state.Category = "B"
	first := poll(start.State)
	require.Len(t, first.Events, 1)
	s.updated = s.updated.Add(time.Hour)
	s.state.Locked = true
	assert.Equal(t, ids(first.Events), ids(poll(start.State).Events))
	s.state.Category = "C"
	assert.NotEqual(t, ids(first.Events), ids(poll(start.State).Events))
	s.state.Category = "A"
	back := poll(first.State)
	s.state.Category = "B"
	assert.NotEqual(t, ids(first.Events), ids(poll(back.State).Events))
}
