package events

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	ghcontext "github.com/github/github-mcp-server/v2/pkg/context"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// resultTypeComplete marks a result as whole rather than a fragment of a
// multi-part response.
const resultTypeComplete = "complete"

// SupportsProtocol reports whether a protocol version is one the extension is
// defined for: 2026-07-28 or later. An unknown (empty) version is treated as
// older, the conservative reading. Versions are ISO dates, so they order
// lexically.
func SupportsProtocol(version string) bool {
	return version >= ProtocolVersion
}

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
	ResultType string       `json:"resultType"`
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
	ResultType string       `json:"resultType"`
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
//
// The extension exists from protocol version 2026-07-28. Connections that
// negotiate an earlier version are not offered it: the capability is removed
// from their initialize result and the methods are unknown to them.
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
	s.AddReceivingMiddleware(p.gateByProtocol)
	return nil
}

func (p *Publisher) handleList(_ context.Context, _ *mcp.ServerSession, params *ListParams) (*ListResult, error) {
	if params != nil && params.Cursor != "" {
		return nil, InvalidParams("cursor is not valid: events/list has a single page")
	}
	return &ListResult{ResultType: resultTypeComplete, Events: p.registry.Descriptors(ModePoll)}, nil
}

func (p *Publisher) handlePoll(ctx context.Context, _ *mcp.ServerSession, params *PollRequestParams) (*PollResultBody, error) {
	if params == nil || params.Name == "" {
		return nil, InvalidParams("name is required")
	}
	req := PollParams{Name: params.Name, Arguments: params.Arguments, Cursor: params.Cursor}
	if params.MaxAgeMs != nil {
		if *params.MaxAgeMs < 0 {
			return nil, InvalidParams("maxAgeMs must not be negative")
		}
		req.MaxAge = maxAge(*params.MaxAgeMs)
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
		ResultType: resultTypeComplete,
		Events:     out.Events,
		Cursor:     out.Cursor,
		Truncated:  out.Truncated,
		HasMore:    out.HasMore,
		NextPollMs: out.NextPoll.Milliseconds(),
	}, nil
}

// maxAge converts a non-negative maxAgeMs to the PollRequest.MaxAge that
// applies it. A value present but zero floors replay at now, so it becomes the
// smallest positive duration rather than zero, which means no floor. A window
// too large for a Duration is capped, never wrapped into a short one.
func maxAge(ms int64) time.Duration {
	switch {
	case ms == 0:
		return time.Nanosecond
	case ms > math.MaxInt64/int64(time.Millisecond):
		return math.MaxInt64
	}
	return time.Duration(ms) * time.Millisecond
}

// gateByProtocol confines the extension to the protocol versions it is defined
// for. On older revisions it is not served (events/list and events/poll are
// unknown methods) and not advertised: the capability is withdrawn from the
// initialize result, leaving every other capability intact. On revisions that
// serve it, it also enforces the Streamable HTTP rules that Mcp-Name carries
// the name of an events/poll request and that Mcp-Param-* headers agree with
// its arguments.
func (p *Publisher) gateByProtocol(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		switch method {
		case "initialize":
			result, err := next(ctx, method, req)
			if init, ok := result.(*mcp.InitializeResult); ok && err == nil && init != nil && !SupportsProtocol(init.ProtocolVersion) {
				if init.Capabilities != nil {
					delete(init.Capabilities.Extensions, ExtensionID)
					if len(init.Capabilities.Extensions) == 0 {
						init.Capabilities.Extensions = nil
					}
				}
			}
			return result, err
		case MethodList, MethodPoll:
			ss, _ := req.GetSession().(*mcp.ServerSession)
			if !SupportsProtocol(negotiatedVersion(ctx, requestMeta(req), ss)) {
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: fmt.Sprintf("method not found: %q", method)}
			}
			if poll, ok := req.GetParams().(*PollRequestParams); ok && method == MethodPoll && poll != nil {
				if extra := req.GetExtra(); extra != nil && extra.Header != nil {
					if err := ValidateNameHeader(extra.Header, poll.Name); err != nil {
						return nil, err
					}
					if err := p.registry.ValidateParamHeaders(extra.Header, poll.Name, poll.Arguments); err != nil {
						return nil, err
					}
				}
			}
		}
		return next(ctx, method, req)
	}
}

// requestMeta returns the _meta of an events request, which is where a
// 2026-07-28 client states its protocol version.
func requestMeta(req mcp.Request) mcp.Meta {
	switch params := req.GetParams().(type) {
	case *PollRequestParams:
		if params != nil {
			return params.Meta
		}
	case *ListParams:
		if params != nil {
			return params.Meta
		}
	}
	return nil
}

// ValidateNameHeader applies the Streamable HTTP routing rule for events/poll:
// the Mcp-Name header must be present once and carry params.name, directly or
// in the Base64 sentinel form. A violation is a HeaderMismatch error. It
// applies only to requests the extension serves, so callers must have settled
// the protocol version first.
func ValidateNameHeader(header http.Header, name string) error {
	values := header.Values("Mcp-Name")
	if len(values) != 1 {
		return HeaderMismatch("events/poll requires exactly one Mcp-Name header")
	}
	if decoded, ok := decodeHeaderValue(values[0]); !ok || decoded != name {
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
	// The delimiters overlap in "=?base64?=", which is no wrapper at all.
	if len(v) < len(prefix)+len(suffix) {
		return "", false
	}
	raw, err := base64.StdEncoding.DecodeString(v[len(prefix) : len(v)-len(suffix)])
	if err != nil {
		return "", false
	}
	return string(raw), true
}

// negotiatedVersion resolves the protocol version in force for one request,
// never from cached connection state alone: a stateless HTTP server records the
// version in the request context, and a 2026-07-28 client puts it in the
// request's _meta. The session's initialize parameters are consulted last, and
// only for a legacy version: they hold the version the client asked for, and
// initialize negotiates every request for 2026-07-28 or later down to a legacy
// one. The empty string means unknown, treated as older than the extension's
// protocol version.
func negotiatedVersion(ctx context.Context, meta mcp.Meta, ss *mcp.ServerSession) string {
	if info, ok := ghcontext.MCPMethod(ctx); ok && info != nil && info.ProtocolVersion != "" {
		return info.ProtocolVersion
	}
	if v, ok := meta[mcp.MetaKeyProtocolVersion].(string); ok && v != "" {
		return v
	}
	if ss != nil {
		if init := ss.InitializeParams(); init != nil && !SupportsProtocol(init.ProtocolVersion) {
			return init.ProtocolVersion
		}
	}
	return ""
}
