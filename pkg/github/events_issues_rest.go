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

// issueRESTPage is one page of a REST list read with a conditional request.
type issueRESTPage[T any] struct {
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

// listIssueRESTPage reads one page of a list endpoint with its own response type,
// since the go-github types lack fields the issue endpoints now return. When
// etag is the tag of the page as last read, an unchanged page comes back
// NotModified and without items.
//
// The response is returned for translating failures with eventsAPIError.
func listIssueRESTPage[T any](ctx context.Context, client *gogithub.Client, path string, query url.Values, etag string) (issueRESTPage[T], *gogithub.Response, error) {
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := client.NewRequest(ctx, http.MethodGet, target, nil)
	if err != nil {
		return issueRESTPage[T]{}, nil, err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", issueETagHeader(etag))
	}

	var items []T
	resp, err := client.Do(req, &items)
	if resp != nil && resp.Response != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	page := issueRESTPage[T]{Items: items}
	if resp == nil || resp.Response == nil {
		return page, resp, err
	}
	// GitHub's clock and requested interval come with a 304 as well, so a
	// quiet poll keeps them.
	page.PollEvery = issuePollEvery(resp)
	page.ServerTime = issueServerTimeOf(resp)
	if resp.StatusCode == http.StatusNotModified {
		page.NotModified, page.ETag, page.Items = true, etag, nil
		return page, resp, nil
	}
	if err != nil {
		return page, resp, err
	}
	page.ETag = issueETagToken(resp.Header.Get("ETag"))
	page.NextPage, page.LastPage = resp.NextPage, resp.LastPage
	return page, resp, nil
}

// issuePollEvery is the interval GitHub asks to be polled at, if it says.
func issuePollEvery(resp *gogithub.Response) time.Duration {
	if seconds, err := strconv.Atoi(resp.Header.Get("X-Poll-Interval")); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	return 0
}

// issueRESTObject is one object read with a conditional request.
type issueRESTObject[T any] struct {
	Value       T
	NotModified bool
	ETag        string
	PollEvery   time.Duration
	ServerTime  time.Time
}

// getIssueRESTObject reads one object with the same conditional handling as
// listIssueRESTPage.
func getIssueRESTObject[T any](ctx context.Context, client *gogithub.Client, path, etag string) (issueRESTObject[T], *gogithub.Response, error) {
	var obj issueRESTObject[T]
	req, err := client.NewRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return obj, nil, err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", issueETagHeader(etag))
	}
	resp, err := client.Do(req, &obj.Value)
	if resp == nil || resp.Response == nil {
		return obj, resp, err
	}
	defer func() { _ = resp.Body.Close() }()
	obj.PollEvery, obj.ServerTime = issuePollEvery(resp), issueServerTimeOf(resp)
	switch {
	case resp.StatusCode == http.StatusNotModified:
		obj.NotModified, obj.ETag = true, etag
		return obj, resp, nil
	case err == nil:
		obj.ETag = issueETagToken(resp.Header.Get("ETag"))
	}
	return obj, resp, err
}

func issueServerTimeOf(resp *gogithub.Response) time.Time {
	t, _ := http.ParseTime(resp.Header.Get("Date"))
	return t
}

// issueETagToken reduces an entity tag to the opaque part that identifies the
// content, so a cursor holds 64 characters rather than the quoted, weak form.
// GitHub compares the weak form for conditional requests on these endpoints.
func issueETagToken(header string) string {
	return strings.Trim(strings.TrimPrefix(strings.TrimSpace(header), "W/"), `"`)
}

func issueETagHeader(token string) string {
	return `W/"` + token + `"`
}

// issueRESTPath builds the path of a repository endpoint. Owner and repo are
// validated identifiers, and are escaped regardless.
func issueRESTPath(owner, repo string, segments ...string) string {
	parts := append([]string{"repos", url.PathEscape(owner), url.PathEscape(repo)}, segments...)
	return strings.Join(parts, "/")
}

// issueServerNow is the time on GitHub's clock when known, otherwise the local one.
func issueServerNow(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now().UTC()
	}
	return t.UTC()
}
