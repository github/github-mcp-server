package events_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// toyArgs are the subscription arguments of the toy event used throughout.
type toyArgs struct {
	Topic string `json:"topic"`
}

var toyContract = events.MustContract(events.Definition{
	Name:        "toy.ticked",
	Description: "A counter ticked.",
	InputSchema: &jsonschema.Schema{
		Type:                 "object",
		Properties:           map[string]*jsonschema.Schema{"topic": {Type: "string"}},
		Required:             []string{"topic"},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	},
	PayloadSchema: &jsonschema.Schema{
		Type:       "object",
		Properties: map[string]*jsonschema.Schema{"n": {Type: "integer"}},
		Required:   []string{"n"},
	},
}, func(a toyArgs) (toyArgs, error) {
	if a.Topic == "" {
		return a, errors.New("topic must not be empty")
	}
	return a, nil
})

var pushOnlyContract = events.MustContract(events.Definition{
	Name:          "toy.pushed",
	Description:   "Delivered by a transport other than poll.",
	InputSchema:   &jsonschema.Schema{Type: "object"},
	PayloadSchema: &jsonschema.Schema{Type: "object"},
}, func(a struct{}) (struct{}, error) { return a, nil })

type tickState struct {
	N int `json:"n"`
}

func tick(n int) events.Occurrence {
	return events.Occurrence{
		EventID:   "tick-" + strconv.Itoa(n),
		Timestamp: time.Date(2026, 1, 1, 0, 0, n, 0, time.UTC),
		Data:      map[string]any{"n": n},
	}
}

// slicePoller serves ticks from a log it holds.
type slicePoller struct{ total *int }

func (p slicePoller) Poll(_ context.Context, _ events.Subscription, req events.PollRequest) (events.PollResult, error) {
	var st tickState
	if req.State == nil {
		return events.PollResult{State: mustJSON(tickState{N: *p.total})}, nil
	}
	if err := json.Unmarshal(req.State, &st); err != nil {
		return events.PollResult{}, events.InvalidParams("bad state")
	}
	var res events.PollResult
	for n := st.N + 1; n <= *p.total; n++ {
		if len(res.Events) == req.MaxEvents {
			res.HasMore = true
			break
		}
		res.Events = append(res.Events, tick(n))
		st.N = n
	}
	res.State = mustJSON(st)
	return res, nil
}

// arithmeticPoller reaches the same occurrences a different way: it holds no
// log and derives each tick from the counter, as a backend reading a different
// upstream would. Its cursor state has a different shape.
type arithmeticPoller struct{ total *int }

func (p arithmeticPoller) Poll(_ context.Context, _ events.Subscription, req events.PollRequest) (events.PollResult, error) {
	var from struct {
		After int `json:"after"`
	}
	if req.State == nil {
		return events.PollResult{State: mustJSON(map[string]int{"after": *p.total})}, nil
	}
	if err := json.Unmarshal(req.State, &from); err != nil {
		return events.PollResult{}, events.InvalidParams("bad state")
	}
	upTo := min(*p.total, from.After+req.MaxEvents)
	var res events.PollResult
	for n := from.After + 1; n <= upTo; n++ {
		res.Events = append(res.Events, tick(n))
	}
	res.HasMore = upTo < *p.total
	res.State = mustJSON(map[string]int{"after": max(upTo, from.After)})
	return res, nil
}

func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

func newRegistry(t *testing.T, backend events.Backend) *events.Registry {
	t.Helper()
	r := events.NewRegistry()
	require.NoError(t, r.Register(toyContract, backend))
	require.NoError(t, r.Register(pushOnlyContract, events.Backend{}))
	return r
}

// siblingExtension stands in for any other extension a server declares, which
// the events extension must leave alone.
const siblingExtension = "example.com/sibling"

type connection struct {
	session *mcp.ClientSession
}

func newClient(t *testing.T) *mcp.Client {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "events-test-client", Version: "0.0.1"}, nil)
	require.NoError(t, mcp.AddSendingCustomMethod[*events.ListParams, *events.ListResult](c, events.MethodList))
	require.NoError(t, mcp.AddSendingCustomMethod[*events.PollRequestParams, *events.PollResultBody](c, events.MethodPoll))
	return c
}

func connect(t *testing.T, reg *events.Registry, version string) *connection {
	t.Helper()
	return serve(t, events.NewPublisher(reg), version)
}

