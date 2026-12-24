package events

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Registry pairs event contracts with the backends that serve them.
//
// A registry is built per connection (or per request, for a stateless server)
// from whatever the caller is entitled to, so listing and polling always agree
// about what exists.
type Registry struct {
	entries []entry
	byName  map[string]int
}

type entry struct {
	contract *Contract
	backend  Backend
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{byName: map[string]int{}}
}

// Register adds an event type. Names are unique within a registry.
func (r *Registry) Register(contract *Contract, backend Backend) error {
	if contract == nil {
		return errors.New("events: nil contract")
	}
	name := contract.Definition.Name
	if _, dup := r.byName[name]; dup {
		return fmt.Errorf("events: %q is already registered", name)
	}
	r.byName[name] = len(r.entries)
	r.entries = append(r.entries, entry{contract: contract, backend: backend})
	return nil
}

// Len reports how many event types are registered.
func (r *Registry) Len() int { return len(r.entries) }

// Descriptors lists the event types a server can deliver in at least one of the
// served modes, in registration order. An event whose backend serves none of
// them is left out, so a client is never offered something that cannot work.
func (r *Registry) Descriptors(served ...Mode) []Descriptor {
	out := make([]Descriptor, 0, len(r.entries))
	for _, e := range r.entries {
		modes := intersect(e.backend.Delivery(), served)
		if len(modes) == 0 {
			continue
		}
		out = append(out, Descriptor{Definition: e.contract.Definition, Delivery: modes})
	}
	return out
}

// Serves reports whether at least one registered event can be delivered in one
// of the served modes.
func (r *Registry) Serves(served ...Mode) bool {
	return len(r.Descriptors(served...)) > 0
}

func intersect(have, want []Mode) []Mode {
	var out []Mode
	for _, m := range have {
		if slices.Contains(want, m) {
			out = append(out, m)
		}
	}
	return out
}

// PollParams are the parameters of one poll.
type PollParams struct {
	Name      string
	Arguments json.RawMessage
	// Cursor is the client's cursor; nil or empty starts from now.
	Cursor    *string
	MaxAge    time.Duration
	MaxEvents int
}

// PollOutcome is the result of one poll, with the cursor already encoded.
type PollOutcome struct {
	Events    []Occurrence
	Cursor    string
	Truncated bool
	HasMore   bool
	NextPoll  time.Duration
}

// Poll validates the subscription, resolves the client's cursor and asks the
// event's poller for the next batch.
func (r *Registry) Poll(ctx context.Context, p PollParams) (*PollOutcome, error) {
	idx, ok := r.byName[p.Name]
	if !ok {
		return nil, NotFound("event", fmt.Sprintf("unknown event %q", p.Name))
	}
	e := r.entries[idx]
	if e.backend.Poller == nil {
		return nil, Unsupported(fmt.Sprintf("event %q does not support poll delivery", p.Name),
			map[string]any{"feature": "delivery", "reason": "poll"})
	}

	maxEvents := p.MaxEvents
	switch {
	case maxEvents < 0:
		return nil, InvalidParams("maxEvents must be positive")
	case maxEvents == 0:
		maxEvents = DefaultMaxEvents
	case maxEvents > MaxEventsLimit:
		maxEvents = MaxEventsLimit
	}
	if p.MaxAge < 0 {
		return nil, InvalidParams("maxAgeMs must not be negative")
	}

	sub, err := e.contract.Subscribe(p.Arguments)
	if err != nil {
		return nil, err
	}

	var state json.RawMessage
	if p.Cursor != nil && *p.Cursor != "" {
		if state, err = decodeCursor(*p.Cursor, sub); err != nil {
			return nil, err
		}
	}

	res, err := e.backend.Poller.Poll(ctx, sub, PollRequest{State: state, MaxEvents: maxEvents, MaxAge: p.MaxAge})
	if err != nil {
		return nil, err
	}
	if len(res.Events) > maxEvents {
		return nil, fmt.Errorf("events: backend for %q returned %d events for a limit of %d", p.Name, len(res.Events), maxEvents)
	}
	for i := range res.Events {
		if res.Events[i].EventID == "" {
			return nil, fmt.Errorf("events: backend for %q returned an occurrence without an eventId", p.Name)
		}
		res.Events[i].Name = p.Name
	}
	cursor, err := encodeCursor(sub, res.State)
	if err != nil {
		return nil, err
	}

	// A backlog is drained at once unless reading more needs another upstream
	// request the source must wait for, such as X-Poll-Interval or a rate
	// limit's retry. Clients ignore nextPollMs while hasMore is set, so the
	// backlog is then reported as not yet available; the cursor keeps its place.
	hasMore, next := res.HasMore, res.NextPoll
	switch {
	case hasMore && next > 0 && !res.Paced:
		hasMore = false
	case hasMore:
		next = 0
	case next <= 0:
		next = DefaultNextPoll
	}
	events := res.Events
	if events == nil {
		events = []Occurrence{}
	}
	return &PollOutcome{Events: events, Cursor: cursor, Truncated: res.Truncated, HasMore: hasMore, NextPoll: next}, nil
}

// cursorEnvelope is the cursor's wire form. It is bound to its subscription so
// a cursor from one subscription cannot silently position another.
type cursorEnvelope struct {
	Version      int             `json:"v"`
	Subscription string          `json:"k"`
	State        json.RawMessage `json:"s,omitempty"`
}

const cursorVersion = 1

func encodeCursor(sub Subscription, state json.RawMessage) (string, error) {
	// An explicit null keeps "no state yet" distinct from "start from now",
	// which a nil state on the next poll would otherwise mean.
	if len(state) == 0 {
		state = json.RawMessage("null")
	}
	raw, err := json.Marshal(cursorEnvelope{Version: cursorVersion, Subscription: sub.Key, State: state})
	if err != nil {
		return "", fmt.Errorf("encoding cursor for %q: %w", sub.Event, err)
	}
	cursor := base64.RawURLEncoding.EncodeToString(raw)
	if len(cursor) > MaxCursorLength {
		return "", ResourceExhausted("the subscription position is too large to represent as a cursor", "cursorLength", MaxCursorLength)
	}
	return cursor, nil
}

func decodeCursor(cursor string, sub Subscription) (json.RawMessage, error) {
	if len(cursor) > MaxCursorLength {
		return nil, InvalidParams("cursor exceeds the maximum length of %d", MaxCursorLength)
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return nil, InvalidParams("cursor is not valid")
	}
	var env cursorEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Version != cursorVersion {
		return nil, InvalidParams("cursor is not valid")
	}
	if env.Subscription != sub.Key {
		return nil, InvalidParams("cursor belongs to a different subscription")
	}
	return env.State, nil
}
