package github

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
)

const (
	// maxTrackedIssueFields bounds the issue field values remembered in a
	// cursor, which has to stay small.
	maxTrackedIssueFields = 32
	subIssuesPerPage      = 100
)

// issueSnapshot is what a subscription to one issue remembers of the issue, for
// the changes that the API reports no event for: they are found by comparing
// the issue with this. Everything in it is a short digest or an identifier.
type issueSnapshot struct {
	// ID identifies the issue, so that a transfer, which leaves the number
	// pointing at another issue, is noticed.
	ID int64 `json:"d"`
	// Moved is set once the issue was reported as transferred out.
	Moved bool   `json:"m,omitempty"`
	ETag  string `json:"e,omitempty"`
	Body  string `json:"b,omitempty"`
	// Status is nil while the issue has no status.
	Status    *issueStatusSnapshot `json:"t,omitempty"`
	SubIssues int                  `json:"c,omitempty"`
	// SubOrder and SubSet are digests of the sub-issues in priority order and
	// as a set, so a pure reordering is told from an addition or removal.
	SubOrder string `json:"o,omitempty"`
	SubSet   string `json:"u,omitempty"`
	SubETag  string `json:"se,omitempty"`
	// Fields maps an issue field ID to a digest of its value. FieldsRead says
	// the values have been read once, as an issue with no values has an empty
	// map, which a cursor leaves out.
	Fields     map[string]string `json:"f,omitempty"`
	FieldsRead bool              `json:"fr,omitempty"`
	FieldsETag string            `json:"fe,omitempty"`
	// Rev moves on whenever a change found by comparison, which has no time of
	// its own, is reported. It is part of the identity of such a change, so that
	// the same position polled again names it as before, and the same change
	// made again later is another one.
	Rev int `json:"v,omitempty"`
	// FieldsOff is set when the issue field values cannot be read here.
	FieldsOff bool `json:"fo,omitempty"`
}

type issueStatusSnapshot struct {
	ID   int64  `json:"i"`
	Name string `json:"n"`
}

func newIssueSnapshot(issue *issueWire, etag string) *issueSnapshot {
	snap := &issueSnapshot{ID: issue.ID, ETag: etag, Body: eventsDigest(issue.Body), SubIssues: issue.subIssueCount()}
	if issue.Status != nil {
		snap.Status = &issueStatusSnapshot{ID: issue.Status.ID, Name: issue.Status.Name}
	}
	return snap
}

// issueStateFeed reports the changes of an issue found by comparing it with
// the snapshot: edits of its body, which have no event, and its native status.
// issue is nil when the issue is unchanged since the snapshot's entity tag.
func (r *issueRun) issueStateFeed(st *issueLifecycleState, issue *issueWire, etag string) issueFeed {
	snap := st.Issue
	if snap == nil {
		// The first time an issue is seen there is nothing to compare with.
		st.Issue = newIssueSnapshot(issue, etag)
		return issueFeed{}
	}
	if issue == nil {
		return issueFeed{}
	}

	at := r.orNow(issue.UpdatedAt)
	rev := snap.Rev
	feed := issueFeed{}
	// Each change moves the snapshot as it is delivered, and the entity tag
	// stands for the whole issue, so it is let go until every change has been:
	// otherwise a poll that delivered some could find the issue as the tag
	// remembers it, and be told nothing changed after a change back.
	add := func(eventID string, data IssueLifecycleChangedData, advance func(*issueSnapshot)) {
		data.Owner, data.Repo, data.IssueNumber, data.IssueID = r.owner, r.repo, r.args.IssueNumber, issue.ID
		occurrence := NewIssueLifecycleChangedOccurrenceWithID(eventID, data, at)
		feed.items = append(feed.items, issueFeedItem{at: at, occ: &occurrence, advance: func(s *issueLifecycleState) {
			advance(s.Issue)
			s.Issue.ETag = ""
			s.Issue.Rev = rev + 1
		}})
	}

	if body := eventsDigest(issue.Body); snap.Body != "" && snap.Body != body {
		add("issue-edited:"+strconv.FormatInt(issue.ID, 10)+":"+strconv.Itoa(rev),
			IssueLifecycleChangedData{Action: IssueActionEdited, Changes: []string{"body"}},
			func(s *issueSnapshot) { s.Body = body })
	}

	status := newIssueSnapshot(issue, "").Status
	if (status == nil) != (snap.Status == nil) || (status != nil && status.ID != snap.Status.ID) {
		data := IssueLifecycleChangedData{Action: IssueActionStatusChanged}
		statusID := "none"
		if status != nil {
			data.Status, data.StatusID, data.Category = status.Name, status.ID, issue.Status.Category
			statusID = strconv.FormatInt(status.ID, 10)
		}
		if snap.Status != nil {
			data.PreviousStatus, data.PreviousStatusID = snap.Status.Name, snap.Status.ID
		}
		add("issue-status:"+strconv.FormatInt(issue.ID, 10)+":"+statusID+":"+strconv.Itoa(rev), data,
			func(s *issueSnapshot) { s.Status = status })
	}

	body, count := eventsDigest(issue.Body), issue.subIssueCount()
	feed.done = func(s *issueLifecycleState) {
		s.Issue.ETag, s.Issue.Body, s.Issue.Status, s.Issue.SubIssues = etag, body, status, count
	}
	return feed
}

