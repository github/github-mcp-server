package translations

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWithToolTitleLanguage(t *testing.T) {
	tests := []struct {
		name         string
		language     string
		enabled      bool
		key          string
		defaultValue string
		want         string
	}{
		{
			name:         "Spanish",
			language:     "es",
			enabled:      true,
			key:          ToolTitleKeyGetMe,
			defaultValue: "Get my user profile",
			want:         "Obtener mi perfil de usuario",
		},
		{
			name:         "French",
			language:     "fr",
			enabled:      true,
			key:          ToolTitleKeyGetMe,
			defaultValue: "Get my user profile",
			want:         "Obtenir mon profil utilisateur",
		},
		{
			name:         "disabled preserves default",
			language:     "es",
			key:          ToolTitleKeyGetMe,
			defaultValue: "Get my user profile",
			want:         "Get my user profile",
		},
		{
			name:         "unsupported language preserves default",
			language:     "ja",
			enabled:      true,
			key:          ToolTitleKeyGetMe,
			defaultValue: "Get my user profile",
			want:         "Get my user profile",
		},
		{
			name:         "missing title key preserves default",
			language:     "es",
			enabled:      true,
			key:          "TOOL_FUTURE_USER_TITLE",
			defaultValue: "Future title",
			want:         "Future title",
		},
		{
			name:         "non-title strings remain unchanged",
			language:     "es",
			enabled:      true,
			key:          "TOOL_GET_ME_DESCRIPTION",
			defaultValue: "Get user profile",
			want:         "Get user profile",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			translate := WithToolTitleLanguage(NullTranslationHelper, tt.language, tt.enabled)
			assert.Equal(t, tt.want, translate(tt.key, tt.defaultValue))
		})
	}
}

func TestWithToolTitleLanguagePreservesEnvironmentOverride(t *testing.T) {
	key := ToolTitleKeyGetMe
	override := "Custom profile title"
	t.Setenv("GITHUB_MCP_"+key, override)

	base, _ := TranslationHelper()
	translate := WithToolTitleLanguage(base, "es", true)
	assert.Equal(t, override, translate(key, "Get my user profile"))
}

func TestWithToolTitleLanguagePreservesConfigOverride(t *testing.T) {
	envKey := "GITHUB_MCP_TOOL_GET_ME_USER_TITLE"
	previousValue, wasSet := os.LookupEnv(envKey)
	require.NoError(t, os.Unsetenv(envKey))
	t.Cleanup(func() {
		var err error
		if wasSet {
			err = os.Setenv(envKey, previousValue)
		} else {
			err = os.Unsetenv(envKey)
		}
		if err != nil {
			t.Errorf("restore %s: %v", envKey, err)
		}
	})

	configDir := t.TempDir()
	t.Chdir(configDir)
	configPath := filepath.Join(configDir, "github-mcp-server-config.json")
	config, err := json.Marshal(map[string]string{ToolTitleKeyGetMe: "Configured profile title"})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(configPath, config, 0o600))

	base, _ := TranslationHelper()
	translate := WithToolTitleLanguage(base, "fr", true)
	assert.Equal(t, "Configured profile title", translate(ToolTitleKeyGetMe, "Get my user profile"))
}

func TestWithToolTitleLanguageNormalizesLanguage(t *testing.T) {
	translate := WithToolTitleLanguage(NullTranslationHelper, " ES ", true)
	assert.Equal(t, "Obtener mi perfil de usuario", translate(ToolTitleKeyGetMe, "Get my user profile"))
}
