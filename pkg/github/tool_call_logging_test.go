package github

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/observability"
	"github.com/github/github-mcp-server/v2/pkg/observability/metrics"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestToolCallLoggingMiddlewareLogsOnlySafeMetadata(t *testing.T) {
	tests := []struct {
		name        string
		result      *mcp.CallToolResult
		err         error
		wantOutcome string
	}{
		{
			name:        "success",
			result:      &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "RESPONSE_SENTINEL"}}},
			wantOutcome: "success",
		},
		{
			name:        "handler error",
			err:         errors.New("ERROR_SENTINEL"),
			wantOutcome: "error",
		},
		{
			name:        "tool error result",
			result:      &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "RESULT_ERROR_SENTINEL"}}},
			wantOutcome: "tool_error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var output strings.Builder
			logger := slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug}))
			exporters, err := observability.NewExporters(logger, metrics.NewNoopMetrics())
			require.NoError(t, err)
			deps := NewBaseDeps(nil, nil, nil, nil, translations.NullTranslationHelper, FeatureFlags{}, 0, nil, exporters)
			ctx := ContextWithDeps(context.Background(), deps)
			req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
				Name:      "safe_tool_name",
				Arguments: json.RawMessage(`{"secret":"ARGUMENT_SENTINEL"}`),
			}}

			handler := ToolCallLoggingMiddleware()(func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				deps := MustDepsFromContext(ctx)
				deps.Logger(ctx).Info("handler event")
				return tt.result, tt.err
			})

			result, gotErr := handler(ctx, req)
			assert.Equal(t, tt.result, result)
			assert.Equal(t, tt.err, gotErr)

			logs := output.String()
			assert.Contains(t, logs, `"msg":"tool call completed"`)
			assert.Contains(t, logs, `"mcp.method":"tools/call"`)
			assert.Contains(t, logs, `"mcp.tool":"safe_tool_name"`)
			assert.Contains(t, logs, `"outcome":"`+tt.wantOutcome+`"`)
			assert.Contains(t, logs, `"duration":`)
			for _, secret := range []string{
				"ARGUMENT_SENTINEL",
				"RESPONSE_SENTINEL",
				"ERROR_SENTINEL",
				"RESULT_ERROR_SENTINEL",
			} {
				assert.NotContains(t, logs, secret)
			}
		})
	}
}

func TestToolCallLoggingMiddlewareScopesLoggerPerRequest(t *testing.T) {
	var output strings.Builder
	logger := slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug}))
	exporters, err := observability.NewExporters(logger, metrics.NewNoopMetrics())
	require.NoError(t, err)
	deps := NewBaseDeps(nil, nil, nil, nil, translations.NullTranslationHelper, FeatureFlags{}, 0, nil, exporters)
	baseCtx := ContextWithDeps(context.Background(), deps)
	var requestLoggers []*slog.Logger
	handler := ToolCallLoggingMiddleware()(func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		requestLoggers = append(requestLoggers, deps.Logger(ctx))
		return &mcp.CallToolResult{}, nil
	})

	for _, name := range []string{"first_tool", "second_tool"} {
		_, err := handler(baseCtx, &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: name}})
		require.NoError(t, err)
	}

	require.Len(t, requestLoggers, 2)
	assert.NotSame(t, requestLoggers[0], requestLoggers[1])
	assert.Nil(t, observability.LoggerFromContext(baseCtx), "request-scoped logger must not leak into the base context")
	requestLoggers[0].Info("first scoped event")
	requestLoggers[1].Info("second scoped event")
	logs := strings.Split(output.String(), "\n")
	var firstLog, secondLog string
	for _, line := range logs {
		switch {
		case strings.Contains(line, `"msg":"first scoped event"`):
			firstLog = line
		case strings.Contains(line, `"msg":"second scoped event"`):
			secondLog = line
		}
	}
	assert.Contains(t, firstLog, `"mcp.tool":"first_tool"`)
	assert.NotContains(t, firstLog, `"mcp.tool":"second_tool"`)
	assert.Contains(t, secondLog, `"mcp.tool":"second_tool"`)
	assert.NotContains(t, secondLog, `"mcp.tool":"first_tool"`)
}

func TestNewMCPServerToolCallLoggingIsOptInForTypedAndRawTools(t *testing.T) {
	type input struct {
		Value string `json:"value"`
	}
	type result struct {
		OK bool `json:"ok"`
	}

	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "disabled_by_default", true: "enabled"}[enabled], func(t *testing.T) {
			var output strings.Builder
			logger := slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug}))
			exporters, err := observability.NewExporters(logger, metrics.NewNoopMetrics())
			require.NoError(t, err)
			deps := NewBaseDeps(nil, nil, nil, nil, translations.NullTranslationHelper, FeatureFlags{}, 0, nil, exporters)
			toolset := inventory.ToolsetMetadata{ID: "test", Default: true}

			typedTool := NewTool[input, result](
				toolset,
				mcp.Tool{Name: "typed_logging_tool"},
				inventory.ScopeAccess{},
				func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, _ input) (*mcp.CallToolResult, result, error) {
					deps.Logger(ctx).Info("typed handler event")
					return &mcp.CallToolResult{
						Content: []mcp.Content{&mcp.TextContent{Text: "TYPED_RESPONSE_SENTINEL"}},
					}, result{OK: true}, nil
				},
			)
			rawTool := inventory.NewServerTool(
				mcp.Tool{Name: "raw_logging_tool", InputSchema: &jsonschema.Schema{Type: "object"}},
				toolset,
				func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					requestLogger := observability.LoggerFromContext(ctx)
					if enabled {
						require.NotNil(t, requestLogger)
						requestLogger.Info("raw handler event")
					} else {
						assert.Nil(t, requestLogger)
					}
					return &mcp.CallToolResult{
						Content: []mcp.Content{&mcp.TextContent{Text: "RAW_RESPONSE_SENTINEL"}},
					}, nil
				},
			)
			inv, err := inventory.NewBuilder().SetTools([]inventory.ServerTool{typedTool, rawTool}).Build()
			require.NoError(t, err)

			server, err := NewMCPServer(context.Background(), &MCPServerConfig{
				Version:      "test",
				Translator:   translations.NullTranslationHelper,
				Logger:       logger,
				LogToolCalls: enabled,
			}, deps, inv)
			require.NoError(t, err)
			serverTransport, clientTransport := mcp.NewInMemoryTransports()
			serverSession, err := server.Connect(context.Background(), serverTransport, nil)
			require.NoError(t, err)
			defer serverSession.Close()
			client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
			session, err := client.Connect(context.Background(), clientTransport, nil)
			require.NoError(t, err)
			defer session.Close()

			_, err = session.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      "typed_logging_tool",
				Arguments: map[string]any{"value": "TYPED_ARGUMENT_SENTINEL"},
			})
			require.NoError(t, err)
			_, err = session.CallTool(context.Background(), &mcp.CallToolParams{Name: "raw_logging_tool"})
			require.NoError(t, err)

			logs := output.String()
			if enabled {
				assert.Contains(t, logs, `"mcp.tool":"typed_logging_tool"`)
				assert.Contains(t, logs, `"mcp.tool":"raw_logging_tool"`)
				assert.Contains(t, logs, `"msg":"tool call completed"`)
			} else {
				assert.NotContains(t, logs, `"msg":"tool call completed"`)
			}
			assert.NotContains(t, logs, "TYPED_ARGUMENT_SENTINEL")
			assert.NotContains(t, logs, "TYPED_RESPONSE_SENTINEL")
			assert.NotContains(t, logs, "RAW_RESPONSE_SENTINEL")
		})
	}
}
