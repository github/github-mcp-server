package github

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/google/jsonschema-go/jsonschema"
)

// Security event types offered by the events extension. As with the other
// events, their definitions, payloads and event identifiers are the
// client-facing contract: any backend, polling the REST API here or
// delivering webhooks elsewhere, must produce occurrences exactly as the
// constructors in this file do.
//
// Each alert family has one event whose payload names the transition in
// action, as issues.lifecycle.changed does for issues, so a subscription can
// follow every transition of a repository's alerts or only some of them.
const (
	EventCodeScanningAlertChanged          = "code_scanning.alert.changed"
	EventCodeScanningAlertAppearedInBranch = "code_scanning.alert.appeared_in_branch"
	EventSecretScanningAlertChanged        = "secret_scanning.alert.changed"
	EventDependabotAlertChanged            = "dependabot.alert.changed"
	EventRepositoryAdvisoryChanged         = "security_advisories.repository_advisory.changed"
	EventGlobalAdvisoryChanged             = "security_advisories.global_advisory.changed"
	EventCodeQualityFindingCreated         = "code_quality.finding.created"
)

// Actions reported by the security events.
const (
	SecurityActionCreated                = "created"
	SecurityActionFixed                  = "fixed"
	SecurityActionDismissed              = "dismissed"
	SecurityActionAutoDismissed          = "auto_dismissed"
	SecurityActionReopened               = "reopened"
	SecurityActionResolved               = "resolved"
	SecurityActionValidityChanged        = "validity_changed"
	SecurityActionPushProtectionBypassed = "push_protection_bypassed"
	SecurityActionPublished              = "published"
	SecurityActionUpdated                = "updated"
	SecurityActionClosed                 = "closed"
	SecurityActionWithdrawn              = "withdrawn"
)

var (
	codeScanningActions = []string{
		SecurityActionCreated, SecurityActionFixed, SecurityActionDismissed, SecurityActionReopened,
	}
	secretScanningActions = []string{
		SecurityActionCreated, SecurityActionResolved, SecurityActionReopened,
		SecurityActionValidityChanged, SecurityActionPushProtectionBypassed,
	}
	dependabotActions = []string{
		SecurityActionCreated, SecurityActionFixed, SecurityActionDismissed,
		SecurityActionAutoDismissed, SecurityActionReopened,
	}
	repositoryAdvisoryActions = []string{
		SecurityActionCreated, SecurityActionPublished, SecurityActionUpdated, SecurityActionClosed, SecurityActionWithdrawn,
	}
	globalAdvisoryActions = []string{
		SecurityActionPublished, SecurityActionUpdated, SecurityActionWithdrawn,
	}

	globalAdvisoryEcosystems = []string{
		"actions", "composer", "erlang", "go", "maven", "npm", "nuget", "other", "pip", "pub", "rubygems", "rust", "swift",
	}
	advisorySeverities    = []string{"critical", "high", "medium", "low"}
	globalAdvisoryTypes   = []string{"reviewed", "unreviewed", "malware"}
	secretValidities      = []string{"active", "inactive", "unknown"}
	secretResolutions     = []string{"false_positive", "wont_fix", "revoked", "pattern_edited", "pattern_deleted", "used_in_tests", "hidden_by_config"}
	codeScanningSeverity  = []string{"critical", "high", "medium", "low", "error", "warning", "note"}
	codeScanningDismissal = []string{"false positive", "won't fix", "used in tests", "mitigated"}
	dependabotDismissal   = []string{"fix_started", "inaccurate", "no_bandwidth", "not_used", "tolerable_risk"}
)

// maxGlobalAdvisoryPackages bounds the packages listed in a global advisory
// occurrence.
const maxGlobalAdvisoryPackages = 10

// SecurityAlertArgs are the subscription arguments of the alert events of one
// repository: which repository to watch and, optionally, which actions to
// report.
type SecurityAlertArgs struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
	// Actions limits the occurrences to these actions. Empty reports all.
	Actions []string `json:"actions,omitempty"`
}

