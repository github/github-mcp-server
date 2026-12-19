package inventory

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// recoverToolPanic turns a panic in a tool handler into a tool error result.
//
// Tool handlers run on the server's request goroutine, so an unrecovered
// panic (for example a nil pointer dereference on an unexpected API response)
// terminates the whole process: every stdio session, or every client of the
// HTTP server, loses its connection because of one tool call.
func recoverToolPanic(toolName string) ToolHandlerMiddleware {
	return func(next mcp.ToolHandler) mcp.ToolHandler {
		return func(ctx context.Context, req *mcp.CallToolRequest) (result *mcp.CallToolResult, err error) {
			defer func() {
				if r := recover(); r != nil {
					slog.ErrorContext(ctx, "tool handler panicked", "tool", toolName, "panic", fmt.Sprint(r),
						"stack", string(debug.Stack()))
					result = &mcp.CallToolResult{
						IsError: true,
						Content: []mcp.Content{&mcp.TextContent{
							Text: fmt.Sprintf("internal error: tool %s failed unexpectedly while handling the GitHub API response", toolName),
						}},
					}
					err = nil
				}
			}()
			return next(ctx, req)
		}
	}
}
