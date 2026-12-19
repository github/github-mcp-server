package transport

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/http/headers"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type countingReadCloser struct {
	reader    io.Reader
	bytesRead int
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.reader.Read(p)
	c.bytesRead += n
	return n, err
}

func (c *countingReadCloser) Close() error {
	return nil
}

// TestETagTransport_ServesCachedBodyOn304 verifies the core conditional-request
// flow: the first GET carries no If-None-Match and is cached with its ETag; the
// second GET sends the cached ETag and, on a 304 Not Modified, is served the
// cached body instead of the empty 304 body.
func TestETagTransport_ServesCachedBodyOn304(t *testing.T) {
	t.Parallel()

	const etag = `"abc123"`
	const body = `{"number":1}`

	var requests atomic.Int32
	var lastIfNoneMatch string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		lastIfNoneMatch = r.Header.Get(headers.IfNoneMatchHeader)
		w.Header().Set(headers.ETagHeader, etag)
		if n == 1 {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, body)
			return
		}
		// Second request revalidates and is unchanged.
		w.WriteHeader(http.StatusNotModified)
	}))
	defer server.Close()

	rt := &ETagTransport{Transport: newIsolatedTransport(t)}

	do := func() (int, string) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(data)
	}

	status1, body1 := do()
	assert.Equal(t, http.StatusOK, status1)
	assert.Equal(t, body, body1)
	assert.Empty(t, lastIfNoneMatch, "first request must not send If-None-Match")

	status2, body2 := do()
	assert.Equal(t, http.StatusOK, status2, "304 is translated to the cached 200")
	assert.Equal(t, body, body2, "cached body is served on 304")
	assert.Equal(t, etag, lastIfNoneMatch, "second request sends the cached ETag")
	assert.Equal(t, int32(2), requests.Load(), "every request still reaches the server")
}

// TestETagTransport_UpdatesRateLimitHeadersFrom304 verifies that a cache-served
// response surfaces the live 304 response's rate-limit headers rather than the
// stale headers captured with the cached body.
func TestETagTransport_UpdatesRateLimitHeadersFrom304(t *testing.T) {
	t.Parallel()

	const etag = `"v1"`

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := requests.Add(1)
		w.Header().Set(headers.ETagHeader, etag)
		if n == 1 {
			w.Header().Set("X-RateLimit-Remaining", "100")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "cached")
			return
		}
		w.Header().Set("X-RateLimit-Remaining", "99")
		w.WriteHeader(http.StatusNotModified)
	}))
	defer server.Close()

	rt := &ETagTransport{Transport: newIsolatedTransport(t)}

	do := func() http.Header {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.Header
	}

	h1 := do()
	assert.Equal(t, "100", h1.Get("X-RateLimit-Remaining"))

	h2 := do()
	assert.Equal(t, "99", h2.Get("X-RateLimit-Remaining"), "rate-limit headers come from the live 304")
}

// TestETagTransport_ScopesCacheByAuthorization verifies cached bodies are not
// shared across tokens.
func TestETagTransport_ScopesCacheByAuthorization(t *testing.T) {
	t.Parallel()

	const etag = `"shared-url"`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(headers.ETagHeader, etag)
		if r.Header.Get(headers.IfNoneMatchHeader) != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, r.Header.Get(headers.AuthorizationHeader)) //nolint:gosec // G705: Test server echoes synthetic tokens to verify cache isolation; no browser consumes the response.
	}))
	defer server.Close()

	rt := &ETagTransport{Transport: newIsolatedTransport(t)}

	get := func(auth string) string {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
		require.NoError(t, err)
		req.Header.Set(headers.AuthorizationHeader, auth)
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return string(data)
	}

	assert.Equal(t, "Bearer a", get("Bearer a"))
	assert.Equal(t, "Bearer b", get("Bearer b"), "a different token must not receive the other token's cached body")
	assert.Equal(t, "Bearer a", get("Bearer a"), "the first token's cached body is served on revalidation")
}

// TestETagTransport_OnlyCachesGET verifies non-GET requests bypass the cache and
// are never sent a conditional header.
func TestETagTransport_OnlyCachesGET(t *testing.T) {
	t.Parallel()

	var sawIfNoneMatch bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(headers.IfNoneMatchHeader) != "" {
			sawIfNoneMatch = true
		}
		w.Header().Set(headers.ETagHeader, `"x"`)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	rt := &ETagTransport{Transport: newIsolatedTransport(t)}

	do := func() {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, server.URL, nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}

	do()
	do()
	assert.False(t, sawIfNoneMatch, "POST requests must not be revalidated")
}

