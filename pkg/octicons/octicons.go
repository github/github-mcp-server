// Package octicons provides helpers for working with GitHub Octicon icons.
// See https://primer.style/foundations/icons for available icons.
package octicons

import (
	"bufio"
	"context"
	"embed"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//go:embed required_icons.txt
var requiredIconsTxt string

//go:embed icons_data_uris.txt
var embeddedDataURIs string

//go:embed icons/*.png
var iconPNGs embed.FS

const (
	PNGContentType = "image/png"
	dataURIPrefix  = "data:" + PNGContentType + ";base64,"
)

type dataURIKey struct {
	name  string
	theme Theme
}

var dataURIs = loadDataURIs()

func loadDataURIs() map[dataURIKey]string {
	dataURIs := make(map[dataURIKey]string)
	for line := range strings.SplitSeq(strings.TrimSpace(embeddedDataURIs), "\n") {
		filename, dataURI, ok := strings.Cut(line, "\t")
		separator := strings.LastIndexByte(filename, '-')
		if !ok || separator <= 0 || !strings.HasPrefix(dataURI, dataURIPrefix) {
			panic(fmt.Sprintf("invalid embedded icon data URI entry %q", line))
		}
		theme := Theme(filename[separator+1:])
		if theme != ThemeLight && theme != ThemeDark {
			panic(fmt.Sprintf("invalid embedded icon theme %q", theme))
		}
		dataURIs[dataURIKey{
			name:  filename[:separator],
			theme: theme,
		}] = dataURI
	}
	return dataURIs
}

// iconFilenames maps data URIs to PNG filenames. It is built on first use so
// transports that never serve icon URLs pay nothing.
var iconFilenames = sync.OnceValue(func() map[string]string {
	filenames := make(map[string]string, len(dataURIs))
	for key, dataURI := range dataURIs {
		filenames[dataURI] = key.name + "-" + string(key.theme) + ".png"
	}
	return filenames
})

// ReadPNG reads a bundled icon by its filename, including the .png extension.
func ReadPNG(filename string) ([]byte, error) {
	if strings.Contains(filename, "/") || !strings.HasSuffix(filename, ".png") {
		return nil, fs.ErrNotExist
	}
	return iconPNGs.ReadFile("icons/" + filename)
}

type baseURLKey struct{}

// WithBaseURL sets the URL of the directory serving the bundled PNGs.
func WithBaseURL(ctx context.Context, baseURL string) context.Context {
	return context.WithValue(ctx, baseURLKey{}, strings.TrimRight(baseURL, "/"))
}

// Resolve replaces bundled data URIs with hosted URLs if a base URL is set.
// It leaves custom icons and the original metadata unchanged.
func Resolve(ctx context.Context, icons []mcp.Icon) []mcp.Icon {
	baseURL, _ := ctx.Value(baseURLKey{}).(string)
	if baseURL == "" {
		return icons
	}
	var resolved []mcp.Icon
	for i, icon := range icons {
		if filename, ok := iconFilenames()[icon.Source]; ok {
			if resolved == nil {
				resolved = slices.Clone(icons)
			}
			resolved[i].Source = baseURL + "/" + filename
		}
	}
	if resolved != nil {
		return resolved
	}
	return icons
}

// RequiredIcons returns the list of icon names from required_icons.txt.
// This is the single source of truth for which icons should be embedded.
func RequiredIcons() []string {
	var icons []string
	scanner := bufio.NewScanner(strings.NewReader(requiredIconsTxt))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		// Skip empty lines and comments
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		icons = append(icons, line)
	}
	return icons
}

// Theme represents the color theme of an icon.
type Theme string

const (
	// ThemeLight is for light backgrounds (dark/black icons).
	ThemeLight Theme = "light"
	// ThemeDark is for dark backgrounds (light/white icons).
	ThemeDark Theme = "dark"
)

// DataURI returns a data URI for the embedded Octicon PNG.
// The theme parameter specifies which variant to use:
// - ThemeLight: dark icons for light backgrounds
// - ThemeDark: light icons for dark backgrounds
// If the icon is not found in the embedded icon set, it returns an empty string.
func DataURI(name string, theme Theme) string {
	return dataURIs[dataURIKey{name: name, theme: theme}]
}

// Icons returns MCP Icon objects for the given octicon name in light and dark themes.
// Icons are embedded as 24x24 PNG data URIs for offline use and faster loading.
// The name should be the base octicon name without size suffix (e.g., "repo" not "repo-16").
// See https://primer.style/foundations/icons for available icons.
//
// Note: The Sizes field is omitted for backward compatibility with older MCP clients
// that expect it to be a string rather than an array per the 2025-11-25 MCP spec.
func Icons(name string) []mcp.Icon {
	if name == "" {
		return nil
	}
	return []mcp.Icon{
		{
			Source:   DataURI(name, ThemeLight),
			MIMEType: PNGContentType,
			Theme:    mcp.IconThemeLight,
		},
		{
			Source:   DataURI(name, ThemeDark),
			MIMEType: PNGContentType,
			Theme:    mcp.IconThemeDark,
		},
	}
}
