package events

import (
	"encoding/json"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"

	"github.com/google/jsonschema-go/jsonschema"
)

const (
	// paramHeaderAnnotation marks a subscription argument that is mirrored
	// into an Mcp-Param-{Name} request header, as on tool parameters.
	paramHeaderAnnotation = "x-mcp-header"
	paramHeaderPrefix     = "Mcp-Param-"
	// maxSafeInteger bounds the integers a header can mirror exactly.
	maxSafeInteger = 1<<53 - 1
)

// ValidateParamHeaders applies the Streamable HTTP rule for arguments that an
// event's inputSchema marks with x-mcp-header, so an intermediary that routes
// or applies policy by those headers sees what the poll asks for. Each such
// argument that has a value must be mirrored in an Mcp-Param-{Name} header,
// sent once and agreeing with the argument, directly or in the Base64
// sentinel form; no header may be sent for an argument that is absent or
// null. A violation is a HeaderMismatch error. Like ValidateNameHeader, it
// applies only to requests the extension serves.
func ValidateParamHeaders(header http.Header, schema *jsonschema.Schema, arguments json.RawMessage) error {
	if schema == nil {
		return nil
	}
	var args map[string]json.RawMessage
	if len(arguments) > 0 {
		// Arguments that are not an object are left to argument validation;
		// every mirrored argument is then absent.
		_ = json.Unmarshal(arguments, &args)
	}
	return validateParamHeadersIn(header, schema.Properties, args)
}

func validateParamHeadersIn(header http.Header, props map[string]*jsonschema.Schema, args map[string]json.RawMessage) error {
	for _, name := range slices.Sorted(maps.Keys(props)) {
		prop := props[name]
		if prop == nil {
			continue
		}
		raw, present := args[name]
		if present && string(raw) == "null" {
			present = false
		}
		if headerName, ok := prop.Extra[paramHeaderAnnotation].(string); ok && headerName != "" {
			if err := validateParamHeader(header, paramHeaderPrefix+headerName, raw, present); err != nil {
				return err
			}
		}
		if len(prop.Properties) > 0 {
			var nested map[string]json.RawMessage
			if present {
				_ = json.Unmarshal(raw, &nested)
			}
			if err := validateParamHeadersIn(header, prop.Properties, nested); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateParamHeader(header http.Header, name string, raw json.RawMessage, present bool) error {
	values := header.Values(name)
	switch {
	case len(values) == 0 && present:
		return HeaderMismatch(name + " header is missing for an argument it mirrors")
	case len(values) == 0:
		return nil
	case len(values) > 1:
		return HeaderMismatch(name + " header must not be repeated")
	case !present:
		return HeaderMismatch(name + " header was sent for an argument that is absent or null")
	}
	decoded, ok := decodeHeaderValue(values[0])
	if !ok {
		return HeaderMismatch(name + " header contains invalid Base64 encoding")
	}
	if !headerMirrors(decoded, raw) {
		return HeaderMismatch(name + " header does not match the argument it mirrors")
	}
	return nil
}

// headerMirrors reports whether a decoded header value is the one the
// transport derives from a string, boolean or integer argument.
func headerMirrors(value string, raw json.RawMessage) bool {
	var arg any
	if err := json.Unmarshal(raw, &arg); err != nil {
		return false
	}
	switch arg := arg.(type) {
	case string:
		return value == arg
	case bool:
		return value == strconv.FormatBool(arg)
	case float64:
		if arg != math.Trunc(arg) || math.Abs(arg) > maxSafeInteger {
			return false
		}
		n, err := strconv.ParseFloat(value, 64)
		return err == nil && n == arg
	}
	return false
}

// ValidateParamHeaders checks the Mcp-Param-* headers of a poll of the named
// event against its arguments, as the package function does. An unknown event
// is left for Poll to report.
func (r *Registry) ValidateParamHeaders(header http.Header, name string, arguments json.RawMessage) error {
	idx, ok := r.byName[name]
	if !ok {
		return nil
	}
	return ValidateParamHeaders(header, r.entries[idx].contract.Definition.InputSchema, arguments)
}
