package github

import (
	"context"
	"errors"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// advertisedRepoTemplates are the URI templates the server advertises through
// resources/templates/list. Clients copy uriTemplate into the completion ref.
var advertisedRepoTemplates = []string{
	"repo://{owner}/{repo}/contents{/path*}",
	"repo://{owner}/{repo}/refs/heads/{branch}/contents{/path*}",
	"repo://{owner}/{repo}/sha/{sha}/contents{/path*}",
	"repo://{owner}/{repo}/refs/tags/{tag}/contents{/path*}",
	"repo://{owner}/{repo}/refs/pull/{prNumber}/head/contents{/path*}",
}

func TestCompletionsForEnabledResourceTemplates(t *testing.T) {
	sentinel := errors.New("next called")
	want := &mcp.CompleteResult{Completion: mcp.CompletionResultDetails{Values: []string{"README.md"}}}
	req := func(refType, uri string) *mcp.CompleteRequest {
		return &mcp.CompleteRequest{Params: &mcp.CompleteParams{
			Ref:      &mcp.CompleteReference{Type: refType, URI: uri},
			Argument: mcp.CompleteParamsArgument{Name: "path", Value: ""},
		}}
	}
	var enabled []inventory.ServerResourceTemplate
	for _, tmpl := range advertisedRepoTemplates {
		enabled = append(enabled, inventory.ServerResourceTemplate{Template: mcp.ResourceTemplate{URITemplate: tmpl}})
	}

	t.Run("every advertised template is passed through with its result", func(t *testing.T) {
		for _, tmpl := range advertisedRepoTemplates {
			got, err := completionsForEnabledResourceTemplates(enabled, func(context.Context, *mcp.CompleteRequest) (*mcp.CompleteResult, error) {
				return want, nil
			})(t.Context(), req("ref/resource", tmpl))
			require.NoError(t, err, tmpl)
			assert.Same(t, want, got, tmpl)
		}
	})

	t.Run("errors from the wrapped handler are preserved", func(t *testing.T) {
		got, err := completionsForEnabledResourceTemplates(enabled, func(context.Context, *mcp.CompleteRequest) (*mcp.CompleteResult, error) {
			return nil, sentinel
		})(t.Context(), req("ref/resource", advertisedRepoTemplates[0]))
		require.ErrorIs(t, err, sentinel)
		assert.Nil(t, got)
	})

	blocked := []struct {
		name    string
		enabled []inventory.ServerResourceTemplate
		uri     string
	}{
		{"disabled template", nil, advertisedRepoTemplates[0]},
		{"unknown template", enabled, "repo://{owner}/{repo}/other"},
		{"resolved URI instead of the advertised template", enabled, "repo://octo/repo/contents/README.md"},
	}
	for _, tc := range blocked {
		t.Run(tc.name+" returns empty without calling the wrapped handler", func(t *testing.T) {
			got, err := completionsForEnabledResourceTemplates(tc.enabled, func(context.Context, *mcp.CompleteRequest) (*mcp.CompleteResult, error) {
				return nil, sentinel
			})(t.Context(), req("ref/resource", tc.uri))
			require.NoError(t, err)
			require.NotNil(t, got)
			assert.Equal(t, []string{}, got.Completion.Values)
		})
	}

	t.Run("prompt refs and missing refs keep the existing handler behaviour", func(t *testing.T) {
		underlying := CompletionsHandler(func(context.Context) (*gogithub.Client, error) { return nil, sentinel })
		gate := completionsForEnabledResourceTemplates(nil, underlying)

		got, err := gate(t.Context(), req("ref/prompt", ""))
		require.NoError(t, err)
		assert.Equal(t, []string{}, got.Completion.Values)

		_, err = gate(t.Context(), &mcp.CompleteRequest{})
		require.ErrorContains(t, err, "missing required parameter: ref")
	})
}

// completeThroughServer runs completion/complete through NewMCPServer over an
// in-memory transport and reports whether the GitHub client was requested.
func completeThroughServer(t *testing.T, inv *inventory.Inventory, uri string) (values []string, clientCalled bool, err error) {
	t.Helper()
	clientErr := errors.New("github client requested")
	deps := stubDeps{obsv: stubExporters(), clientFn: func(context.Context) (*gogithub.Client, error) {
		clientCalled = true
		return nil, clientErr
	}}
	cfg := MCPServerConfig{Version: "test", Token: "test-token", Translator: translations.NullTranslationHelper, ContentWindowSize: 5000}
	server, err := NewMCPServer(t.Context(), &cfg, deps, inv)
	require.NoError(t, err)

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(t.Context(), serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	clientSession, err := client.Connect(t.Context(), clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = clientSession.Close() })

	res, err := clientSession.Complete(t.Context(), &mcp.CompleteParams{
		Ref:      &mcp.CompleteReference{Type: "ref/resource", URI: uri},
		Argument: mcp.CompleteParamsArgument{Name: "owner", Value: "o"},
	})
	if err != nil {
		return nil, clientCalled, err
	}
	return res.Completion.Values, clientCalled, nil
}

// TestNewMCPServer_CompletionRespectsEnabledToolsets checks the behaviour end to
// end for both entry points that share NewMCPServer: the full inventory (stdio)
// and the per-request inventory the HTTP handler builds with ForMCPRequest.
func TestNewMCPServer_CompletionRespectsEnabledToolsets(t *testing.T) {
	build := func(t *testing.T, toolsets []string, perRequest bool) *inventory.Inventory {
		inv, err := NewInventory(translations.NullTranslationHelper).WithToolsets(toolsets).Build()
		require.NoError(t, err)
		if perRequest {
			return inv.ForMCPRequest("completion/complete", "")
		}
		return inv
	}
	for _, perRequest := range []bool{false, true} {
		name := "full inventory"
		if perRequest {
			name = "per-request inventory"
		}
		t.Run(name+": repos disabled returns no completions and does not use the GitHub client", func(t *testing.T) {
			for _, tmpl := range advertisedRepoTemplates {
				values, clientCalled, err := completeThroughServer(t, build(t, []string{"issues"}, perRequest), tmpl)
				require.NoError(t, err, tmpl)
				assert.Empty(t, values, tmpl)
				assert.False(t, clientCalled, tmpl)
			}
		})
		t.Run(name+": repos enabled still reaches the completion handler", func(t *testing.T) {
			for _, tmpl := range advertisedRepoTemplates {
				_, clientCalled, err := completeThroughServer(t, build(t, []string{"repos"}, perRequest), tmpl)
				require.Error(t, err, tmpl)
				assert.True(t, clientCalled, tmpl)
			}
		})
	}
}

func TestForMCPRequestCompletionKeepsOnlyResourceTemplates(t *testing.T) {
	inv, err := NewInventory(translations.NullTranslationHelper).WithToolsets([]string{"repos", "issues"}).Build()
	require.NoError(t, err)
	before := len(inv.AvailableTools(t.Context()))
	require.NotEmpty(t, inv.AvailablePrompts(t.Context()), "fixture must have prompts for the assertion below to mean something")

	req := inv.ForMCPRequest(inventory.MCPMethodCompletionComplete, "")
	assert.NotEmpty(t, req.AvailableResourceTemplates(t.Context()))
	assert.Empty(t, req.AvailableTools(t.Context()))
	assert.Empty(t, req.AvailablePrompts(t.Context()))
	assert.Len(t, inv.AvailableTools(t.Context()), before, "original inventory must be unchanged")

	inv, err = NewInventory(translations.NullTranslationHelper).WithToolsets([]string{"issues"}).Build()
	require.NoError(t, err)
	assert.Empty(t, inv.ForMCPRequest(inventory.MCPMethodCompletionComplete, "").AvailableResourceTemplates(t.Context()))
}
