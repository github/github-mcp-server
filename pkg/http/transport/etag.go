package transport

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/github/github-mcp-server/v2/pkg/http/headers"
)

const (
	// defaultETagCacheSize bounds the number of cached conditional responses held
	// in memory by an ETagTransport.
	defaultETagCacheSize = 512

	// defaultMaxEntryBytes bounds the size of a single cached body. Responses
	// larger than this are still revalidated normally but are never retained, so
	// a few large reads cannot pin large buffers in memory.
	defaultMaxEntryBytes = 1 << 20 // 1 MiB

	// defaultMaxTotalBytes bounds the combined size of all cached bodies. The
	// least-recently-used entries are evicted until the cache is within budget.
	defaultMaxTotalBytes = 32 << 20 // 32 MiB
)

// revalidatedHeaders are copied from a live 304 response onto both the
// reconstructed response and (when storable) the cached entry so callers and
// subsequent revalidations observe current rate-limit, timing, and cache-policy
// headers.
var revalidatedHeaders = []string{
	"X-RateLimit-Limit",
	"X-RateLimit-Remaining",
	"X-RateLimit-Used",
	"X-RateLimit-Reset",
	"X-RateLimit-Resource",
	"Retry-After",
	"Date",
	headers.CacheControlHeader,
	headers.VaryHeader,
}

// etagEntry is a cached response body and headers keyed by an ETag.
type etagEntry struct {
	gen    uint64
	etag   string
	status int
	header http.Header
	body   []byte
	vary   http.Header
}

// matchesVary reports whether req matches every request header value recorded
// from the cached response's Vary header.
func (e etagEntry) matchesVary(req *http.Request) bool {
	for name, want := range e.vary {
		if !slices.Equal(varyHeaderValues(req, name), want) {
			return false
		}
	}
	return true
}

func mergeRevalidatedHeaders(base, live http.Header) http.Header {
	h := base.Clone()
	for _, name := range revalidatedHeaders {
		if values := live.Values(name); len(values) > 0 {
			h.Del(name)
			for _, v := range values {
				h.Add(name, v)
			}
		}
	}
	return h
}

// response reconstructs an *http.Response from a cached entry, layering the
// live 304 response's rate-limit, timing, and cache-policy headers on top so
// the caller sees the current state while receiving the cached body.
func (e etagEntry) response(live *http.Response) *http.Response {
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", e.status, http.StatusText(e.status)),
		StatusCode:    e.status,
		Proto:         live.Proto,
		ProtoMajor:    live.ProtoMajor,
		ProtoMinor:    live.ProtoMinor,
		Header:        mergeRevalidatedHeaders(e.header, live.Header),
		Body:          io.NopCloser(bytes.NewReader(e.body)),
		ContentLength: int64(len(e.body)),
		Request:       live.Request,
	}
}

type lruItem struct {
	key   string
	entry etagEntry
}

// ETagTransport is an http.RoundTripper that adds HTTP conditional-request
// support (ETag / If-None-Match) to GET requests. For each cacheable GET it
// stores the response ETag and body; on a subsequent identical request it sends
// If-None-Match and, when the server answers 304 Not Modified, serves the
// cached body instead of re-downloading it.
//
// Every request is still sent to the server, so responses are always
// revalidated and never served stale. A 304 Not Modified does not count against
// the GitHub REST API primary rate limit, so revalidated requests conserve
// rate-limit budget and bandwidth.
//
// Cached entries are scoped by the request's Authorization header and any
// Vary-nominated request headers so responses are never shared across tokens
// or representations. Header-modifying transports (such as BearerAuthTransport
// and UserAgentTransport) must wrap outside ETagTransport so outgoing headers
// are visible here; headers injected by an inner RoundTripper cannot be
// observed. Responses marked non-storable by HTTP cache directives (request or
// response Cache-Control: no-store, or Vary: *) are never retained. The cache is
// bounded both by entry count and by a total-byte budget (LRU) and is safe for
// concurrent use.
//
// This transport is intended for the long-lived local (stdio) server only. The
// hosted, horizontally-scaled server constructs a fresh REST client per request
// and does not use it, so an in-process cache adds nothing there.
type ETagTransport struct {
	Transport http.RoundTripper

	// MaxEntries bounds the number of cached responses. When zero,
	// defaultETagCacheSize is used.
	MaxEntries int

	// MaxEntryBytes bounds the size of a single cached body. Responses larger
	// than this are revalidated but not retained. When zero, defaultMaxEntryBytes
	// is used.
	MaxEntryBytes int

	// MaxTotalBytes bounds the combined size of all cached bodies. When zero,
	// defaultMaxTotalBytes is used.
	MaxTotalBytes int

	mu       sync.Mutex
	ll       *list.List
	items    map[uint64]*list.Element
	curBytes int
	nextGen  uint64
}