func serve(t *testing.T, pub *events.Publisher, version string) *connection {
	t.Helper()
	opts := &mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{Extensions: map[string]any{siblingExtension: map[string]any{}}}}
	pub.DeclareCapability(opts.Capabilities)
	s := mcp.NewServer(&mcp.Implementation{Name: "events-test", Version: "0.0.1"}, opts)
	require.NoError(t, pub.Install(s))

	ctx := context.Background()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := s.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Wait() })

	cs, err := newClient(t).Connect(ctx, clientTransport, &mcp.ClientSessionOptions{ProtocolVersion: version})
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	return &connection{session: cs}
}

func (c *connection) poll(t *testing.T, params *events.PollRequestParams) (*events.PollResultBody, error) {
	t.Helper()
	return mcp.CallCustomMethod[*events.PollRequestParams, *events.PollResultBody](context.Background(), c.session, events.MethodPoll, params)
}

func (c *connection) list(t *testing.T) *events.ListResult {
	t.Helper()
	res, err := mcp.CallCustomMethod[*events.ListParams, *events.ListResult](context.Background(), c.session, events.MethodList, &events.ListParams{})
	require.NoError(t, err)
	return res
}

func pollParams(topic string, cursor *string) *events.PollRequestParams {
	return &events.PollRequestParams{
		Name:      "toy.ticked",
		Arguments: mustJSON(map[string]string{"topic": topic}),
		Cursor:    cursor,
	}
}

func rpcError(t *testing.T, err error) *jsonrpc.Error {
	t.Helper()
	var rpc *jsonrpc.Error
	require.ErrorAs(t, err, &rpc)
	return rpc
}

func eventIDs(occurrences []events.Occurrence) []string {
	ids := make([]string, len(occurrences))
	for i, o := range occurrences {
		ids[i] = o.EventID
	}
	return ids
}

func TestDiscoveryAndList(t *testing.T) {
	total := 0
	conn := connect(t, newRegistry(t, events.Backend{Poller: slicePoller{&total}}), events.ProtocolVersion)

	ext, ok := conn.session.InitializeResult().Capabilities.Extensions[events.ExtensionID]
	require.True(t, ok, "server/discover must advertise the events extension")
	assert.Equal(t, map[string]any{}, ext, "no optional features are offered")

	list := conn.list(t)
	assert.Equal(t, "complete", list.ResultType)
	require.Len(t, list.Events, 1, "an event with no pollable backend is not listed")
	assert.Equal(t, "toy.ticked", list.Events[0].Name)
	assert.Equal(t, []events.Mode{events.ModePoll}, list.Events[0].Delivery)
	require.NotNil(t, list.Events[0].InputSchema)
	require.NotNil(t, list.Events[0].PayloadSchema)
	assert.Empty(t, list.NextCursor)

	_, err := mcp.CallCustomMethod[*events.ListParams, *events.ListResult](context.Background(), conn.session, events.MethodList, &events.ListParams{Cursor: "x"})
	assert.Equal(t, int64(jsonrpc.CodeInvalidParams), rpcError(t, err).Code)
}

func TestNotServedBeforeTheExtensionProtocol(t *testing.T) {
	for _, version := range []string{"2025-03-26", "2025-11-25", events.ProtocolVersion} {
		t.Run(version, func(t *testing.T) {
			total := 0
			conn := connect(t, newRegistry(t, events.Backend{Poller: slicePoller{&total}}), version)
			caps := conn.session.InitializeResult().Capabilities
			assert.Contains(t, caps.Extensions, siblingExtension, "other extensions are left alone")

			_, listErr := mcp.CallCustomMethod[*events.ListParams, *events.ListResult](context.Background(), conn.session, events.MethodList, &events.ListParams{})
			_, pollErr := conn.poll(t, pollParams("a", nil))
			if events.SupportsProtocol(version) {
				assert.Contains(t, caps.Extensions, events.ExtensionID)
				require.NoError(t, listErr)
				require.NoError(t, pollErr)
				return
			}
			assert.NotContains(t, caps.Extensions, events.ExtensionID, "not advertised on a protocol that does not define it")
			assert.Equal(t, int64(jsonrpc.CodeMethodNotFound), rpcError(t, listErr).Code)
			assert.Equal(t, int64(jsonrpc.CodeMethodNotFound), rpcError(t, pollErr).Code)
		})
	}
}

