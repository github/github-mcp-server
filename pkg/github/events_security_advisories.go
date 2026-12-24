package github

import (
	"encoding/json"
	"net/url"
	"strconv"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
)

// restRepositoryAdvisory is the part of a repository security advisory the
// event reads.
type restRepositoryAdvisory struct {
	GHSAID      string     `json:"ghsa_id"`
	State       string     `json:"state"`
	Severity    string     `json:"severity"`
	CreatedAt   *time.Time `json:"created_at"`
	UpdatedAt   *time.Time `json:"updated_at"`
	PublishedAt *time.Time `json:"published_at"`
	ClosedAt    *time.Time `json:"closed_at"`
	WithdrawnAt *time.Time `json:"withdrawn_at"`
}

func newRepositoryAdvisoriesPoller(client eventsClientFunc, fetcher *feedFetcher) events.Poller {
	return newScanFeed(scanFeedSpec[SecurityAlertArgs]{
		target: "repository security advisories",
		list: func(args SecurityAlertArgs, _ string, page feedPage) string {
			return repoFeedURI(args.Owner, args.Repo, "security-advisories", alertListQuery(), page)
		},
		decode: func(args SecurityAlertArgs, body []byte) ([]feedItem, error) {
			var advisories []restRepositoryAdvisory
			if err := json.Unmarshal(body, &advisories); err != nil {
				return nil, err
			}
			items := make([]feedItem, 0, len(advisories))
			for _, advisory := range advisories {
				if item, ok := repositoryAdvisoryItem(args, advisory); ok {
					items = append(items, item)
				}
			}
			return items, nil
		},
		actions: securityAlertActions,
	}, client, fetcher)
}

func repositoryAdvisoryItem(args SecurityAlertArgs, a restRepositoryAdvisory) (feedItem, bool) {
	state := allowedValue(a.State, []string{"triage", "draft", "published", "closed", "withdrawn"})
	if !ghsaPattern.MatchString(a.GHSAID) || a.CreatedAt == nil || state == "" {
		return feedItem{}, false
	}
	updated := updatedOrCreated(a.UpdatedAt, a.CreatedAt)
	severity := allowedValue(a.Severity, advisorySeverities)
	event := func(action string, at time.Time, order int) feedEvent {
		return feedEvent{action: action, at: at, order: order, occurrence: NewRepositoryAdvisoryChangedOccurrence(RepositoryAdvisoryChangedData{
			Owner: args.Owner, Repo: args.Repo, GHSAID: a.GHSAID, Action: action, State: state, Severity: severity,
		}, at)}
	}
	return feedItem{
		key:     a.GHSAID,
		updated: updated,
		derive: func(string, bool) []feedEvent {
			evs := []feedEvent{event(SecurityActionCreated, *a.CreatedAt, feedOrderCreated)}
			latest := *a.CreatedAt
			if a.PublishedAt != nil {
				evs = append(evs, event(SecurityActionPublished, *a.PublishedAt, feedOrderMilestone))
				latest = laterOf(latest, *a.PublishedAt)
			}
			if state == "closed" && a.ClosedAt != nil {
				evs = append(evs, event(SecurityActionClosed, *a.ClosedAt, feedOrderClosed))
				latest = laterOf(latest, *a.ClosedAt)
			}
			if a.WithdrawnAt != nil {
				evs = append(evs, event(SecurityActionWithdrawn, *a.WithdrawnAt, feedOrderClosed))
				latest = laterOf(latest, *a.WithdrawnAt)
			}
			// Anything after the last lifecycle step is an edit.
			if updated.Unix() > latest.Unix() {
				evs = append(evs, event(SecurityActionUpdated, updated, feedOrderUpdated))
			}
			return evs
		},
	}, true
}

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// restGlobalAdvisory is the part of a global security advisory the event reads.
type restGlobalAdvisory struct {
	GHSAID          string     `json:"ghsa_id"`
	CVEID           string     `json:"cve_id"`
	Type            string     `json:"type"`
	Severity        string     `json:"severity"`
	PublishedAt     *time.Time `json:"published_at"`
	UpdatedAt       *time.Time `json:"updated_at"`
	WithdrawnAt     *time.Time `json:"withdrawn_at"`
	Vulnerabilities []struct {
		Package *struct {
			Ecosystem string `json:"ecosystem"`
			Name      string `json:"name"`
		} `json:"package"`
	} `json:"vulnerabilities"`
}

func globalAdvisoryListQuery(args GlobalAdvisoryArgs) url.Values {
	query := url.Values{
		"per_page":  {strconv.Itoa(feedPerPage)},
		"sort":      {"updated"},
		"direction": {"desc"},
	}
	for name, value := range map[string]string{"ecosystem": args.Ecosystem, "affects": args.Affects, "severity": args.Severity, "type": args.Type} {
		if value != "" {
			query.Set(name, value)
		}
	}
	return query
}

