package inventory

import (
	"context"
	"fmt"
	"slices"
	"time"

	ghcontext "github.com/github/github-mcp-server/v2/pkg/context"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ProtocolVersionMultiRoundTrip is the first MCP protocol version that supports
// multi-round-trip input requests.
const ProtocolVersionMultiRoundTrip = "2026-07-28"

// ElicitationMode identifies a client-supported elicitation interaction mode.
type ElicitationMode string

const (
	// ElicitationModeForm collects structured user input through the client.
	ElicitationModeForm ElicitationMode = "form"
	// ElicitationModeURL directs the user to an external URL.
	ElicitationModeURL ElicitationMode = "url"
)

type toolAvailability struct {
	minimumProtocolVersion  string
	requiredElicitationMode ElicitationMode
}

type toolFeatureDecision uint8

const (
	evaluateToolFeatureRule toolFeatureDecision = iota
	excludeToolBeforeFeatureRule
	includeToolWithoutFeatureRule
)

func (st *ServerTool) availability() toolAvailability {
	return toolAvailability{
		minimumProtocolVersion:  st.MinimumProtocolVersion,
		requiredElicitationMode: st.RequiredElicitationMode,
	}
}

func (a toolAvailability) unrestricted() bool {
	return a.minimumProtocolVersion == "" && a.requiredElicitationMode == ""
}

func featureDecisionForToolAvailability(ctx context.Context, availability toolAvailability) toolFeatureDecision {
	if availability.unrestricted() {
		return evaluateToolFeatureRule
	}
	info, ok := ghcontext.MCPMethod(ctx)
	if !ok || info == nil || (info.Method != MCPMethodToolsList && info.Method != MCPMethodToolsCall) {
		return evaluateToolFeatureRule
	}

	available, known := knownToolAvailability(info.ProtocolVersion, info.ClientCapabilities, availability)
	if !known || available {
		return evaluateToolFeatureRule
	}
	if info.Method == MCPMethodToolsCall {
		return includeToolWithoutFeatureRule
	}
	return excludeToolBeforeFeatureRule
}

func knownToolAvailability(protocolVersion string, capabilities *mcp.ClientCapabilities, availability toolAvailability) (bool, bool) {
	protocolKnown := availability.minimumProtocolVersion == "" || protocolVersion != ""
	if protocolKnown && !protocolVersionAllowed(protocolVersion, availability.minimumProtocolVersion) {
		return false, true
	}
	capabilitiesKnown := availability.requiredElicitationMode == "" || capabilities != nil
	if capabilitiesKnown && !elicitationModeSupported(capabilities, availability.requiredElicitationMode) {
		return false, true
	}
	if !protocolKnown || !capabilitiesKnown {
		return false, false
	}
	return true, true
}

func addToolAvailabilityMiddleware(server *mcp.Server, tools []ServerTool) {
	availabilityByName := make(map[string]toolAvailability)
	for _, tool := range tools {
		availability := tool.availability()
		if availability.unrestricted() {
			delete(availabilityByName, tool.Tool.Name)
		} else {
			// AddTool replaces an existing tool with the same name, so preserve
			// the availability metadata from the last registered definition too.
			availabilityByName[tool.Tool.Name] = availability
		}
	}
	if len(availabilityByName) == 0 {
		return
	}

	server.AddReceivingMiddleware(toolAvailabilityMiddleware(availabilityByName))
}

func toolAvailabilityMiddleware(availabilityByName map[string]toolAvailability) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			req, ok := request.(*mcp.ListToolsRequest)
			if !ok {
				return next(ctx, method, request)
			}
			result, err := next(ctx, method, request)
			if err != nil {
				return nil, err
			}
			list, ok := result.(*mcp.ListToolsResult)
			if !ok {
				return result, nil
			}

			var meta mcp.Meta
			if req.Params != nil {
				meta = req.Params.Meta
			}
			protocolVersion := effectiveProtocolVersion(meta, req.Session)
			capabilities := req.ClientCapabilities()
			tools := make([]*mcp.Tool, 0, len(list.Tools))
			for _, tool := range list.Tools {
				if toolAvailable(protocolVersion, capabilities, availabilityByName[tool.Name]) {
					tools = append(tools, tool)
				}
			}
			list.Tools = tools
			return list, nil
		}
	}
}

