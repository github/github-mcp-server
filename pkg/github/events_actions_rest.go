package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
)

// Keep validators in the cursor, not in a process-wide response cache. A
// stateless server can revalidate the same position on any instance.
type actionsValidators struct {
	ETag     string `json:"e,omitempty"`
	Modified string `json:"m,omitempty"`
	Interval int    `json:"i,omitempty"`
}

type actionsRead struct {
	actionsValidators
	body        []byte
	nextPage    int
	notModified bool
}

func (v actionsValidators) interval() time.Duration {
	return time.Duration(v.Interval) * time.Second
}

// Catch up immediately unless GitHub asks us to wait. A 304 on the latest
// snapshot must not strand earlier records behind the cursor.
func (v *actionsValidators) more(result *events.PollResult) {
	v.ETag, v.Modified = "", ""
	result.HasMore = true
	result.NextPoll = v.interval()
}

type actionsREST struct {
	client eventsClientFunc
	reads  sync.Map
}

type actionsReadCall struct {
	done     chan struct{}
	read     actionsRead
	err      error
	canceled bool
}

// Concurrent interests in the same snapshot (e.g. four job transitions)
// share a read only for the same client, endpoint and conditional headers.
func (s *actionsREST) get(ctx context.Context, client *gogithub.Client, path, target string, validators actionsValidators, out any) (actionsRead, error) {
	key := struct {
		client *gogithub.Client
		path   string
		actionsValidators
	}{client, path, validators}
	var call *actionsReadCall
	for {
		if err := ctx.Err(); err != nil {
			return actionsRead{}, err
		}
		value, loaded := s.reads.LoadOrStore(key, &actionsReadCall{done: make(chan struct{})})
		call = value.(*actionsReadCall)
		if !loaded {
			call.read, call.err = readActions(ctx, client, path, target, validators)
			call.canceled = ctx.Err() != nil && errors.Is(call.err, ctx.Err())
			s.reads.Delete(key)
			close(call.done)
			break
		}
		select {
		case <-ctx.Done():
			return actionsRead{}, ctx.Err()
		case <-call.done:
		}
		// Only the reader's own cancellation warrants a new shared read.
		if !call.canceled {
			break
		}
	}
	if call.err != nil || call.read.notModified {
		return call.read, call.err
	}
	if err := json.Unmarshal(call.read.body, out); err != nil {
		return actionsRead{}, fmt.Errorf("decoding %s: %w", target, err)
	}
	return call.read, nil
}

func readActions(ctx context.Context, client *gogithub.Client, path, target string, validators actionsValidators) (actionsRead, error) {
	req, err := client.NewRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return actionsRead{}, fmt.Errorf("creating %s request: %w", target, err)
	}
	if validators.ETag != "" {
		req.Header.Set("If-None-Match", validators.ETag)
	} else if validators.Modified != "" {
		req.Header.Set("If-Modified-Since", validators.Modified)
	}
	var body bytes.Buffer
	resp, err := client.Do(req, &body)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	unchanged := resp != nil && resp.StatusCode == http.StatusNotModified && (validators.ETag != "" || validators.Modified != "")
	if err != nil && !unchanged {
		return actionsRead{}, eventsAPIError("reading "+target, target, resp, err)
	}
	if !unchanged {
		validators = actionsValidators{}
	}
	if etag := resp.Header.Get("ETag"); etag != "" && len(etag) <= 128 {
		validators.ETag = etag
	} else if modified := resp.Header.Get("Last-Modified"); modified != "" && len(modified) <= 64 {
		validators.Modified = modified
	}
	if seconds := actionsPollInterval(resp.Header); seconds > 0 {
		validators.Interval = seconds
	}
	return actionsRead{actionsValidators: validators, body: body.Bytes(), nextPage: resp.NextPage, notModified: unchanged}, nil
}

func actionsPollInterval(header http.Header) int {
	seconds, err := strconv.Atoi(header.Get("X-Poll-Interval"))
	if err != nil || seconds <= 0 || seconds > 86400 {
		return 0
	}
	return seconds
}

func actionsPollResult(state any, read actionsRead, next time.Duration) events.PollResult {
	if next == 0 {
		next = events.DefaultNextPoll
	}
	return events.PollResult{State: encodeEventState(state), NextPoll: max(next, read.interval()), Paced: read.Interval == 0}
}

func actionsTooOld(req events.PollRequest, at time.Time) bool {
	return req.MaxAge > 0 && at.Before(time.Now().Add(-req.MaxAge))
}