// TestETagTransport_DoesNotOverrideCallerConditional verifies a caller-supplied
// If-None-Match header is preserved and not replaced by the cache.
func TestETagTransport_DoesNotOverrideCallerConditional(t *testing.T) {
	t.Parallel()

	var gotIfNoneMatch string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotIfNoneMatch = r.Header.Get(headers.IfNoneMatchHeader)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	rt := &ETagTransport{Transport: newIsolatedTransport(t)}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	req.Header.Set(headers.IfNoneMatchHeader, `"caller"`)

	resp, err := rt.RoundTrip(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, `"caller"`, gotIfNoneMatch)
}

// TestETagTransport_SkipsBodiesOverEntryByteBudget verifies a response whose
// body exceeds the per-entry byte budget is served but never cached, so a
// subsequent request is not revalidated against a stored ETag.
func TestETagTransport_SkipsBodiesOverEntryByteBudget(t *testing.T) {
	t.Parallel()

	const etag = `"big"`
	body := make([]byte, 64)

	var lastIfNoneMatch string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastIfNoneMatch = r.Header.Get(headers.IfNoneMatchHeader)
		w.Header().Set(headers.ETagHeader, etag)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
	defer server.Close()

	rt := &ETagTransport{Transport: newIsolatedTransport(t), MaxEntryBytes: 16}

	do := func() []byte {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return data
	}

	assert.Equal(t, body, do())
	assert.Equal(t, body, do(), "oversized body is served in full each time")
	assert.Empty(t, lastIfNoneMatch, "an oversized response must not be cached or revalidated")
}

func TestETagTransport_StreamsOversizedUnknownLengthBody(t *testing.T) {
	t.Parallel()

	const maxEntry = 16
	body := []byte("0123456789abcdef-streamed-remainder")
	stream := &countingReadCloser{reader: bytes.NewReader(body)}
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		assert.Empty(t, req.Header.Get(headers.IfNoneMatchHeader), "an oversized response must not be cached or revalidated")
		return &http.Response{
			StatusCode:    http.StatusOK,
			Status:        "200 OK",
			Header:        http.Header{headers.ETagHeader: []string{`"streamed"`}},
			Body:          stream,
			ContentLength: -1,
			Request:       req,
		}, nil
	})
	rt := &ETagTransport{Transport: transport, MaxEntryBytes: maxEntry}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://example.test/stream", nil)
	require.NoError(t, err)
	resp, err := rt.RoundTrip(req)
	require.NoError(t, err)
	require.LessOrEqual(t, stream.bytesRead, maxEntry+1, "RoundTrip must not read the entire oversized body before returning")

	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, body, data, "caller receives the buffered prefix plus the streamed remainder")

	stream = &countingReadCloser{reader: bytes.NewReader(body)}
	resp, err = rt.RoundTrip(req)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, resp.Body)
	require.NoError(t, resp.Body.Close())
}

// TestETagTransport_EvictsByTotalByteBudget verifies that inserting a second
// entry that pushes the cache over its total-byte budget evicts the
// least-recently-used entry, which is then re-fetched in full.
func TestETagTransport_EvictsByTotalByteBudget(t *testing.T) {
	t.Parallel()

	body := make([]byte, 10)
	ifNoneMatch := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ifNoneMatch[r.URL.Path] = r.Header.Get(headers.IfNoneMatchHeader)
		w.Header().Set(headers.ETagHeader, `"`+r.URL.Path+`"`)
		if r.Header.Get(headers.IfNoneMatchHeader) != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
	defer server.Close()

	// Budget holds a single 10-byte entry; a second entry evicts the first.
	rt := &ETagTransport{Transport: newIsolatedTransport(t), MaxTotalBytes: 15}

	get := func(path string) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL+path, nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}

	get("/a") // cache A
	get("/b") // cache B, evicts A
	get("/a") // A was evicted -> full GET, no conditional header

	assert.Empty(t, ifNoneMatch["/a"], "A must be re-fetched in full after eviction")
}

