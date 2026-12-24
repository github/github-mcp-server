package github

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"weak"

	ghcontext "github.com/github/github-mcp-server/v2/pkg/context"
	gogithub "github.com/google/go-github/v92/github"
)

// The account, notification, team and governance event pollers read list
// endpoints on every poll. They share one conditional-request layer so a quiet
// poll costs a "304 Not Modified", which GitHub does not count against the
// primary rate limit, and so that two subscriptions reading the same URL cost
// one request's worth of bandwidth between changes.

const (
	accountsPerPage = 100
	// accountsCacheMaxEntries and accountsCacheMaxBytes bound the responses
	// remembered for conditional requests.
	accountsCacheMaxEntries = 512
	accountsCacheMaxBytes   = 32 << 20
	// accountsCacheMaxEntryBytes keeps one oversized page from evicting the rest.
	accountsCacheMaxEntryBytes = 4 << 20
)

// accountsCachedResponse is a response remembered for revalidation.
type accountsCachedResponse struct {
	key          string
	etag         string
	lastModified string
	body         []byte
	nextPage     int
	pollInterval time.Duration
}

// accountsConditionalCache remembers the latest successful response per URL,
// least recently used first out. It holds no credentials.
//
// A cached body is only ever served when GitHub answers 304 to a request that
// carried its validators, so serving it is exactly as safe as reading it again:
// GitHub decides, for the caller's own credentials, that the content is
// unchanged. Entries are also scoped to the caller, so one caller's validators
// are never sent on another's behalf; see accountsCacheFor.
type accountsConditionalCache struct {
	mu    sync.Mutex
	order *list.List // of *accountsCachedResponse, most recent first
	items map[string]*list.Element
	bytes int
}

func newAccountsConditionalCache() *accountsConditionalCache {
	return &accountsConditionalCache{order: list.New(), items: map[string]*list.Element{}}
}

var accountsHTTPCache = newAccountsConditionalCache()

func (c *accountsConditionalCache) get(key string) (accountsCachedResponse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return accountsCachedResponse{}, false
	}
	c.order.MoveToFront(el)
	return *el.Value.(*accountsCachedResponse), true
}

func (c *accountsConditionalCache) put(entry accountsCachedResponse) {
	if len(entry.body) > accountsCacheMaxEntryBytes {
		c.forget(entry.key)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[entry.key]; ok {
		c.bytes -= len(el.Value.(*accountsCachedResponse).body)
		c.order.Remove(el)
	}
	c.items[entry.key] = c.order.PushFront(&entry)
	c.bytes += len(entry.body)
	for c.order.Len() > accountsCacheMaxEntries || c.bytes > accountsCacheMaxBytes {
		oldest := c.order.Back()
		evicted := oldest.Value.(*accountsCachedResponse)
		c.order.Remove(oldest)
		delete(c.items, evicted.key)
		c.bytes -= len(evicted.body)
	}
}

func (c *accountsConditionalCache) forget(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.bytes -= len(el.Value.(*accountsCachedResponse).body)
		c.order.Remove(el)
		delete(c.items, key)
	}
}

// accountsPage describes one response, whether it was read or revalidated.
type accountsPage struct {
	// NextPage is the next page of a list, or zero on the last.
	NextPage int
	// PollInterval is the pace GitHub asks pollers to keep (X-Poll-Interval).
	PollInterval time.Duration
	// Date is GitHub's clock when it answered, which is the clock the
	// timestamps in its payloads are on.
	Date time.Time
	// Revalidated reports that the body came from the conditional cache.
	Revalidated bool
}

// accountsScope names the caller by a hash of its token, or is empty when the
// context carries none, as it does on a single-user server.
func accountsScope(ctx context.Context) string {
	info, ok := ghcontext.GetTokenInfo(ctx)
	if !ok || info == nil || info.Token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(info.Token))
	return hex.EncodeToString(sum[:8])
}

// accountsClientCaches holds the caches of callers that have no token in their
// context, one per client, and so never shared between clients. They go away
// with their client.
var accountsClientCaches sync.Map // weak.Pointer[gogithub.Client] to *accountsConditionalCache

// accountsCacheFor returns the cache a caller's responses are remembered in,
// and the scope that keys them. Callers whose token is known share the
// process-wide cache, apart by token. A caller whose token is not known is
// told apart by its client, which carries its credentials, so independently
// authenticated clients in one process never share validators or bodies.
func accountsCacheFor(ctx context.Context, client *gogithub.Client) (*accountsConditionalCache, string) {
	if scope := accountsScope(ctx); scope != "" {
		return accountsHTTPCache, scope
	}
	key := weak.Make(client)
	if cache, ok := accountsClientCaches.Load(key); ok {
		return cache.(*accountsConditionalCache), ""
	}
	cache, loaded := accountsClientCaches.LoadOrStore(key, newAccountsConditionalCache())
	if !loaded {
		runtime.AddCleanup(client, func(key weak.Pointer[gogithub.Client]) { accountsClientCaches.Delete(key) }, key)
	}
	return cache.(*accountsConditionalCache), ""
}

