package github

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
)

const (
	// maxBranchAlerts bounds the open alerts tracked on one ref, which is what
	// keeps the cursor small.
	maxBranchAlerts = 150
	// maxBranchPages is enough pages to read maxBranchAlerts and notice that
	// there are more.
	maxBranchPages = 2
)

// branchState is what a subscription knows of a ref: the open alerts it had at
// the last poll and has reported, by number, those it saw appear and has yet to
// report because the poll was full, and how many polls saw an alert leave the
// ref. Epoch is when the subscription began. Together with the count it makes
// the identifier of an alert's appearance depend on the subscription alone,
// and differ from that of an earlier appearance of the same alert.
type branchState struct {
	Alerts     []int `json:"a"`
	Pending    []int `json:"p,omitempty"`
	Generation int   `json:"g,omitempty"`
	Epoch      int64 `json:"e,omitempty"`
}

func (s branchState) valid() bool {
	return len(s.Alerts)+len(s.Pending) <= maxBranchAlerts && slices.IsSorted(s.Alerts) && slices.IsSorted(s.Pending) &&
		s.Generation >= 0 && s.Epoch >= 0
}

// restBranchAlert is the part of an alert listed for a ref the event reads.
type restBranchAlert struct {
	Number         int `json:"number"`
	MostRecentInst struct {
		CommitSHA string `json:"commit_sha"`
	} `json:"most_recent_instance"`
}

// codeScanningBranchPoller serves code_scanning.alert.appeared_in_branch.
//
// GitHub does not date the moment an alert appears on a ref: an alert's own
// timestamps are those of the alert, and its instances carry none. What the
// API does show is which alerts are open on a ref, so an appearance is an alert
// that is on the ref now and was not at the last poll. That needs the set of
// open alerts on the ref in the cursor, which bounds what can be followed.
type codeScanningBranchPoller struct {
	client  eventsClientFunc
	fetcher *feedFetcher
}

func newCodeScanningBranchPoller(client eventsClientFunc, fetcher *feedFetcher) events.Poller {
	p := &codeScanningBranchPoller{client: client, fetcher: fetcher}
	return events.TypedPoller[CodeScanningAlertAppearedInBranchArgs](p.poll)
}

func (p *codeScanningBranchPoller) poll(ctx context.Context, args CodeScanningAlertAppearedInBranchArgs, req events.PollRequest) (events.PollResult, error) {
	client, err := p.client.resolve(ctx)
	if err != nil {
		return events.PollResult{}, err
	}

	var state branchState
	if req.State != nil {
		if err := json.Unmarshal(req.State, &state); err != nil || !state.valid() {
			return events.PollResult{}, events.InvalidParams("cursor does not match this subscription")
		}
	}

	decode := func(body []byte) ([]feedItem, error) {
		var alerts []restBranchAlert
		if err := json.Unmarshal(body, &alerts); err != nil {
			return nil, err
		}
		items := make([]feedItem, 0, len(alerts))
		for _, alert := range alerts {
			if alert.Number > 0 {
				sha := alert.MostRecentInst.CommitSHA
				if !commitSHAPattern.MatchString(sha) {
					sha = ""
				}
				items = append(items, feedItem{key: strconv.Itoa(alert.Number), entry: sha})
			}
		}
		return items, nil
	}

	var (
		current  = map[int]string{}
		page     feedPage
		date     = p.fetcher.now()
		interval time.Duration
	)
	for n := 1; ; n++ {
		query := url.Values{"per_page": {strconv.Itoa(feedPerPage)}, "state": {"open"}, "ref": {args.Ref}}
		read, err := p.fetcher.read(ctx, client, repoFeedURI(args.Owner, args.Repo, "code-scanning/alerts", query, page), "code scanning alerts", decode)
		if err != nil {
			return events.PollResult{}, err
		}
		date, interval = read.date, max(interval, read.pollInterval)
		for _, item := range read.items {
			number, _ := strconv.Atoi(item.key)
			current[number] = item.entry
		}
		if read.next == (feedPage{}) {
			break
		}
		if n == maxBranchPages {
			return events.PollResult{}, tooManyBranchAlerts()
		}
		page = read.next
	}
	if len(current) > maxBranchAlerts {
		return events.PollResult{}, tooManyBranchAlerts()
	}

	numbers := make([]int, 0, len(current))
	for number := range current {
		numbers = append(numbers, number)
	}
	slices.Sort(numbers)

	result := events.PollResult{NextPoll: interval}
	if req.State == nil {
		result.State = encodeEventState(branchState{Alerts: numbers, Epoch: date.Unix()})
		return result, nil
	}

	// An appearance that was seen and could not be reported, because the poll
	// was full, is kept in the cursor, so a later poll reports it while the alert
	// is still on the ref and tells that it was lost when it is not.
	for _, number := range state.Pending {
		if _, there := current[number]; !there {
			result.Truncated = true
		}
	}
	known := make([]int, 0, len(numbers))
	var pending []int
	for _, number := range numbers {
		if _, seen := slices.BinarySearch(state.Alerts, number); seen {
			known = append(known, number)
			continue
		}
		if len(result.Events) == req.MaxEvents {
			result.HasMore = true
			pending = append(pending, number)
			continue
		}
		known = append(known, number)
		result.Events = append(result.Events, NewCodeScanningAlertAppearedInBranchOccurrence(CodeScanningAlertAppearedInBranchData{
			Owner: args.Owner, Repo: args.Repo, AlertNumber: number, Ref: args.Ref, CommitSHA: current[number],
		}, date, state.Epoch, state.Generation))
	}
	// An alert that left may return, and its return is a new occurrence, which
	// needs an identifier of its own.
	next := branchState{Alerts: known, Pending: pending, Generation: state.Generation, Epoch: state.Epoch}
	for _, number := range state.Alerts {
		if _, there := current[number]; !there {
			next.Generation++
			break
		}
	}
	result.State = encodeEventState(next)
	return result, nil
}

func tooManyBranchAlerts() error {
	return events.ResourceExhausted("the ref has more open alerts than can be followed", "openAlertsOnRef", maxBranchAlerts)
}