func TestETagTransport_BoundsVaryVariantsByEntryCount(t *testing.T) {
	t.Parallel()

	var ifNoneMatches []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ifNoneMatches = append(ifNoneMatches, r.Header.Get(headers.IfNoneMatchHeader))
		w.Header().Set(headers.ETagHeader, `"`+r.Header.Get(headers.AcceptHeader)+`"`)
		w.Header().Set(headers.VaryHeader, headers.AcceptHeader)
		if r.Header.Get(headers.IfNoneMatchHeader) != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, r.Header.Get(headers.AcceptHeader))
	}))
	defer server.Close()

	rt := &ETagTransport{Transport: newIsolatedTransport(t), MaxEntries: 1}
	do := func(accept string) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
		require.NoError(t, err)
		req.Header.Set(headers.AcceptHeader, accept)
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, resp.Body)
		require.NoError(t, resp.Body.Close())
	}

	do("text/plain")
	do("application/json")
	do("text/plain")

	assert.Equal(t, []string{"", "", ""}, ifNoneMatches, "the least-recently-used variant must be evicted at the entry limit")
}

// TestETagTransport_DoesNotCacheNoStoreResponse verifies a response marked
// Cache-Control: no-store is never retained.
func TestETagTransport_DoesNotCacheNoStoreResponse(t *testing.T) {
	t.Parallel()

	var lastIfNoneMatch string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastIfNoneMatch = r.Header.Get(headers.IfNoneMatchHeader)
		w.Header().Set(headers.ETagHeader, `"ns"`)
		w.Header().Set(headers.CacheControlHeader, "private, no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "secret")
	}))
	defer server.Close()

	rt := &ETagTransport{Transport: newIsolatedTransport(t)}

	do := func() {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}

	do()
	do()
	assert.Empty(t, lastIfNoneMatch, "a no-store response must not be cached or revalidated")
}

// TestETagTransport_DoesNotCacheVaryStar verifies a response with Vary: * is
// never retained.
func TestETagTransport_DoesNotCacheVaryStar(t *testing.T) {
	t.Parallel()

	var lastIfNoneMatch string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastIfNoneMatch = r.Header.Get(headers.IfNoneMatchHeader)
		w.Header().Set(headers.ETagHeader, `"vary"`)
		w.Header().Set(headers.VaryHeader, "*")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "body")
	}))
	defer server.Close()

	rt := &ETagTransport{Transport: newIsolatedTransport(t)}

	do := func() {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}

	do()
	do()
	assert.Empty(t, lastIfNoneMatch, "a Vary:* response must not be cached or revalidated")
}

// TestETagTransport_RequestNoStoreBypassesCache verifies a client request that
// sends Cache-Control: no-store neither reads from nor revalidates against the
// cache, even after a prior response was cached.
func TestETagTransport_RequestNoStoreBypassesCache(t *testing.T) {
	t.Parallel()

	var lastIfNoneMatch string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastIfNoneMatch = r.Header.Get(headers.IfNoneMatchHeader)
		w.Header().Set(headers.ETagHeader, `"x"`)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "body")
	}))
	defer server.Close()

	rt := &ETagTransport{Transport: newIsolatedTransport(t)}

	// Prime the cache with a normal GET.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	resp, err := rt.RoundTrip(req)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	// A no-store request must not send If-None-Match.
	req2, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	req2.Header.Set(headers.CacheControlHeader, "no-store")
	resp2, err := rt.RoundTrip(req2)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, resp2.Body)
	resp2.Body.Close()

	assert.Empty(t, lastIfNoneMatch, "a no-store request must bypass the cache")
}