// issueIDWire is an object of which only the identifier is read.
type issueIDWire struct {
	ID int64 `json:"id"`
}

// subIssuesFeed reports a change of the order of an issue's sub-issues, which
// has no event, by comparing the order with the last one seen. Adding and
// removing sub-issues is reported by their events, so when the set changed
// the order is only recorded. An issue has at most a hundred sub-issues, so
// one page holds them all.
func (r *issueRun) subIssuesFeed(st *issueLifecycleState, issue *issueWire) (issueFeed, error) {
	snap := st.Issue
	count := snap.SubIssues
	if issue != nil {
		count = issue.subIssueCount()
	}
	if count < 2 {
		snap.SubOrder, snap.SubSet, snap.SubETag = "", "", ""
		return issueFeed{}, nil
	}

	pg, resp, err := listIssueRESTPage[issueIDWire](r.ctx, r.client,
		issueRESTPath(r.args.Owner, r.args.Repo, "issues", strconv.Itoa(r.args.IssueNumber), "sub_issues"),
		url.Values{"per_page": {strconv.Itoa(subIssuesPerPage)}}, snap.SubETag)
	if err != nil {
		return issueFeed{}, issueAPIError("listing sub-issues", "issue", resp, err)
	}
	r.see(pg.ServerTime, pg.PollEvery)
	if pg.NotModified {
		return issueFeed{}, nil
	}

	ids := make([]string, len(pg.Items))
	for i, sub := range pg.Items {
		ids[i] = strconv.FormatInt(sub.ID, 10)
	}
	order := eventsDigest(ids...)
	slices.Sort(ids)
	set, previous := eventsDigest(ids...), *snap
	feed := issueFeed{done: func(s *issueLifecycleState) { s.Issue.SubOrder, s.Issue.SubSet, s.Issue.SubETag = order, set, pg.ETag }}
	if previous.SubSet == set && previous.SubOrder != order {
		at := r.now()
		data := IssueLifecycleChangedData{
			Owner: r.owner, Repo: r.repo, IssueNumber: r.args.IssueNumber, IssueID: r.issueID, Action: IssueActionSubIssuesReprioritize,
		}
		eventID := "sub-issues-reprioritized:" + strconv.FormatInt(r.issueID, 10) + ":" + order + ":" + strconv.Itoa(previous.Rev)
		occurrence := NewIssueLifecycleChangedOccurrenceWithID(eventID, data, at)
		feed.items = []issueFeedItem{{at: at, occ: &occurrence, advance: func(s *issueLifecycleState) {
			s.Issue.SubOrder, s.Issue.SubSet = order, set
			s.Issue.Rev = previous.Rev + 1
		}}}
	}
	return feed, nil
}

type issueFieldValueWire struct {
	FieldID            int64         `json:"issue_field_id"`
	DataType           string        `json:"data_type"`
	Value              any           `json:"value"`
	SingleSelectOption *issueIDWire  `json:"single_select_option"`
	MultiSelectOptions []issueIDWire `json:"multi_select_options"`
}