// accountsFetch GETs path, relative to the API base URL, into out, as a
// conditional request when an earlier response for the same URL is known.
// A 404 is returned as found=false when allowMissing is set and otherwise as
// the extension's NotFound error, like every other failure.
func accountsFetch(ctx context.Context, client *gogithub.Client, path string, out any, operation, target string, allowMissing bool) (accountsPage, bool, error) {
	req, err := client.NewRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return accountsPage{}, false, err
	}
	cache, scope := accountsCacheFor(ctx, client)
	key := req.URL.String()
	if scope != "" {
		key = scope + "|" + key
	}
	cached, haveCached := cache.get(key)
	if haveCached {
		if cached.etag != "" {
			req.Header.Set("If-None-Match", cached.etag)
		}
		if cached.lastModified != "" {
			req.Header.Set("If-Modified-Since", cached.lastModified)
		}
	}

	var raw json.RawMessage
	resp, err := client.Do(req, &raw)
	if resp != nil && resp.Response != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		switch {
		case resp != nil && resp.Response != nil && resp.StatusCode == http.StatusNotModified && haveCached:
			page := accountsPage{NextPage: cached.nextPage, PollInterval: cached.pollInterval, Date: accountsResponseDate(resp), Revalidated: true}
			if resp.Header.Get("Link") != "" {
				// A 304 can still carry a Link that moved, as when the list
				// beyond this page grew.
				page.NextPage = resp.NextPage
			}
			if pollInterval := accountsPollInterval(resp); pollInterval > 0 {
				page.PollInterval = pollInterval
			}
			if err := json.Unmarshal(cached.body, out); err != nil {
				cache.forget(key)
				return accountsPage{}, false, err
			}
			return page, true, nil
		case resp != nil && resp.Response != nil && resp.StatusCode == http.StatusNotFound && allowMissing:
			cache.forget(key)
			return accountsPage{Date: accountsResponseDate(resp), PollInterval: accountsPollInterval(resp)}, false, nil
		}
		return accountsPage{}, false, eventsAPIError(operation, target, resp, err)
	}

	page := accountsPage{NextPage: resp.NextPage, PollInterval: accountsPollInterval(resp), Date: accountsResponseDate(resp)}
	if err := json.Unmarshal(raw, out); err != nil {
		return accountsPage{}, false, err
	}
	etag, lastModified := resp.Header.Get("ETag"), resp.Header.Get("Last-Modified")
	if etag != "" || lastModified != "" {
		cache.put(accountsCachedResponse{
			key: key, etag: etag, lastModified: lastModified, body: raw,
			nextPage: page.NextPage, pollInterval: page.PollInterval,
		})
	}
	return page, true, nil
}

func accountsPollInterval(resp *gogithub.Response) time.Duration {
	seconds, err := strconv.Atoi(resp.Header.Get("X-Poll-Interval"))
	if err != nil || seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

func accountsResponseDate(resp *gogithub.Response) time.Time {
	date, err := http.ParseTime(resp.Header.Get("Date"))
	if err != nil {
		return time.Time{}
	}
	return date.UTC()
}

// accountsItems is a page of a list. Most list endpoints answer with a bare
// array; a few wrap it as {"total_count": n, "<name>": [...]}. Either is read,
// so the pollers do not depend on which an endpoint, or a GitHub release,
// uses.
type accountsItems[T any] []T

func (l *accountsItems[T]) UnmarshalJSON(data []byte) error {
	if trimmed := bytes.TrimSpace(data); len(trimmed) > 0 && trimmed[0] == '{' {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &fields); err != nil {
			return err
		}
		var wrapped []json.RawMessage
		for _, field := range fields {
			if trimmed := bytes.TrimSpace(field); len(trimmed) > 0 && trimmed[0] == '[' {
				wrapped = append(wrapped, trimmed)
			}
		}
		if len(wrapped) != 1 {
			return fmt.Errorf("a list was expected, got an object with %d lists", len(wrapped))
		}
		data = wrapped[0]
	}
	var items []T
	if err := json.Unmarshal(data, &items); err != nil {
		return err
	}
	*l = items
	return nil
}

// accountsListAll reads a list page by page, accountsPerPage at a time, until
// it ends or maxPages pages have been read. more reports that pages remain
// unread. The first page's X-Poll-Interval is returned in the page.
func accountsListAll[T any](ctx context.Context, client *gogithub.Client, path string, maxPages int, operation, target string, allowMissing bool) (items []T, first accountsPage, found bool, more bool, err error) {
	for number := 1; number <= maxPages; number++ {
		var batch accountsItems[T]
		page, ok, err := accountsFetch(ctx, client, accountsPath(path, "per_page", strconv.Itoa(accountsPerPage), "page", strconv.Itoa(number)), &batch, operation, target, allowMissing && number == 1)
		if err != nil {
			return nil, accountsPage{}, false, false, err
		}
		if number == 1 {
			first = page
			if !ok {
				return nil, first, false, false, nil
			}
		}
		items = append(items, batch...)
		if page.NextPage == 0 {
			return items, first, true, false, nil
		}
	}
	return items, first, true, true, nil
}

// accountsPath returns path with the given query pairs appended. Pairs are
// added in a fixed order, so the same request always has the same URL, which
// the conditional cache relies on.
func accountsPath(path string, pairs ...string) string {
	values := url.Values{}
	base, existing, _ := strings.Cut(path, "?")
	if existing != "" {
		if parsed, err := url.ParseQuery(existing); err == nil {
			values = parsed
		}
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		values.Set(pairs[i], pairs[i+1])
	}
	if len(values) == 0 {
		return base
	}
	return base + "?" + values.Encode()
}

// accountsSegments escapes path segments for use in an API path.
func accountsSegments(segments ...string) []any {
	out := make([]any, len(segments))
	for i, s := range segments {
		out[i] = url.PathEscape(s)
	}
	return out
}
