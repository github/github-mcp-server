package github

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLocalizedToolTitleCatalogCoversAllTools(t *testing.T) {
	titles := make(map[string]string)
	AllTools(func(key, defaultValue string) string {
		if strings.HasSuffix(key, "_USER_TITLE") {
			titles[key] = defaultValue
		}
		return defaultValue
	})

	require.Len(t, titles, 149)
	for _, language := range []string{"es", "fr"} {
		translate := translations.WithToolTitleLanguage(translations.NullTranslationHelper, language, true)
		for key, defaultValue := range titles {
			assert.NotEqual(t, defaultValue, translate(key, defaultValue), "%s is missing its %s translation", key, language)
		}
	}
}

func TestToolTitleFeatureFlagChangesToolsListTitleOnly(t *testing.T) {
	for _, tt := range []struct {
		name            string
		enabledFeatures []string
		insidersMode    bool
		wantTitle       string
	}{
		{name: "default", wantTitle: "Get my user profile"},
		{name: "insiders", insidersMode: true, wantTitle: "Get my user profile"},
		{name: "explicit opt-in", enabledFeatures: []string{FeatureFlagLocalizedToolTitles}, wantTitle: "Obtener mi perfil de usuario"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			enabled := ResolveFeatureFlags(tt.enabledFeatures, tt.insidersMode)[FeatureFlagLocalizedToolTitles]
			translator := translations.WithToolTitleLanguage(translations.NullTranslationHelper, "es", enabled)
			tool := GetMe(translator)

			server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.1"}, nil)
			tool.RegisterFunc(server, BaseDeps{})
			serverTransport, clientTransport := mcp.NewInMemoryTransports()
			serverSession, err := server.Connect(t.Context(), serverTransport, nil)
			require.NoError(t, err)
			t.Cleanup(func() { _ = serverSession.Close() })

			client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.1"}, nil)
			clientSession, err := client.Connect(t.Context(), clientTransport, nil)
			require.NoError(t, err)
			t.Cleanup(func() { _ = clientSession.Close() })

			list, err := clientSession.ListTools(t.Context(), nil)
			require.NoError(t, err)
			require.Len(t, list.Tools, 1)
			assert.Equal(t, "get_me", list.Tools[0].Name)
			require.NotNil(t, list.Tools[0].Annotations)
			assert.Equal(t, tt.wantTitle, list.Tools[0].Annotations.Title)
			assert.Equal(t, tool.Tool.Description, list.Tools[0].Description)
			expectedSchema, err := json.Marshal(tool.Tool.InputSchema)
			require.NoError(t, err)
			actualSchema, err := json.Marshal(list.Tools[0].InputSchema)
			require.NoError(t, err)
			assert.JSONEq(t, string(expectedSchema), string(actualSchema))
		})
	}
}
