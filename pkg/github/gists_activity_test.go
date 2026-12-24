package github

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/internal/toolsnaps"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_ListGistActivity(t *testing.T) {
	at := &github.Timestamp{Time: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	later := &github.Timestamp{Time: time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC)}
	owner := &github.User{Login: new("octo")}
	for _, tc := range []struct {
		tool    inventory.ServerTool
		route   string
		rows    any
		want    any
		failure string
	}{
		{
			tool:  ListGistCommits(translations.NullTranslationHelper),
			route: "GET /gists/abc1/commits",
			rows: []*github.GistCommit{nil, {
				Version: new("2b3c"), User: owner, CommittedAt: at, URL: new("https://api.github.com/gists/abc1/2b3c"),
				ChangeStatus: &github.CommitStats{Additions: new(3), Deletions: new(1), Total: new(4)},
			}},
			want:    []MinimalGistCommit{{Version: "2b3c", Author: "octo", CommittedAt: "2026-01-02T03:04:05Z", Additions: 3, Deletions: 1}},
			failure: "failed to list gist commits",
		},
		{
			tool:    ListGistForks(translations.NullTranslationHelper),
			route:   "GET /gists/abc1/forks",
			rows:    []*github.GistFork{{ID: new("f00d"), User: owner, CreatedAt: at, UpdatedAt: later, URL: new("https://api.github.com/gists/f00d")}},
			want:    []MinimalGistFork{{ID: "f00d", Owner: "octo", CreatedAt: "2026-01-02T03:04:05Z", UpdatedAt: "2026-01-03T03:04:05Z"}},
			failure: "failed to list gist forks",
		},
		{
			tool:  ListGistComments(translations.NullTranslationHelper),
			route: "GET /gists/abc1/comments",
			rows: []*github.GistComment{{
				ID: new(int64(42)), User: owner, CreatedAt: at, URL: new("https://api.github.com/gists/abc1/comments/42"),
				Body: new("looks\u200b good\u202e"),
			}},
			want:    []MinimalGistComment{{ID: 42, Author: "octo", Body: "looks good", CreatedAt: "2026-01-02T03:04:05Z"}},
			failure: "failed to list gist comments",
		},
	} {
		tool := tc.tool.Tool
		t.Run(tool.Name, func(t *testing.T) {
			assert.Equal(t, ToolsetMetadataGists.ID, tc.tool.Toolset.ID)
			assert.True(t, tool.Annotations.ReadOnlyHint)
			schema, ok := tool.InputSchema.(*jsonschema.Schema)
			require.True(t, ok)
			assert.Equal(t, []string{"gist_id"}, schema.Required)
			assert.Contains(t, schema.Properties, "page")
			assert.Contains(t, schema.Properties, "perPage")

			call := func(t *testing.T, handler http.HandlerFunc, args map[string]any) *mcp.CallToolResult {
				deps := BaseDeps{Client: mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{tc.route: handler}))}
				request := createMCPRequest(args)
				result, err := tc.tool.Handler(deps)(ContextWithDeps(context.Background(), deps), &request)
				require.NoError(t, err)
				return result
			}

			t.Run("lists a page", func(t *testing.T) {
				args := map[string]any{"gist_id": "abc1", "page": float64(2), "perPage": float64(5)}
				handler := expectQueryParams(t, map[string]string{"page": "2", "per_page": "5"}).andThen(mockResponse(t, http.StatusOK, tc.rows))

				// The registered tool advertises and validates its inferred output schema.
				deps := BaseDeps{Client: mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{tc.route: handler}))}
				inv, err := inventory.NewBuilder().SetTools([]inventory.ServerTool{tc.tool}).WithToolsets([]string{"all"}).Build()
				require.NoError(t, err)
				server := mcp.NewServer(&mcp.Implementation{Name: "gist-activity-test", Version: "v1"}, nil)
				server.AddReceivingMiddleware(InjectDepsMiddleware(deps))
				inv.RegisterTools(context.Background(), server, deps)
				session := connectCommentVisibilityClient(t, server, inventory.ProtocolVersionMultiRoundTrip)
				list, err := session.ListTools(context.Background(), nil)
				require.NoError(t, err)
				require.Len(t, list.Tools, 1)
				require.NotNil(t, list.Tools[0].OutputSchema)
				require.NoError(t, toolsnaps.Test(tool.Name, *list.Tools[0]))
				res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool.Name, Arguments: args})
				require.NoError(t, err)
				require.False(t, res.IsError)
				assert.JSONEq(t, mustMarshalJSON(t, tc.want), mustMarshalJSON(t, res.StructuredContent))

				result := call(t, handler, args)
				require.False(t, result.IsError)
				text := getTextResult(t, result).Text
				assert.JSONEq(t, mustMarshalJSON(t, tc.want), text)
				assert.NotContains(t, text, "api.github.com")
			})

			t.Run("reports API errors", func(t *testing.T) {
				result := call(t, mockResponse(t, http.StatusNotFound, map[string]string{"message": "Not Found"}), map[string]any{"gist_id": "abc1"})
				require.True(t, result.IsError)
				assert.Contains(t, getErrorResult(t, result).Text, tc.failure)
			})

			t.Run("rejects a gist ID that is not hexadecimal", func(t *testing.T) {
				for _, id := range []string{"", "abc1/comments", "../abc1"} {
					result := call(t, func(http.ResponseWriter, *http.Request) {
						t.Errorf("gist_id %q reached the API", id)
					}, map[string]any{"gist_id": id})
					require.True(t, result.IsError)
					assert.Contains(t, getErrorResult(t, result).Text, "gist_id must be a hexadecimal gist ID")
				}
			})
		})
	}
}
