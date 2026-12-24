package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/github"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/scopes"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadAppPrivateKey(t *testing.T) {
	t.Run("file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "app.pem")
		require.NoError(t, os.WriteFile(path, []byte("from-file"), 0o600))

		key, err := loadAppPrivateKey(path, "from-inline")
		require.NoError(t, err)
		assert.Equal(t, []byte("from-file"), key)
	})

	t.Run("inline", func(t *testing.T) {
		key, err := loadAppPrivateKey("", `first\nsecond`)
		require.NoError(t, err)
		assert.Equal(t, []byte("first\nsecond"), key)
	})

	t.Run("missing", func(t *testing.T) {
		_, err := loadAppPrivateKey("", "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "private key")
	})
}

func TestGitHubAppFlagsAreStdioOnly(t *testing.T) {
	assert.NotNil(t, stdioCmd.Flags().Lookup("app-id"))
	assert.Nil(t, httpCmd.Flags().Lookup("app-id"))
}

func TestAuthorizationServerConfigurationIsHTTPOnly(t *testing.T) {
	flag := httpCmd.Flags().Lookup("authorization-server")
	require.NotNil(t, flag)
	assert.Empty(t, flag.DefValue)
	assert.Nil(t, stdioCmd.Flags().Lookup("authorization-server"))

	t.Setenv("GITHUB_AUTHORIZATION_SERVER", "")
	initConfig()
	assert.Empty(t, viper.GetString("authorization-server"))

	t.Setenv("GITHUB_AUTHORIZATION_SERVER", "https://oauth-proxy.example.com")
	assert.Equal(t, "https://oauth-proxy.example.com", viper.GetString("authorization-server"))
}

func TestLogLevelConfigurationIsHTTPOnly(t *testing.T) {
	flag := httpCmd.Flags().Lookup("log-level")
	require.NotNil(t, flag)
	assert.Empty(t, flag.DefValue)
	assert.Nil(t, stdioCmd.Flags().Lookup("log-level"))

	t.Setenv("GITHUB_LOG_LEVEL", "")
	initConfig()
	assert.Empty(t, viper.GetString("log-level"))

	t.Setenv("GITHUB_LOG_LEVEL", "warn")
	assert.Equal(t, "warn", viper.GetString("log-level"))
}

func TestToolCallLoggingConfigurationIsOwnerOptIn(t *testing.T) {
	flag := rootCmd.PersistentFlags().Lookup("log-tool-calls")
	require.NotNil(t, flag)
	assert.Equal(t, "false", flag.DefValue)
	assert.False(t, viper.GetBool("log-tool-calls"))

	t.Setenv("GITHUB_LOG_TOOL_CALLS", "true")
	initConfig()
	assert.True(t, viper.GetBool("log-tool-calls"))
}

func TestWriteToolDocScopes(t *testing.T) {
	tool := inventory.ServerTool{
		Tool:        mcp.Tool{Name: "delete", Annotations: &mcp.ToolAnnotations{Title: "Delete"}},
		ScopeAccess: scopes.RequireAll(scopes.DeleteRepo, scopes.Repo),
	}

	var buf strings.Builder
	writeToolDoc(&buf, tool)
	assert.Contains(t, buf.String(), "**OAuth Challenge Scopes**: `delete_repo`, `repo`")
}

func TestDependabotUpdateListScopes(t *testing.T) {
	for _, readOnly := range []bool{false, true} {
		inv, err := github.NewInventory(translations.NullTranslationHelper).
			WithToolsets([]string{"dependabot"}).WithReadOnly(readOnly).Build()
		require.NoError(t, err)
		output := collectToolScopes(inv, readOnly)
		if readOnly {
			assert.NotContains(t, output.ScopesByTool, "update_dependabot_alert")
			continue
		}
		assert.Equal(t, []string{"security_events"}, output.ScopesByTool["update_dependabot_alert"])
		assert.Contains(t, output.ToolsByScope["security_events"], "update_dependabot_alert")
		assert.Contains(t, output.Tools, ToolScopeInfo{
			Name: "update_dependabot_alert", Toolset: "dependabot",
			ReadOnly: false, ChallengeScopes: []string{"security_events"},
		})
	}
}