// TestETagTransport_VaryHeaderMismatch verifies that a cached response's Vary
// headers are checked before attaching If-None-Match or serving a 304 from
// cache, preventing cross-representation substitution when Accept differs.
func TestETagTransport_VaryHeaderMismatch(t *testing.T) {
	t.Parallel()

	const jsonBody = `{"number":1}`
	const rawBody = `raw-body`

	t.Run("does not send If-None-Match or serve cached body on 304", func(t *testing.T) {
		t.Parallel()

		var requests atomic.Int32
		var secondIfNoneMatch string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := requests.Add(1)
			w.Header().Set(headers.VaryHeader, headers.AcceptHeader)
			w.Header().Set(headers.ETagHeader, `"v1"`)
			if n == 1 {
				w.Header().Set(headers.ContentTypeHeader, headers.ContentTypeJSON)
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, jsonBody)
				return
			}
			secondIfNoneMatch = r.Header.Get(headers.IfNoneMatchHeader)
			w.WriteHeader(http.StatusNotModified)
		}))
		defer server.Close()

		rt := &ETagTransport{Transport: newIsolatedTransport(t)}

		req1, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
		require.NoError(t, err)
		req1.Header.Set(headers.AcceptHeader, "application/vnd.github+json")
		resp1, err := rt.RoundTrip(req1)
		require.NoError(t, err)
		body1, err := io.ReadAll(resp1.Body)
		require.NoError(t, err)
		require.NoError(t, resp1.Body.Close())
		assert.Equal(t, http.StatusOK, resp1.StatusCode)
		assert.Equal(t, jsonBody, string(body1))

		req2, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
		require.NoError(t, err)
		req2.Header.Set(headers.AcceptHeader, "application/vnd.github.raw+json")
		resp2, err := rt.RoundTrip(req2)
		require.NoError(t, err)
		body2, err := io.ReadAll(resp2.Body)
		require.NoError(t, err)
		require.NoError(t, resp2.Body.Close())

		assert.Empty(t, secondIfNoneMatch, "Vary mismatch must not send prior variant's ETag")
		assert.Equal(t, http.StatusNotModified, resp2.StatusCode, "Vary mismatch must not translate 304 to cached 200")
		assert.Empty(t, string(body2), "Vary mismatch must not return the cached JSON body")
	})

	t.Run("fetches and revalidates new representation", func(t *testing.T) {
		t.Parallel()

		var ifNoneMatches []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			inm := r.Header.Get(headers.IfNoneMatchHeader)
			ifNoneMatches = append(ifNoneMatches, inm)
			w.Header().Set(headers.VaryHeader, headers.AcceptHeader)
			switch r.Header.Get(headers.AcceptHeader) {
			case "application/vnd.github+json":
				w.Header().Set(headers.ETagHeader, `"v1"`)
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, jsonBody)
			case "application/vnd.github.raw+json":
				w.Header().Set(headers.ETagHeader, `"v2"`)
				if inm == `"v2"` {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, rawBody)
			default:
				w.WriteHeader(http.StatusNotAcceptable)
			}
		}))
		defer server.Close()

		rt := &ETagTransport{Transport: newIsolatedTransport(t)}

		do := func(accept string) string {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
			require.NoError(t, err)
			req.Header.Set(headers.AcceptHeader, accept)
			resp, err := rt.RoundTrip(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			data, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			return string(data)
		}

		assert.Equal(t, jsonBody, do("application/vnd.github+json"))
		assert.Equal(t, rawBody, do("application/vnd.github.raw+json"))
		assert.Equal(t, jsonBody, do("application/vnd.github+json"))
		assert.Equal(t, rawBody, do("application/vnd.github.raw+json"))
		assert.Equal(t, []string{"", "", `"v1"`, `"v2"`}, ifNoneMatches)
	})
}

// TestETagTransport_VaryMultipleAndAbsentHeaders verifies Vary matching across
// case-insensitive, multi-header, Authorization, and absent-vs-present headers.
func TestETagTransport_VaryMultipleAndAbsentHeaders(t *testing.T) {
	t.Parallel()

	var ifNoneMatches []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inm := r.Header.Get(headers.IfNoneMatchHeader)
		ifNoneMatches = append(ifNoneMatches, inm)
		w.Header().Set(headers.VaryHeader, "accept, "+headers.AuthorizationHeader+", "+headers.GitHubAPIVersionHeader)
		if inm != "" {
			w.Header().Set(headers.ETagHeader, inm)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if r.Header.Get(headers.GitHubAPIVersionHeader) == "" {
			w.Header().Set(headers.ETagHeader, `"no-ver"`)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "default-version")
			return
		}
		w.Header().Set(headers.ETagHeader, `"with-ver"`)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "pinned-version")
	}))
	defer server.Close()

	rt := &ETagTransport{Transport: newIsolatedTransport(t)}

	do := func(apiVersion string) string {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
		require.NoError(t, err)
		req.Header.Set(headers.AuthorizationHeader, "Bearer tok")
		req.Header.Set(headers.AcceptHeader, "application/vnd.github+json")
		if apiVersion != "" {
			req.Header.Set(headers.GitHubAPIVersionHeader, apiVersion)
		}
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return string(data)
	}

	assert.Equal(t, "default-version", do(""))
	assert.Equal(t, "default-version", do(""), "matching absent Vary header must revalidate")
	assert.Equal(t, "pinned-version", do("2022-11-28"), "adding a previously absent Vary header must miss")
	assert.Equal(t, "default-version", do(""), "the retained default variant must revalidate after switching back")
	assert.Equal(t, []string{"", `"no-ver"`, "", `"no-ver"`}, ifNoneMatches)
}