// SecretScanningAlertArgs are the subscription arguments of
// secret_scanning.alert.changed: those of the other alert events, and the
// generic secret types to follow as well.
type SecretScanningAlertArgs struct {
	SecurityAlertArgs
	// SecretTypes are generic secret types, such as password, which the API
	// lists only when they are named. Its default patterns are always listed.
	SecretTypes []string `json:"secret_types,omitempty"`
}

// CodeScanningAlertAppearedInBranchArgs are the subscription arguments of
// code_scanning.alert.appeared_in_branch.
type CodeScanningAlertAppearedInBranchArgs struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
	Ref   string `json:"ref"`
}

// GlobalAdvisoryArgs are the subscription arguments of
// security_advisories.global_advisory.changed. The feed of global advisories is
// not tied to a repository, so it is narrowed to the packages a caller cares
// about instead.
type GlobalAdvisoryArgs struct {
	Ecosystem string `json:"ecosystem,omitempty"`
	// Affects is a package, or a comma-separated list of packages, optionally
	// with versions, as the REST API's affects filter takes it.
	Affects  string   `json:"affects,omitempty"`
	Severity string   `json:"severity,omitempty"`
	Type     string   `json:"type,omitempty"`
	Actions  []string `json:"actions,omitempty"`
}

// CodeQualityFindingArgs are the subscription arguments of
// code_quality.finding.created.
type CodeQualityFindingArgs struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
}

// Payloads. Like the payloads of the other events they carry identifiers and
// enumerated outcomes only: never rule messages, file paths, advisory text,
// actors, and above all never the value of a secret. Free text from a
// repository or an advisory is untrusted input to a consumer, and everything
// else is a read away using the alert number or advisory ID. The few
// identifier-like strings that are included (package names, secret types) are
// checked against a conservative pattern and left out when they do not match.

// CodeScanningAlertChangedData is the payload of code_scanning.alert.changed.
// Severity is the alert's security severity level, or the rule's severity when
// it has none. DismissedReason is set for dismissed.
type CodeScanningAlertChangedData struct {
	Owner           string `json:"owner"`
	Repo            string `json:"repo"`
	AlertNumber     int    `json:"alert_number"`
	Action          string `json:"action"`
	State           string `json:"state"`
	Severity        string `json:"severity,omitempty"`
	DismissedReason string `json:"dismissed_reason,omitempty"`
}

// CodeScanningAlertAppearedInBranchData is the payload of
// code_scanning.alert.appeared_in_branch: the alert now has an open instance on
// Ref, at CommitSHA when known.
type CodeScanningAlertAppearedInBranchData struct {
	Owner       string `json:"owner"`
	Repo        string `json:"repo"`
	AlertNumber int    `json:"alert_number"`
	Ref         string `json:"ref"`
	CommitSHA   string `json:"commit_sha,omitempty"`
}

// SecretScanningAlertChangedData is the payload of
// secret_scanning.alert.changed. It never carries the secret, or where it was
// found. Validity is the current validity; PreviousValidity is set for
// validity_changed. Resolution is set for resolved.
type SecretScanningAlertChangedData struct {
	Owner            string `json:"owner"`
	Repo             string `json:"repo"`
	AlertNumber      int    `json:"alert_number"`
	Action           string `json:"action"`
	State            string `json:"state"`
	SecretType       string `json:"secret_type,omitempty"`
	Validity         string `json:"validity,omitempty"`
	PreviousValidity string `json:"previous_validity,omitempty"`
	Resolution       string `json:"resolution,omitempty"`
}

