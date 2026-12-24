package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/events"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
)

// Event types for the governance toolset: rulesets, the evaluations of their
// rules, and custom properties.
const (
	EventGovernanceRulesetChanged              = "governance.ruleset.changed"
	EventGovernanceRuleSuiteEvaluated          = "governance.rule_suite.evaluated"
	EventGovernanceCustomPropertyChanged       = "governance.custom_property.changed"
	EventGovernanceRepositoryPropertiesChanged = "governance.repository_properties.changed"
)

// Levels at which rulesets and custom property definitions are configured.
const (
	GovernanceLevelRepository   = "repository"
	GovernanceLevelOrganization = "organization"
	GovernanceLevelEnterprise   = "enterprise"
)

// Actions reported by governance.ruleset.changed.
const (
	RulesetCreated = "created"
	RulesetUpdated = "updated"
	RulesetDeleted = "deleted"
)

var rulesetActions = []string{RulesetCreated, RulesetUpdated, RulesetDeleted}

// Actions reported by governance.custom_property.changed.
const (
	CustomPropertyCreated = "created"
	CustomPropertyUpdated = "updated"
	CustomPropertyDeleted = "deleted"
)

var customPropertyActions = []string{CustomPropertyCreated, CustomPropertyUpdated, CustomPropertyDeleted}

// Actions reported by governance.repository_properties.changed.
const (
	RepositoryPropertySet     = "set"
	RepositoryPropertyUpdated = "updated"
	RepositoryPropertyUnset   = "unset"
)

var repositoryPropertyActions = []string{RepositoryPropertySet, RepositoryPropertyUpdated, RepositoryPropertyUnset}

// Results of a rule suite, the evaluation of the rules of a push.
var ruleSuiteResults = []string{"pass", "fail", "bypass"}

// RulesetChangedArgs are the subscription arguments of
// governance.ruleset.changed: where the rulesets are configured. A repository
// is watched for the rulesets defined on it, not those inherited from its
// organization, which are watched at the organization level.
type RulesetChangedArgs struct {
	Level      string `json:"level"`
	Owner      string `json:"owner,omitempty"`
	Repo       string `json:"repo,omitempty"`
	Org        string `json:"org,omitempty"`
	Enterprise string `json:"enterprise,omitempty"`
}

// RulesetChangedData is the payload of governance.ruleset.changed. Scope is
// owner/repo, the organization or the enterprise. Enforcement is the
// ruleset's mode after the change, unless it was deleted. The ruleset's name
// and rules are omitted: they are a read away with repository_ruleset_read.
type RulesetChangedData struct {
	Level       string `json:"level"`
	Scope       string `json:"scope"`
	RulesetID   int64  `json:"ruleset_id"`
	Action      string `json:"action"`
	Enforcement string `json:"enforcement,omitempty"`
}

