package github

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
)

// Transitions of one object that share a second are delivered in this order.
const (
	feedOrderCreated = iota
	// feedOrderMilestone ranks publication and push protection bypass.
	feedOrderMilestone
	feedOrderClosed
	feedOrderValidity
	feedOrderReopened
	feedOrderUpdated
)

// Ledger entries of the alert feeds: o or c for an open or closed alert, then,
// for secret scanning, a letter for its validity.
const (
	ledgerOpen   = "o"
	ledgerClosed = "c"
)

func repoFeedURI(owner, repo, resource string, query url.Values, page feedPage) string {
	page.apply(query)
	return "repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/" + resource + "?" + query.Encode()
}

func alertListQuery() url.Values {
	return url.Values{
		"per_page":  {strconv.Itoa(feedPerPage)},
		"sort":      {"updated"},
		"direction": {"desc"},
	}
}

func securityAlertActions(a SecurityAlertArgs) []string { return a.Actions }

// updatedOrCreated is when the list orders an object that may not state when it
// was updated.
func updatedOrCreated(updated, created *time.Time) time.Time {
	if updated != nil {
		return *updated
	}
	return *created
}

func timeOr(t *time.Time, fallback time.Time) time.Time {
	if t != nil {
		return *t
	}
	return fallback
}

// restCodeScanningAlert is the part of a code scanning alert the event reads.
type restCodeScanningAlert struct {
	Number          int        `json:"number"`
	State           string     `json:"state"`
	CreatedAt       *time.Time `json:"created_at"`
	UpdatedAt       *time.Time `json:"updated_at"`
	FixedAt         *time.Time `json:"fixed_at"`
	DismissedAt     *time.Time `json:"dismissed_at"`
	DismissedReason string     `json:"dismissed_reason"`
	Rule            struct {
		Severity              string `json:"severity"`
		SecuritySeverityLevel string `json:"security_severity_level"`
	} `json:"rule"`
}

func newCodeScanningAlertsPoller(client eventsClientFunc, fetcher *feedFetcher) events.Poller {
	return newScanFeed(scanFeedSpec[SecurityAlertArgs]{
		target: "code scanning alerts",
		list: func(args SecurityAlertArgs, _ string, page feedPage) string {
			return repoFeedURI(args.Owner, args.Repo, "code-scanning/alerts", alertListQuery(), page)
		},
		decode: func(args SecurityAlertArgs, body []byte) ([]feedItem, error) {
			var alerts []restCodeScanningAlert
			if err := json.Unmarshal(body, &alerts); err != nil {
				return nil, err
			}
			items := make([]feedItem, 0, len(alerts))
			for _, alert := range alerts {
				if item, ok := codeScanningAlertItem(args, alert); ok {
					items = append(items, item)
				}
			}
			return items, nil
		},
		actions: securityAlertActions,
	}, client, fetcher)
}

func codeScanningAlertItem(args SecurityAlertArgs, a restCodeScanningAlert) (feedItem, bool) {
	state := allowedValue(a.State, []string{"open", "fixed", "dismissed"})
	if a.Number < 1 || a.CreatedAt == nil || state == "" {
		return feedItem{}, false
	}
	updated := updatedOrCreated(a.UpdatedAt, a.CreatedAt)
	severity := allowedValue(a.Rule.SecuritySeverityLevel, codeScanningSeverity)
	if severity == "" {
		severity = allowedValue(a.Rule.Severity, codeScanningSeverity)
	}
	event := func(action string, at time.Time, order int, reason string) feedEvent {
		return feedEvent{action: action, at: at, order: order, occurrence: NewCodeScanningAlertChangedOccurrence(CodeScanningAlertChangedData{
			Owner: args.Owner, Repo: args.Repo, AlertNumber: a.Number, Action: action, State: state, Severity: severity,
			DismissedReason: allowedValue(reason, codeScanningDismissal),
		}, at)}
	}

	entry := ledgerOpen
	if state != "open" {
		entry = ledgerClosed
	}
	return feedItem{
		key:     strconv.Itoa(a.Number),
		updated: updated,
		entry:   entry,
		derive: func(prior string, known bool) []feedEvent {
			evs := []feedEvent{event(SecurityActionCreated, *a.CreatedAt, feedOrderCreated, "")}
			switch state {
			case "fixed":
				evs = append(evs, event(SecurityActionFixed, timeOr(a.FixedAt, updated), feedOrderClosed, ""))
			case "dismissed":
				evs = append(evs, event(SecurityActionDismissed, timeOr(a.DismissedAt, updated), feedOrderClosed, a.DismissedReason))
			case "open":
				if known && strings.HasPrefix(prior, ledgerClosed) {
					evs = append(evs, event(SecurityActionReopened, updated, feedOrderReopened, ""))
				}
			}
			return evs
		},
	}, true
}