// DependabotAlertChangedData is the payload of dependabot.alert.changed.
type DependabotAlertChangedData struct {
	Owner           string `json:"owner"`
	Repo            string `json:"repo"`
	AlertNumber     int    `json:"alert_number"`
	Action          string `json:"action"`
	State           string `json:"state"`
	Severity        string `json:"severity,omitempty"`
	Ecosystem       string `json:"ecosystem,omitempty"`
	Package         string `json:"package,omitempty"`
	GHSAID          string `json:"ghsa_id,omitempty"`
	DismissedReason string `json:"dismissed_reason,omitempty"`
}

// RepositoryAdvisoryChangedData is the payload of
// security_advisories.repository_advisory.changed.
type RepositoryAdvisoryChangedData struct {
	Owner    string `json:"owner"`
	Repo     string `json:"repo"`
	GHSAID   string `json:"ghsa_id"`
	Action   string `json:"action"`
	State    string `json:"state"`
	Severity string `json:"severity,omitempty"`
}

// AdvisoryPackage names a package a global advisory affects.
type AdvisoryPackage struct {
	Ecosystem string `json:"ecosystem"`
	Name      string `json:"name"`
}

// GlobalAdvisoryChangedData is the payload of
// security_advisories.global_advisory.changed. Packages lists at most the first
// maxGlobalAdvisoryPackages packages the advisory affects.
type GlobalAdvisoryChangedData struct {
	GHSAID   string            `json:"ghsa_id"`
	CVEID    string            `json:"cve_id,omitempty"`
	Action   string            `json:"action"`
	Type     string            `json:"type,omitempty"`
	Severity string            `json:"severity,omitempty"`
	Packages []AdvisoryPackage `json:"packages,omitempty"`
}

// CodeQualityFindingCreatedData is the payload of code_quality.finding.created.
type CodeQualityFindingCreatedData struct {
	Owner         string `json:"owner"`
	Repo          string `json:"repo"`
	FindingNumber int    `json:"finding_number"`
	State         string `json:"state"`
	Severity      string `json:"severity,omitempty"`
}

// Event identifiers. Each names the object and transition and, for
// transitions an object can go through more than once, when it happened, so a
// close, reopen and close of the same alert are three distinct occurrences
// while the same one read twice is deduplicated. Repository names are lower
// case, as GitHub treats them.

func securityEventID(kind, owner, repo, subject, action string, at time.Time) string {
	return fmt.Sprintf("%s:%s/%s:%s:%s:%d", kind, strings.ToLower(owner), strings.ToLower(repo), subject, action, at.Unix())
}

// CodeScanningAlertChangedEventID identifies one transition of a code scanning
// alert, which happened at at.
func CodeScanningAlertChangedEventID(owner, repo string, alertNumber int, action string, at time.Time) string {
	return securityEventID("code-scanning-alert", owner, repo, fmt.Sprint(alertNumber), action, at)
}

// CodeScanningAlertAppearedInBranchEventID identifies an alert appearing on a
// ref. GitHub dates no such appearance, so it is identified by the
// subscription that saw it: epoch is when the subscription began, and
// generation counts how often alerts had left the ref by then. An appearance
// keeps its identifier when it is read again from the same cursor, whatever
// the alert shows by then; an alert that leaves the ref and returns appears
// under a new one, and so does the same alert to a subscription that began at
// another time.
func CodeScanningAlertAppearedInBranchEventID(owner, repo string, alertNumber int, ref string, epoch int64, generation int) string {
	sum := sha256.Sum256([]byte(ref))
	return fmt.Sprintf("code-scanning-branch:%s/%s:%d:%s:%d:%d", strings.ToLower(owner), strings.ToLower(repo), alertNumber, hex.EncodeToString(sum[:4]), epoch, generation)
}

// SecretScanningAlertChangedEventID identifies one transition of a secret
// scanning alert.
func SecretScanningAlertChangedEventID(owner, repo string, alertNumber int, action string, at time.Time) string {
	return securityEventID("secret-scanning-alert", owner, repo, fmt.Sprint(alertNumber), action, at)
}