func TestValidateNameHeader(t *testing.T) {
	encoded := "=?base64?" + base64.StdEncoding.EncodeToString([]byte("toy.ticked")) + "?="
	tests := []struct {
		name   string
		values []string
		wantOK bool
	}{
		{name: "matching", values: []string{"toy.ticked"}, wantOK: true},
		{name: "wrapped", values: []string{encoded}, wantOK: true},
		{name: "missing"},
		{name: "mismatched", values: []string{"toy.other"}},
		{name: "repeated", values: []string{"toy.ticked", "toy.ticked"}},
		{name: "undecodable wrapper", values: []string{"=?base64?***?="}},
		{name: "overlapping delimiters", values: []string{"=?base64?="}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			header := http.Header{}
			for _, v := range tc.values {
				header.Add("Mcp-Name", v)
			}
			err := events.ValidateNameHeader(header, "toy.ticked")
			if tc.wantOK {
				require.NoError(t, err)
				return
			}
			assert.Equal(t, int64(events.CodeHeaderMismatch), rpcError(t, err).Code)
		})
	}
}

func TestNothingAdvertisedWithoutAPollableEvent(t *testing.T) {
	r := events.NewRegistry()
	require.NoError(t, r.Register(pushOnlyContract, events.Backend{}))
	pub := events.NewPublisher(r)
	assert.False(t, pub.Enabled())

	conn := serve(t, pub, events.ProtocolVersion)
	assert.NotContains(t, conn.session.InitializeResult().Capabilities.Extensions, events.ExtensionID)

	_, err := mcp.CallCustomMethod[*events.ListParams, *events.ListResult](context.Background(), conn.session, events.MethodList, &events.ListParams{})
	assert.Equal(t, int64(jsonrpc.CodeMethodNotFound), rpcError(t, err).Code)
}

func TestPollFromNowThenDrainBacklog(t *testing.T) {
	total := 3
	conn := connect(t, newRegistry(t, events.Backend{Poller: slicePoller{&total}}), events.ProtocolVersion)

	// A null cursor starts from now: nothing already happened is replayed.
	res, err := conn.poll(t, pollParams("a", nil))
	require.NoError(t, err)
	assert.Equal(t, "complete", res.ResultType)
	assert.Empty(t, res.Events)
	assert.NotEmpty(t, res.Cursor)
	assert.False(t, res.HasMore)
	assert.False(t, res.Truncated)
	assert.Equal(t, int64(30000), res.NextPollMs)

	total = 8
	two := 2
	params := pollParams("a", &res.Cursor)
	params.MaxEvents = &two

	var seen []string
	for range 3 {
		res, err = conn.poll(t, params)
		require.NoError(t, err)
		seen = append(seen, eventIDs(res.Events)...)
		for _, o := range res.Events {
			assert.Equal(t, "toy.ticked", o.Name)
		}
		if !res.HasMore {
			break
		}
		assert.Zero(t, res.NextPollMs, "a client with a backlog polls again at once")
		params = pollParams("a", &res.Cursor)
		params.MaxEvents = &two
	}
	assert.Equal(t, []string{"tick-4", "tick-5", "tick-6", "tick-7", "tick-8"}, seen)
	assert.False(t, res.HasMore)
	assert.Equal(t, int64(30000), res.NextPollMs)

	// The cursor holds position through a quiet period.
	res, err = conn.poll(t, pollParams("a", &res.Cursor))
	require.NoError(t, err)
	assert.Empty(t, res.Events)
}

func TestMaxEventsIsClamped(t *testing.T) {
	total := 0
	conn := connect(t, newRegistry(t, events.Backend{Poller: slicePoller{&total}}), events.ProtocolVersion)
	start, err := conn.poll(t, pollParams("a", nil))
	require.NoError(t, err)

	total = events.MaxEventsLimit + 20
	huge := 100000
	params := pollParams("a", &start.Cursor)
	params.MaxEvents = &huge
	res, err := conn.poll(t, params)
	require.NoError(t, err)
	assert.Len(t, res.Events, events.MaxEventsLimit)
	assert.True(t, res.HasMore)

	zero := 0
	params.MaxEvents = &zero
	_, err = conn.poll(t, params)
	assert.Equal(t, int64(jsonrpc.CodeInvalidParams), rpcError(t, err).Code)

	defaulted, err := conn.poll(t, pollParams("a", &start.Cursor))
	require.NoError(t, err)
	assert.Len(t, defaulted.Events, events.DefaultMaxEvents)
}

