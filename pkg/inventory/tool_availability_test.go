package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"

	ghcontext "github.com/github/github-mcp-server/v2/pkg/context"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestToolAvailability(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		protocolVersion string
		capabilities    *mcp.ClientCapabilities
		wantTool        bool
		wantError       string
	}{
		{
			name:            "current protocol and form elicitation list and call tool",
			protocolVersion: ProtocolVersionMultiRoundTrip,
			capabilities: &mcp.ClientCapabilities{
				Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}},
			},
			wantTool: true,
		},
		{
			name:            "empty elicitation capability implies form support",
			protocolVersion: ProtocolVersionMultiRoundTrip,
			capabilities: &mcp.ClientCapabilities{
				Elicitation: &mcp.ElicitationCapabilities{},
			},
			wantTool: true,
		},
		{
			name:            "URL-only elicitation hides and refuses form tool",
			protocolVersion: ProtocolVersionMultiRoundTrip,
			capabilities: &mcp.ClientCapabilities{
				Elicitation: &mcp.ElicitationCapabilities{URL: &mcp.URLElicitationCapabilities{}},
			},
			wantError: "requires client support for form elicitation",
		},
		{
			name:            "missing elicitation capability hides and refuses form tool",
			protocolVersion: ProtocolVersionMultiRoundTrip,
			capabilities:    &mcp.ClientCapabilities{},
			wantError:       "requires client support for form elicitation",
		},
		{
			name:            "legacy protocol hides and refuses versioned tool",
			protocolVersion: "2025-11-25",
			capabilities: &mcp.ClientCapabilities{
				Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}},
			},
			wantTool:  false,
			wantError: "requires MCP protocol version 2026-07-28 or later",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var restrictedToolCalls int
			tools := []ServerTool{
				availabilityTestTool("always_available", "", "", nil),
				availabilityTestTool("restricted", ProtocolVersionMultiRoundTrip, ElicitationModeForm, func() {
					restrictedToolCalls++
				}),
			}
			inv, err := NewBuilder().
				SetTools(tools).
				WithToolsets([]string{"all"}).
				Build()
			require.NoError(t, err)

			server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.1"}, nil)
			inv.RegisterTools(context.Background(), server, nil)
			if tt.protocolVersion < ProtocolVersionMultiRoundTrip {
				server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
					return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
						if method == "server/discover" {
							return nil, errors.New("legacy server does not support discovery")
						}
						return next(ctx, method, request)
					}
				})
			}

			serverTransport, clientTransport := mcp.NewInMemoryTransports()
			serverSession, err := server.Connect(context.Background(), serverTransport, nil)
			require.NoError(t, err)
			t.Cleanup(func() { _ = serverSession.Close() })

			client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.1"}, &mcp.ClientOptions{
				Capabilities: tt.capabilities,
			})
			clientSession, err := client.Connect(context.Background(), clientTransport, nil)
			require.NoError(t, err)
			t.Cleanup(func() { _ = clientSession.Close() })

			listResult, err := clientSession.ListTools(context.Background(), nil)
			require.NoError(t, err)
			toolNames := make([]string, 0, len(listResult.Tools))
			for _, tool := range listResult.Tools {
				toolNames = append(toolNames, tool.Name)
			}
			assert.Contains(t, toolNames, "always_available")
			if tt.wantTool {
				assert.Contains(t, toolNames, "restricted")
			} else {
				assert.NotContains(t, toolNames, "restricted")
			}

			callResult, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{Name: "restricted"})
			require.NoError(t, err)
			if tt.wantTool {
				assert.False(t, callResult.IsError)
				assert.Equal(t, 1, restrictedToolCalls)
			} else {
				assert.True(t, callResult.IsError)
				assert.Zero(t, restrictedToolCalls)
				require.Len(t, callResult.Content, 1)
				text, ok := callResult.Content[0].(*mcp.TextContent)
				require.True(t, ok)
				assert.Contains(t, text.Text, tt.wantError)
				if tt.protocolVersion >= ProtocolVersionMultiRoundTrip {
					encoded, err := json.Marshal(callResult)
					require.NoError(t, err)
					assert.Contains(t, string(encoded), `"resultType":"complete"`)
				}
			}
		})
	}
}

