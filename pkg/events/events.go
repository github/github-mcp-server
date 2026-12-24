// Package events implements the server side of the MCP Events extension
// (io.modelcontextprotocol/events) for poll delivery.
//
// The package is deliberately independent of any event source. It separates
// three concerns so each can change without disturbing the others:
//
//   - A [Contract] is the client-facing definition of an event type: its name,
//     argument and payload schemas, and the validation that turns raw
//     subscription arguments into a canonical form.
//   - A [Backend] is whatever produces occurrences for a contract. A backend
//     that can answer polls supplies a [Poller]; one that cannot leaves it
//     nil and is simply not offered for polling, so no backend ever has to
//     implement a poll method it cannot honour.
//   - A [Registry] pairs contracts with backends, and [Publisher] serves the
//     registry over events/list and events/poll.
//
// Replacing a backend therefore never changes what a client sees: the
// definitions, event identifiers and cursor handling stay in the contract and
// the registry.
package events

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
)

// ExtensionID is the capability extension identifier.
const ExtensionID = "io.modelcontextprotocol/events"

// Method names defined by the extension.
const (
	MethodList = "events/list"
	MethodPoll = "events/poll"
)

// ProtocolVersion is the first protocol version the extension is defined for.
const ProtocolVersion = "2026-07-28"

// Mode is a delivery mode an event type can offer.
type Mode string

// Delivery modes defined by the extension.
const (
	ModePoll    Mode = "poll"
	ModePush    Mode = "push"
	ModeWebhook Mode = "webhook"
)

// Limits applied to every poll, whichever backend serves it.
const (
	// DefaultMaxEvents is the batch size used when a client sets no maxEvents.
	DefaultMaxEvents = 50
	// MaxEventsLimit caps the batch size a client may request.
	MaxEventsLimit = 100
	// DefaultNextPoll is the interval recommended to a client once it has
	// caught up, when a backend states no preference.
	DefaultNextPoll = 30 * time.Second
	// MaxCursorLength bounds the size of a cursor the server will accept or
	// issue. Cursors carry the backend's position, so a bound also bounds the
	// state a backend may keep.
	MaxCursorLength = 2048
)

// Definition is the client-facing description of an event type.
type Definition struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description"`
	// InputSchema describes the subscription arguments.
	InputSchema *jsonschema.Schema `json:"inputSchema"`
	// PayloadSchema describes the data of delivered occurrences.
	PayloadSchema *jsonschema.Schema `json:"payloadSchema"`
	Meta          map[string]any     `json:"_meta,omitempty"`
}

// Descriptor is a Definition as listed to a client, with the delivery modes the
// server serves for it.
type Descriptor struct {
	Definition
	Delivery []Mode `json:"delivery"`
}

// Occurrence is one delivered event.
type Occurrence struct {
	// EventID identifies the upstream event, and must be the same however the
	// event reaches a client, so that a consumer can deduplicate.
	EventID   string    `json:"eventId"`
	Name      string    `json:"name"`
	Timestamp time.Time `json:"timestamp"`
	Data      any       `json:"data"`
}

// Subscription is a validated, canonical subscription: an event type and the
// arguments a client supplied for it.
type Subscription struct {
	Event string
	// Arguments holds the contract's normalized arguments value.
	Arguments any
	// Key identifies the subscription. It is derived from the event name and
	// the canonical form of the arguments, so equivalent arguments share a key.
	Key string
}

// Contract is the definition of an event type together with the validation of
// its subscription arguments. It holds no behaviour tied to an event source.
type Contract struct {
	Definition Definition
	resolved   *jsonschema.Resolved
	decode     func(json.RawMessage) (any, error)
}

// NewContract builds a contract whose arguments decode into A. Raw arguments
// are first validated against the definition's input schema; normalize then
// applies the rules a schema cannot express and returns the canonical value.
// normalize may be nil.
func NewContract[A any](def Definition, normalize func(A) (A, error)) (*Contract, error) {
	if def.Name == "" {
		return nil, fmt.Errorf("event definition has no name")
	}
	if def.InputSchema == nil || def.PayloadSchema == nil {
		return nil, fmt.Errorf("event %q must define input and payload schemas", def.Name)
	}
	resolved, err := def.InputSchema.Resolve(nil)
	if err != nil {
		return nil, fmt.Errorf("event %q input schema: %w", def.Name, err)
	}
	if _, err := def.PayloadSchema.Resolve(nil); err != nil {
		return nil, fmt.Errorf("event %q payload schema: %w", def.Name, err)
	}
	return &Contract{
		Definition: def,
		resolved:   resolved,
		decode: func(raw json.RawMessage) (any, error) {
			var args A
			if err := json.Unmarshal(raw, &args); err != nil {
				return nil, err
			}
			if normalize == nil {
				return args, nil
			}
			return normalize(args)
		},
	}, nil
}

