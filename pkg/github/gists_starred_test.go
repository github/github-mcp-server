package github

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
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

func Test_ListStarredGists(t *testing.T) {
	serverTool := ListStarredGists(translations.NullTranslationHelper)
	tool := serverTool.Tool
	assert.Equal(t, "list_starred_gists", tool.Name)
	assert.Equal(t, ToolsetMetadataStargazers.ID, serverTool.Toolset.ID)
	assert.True(t, tool.Annotations.ReadOnlyHint)
	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok)
	assert.ElementsMatch(t, []string{"page", "perPage"}, slices.Collect(maps.Keys(schema.Properties)))

	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	gists := []*github.Gist{{
		ID: new("abc"), Description: new("no\u200btes\U000E0041"), HTMLURL: new("https://gist.github.com/octo/abc"),
		Public: new(false), Comments: new(2), Owner: &github.User{Login: new("octo")}, CreatedAt: &github.Timestamp{Time: created},
		Files: map[github.GistFilename]github.GistFile{
			"b.go":       {Filename: new("b.go"), Content: new("untrusted contents")},
			"a\u202e.md": {Filename: new("a\u202e.md")},
		},
	}}

	for _, tc := range []struct {
		name    string
		args    map[string]any
		handler http.HandlerFunc
		want    []MinimalGist
		err     string
	}{
		{
			name: "lists starred gists",
			args: map[string]any{"page": float64(2), "perPage": float64(5)},
			handler: expectQueryParams(t, map[string]string{"page": "2", "per_page": "5"}).andThen(
				mockResponse(t, http.StatusOK, gists),
			),
			want: []MinimalGist{{
				ID: "abc", Description: "notes", HTMLURL: "https://gist.github.com/octo/abc", Owner: "octo",
				Files: []string{"a.md", "b.go"}, Comments: 2, CreatedAt: "2026-01-02T03:04:05Z",
			}},
		},
		{
			name:    "reports API errors",
			args:    map[string]any{},
			handler: mockResponse(t, http.StatusUnauthorized, map[string]string{"message": "Requires authentication"}),
			err:     "failed to list starred gists",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := BaseDeps{Client: mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				"GET /gists/starred": tc.handler,
			}))}
			if tc.err == "" {
				// The registered tool advertises and validates its inferred output schema.
				inv, err := inventory.NewBuilder().SetTools([]inventory.ServerTool{serverTool}).WithToolsets([]string{"all"}).Build()
				require.NoError(t, err)
				server := mcp.NewServer(&mcp.Implementation{Name: "starred-gists-test", Version: "v1"}, nil)
				server.AddReceivingMiddleware(InjectDepsMiddleware(deps))
				inv.RegisterTools(context.Background(), server, deps)
				session := connectCommentVisibilityClient(t, server, inventory.ProtocolVersionMultiRoundTrip)
				list, err := session.ListTools(context.Background(), nil)
				require.NoError(t, err)
				require.Len(t, list.Tools, 1)
				require.NotNil(t, list.Tools[0].OutputSchema)
				require.NoError(t, toolsnaps.Test(tool.Name, *list.Tools[0]))
				res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool.Name, Arguments: tc.args})
				require.NoError(t, err)
				require.False(t, res.IsError)
				assert.JSONEq(t, mustMarshalJSON(t, tc.want), mustMarshalJSON(t, res.StructuredContent))
			}
			request := createMCPRequest(tc.args)
			result, err := serverTool.Handler(deps)(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			if tc.err != "" {
				require.True(t, result.IsError)
				assert.Contains(t, getErrorResult(t, result).Text, tc.err)
				return
			}
			require.False(t, result.IsError)
			text := getTextResult(t, result).Text
			assert.NotContains(t, text, "untrusted contents")
			var got []MinimalGist
			require.NoError(t, json.Unmarshal([]byte(text), &got))
			assert.Equal(t, tc.want, got)
		})
	}
}