// RuleSuiteEvaluatedArgs are the subscription arguments of
// governance.rule_suite.evaluated: where the pushes happen, and optionally
// only those with one result.
type RuleSuiteEvaluatedArgs struct {
	Level  string `json:"level"`
	Owner  string `json:"owner,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Org    string `json:"org,omitempty"`
	Result string `json:"result,omitempty"`
}

// RuleSuiteEvaluatedData is the payload of governance.rule_suite.evaluated.
// Branch names and actors' names are omitted, as they are free text; the rule
// suite is a read away with repository_ruleset_read.
type RuleSuiteEvaluatedData struct {
	Level            string `json:"level"`
	Scope            string `json:"scope"`
	RuleSuiteID      int64  `json:"rule_suite_id"`
	Result           string `json:"result"`
	EvaluationResult string `json:"evaluation_result,omitempty"`
	BeforeSHA        string `json:"before_sha,omitempty"`
	AfterSHA         string `json:"after_sha,omitempty"`
	RepositoryID     int64  `json:"repository_id,omitempty"`
	Repository       string `json:"repository,omitempty"`
	ActorID          int64  `json:"actor_id,omitempty"`
}

// RuleSuiteEvaluatedEventID identifies a rule suite, which is evaluated once.
func RuleSuiteEvaluatedEventID(ruleSuiteID int64) string {
	return "rule-suite:" + strconv.FormatInt(ruleSuiteID, 10)
}

// CustomPropertyChangedArgs are the subscription arguments of
// governance.custom_property.changed: where the properties are defined.
type CustomPropertyChangedArgs struct {
	Level      string `json:"level"`
	Org        string `json:"org,omitempty"`
	Enterprise string `json:"enterprise,omitempty"`
}

// CustomPropertyChangedData is the payload of
// governance.custom_property.changed.
type CustomPropertyChangedData struct {
	Level        string `json:"level"`
	Scope        string `json:"scope"`
	PropertyName string `json:"property_name"`
	Action       string `json:"action"`
}

// RepositoryPropertiesChangedArgs are the subscription arguments of
// governance.repository_properties.changed.
type RepositoryPropertiesChangedArgs struct {
	Owner string `json:"owner"`
	Repo  string `json:"repo"`
}

// RepositoryPropertiesChangedData is the payload of
// governance.repository_properties.changed. Values are omitted: they are free
// text.
type RepositoryPropertiesChangedData struct {
	Owner        string `json:"owner"`
	Repo         string `json:"repo"`
	PropertyName string `json:"property_name"`
	Action       string `json:"action"`
}

// validateGovernanceScope checks that exactly the fields a level needs are set.
func validateGovernanceScope(level string, allowed []string, owner, repo, org, enterprise string) error {
	if !slices.Contains(allowed, level) {
		return fmt.Errorf("level must be one of %s", strings.Join(allowed, ", "))
	}
	fields := map[string]string{"owner": owner, "repo": repo, "org": org, "enterprise": enterprise}
	var needed []string
	switch level {
	case GovernanceLevelRepository:
		needed = []string{"owner", "repo"}
	case GovernanceLevelOrganization:
		needed = []string{"org"}
	case GovernanceLevelEnterprise:
		needed = []string{"enterprise"}
	}
	for name, value := range fields {
		if slices.Contains(needed, name) {
			if err := validateAccountName(name, value, true); err != nil {
				return err
			}
		} else if value != "" {
			return fmt.Errorf("%s is not used at the %s level", name, level)
		}
	}
	return nil
}

func governanceScope(level, owner, repo, org, enterprise string) string {
	switch level {
	case GovernanceLevelRepository:
		return owner + "/" + repo
	case GovernanceLevelOrganization:
		return org
	}
	return enterprise
}

func governanceScopeSchemas(levels []string) map[string]*jsonschema.Schema {
	return map[string]*jsonschema.Schema{
		"level":      acctEnumSchema("Where it is configured; repository needs owner and repo, organization needs org, enterprise needs enterprise", levels),
		"owner":      withMCPHeader(stringSchema("Repository owner, for the repository level"), "owner"),
		"repo":       withMCPHeader(stringSchema("Repository name, for the repository level"), "repo"),
		"org":        stringSchema("Organization login, for the organization level"),
		"enterprise": stringSchema("Enterprise slug, for the enterprise level"),
	}
}

var (
	rulesetLevels   = []string{GovernanceLevelRepository, GovernanceLevelOrganization, GovernanceLevelEnterprise}
	ruleSuiteLevels = []string{GovernanceLevelRepository, GovernanceLevelOrganization}
	propertyLevels  = []string{GovernanceLevelOrganization, GovernanceLevelEnterprise}
)

var (
	// RulesetChangedContract is the contract of governance.ruleset.changed.
	RulesetChangedContract = events.MustContract(events.Definition{
		Name:        EventGovernanceRulesetChanged,
		Title:       "Ruleset changed",
		Description: "A ruleset was created, edited (rules, conditions, bypass actors or enforcement) or deleted at the repository, organization or enterprise level. A repository is watched for the rulesets defined on it, not those inherited from its organization. Up to 1000 rulesets are watched.",
		InputSchema: objectSchema(governanceScopeSchemas(rulesetLevels), "level"),
		PayloadSchema: objectSchema(map[string]*jsonschema.Schema{
			"level":       acctEnumSchema("Where the ruleset is configured", rulesetLevels),
			"scope":       stringSchema("owner/repo, the organization login or the enterprise slug"),
			"ruleset_id":  integerSchema("ID of the ruleset"),
			"action":      acctEnumSchema("What happened to the ruleset", rulesetActions),
			"enforcement": stringSchema("The ruleset's enforcement after the change (active, evaluate or disabled), unless it was deleted"),
		}, "level", "scope", "ruleset_id", "action"),
	}, func(a RulesetChangedArgs) (RulesetChangedArgs, error) {
		return a, validateGovernanceScope(a.Level, rulesetLevels, a.Owner, a.Repo, a.Org, a.Enterprise)
	})

	// RuleSuiteEvaluatedContract is the contract of
	// governance.rule_suite.evaluated.
	RuleSuiteEvaluatedContract = events.MustContract(events.Definition{
		Name:        EventGovernanceRuleSuiteEvaluated,
		Title:       "Rule suite evaluated",
		Description: "The rules of a repository's or organization's rulesets were evaluated against a push, which passed, failed or bypassed them. Reading rule suites needs administrator access. Suites older than the API's history for the gap since the last poll (a month) cannot be recovered.",
		InputSchema: objectSchema(map[string]*jsonschema.Schema{
			"level":  acctEnumSchema("Where the pushes happen; repository needs owner and repo, organization needs org", ruleSuiteLevels),
			"owner":  withMCPHeader(stringSchema("Repository owner, for the repository level"), "owner"),
			"repo":   withMCPHeader(stringSchema("Repository name, for the repository level"), "repo"),
			"org":    stringSchema("Organization login, for the organization level"),
			"result": acctEnumSchema("Only report suites with this result", ruleSuiteResults),
		}, "level"),
		PayloadSchema: objectSchema(map[string]*jsonschema.Schema{
			"level":             acctEnumSchema("Where the rule suite was evaluated", ruleSuiteLevels),
			"scope":             stringSchema("owner/repo or the organization login"),
			"rule_suite_id":     integerSchema("ID of the rule suite"),
			"result":            stringSchema("pass, fail or bypass"),
			"evaluation_result": stringSchema("Result of rulesets in evaluate mode, when there were any"),
			"before_sha":        stringSchema("Commit the ref pointed at before the push"),
			"after_sha":         stringSchema("Commit the ref pointed at after the push"),
			"repository_id":     integerSchema("ID of the repository, when the API names it"),
			"repository":        stringSchema("Name of the repository, at the organization level"),
			"actor_id":          integerSchema("ID of the user who pushed"),
		}, "level", "scope", "rule_suite_id", "result"),
	}, func(a RuleSuiteEvaluatedArgs) (RuleSuiteEvaluatedArgs, error) {
		if err := validateGovernanceScope(a.Level, ruleSuiteLevels, a.Owner, a.Repo, a.Org, ""); err != nil {
			return a, err
		}
		if a.Result != "" && !slices.Contains(ruleSuiteResults, a.Result) {
			return a, fmt.Errorf("result must be one of %s", strings.Join(ruleSuiteResults, ", "))
		}
		return a, nil
	})

	// CustomPropertyChangedContract is the contract of
	// governance.custom_property.changed.
	CustomPropertyChangedContract = events.MustContract(events.Definition{
		Name:        EventGovernanceCustomPropertyChanged,
		Title:       "Custom property definition changed",
		Description: "A custom property definition of an organization or enterprise was created, edited (type, default, allowed values, required or description) or deleted. Up to 1000 definitions are watched.",
		InputSchema: objectSchema(governanceScopeSchemasFor(propertyLevels), "level"),
		PayloadSchema: objectSchema(map[string]*jsonschema.Schema{
			"level":         acctEnumSchema("Where the property is defined", propertyLevels),
			"scope":         stringSchema("The organization login or the enterprise slug"),
			"property_name": stringSchema("Name of the property"),
			"action":        acctEnumSchema("What happened to the definition", customPropertyActions),
		}, "level", "scope", "property_name", "action"),
	}, func(a CustomPropertyChangedArgs) (CustomPropertyChangedArgs, error) {
		return a, validateGovernanceScope(a.Level, propertyLevels, "", "", a.Org, a.Enterprise)
	})

	// RepositoryPropertiesChangedContract is the contract of
	// governance.repository_properties.changed.
	RepositoryPropertiesChangedContract = events.MustContract(events.Definition{
		Name:        EventGovernanceRepositoryPropertiesChanged,
		Title:       "Repository custom property values changed",
		Description: "A custom property value of a repository was set, changed or unset.",
		InputSchema: objectSchema(map[string]*jsonschema.Schema{
			"owner": withMCPHeader(stringSchema("Repository owner"), "owner"),
			"repo":  withMCPHeader(stringSchema("Repository name"), "repo"),
		}, "owner", "repo"),
		PayloadSchema: objectSchema(map[string]*jsonschema.Schema{
			"owner":         stringSchema("Repository owner"),
			"repo":          stringSchema("Repository name"),
			"property_name": stringSchema("Name of the property"),
			"action":        acctEnumSchema("What happened to the value", repositoryPropertyActions),
		}, "owner", "repo", "property_name", "action"),
	}, func(a RepositoryPropertiesChangedArgs) (RepositoryPropertiesChangedArgs, error) {
		return a, validateEventRepository(a.Owner, a.Repo)
	})
)

// governanceScopeSchemasFor is governanceScopeSchemas without the repository
// fields, for definitions that exist only on organizations and enterprises.
func governanceScopeSchemasFor(levels []string) map[string]*jsonschema.Schema {
	schemas := governanceScopeSchemas(levels)
	delete(schemas, "owner")
	delete(schemas, "repo")
	return schemas
}

// rulesetsBasePath is where the rulesets of a level are listed, and, with an
// ID, read.
func rulesetsBasePath(args RulesetChangedArgs) string {
	switch args.Level {
	case GovernanceLevelRepository:
		return fmt.Sprintf("repos/%s/%s/rulesets", accountsSegments(args.Owner, args.Repo)...)
	case GovernanceLevelOrganization:
		return fmt.Sprintf("orgs/%s/rulesets", accountsSegments(args.Org)...)
	}
	return fmt.Sprintf("enterprises/%s/rulesets", accountsSegments(args.Enterprise)...)
}

func rulesetsPath(args RulesetChangedArgs) string {
	if args.Level == GovernanceLevelRepository {
		return accountsPath(rulesetsBasePath(args), "includes_parents", "false")
	}
	return rulesetsBasePath(args)
}

// rulesetSummary is the part of a listed ruleset the pollers read.
type rulesetSummary struct {
	ID          int64     `json:"id"`
	Enforcement string    `json:"enforcement"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// maxRulesetDetailReads bounds the reads of one poll that fetch the rules,
// conditions and bypass actors of a ruleset, which the list leaves out. GitHub
// allows 75 rulesets per repository and 75 per organization, so a set bigger
// than this fails the poll rather than going partly unwatched.
const (
	maxRulesetDetailReads    = 100
	rulesetDetailConcurrency = 8
)

// rulesetDetail is a ruleset read by ID: its summary, and a canonical form of
// everything else but what varies with who asks.
type rulesetDetail struct {
	rulesetSummary
	config string
}

func (d *rulesetDetail) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, &d.rulesetSummary); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()
	var fields map[string]any
	if err := decoder.Decode(&fields); err != nil {
		return err
	}
	delete(fields, "current_user_can_bypass")
	delete(fields, "_links")
	d.config = canonicalJSON(fields)
	return nil
}

