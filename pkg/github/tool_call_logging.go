package github

import (
	"context"
	"log/slog"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/observability"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolCallLoggingMiddleware records a bounded completion event for a tool call.
// It logs only the tool name, duration, and outcome; arguments, results, and
// error messages are intentionally excluded.
func ToolCallLoggingMiddleware() inventory.ToolHandlerMiddleware {
	return func(next mcp.ToolHandler) mcp.ToolHandler {
		return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			deps, ok := DepsFromContext(ctx)
			if !ok {
				return next(ctx, req)
			}

			baseLogger := deps.Logger(ctx)
			if baseLogger == nil {
				return next(ctx, req)
			}

			logger := baseLogger.With("mcp.method", "tools/call")
			if req != nil && req.Params != nil && req.Params.Name != "" {
				logger = logger.With("mcp.tool", req.Params.Name)
			}
			ctx = observability.ContextWithLogger(ctx, logger)

			start := time.Now()
			result, err := next(ctx, req)
			outcome := "success"
			level := slog.LevelInfo
			switch {
			case err != nil:
				outcome = "error"
				level = slog.LevelError
			case result != nil && result.IsError:
				outcome = "tool_error"
				level = slog.LevelWarn
			}

			logger.LogAttrs(ctx, level, "tool call completed",
				slog.Duration("duration", time.Since(start)),
				slog.String("outcome", outcome),
			)
			return result, err
		}
	}
}
