package middleware

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	ghcontext "github.com/github/github-mcp-server/v2/pkg/context"
	"github.com/github/github-mcp-server/v2/pkg/http/headers"
	"github.com/github/github-mcp-server/v2/pkg/http/oauth"
	"github.com/github/github-mcp-server/v2/pkg/utils"
)

// ExtractUserToken extracts the caller's token from the request Authorization header.
func ExtractUserToken(oauthCfg *oauth.Config) func(next http.Handler) http.Handler {
	return extractUserToken(oauthCfg, "")
}

// ExtractUserTokenWithStaticToken behaves like ExtractUserToken, but falls back
// to staticToken when the request carries no Authorization header. An explicit
// Authorization header always takes precedence, and malformed headers are still
// rejected with 400. Because the static token supplies a GitHub credential
// rather than authenticating the caller, browser requests from another origin
// are rejected before the fallback is applied.
func ExtractUserTokenWithStaticToken(oauthCfg *oauth.Config, staticToken string) func(next http.Handler) http.Handler {
	return extractUserToken(oauthCfg, staticToken)
}

func extractUserToken(oauthCfg *oauth.Config, staticToken string) func(next http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()

			// Check if token info already exists in context, if it does, skip extraction.
			// In remote setup, we may have already extracted token info earlier.
			if _, ok := ghcontext.GetTokenInfo(ctx); ok {
				// Token info already exists in context, skip extraction
				next.ServeHTTP(w, r)
				return
			}

			tokenType, token, err := utils.ParseAuthorizationHeader(r)
			if err != nil {
				// For other auth errors (bad format, unsupported), return 400
				if !errors.Is(err, utils.ErrMissingAuthorizationHeader) {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				if staticToken == "" {
					// For missing Authorization header, return 401 with WWW-Authenticate header per MCP spec
					sendAuthChallenge(w, r, oauthCfg)
					return
				}
				// An Authorization header that is present but empty is a
				// malformed credential; never let it fall back to the static token.
				if hasAuthorizationHeader(r) {
					http.Error(w, utils.ErrBadAuthorizationHeader.Error(), http.StatusBadRequest)
					return
				}
				if !staticAuthFallbackAllowed(r, oauthCfg) {
					http.Error(w, "cross-origin request cannot use static auth fallback", http.StatusForbidden)
					return
				}
				tokenType = utils.DetectTokenType(staticToken)
				token = staticToken
			}

			ctx = ghcontext.WithTokenInfo(ctx, &ghcontext.TokenInfo{
				Token:     token,
				TokenType: tokenType,
			})
			r = r.WithContext(ctx)

			next.ServeHTTP(w, r)
		})
	}
}

// sendAuthChallenge sends a 401 Unauthorized response with WWW-Authenticate header
// containing the OAuth protected resource metadata URL as per RFC 6750 and MCP spec.
func sendAuthChallenge(w http.ResponseWriter, r *http.Request, oauthCfg *oauth.Config) {
	resourcePath := oauth.ResolveResourcePath(r, oauthCfg)
	resourceMetadataURL := oauth.BuildResourceMetadataURL(r, oauthCfg, resourcePath)
	w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata=%q`, resourceMetadataURL))
	http.Error(w, "Unauthorized", http.StatusUnauthorized)
}

// hasAuthorizationHeader reports whether the request carries an Authorization
// header at all, including an explicitly empty value. Header.Get cannot tell
// an absent header from an empty one.
func hasAuthorizationHeader(r *http.Request) bool {
	return len(r.Header.Values(headers.AuthorizationHeader)) > 0
}

// staticAuthFallbackAllowed reports whether a request without an Authorization
// header may use the static token fallback. A browser request from another
// origin must not: the server would attach the deployment token to a request
// that a hostile page can trigger. Requests from non-browser clients (no
// Origin and no Sec-Fetch-Site header) remain allowed, as do browser requests
// whose origin matches the server's own origin.
func staticAuthFallbackAllowed(r *http.Request, oauthCfg *oauth.Config) bool {
	if site := strings.TrimSpace(r.Header.Get(headers.SecFetchSiteHeader)); site != "" {
		switch strings.ToLower(site) {
		case "same-origin", "none":
		default:
			return false
		}
	}

	origins := r.Header.Values(headers.OriginHeader)
	if len(origins) == 0 {
		return true
	}
	if len(origins) > 1 {
		return false
	}
	origin, err := url.Parse(strings.TrimSpace(origins[0]))
	if err != nil || (origin.Scheme != "http" && origin.Scheme != "https") || origin.Host == "" ||
		origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" || origin.User != nil {
		return false
	}
	candidate := origin.Scheme + "://" + origin.Host
	host, scheme := oauth.GetEffectiveHostAndScheme(r, oauthCfg)
	if strings.EqualFold(candidate, scheme+"://"+host) {
		return true
	}
	if oauthCfg != nil && oauthCfg.BaseURL != "" {
		if base, err := url.Parse(oauthCfg.BaseURL); err == nil && base.Scheme != "" && base.Host != "" &&
			strings.EqualFold(candidate, base.Scheme+"://"+base.Host) {
			return true
		}
	}
	return false
}