func TestPollErrors(t *testing.T) {
	total := 0
	conn := connect(t, newRegistry(t, events.Backend{Poller: slicePoller{&total}}), events.ProtocolVersion)
	start, err := conn.poll(t, pollParams("a", nil))
	require.NoError(t, err)

	tests := []struct {
		name   string
		params *events.PollRequestParams
		code   int64
		data   string
	}{
		{
			name:   "unknown event",
			params: &events.PollRequestParams{Name: "toy.missing"},
			code:   events.CodeNotFound,
			data:   `{"kind":"event"}`,
		},
		{
			name:   "event without poll delivery",
			params: &events.PollRequestParams{Name: "toy.pushed"},
			code:   events.CodeUnsupported,
			data:   `{"feature":"delivery","reason":"poll"}`,
		},
		{
			name:   "missing required argument",
			params: &events.PollRequestParams{Name: "toy.ticked", Arguments: json.RawMessage(`{}`)},
			code:   jsonrpc.CodeInvalidParams,
		},
		{
			name:   "undeclared argument",
			params: &events.PollRequestParams{Name: "toy.ticked", Arguments: json.RawMessage(`{"topic":"a","extra":1}`)},
			code:   jsonrpc.CodeInvalidParams,
		},
		{
			name:   "argument rejected by contract validation",
			params: &events.PollRequestParams{Name: "toy.ticked", Arguments: json.RawMessage(`{"topic":""}`)},
			code:   jsonrpc.CodeInvalidParams,
		},
		{
			name:   "cursor from another subscription",
			params: pollParams("b", &start.Cursor),
			code:   jsonrpc.CodeInvalidParams,
		},
		{
			name:   "cursor that is not a cursor",
			params: pollParams("a", ptr("not-a-cursor!")),
			code:   jsonrpc.CodeInvalidParams,
		},
		{
			name:   "cursor beyond the length limit",
			params: pollParams("a", ptr(base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte("x"), events.MaxCursorLength)))),
			code:   jsonrpc.CodeInvalidParams,
		},
		{
			name:   "negative maxAgeMs",
			params: &events.PollRequestParams{Name: "toy.ticked", Arguments: json.RawMessage(`{"topic":"a"}`), MaxAgeMs: ptr(int64(-1))},
			code:   jsonrpc.CodeInvalidParams,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := conn.poll(t, tc.params)
			rpc := rpcError(t, err)
			assert.Equal(t, tc.code, rpc.Code)
			if tc.data != "" {
				assert.JSONEq(t, tc.data, string(rpc.Data))
			}
		})
	}
}

func TestBackendStateTooLargeForACursor(t *testing.T) {
	big := events.TypedPoller[toyArgs](func(context.Context, toyArgs, events.PollRequest) (events.PollResult, error) {
		return events.PollResult{State: mustJSON(string(bytes.Repeat([]byte("x"), events.MaxCursorLength)))}, nil
	})
	conn := connect(t, newRegistry(t, events.Backend{Poller: big}), events.ProtocolVersion)

	_, err := conn.poll(t, pollParams("a", nil))
	rpc := rpcError(t, err)
	assert.Equal(t, int64(events.CodeResourceExhausted), rpc.Code)
	assert.JSONEq(t, fmt.Sprintf(`{"limit":"cursorLength","max":%d}`, events.MaxCursorLength), string(rpc.Data))
}

func TestMaxAgeAndTruncationAreForwardedToTheBackend(t *testing.T) {
	var got events.PollRequest
	probe := events.TypedPoller[toyArgs](func(_ context.Context, _ toyArgs, req events.PollRequest) (events.PollResult, error) {
		got = req
		return events.PollResult{State: mustJSON(1), Truncated: req.MaxAge > 0}, nil
	})
	conn := connect(t, newRegistry(t, events.Backend{Poller: probe}), events.ProtocolVersion)
	start, err := conn.poll(t, pollParams("a", nil))
	require.NoError(t, err)
	assert.Nil(t, got.State)

	params := pollParams("a", &start.Cursor)
	params.MaxAgeMs = ptr(int64(300000))
	res, err := conn.poll(t, params)
	require.NoError(t, err)
	assert.Equal(t, 5*time.Minute, got.MaxAge)
	assert.NotNil(t, got.State)
	assert.True(t, res.Truncated, "a gap is reported in the result body, never as an error")
}

