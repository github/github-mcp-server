package github

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetConditional(t *testing.T) {
	t.Parallel()
	const modified = "Fri, 01 May 2026 12:00:00 GMT"
	tooLong := strings.Repeat("x", maxCursorETag+1)
	for _, tc := range []struct {
		name               string
		held               restValidator
		sentETag, sentIMS  string
		status             int
		etag, lastModified string
		want               restValidator
		notModified        bool
		fails              bool
	}{
		{name: "an ETag is preferred and a 304 keeps it", held: restValidator{ETag: `W/"a"`, Modified: modified},
			sentETag: `W/"a"`, status: http.StatusNotModified, want: restValidator{ETag: `W/"a"`, Modified: modified}, notModified: true},
		{name: "Last-Modified revalidates without an ETag", held: restValidator{Modified: modified},
			sentIMS: modified, status: http.StatusNotModified, want: restValidator{Modified: modified}, notModified: true},
		{name: "a 304 to an unconditional request is a failure", status: http.StatusNotModified, fails: true},
		{name: "a new body replaces the validator", held: restValidator{ETag: `W/"a"`}, sentETag: `W/"a"`,
			status: http.StatusOK, etag: `W/"b"`, lastModified: modified, want: restValidator{ETag: `W/"b"`}},
		{name: "an oversized ETag falls back to Last-Modified", status: http.StatusOK,
			etag: tooLong, lastModified: modified, want: restValidator{Modified: modified}},
		{name: "oversized validators are not kept", status: http.StatusOK, etag: tooLong, lastModified: tooLong},
		{name: "a failure keeps no validator", held: restValidator{ETag: `W/"a"`}, sentETag: `W/"a"`,
			status: http.StatusForbidden, etag: `W/"b"`, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			api, client := newFakeGitHub(t)
			api.date = eventsTestEpoch
			api.fail("/resource", func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, tc.sentETag, r.Header.Get("If-None-Match"))
				assert.Equal(t, tc.sentIMS, r.Header.Get("If-Modified-Since"))
				w.Header().Set("ETag", tc.etag)
				w.Header().Set("Last-Modified", tc.lastModified)
				w.Header().Set("X-Poll-Interval", "70")
				w.WriteHeader(tc.status)
				if tc.status == http.StatusOK {
					_, _ = w.Write([]byte(`{}`))
				}
			})
			var body map[string]any
			read, err := getConditional(t.Context(), client, "resource", tc.held, &body)
			require.Equal(t, tc.fails, err != nil, "error: %v", err)
			require.NotNil(t, read.Response)
			assert.Equal(t, tc.status, read.Response.StatusCode)
			assert.Equal(t, tc.notModified, read.NotModified)
			assert.Equal(t, tc.want, read.Validator)
			assert.Equal(t, 70*time.Second, read.PollInterval)
			assert.Equal(t, eventsTestEpoch.UTC(), read.Date)
		})
	}
}

func TestRestPollInterval(t *testing.T) {
	t.Parallel()
	for header, want := range map[string]time.Duration{
		"": 0, "soon": 0, "0": 0, "-5": 0, "86401": 0, "99999999999999999999": 0,
		"60": time.Minute, "86400": 24 * time.Hour,
	} {
		h := http.Header{}
		h.Set("X-Poll-Interval", header)
		assert.Equal(t, want, restPollInterval(h), "X-Poll-Interval: %q", header)
	}
}
