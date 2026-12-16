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

func serveIcon(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	filename := r.URL.Path
	png, err := octicons.ReadPNG(filename)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", octicons.PNGContentType)
	http.ServeContent(w, r, filename, time.Time{}, bytes.NewReader(png))
}
