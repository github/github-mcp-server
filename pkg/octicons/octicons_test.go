package octicons

import (
	"encoding/base64"
	"io/fs"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDataURI(t *testing.T) {
	tests := []struct {
		name        string
		icon        string
		theme       Theme
		wantDataURI bool
		wantEmpty   bool
	}{
		{
			name:        "light theme icon returns data URI",
			icon:        "repo",
			theme:       ThemeLight,
			wantDataURI: true,
			wantEmpty:   false,
		},
		{
			name:        "dark theme icon returns data URI",
			icon:        "repo",
			theme:       ThemeDark,
			wantDataURI: true,
			wantEmpty:   false,
		},
		{
			name:        "non-embedded icon returns empty string",
			icon:        "nonexistent-icon",
			theme:       ThemeLight,
			wantDataURI: false,
			wantEmpty:   true,
		},
		{
			name:        "unknown theme returns empty string",
			icon:        "repo",
			theme:       Theme("unknown"),
			wantDataURI: false,
			wantEmpty:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := DataURI(tc.icon, tc.theme)
			if tc.wantDataURI {
				assert.True(t, strings.HasPrefix(result, "data:image/png;base64,"), "expected data URI prefix")
				assert.NotContains(t, result, "https://")
			}
			if tc.wantEmpty {
				assert.Empty(t, result, "expected empty string for non-embedded icon")
			}
		})
	}
}

func TestDataURIForEveryEmbeddedIcon(t *testing.T) {
	paths, err := fs.Glob(iconPNGs, "icons/*.png")
	require.NoError(t, err)
	require.NotEmpty(t, paths)

	for _, path := range paths {
		filename := strings.TrimSuffix(strings.TrimPrefix(path, "icons/"), ".png")
		separator := strings.LastIndexByte(filename, '-')
		if separator <= 0 {
			t.Errorf("cannot parse embedded icon path %q", path)
			continue
		}
		name := filename[:separator]
		theme := Theme(filename[separator+1:])
		t.Run(filename, func(t *testing.T) {
			png, err := iconPNGs.ReadFile(path)
			require.NoError(t, err)

			dataURI := DataURI(name, theme)
			require.True(t, strings.HasPrefix(dataURI, "data:image/png;base64,"))
			encodedPNG := strings.TrimPrefix(dataURI, "data:image/png;base64,")
			decodedPNG, err := base64.StdEncoding.DecodeString(encodedPNG)
			require.NoError(t, err)
			assert.Equal(t, png, decodedPNG)
		})
	}

	assert.Len(t, dataURIs, len(paths))
}

func TestIcons(t *testing.T) {
	tests := []struct {
		name      string
		icon      string
		wantNil   bool
		wantCount int
	}{
		{
			name:      "valid embedded icon returns light and dark variants",
			icon:      "repo",
			wantNil:   false,
			wantCount: 2,
		},
		{
			name:      "empty name returns nil",
			icon:      "",
			wantNil:   true,
			wantCount: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := Icons(tc.icon)
			if tc.wantNil {
				assert.Nil(t, result)
				return
			}
			assert.NotNil(t, result)
			assert.Len(t, result, tc.wantCount)

			// Verify first icon is light theme
			assert.Equal(t, DataURI(tc.icon, ThemeLight), result[0].Source)
			assert.Equal(t, "image/png", result[0].MIMEType)
			assert.Empty(t, result[0].Sizes) // Sizes field omitted for backward compatibility
			assert.Equal(t, mcp.IconThemeLight, result[0].Theme)

			// Verify second icon is dark theme
			assert.Equal(t, DataURI(tc.icon, ThemeDark), result[1].Source)
			assert.Equal(t, "image/png", result[1].MIMEType)
			assert.Empty(t, result[1].Sizes) // Sizes field omitted for backward compatibility
			assert.Equal(t, mcp.IconThemeDark, result[1].Theme)
		})
	}
}

func TestThemeConstants(t *testing.T) {
	assert.Equal(t, Theme("light"), ThemeLight)
	assert.Equal(t, Theme("dark"), ThemeDark)
}

func TestResolve(t *testing.T) {
	original := append(Icons("repo"), mcp.Icon{Source: "https://example.com/custom.png"})
	assert.Equal(t, original, Resolve(t.Context(), original))
	resolved := Resolve(WithBaseURL(t.Context(), "https://example.com/icons/"), original)
	for i, theme := range []Theme{ThemeLight, ThemeDark} {
		filename := "repo-" + string(theme) + ".png"
		versioned, ok := VersionedFilename(filename)
		require.True(t, ok)
		assert.Equal(t, "https://example.com/icons/"+versioned, resolved[i].Source)
	}
	assert.Equal(t, original[2], resolved[2])
	assert.Equal(t, DataURI("repo", ThemeLight), original[0].Source)
}

func TestVersionedFilenames(t *testing.T) {
	png, ok := LookupPNG("repo-light.png")
	require.True(t, ok)
	require.Len(t, png.Version, versionLength)

	versioned, ok := VersionedFilename("repo-light.png")
	require.True(t, ok)
	assert.Equal(t, "repo-light."+png.Version+".png", versioned)

	filename, version := SplitVersionedFilename(versioned)
	assert.Equal(t, "repo-light.png", filename)
	assert.Equal(t, png.Version, version)

	for _, name := range []string{"repo-light.png", "repo-light.nothexnothexnoth.png", "repo-light.abc.png", "repo-light.txt"} {
		filename, version := SplitVersionedFilename(name)
		assert.Equal(t, name, filename)
		assert.Empty(t, version)
	}
	_, ok = VersionedFilename("missing.png")
	assert.False(t, ok)
}

func TestVersionsFollowContent(t *testing.T) {
	light, ok := LookupPNG("repo-light.png")
	require.True(t, ok)
	dark, ok := LookupPNG("repo-dark.png")
	require.True(t, ok)
	assert.NotEqual(t, light.Version, dark.Version)
	assert.NotEmpty(t, light.Data)
}

func TestEmbeddedIconsExist(t *testing.T) {
	// Test that all required icons from required_icons.txt are properly embedded
	// This is the single source of truth for which icons should be available
	expectedIcons := RequiredIcons()
	for _, icon := range expectedIcons {
		t.Run(icon, func(t *testing.T) {
			lightURI := DataURI(icon, ThemeLight)
			darkURI := DataURI(icon, ThemeDark)
			assert.True(t, strings.HasPrefix(lightURI, "data:image/png;base64,"), "light theme icon %s should be embedded", icon)
			assert.True(t, strings.HasPrefix(darkURI, "data:image/png;base64,"), "dark theme icon %s should be embedded", icon)
		})
	}
}
