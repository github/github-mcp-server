package middleware

import (
	"errors"
	"fmt"
	"net/http"

	ghcontext "github.com/github/github-mcp-server/v2/pkg/context"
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
// rejected with 400.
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