// readRulesetDetails replaces each entry's version with one covering the whole
// ruleset: the list's updated_at has a resolution of a second, so two edits
// within one leave the list unchanged, and a ruleset's rules are not listed at
// all. A ruleset that is listed but not found when read is left out of entries
// and named in unreadable, so that it is neither reported created nor taken to
// be deleted until the list says so. pace is the longest interval the reads
// asked pollers to keep. The first failure stops the reads still to be made.
func readRulesetDetails(ctx context.Context, client *gogithub.Client, args RulesetChangedArgs, entries map[string]setEntry) (pace time.Duration, unreadable map[string]bool, err error) {
	if len(entries) > maxRulesetDetailReads {
		return 0, nil, events.ResourceExhausted(
			fmt.Sprintf("the rulesets has more than %d entries, which is too many to track by polling", maxRulesetDetailReads),
			"tracked_set_size", maxRulesetDetailReads)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type read struct {
		detail rulesetDetail
		found  bool
	}
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		reads = make(map[string]read, len(entries))
		slots = make(chan struct{}, rulesetDetailConcurrency)
	)
	for key, entry := range entries {
		slots <- struct{}{}
		if ctx.Err() != nil {
			<-slots
			break
		}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			var detail rulesetDetail
			path := fmt.Sprintf("%s/%d", rulesetsBasePath(args), entry.Info.(rulesetSummary).ID)
			page, found, readErr := accountsFetch(ctx, client, path, &detail, "reading a ruleset", "ruleset", true)
			mu.Lock()
			defer mu.Unlock()
			if readErr != nil {
				if err == nil {
					err = readErr
					cancel()
				}
				return
			}
			pace = max(pace, page.PollInterval)
			reads[key] = read{detail, found}
		}()
	}
	wg.Wait()
	if err == nil {
		// Only the caller's own cancellation stops the reads without a failure.
		err = ctx.Err()
	}
	if err != nil {
		return 0, nil, err
	}
	unreadable = map[string]bool{}
	for key := range entries {
		if r := reads[key]; r.found {
			entries[key] = setEntry{Digest: digestOf(r.detail.config), Info: r.detail.rulesetSummary}
		} else {
			delete(entries, key)
			unreadable[key] = true
		}
	}
	return pace, unreadable, nil
}