func TestCodeScanningUpdateListScopes(t *testing.T) {
	for _, readOnly := range []bool{false, true} {
		inv, err := github.NewInventory(translations.NullTranslationHelper).
			WithToolsets([]string{"code_security"}).WithReadOnly(readOnly).Build()
		require.NoError(t, err)
		output := collectToolScopes(inv, readOnly)
		if readOnly {
			assert.NotContains(t, output.ScopesByTool, "update_code_scanning_alert")
			continue
		}
		assert.Equal(t, []string{"security_events"}, output.ScopesByTool["update_code_scanning_alert"])
		assert.Contains(t, output.ToolsByScope["security_events"], "update_code_scanning_alert")
		assert.Contains(t, output.Tools, ToolScopeInfo{
			Name: "update_code_scanning_alert", Toolset: "code_security",
			ReadOnly: false, ChallengeScopes: []string{"security_events"},
		})
	}
}

func TestSecretScanningUpdateListScopes(t *testing.T) {
	for _, readOnly := range []bool{false, true} {
		inv, err := github.NewInventory(translations.NullTranslationHelper).
			WithToolsets([]string{"secret_protection"}).WithReadOnly(readOnly).Build()
		require.NoError(t, err)
		output := collectToolScopes(inv, readOnly)
		if readOnly {
			assert.NotContains(t, output.ScopesByTool, "update_secret_scanning_alert")
			continue
		}
		assert.Equal(t, []string{"security_events"}, output.ScopesByTool["update_secret_scanning_alert"])
		assert.Contains(t, output.ToolsByScope["security_events"], "update_secret_scanning_alert")
		assert.Contains(t, output.Tools, ToolScopeInfo{
			Name: "update_secret_scanning_alert", Toolset: "secret_protection",
			ReadOnly: false, ChallengeScopes: []string{"security_events"},
		})
	}
}

func TestSchemaTypeString(t *testing.T) {
	tests := []struct {
		name   string
		schema *jsonschema.Schema
		want   string
	}{
		{name: "type", schema: &jsonschema.Schema{Type: "string"}, want: "string"},
		{name: "types", schema: &jsonschema.Schema{Types: []string{"string", "number"}}, want: "string | number"},
		{name: "unconstrained", schema: &jsonschema.Schema{}, want: "any"},
		{name: "anyOf", schema: &jsonschema.Schema{AnyOf: []*jsonschema.Schema{{Type: "string"}, {Type: "null"}}}, want: "string | null"},
		{name: "oneOf", schema: &jsonschema.Schema{OneOf: []*jsonschema.Schema{{Type: "number"}, {Type: "string"}}}, want: "number | string"},
		{
			name:   "array",
			schema: &jsonschema.Schema{Type: "array", Items: &jsonschema.Schema{Type: "string"}},
			want:   "string[]",
		},
		{name: "untyped array", schema: &jsonschema.Schema{Type: "array"}, want: "array"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, schemaTypeString(tc.schema))
		})
	}
}

// setupBoolSetting resets the flag and environment state for key and returns
// the captured warning output.
func setupBoolSetting(t *testing.T, key string) *strings.Builder {
	t.Helper()
	initConfig()
	flag := rootCmd.PersistentFlags().Lookup(key)
	require.NotNil(t, flag)
	reset := func() {
		require.NoError(t, flag.Value.Set(flag.DefValue))
		flag.Changed = false
	}
	reset()
	t.Cleanup(reset)

	// Make sure the variable is absent unless a test sets it.
	envName := "GITHUB_" + strings.ToUpper(strings.ReplaceAll(key, "-", "_"))
	t.Setenv(envName, "")
	require.NoError(t, os.Unsetenv(envName))

	var warnings strings.Builder
	previous := warnWriter
	warnWriter = &warnings
	t.Cleanup(func() { warnWriter = previous })
	return &warnings
}