func TestMaxAgeIsAppliedWhenZeroAndNeverWraps(t *testing.T) {
	var got events.PollRequest
	probe := events.TypedPoller[toyArgs](func(_ context.Context, _ toyArgs, req events.PollRequest) (events.PollResult, error) {
		got = req
		return events.PollResult{State: mustJSON(1)}, nil
	})
	conn := connect(t, newRegistry(t, events.Backend{Poller: probe}), events.ProtocolVersion)
	start, err := conn.poll(t, pollParams("a", nil))
	require.NoError(t, err)

	tests := []struct {
		name     string
		maxAgeMs *int64
		check    func(t *testing.T, maxAge time.Duration)
	}{
		{name: "omitted sets no floor", check: func(t *testing.T, maxAge time.Duration) { assert.Zero(t, maxAge) }},
		{name: "zero floors replay at now", maxAgeMs: ptr(int64(0)), check: func(t *testing.T, maxAge time.Duration) {
			assert.Positive(t, maxAge)
			assert.Less(t, maxAge, time.Millisecond)
		}},
		{name: "too large for a duration is capped", maxAgeMs: ptr(int64(18446744073710)), check: func(t *testing.T, maxAge time.Duration) {
			assert.Equal(t, time.Duration(math.MaxInt64), maxAge)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			params := pollParams("a", &start.Cursor)
			params.MaxAgeMs = tc.maxAgeMs
			_, err := conn.poll(t, params)
			require.NoError(t, err)
			tc.check(t, got.MaxAge)
		})
	}
}

func TestAnUpstreamIntervalHoldsEvenWithABacklog(t *testing.T) {
	tests := []struct {
		name     string
		result   events.PollResult
		wantMore bool
		want     int64
	}{
		{name: "a backlog is drained at once", result: events.PollResult{HasMore: true}, wantMore: true, want: 0},
		{name: "a paced backlog is drained at once", result: events.PollResult{HasMore: true, NextPoll: 45 * time.Second, Paced: true}, wantMore: true, want: 0},
		// Clients ignore nextPollMs while hasMore is set, so the backlog waits
		// only if it is not reported.
		{name: "a backlog waits for the interval the source asks for", result: events.PollResult{HasMore: true, NextPoll: 45 * time.Second}, wantMore: false, want: 45000},
		{name: "a quiet source gets the default", result: events.PollResult{}, want: events.DefaultNextPoll.Milliseconds()},
		{name: "a quiet source keeps its interval", result: events.PollResult{NextPoll: 45 * time.Second}, want: 45000},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fixed := events.TypedPoller[toyArgs](func(context.Context, toyArgs, events.PollRequest) (events.PollResult, error) {
				res := tc.result
				res.State = mustJSON(1)
				return res, nil
			})
			conn := connect(t, newRegistry(t, events.Backend{Poller: fixed}), events.ProtocolVersion)
			res, err := conn.poll(t, pollParams("a", nil))
			require.NoError(t, err)
			assert.Equal(t, tc.wantMore, res.HasMore)
			assert.Equal(t, tc.want, res.NextPollMs)
		})
	}
}