func newRulesetSource() setSource[RulesetChangedArgs] {
	return setSource[RulesetChangedArgs]{
		fetch: func(ctx context.Context, client *gogithub.Client, args RulesetChangedArgs) (setFetched, error) {
			entries, first, _, err := accountsReadSet(ctx, client, rulesetsPath(args), "the rulesets", "listing rulesets", "rulesets", false,
				func(r rulesetSummary) (string, setEntry, bool) {
					return strconv.FormatInt(r.ID, 10), setEntry{Digest: digestOf(formatUnix(r.UpdatedAt), r.Enforcement), Info: r}, r.ID > 0
				})
			if err != nil {
				return setFetched{}, err
			}
			pace, unreadable, err := readRulesetDetails(ctx, client, args, entries)
			if err != nil {
				return setFetched{}, err
			}
			return setFetched{
				Entries:    entries,
				Unobserved: func(key string) bool { return unreadable[key] },
				PollHint:   max(first.PollInterval, pace),
			}, nil
		},
		occur: func(args RulesetChangedArgs, c setChange, b setBatch) (events.Occurrence, bool) {
			id, _ := parseSetKey(c.Key)
			data := RulesetChangedData{Level: args.Level, Scope: governanceScope(args.Level, args.Owner, args.Repo, args.Org, args.Enterprise), RulesetID: id}
			at := b.At
			eventID := "ruleset:" + c.Key + ":"
			ruleset, _ := c.New.Info.(rulesetSummary)
			switch c.Kind {
			case setAdded:
				data.Action, data.Enforcement = RulesetCreated, ruleset.Enforcement
				at = ruleset.CreatedAt
				eventID += "created:" + formatUnix(at)
			case setChanged:
				data.Action, data.Enforcement = RulesetUpdated, ruleset.Enforcement
				at = ruleset.UpdatedAt
				// updated_at has a resolution of a second, so two edits within
				// one need the batch to tell their occurrences apart.
				eventID += "updated:" + formatUnix(at) + ":" + strconv.FormatInt(b.Number, 10)
			default:
				data.Action = RulesetDeleted
				eventID += "deleted"
			}
			return events.Occurrence{EventID: eventID, Name: EventGovernanceRulesetChanged, Timestamp: at.UTC(), Data: data}, true
		},
	}
}