// TestETagTransport_304RefreshesOrEvictsVary verifies that a 304 response
// merges and persists Vary/Cache-Control headers and evicts the entry when the
// response becomes non-storable (Vary: * or Cache-Control: no-store).
func TestETagTransport_304RefreshesOrEvictsVary(t *testing.T) {
	t.Parallel()

	t.Run("expands Vary and merges cache-policy headers on 304", func(t *testing.T) {
		t.Parallel()

		var ifNoneMatches []string
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := requests.Add(1)
			inm := r.Header.Get(headers.IfNoneMatchHeader)
			ifNoneMatches = append(ifNoneMatches, inm)
			switch n {
			case 1:
				w.Header().Set(headers.ETagHeader, `"v1"`)
				w.Header().Set(headers.VaryHeader, headers.AcceptHeader)
				w.Header().Set(headers.CacheControlHeader, "max-age=60")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "cached-v1")
			case 2:
				w.Header().Set(headers.ETagHeader, `"v1"`)
				w.Header().Set(headers.VaryHeader, headers.AcceptHeader+", "+headers.GitHubAPIVersionHeader)
				w.Header().Set(headers.CacheControlHeader, "private, max-age=30")
				w.WriteHeader(http.StatusNotModified)
			case 3:
				// Omit Vary and Cache-Control to verify persisted 304 policy headers remain.
				w.Header().Set(headers.ETagHeader, `"v1"`)
				w.WriteHeader(http.StatusNotModified)
			default:
				w.Header().Set(headers.ETagHeader, `"v2"`)
				w.Header().Set(headers.VaryHeader, headers.AcceptHeader+", "+headers.GitHubAPIVersionHeader)
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "pinned-v2")
			}
		}))
		defer server.Close()

		rt := &ETagTransport{Transport: newIsolatedTransport(t)}

		do := func(apiVersion string) (http.Header, string) {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
			require.NoError(t, err)
			req.Header.Set(headers.AcceptHeader, "application/vnd.github+json")
			if apiVersion != "" {
				req.Header.Set(headers.GitHubAPIVersionHeader, apiVersion)
			}
			resp, err := rt.RoundTrip(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			data, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			return resp.Header, string(data)
		}

		h1, b1 := do("")
		assert.Equal(t, "cached-v1", b1)
		assert.Equal(t, headers.AcceptHeader, h1.Get(headers.VaryHeader))
		assert.Equal(t, "max-age=60", h1.Get(headers.CacheControlHeader))

		h2, b2 := do("")
		assert.Equal(t, "cached-v1", b2)
		assert.Equal(t, headers.AcceptHeader+", "+headers.GitHubAPIVersionHeader, h2.Get(headers.VaryHeader))
		assert.Equal(t, "private, max-age=30", h2.Get(headers.CacheControlHeader))

		h3, b3 := do("")
		assert.Equal(t, "cached-v1", b3)
		assert.Equal(t, headers.AcceptHeader+", "+headers.GitHubAPIVersionHeader, h3.Get(headers.VaryHeader), "persisted 304 Vary must survive subsequent 304s")
		assert.Equal(t, "private, max-age=30", h3.Get(headers.CacheControlHeader), "persisted 304 Cache-Control must survive subsequent 304s")

		_, b4 := do("2022-11-28")
		assert.Equal(t, "pinned-v2", b4, "expanded Vary from 304 must invalidate mismatching request")
		assert.Equal(t, []string{"", `"v1"`, `"v1"`, ""}, ifNoneMatches)
	})

	for _, tc := range []struct {
		name   string
		header string
		value  string
	}{
		{name: "evicts on Vary star", header: headers.VaryHeader, value: "*"},
		{name: "evicts on Cache-Control no-store", header: headers.CacheControlHeader, value: "no-store"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var ifNoneMatches []string
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := requests.Add(1)
				ifNoneMatches = append(ifNoneMatches, r.Header.Get(headers.IfNoneMatchHeader))
				w.Header().Set(headers.ETagHeader, `"v1"`)
				if n == 1 {
					w.Header().Set(headers.VaryHeader, headers.AcceptHeader)
					w.Header().Set(headers.CacheControlHeader, "max-age=60")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, "cached-v1")
					return
				}
				if n == 2 {
					w.Header().Set(tc.header, tc.value)
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "fresh-v2")
			}))
			defer server.Close()

			rt := &ETagTransport{Transport: newIsolatedTransport(t)}

			do := func() (http.Header, string) {
				req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
				require.NoError(t, err)
				req.Header.Set(headers.AcceptHeader, "application/vnd.github+json")
				resp, err := rt.RoundTrip(req)
				require.NoError(t, err)
				defer resp.Body.Close()
				data, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				return resp.Header, string(data)
			}

			_, b1 := do()
			assert.Equal(t, "cached-v1", b1)

			h2, b2 := do()
			assert.Equal(t, "cached-v1", b2)
			assert.Equal(t, tc.value, h2.Get(tc.header), "returned response must reflect live 304 policy header")

			_, b3 := do()
			assert.Equal(t, "fresh-v2", b3, "evicted entry must not be reused on subsequent request")
			assert.Equal(t, []string{"", `"v1"`, ""}, ifNoneMatches)
		})
	}
}

