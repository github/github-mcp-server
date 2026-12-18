package events

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	ghcontext "github.com/github/github-mcp-server/v2/pkg/context"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// resultTypeComplete marks a result as whole rather than a fragment of a
// multi-part response.
const resultTypeComplete = "complete"

// ListParams are the parameters of events/list.
type ListParams struct {
	mcp.ParamsBase
	// Cursor is an opaque pagination cursor from a previous result's
	// nextCursor. The server lists every event on one page, so it never issues
	// one.
	Cursor string `json:"cursor,omitempty"`
}

// ListResult is the result of events/list.
type ListResult struct {
	mcp.ResultBase
	// ResultType marks the result complete. It is omitted for protocol
	// versions that predate the attribute.
	ResultType string       `json:"resultType,omitempty"`
	Events     []Descriptor `json:"events"`
	NextCursor string       `json:"nextCursor,omitempty"`
}

// PollRequestParams are the parameters of events/poll.
type PollRequestParams struct {
	mcp.ParamsBase
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	// Cursor is null or absent to start from now.
	Cursor    *string `json:"cursor,omitempty"`
	MaxAgeMs  *int64  `json:"maxAgeMs,omitempty"`
	MaxEvents *int    `json:"maxEvents,omitempty"`
}

// PollResultBody is the result of events/poll.
type PollResultBody struct {
	mcp.ResultBase
	ResultType string       `json:"resultType,omitempty"`
	Events     []Occurrence `json:"events"`
	Cursor     string       `json:"cursor"`
	Truncated  bool         `json:"truncated"`
	HasMore    bool         `json:"hasMore"`
	NextPollMs int64        `json:"nextPollMs"`
}

// Publisher serves a registry over events/list and events/poll. It offers poll
// delivery only: events whose backend cannot poll are not listed.
//
// Declaring the extension commits a server to both methods, so DeclareCapability
// and Install belong together: declare the capability on the options used to
// build the server, then install the methods on the server itself. Both do
// nothing when the registry has no pollable event, which keeps a server from
// advertising an extension it cannot serve.
type Publisher struct {
	registry *Registry
}

// NewPublisher returns a publisher for a registry.
func NewPublisher(registry *Registry) *Publisher {
	return &Publisher{registry: registry}
}

// Enabled reports whether the publisher has anything to serve.
func (p *Publisher) Enabled() bool {
	return p != nil && p.registry != nil && p.registry.Serves(ModePoll)
}

// DeclareCapability adds the extension to a server's declared capabilities.
// The settings object is empty: the event list is static for a connection, so
// listChanged is not offered.
func (p *Publisher) DeclareCapability(caps *mcp.ServerCapabilities) {
	if caps == nil || !p.Enabled() {
		return
	}
	if caps.Extensions == nil {
		caps.Extensions = map[string]any{}
	}
	caps.Extensions[ExtensionID] = map[string]any{}
}

// Install registers the extension's methods on a server.
func (p *Publisher) Install(s *mcp.Server) error {
	if !p.Enabled() {
		return nil
	}
	if err := mcp.AddReceivingCustomMethod(s, MethodList, p.handleList); err != nil {
		return err
	}
	if err := mcp.AddReceivingCustomMethod(s, MethodPoll, p.handlePoll); err != nil {
		return err
	}
	s.AddReceivingMiddleware(requireNameHeader)
	return nil
}

func (p *Publisher) handleList(ctx context.Context, ss *mcp.ServerSession, params *ListParams) (*ListResult, error) {
	var meta mcp.Meta
	if params != nil {
		if params.Cursor != "" {
			return nil, InvalidParams("cursor is not valid: events/list has a single page")
		}
		meta = params.Meta
	}
	return &ListResult{
		ResultType: resultTypeFor(negotiatedVersion(ctx, meta, ss)),
		Events:     p.registry.Descriptors(ModePoll),
	}, nil
}