const (
	// ruleSuitePagesPerPoll bounds the pages one poll reads of the rule suites
	// since its cursor.
	ruleSuitePagesPerPoll = 5
	// ruleSuiteHistory is how far back the API lists rule suites.
	ruleSuiteHistory = 30 * 24 * time.Hour
	// ruleSuiteSettling is how long after its push a rule suite is assumed to
	// be listed. A poll that has read everything moves its position up to this
	// far behind GitHub's clock, so a feed that stays quiet keeps its position
	// within what the API lists.
	ruleSuiteSettling = 10 * time.Minute
)

// ruleSuite is a listed rule suite.
type ruleSuite struct {
	ID               int64     `json:"id"`
	ActorID          int64     `json:"actor_id"`
	BeforeSHA        string    `json:"before_sha"`
	AfterSHA         string    `json:"after_sha"`
	RepositoryID     int64     `json:"repository_id"`
	RepositoryName   string    `json:"repository_name"`
	PushedAt         time.Time `json:"pushed_at"`
	Result           string    `json:"result"`
	EvaluationResult string    `json:"evaluation_result"`
}

// ruleSuiteTimePeriod picks the smallest window the API offers that reaches
// back to a cursor position.
func ruleSuiteTimePeriod(age time.Duration) (period string, covered bool) {
	switch {
	case age < 50*time.Minute:
		return "hour", true
	case age < 23*time.Hour:
		return "day", true
	case age < 6*24*time.Hour:
		return "week", true
	}
	return "month", age < ruleSuiteHistory-24*time.Hour
}