func (st *ServerTool) wrapAvailabilityCheck(next mcp.ToolHandler) mcp.ToolHandler {
	availability := st.availability()
	if availability.unrestricted() {
		return next
	}
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var meta mcp.Meta
		if req.Params != nil {
			meta = req.Params.Meta
		}
		protocolVersion := effectiveProtocolVersion(meta, req.Session)
		if toolAvailable(protocolVersion, req.ClientCapabilities(), availability) {
			return next(ctx, req)
		}
		return toolUnavailableResult(st.Tool.Name, protocolVersion, req.ClientCapabilities(), availability), nil
	}
}

func toolAvailable(protocolVersion string, capabilities *mcp.ClientCapabilities, availability toolAvailability) bool {
	return protocolVersionAllowed(protocolVersion, availability.minimumProtocolVersion) &&
		elicitationModeSupported(capabilities, availability.requiredElicitationMode)
}

// effectiveProtocolVersion resolves the protocol version actually in force for
// a request. Per-request _meta (SEP-2575) takes precedence because the SDK
// validates it against the server's supported versions. Legacy initialize
// sessions do not expose NegotiatedProtocolVersion on mcp.ServerSession, and
// req.ProtocolVersion() returns the raw client-requested InitializeParams value,
// so derive the negotiated legacy version using the SDK's own rules (capped
// below ProtocolVersionMultiRoundTrip).
func effectiveProtocolVersion(meta mcp.Meta, session *mcp.ServerSession) string {
	return effectiveProtocolVersionWithSupported(meta, session, mcp.SupportedProtocolVersions())
}

func effectiveProtocolVersionWithSupported(meta mcp.Meta, session *mcp.ServerSession, supported []string) string {
	if version := requestMetaProtocolVersion(meta); version != "" {
		return version
	}
	if session == nil {
		return ""
	}
	params := session.InitializeParams()
	if params == nil {
		return ""
	}
	return negotiatedLegacyProtocolVersion(params.ProtocolVersion, supported)
}

func negotiatedLegacyProtocolVersion(requested string, supported []string) string {
	if isSupportedProtocolVersion(requested, supported) && requested < ProtocolVersionMultiRoundTrip {
		return requested
	}
	var latest string
	for _, version := range supported {
		if isValidProtocolVersion(version) && version < ProtocolVersionMultiRoundTrip && version > latest {
			latest = version
		}
	}
	return latest
}

func isValidProtocolVersion(version string) bool {
	_, err := time.Parse(time.DateOnly, version)
	return err == nil
}

func isSupportedProtocolVersion(version string, supported []string) bool {
	return isValidProtocolVersion(version) && slices.Contains(supported, version)
}

func protocolVersionAllowed(protocolVersion, minimum string) bool {
	return protocolVersionAllowedWithSupported(protocolVersion, minimum, mcp.SupportedProtocolVersions())
}

func protocolVersionAllowedWithSupported(protocolVersion, minimum string, supported []string) bool {
	if minimum == "" {
		return true
	}
	if !isSupportedProtocolVersion(protocolVersion, supported) || !isSupportedProtocolVersion(minimum, supported) {
		return false
	}
	// Supported MCP protocol versions are validated ISO dates (YYYY-MM-DD), so
	// lexical ordering is chronological.
	return protocolVersion >= minimum
}

func elicitationModeSupported(capabilities *mcp.ClientCapabilities, requiredMode ElicitationMode) bool {
	if requiredMode == "" {
		return true
	}
	if capabilities == nil || capabilities.Elicitation == nil {
		return false
	}
	elicitation := capabilities.Elicitation
	switch requiredMode {
	case ElicitationModeForm:
		// An empty elicitation capability means form-only for compatibility.
		return elicitation.Form != nil || elicitation.URL == nil
	case ElicitationModeURL:
		return elicitation.URL != nil
	default:
		return false
	}
}

func toolUnavailableResult(name, protocolVersion string, capabilities *mcp.ClientCapabilities, availability toolAvailability) *mcp.CallToolResult {
	message := fmt.Sprintf("Tool %q is unavailable for this client.", name)
	switch {
	case !protocolVersionAllowed(protocolVersion, availability.minimumProtocolVersion):
		message = fmt.Sprintf(
			"Tool %q requires MCP protocol version %s or later.",
			name,
			availability.minimumProtocolVersion,
		)
	case !elicitationModeSupported(capabilities, availability.requiredElicitationMode):
		message = fmt.Sprintf(
			"Tool %q requires client support for %s elicitation.",
			name,
			availability.requiredElicitationMode,
		)
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: message}},
		IsError: true,
	}
}