// DependabotAlertChangedEventID identifies one transition of a Dependabot
// alert.
func DependabotAlertChangedEventID(owner, repo string, alertNumber int, action string, at time.Time) string {
	return securityEventID("dependabot-alert", owner, repo, fmt.Sprint(alertNumber), action, at)
}

// RepositoryAdvisoryChangedEventID identifies one transition of a repository
// security advisory.
func RepositoryAdvisoryChangedEventID(owner, repo, ghsaID, action string, at time.Time) string {
	return securityEventID("repository-advisory", owner, repo, ghsaID, action, at)
}

// GlobalAdvisoryChangedEventID identifies one transition of a global security
// advisory.
func GlobalAdvisoryChangedEventID(ghsaID, action string, at time.Time) string {
	return fmt.Sprintf("global-advisory:%s:%s:%d", ghsaID, action, at.Unix())
}

// CodeQualityFindingCreatedEventID identifies the creation of a code quality
// finding.
func CodeQualityFindingCreatedEventID(owner, repo string, findingNumber int) string {
	return fmt.Sprintf("code-quality-finding:%s/%s:%d", strings.ToLower(owner), strings.ToLower(repo), findingNumber)
}

// Occurrence constructors. at is when the transition happened.

// NewCodeScanningAlertChangedOccurrence builds the occurrence for a code
// scanning alert transition.
func NewCodeScanningAlertChangedOccurrence(data CodeScanningAlertChangedData, at time.Time) events.Occurrence {
	return events.Occurrence{
		EventID:   CodeScanningAlertChangedEventID(data.Owner, data.Repo, data.AlertNumber, data.Action, at),
		Name:      EventCodeScanningAlertChanged,
		Timestamp: at.UTC(),
		Data:      data,
	}
}

// NewCodeScanningAlertAppearedInBranchOccurrence builds the occurrence for an
// alert appearing on a ref. at is when it was observed, as GitHub dates no
// such appearance, and epoch and generation are as for the event identifier.
func NewCodeScanningAlertAppearedInBranchOccurrence(data CodeScanningAlertAppearedInBranchData, at time.Time, epoch int64, generation int) events.Occurrence {
	return events.Occurrence{
		EventID:   CodeScanningAlertAppearedInBranchEventID(data.Owner, data.Repo, data.AlertNumber, data.Ref, epoch, generation),
		Name:      EventCodeScanningAlertAppearedInBranch,
		Timestamp: at.UTC(),
		Data:      data,
	}
}

// NewSecretScanningAlertChangedOccurrence builds the occurrence for a secret
// scanning alert transition.
func NewSecretScanningAlertChangedOccurrence(data SecretScanningAlertChangedData, at time.Time) events.Occurrence {
	return events.Occurrence{
		EventID:   SecretScanningAlertChangedEventID(data.Owner, data.Repo, data.AlertNumber, data.Action, at),
		Name:      EventSecretScanningAlertChanged,
		Timestamp: at.UTC(),
		Data:      data,
	}
}

// NewDependabotAlertChangedOccurrence builds the occurrence for a Dependabot
// alert transition.
func NewDependabotAlertChangedOccurrence(data DependabotAlertChangedData, at time.Time) events.Occurrence {
	return events.Occurrence{
		EventID:   DependabotAlertChangedEventID(data.Owner, data.Repo, data.AlertNumber, data.Action, at),
		Name:      EventDependabotAlertChanged,
		Timestamp: at.UTC(),
		Data:      data,
	}
}

// NewRepositoryAdvisoryChangedOccurrence builds the occurrence for a
// repository security advisory transition.
func NewRepositoryAdvisoryChangedOccurrence(data RepositoryAdvisoryChangedData, at time.Time) events.Occurrence {
	return events.Occurrence{
		EventID:   RepositoryAdvisoryChangedEventID(data.Owner, data.Repo, data.GHSAID, data.Action, at),
		Name:      EventRepositoryAdvisoryChanged,
		Timestamp: at.UTC(),
		Data:      data,
	}
}