// restRuleSuitePoller serves governance.rule_suite.evaluated. Rule suites are
// listed newest first with the time they were pushed, so, as for
// notifications, the position is a timestamp and the suites consumed within
// its second.
type restRuleSuitePoller struct {
	client eventsClientFunc
}

func newRESTRuleSuitePoller(client eventsClientFunc) events.Poller {
	p := &restRuleSuitePoller{client: client}
	return events.TypedPoller[RuleSuiteEvaluatedArgs](p.poll)
}

func ruleSuitesPath(args RuleSuiteEvaluatedArgs) string {
	if args.Level == GovernanceLevelOrganization {
		return fmt.Sprintf("orgs/%s/rulesets/rule-suites", accountsSegments(args.Org)...)
	}
	return fmt.Sprintf("repos/%s/%s/rulesets/rule-suites", accountsSegments(args.Owner, args.Repo)...)
}

func (p *restRuleSuitePoller) poll(ctx context.Context, args RuleSuiteEvaluatedArgs, req events.PollRequest) (events.PollResult, error) {
	client, err := p.client.resolve(ctx)
	if err != nil {
		return events.PollResult{}, err
	}
	query := []string{}
	if args.Result != "" {
		query = append(query, "rule_suite_result", args.Result)
	}
	path := ruleSuitesPath(args)

	if req.State == nil {
		var probe []ruleSuite
		page, _, err := accountsFetch(ctx, client, accountsPath(path, append(slices.Clone(query), "time_period", "hour", "per_page", "1")...), &probe, "listing rule suites", "rule suites", false)
		if err != nil {
			return events.PollResult{}, err
		}
		started := page.Date
		if started.IsZero() {
			started = time.Now()
		}
		return events.PollResult{State: encodeEventState(accountFeedState{T: started.Unix()}), NextPoll: page.PollInterval}, nil
	}

	var state accountFeedState
	if err := json.Unmarshal(req.State, &state); err != nil || !state.valid() || state.S != 0 {
		return events.PollResult{}, events.InvalidParams("cursor does not match these rule suites")
	}

	period, covered := ruleSuiteTimePeriod(time.Since(time.Unix(state.T, 0)))
	suites, first, _, more, err := accountsListAll[ruleSuite](ctx, client, accountsPath(path, append(slices.Clone(query), "time_period", period)...), ruleSuitePagesPerPoll, "listing rule suites", "rule suites", false)
	if err != nil {
		return events.PollResult{}, err
	}
	// Suites are listed newest first, so pages left unread only hold anything
	// not yet consumed if what was read does not reach back past the position.
	gap := more
	if more {
		oldest := suites[0].PushedAt
		for _, suite := range suites {
			if suite.PushedAt.Before(oldest) {
				oldest = suite.PushedAt
			}
		}
		gap = oldest.Unix() >= state.T
	}
	fresh := suites[:0]
	for _, suite := range suites {
		if state.fresh(strconv.FormatInt(suite.ID, 10), suite.PushedAt) {
			fresh = append(fresh, suite)
		}
	}
	slices.SortFunc(fresh, func(a, b ruleSuite) int {
		return compareAccountFeedItems(a.PushedAt, strconv.FormatInt(a.ID, 10), b.PushedAt, strconv.FormatInt(b.ID, 10))
	})

	var floor time.Time
	if req.MaxAge > 0 {
		floor = time.Now().Add(-req.MaxAge)
	}
	scope := governanceScope(args.Level, args.Owner, args.Repo, args.Org, "")
	result := events.PollResult{Truncated: gap || !covered, NextPoll: first.PollInterval}
	for _, suite := range fresh {
		switch {
		case !floor.IsZero() && suite.PushedAt.Before(floor):
			result.Truncated = true
		case len(result.Events) == req.MaxEvents:
			result.HasMore = true
		default:
			result.Events = append(result.Events, events.Occurrence{
				EventID:   RuleSuiteEvaluatedEventID(suite.ID),
				Name:      EventGovernanceRuleSuiteEvaluated,
				Timestamp: suite.PushedAt.UTC(),
				Data: RuleSuiteEvaluatedData{
					Level: args.Level, Scope: scope, RuleSuiteID: suite.ID, Result: suite.Result,
					EvaluationResult: suite.EvaluationResult, BeforeSHA: suite.BeforeSHA, AfterSHA: suite.AfterSHA,
					RepositoryID: suite.RepositoryID, Repository: suite.RepositoryName, ActorID: suite.ActorID,
				},
			})
		}
		if result.HasMore {
			break
		}
		state.consume(strconv.FormatInt(suite.ID, 10), suite.PushedAt)
	}
	if !result.HasMore && !gap {
		// Everything listed has been consumed, so the position may move on to
		// the present. Without that, a feed that stays quiet would age until
		// the API no longer lists back to its position, and every poll would
		// say so.
		at := first.Date
		if at.IsZero() {
			at = time.Now()
		}
		if settled := at.Add(-ruleSuiteSettling).Unix(); settled > state.T {
			state = accountFeedState{T: settled}
		}
	}
	result.State = encodeEventState(state)
	return result, nil
}