func (p *Publisher) handlePoll(ctx context.Context, ss *mcp.ServerSession, params *PollRequestParams) (*PollResultBody, error) {
	if params == nil || params.Name == "" {
		return nil, InvalidParams("name is required")
	}
	req := PollParams{Name: params.Name, Arguments: params.Arguments, Cursor: params.Cursor}
	if params.MaxAgeMs != nil {
		if *params.MaxAgeMs < 0 {
			return nil, InvalidParams("maxAgeMs must not be negative")
		}
		req.MaxAge = time.Duration(*params.MaxAgeMs) * time.Millisecond
	}
	if params.MaxEvents != nil {
		if *params.MaxEvents < 1 {
			return nil, InvalidParams("maxEvents must be positive")
		}
		req.MaxEvents = *params.MaxEvents
	}

	out, err := p.registry.Poll(ctx, req)
	if err != nil {
		return nil, err
	}
	return &PollResultBody{
		ResultType: resultTypeFor(negotiatedVersion(ctx, params.Meta, ss)),
		Events:     out.Events,
		Cursor:     out.Cursor,
		Truncated:  out.Truncated,
		HasMore:    out.HasMore,
		NextPollMs: out.NextPoll.Milliseconds(),
	}, nil
}

// requireNameHeader enforces, on Streamable HTTP, the rule that Mcp-Name must
// carry params.name of an events/poll request. The SDK applies the same rule
// to its own named methods but cannot know this one.
func requireNameHeader(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method == MethodPoll {
			if err := checkNameHeader(req); err != nil {
				return nil, err
			}
		}
		return next(ctx, method, req)
	}
}

func checkNameHeader(req mcp.Request) error {
	extra := req.GetExtra()
	if extra == nil || extra.Header == nil {
		return nil
	}
	// Standard headers exist only from the protocol version that defines them.
	if v := extra.Header.Get("Mcp-Protocol-Version"); v == "" || v < ProtocolVersion {
		return nil
	}
	params, ok := req.GetParams().(*PollRequestParams)
	if !ok || params == nil {
		return nil
	}
	values := extra.Header.Values("Mcp-Name")
	if len(values) != 1 {
		return HeaderMismatch("events/poll requires exactly one Mcp-Name header")
	}
	name, ok := decodeHeaderValue(values[0])
	if !ok || name != params.Name {
		return HeaderMismatch("Mcp-Name header does not match params.name")
	}
	return nil
}

// decodeHeaderValue undoes the =?base64?...?= wrapper a client applies to a
// value that is not header-safe.
func decodeHeaderValue(v string) (string, bool) {
	const prefix, suffix = "=?base64?", "?="
	if !strings.HasPrefix(v, prefix) || !strings.HasSuffix(v, suffix) {
		return v, true
	}
	raw, err := base64.StdEncoding.DecodeString(v[len(prefix) : len(v)-len(suffix)])
	if err != nil {
		return "", false
	}
	return string(raw), true
}

// negotiatedVersion resolves the protocol version in force for one request,
// never from cached connection state alone: a stateless HTTP server records the
// version in the request context, a 2026-07-28 client puts it in the request's
// _meta, and only then does the session's initialize result apply. The empty
// string means unknown, treated as older than the extension's protocol version.
func negotiatedVersion(ctx context.Context, meta mcp.Meta, ss *mcp.ServerSession) string {
	if info, ok := ghcontext.MCPMethod(ctx); ok && info != nil && info.ProtocolVersion != "" {
		return info.ProtocolVersion
	}
	if v, ok := meta[mcp.MetaKeyProtocolVersion].(string); ok && v != "" {
		return v
	}
	if ss != nil {
		if init := ss.InitializeParams(); init != nil {
			return init.ProtocolVersion
		}
	}
	return ""
}

func resultTypeFor(version string) string {
	if version >= ProtocolVersion {
		return resultTypeComplete
	}
	return ""
}