func newGlobalAdvisoriesPoller(client eventsClientFunc, fetcher *feedFetcher) events.Poller {
	return newScanFeed(scanFeedSpec[GlobalAdvisoryArgs]{
		target: "global security advisories",
		list: func(args GlobalAdvisoryArgs, _ string, page feedPage) string {
			query := globalAdvisoryListQuery(args)
			page.apply(query)
			return "advisories?" + query.Encode()
		},
		// The API filters by update time, so a poll asks only for what changed
		// since the position, which keeps the response small and, while nothing
		// changes, the same URL to revalidate.
		listSince: func(args GlobalAdvisoryArgs, _ string, since time.Time, page feedPage) string {
			query := globalAdvisoryListQuery(args)
			query.Set("updated", ">="+since.Format(time.RFC3339))
			page.apply(query)
			return "advisories?" + query.Encode()
		},
		decode: func(_ GlobalAdvisoryArgs, body []byte) ([]feedItem, error) {
			var advisories []restGlobalAdvisory
			if err := json.Unmarshal(body, &advisories); err != nil {
				return nil, err
			}
			items := make([]feedItem, 0, len(advisories))
			for _, advisory := range advisories {
				if item, ok := globalAdvisoryItem(advisory); ok {
					items = append(items, item)
				}
			}
			return items, nil
		},
		actions: func(args GlobalAdvisoryArgs) []string { return args.Actions },
	}, client, fetcher)
}

func globalAdvisoryItem(a restGlobalAdvisory) (feedItem, bool) {
	var updated time.Time
	switch {
	case !ghsaPattern.MatchString(a.GHSAID):
		return feedItem{}, false
	case a.UpdatedAt != nil:
		updated = *a.UpdatedAt
	case a.PublishedAt != nil:
		updated = *a.PublishedAt
	default:
		return feedItem{}, false
	}
	data := GlobalAdvisoryChangedData{
		GHSAID:   a.GHSAID,
		Type:     allowedValue(a.Type, globalAdvisoryTypes),
		Severity: allowedValue(a.Severity, advisorySeverities),
	}
	if cvePattern.MatchString(a.CVEID) {
		data.CVEID = a.CVEID
	}
	seen := map[AdvisoryPackage]bool{}
	for _, vulnerability := range a.Vulnerabilities {
		if vulnerability.Package == nil || len(data.Packages) == maxGlobalAdvisoryPackages {
			continue
		}
		pkg := AdvisoryPackage{Ecosystem: safeIdentifier(vulnerability.Package.Ecosystem), Name: safeIdentifier(vulnerability.Package.Name)}
		if pkg.Ecosystem != "" && pkg.Name != "" && !seen[pkg] {
			seen[pkg] = true
			data.Packages = append(data.Packages, pkg)
		}
	}
	event := func(action string, at time.Time, order int) feedEvent {
		data := data
		data.Action = action
		return feedEvent{action: action, at: at, order: order, occurrence: NewGlobalAdvisoryChangedOccurrence(data, at)}
	}
	return feedItem{
		key:     a.GHSAID,
		updated: updated,
		derive: func(string, bool) []feedEvent {
			var evs []feedEvent
			var latest time.Time
			if a.PublishedAt != nil {
				evs = append(evs, event(SecurityActionPublished, *a.PublishedAt, feedOrderCreated))
				latest = *a.PublishedAt
			}
			if a.WithdrawnAt != nil {
				evs = append(evs, event(SecurityActionWithdrawn, *a.WithdrawnAt, feedOrderClosed))
				latest = laterOf(latest, *a.WithdrawnAt)
			}
			if updated.Unix() > latest.Unix() {
				evs = append(evs, event(SecurityActionUpdated, updated, feedOrderUpdated))
			}
			return evs
		},
	}, true
}

// restCodeQualityFinding is the part of a code quality finding the event
// reads.
type restCodeQualityFinding struct {
	Number    int        `json:"number"`
	State     string     `json:"state"`
	CreatedAt *time.Time `json:"created_at"`
	Rule      struct {
		Severity string `json:"severity"`
	} `json:"rule"`
}

func newCodeQualityFindingsPoller(client eventsClientFunc, fetcher *feedFetcher) events.Poller {
	return newScanFeed(scanFeedSpec[CodeQualityFindingArgs]{
		target: "code quality findings",
		// The findings API lists open findings unless asked for others, so a
		// finding that was dismissed before a poll saw it is in the other list.
		views: []string{"open", "dismissed"},
		// It orders by creation time only, which is all a new finding needs.
		list: func(args CodeQualityFindingArgs, state string, page feedPage) string {
			query := url.Values{"per_page": {strconv.Itoa(feedPerPage)}, "direction": {"desc"}, "state": {state}}
			return repoFeedURI(args.Owner, args.Repo, "code-quality/findings", query, page)
		},
		decode: func(args CodeQualityFindingArgs, body []byte) ([]feedItem, error) {
			var findings []restCodeQualityFinding
			if err := json.Unmarshal(body, &findings); err != nil {
				return nil, err
			}
			items := make([]feedItem, 0, len(findings))
			for _, finding := range findings {
				state := allowedValue(finding.State, []string{"open", "dismissed"})
				if finding.Number < 1 || finding.CreatedAt == nil || state == "" {
					continue
				}
				occurrence := NewCodeQualityFindingCreatedOccurrence(CodeQualityFindingCreatedData{
					Owner: args.Owner, Repo: args.Repo, FindingNumber: finding.Number, State: state,
					Severity: safeIdentifier(finding.Rule.Severity),
				}, *finding.CreatedAt)
				items = append(items, feedItem{
					key:     strconv.Itoa(finding.Number),
					updated: *finding.CreatedAt,
					derive: func(string, bool) []feedEvent {
						return []feedEvent{{action: SecurityActionCreated, at: *finding.CreatedAt, order: feedOrderCreated, occurrence: occurrence}}
					},
				})
			}
			return items, nil
		},
		actions: func(CodeQualityFindingArgs) []string { return nil },
	}, client, fetcher)
}