// restSecretScanningAlert is the part of a secret scanning alert the event
// reads. It deliberately has no field for the secret: the request asks the API
// to leave it out, and the response could not put it anywhere an occurrence
// is built from.
type restSecretScanningAlert struct {
	Number                   int        `json:"number"`
	State                    string     `json:"state"`
	SecretType               string     `json:"secret_type"`
	Validity                 string     `json:"validity"`
	Resolution               string     `json:"resolution"`
	CreatedAt                *time.Time `json:"created_at"`
	UpdatedAt                *time.Time `json:"updated_at"`
	ResolvedAt               *time.Time `json:"resolved_at"`
	PushProtectionBypassed   bool       `json:"push_protection_bypassed"`
	PushProtectionBypassedAt *time.Time `json:"push_protection_bypassed_at"`
}

var validityLetters = map[string]byte{"active": 'a', "inactive": 'i', "unknown": 'u'}

func validityOfLetter(letter byte) string {
	for validity, l := range validityLetters {
		if l == letter {
			return validity
		}
	}
	return ""
}

func newSecretScanningAlertsPoller(client eventsClientFunc, fetcher *feedFetcher) events.Poller {
	return newScanFeed(scanFeedSpec[SecretScanningAlertArgs]{
		target: "secret scanning alerts",
		list: func(args SecretScanningAlertArgs, _ string, page feedPage) string {
			query := alertListQuery()
			query.Set("hide_secret", "true")
			// The API lists its default patterns, and the generic ones only when
			// they are named.
			if len(args.SecretTypes) > 0 {
				query.Set("secret_type", strings.Join(args.SecretTypes, ","))
			}
			return repoFeedURI(args.Owner, args.Repo, "secret-scanning/alerts", query, page)
		},
		decode: func(args SecretScanningAlertArgs, body []byte) ([]feedItem, error) {
			var alerts []restSecretScanningAlert
			if err := json.Unmarshal(body, &alerts); err != nil {
				return nil, err
			}
			items := make([]feedItem, 0, len(alerts))
			for _, alert := range alerts {
				if item, ok := secretScanningAlertItem(args.SecurityAlertArgs, alert); ok {
					items = append(items, item)
				}
			}
			return items, nil
		},
		actions: func(args SecretScanningAlertArgs) []string { return args.Actions },
	}, client, fetcher)
}

func secretScanningAlertItem(args SecurityAlertArgs, a restSecretScanningAlert) (feedItem, bool) {
	state := allowedValue(a.State, []string{"open", "resolved"})
	if a.Number < 1 || a.CreatedAt == nil || state == "" {
		return feedItem{}, false
	}
	updated := updatedOrCreated(a.UpdatedAt, a.CreatedAt)
	validity := allowedValue(a.Validity, secretValidities)
	event := func(action string, at time.Time, order int, mod func(*SecretScanningAlertChangedData)) feedEvent {
		data := SecretScanningAlertChangedData{
			Owner: args.Owner, Repo: args.Repo, AlertNumber: a.Number, Action: action, State: state,
			SecretType: safeIdentifier(a.SecretType), Validity: validity,
		}
		if mod != nil {
			mod(&data)
		}
		return feedEvent{action: action, at: at, order: order, occurrence: NewSecretScanningAlertChangedOccurrence(data, at)}
	}

	entry := ledgerOpen
	if state != "open" {
		entry = ledgerClosed
	}
	if letter, ok := validityLetters[validity]; ok {
		entry += string(letter)
	}
	return feedItem{
		key:     strconv.Itoa(a.Number),
		updated: updated,
		entry:   entry,
		derive: func(prior string, known bool) []feedEvent {
			evs := []feedEvent{event(SecurityActionCreated, *a.CreatedAt, feedOrderCreated, nil)}
			if a.PushProtectionBypassed && a.PushProtectionBypassedAt != nil {
				evs = append(evs, event(SecurityActionPushProtectionBypassed, *a.PushProtectionBypassedAt, feedOrderMilestone, nil))
			}
			if state == "resolved" {
				evs = append(evs, event(SecurityActionResolved, timeOr(a.ResolvedAt, updated), feedOrderClosed, func(d *SecretScanningAlertChangedData) {
					d.Resolution = allowedValue(a.Resolution, secretResolutions)
				}))
			}
			if !known {
				return evs
			}
			if state == "open" && strings.HasPrefix(prior, ledgerClosed) {
				evs = append(evs, event(SecurityActionReopened, updated, feedOrderReopened, nil))
			}
			if len(prior) > 1 && len(entry) > 1 && prior[1] != entry[1] {
				previous := validityOfLetter(prior[1])
				evs = append(evs, event(SecurityActionValidityChanged, updated, feedOrderValidity, func(d *SecretScanningAlertChangedData) {
					d.PreviousValidity = previous
				}))
			}
			return evs
		},
	}, true
}