func TestParseBoolFlag(t *testing.T) {
	envValues := []struct {
		value    string
		want     bool
		wantWarn bool
	}{
		{value: "true", want: true},
		{value: "TRUE", want: true},
		{value: "1", want: true},
		{value: "yes", want: true},
		{value: "on", want: true},
		{value: " true ", want: true},
		{value: "false", want: false},
		{value: "0", want: false},
		{value: "no", want: false},
		{value: "off", want: false},
		{value: "garbage", want: true, wantWarn: true},
		{value: "tru", want: true, wantWarn: true},
		{value: "   ", want: true, wantWarn: true},
		{value: "", want: false, wantWarn: true},
	}

	for _, key := range []string{"read-only", "lockdown-mode"} {
		envName := "GITHUB_" + strings.ToUpper(strings.ReplaceAll(key, "-", "_"))

		t.Run(key+"/absent defaults to false", func(t *testing.T) {
			warnings := setupBoolSetting(t, key)
			assert.False(t, parseBoolFlag(key))
			assert.Empty(t, warnings.String())
		})

		for _, tc := range envValues {
			t.Run(key+"/env/"+tc.value, func(t *testing.T) {
				warnings := setupBoolSetting(t, key)
				t.Setenv(envName, tc.value)
				assert.Equal(t, tc.want, parseBoolFlag(key))
				if tc.wantWarn {
					assert.Contains(t, warnings.String(), envName)
				} else {
					assert.Empty(t, warnings.String())
				}
			})
		}

		t.Run(key+"/flag true", func(t *testing.T) {
			warnings := setupBoolSetting(t, key)
			require.NoError(t, rootCmd.PersistentFlags().Set(key, "true"))
			assert.True(t, parseBoolFlag(key))
			assert.Empty(t, warnings.String())
		})

		t.Run(key+"/explicit flag false overrides env true", func(t *testing.T) {
			setupBoolSetting(t, key)
			t.Setenv(envName, "yes")
			require.NoError(t, rootCmd.PersistentFlags().Set(key, "false"))
			assert.False(t, parseBoolFlag(key))
		})

		t.Run(key+"/flag true overrides env false", func(t *testing.T) {
			setupBoolSetting(t, key)
			t.Setenv(envName, "off")
			require.NoError(t, rootCmd.PersistentFlags().Set(key, "true"))
			assert.True(t, parseBoolFlag(key))
		})

		t.Run(key+"/flag rejects unrecognized value", func(t *testing.T) {
			setupBoolSetting(t, key)
			assert.Error(t, rootCmd.PersistentFlags().Set(key, "yes"))
		})
	}

	t.Run("warning truncates long values", func(t *testing.T) {
		warnings := setupBoolSetting(t, "read-only")
		t.Setenv("GITHUB_READ_ONLY", strings.Repeat("x", 500))
		assert.True(t, parseBoolFlag("read-only"))
		assert.Less(t, len(warnings.String()), 200)
	})
}

func TestReadOnlyEnvHidesWriteTools(t *testing.T) {
	tr := translations.NullTranslationHelper
	for _, value := range []string{"true", "1", "TRUE", "yes", "on", "garbage", "   "} {
		t.Run(value, func(t *testing.T) {
			setupBoolSetting(t, "read-only")
			t.Setenv("GITHUB_READ_ONLY", value)

			inv, err := github.NewInventory(tr).WithReadOnly(parseBoolFlag("read-only")).Build()
			require.NoError(t, err)
			tools := inv.AvailableTools(t.Context())
			require.NotEmpty(t, tools)
			for _, tool := range tools {
				assert.True(t, tool.IsReadOnly(), "write tool %s exposed", tool.Tool.Name)
			}
		})
	}

	t.Run("no/off leave write tools available", func(t *testing.T) {
		for _, value := range []string{"no", "off", "false"} {
			setupBoolSetting(t, "read-only")
			t.Setenv("GITHUB_READ_ONLY", value)
			inv, err := github.NewInventory(tr).WithReadOnly(parseBoolFlag("read-only")).Build()
			require.NoError(t, err)
			hasWrite := false
			for _, tool := range inv.AvailableTools(t.Context()) {
				hasWrite = hasWrite || !tool.IsReadOnly()
			}
			assert.True(t, hasWrite, value)
		}
	})
}