// TestALegacyInitializeIsNotServedTheExtension covers a client that asks
// initialize for 2026-07-28: initialize settles on a legacy revision, so the
// extension is neither advertised nor served, whatever was requested.
func TestALegacyInitializeIsNotServedTheExtension(t *testing.T) {
	total := 0
	pub := events.NewPublisher(newRegistry(t, events.Backend{Poller: slicePoller{&total}}))
	opts := &mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{}}
	pub.DeclareCapability(opts.Capabilities)
	s := mcp.NewServer(&mcp.Implementation{Name: "events-test", Version: "0.0.1"}, opts)
	require.NoError(t, pub.Install(s))

	ctx := context.Background()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	ss, err := s.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ss.Close() })
	conn, err := clientTransport.Connect(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	call := func(id int64, method string, params any) *jsonrpc.Response {
		t.Helper()
		rid, err := jsonrpc.MakeID(float64(id))
		require.NoError(t, err)
		require.NoError(t, conn.Write(ctx, &jsonrpc.Request{ID: rid, Method: method, Params: mustJSON(params)}))
		for {
			msg, err := conn.Read(ctx)
			require.NoError(t, err)
			if resp, ok := msg.(*jsonrpc.Response); ok && resp.ID == rid {
				return resp
			}
		}
	}

	init := call(1, "initialize", map[string]any{
		"protocolVersion": events.ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "legacy-client", "version": "1"},
	})
	require.NoError(t, init.Error)
	var result mcp.InitializeResult
	require.NoError(t, json.Unmarshal(init.Result, &result))
	require.False(t, events.SupportsProtocol(result.ProtocolVersion), "initialize settles on a legacy revision")
	assert.NotContains(t, result.Capabilities.Extensions, events.ExtensionID)
	require.NoError(t, conn.Write(ctx, &jsonrpc.Request{Method: "notifications/initialized", Params: mustJSON(map[string]any{})}))

	list := call(2, events.MethodList, map[string]any{})
	poll := call(3, events.MethodPoll, map[string]any{"name": "toy.ticked", "arguments": map[string]any{"topic": "a"}})
	for _, resp := range []*jsonrpc.Response{list, poll} {
		var rpc *jsonrpc.Error
		require.ErrorAs(t, resp.Error, &rpc)
		assert.Equal(t, int64(jsonrpc.CodeMethodNotFound), rpc.Code)
	}
}

func TestACursorKeepsItsPositionWhenTheBackendHoldsNoState(t *testing.T) {
	var states []json.RawMessage
	stateless := events.TypedPoller[toyArgs](func(_ context.Context, _ toyArgs, req events.PollRequest) (events.PollResult, error) {
		states = append(states, req.State)
		return events.PollResult{}, nil
	})
	conn := connect(t, newRegistry(t, events.Backend{Poller: stateless}), events.ProtocolVersion)

	first, err := conn.poll(t, pollParams("a", nil))
	require.NoError(t, err)
	_, err = conn.poll(t, pollParams("a", &first.Cursor))
	require.NoError(t, err)

	require.Len(t, states, 2)
	assert.Nil(t, states[0], "a null cursor starts from now")
	assert.NotNil(t, states[1], "a returned cursor never restarts from now")
}

// TestBackendsAreInterchangeable runs one scenario against two backends that
// source the same occurrences differently. The client-facing contract (what is
// listed, the identifiers, payloads and flags of every poll) does not change.
func TestBackendsAreInterchangeable(t *testing.T) {
	run := func(newPoller func(total *int) events.Poller) (listed []byte, polls [][]byte) {
		total := 2
		conn := connect(t, newRegistry(t, events.Backend{Poller: newPoller(&total)}), events.ProtocolVersion)
		listed, err := json.Marshal(conn.list(t).Events)
		require.NoError(t, err)

		res, err := conn.poll(t, pollParams("a", nil))
		require.NoError(t, err)
		total = 7
		three := 3
		for range 3 {
			params := pollParams("a", &res.Cursor)
			params.MaxEvents = &three
			res, err = conn.poll(t, params)
			require.NoError(t, err)
			polls = append(polls, mustJSON(map[string]any{
				"events":     res.Events,
				"truncated":  res.Truncated,
				"hasMore":    res.HasMore,
				"nextPollMs": res.NextPollMs,
			}))
		}
		return listed, polls
	}

	listA, pollsA := run(func(total *int) events.Poller { return slicePoller{total} })
	listB, pollsB := run(func(total *int) events.Poller { return arithmeticPoller{total} })

	assert.JSONEq(t, string(listA), string(listB))
	require.Len(t, pollsB, len(pollsA))
	for i := range pollsA {
		assert.JSONEq(t, string(pollsA[i]), string(pollsB[i]), "poll %d", i)
	}
}

// headerRecorder is an HTTP transport that applies a policy to the Mcp-Name
// header of events/poll requests, which the SDK client does not set for custom
// methods, and records the last response body.
type headerRecorder struct {
	mu     sync.Mutex
	policy func(name string) (value string, send bool)
	// params are further headers sent with every poll.
	params map[string]string
	body   []byte
}

