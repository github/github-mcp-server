package github

import (
	"context"
	"encoding/base64"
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
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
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
	assert.ElementsMatch(t, []string{EventGistCreated, EventGistUpdated, EventGistForked, EventGistCommented}, listedEvents(t, withoutStars),
		"star status needs list_starred_gists from the stargazers toolset")

	allowing := func(tools ...string) []string {
		return listedEvents(t, newEventsServer(t, client, eventsServerOptions{toolsets: []string{}, flags: []string{FeatureFlagEvents}, tune: onlyEvents(client, func(_ *MCPServerConfig, b *inventory.Builder) {
			b.WithTools(tools)
		}, names...)}))
	}
	assert.Empty(t, allowing("get_gist"), "get_gist reads no revision, fork, comment or star list")
	for reader, event := range map[string]string{
		"list_gist_commits":  EventGistUpdated,
		"list_gist_forks":    EventGistForked,
		"list_gist_comments": EventGistCommented,
		"list_starred_gists": EventGistStarred,
	} {
		assert.Equalf(t, []string{event}, allowing("get_gist", reader), "allowing %s", reader)
		withoutReader := newEventsServer(t, client, eventsServerOptions{toolsets: []string{"gists", "stargazers"}, flags: []string{FeatureFlagEvents}, tune: onlyEvents(client, func(_ *MCPServerConfig, b *inventory.Builder) {
			b.WithExcludeTools([]string{reader})
		}, names...)})
		listed := listedEvents(t, withoutReader)
		assert.NotContainsf(t, listed, event, "excluding %s", reader)
		assert.Lenf(t, listed, len(gistEventDefinitions)-1, "excluding %s withholds only %s", reader, event)
	}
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
	const closed = `{"data":{"repository":{"discussion":{"id":"D","repository":{"id":"R2"},"updatedAt":"2026-01-01T00:00:05Z","answer":{"id":"C"},"answerChosenAt":"2026-01-01T00:00:04Z","closedAt":"2026-01-01T00:00:03Z","lastEditedAt":"2026-01-01T00:00:02Z","closed":true,"locked":true,"category":{"id":"B"},"labels":{"totalCount":1,"nodes":[{"id":"L"}]}}}}}`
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
		{EventDiscussionTransferred, false, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			link := &fakeLink{}
			link.set(true, 1)
			ef := newEventForwarding(link)
			reg := discussionRegistry(t, ef, func(string) string {
				initial := calls.Add(1) == 1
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
						nodes = `[{"number":7,"id":"D","createdAt":"2099-01-01T00:00:01Z"}]`
					}
					return `{"data":{"repository":{"id":"R","discussions":{"nodes":` + nodes + `}}}}`
				}
				assert.Contains(t, query, "deletedAt")
				nodes := `[]`
				if !initial {
					nodes = `[{"id":"C","createdAt":"2099-01-01T00:00:01Z","lastEditedAt":"2099-01-01T00:00:02Z","deletedAt":"2099-01-01T00:00:03Z","replies":{"nodes":[{"id":"reply","createdAt":"2099-01-01T00:00:01Z","lastEditedAt":null,"deletedAt":null}]}}]`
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

func TestDiscussionParamHeaders(t *testing.T) {
	t.Parallel()
	args := json.RawMessage(`{"owner":"o","repo":"r","discussion_number":7}`)
	for _, def := range discussionEventDefinitions {
		name := def.contract.Definition.Name
		for _, header := range []string{"Mcp-Param-Owner", "Mcp-Param-Repo"} {
			h := http.Header{}
			h.Set(header, "other")
			assert.Error(t, ValidateEventParamHeaders(h, name, args), "%s %s", name, header)
		}
		h := http.Header{}
		h.Set("Mcp-Param-Owner", "o")
		h.Set("Mcp-Param-Repo", "r")
		assert.NoError(t, ValidateEventParamHeaders(h, name, args), name)
	}
}

func editDiscussionCursor(t *testing.T, cursor string, edit func(state map[string]any)) *string {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	require.NoError(t, err)
	var env map[string]any
	require.NoError(t, json.Unmarshal(raw, &env))
	edit(env["s"].(map[string]any))
	raw, err = json.Marshal(env)
	require.NoError(t, err)
	out := base64.RawURLEncoding.EncodeToString(raw)
	return &out
}

// TestDiscussionTransferReadsOnlyByNumber covers a transfer poll: it reads the
// discussion only by its number in the subscribed repository, so no cursor can
// direct a read elsewhere, and cursors hold no related node ID in the clear.
func TestDiscussionTransferReadsOnlyByNumber(t *testing.T) {
	t.Parallel()
	const found = `{"data":{"repository":{"discussion":{"id":"D","repository":{"id":"SOURCE"},"updatedAt":"2026-01-01T00:00:01Z","answer":{"id":"ANSWER"},"answerChosenAt":"2026-01-01T00:00:01Z","closedAt":null,"lastEditedAt":null,"closed":false,"locked":false,"category":{"id":"CATEGORY"},"labels":{"totalCount":0,"nodes":[]}}}}}`
	const missing = `{"data":{"repository":{"discussion":null}},"errors":[{"message":"Could not resolve to a Discussion with the number of 7."}]}`
	var moved, gone atomic.Bool
	reg := discussionRegistry(t, nil, func(query string) string {
		assert.NotContains(t, query, "node(", "only the lookup by number is read")
		switch {
		case gone.Load():
			return missing
		case moved.Load():
			return strings.Replace(found, `"id":"SOURCE"`, `"id":"DESTINATION"`, 1)
		}
		return found
	})
	cursorText := func(cursor string) string {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		require.NoError(t, err)
		return string(raw)
	}
	args := map[string]any{"owner": "o", "repo": "r", "discussion_number": 7}
	for _, name := range []string{EventDiscussionAnswered, EventDiscussionCategoryChanged} {
		sub := subscribe(t, reg, name, args)
		for _, id := range []string{"SOURCE", "ANSWER", "CATEGORY"} {
			assert.NotContainsf(t, cursorText(*sub.cursor), id, "%s cursor", name)
		}
	}

	sub := subscribe(t, reg, EventDiscussionTransferred, args)
	start := *sub.cursor
	sub.cursor = editDiscussionCursor(t, start, func(s map[string]any) { s["i"] = "OTHER" })
	_, err := sub.pollErr(0, 0)
	code, _ := rpcCode(t, err)
	assert.Equal(t, int64(jsonrpc.CodeInvalidParams), code)

	sub.cursor = &start
	moved.Store(true)
	out := sub.poll(0, 0)
	require.Len(t, out.Events, 1)
	assert.NotContains(t, cursorText(out.Cursor), "DESTINATION")

	gone.Store(true)
	_, err = sub.pollErr(0, 0)
	code, _ = rpcCode(t, err)
	assert.Equal(t, int64(events.CodeNotFound), code)
}

func TestDiscussionSameSecondTransitions(t *testing.T) {
	t.Parallel()
	args := DiscussionEventArgs{DiscussionNumber: 7}
	s := discussionSnapshot{state: discussionState{ID: "D", Repository: "R"}, answered: eventsTestEpoch, closed: eventsTestEpoch}
	poll := func(name string, state json.RawMessage) events.PollResult {
		out, err := s.transition(name, args, events.PollRequest{State: state})
		require.NoError(t, err)
		return out
	}
	start := poll(EventDiscussionAnswered, nil)
	s.state.Answer = "A"
	first := poll(EventDiscussionAnswered, start.State)
	s.state.Answer = "B"
	second := poll(EventDiscussionAnswered, first.State)
	require.Len(t, first.Events, 1)
	require.Len(t, second.Events, 1)
	assert.NotEqual(t, ids(first.Events), ids(second.Events), "a replaced answer in the same second is a new event")
	assert.Equal(t, eventsTestEpoch, second.Events[0].Timestamp, "answerChosenAt stays the timestamp")
	s.state.Answer = "A"
	assert.Equal(t, ids(first.Events), ids(poll(EventDiscussionAnswered, start.State).Events), "replay repeats the ID")

	open := poll(EventDiscussionClosed, nil)
	s.state.Closed = true
	closed := poll(EventDiscussionClosed, open.State)
	s.state.Closed = false
	reopened := poll(EventDiscussionClosed, closed.State)
	s.state.Closed = true
	again := poll(EventDiscussionClosed, reopened.State)
	require.Len(t, again.Events, 1)
	assert.NotEqual(t, ids(closed.Events), ids(again.Events))
}

func TestDiscussionReplyWindowTruncation(t *testing.T) {
	t.Parallel()
	reply := func(id string, second int) string {
		return fmt.Sprintf(`{"id":%q,"createdAt":"2099-01-01T00:00:0%dZ","lastEditedAt":null,"deletedAt":null}`, id, second)
	}
	response := func(replies []string, topPartial bool) string {
		return fmt.Sprintf(`{"data":{"repository":{"discussion":{"id":"D","comments":{"pageInfo":{"hasPreviousPage":%t},"nodes":[{"id":"C","createdAt":"2099-01-01T00:00:01Z","lastEditedAt":null,"deletedAt":null,"replies":{"pageInfo":{"hasPreviousPage":true},"nodes":[%s]}}]}}}}}`,
			topPartial, strings.Join(replies, ","))
	}
	baseline := response([]string{reply("r1", 2), reply("r2", 3)}, false)
	for _, tc := range []struct {
		name, event string
		replies     []string
		topPartial  bool
		want        bool
	}{
		{"omitted replies predate the cursor", EventDiscussionCommentCreated, []string{reply("r1", 2), reply("r2", 3), reply("r3", 4)}, false, false},
		{"omitted replies may share the cursor second", EventDiscussionCommentCreated, []string{reply("r2", 3), reply("r3", 4)}, false, true},
		{"omitted top-level comments", EventDiscussionCommentCreated, []string{reply("r1", 2), reply("r2", 3), reply("r3", 4)}, true, true},
		{"omitted replies can be edited", EventDiscussionCommentEdited, []string{reply("r1", 2), reply("r2", 3)}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			reg := discussionRegistry(t, nil, func(string) string {
				if calls.Add(1) == 1 {
					return baseline
				}
				return response(tc.replies, tc.topPartial)
			})
			sub := subscribe(t, reg, tc.event, map[string]any{"owner": "o", "repo": "r", "discussion_number": 7})
			assert.Equal(t, tc.want, sub.poll(0, 0).Truncated)
		})
	}
}

// TestDiscussionActivityStartsAtSubscription covers activity outside the first
// snapshot: an old comment entering the window, as when a newer one is deleted,
// carries edits made before the subscription, which are not new.
func TestDiscussionActivityStartsAtSubscription(t *testing.T) {
	t.Parallel()
	comment := func(id, edited string) string {
		return fmt.Sprintf(`{"id":%q,"createdAt":"2026-01-01T00:00:01Z","lastEditedAt":%q,"deletedAt":null,"replies":{"nodes":[]}}`, id, edited)
	}
	var calls atomic.Int32
	reg := discussionRegistry(t, nil, func(string) string {
		nodes := ""
		switch calls.Add(1) {
		case 1:
		case 2:
			nodes = comment("old", "2026-01-01T00:00:02Z")
		default:
			nodes = comment("old", "2026-01-01T00:00:02Z") + "," + comment("new", "2099-01-01T00:00:02Z")
		}
		return `{"data":{"repository":{"discussion":{"id":"D","comments":{"nodes":[` + nodes + `]}}}}}`
	})
	sub := subscribe(t, reg, EventDiscussionCommentEdited, map[string]any{"owner": "o", "repo": "r", "discussion_number": 7})
	out := sub.poll(0, 0)
	assert.Empty(t, out.Events)
	assert.False(t, out.Truncated)
	next := sub.poll(0, 0).Events
	require.Len(t, next, 1)
	assert.Equal(t, "new", next[0].Data.(DiscussionEventData).CommentID)
}
