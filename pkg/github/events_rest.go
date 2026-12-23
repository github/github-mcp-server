package github

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	gogithub "github.com/google/go-github/v92/github"
)

// restPage is one page of a REST list read with a conditional request.
type restPage[T any] struct {
	Items []T
	// NotModified reports that the page is unchanged since the entity tag it
	// was read with. GitHub answers such a request without spending rate limit.
	NotModified bool
	// ETag is the entity tag of the page, in the compact form of etagToken.
	ETag     string
	NextPage int
	LastPage int
	// PollEvery is the interval GitHub asks to be polled at, if it says.
	PollEvery time.Duration
	// ServerTime is the time on GitHub's clock when it answered, which sets a
	// position without depending on the local clock.
	ServerTime time.Time
}

// listRESTPage reads one page of a list endpoint with its own response type,
// since the go-github types lack fields the issue endpoints now return. When
// etag is the tag of the page as last read, an unchanged page comes back
// NotModified and without items.
//
// The response is returned for translating failures with eventsAPIError.
func listRESTPage[T any](ctx context.Context, client *gogithub.Client, path string, query url.Values, etag string) (restPage[T], *gogithub.Response, error) {
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := client.NewRequest(ctx, http.MethodGet, target, nil)
	if err != nil {
		return restPage[T]{}, nil, err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etagHeader(etag))
	}

	var items []T
	resp, err := client.Do(req, &items)
	if resp != nil && resp.Response != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	page := restPage[T]{Items: items}
	if resp == nil || resp.Response == nil {
		return page, resp, err
	}
	if resp.StatusCode == http.StatusNotModified {
		page.NotModified, page.ETag, page.Items = true, etag, nil
		return page, resp, nil
	}
	if err != nil {
		return page, resp, err
	}
	page.ETag = etagToken(resp.Header.Get("ETag"))
	page.NextPage, page.LastPage = resp.NextPage, resp.LastPage
	if seconds, convErr := strconv.Atoi(resp.Header.Get("X-Poll-Interval")); convErr == nil && seconds > 0 {
		page.PollEvery = time.Duration(seconds) * time.Second
	}
	page.ServerTime = serverTimeOf(resp)
	return page, resp, nil
}

// restObject is one object read with a conditional request.
type restObject[T any] struct {
	Value       T
	NotModified bool
	ETag        string
	ServerTime  time.Time
}

// getRESTObject reads one object with the same conditional handling as
// listRESTPage.
func getRESTObject[T any](ctx context.Context, client *gogithub.Client, path, etag string) (restObject[T], *gogithub.Response, error) {
	var obj restObject[T]
	req, err := client.NewRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return obj, nil, err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etagHeader(etag))
	}
	resp, err := client.Do(req, &obj.Value)
	if resp == nil || resp.Response == nil {
		return obj, resp, err
	}
	defer func() { _ = resp.Body.Close() }()
	obj.ServerTime = serverTimeOf(resp)
	switch {
	case resp.StatusCode == http.StatusNotModified:
		obj.NotModified, obj.ETag = true, etag
		return obj, resp, nil
	case err == nil:
		obj.ETag = etagToken(resp.Header.Get("ETag"))
	}
	return obj, resp, err
}

func serverTimeOf(resp *gogithub.Response) time.Time {
	t, _ := http.ParseTime(resp.Header.Get("Date"))
	return t
}

// etagToken reduces an entity tag to the opaque part that identifies the
// content, so a cursor holds 64 characters rather than the quoted, weak form.
// GitHub compares the weak form for conditional requests on these endpoints.
func etagToken(header string) string {
	return strings.Trim(strings.TrimPrefix(strings.TrimSpace(header), "W/"), `"`)
}

func etagHeader(token string) string {
	return `W/"` + token + `"`
}

// restPath builds the path of a repository endpoint. Owner and repo are
// validated identifiers, and are escaped regardless.
func restPath(owner, repo string, segments ...string) string {
	parts := append([]string{"repos", url.PathEscape(owner), url.PathEscape(repo)}, segments...)
	return strings.Join(parts, "/")
}

// serverNow is the time on GitHub's clock when known, otherwise the local one.
func serverNow(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now().UTC()
	}
	return t.UTC()
}