// TestETagTransport_304DoesNotOverwriteConcurrentVariant verifies that an
// in-flight 304 revalidation cannot overwrite a different Vary variant.
func TestETagTransport_304DoesNotOverwriteConcurrentReplacement(t *testing.T) {
	t.Parallel()

	const sharedETag = `W/"shared"`
	a2Started := make(chan struct{})
	a2Release := make(chan struct{})

	var mu sync.Mutex
	var ifNoneMatches []string
	var aRequests int

	rt := &ETagTransport{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			accept := req.Header.Get(headers.AcceptHeader)
			inm := req.Header.Get(headers.IfNoneMatchHeader)
			mu.Lock()
			ifNoneMatches = append(ifNoneMatches, accept+":"+inm)
			mu.Unlock()

			newResp := func(status int, statusText, vary, body string) *http.Response {
				h := make(http.Header)
				h.Set("ETag", sharedETag)
				if vary != "" {
					h.Set(headers.VaryHeader, vary)
				}
				var rc io.ReadCloser = http.NoBody
				if body != "" {
					rc = io.NopCloser(strings.NewReader(body))
				}
				return &http.Response{
					StatusCode: status,
					Status:     statusText,
					Header:     h,
					Body:       rc,
					Request:    req,
				}
			}

			if accept == "application/json" {
				mu.Lock()
				aRequests++
				n := aRequests
				mu.Unlock()

				switch n {
				case 1:
					return newResp(http.StatusOK, "200 OK", headers.AcceptHeader, "json-A"), nil
				case 2:
					close(a2Started)
					<-a2Release
					return newResp(http.StatusNotModified, "304 Not Modified", headers.AcceptHeader+", "+headers.GitHubAPIVersionHeader, ""), nil
				default:
					return newResp(http.StatusOK, "200 OK", headers.AcceptHeader, "json-A-fresh"), nil
				}
			}

			if inm == sharedETag {
				return newResp(http.StatusNotModified, "304 Not Modified", "", ""), nil
			}
			return newResp(http.StatusOK, "200 OK", headers.AcceptHeader, "text-B"), nil
		}),
	}

	doResult := func(accept string) (int, string, error) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://example.test/resource", nil)
		if err != nil {
			return 0, "", err
		}
		req.Header.Set(headers.AcceptHeader, accept)
		resp, err := rt.RoundTrip(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			return 0, "", err
		}
		return resp.StatusCode, string(data), nil
	}
	do := func(accept string) string {
		t.Helper()
		status, body, err := doResult(accept)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, status)
		return body
	}

	// Prime cache with A.
	assert.Equal(t, "json-A", do("application/json"))

	// Start A2 revalidation and pause it while B adds another variant.
	type result struct {
		status int
		body   string
		err    error
	}
	a2Done := make(chan result, 1)
	go func() {
		status, body, err := doResult("application/json")
		a2Done <- result{status: status, body: body, err: err}
	}()
	<-a2Started

	// B misses Vary and adds another variant with the same weak ETag.
	assert.Equal(t, "text-B", do("text/plain"))

	// Release A2's 304; it must not overwrite or evict B's Vary metadata.
	close(a2Release)
	a2Res := <-a2Done
	require.NoError(t, a2Res.err)
	assert.Equal(t, http.StatusOK, a2Res.status)
	assert.Equal(t, "json-A", a2Res.body)

	// Both variants remain isolated and revalidate against their own ETag.
	assert.Equal(t, "text-B", do("text/plain"))
	assert.Equal(t, "json-A-fresh", do("application/json"))

	assert.Equal(t, []string{
		"application/json:",
		"application/json:" + sharedETag,
		"text/plain:",
		"text/plain:" + sharedETag,
		"application/json:" + sharedETag,
	}, ifNoneMatches)
}