func TestToolCallAvailabilitySkipsFeatureChecksOnlyWhenUnavailable(t *testing.T) {
	tests := []struct {
		name                    string
		minimumProtocolVersion  string
		requiredElicitationMode ElicitationMode
		methodInfo              *ghcontext.MCPMethodInfo
		clientCapabilities      *mcp.ClientCapabilities
		legacyProtocol          bool
		wantCheckerCalls        int
		wantHandlerCalls        int
		wantError               string
	}{
		{
			name:                   "protocol unavailable",
			minimumProtocolVersion: ProtocolVersionMultiRoundTrip,
			methodInfo: &ghcontext.MCPMethodInfo{
				Method:             MCPMethodToolsCall,
				ProtocolVersion:    "2025-11-25",
				ClientCapabilities: &mcp.ClientCapabilities{},
			},
			legacyProtocol:   true,
			wantError:        `Tool "restricted" requires MCP protocol version 2026-07-28 or later.`,
			wantCheckerCalls: 0,
		},
		{
			name:                    "elicitation unavailable",
			requiredElicitationMode: ElicitationModeForm,
			methodInfo: &ghcontext.MCPMethodInfo{
				Method:          MCPMethodToolsCall,
				ProtocolVersion: ProtocolVersionMultiRoundTrip,
				ClientCapabilities: &mcp.ClientCapabilities{
					Elicitation: &mcp.ElicitationCapabilities{URL: &mcp.URLElicitationCapabilities{}},
				},
			},
			clientCapabilities: &mcp.ClientCapabilities{
				Elicitation: &mcp.ElicitationCapabilities{URL: &mcp.URLElicitationCapabilities{}},
			},
			wantError:        `Tool "restricted" requires client support for form elicitation.`,
			wantCheckerCalls: 0,
		},
		{
			name:                    "eligible",
			minimumProtocolVersion:  ProtocolVersionMultiRoundTrip,
			requiredElicitationMode: ElicitationModeForm,
			methodInfo: &ghcontext.MCPMethodInfo{
				Method:          MCPMethodToolsCall,
				ProtocolVersion: ProtocolVersionMultiRoundTrip,
				ClientCapabilities: &mcp.ClientCapabilities{
					Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}},
				},
			},
			clientCapabilities: &mcp.ClientCapabilities{
				Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}},
			},
			wantCheckerCalls: 1,
			wantHandlerCalls: 1,
		},
		{
			name:                    "unknown metadata defers",
			minimumProtocolVersion:  ProtocolVersionMultiRoundTrip,
			requiredElicitationMode: ElicitationModeForm,
			methodInfo:              &ghcontext.MCPMethodInfo{Method: MCPMethodToolsCall},
			clientCapabilities: &mcp.ClientCapabilities{
				Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}},
			},
			wantCheckerCalls: 1,
			wantHandlerCalls: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkerCalls := 0
			handlerCalls := 0
			tool := availabilityTestTool(
				"restricted",
				tt.minimumProtocolVersion,
				tt.requiredElicitationMode,
				func() { handlerCalls++ },
			)
			if tt.wantError != "" {
				tool.Tool.Meta = map[string]any{"ui": map[string]any{"resourceUri": "ui://restricted"}}
			}
			tool.FeatureRule = NewFeatureRule([]FeatureFlag{"feature"}, func(featureAsBool FeatureResolver) bool {
				return featureAsBool("feature")
			})
			inv, err := NewBuilder().
				SetTools([]ServerTool{tool}).
				WithToolsets([]string{"all"}).
				WithFeatureChecker(func(context.Context, string) (bool, error) {
					time.Sleep(time.Millisecond)
					checkerCalls++
					return true, nil
				}).
				Build()
			require.NoError(t, err)

			ctx := ghcontext.WithMCPMethodInfo(context.Background(), tt.methodInfo)
			server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.1"}, nil)
			inv.ForMCPRequest(MCPMethodToolsCall, "restricted").RegisterTools(ctx, server, nil)
			require.Equal(t, tt.wantCheckerCalls, checkerCalls)
			if tt.legacyProtocol {
				server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
					return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
						if method == "server/discover" {
							return nil, errors.New("legacy server does not support discovery")
						}
						return next(ctx, method, request)
					}
				})
			}

			serverTransport, clientTransport := mcp.NewInMemoryTransports()
			serverSession, err := server.Connect(context.Background(), serverTransport, nil)
			require.NoError(t, err)
			t.Cleanup(func() { _ = serverSession.Close() })
			client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.1"}, &mcp.ClientOptions{
				Capabilities: tt.clientCapabilities,
			})
			clientSession, err := client.Connect(context.Background(), clientTransport, nil)
			require.NoError(t, err)
			t.Cleanup(func() { _ = clientSession.Close() })

			result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{Name: "restricted"})
			require.NoError(t, err)
			require.Equal(t, tt.wantCheckerCalls, checkerCalls)
			require.Equal(t, tt.wantHandlerCalls, handlerCalls)
			if tt.wantError == "" {
				assert.False(t, result.IsError)
				return
			}
			require.True(t, result.IsError)
			require.Len(t, result.Content, 1)
			content, ok := result.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			assert.Equal(t, tt.wantError, content.Text)
		})
	}
}