func (h *headerRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(raw))
		var msg struct {
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if json.Unmarshal(raw, &msg) == nil && msg.Method == events.MethodPoll {
			if value, send := h.policy(msg.Params.Name); send {
				req.Header.Set("Mcp-Name", value)
			}
			for name, value := range h.params {
				req.Header.Set(name, value)
			}
		}
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	h.mu.Lock()
	h.body = raw
	h.mu.Unlock()
	return resp, nil
}

func (h *headerRecorder) lastError(t *testing.T) *jsonrpc.Error {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	var envelope struct {
		Error *jsonrpc.Error `json:"error"`
	}
	require.NoError(t, json.Unmarshal(h.body, &envelope), string(h.body))
	return envelope.Error
}

// connectOverHTTP serves the registry over Streamable HTTP and connects a
// client whose poll headers the returned recorder sets.
func connectOverHTTP(t *testing.T, reg *events.Registry) (*connection, *headerRecorder) {
	t.Helper()
	pub := events.NewPublisher(reg)
	opts := &mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{}}
	pub.DeclareCapability(opts.Capabilities)
	s := mcp.NewServer(&mcp.Implementation{Name: "events-test", Version: "0.0.1"}, opts)
	require.NoError(t, pub.Install(s))

	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true},
	))
	t.Cleanup(srv.Close)

	recorder := &headerRecorder{}
	cs, err := newClient(t).Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:             srv.URL,
		DisableStandaloneSSE: true,
		HTTPClient:           &http.Client{Transport: recorder},
	}, &mcp.ClientSessionOptions{ProtocolVersion: events.ProtocolVersion})
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	return &connection{session: cs}, recorder
}

func TestHTTPRequiresMatchingMcpNameHeader(t *testing.T) {
	total := 0
	conn, recorder := connectOverHTTP(t, newRegistry(t, events.Backend{Poller: slicePoller{&total}}))

	recorder.policy = func(name string) (string, bool) { return name, true }
	res, err := conn.poll(t, pollParams("a", nil))
	require.NoError(t, err)
	assert.NotEmpty(t, res.Cursor)

	// A name that is not header-safe may arrive wrapped; it is unwrapped first.
	recorder.policy = func(name string) (string, bool) {
		return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(name)) + "?=", true
	}
	_, err = conn.poll(t, pollParams("a", nil))
	require.NoError(t, err)

	recorder.policy = func(string) (string, bool) { return "toy.other", true }
	_, err = conn.poll(t, pollParams("a", nil))
	require.Error(t, err)
	assert.Equal(t, int64(events.CodeHeaderMismatch), recorder.lastError(t).Code)

	recorder.policy = func(string) (string, bool) { return "", false }
	_, err = conn.poll(t, pollParams("a", nil))
	require.Error(t, err)
	assert.Equal(t, int64(events.CodeHeaderMismatch), recorder.lastError(t).Code)
}

func ptr[T any](v T) *T { return &v }