// TestETagTransport_VaryHost verifies that Vary: Host captures and compares the
// effective outgoing Host (req.Host falling back to req.URL.Host).
func TestETagTransport_VaryHost(t *testing.T) {
	t.Parallel()

	var ifNoneMatches []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inm := r.Header.Get(headers.IfNoneMatchHeader)
		ifNoneMatches = append(ifNoneMatches, inm)
		w.Header().Set(headers.VaryHeader, "Host")
		if r.Host == "a.example.test" {
			w.Header().Set(headers.ETagHeader, `"host-a"`)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "body-a")
			return
		}
		if r.Host == "b.example.test" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set(headers.ETagHeader, `"host-default"`)
		if inm == `"host-default"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "body-default")
	}))
	defer server.Close()

	rt := &ETagTransport{Transport: newIsolatedTransport(t)}

	req1, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	req1.Host = "a.example.test"
	resp1, err := rt.RoundTrip(req1)
	require.NoError(t, err)
	b1, err := io.ReadAll(resp1.Body)
	require.NoError(t, err)
	require.NoError(t, resp1.Body.Close())
	assert.Equal(t, "body-a", string(b1))

	// Different req.Host for the same URL must not reuse host-a's ETag or cached body.
	req2, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	req2.Host = "b.example.test"
	resp2, err := rt.RoundTrip(req2)
	require.NoError(t, err)
	b2, err := io.ReadAll(resp2.Body)
	require.NoError(t, err)
	require.NoError(t, resp2.Body.Close())
	assert.Equal(t, http.StatusNotModified, resp2.StatusCode)
	assert.Empty(t, string(b2))

	// Implicit req.URL.Host matches an explicit req.Host with the same host.
	req3, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	resp3, err := rt.RoundTrip(req3)
	require.NoError(t, err)
	b3, err := io.ReadAll(resp3.Body)
	require.NoError(t, err)
	require.NoError(t, resp3.Body.Close())
	assert.Equal(t, "body-default", string(b3))

	req4, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	req4.Host = req4.URL.Host
	resp4, err := rt.RoundTrip(req4)
	require.NoError(t, err)
	b4, err := io.ReadAll(resp4.Body)
	require.NoError(t, err)
	require.NoError(t, resp4.Body.Close())
	assert.Equal(t, http.StatusOK, resp4.StatusCode)
	assert.Equal(t, "body-default", string(b4))

	assert.Equal(t, []string{"", "", "", `"host-default"`}, ifNoneMatches)
}

// TestETagTransport_VaryAcceptEncodingAndRange verifies that implicit and
// explicit Accept-Encoding: gzip remain isolated under Vary: Accept-Encoding (in
// both orders with real gzipped bodies) and that Range requests bypass the cache.
func TestETagTransport_VaryAcceptEncodingAndRange(t *testing.T) {
	t.Parallel()

	gzipBytes := func(s string) []byte {
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		_, err := io.WriteString(gw, s)
		require.NoError(t, err)
		require.NoError(t, gw.Close())
		return buf.Bytes()
	}
	gunzipBytes := func(b []byte) string {
		gr, err := gzip.NewReader(bytes.NewReader(b))
		require.NoError(t, err)
		defer gr.Close()
		out, err := io.ReadAll(gr)
		require.NoError(t, err)
		return string(out)
	}

	newGzipServer := func(ifNoneMatches *[]string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			inm := r.Header.Get(headers.IfNoneMatchHeader)
			*ifNoneMatches = append(*ifNoneMatches, inm)
			w.Header().Set(headers.VaryHeader, "Accept-Encoding")
			w.Header().Set(headers.ETagHeader, `"gzip-v1"`)
			if r.Header.Get("Range") != "" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			if inm == `"gzip-v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				w.Header().Set("Content-Encoding", "gzip")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(gzipBytes("hello-gzip"))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "hello-plain")
		}))
	}
	do := func(t *testing.T, rt *ETagTransport, serverURL, acceptEncoding string) (string, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, serverURL, nil)
		require.NoError(t, err)
		if acceptEncoding != "" {
			req.Header.Set("Accept-Encoding", acceptEncoding)
		}
		resp, err := rt.RoundTrip(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.Header.Get("Content-Encoding"), data
	}

	t.Run("implicit gzip then explicit gzip and Range", func(t *testing.T) {
		t.Parallel()

		var ifNoneMatches []string
		server := newGzipServer(&ifNoneMatches)
		defer server.Close()

		rt := &ETagTransport{Transport: newIsolatedTransport(t)}

		// Implicit gzip is transparently decoded by http.Transport and revalidates as decoded.
		ce1, b1 := do(t, rt, server.URL, "")
		assert.Empty(t, ce1)
		assert.Equal(t, "hello-gzip", string(b1))

		ce2, b2 := do(t, rt, server.URL, "")
		assert.Empty(t, ce2)
		assert.Equal(t, "hello-gzip", string(b2))

		// Explicit gzip must miss the implicit-gzip cache entry and receive raw gzipped bytes.
		ce3, b3 := do(t, rt, server.URL, "gzip")
		assert.Equal(t, "gzip", ce3)
		assert.Equal(t, "hello-gzip", gunzipBytes(b3))

		// Range GET bypasses cache and must not send If-None-Match or serve cached body.
		reqRange, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
		require.NoError(t, err)
		reqRange.Header.Set("Range", "bytes=0-3")
		respRange, err := rt.RoundTrip(reqRange)
		require.NoError(t, err)
		bRange, err := io.ReadAll(respRange.Body)
		require.NoError(t, err)
		require.NoError(t, respRange.Body.Close())
		assert.Equal(t, http.StatusNotModified, respRange.StatusCode)
		assert.Empty(t, string(bRange))

		assert.Equal(t, []string{"", `"gzip-v1"`, "", ""}, ifNoneMatches)
	})

	t.Run("explicit gzip then implicit gzip", func(t *testing.T) {
		t.Parallel()

		var ifNoneMatches []string
		server := newGzipServer(&ifNoneMatches)
		defer server.Close()

		rt := &ETagTransport{Transport: newIsolatedTransport(t)}

		// Explicit gzip caches raw compressed bytes and revalidates as compressed.
		ce1, b1 := do(t, rt, server.URL, "gzip")
		assert.Equal(t, "gzip", ce1)
		assert.Equal(t, "hello-gzip", gunzipBytes(b1))

		ce2, b2 := do(t, rt, server.URL, "gzip")
		assert.Equal(t, "gzip", ce2)
		assert.Equal(t, "hello-gzip", gunzipBytes(b2))

		// Implicit gzip must miss the explicit-gzip entry so http.Transport can decode it.
		ce3, b3 := do(t, rt, server.URL, "")
		assert.Empty(t, ce3)
		assert.Equal(t, "hello-gzip", string(b3))

		assert.Equal(t, []string{"", `"gzip-v1"`, ""}, ifNoneMatches)
	})

	t.Run("compression disabled", func(t *testing.T) {
		t.Parallel()

		var ifNoneMatches []string
		server := newGzipServer(&ifNoneMatches)
		defer server.Close()

		tr := newIsolatedTransport(t)
		tr.DisableCompression = true
		rt := &ETagTransport{Transport: tr}

		ce1, b1 := do(t, rt, server.URL, "")
		assert.Empty(t, ce1)
		assert.Equal(t, "hello-plain", string(b1))

		ce2, b2 := do(t, rt, server.URL, "")
		assert.Empty(t, ce2)
		assert.Equal(t, "hello-plain", string(b2))

		ce3, b3 := do(t, rt, server.URL, "gzip")
		assert.Equal(t, "gzip", ce3)
		assert.Equal(t, "hello-gzip", gunzipBytes(b3))

		assert.Equal(t, []string{"", `"gzip-v1"`, ""}, ifNoneMatches)
	})
}