func TestProtocolVersionAllowedWithSupported(t *testing.T) {
	t.Parallel()

	supported := []string{"2027-01-01", ProtocolVersionMultiRoundTrip, "2025-11-25", "2025-03-26", "2027-02-30", "zzz"}
	for _, tc := range []struct {
		name    string
		version string
		minimum string
		want    bool
	}{
		{name: "no minimum allows empty", version: "", minimum: "", want: true},
		{name: "no minimum allows garbage", version: "zzz", minimum: "", want: true},
		{name: "exact minimum", version: ProtocolVersionMultiRoundTrip, minimum: ProtocolVersionMultiRoundTrip, want: true},
		{name: "newer supported", version: "2027-01-01", minimum: ProtocolVersionMultiRoundTrip, want: true},
		{name: "older supported", version: "2025-11-25", minimum: ProtocolVersionMultiRoundTrip, want: false},
		{name: "empty version fails closed", version: "", minimum: ProtocolVersionMultiRoundTrip, want: false},
		{name: "unknown future version fails closed", version: "2099-01-01", minimum: ProtocolVersionMultiRoundTrip, want: false},
		{name: "lexical trick zzz fails closed even if listed", version: "zzz", minimum: ProtocolVersionMultiRoundTrip, want: false},
		{name: "invalid date fails closed even if listed", version: "2027-02-30", minimum: ProtocolVersionMultiRoundTrip, want: false},
		{name: "unknown minimum fails closed", version: "2027-01-01", minimum: "2028-01-01", want: false},
		{name: "invalid minimum fails closed even if listed", version: "2027-01-01", minimum: "zzz", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, protocolVersionAllowedWithSupported(tc.version, tc.minimum, supported))
		})
	}
	assert.False(t, protocolVersionAllowedWithSupported(ProtocolVersionMultiRoundTrip, ProtocolVersionMultiRoundTrip, nil))

	for _, version := range mcp.SupportedProtocolVersions() {
		want := version >= ProtocolVersionMultiRoundTrip
		assert.Equal(t, want, protocolVersionAllowed(version, ProtocolVersionMultiRoundTrip), "SDK-supported version %q", version)
	}
	for _, version := range []string{"", "zzz", "2027-02-30", "2099-01-01"} {
		assert.False(t, protocolVersionAllowed(version, ProtocolVersionMultiRoundTrip), "unknown version %q", version)
	}
}