func (t *ETagTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt := t.Transport
	if rt == nil {
		rt = http.DefaultTransport
	}

	// Only cache GET requests, never override a caller-supplied conditional or
	// Range header, and honor a client request to bypass the cache entirely.
	if req.Method != http.MethodGet || req.Header.Get(headers.IfNoneMatchHeader) != "" || req.Header.Get("Range") != "" || hasNoStore(req.Header) {
		return rt.RoundTrip(req)
	}

	key := cacheKey(req)
	cached, ok := t.get(key, req)

	cloned := req.Clone(req.Context())
	if ok {
		cloned.Header.Set(headers.IfNoneMatchHeader, cached.etag)
	}

	resp, err := rt.RoundTrip(cloned)
	if err != nil {
		return resp, err
	}

	if resp.StatusCode == http.StatusNotModified && ok {
		// Discard the empty 304 body and serve the cached response instead.
		if resp.Body != nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		hasVary := len(resp.Header.Values(headers.VaryHeader)) > 0
		var vary http.Header
		if hasVary {
			vary = captureVary(req, resp.Header)
		}
		if !storable(resp) {
			t.removeIfGen(key, cached.gen)
		} else {
			t.refreshOn304(key, cached.gen, resp.Header, vary, hasVary, req)
		}
		return cached.response(resp), nil
	}

	if resp.StatusCode == http.StatusOK {
		etag := resp.Header.Get(headers.ETagHeader)

		// Drop any prior entry and skip caching when the response is missing an
		// ETag or is marked non-storable by HTTP cache directives.
		if etag == "" || !storable(resp) {
			t.removeMatching(key, req)
			return resp, nil
		}

		maxEntry := t.maxEntryBytes()
		limited := io.LimitReader(resp.Body, int64(maxEntry)+1)
		body, readErr := io.ReadAll(limited)
		if readErr != nil {
			resp.Body.Close()
			return nil, readErr
		}

		if len(body) > maxEntry {
			t.removeMatching(key, req)
			resp.Body = struct {
				io.Reader
				io.Closer
			}{io.MultiReader(bytes.NewReader(body), resp.Body), resp.Body}
			return resp, nil
		}

		resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.ContentLength = int64(len(body))

		t.add(key, req, etagEntry{
			etag:   etag,
			status: resp.StatusCode,
			header: resp.Header.Clone(),
			body:   body,
			vary:   captureVary(req, resp.Header),
		})
	}

	return resp, nil
}

// hasNoStore reports whether a Cache-Control header carries the no-store
// directive.
func hasNoStore(h http.Header) bool {
	for _, cc := range h.Values(headers.CacheControlHeader) {
		for directive := range strings.SplitSeq(cc, ",") {
			if strings.EqualFold(strings.TrimSpace(directive), "no-store") {
				return true
			}
		}
	}
	return false
}

// storable reports whether a response may be retained. Responses that request
// no-store or that vary on every request (Vary: *) must not be cached.
func storable(resp *http.Response) bool {
	return !hasNoStore(resp.Header) && !hasVaryStar(resp.Header)
}

func hasVaryStar(header http.Header) bool {
	for _, vary := range header.Values(headers.VaryHeader) {
		for field := range strings.SplitSeq(vary, ",") {
			if strings.TrimSpace(field) == "*" {
				return true
			}
		}
	}
	return false
}

// captureVary records the request header values nominated by respHeader's Vary
// header, excluding Authorization which is already incorporated into cacheKey.
func captureVary(req *http.Request, respHeader http.Header) http.Header {
	var captured http.Header
	for _, vary := range respHeader.Values(headers.VaryHeader) {
		for rawField := range strings.SplitSeq(vary, ",") {
			field := strings.TrimSpace(rawField)
			if field == "" {
				continue
			}
			canonical := http.CanonicalHeaderKey(field)
			if canonical == headers.AuthorizationHeader {
				continue
			}
			if captured == nil {
				captured = make(http.Header)
			}
			captured[canonical] = varyHeaderValues(req, canonical)
		}
	}
	return captured
}

// varyHeaderValues returns the request header values for a canonical Vary header
// name, resolving Go's outgoing Host (req.Host falling back to req.URL.Host)
// and preserving literal Accept-Encoding values so implicit and explicit gzip
// modes stay isolated.
func varyHeaderValues(req *http.Request, canonical string) []string {
	if canonical == "Host" {
		if h := effectiveHost(req); h != "" {
			return []string{h}
		}
	}
	return slices.Clone(req.Header.Values(canonical))
}