func TestValidateParamHeaders(t *testing.T) {
	t.Parallel()
	mirrored := func(schemaType, header string) *jsonschema.Schema {
		return &jsonschema.Schema{Type: schemaType, Extra: map[string]any{"x-mcp-header": header}}
	}
	schema := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{
		"owner":  mirrored("string", "owner"),
		"repo":   mirrored("string", "repo"),
		"run_id": mirrored("integer", "Run"),
		"draft":  mirrored("boolean", "Draft"),
		"scope":  {Type: "object", Properties: map[string]*jsonschema.Schema{"team": mirrored("string", "Team")}},
		"note":   {Type: "string"},
	}}
	args := `{"owner":"octo","repo":"hello","run_id":42,"draft":false,"scope":{"team":"core"},"note":"n"}`
	all := [][2]string{{"Mcp-Param-owner", "octo"}, {"Mcp-Param-repo", "hello"}, {"Mcp-Param-Run", "42"}, {"Mcp-Param-Draft", "false"}, {"Mcp-Param-Team", "core"}}
	// mirrors returns every mirror of args, adjusted by edit.
	mirrors := func(edit func(http.Header)) http.Header {
		header := http.Header{}
		for _, h := range all {
			header.Set(h[0], h[1])
		}
		if edit != nil {
			edit(header)
		}
		return header
	}
	set := func(name, value string) func(http.Header) { return func(h http.Header) { h.Set(name, value) } }

	tests := []struct {
		name    string
		args    string
		header  http.Header
		wantErr bool
	}{
		{name: "everything mirrored", args: args, header: mirrors(nil)},
		{name: "only present arguments are mirrored", args: `{"owner":"octo"}`, header: http.Header{"Mcp-Param-Owner": {"octo"}}},
		{name: "a header name in any case", args: args, header: mirrors(func(h http.Header) { h.Del("Mcp-Param-owner"); h.Add("MCP-PARAM-OWNER", "octo") })},
		{name: "a Base64 value", args: args, header: mirrors(set("Mcp-Param-owner", "=?base64?"+base64.StdEncoding.EncodeToString([]byte("octo"))+"?="))},
		{name: "nothing mirrored", args: args, header: http.Header{}, wantErr: true},
		{name: "a missing mirror", args: args, header: mirrors(func(h http.Header) { h.Del("Mcp-Param-Run") }), wantErr: true},
		{name: "a missing nested mirror", args: args, header: mirrors(func(h http.Header) { h.Del("Mcp-Param-Team") }), wantErr: true},
		{name: "another owner", args: args, header: mirrors(set("Mcp-Param-owner", "other")), wantErr: true},
		{name: "a value in another case", args: args, header: mirrors(set("Mcp-Param-owner", "Octo")), wantErr: true},
		{name: "another integer", args: args, header: mirrors(set("Mcp-Param-Run", "43")), wantErr: true},
		{name: "another boolean", args: args, header: mirrors(set("Mcp-Param-Draft", "true")), wantErr: true},
		{name: "another nested value", args: args, header: mirrors(set("Mcp-Param-Team", "other")), wantErr: true},
		{name: "a repeated header", args: args, header: mirrors(func(h http.Header) { h.Add("Mcp-Param-owner", "octo") }), wantErr: true},
		{name: "an absent argument", args: `{"owner":"octo"}`, header: http.Header{"Mcp-Param-Owner": {"octo"}, "Mcp-Param-Repo": {"hello"}}, wantErr: true},
		{name: "a null argument", args: `{"owner":"octo","repo":null}`, header: http.Header{"Mcp-Param-Owner": {"octo"}, "Mcp-Param-Repo": {"hello"}}, wantErr: true},
		{name: "invalid Base64", args: args, header: mirrors(set("Mcp-Param-owner", "=?base64?!!!?=")), wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := events.ValidateParamHeaders(tc.header, schema, json.RawMessage(tc.args))
			if !tc.wantErr {
				assert.NoError(t, err)
				return
			}
			assert.Equal(t, int64(events.CodeHeaderMismatch), rpcError(t, err).Code)
		})
	}
}

var routedContract = events.MustContract(events.Definition{
	Name:        "toy.routed",
	Description: "A counter ticked, polled with its topic mirrored into a header.",
	InputSchema: &jsonschema.Schema{
		Type:       "object",
		Properties: map[string]*jsonschema.Schema{"topic": {Type: "string", Extra: map[string]any{"x-mcp-header": "Topic"}}},
		Required:   []string{"topic"},
	},
	PayloadSchema: toyContract.Definition.PayloadSchema,
}, func(a toyArgs) (toyArgs, error) { return a, nil })

func TestHTTPChecksMirroredArgumentHeaders(t *testing.T) {
	total := 0
	reg := events.NewRegistry()
	require.NoError(t, reg.Register(routedContract, events.Backend{Poller: slicePoller{&total}}))
	conn, recorder := connectOverHTTP(t, reg)
	recorder.policy = func(name string) (string, bool) { return name, true }
	poll := &events.PollRequestParams{Name: "toy.routed", Arguments: mustJSON(map[string]string{"topic": "a"})}

	_, err := conn.poll(t, poll)
	require.Error(t, err, "a present argument must be mirrored")
	assert.Equal(t, int64(events.CodeHeaderMismatch), recorder.lastError(t).Code)

	recorder.params = map[string]string{"Mcp-Param-Topic": "a"}
	_, err = conn.poll(t, poll)
	require.NoError(t, err)

	recorder.params = map[string]string{"Mcp-Param-Topic": "b"}
	_, err = conn.poll(t, poll)
	require.Error(t, err)
	assert.Equal(t, int64(events.CodeHeaderMismatch), recorder.lastError(t).Code)
}