func TestNegotiatedLegacyProtocolVersion(t *testing.T) {
	t.Parallel()

	supported := []string{ProtocolVersionMultiRoundTrip, "2025-11-25", "2025-03-26", "2024-11-05", "zzz", "2025-02-30"}
	for _, tc := range []struct {
		name      string
		requested string
		supported []string
		want      string
	}{
		{name: "supported legacy version kept", requested: "2025-03-26", supported: supported, want: "2025-03-26"},
		{name: "modern version capped to latest legacy", requested: ProtocolVersionMultiRoundTrip, supported: supported, want: "2025-11-25"},
		{name: "garbage version capped to latest legacy", requested: "zzz", supported: supported, want: "2025-11-25"},
		{name: "future version capped to latest legacy", requested: "2099-01-01", supported: supported, want: "2025-11-25"},
		{name: "empty requested capped to latest legacy", requested: "", supported: supported, want: "2025-11-25"},
		{name: "no legacy versions returns empty", requested: ProtocolVersionMultiRoundTrip, supported: []string{ProtocolVersionMultiRoundTrip}, want: ""},
		{name: "nil supported returns empty", requested: "2025-11-25", supported: nil, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, negotiatedLegacyProtocolVersion(tc.requested, tc.supported))
		})
	}
}

func TestKnownToolAvailabilityRejectsUnknownProtocolVersion(t *testing.T) {
	t.Parallel()

	available, known := knownToolAvailability(
		"zzz",
		&mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}}},
		toolAvailability{minimumProtocolVersion: ProtocolVersionMultiRoundTrip, requiredElicitationMode: ElicitationModeForm},
	)
	assert.False(t, available)
	assert.True(t, known)
}

func TestToolAvailabilityNilParamsFailClosed(t *testing.T) {
	t.Parallel()

	availability := toolAvailability{minimumProtocolVersion: ProtocolVersionMultiRoundTrip}
	middleware := toolAvailabilityMiddleware(map[string]toolAvailability{"restricted": availability})
	result, err := middleware(func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "restricted"}}}, nil
	})(context.Background(), MCPMethodToolsList, &mcp.ListToolsRequest{})
	require.NoError(t, err)
	assert.Empty(t, result.(*mcp.ListToolsResult).Tools)

	var calls int
	tool := availabilityTestTool("restricted", ProtocolVersionMultiRoundTrip, "", func() { calls++ })
	wrapped := tool.wrapAvailabilityCheck(tool.HandlerFunc(nil))
	callResult, err := wrapped(context.Background(), &mcp.CallToolRequest{})
	require.NoError(t, err)
	require.True(t, callResult.IsError)
	assert.Zero(t, calls)
}

