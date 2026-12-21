// Package octicons provides helpers for working with GitHub Octicon icons.
// See https://primer.style/foundations/icons for available icons.
package octicons

import (
	"bufio"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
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

const versionLength = 16

// PNG is a bundled icon with a version derived from its bytes.
type PNG struct {
	Data []byte
	// Version is a hex digest of Data. It changes whenever the bytes change.
	Version string
}

// pngs is built on first use so transports that never serve icon URLs pay
// nothing for hashing.
var pngs = sync.OnceValue(func() map[string]PNG {
	files, err := fs.ReadDir(iconPNGs, "icons")
	if err != nil {
		panic(fmt.Errorf("read embedded icons: %w", err))
	}
	pngs := make(map[string]PNG, len(files))
	for _, file := range files {
		data, err := iconPNGs.ReadFile("icons/" + file.Name())
		if err != nil {
			panic(fmt.Errorf("read embedded icon %s: %w", file.Name(), err))
		}
		digest := sha256.Sum256(data)
		pngs[file.Name()] = PNG{Data: data, Version: hex.EncodeToString(digest[:])[:versionLength]}
	}
	return pngs
})

// LookupPNG returns a bundled icon by its unversioned filename, such as
// "repo-light.png".
func LookupPNG(filename string) (PNG, bool) {
	png, ok := pngs()[filename]
	return png, ok
}

// VersionedFilename inserts the icon's content version before the extension:
// "repo-light.png" becomes "repo-light.<version>.png".
func VersionedFilename(filename string) (string, bool) {
	png, ok := LookupPNG(filename)
	if !ok {
		return "", false
	}
	return strings.TrimSuffix(filename, ".png") + "." + png.Version + ".png", true
}

// SplitVersionedFilename reverses VersionedFilename. For an unversioned name
// it returns the name unchanged and an empty version. Icon names contain no
// dots, so a trailing dot-separated hex segment is always a version.
func SplitVersionedFilename(name string) (filename, version string) {
	base, ok := strings.CutSuffix(name, ".png")
	if !ok {
		return name, ""
	}
	dot := strings.LastIndexByte(base, '.')
	if dot < 0 || len(base)-dot-1 != versionLength {
		return name, ""
	}
	version = base[dot+1:]
	if _, err := hex.DecodeString(version); err != nil {
		return name, ""
	}
	return base[:dot] + ".png", version
}

// hostedFilenames maps data URIs to versioned PNG filenames, built on first use.
var hostedFilenames = sync.OnceValue(func() map[string]string {
	filenames := make(map[string]string, len(dataURIs))
	for key, dataURI := range dataURIs {
		if versioned, ok := VersionedFilename(key.name + "-" + string(key.theme) + ".png"); ok {
			filenames[dataURI] = versioned
		}
	}
	return filenames
})

type baseURLKey struct{}

// WithBaseURL sets the URL of the directory serving the bundled PNGs.
func WithBaseURL(ctx context.Context, baseURL string) context.Context {
	return context.WithValue(ctx, baseURLKey{}, strings.TrimRight(baseURL, "/"))
}

// Resolve replaces bundled data URIs with content-versioned hosted URLs if a
// base URL is set, so each URL is immutable and cacheable for a long time. It
// leaves custom icons and the original metadata unchanged.
func Resolve(ctx context.Context, icons []mcp.Icon) []mcp.Icon {
	baseURL, _ := ctx.Value(baseURLKey{}).(string)
	if baseURL == "" {
		return icons
	}
	var resolved []mcp.Icon
	for i, icon := range icons {
		if filename, ok := hostedFilenames()[icon.Source]; ok {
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