func customPropertiesPath(args CustomPropertyChangedArgs) string {
	if args.Level == GovernanceLevelEnterprise {
		return fmt.Sprintf("enterprises/%s/properties/schema", accountsSegments(args.Enterprise)...)
	}
	return fmt.Sprintf("orgs/%s/properties/schema", accountsSegments(args.Org)...)
}

// canonicalJSON renders a decoded value the same way every time, so that it
// can be fingerprinted.
func canonicalJSON(v any) string {
	// Maps encode with sorted keys, and decoded values always encode.
	b, _ := json.Marshal(v)
	return string(b)
}

func newCustomPropertySource() setSource[CustomPropertyChangedArgs] {
	return setSource[CustomPropertyChangedArgs]{
		fetch: func(ctx context.Context, client *gogithub.Client, args CustomPropertyChangedArgs) (setFetched, error) {
			entries, first, _, err := accountsReadSet(ctx, client, customPropertiesPath(args), "the custom property definitions", "listing custom property definitions", "custom properties", false,
				func(definition map[string]any) (string, setEntry, bool) {
					name, _ := definition["property_name"].(string)
					return name, setEntry{Digest: digestOf(canonicalJSON(definition))}, name != ""
				})
			if err != nil {
				return setFetched{}, err
			}
			return setFetched{Entries: entries, PollHint: first.PollInterval}, nil
		},
		occur: func(args CustomPropertyChangedArgs, c setChange, b setBatch) (events.Occurrence, bool) {
			action := CustomPropertyUpdated
			switch c.Kind {
			case setAdded:
				action = CustomPropertyCreated
			case setRemoved:
				action = CustomPropertyDeleted
			}
			scope := governanceScope(args.Level, "", "", args.Org, args.Enterprise)
			return events.Occurrence{
				EventID:   "custom-property:" + strings.ToLower(scope) + ":" + c.Key + ":" + action + ":" + strconv.FormatInt(b.Number, 10),
				Name:      EventGovernanceCustomPropertyChanged,
				Timestamp: b.At.UTC(),
				Data:      CustomPropertyChangedData{Level: args.Level, Scope: scope, PropertyName: c.Key, Action: action},
			}, true
		},
	}
}