// NewGlobalAdvisoryChangedOccurrence builds the occurrence for a global
// security advisory transition.
func NewGlobalAdvisoryChangedOccurrence(data GlobalAdvisoryChangedData, at time.Time) events.Occurrence {
	return events.Occurrence{
		EventID:   GlobalAdvisoryChangedEventID(data.GHSAID, data.Action, at),
		Name:      EventGlobalAdvisoryChanged,
		Timestamp: at.UTC(),
		Data:      data,
	}
}

// NewCodeQualityFindingCreatedOccurrence builds the occurrence for a new code
// quality finding.
func NewCodeQualityFindingCreatedOccurrence(data CodeQualityFindingCreatedData, at time.Time) events.Occurrence {
	return events.Occurrence{
		EventID:   CodeQualityFindingCreatedEventID(data.Owner, data.Repo, data.FindingNumber),
		Name:      EventCodeQualityFindingCreated,
		Timestamp: at.UTC(),
		Data:      data,
	}
}

func actionsSchema(actions []string) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:        "array",
		Description: "Report only these actions. Omit to report all of them.",
		Items:       &jsonschema.Schema{Type: "string", Enum: stringsToAny(actions)},
		UniqueItems: true,
	}
}

func enumSchema(description string, values []string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Description: description, Enum: stringsToAny(values)}
}

// normalizeActions checks that every requested action is one the event
// reports, and puts the list in a canonical order so equivalent subscriptions
// share a key.
func normalizeActions(actions, allowed []string) ([]string, error) {
	if len(actions) == 0 {
		return nil, nil
	}
	out := slices.Clone(actions)
	slices.Sort(out)
	out = slices.Compact(out)
	for _, action := range out {
		if !slices.Contains(allowed, action) {
			return nil, fmt.Errorf("unknown action %q", action)
		}
	}
	return out, nil
}

func securityAlertDefinition(name, title, description string, actions []string, payload map[string]*jsonschema.Schema, required ...string) events.Definition {
	payload["owner"] = stringSchema("Repository owner")
	payload["repo"] = stringSchema("Repository name")
	payload["action"] = enumSchema("What happened to the alert", actions)
	return events.Definition{
		Name:        name,
		Title:       title,
		Description: description,
		InputSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"owner":   withMCPHeader(stringSchema("Repository owner"), "owner"),
				"repo":    withMCPHeader(stringSchema("Repository name"), "repo"),
				"actions": actionsSchema(actions),
			},
			"owner", "repo",
		),
		PayloadSchema: objectSchema(payload, append([]string{"owner", "repo", "action"}, required...)...),
	}
}

func normalizeSecurityAlertArgs(a SecurityAlertArgs, actions []string) (SecurityAlertArgs, error) {
	if err := validateEventRepository(a.Owner, a.Repo); err != nil {
		return a, err
	}
	var err error
	a.Actions, err = normalizeActions(a.Actions, actions)
	return a, err
}

func securityAlertContract(name, title, description string, actions []string, payload map[string]*jsonschema.Schema, required ...string) *events.Contract {
	return events.MustContract(securityAlertDefinition(name, title, description, actions, payload, required...), func(a SecurityAlertArgs) (SecurityAlertArgs, error) {
		return normalizeSecurityAlertArgs(a, actions)
	})
}

const maxSecretTypes = 20

var secretTypePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{0,99}$`)

func secretScanningAlertContract(name, title, description string, actions []string, payload map[string]*jsonschema.Schema, required ...string) *events.Contract {
	def := securityAlertDefinition(name, title, description, actions, payload, required...)
	def.InputSchema.Properties["secret_types"] = &jsonschema.Schema{
		Type: "array",
		Description: "Generic secret types to follow as well, such as password. GitHub lists its default secret patterns " +
			"for every subscription, and its generic patterns only when they are named.",
		Items:       &jsonschema.Schema{Type: "string", Pattern: secretTypePattern.String()},
		UniqueItems: true,
	}
	return events.MustContract(def, func(a SecretScanningAlertArgs) (SecretScanningAlertArgs, error) {
		var err error
		if a.SecurityAlertArgs, err = normalizeSecurityAlertArgs(a.SecurityAlertArgs, actions); err != nil {
			return a, err
		}
		if len(a.SecretTypes) > maxSecretTypes {
			return a, fmt.Errorf("secret_types takes at most %d types", maxSecretTypes)
		}
		for _, secretType := range a.SecretTypes {
			if !secretTypePattern.MatchString(secretType) {
				return a, fmt.Errorf("invalid secret type %q", secretType)
			}
		}
		a.SecretTypes = slices.Compact(slices.Sorted(slices.Values(a.SecretTypes)))
		return a, nil
	})
}

var (
	// CodeScanningAlertChangedContract is the contract of
	// code_scanning.alert.changed.
	CodeScanningAlertChangedContract = securityAlertContract(
		EventCodeScanningAlertChanged,
		"Code scanning alert changed",
		"A code scanning alert on the default branch was created, fixed, dismissed or reopened. Alert contents are not included; read the alert with its number. reopened is reported for alerts among the most recently updated ones the subscription tracks, and an alert that is dismissed or fixed and reopened between two polls is not reported as either; such a poll is truncated.",
		codeScanningActions,
		map[string]*jsonschema.Schema{
			"alert_number":     integerSchema("Number of the alert"),
			"state":            enumSchema("State of the alert when the poll read it; the later state, when the alert changed again since this transition", []string{"open", "fixed", "dismissed"}),
			"severity":         enumSchema("Security severity level of the alert, or the rule's severity when it has none", codeScanningSeverity),
			"dismissed_reason": enumSchema("Why the alert was dismissed, for dismissed", codeScanningDismissal),
		},
		"alert_number", "state",
	)

	// CodeScanningAlertAppearedInBranchContract is the contract of
	// code_scanning.alert.appeared_in_branch.
	CodeScanningAlertAppearedInBranchContract = events.MustContract(events.Definition{
		Name:  EventCodeScanningAlertAppearedInBranch,
		Title: "Code scanning alert appeared in a branch",
		Description: "An open code scanning alert appeared on a branch or pull request ref, whether it was just created or already existed elsewhere. " +
			"Open alerts on the ref are tracked up to a limit; a ref with more fails with ResourceExhausted. Alerts that stop being open on the ref and later return are reported again. " +
			"An appearance is observed when it is polled, so its timestamp is the time of the poll that saw it; an alert that appears and leaves between two polls is not seen. Its event ID is stable for a cursor, and differs between subscriptions begun at different times.",
		InputSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"owner": withMCPHeader(stringSchema("Repository owner"), "owner"),
				"repo":  withMCPHeader(stringSchema("Repository name"), "repo"),
				"ref":   stringSchema("Git reference to watch: refs/heads/<branch>, a branch name, or refs/pull/<number>/merge"),
			},
			"owner", "repo", "ref",
		),
		PayloadSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"owner":        stringSchema("Repository owner"),
				"repo":         stringSchema("Repository name"),
				"alert_number": integerSchema("Number of the alert"),
				"ref":          stringSchema("Reference the alert appeared on"),
				"commit_sha":   stringSchema("Commit the alert was found at, when known"),
			},
			"owner", "repo", "alert_number", "ref",
		),
	}, func(a CodeScanningAlertAppearedInBranchArgs) (CodeScanningAlertAppearedInBranchArgs, error) {
		if err := validateEventRepository(a.Owner, a.Repo); err != nil {
			return a, err
		}
		if a.Ref == "" || len(a.Ref) > maxRefLength || strings.ContainsAny(a.Ref, "\x00\r\n") {
			return a, fmt.Errorf("ref must be a git reference of at most %d characters", maxRefLength)
		}
		return a, nil
	})

	// SecretScanningAlertChangedContract is the contract of
	// secret_scanning.alert.changed.
	SecretScanningAlertChangedContract = secretScanningAlertContract(
		EventSecretScanningAlertChanged,
		"Secret scanning alert changed",
		"A secret scanning alert was created, resolved, reopened, had its validity change, or had push protection bypassed. The secret itself and where it was found are never included. reopened and validity_changed are reported for alerts among the most recently updated ones the subscription tracks.",
		secretScanningActions,
		map[string]*jsonschema.Schema{
			"alert_number":      integerSchema("Number of the alert"),
			"state":             enumSchema("State of the alert when the poll read it; the later state, when the alert changed again since this transition", []string{"open", "resolved"}),
			"secret_type":       stringSchema("Type of secret the alert is for, such as github_personal_access_token"),
			"validity":          enumSchema("Whether the secret is known to be active", secretValidities),
			"previous_validity": enumSchema("Validity before the change, for validity_changed", secretValidities),
			"resolution":        enumSchema("How the alert was resolved, for resolved", secretResolutions),
		},
		"alert_number", "state",
	)

	// DependabotAlertChangedContract is the contract of
	// dependabot.alert.changed.
	DependabotAlertChangedContract = securityAlertContract(
		EventDependabotAlertChanged,
		"Dependabot alert changed",
		"A Dependabot alert was created, fixed, dismissed, auto-dismissed or reopened. reopened is reported for alerts among the most recently updated ones the subscription tracks.",
		dependabotActions,
		map[string]*jsonschema.Schema{
			"alert_number":     integerSchema("Number of the alert"),
			"state":            enumSchema("State of the alert when the poll read it; the later state, when the alert changed again since this transition", []string{"open", "fixed", "dismissed", "auto_dismissed"}),
			"severity":         enumSchema("Severity of the advisory behind the alert", advisorySeverities),
			"ecosystem":        stringSchema("Ecosystem of the affected package"),
			"package":          stringSchema("Name of the affected package"),
			"ghsa_id":          stringSchema("GitHub security advisory ID the alert is for"),
			"dismissed_reason": enumSchema("Why the alert was dismissed, for dismissed", dependabotDismissal),
		},
		"alert_number", "state",
	)

	// RepositoryAdvisoryChangedContract is the contract of
	// security_advisories.repository_advisory.changed.
	RepositoryAdvisoryChangedContract = securityAlertContract(
		EventRepositoryAdvisoryChanged,
		"Repository security advisory changed",
		"A repository security advisory was created, published, closed, withdrawn or otherwise updated. Only advisories the caller can read are reported; the advisory text is never included.",
		repositoryAdvisoryActions,
		map[string]*jsonschema.Schema{
			"ghsa_id":  stringSchema("GitHub security advisory ID"),
			"state":    enumSchema("State of the advisory when the poll read it; the later state, when the advisory changed again since this transition", []string{"triage", "draft", "published", "closed", "withdrawn"}),
			"severity": enumSchema("Severity of the advisory", advisorySeverities),
		},
		"ghsa_id", "state",
	)

	// GlobalAdvisoryChangedContract is the contract of
	// security_advisories.global_advisory.changed.
	GlobalAdvisoryChangedContract = events.MustContract(events.Definition{
		Name:  EventGlobalAdvisoryChanged,
		Title: "Global security advisory changed",
		Description: "An advisory in the GitHub Advisory Database was published, updated or withdrawn. The feed is not tied to a repository, so a subscription names the ecosystem or the packages to follow. " +
			"Advisories that apply to a repository's own dependencies are reported by dependabot.alert.changed.",
		InputSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"ecosystem": enumSchema("Only advisories for packages in this ecosystem", globalAdvisoryEcosystems),
				"affects":   stringSchema("Only advisories affecting this package, or this comma-separated list of packages, each optionally with a version as name@version"),
				"severity":  enumSchema("Only advisories of this severity", advisorySeverities),
				"type":      enumSchema("Kind of advisory to follow; reviewed when omitted", globalAdvisoryTypes),
				"actions":   actionsSchema(globalAdvisoryActions),
			},
		),
		PayloadSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"ghsa_id":  stringSchema("GitHub security advisory ID"),
				"cve_id":   stringSchema("CVE ID of the advisory, when it has one"),
				"action":   enumSchema("What happened to the advisory", globalAdvisoryActions),
				"type":     enumSchema("Kind of advisory", globalAdvisoryTypes),
				"severity": enumSchema("Severity of the advisory", advisorySeverities),
				"packages": {
					Type:        "array",
					Description: fmt.Sprintf("Up to %d affected packages", maxGlobalAdvisoryPackages),
					Items: objectSchema(map[string]*jsonschema.Schema{
						"ecosystem": stringSchema("Ecosystem of the package"),
						"name":      stringSchema("Name of the package"),
					}, "ecosystem", "name"),
				},
			},
			"ghsa_id", "action",
		),
	}, func(a GlobalAdvisoryArgs) (GlobalAdvisoryArgs, error) {
		if a.Ecosystem == "" && a.Affects == "" {
			return a, fmt.Errorf("ecosystem or affects is required, to keep the feed to what the caller follows")
		}
		if len(a.Affects) > maxAffectsLength || strings.ContainsAny(a.Affects, "\x00\r\n") {
			return a, fmt.Errorf("affects must be at most %d characters", maxAffectsLength)
		}
		var err error
		a.Actions, err = normalizeActions(a.Actions, globalAdvisoryActions)
		return a, err
	})

	// CodeQualityFindingCreatedContract is the contract of
	// code_quality.finding.created.
	CodeQualityFindingCreatedContract = events.MustContract(events.Definition{
		Name:  EventCodeQualityFindingCreated,
		Title: "Code quality finding created",
		Description: "A new code quality finding was reported on the default branch, whether it is still open or was dismissed before it was read. Only creation is reported: the findings API does not date dismissals, " +
			"and does not return findings once they are fixed.",
		InputSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"owner": withMCPHeader(stringSchema("Repository owner"), "owner"),
				"repo":  withMCPHeader(stringSchema("Repository name"), "repo"),
			},
			"owner", "repo",
		),
		PayloadSchema: objectSchema(
			map[string]*jsonschema.Schema{
				"owner":          stringSchema("Repository owner"),
				"repo":           stringSchema("Repository name"),
				"finding_number": integerSchema("Number of the finding"),
				"state":          enumSchema("State of the finding when the poll read it", []string{"open", "dismissed"}),
				"severity":       stringSchema("Severity of the finding's rule"),
			},
			"owner", "repo", "finding_number", "state",
		),
	}, func(a CodeQualityFindingArgs) (CodeQualityFindingArgs, error) {
		return a, validateEventRepository(a.Owner, a.Repo)
	})
)

const (
	maxRefLength     = 256
	maxAffectsLength = 1000
)

var identifierPattern = regexp.MustCompile(`^[A-Za-z0-9@][A-Za-z0-9._:@/+~-]{0,213}$`)

// safeIdentifier returns s when it looks like a package name or a secret type
// and "" otherwise, so that arbitrary text from a repository or an advisory
// never reaches an occurrence through the fields meant for identifiers.
func safeIdentifier(s string) string {
	if identifierPattern.MatchString(s) {
		return s
	}
	return ""
}

// allowedValue returns s when it is one of allowed and "" otherwise, so that an
// unexpected value from the API cannot fail the validation of an occurrence
// against its payload schema.
func allowedValue(s string, allowed []string) string {
	if slices.Contains(allowed, s) {
		return s
	}
	return ""
}

var (
	ghsaPattern      = regexp.MustCompile(`^GHSA(-[23456789cfghjmpqrvwx]{4}){3}$`)
	cvePattern       = regexp.MustCompile(`^CVE-\d{4}-\d{4,19}$`)
	commitSHAPattern = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)
