package inventory

import (
	"context"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
