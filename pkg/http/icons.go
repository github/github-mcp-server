package http

import (
	"bytes"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/http/oauth"
	"github.com/github/github-mcp-server/v2/pkg/octicons"
	"github.com/go-chi/chi/v5"
)

const iconRoute = "/icons"

// RegisterIconRoutes registers public bundled PNG routes and enables HTTP icon
// URLs in MCP metadata. Call it before serving requests, on a router without
// MCP authentication middleware.
func (h *Handler) RegisterIconRoutes(r chi.Router) {
	register := func(prefix string) {
		r.Handle(prefix+"/*", http.StripPrefix(prefix+"/", http.HandlerFunc(serveIcon)))
	}
	register(iconRoute)
	if path := h.publicIconPath(); path != iconRoute {
		register(path)
	}
	h.iconRoutesRegistered = true
}

func (h *Handler) publicIconPath() string {
	path := strings.Trim(strings.TrimSpace(h.config.ResourcePath), "/")
	if path == "" {
		return iconRoute
	}
	return "/" + path + iconRoute
}

func (h *Handler) iconBaseURL(r *http.Request) string {
	if !h.iconRoutesRegistered {
		return ""
	}
	if h.config.BaseURL != "" {
		return strings.TrimRight(h.config.BaseURL, "/") + h.publicIconPath()
	}
	host, scheme := oauth.GetEffectiveHostAndScheme(r, &oauth.Config{TrustProxyHeaders: h.config.TrustProxyHeaders})
	if scheme != "http" && scheme != "https" {
		return ""
	}
	return (&url.URL{Scheme: scheme, Host: host, Path: h.publicIconPath()}).String()
}

const (
	// Versioned URLs embed a hash of the bytes, so they never change content.
	immutableCacheControl = "public, max-age=31536000, immutable"
	// Unversioned URLs may change between releases. Caches must revalidate,
	// which the ETag makes cheap, so new bytes are visible immediately.
	revalidateCacheControl = "public, no-cache"
)

// serveIcon serves "<name>-<theme>.<version>.png" as immutable and the
// unversioned "<name>-<theme>.png" with revalidation. Both carry a strong ETag
// and answer If-None-Match with 304 Not Modified (via http.ServeContent).
// A versioned URL with an outdated hash, for example from cached MCP metadata
// or another instance during a rolling deploy, still returns the current image
// but is not marked immutable, so it never becomes a long-lived wrong entry.
// Responses deliberately set no Vary, cookie, or auth-dependent headers so
// shared caches and proxies in front of this route can store them by path.
func serveIcon(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	filename, version := octicons.SplitVersionedFilename(r.URL.Path)
	png, ok := octicons.LookupPNG(filename)
	if !ok {
		http.NotFound(w, r)
		return
	}
	cacheControl := revalidateCacheControl
	if version != "" && version == png.Version {
		cacheControl = immutableCacheControl
	}
	h := w.Header()
	h.Set("Content-Type", octicons.PNGContentType)
	h.Set("Cache-Control", cacheControl)
	h.Set("ETag", `"`+png.Version+`"`)
	h.Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, filename, time.Time{}, bytes.NewReader(png.Data))
}