func effectiveHost(req *http.Request) string {
	if req.Host != "" {
		return req.Host
	}
	if req.URL != nil {
		return req.URL.Host
	}
	return ""
}

func cacheKey(req *http.Request) string {
	sum := sha256.Sum256([]byte(req.Header.Get(headers.AuthorizationHeader)))
	return req.Method + " " + req.URL.String() + " " + hex.EncodeToString(sum[:8])
}

func (t *ETagTransport) get(key string, req *http.Request) (etagEntry, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.items == nil {
		return etagEntry{}, false
	}
	for el := t.ll.Front(); el != nil; el = el.Next() {
		item := el.Value.(*lruItem)
		if item.key != key || !item.entry.matchesVary(req) {
			continue
		}
		t.ll.MoveToFront(el)
		return item.entry, true
	}
	return etagEntry{}, false
}

func (t *ETagTransport) maxEntryBytes() int {
	if t.MaxEntryBytes > 0 {
		return t.MaxEntryBytes
	}
	return defaultMaxEntryBytes
}

func (t *ETagTransport) maxTotalBytes() int {
	if t.MaxTotalBytes > 0 {
		return t.MaxTotalBytes
	}
	return defaultMaxTotalBytes
}

// refreshOn304 updates the stored headers and (when supplied) Vary metadata for
// the entry identified by gen, avoiding overwriting a concurrent replacement.
func (t *ETagTransport) refreshOn304(key string, gen uint64, liveHeader, vary http.Header, hasVary bool, req *http.Request) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.items == nil {
		return
	}
	el, ok := t.items[gen]
	if !ok {
		return
	}
	item := el.Value.(*lruItem)
	if item.key != key {
		return
	}
	item.entry.header = mergeRevalidatedHeaders(item.entry.header, liveHeader)
	if hasVary {
		t.removeMatchingLocked(key, req, gen)
		item.entry.vary = vary
	}
}

// removeIfGen drops the cached entry only if its generation matches gen.
func (t *ETagTransport) removeIfGen(key string, gen uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.removeIfGenLocked(key, gen)
}

func (t *ETagTransport) removeIfGenLocked(key string, gen uint64) {
	el, ok := t.items[gen]
	if !ok || el.Value.(*lruItem).key != key {
		return
	}
	t.removeElementLocked(el)
}

func (t *ETagTransport) removeMatching(key string, req *http.Request) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.removeMatchingLocked(key, req, 0)
}

func (t *ETagTransport) removeForResponseLocked(key string, req *http.Request, vary http.Header) {
	for el := t.ll.Front(); el != nil; {
		next := el.Next()
		item := el.Value.(*lruItem)
		if item.key == key && (!sameVaryNames(item.entry.vary, vary) || item.entry.matchesVary(req)) {
			t.removeElementLocked(el)
		}
		el = next
	}
}

func sameVaryNames(a, b http.Header) bool {
	if len(a) != len(b) {
		return false
	}
	for name := range a {
		if _, ok := b[name]; !ok {
			return false
		}
	}
	return true
}

func (t *ETagTransport) removeMatchingLocked(key string, req *http.Request, keepGen uint64) {
	if t.items == nil {
		return
	}
	for el := t.ll.Front(); el != nil; {
		next := el.Next()
		item := el.Value.(*lruItem)
		if item.key == key && item.entry.gen != keepGen && item.entry.matchesVary(req) {
			t.removeElementLocked(el)
		}
		el = next
	}
}

func (t *ETagTransport) removeElementLocked(el *list.Element) {
	item := el.Value.(*lruItem)
	t.curBytes -= len(item.entry.body)
	t.ll.Remove(el)
	delete(t.items, item.entry.gen)
}

func (t *ETagTransport) add(key string, req *http.Request, entry etagEntry) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.items == nil {
		t.items = make(map[uint64]*list.Element)
		t.ll = list.New()
	}
	t.removeForResponseLocked(key, req, entry.vary)
	t.nextGen++
	entry.gen = t.nextGen
	el := t.ll.PushFront(&lruItem{key: key, entry: entry})
	t.items[entry.gen] = el
	t.curBytes += len(entry.body)

	limit := t.MaxEntries
	if limit <= 0 {
		limit = defaultETagCacheSize
	}
	maxBytes := t.maxTotalBytes()
	// Evict least-recently-used entries until within both the entry-count and
	// total-byte budgets. Always keep at least the entry just inserted.
	for t.ll.Len() > 1 && (t.ll.Len() > limit || t.curBytes > maxBytes) {
		oldest := t.ll.Back()
		if oldest == nil {
			break
		}
		item := oldest.Value.(*lruItem)
		t.removeElementLocked(t.items[item.entry.gen])
	}
}
