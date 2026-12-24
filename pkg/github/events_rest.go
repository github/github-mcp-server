package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"

	gogithub "github.com/google/go-github/v92/github"
)

// Bound what a validator may take of the 2 KiB cursor.
const (
	maxCursorETag         = 128
	maxCursorLastModified = 64
)

// restValidator travels in a cursor, so any instance of a stateless server can
// revalidate the last complete read. Never apply one to a partly drained list.
type restValidator struct {
	ETag     string `json:"e,omitempty"`
	Modified string `json:"m,omitempty"`
}

func restValidatorOf(h http.Header) restValidator {
	if tag := h.Get("ETag"); tag != "" && len(tag) <= maxCursorETag {
		return restValidator{ETag: tag}
	}
	if modified := h.Get("Last-Modified"); len(modified) <= maxCursorLastModified {
		return restValidator{Modified: modified}
	}
	return restValidator{}
}

// restRead is what a conditional GET learned besides the body. GitHub sends
// X-Poll-Interval and Date with a 304 as well, so a quiet poll keeps them.
type restRead struct {
	// Response is kept on failure, when there is one, for eventsAPIError.
	Response     *gogithub.Response
	Validator    restValidator
	NotModified  bool
	PollInterval time.Duration
	Date         time.Time
}

// getConditional GETs path into dst, revalidating with v. A 304 answers only a
// conditional request, and keeps v; otherwise Validator is that of the new body.
func getConditional(ctx context.Context, client *gogithub.Client, path string, v restValidator, dst any) (restRead, error) {
	req, err := client.NewRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return restRead{}, err
	}
	if v.ETag != "" {
		req.Header.Set("If-None-Match", v.ETag)
	} else if v.Modified != "" {
		req.Header.Set("If-Modified-Since", v.Modified)
	}
	resp, err := client.Do(req, dst)
	if resp == nil || resp.Response == nil {
		return restRead{Response: resp}, err
	}
	defer func() { _ = resp.Body.Close() }()
	read := restRead{Response: resp, PollInterval: restPollInterval(resp.Header), Date: restDate(resp.Header)}
	if resp.StatusCode == http.StatusNotModified && v != (restValidator{}) {
		read.Validator, read.NotModified = v, true
		return read, nil
	}
	if err == nil {
		read.Validator = restValidatorOf(resp.Header)
	}
	return read, err
}

// restPollInterval is the wait GitHub asks pollers for with X-Poll-Interval,
// or zero. More than a day is taken to be malformed.
func restPollInterval(h http.Header) time.Duration {
	seconds, err := strconv.Atoi(h.Get("X-Poll-Interval"))
	if err != nil || seconds <= 0 || seconds > 86400 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

// restDate is GitHub's clock when it answered, which the timestamps in its
// payloads are on, or zero.
func restDate(h http.Header) time.Time {
	date, err := http.ParseTime(h.Get("Date"))
	if err != nil {
		return time.Time{}
	}
	return date.UTC()
}

// eventsDigest is a short stable fingerprint, for noticing that a value has
// changed, or telling credentials apart, without keeping the value.
func eventsDigest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:8])
}
