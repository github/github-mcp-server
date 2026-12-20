package inventory

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testLoggerDeps struct {
	logger *slog.Logger
}

func (d testLoggerDeps) Logger(context.Context) *slog.Logger { return d.logger }

func TestToolHandlerPanicBecomesToolError(t *testing.T) {
	panicking := NewServerTool(
		mcp.Tool{Name: "panicking_tool", InputSchema: &jsonschema.Schema{Type: "object"}},
		testToolsetMetadata("test"),
		func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var ref *struct{ SHA *string }
			_ = *ref.SHA // nil dereference, as on an unexpected API response
			return nil, nil
		},
	)
	healthy := NewServerTool(
		mcp.Tool{Name: "healthy_tool", InputSchema: &jsonschema.Schema{Type: "object"}},
		testToolsetMetadata("test"),
		func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		},
	)

	server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.1"}, nil)
	panicking.RegisterFunc(server, nil)
	healthy.RegisterFunc(server, nil)
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(context.Background(), st, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.1"}, nil)
	cs, err := client.Connect(context.Background(), ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })

	result, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "panicking_tool"})
	require.NoError(t, err)
	assert.True(t, result.IsError)
	require.Len(t, result.Content, 1)
	assert.Contains(t, result.Content[0].(*mcp.TextContent).Text, "panicking_tool")

	// The server is still serving.
	result, err = cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "healthy_tool"})
	require.NoError(t, err)
	assert.False(t, result.IsError)
}

func TestHandlerRecoversPanics(t *testing.T) {
	tool := NewServerTool(
		mcp.Tool{Name: "panicking_tool", InputSchema: &jsonschema.Schema{Type: "object"}},
		testToolsetMetadata("test"),
		func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			panic("boom")
		},
	)
	result, err := tool.Handler(nil)(context.Background(), &mcp.CallToolRequest{})
	require.NoError(t, err)
	assert.True(t, result.IsError)
}

func TestTypedToolPanicBecomesToolErrorInBothProtocolEras(t *testing.T) {
	const panicSentinel = "secret-sentinel-do-not-log-or-return"

	for _, tc := range []struct {
		name            string
		protocolVersion string
		wantStructured  bool
	}{
		{name: "modern", wantStructured: true},
		{name: "legacy", protocolVersion: "2025-11-25"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			tool := NewServerToolWithContextHandler(
				mcp.Tool{Name: "typed_panic_tool"},
				testToolsetMetadata("test"),
				func(_ context.Context, _ *mcp.CallToolRequest, input struct {
					Panic bool `json:"panic"`
				}) (*mcp.CallToolResult, struct {
					Value string `json:"value"`
				}, error) {
					if input.Panic {
						panic(panicSentinel)
					}
					return &mcp.CallToolResult{
						Content: []mcp.Content{&mcp.TextContent{Text: "healthy"}},
					}, struct {
						Value string `json:"value"`
					}{Value: "ok"}, nil
				},
			)
			server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.1"}, nil)
			tool.RegisterFunc(server, testLoggerDeps{logger: logger})
			client := connectTypedTestClient(t, server, tc.protocolVersion)

			result, err := client.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      "typed_panic_tool",
				Arguments: map[string]any{"panic": true},
			})
			require.NoError(t, err)
			require.True(t, result.IsError)
			require.Len(t, result.Content, 1)
			errorText := result.Content[0].(*mcp.TextContent).Text
			assert.Equal(t, "internal error: tool typed_panic_tool failed unexpectedly while handling the GitHub API response", errorText)
			assert.NotContains(t, errorText, panicSentinel)
			assert.Nil(t, result.StructuredContent)

			logOutput := logs.String()
			assert.Contains(t, logOutput, "tool=typed_panic_tool")
			assert.Contains(t, logOutput, "panic_type=string")
			assert.Contains(t, logOutput, "stack=")
			assert.NotContains(t, logOutput, panicSentinel)

			result, err = client.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      "typed_panic_tool",
				Arguments: map[string]any{"panic": false},
			})
			require.NoError(t, err)
			require.False(t, result.IsError)
			if tc.wantStructured {
				assert.NotNil(t, result.StructuredContent)
			} else {
				assert.Nil(t, result.StructuredContent)
			}
		})
	}
}