// restDependabotAlert is the part of a Dependabot alert the event reads.
type restDependabotAlert struct {
	Number          int        `json:"number"`
	State           string     `json:"state"`
	CreatedAt       *time.Time `json:"created_at"`
	UpdatedAt       *time.Time `json:"updated_at"`
	FixedAt         *time.Time `json:"fixed_at"`
	DismissedAt     *time.Time `json:"dismissed_at"`
	AutoDismissedAt *time.Time `json:"auto_dismissed_at"`
	DismissedReason string     `json:"dismissed_reason"`
	Dependency      struct {
		Package struct {
			Ecosystem string `json:"ecosystem"`
			Name      string `json:"name"`
		} `json:"package"`
	} `json:"dependency"`
	SecurityAdvisory struct {
		GHSAID   string `json:"ghsa_id"`
		Severity string `json:"severity"`
	} `json:"security_advisory"`
	SecurityVulnerability struct {
		Severity string `json:"severity"`
	} `json:"security_vulnerability"`
}

func newDependabotAlertsPoller(client eventsClientFunc, fetcher *feedFetcher) events.Poller {
	return newScanFeed(scanFeedSpec[SecurityAlertArgs]{
		target: "Dependabot alerts",
		list: func(args SecurityAlertArgs, _ string, page feedPage) string {
			return repoFeedURI(args.Owner, args.Repo, "dependabot/alerts", alertListQuery(), page)
		},
		decode: func(args SecurityAlertArgs, body []byte) ([]feedItem, error) {
			var alerts []restDependabotAlert
			if err := json.Unmarshal(body, &alerts); err != nil {
				return nil, err
			}
			items := make([]feedItem, 0, len(alerts))
			for _, alert := range alerts {
				if item, ok := dependabotAlertItem(args, alert); ok {
					items = append(items, item)
				}
			}
			return items, nil
		},
		actions: securityAlertActions,
	}, client, fetcher)
}

func dependabotAlertItem(args SecurityAlertArgs, a restDependabotAlert) (feedItem, bool) {
	state := allowedValue(a.State, []string{"open", "fixed", "dismissed", "auto_dismissed"})
	if a.Number < 1 || a.CreatedAt == nil || state == "" {
		return feedItem{}, false
	}
	updated := updatedOrCreated(a.UpdatedAt, a.CreatedAt)
	severity := allowedValue(a.SecurityAdvisory.Severity, advisorySeverities)
	if severity == "" {
		severity = allowedValue(a.SecurityVulnerability.Severity, advisorySeverities)
	}
	ghsaID := ""
	if ghsaPattern.MatchString(a.SecurityAdvisory.GHSAID) {
		ghsaID = a.SecurityAdvisory.GHSAID
	}
	event := func(action string, at time.Time, order int, reason string) feedEvent {
		return feedEvent{action: action, at: at, order: order, occurrence: NewDependabotAlertChangedOccurrence(DependabotAlertChangedData{
			Owner: args.Owner, Repo: args.Repo, AlertNumber: a.Number, Action: action, State: state, Severity: severity,
			Ecosystem: safeIdentifier(a.Dependency.Package.Ecosystem), Package: safeIdentifier(a.Dependency.Package.Name),
			GHSAID: ghsaID, DismissedReason: allowedValue(reason, dependabotDismissal),
		}, at)}
	}

	entry := ledgerOpen
	if state != "open" {
		entry = ledgerClosed
	}
	return feedItem{
		key:     strconv.Itoa(a.Number),
		updated: updated,
		entry:   entry,
		derive: func(prior string, known bool) []feedEvent {
			evs := []feedEvent{event(SecurityActionCreated, *a.CreatedAt, feedOrderCreated, "")}
			switch state {
			case "fixed":
				evs = append(evs, event(SecurityActionFixed, timeOr(a.FixedAt, updated), feedOrderClosed, ""))
			case "dismissed":
				evs = append(evs, event(SecurityActionDismissed, timeOr(a.DismissedAt, updated), feedOrderClosed, a.DismissedReason))
			case "auto_dismissed":
				evs = append(evs, event(SecurityActionAutoDismissed, timeOr(a.AutoDismissedAt, updated), feedOrderClosed, ""))
			case "open":
				if known && strings.HasPrefix(prior, ledgerClosed) {
					evs = append(evs, event(SecurityActionReopened, updated, feedOrderReopened, ""))
				}
			}
			return evs
		},
	}, true
}