func (v *issueFieldValueWire) digest() string {
	parts := []string{v.DataType, fmt.Sprint(v.Value)}
	if v.SingleSelectOption != nil {
		parts = append(parts, strconv.FormatInt(v.SingleSelectOption.ID, 10))
	}
	for _, option := range v.MultiSelectOptions {
		parts = append(parts, strconv.FormatInt(option.ID, 10))
	}
	return eventsDigest(parts...)[:8]
}

// issueFieldsFeed reports changes of an issue's field values, which have no
// event, by comparing the values with the ones last seen. A field that is set
// or changed is an update, one that is cleared is a delete.
func (r *issueRun) issueFieldsFeed(st *issueLifecycleState) (issueFeed, error) {
	snap := st.Issue
	if snap.FieldsOff {
		return issueFeed{}, nil
	}
	pg, resp, err := listIssueRESTPage[issueFieldValueWire](r.ctx, r.client,
		issueRESTPath(r.args.Owner, r.args.Repo, "issues", strconv.Itoa(r.args.IssueNumber), "issue-field-values"),
		url.Values{"per_page": {strconv.Itoa(100)}}, snap.FieldsETag)
	if err != nil {
		if resp != nil && resp.Response != nil && slices.Contains([]int{http.StatusNotFound, http.StatusForbidden, http.StatusGone}, resp.StatusCode) &&
			!isIssueRateLimit(err) {
			snap.FieldsOff, snap.Fields, snap.FieldsRead, snap.FieldsETag = true, nil, false, ""
			return issueFeed{}, nil
		}
		return issueFeed{}, issueAPIError("listing issue field values", "issue", resp, err)
	}
	r.see(pg.ServerTime, pg.PollEvery)
	if pg.NotModified {
		return issueFeed{}, nil
	}

	current := map[string]string{}
	for i := range pg.Items {
		if len(current) < maxTrackedIssueFields {
			current[strconv.FormatInt(pg.Items[i].FieldID, 10)] = pg.Items[i].digest()
		}
	}
	previous, rev := snap.Fields, snap.Rev
	// Values beyond what a cursor can hold cannot be compared, so a read of
	// them may have missed a change.
	feed := issueFeed{truncated: len(pg.Items) > maxTrackedIssueFields || pg.NextPage != 0, done: func(s *issueLifecycleState) {
		s.Issue.Fields, s.Issue.FieldsRead, s.Issue.FieldsETag = current, true, pg.ETag
	}}
	if !snap.FieldsRead {
		feed.truncated = false
		return feed, nil
	}

	at := r.now()
	changes := map[string]string{}
	for field, value := range current {
		if previous[field] != value {
			changes[field] = "update"
		}
	}
	for field := range previous {
		if _, ok := current[field]; !ok {
			changes[field] = "delete"
		}
	}
	fields := make([]string, 0, len(changes))
	for field := range changes {
		fields = append(fields, field)
	}
	slices.Sort(fields)
	for _, field := range fields {
		fieldID, _ := strconv.ParseInt(field, 10, 64)
		data := IssueLifecycleChangedData{
			Owner: r.owner, Repo: r.repo, IssueNumber: r.args.IssueNumber, IssueID: r.issueID,
			Action: IssueActionFieldValueChanged, FieldID: fieldID, Operation: changes[field],
		}
		eventID := "issue-field:" + strconv.FormatInt(r.issueID, 10) + ":" + field + ":" + current[field] + ":" + strconv.Itoa(rev)
		occurrence := NewIssueLifecycleChangedOccurrenceWithID(eventID, data, at)
		feed.items = append(feed.items, issueFeedItem{at: at, occ: &occurrence, advance: func(s *issueLifecycleState) {
			// Record only this field, so one that was not delivered is still
			// found different next time, and let go of the entity tag, which
			// stands for all of them.
			s.Issue.Fields = maps.Clone(s.Issue.Fields)
			if s.Issue.Fields == nil {
				s.Issue.Fields = map[string]string{}
			}
			if changes[field] == "delete" {
				delete(s.Issue.Fields, field)
			} else {
				s.Issue.Fields[field] = current[field]
			}
			s.Issue.FieldsETag = ""
			s.Issue.Rev = rev + 1
		}})
	}
	return feed, nil
}
