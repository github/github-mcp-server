package events

import (
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// JSON-RPC error codes the extension defines. InvalidParams reuses the base
// protocol's code.
const (
	CodeHeaderMismatch    = -32020
	CodeNotFound          = -32023
	CodeForbidden         = -32024
	CodeResourceExhausted = -32025
	CodeUnsupported       = -32026
)

// InvalidParams reports malformed or unacceptable request parameters,
// including a cursor the server cannot honour.
func InvalidParams(format string, args ...any) error {
	return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf(format, args...)}
}

// NotFound reports that a named event type or subscription target does not
// exist for this caller. kind is "event" for an unknown event type and
// "subscription" for an upstream resource the arguments point at.
func NotFound(kind, message string) error {
	return dataError(CodeNotFound, message, map[string]any{"kind": kind})
}

// Forbidden reports that the caller is not authorised to receive the event.
func Forbidden(message string) error {
	return dataError(CodeForbidden, message, nil)
}

// ResourceExhausted reports that a server-side limit was reached. limit names
// the limit and ceiling is its value, left out when unknown (zero).
func ResourceExhausted(message, limit string, ceiling int) error {
	data := map[string]any{"limit": limit}
	if ceiling > 0 {
		data["max"] = ceiling
	}
	return dataError(CodeResourceExhausted, message, data)
}

// Unsupported reports a request for a feature the server does not offer.
func Unsupported(message string, data map[string]any) error {
	return dataError(CodeUnsupported, message, data)
}

// HeaderMismatch reports that an HTTP header does not agree with the request
// body it mirrors.
func HeaderMismatch(message string) error {
	return dataError(CodeHeaderMismatch, message, nil)
}

func dataError(code int64, message string, data map[string]any) error {
	e := &jsonrpc.Error{Code: code, Message: message}
	if data != nil {
		// The data is built from constants and integers, so it always encodes.
		e.Data, _ = json.Marshal(data)
	}
	return e
}
