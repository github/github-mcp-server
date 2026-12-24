package github

import (
	"context"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestLocalizeDiscoveryTools(t *testing.T) {
	static := translations.WithToolTitleLanguage(translations.NullTranslationHelper, "fr", true)
	tool := GetMe(static).Tool
	require.Equal(t, "Obtenir mon profil utilisateur", tool.Annotations.Title)
	list := &mcp.ListToolsResult{Tools: []*mcp.Tool{&tool}, NextCursor: "opaque", Meta: mcp.Meta{"existing": true}}

	for _, tt := range []struct{ language, title string }{
		{"es", "Obtener mi perfil de usuario"},
		{"en", "Get my user profile"},
		{"fr", "Obtenir mon profil utilisateur"},
	} {
		t.Run(tt.language, func(t *testing.T) {
			t.Parallel()
			result := localizeDiscoveryTools(list, tt.language, "fr")
			want := tool
			annotations := *want.Annotations
			annotations.Title = tt.title
			want.Annotations = &annotations
			require.Equal(t, &mcp.ListToolsResult{Tools: []*mcp.Tool{&want}, NextCursor: list.NextCursor, Meta: list.Meta}, result)
			require.Equal(t, "Obtenir mon profil utilisateur", tool.Annotations.Title)
		})
	}
}

func TestLocalizeDiscoveryToolsKeepsOperatorOverride(t *testing.T) {
	tool := GetMe(translations.NullTranslationHelper).Tool
	annotations := *tool.Annotations
	annotations.Title = "Operator title"
	tool.Annotations = &annotations
	result := localizeDiscoveryTools(&mcp.ListToolsResult{Tools: []*mcp.Tool{&tool}}, "es", "en")
	require.Equal(t, "Operator title", result.Tools[0].Annotations.Title)
}

func TestDiscoveryLanguagePerRequest(t *testing.T) {
	cfg := MCPServerConfig{Version: "test", Translator: translations.NullTranslationHelper}
	inv, err := inventory.NewBuilder().SetTools([]inventory.ServerTool{GetMe(cfg.Translator)}).Build()
	require.NoError(t, err)
	server, err := NewMCPServer(t.Context(), &cfg, stubDeps{obsv: stubExporters()}, inv)
	require.NoError(t, err)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	client.AddSendingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "initialize" {
				req.GetParams().SetMeta(mcp.Meta{"io.modelcontextprotocol/acceptLanguage": "es"})
			}
			return next(ctx, method, req)
		}
	})
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(t.Context(), serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	session, err := client.Connect(t.Context(), clientTransport, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	initial := session.InitializeResult()
	require.NotNil(t, initial.ServerInfo)
	require.Equal(t, "github-mcp-server", initial.ServerInfo.Name)
	require.Equal(t, discoveryServerDescription("es"), initial.ServerInfo.Description)
	require.Equal(t, "es", initial.Meta["io.modelcontextprotocol/contentLanguage"])

	baseline, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, baseline.Tools, 1)
	for _, tt := range []struct{ preference, language, title string }{
		{"fr-CA, es;q=0.6", "fr", "Obtenir mon profil utilisateur"},
		{"fr;q=0.2, es;q=0.9", "es", "Obtener mi perfil de usuario"},
		{"fr;q=0, es;q=0.8, *;q=0.1", "es", "Obtener mi perfil de usuario"},
		{"*", "en", "Get my user profile"},
		{"ja", "en", "Get my user profile"},
		{"", "", "Get my user profile"},
	} {
		t.Run(tt.preference, func(t *testing.T) {
			params := &mcp.ListToolsParams{}
			if tt.preference != "" {
				params.Meta = mcp.Meta{"io.modelcontextprotocol/acceptLanguage": tt.preference}
			}
			result, err := session.ListTools(t.Context(), params)
			require.NoError(t, err)
			require.Len(t, result.Tools, 1)
			want := *baseline.Tools[0]
			annotations := *want.Annotations
			annotations.Title = tt.title
			want.Annotations = &annotations
			require.Equal(t, &want, result.Tools[0])
			if tt.language == "" {
				require.NotContains(t, result.Meta, "io.modelcontextprotocol/contentLanguage")
			} else {
				require.Equal(t, tt.language, result.Meta["io.modelcontextprotocol/contentLanguage"])
			}
		})
	}
}