// MustContract is NewContract for package-level definitions, panicking on a
// malformed definition, which is a programming error.
func MustContract[A any](def Definition, normalize func(A) (A, error)) *Contract {
	c, err := NewContract(def, normalize)
	if err != nil {
		panic(err)
	}
	return c
}

// Subscribe validates raw arguments and returns the canonical subscription.
// Failures are InvalidParams errors.
func (c *Contract) Subscribe(arguments json.RawMessage) (Subscription, error) {
	if len(arguments) == 0 || string(arguments) == "null" {
		arguments = json.RawMessage("{}")
	}
	var instance any
	if err := json.Unmarshal(arguments, &instance); err != nil {
		return Subscription{}, InvalidParams("arguments are not valid JSON: %v", err)
	}
	if err := c.resolved.Validate(instance); err != nil {
		return Subscription{}, InvalidParams("arguments do not match the input schema of %s: %v", c.Definition.Name, err)
	}
	args, err := c.decode(arguments)
	if err != nil {
		return Subscription{}, InvalidParams("invalid arguments for %s: %v", c.Definition.Name, err)
	}
	canonical, err := json.Marshal(args)
	if err != nil {
		return Subscription{}, fmt.Errorf("encoding arguments for %s: %w", c.Definition.Name, err)
	}
	sum := sha256.Sum256(append([]byte(c.Definition.Name+"\n"), canonical...))
	return Subscription{
		Event:     c.Definition.Name,
		Arguments: args,
		Key:       hex.EncodeToString(sum[:12]),
	}, nil
}

// PollRequest is what a Poller is asked for. Cursor handling belongs to the
// registry: a backend sees only its own opaque State.
type PollRequest struct {
	// State is the backend state from the previous result, or nil to start
	// from now.
	State json.RawMessage
	// MaxEvents is the most occurrences to return; always at least one.
	MaxEvents int
	// MaxAge, when positive, asks the backend not to replay events older than
	// this. It is ignored when State is nil. A client's maxAgeMs of zero
	// arrives as the smallest positive duration, so it floors replay at now.
	MaxAge time.Duration
}

// PollResult is a backend's answer to a poll.
type PollResult struct {
	// Events are the occurrences, oldest first, at most PollRequest.MaxEvents.
	Events []Occurrence
	// State is the position after Events. It must advance during quiet
	// periods, and must stay small: it is carried in the client's cursor.
	State json.RawMessage
	// Truncated reports that delivery resumed from a later position than the
	// client's cursor, so events may have been skipped.
	Truncated bool
	// HasMore reports that more events are available now.
	HasMore bool
	// NextPoll recommends how long to wait before the next poll. Zero means
	// at once when HasMore is set and DefaultNextPoll otherwise. A positive
	// value, such as an upstream's requested interval, also holds back a
	// backlog: the client is told to wait it out instead of draining, so a
	// source whose backlog needs no further upstream request leaves it zero.
	NextPoll time.Duration
	// Paced reports that a positive NextPoll is only the backend's own pace,
	// chosen to bound what polling costs, rather than an interval its upstream
	// asked for, such as X-Poll-Interval or a rate limit's retry. A backlog is
	// then drained at once, and a poller told of changes some other way, such
	// as by webhook forwarding, may read sooner; otherwise it waits NextPoll
	// out.
	Paced bool
}

// Poller answers polls for a subscription. A poll must return promptly: it
// reads what is available and never waits for new events.
type Poller interface {
	Poll(ctx context.Context, sub Subscription, req PollRequest) (PollResult, error)
}

// TypedPoller adapts a poll function over a contract's argument type A to a
// Poller, so a backend states its arguments type once instead of asserting it.
type TypedPoller[A any] func(ctx context.Context, args A, req PollRequest) (PollResult, error)

// Poll implements Poller.
func (p TypedPoller[A]) Poll(ctx context.Context, sub Subscription, req PollRequest) (PollResult, error) {
	args, ok := sub.Arguments.(A)
	if !ok {
		return PollResult{}, fmt.Errorf("event %q: backend expects %T arguments, got %T", sub.Event, *new(A), sub.Arguments)
	}
	return p(ctx, args, req)
}

// Backend produces occurrences for a contract.
type Backend struct {
	// Poller serves events/poll. It is nil when the backend cannot answer
	// polls, for example when it only delivers by webhook; such an event is
	// then not offered for polling.
	Poller Poller
}

// Delivery lists the delivery modes the backend can serve.
func (b Backend) Delivery() []Mode {
	if b.Poller != nil {
		return []Mode{ModePoll}
	}
	return nil
}