// repositoryPropertyValue is a custom property value of a repository. A
// property without a value is listed with a null one.
type repositoryPropertyValue struct {
	Name  string `json:"property_name"`
	Value any    `json:"value"`
}

func newRepositoryPropertiesSource() setSource[RepositoryPropertiesChangedArgs] {
	return setSource[RepositoryPropertiesChangedArgs]{
		fetch: func(ctx context.Context, client *gogithub.Client, args RepositoryPropertiesChangedArgs) (setFetched, error) {
			path := fmt.Sprintf("repos/%s/%s/properties/values", accountsSegments(args.Owner, args.Repo)...)
			entries, first, _, err := accountsReadSet(ctx, client, path, "the repository's custom property values", "listing custom property values", "repository", false,
				func(v repositoryPropertyValue) (string, setEntry, bool) {
					return v.Name, setEntry{Digest: digestOf(canonicalJSON(v.Value))}, v.Name != "" && v.Value != nil
				})
			if err != nil {
				return setFetched{}, err
			}
			return setFetched{Entries: entries, PollHint: first.PollInterval}, nil
		},
		occur: func(args RepositoryPropertiesChangedArgs, c setChange, b setBatch) (events.Occurrence, bool) {
			action := RepositoryPropertyUpdated
			switch c.Kind {
			case setAdded:
				action = RepositoryPropertySet
			case setRemoved:
				action = RepositoryPropertyUnset
			}
			return events.Occurrence{
				EventID:   "repo-property:" + strings.ToLower(args.Owner+"/"+args.Repo) + ":" + c.Key + ":" + action + ":" + strconv.FormatInt(b.Number, 10),
				Name:      EventGovernanceRepositoryPropertiesChanged,
				Timestamp: b.At.UTC(),
				Data:      RepositoryPropertiesChangedData{Owner: args.Owner, Repo: args.Repo, PropertyName: c.Key, Action: action},
			}, true
		},
	}
}