func TestToolAvailabilityUsesNegotiatedLegacyVersionForRawClient(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		requestedVersion string
		capabilities     map[string]any
		useMeta          bool
		wantNegotiated   string
		wantTool         bool
		wantError        string
	}{
		{
			name:             "initialize requesting 2026-07-28 negotiates legacy and hides tool",
			requestedVersion: ProtocolVersionMultiRoundTrip,
			capabilities:     map[string]any{"elicitation": map[string]any{"form": map[string]any{}}},
			wantNegotiated:   "2025-11-25",
			wantTool:         false,
			wantError:        "requires MCP protocol version 2026-07-28 or later",
		},
		{
			name:             "initialize requesting zzz negotiates legacy and hides tool",
			requestedVersion: "zzz",
			capabilities:     map[string]any{"elicitation": map[string]any{}},
			wantNegotiated:   "2025-11-25",
			wantTool:         false,
			wantError:        "requires MCP protocol version 2026-07-28 or later",
		},
		{
			name:             "initialize requesting 2025-11-25 negotiates legacy and hides tool",
			requestedVersion: "2025-11-25",
			capabilities:     map[string]any{"elicitation": map[string]any{"form": map[string]any{}}},
			wantNegotiated:   "2025-11-25",
			wantTool:         false,
			wantError:        "requires MCP protocol version 2026-07-28 or later",
		},
		{
			name:             "per-request meta 2026-07-28 with form elicitation lists and calls tool",
			requestedVersion: ProtocolVersionMultiRoundTrip,
			capabilities:     map[string]any{"elicitation": map[string]any{"form": map[string]any{}}},
			useMeta:          true,
			wantTool:         true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var restrictedCalls int
			tools := []ServerTool{
				availabilityTestTool("always_available", "", "", nil),
				availabilityTestTool("restricted", ProtocolVersionMultiRoundTrip, ElicitationModeForm, func() {
					restrictedCalls++
				}),
			}
			inv, err := NewBuilder().
				SetTools(tools).
				WithToolsets([]string{"all"}).
				Build()
			require.NoError(t, err)

			server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.1"}, nil)
			inv.RegisterTools(context.Background(), server, nil)

			serverConn, clientConn := net.Pipe()
			t.Cleanup(func() {
				_ = clientConn.Close()
				_ = serverConn.Close()
			})

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			t.Cleanup(cancel)
			serverSession, err := server.Connect(ctx, &mcp.IOTransport{Reader: serverConn, Writer: serverConn}, nil)
			require.NoError(t, err)
			t.Cleanup(func() { _ = serverSession.Close() })

			encoder := json.NewEncoder(clientConn)
			decoder := json.NewDecoder(clientConn)
			id := 0
			call := func(method string, params map[string]any) json.RawMessage {
				t.Helper()
				id++
				require.NoError(t, encoder.Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"method":  method,
					"params":  params,
				}))
				var resp struct {
					Result json.RawMessage `json:"result"`
					Error  json.RawMessage `json:"error"`
				}
				require.NoError(t, decoder.Decode(&resp))
				require.Empty(t, resp.Error, "unexpected RPC error for %s: %s", method, string(resp.Error))
				return resp.Result
			}

			meta := map[string]any{}
			if tt.useMeta {
				meta = map[string]any{
					mcp.MetaKeyProtocolVersion:    tt.requestedVersion,
					mcp.MetaKeyClientCapabilities: tt.capabilities,
					mcp.MetaKeyClientInfo:         map[string]any{"name": "raw-client", "version": "0"},
				}
			} else {
				var initResult mcp.InitializeResult
				require.NoError(t, json.Unmarshal(call("initialize", map[string]any{
					"protocolVersion": tt.requestedVersion,
					"capabilities":    tt.capabilities,
					"clientInfo":      map[string]any{"name": "raw-client", "version": "0"},
				}), &initResult))
				assert.Equal(t, tt.wantNegotiated, initResult.ProtocolVersion)
				require.NoError(t, encoder.Encode(map[string]any{
					"jsonrpc": "2.0",
					"method":  "notifications/initialized",
				}))
			}

			listParams := map[string]any{}
			if len(meta) > 0 {
				listParams["_meta"] = meta
			}
			var listResult mcp.ListToolsResult
			require.NoError(t, json.Unmarshal(call("tools/list", listParams), &listResult))
			toolNames := make([]string, 0, len(listResult.Tools))
			for _, tool := range listResult.Tools {
				toolNames = append(toolNames, tool.Name)
			}
			assert.Contains(t, toolNames, "always_available")
			if tt.wantTool {
				assert.Contains(t, toolNames, "restricted")
			} else {
				assert.NotContains(t, toolNames, "restricted")
			}

			callParams := map[string]any{"name": "restricted"}
			if len(meta) > 0 {
				callParams["_meta"] = meta
			}
			var callResult struct {
				IsError bool `json:"isError"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			}
			require.NoError(t, json.Unmarshal(call("tools/call", callParams), &callResult))
			if tt.wantTool {
				assert.False(t, callResult.IsError)
				assert.Equal(t, 1, restrictedCalls)
			} else {
				assert.True(t, callResult.IsError)
				assert.Zero(t, restrictedCalls)
				require.Len(t, callResult.Content, 1)
				assert.Contains(t, callResult.Content[0].Text, tt.wantError)
			}
		})
	}
}

func availabilityTestTool(name, minimumProtocolVersion string, requiredElicitationMode ElicitationMode, onCall func()) ServerTool {
	return ServerTool{
		Tool: mcp.Tool{
			Name:        name,
			InputSchema: &jsonschema.Schema{Type: "object"},
		},
		Toolset: ToolsetMetadata{ID: "test"},
		HandlerFunc: func(any) mcp.ToolHandler {
			return func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				if onCall != nil {
					onCall()
				}
				return &mcp.CallToolResult{
					Content: []mcp.Content{&mcp.TextContent{Text: "called"}},
				}, nil
			}
		},
		MinimumProtocolVersion:  minimumProtocolVersion,
		RequiredElicitationMode: requiredElicitationMode,
	}
}
