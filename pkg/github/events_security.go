package github

import (
	"context"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
)

func init() {
	registerEventArea(eventArea{
		definitions: securityEventDefinitions,
		rest:        restSecurityEventBackends,
	})
	registerEventForwarding(forwardedArea{
		webhooks: securityWebhookEvents,
		targets:  securityForwardedTargets,
		subjects: securityDeliverySubjects,
	})
}

// restSecurityEventBackends polls the GitHub REST API for the security events.
// The backends share one fetcher, so subscriptions that read the same list,
// such as one per action of the same repository, are answered by one request
// while it is in flight, and quiet lists are revalidated with conditional
// requests.
func restSecurityEventBackends(client eventsClientFunc) EventBackends {
	return securityEventBackends(client, newFeedFetcher())
}

func securityEventBackends(client eventsClientFunc, fetcher *feedFetcher) EventBackends {
	return EventBackends{
		EventCodeScanningAlertChanged:          {Poller: withheldUnderIFC{newCodeScanningAlertsPoller(client, fetcher)}},
		EventCodeScanningAlertAppearedInBranch: {Poller: withheldUnderIFC{newCodeScanningBranchPoller(client, fetcher)}},
		EventSecretScanningAlertChanged:        {Poller: withheldUnderIFC{newSecretScanningAlertsPoller(client, fetcher)}},
		EventDependabotAlertChanged:            {Poller: withheldUnderIFC{newDependabotAlertsPoller(client, fetcher)}},
		EventRepositoryAdvisoryChanged:         {Poller: withheldUnderIFC{newRepositoryAdvisoriesPoller(client, fetcher)}},
		EventGlobalAdvisoryChanged:             {Poller: withheldUnderIFC{newGlobalAdvisoriesPoller(client, fetcher)}},
		EventCodeQualityFindingCreated:         {Poller: withheldUnderIFC{newCodeQualityFindingsPoller(client, fetcher)}},
	}
}

// withheldUnderIFC answers no poll while information flow control labels are
// enabled. The tools that read the same data label their results as private
// security data, which is what keeps a client from passing it on; a poll
// result carries no label yet, so serving it would hand that data to a client
// that treats unlabelled results as public.
type withheldUnderIFC struct{ events.Poller }

func (p withheldUnderIFC) Poll(ctx context.Context, sub events.Subscription, req events.PollRequest) (events.PollResult, error) {
	if deps, ok := DepsFromContext(ctx); ok && deps.IsFeatureEnabled(ctx, FeatureFlagIFCLabels) {
		return events.PollResult{}, events.Unsupported(
			"security events are not served while information flow control labels are enabled, because event results cannot carry them",
			map[string]any{"reason": "ifc_labels"})
	}
	return p.Poller.Poll(ctx, sub, req)
}

// securityEventDefinitions tie each security event to the tool that reads the
// same data, which is the toolset the event belongs to: code_security,
// secret_protection, dependabot, security_advisories and code_quality. Those
// tools carry the token scopes the data needs, so an event is offered only to
// a token that could list the same alerts.
var securityEventDefinitions = []eventDefinition{
	{contract: CodeScanningAlertChangedContract, reader: "list_code_scanning_alerts"},
	{contract: CodeScanningAlertAppearedInBranchContract, reader: "list_code_scanning_alerts"},
	{contract: SecretScanningAlertChangedContract, reader: "list_secret_scanning_alerts"},
	{contract: DependabotAlertChangedContract, reader: "list_dependabot_alerts"},
	{contract: RepositoryAdvisoryChangedContract, reader: "list_repository_security_advisories"},
	{contract: GlobalAdvisoryChangedContract, reader: "list_global_security_advisories"},
	{contract: CodeQualityFindingCreatedContract, reader: "list_code_quality_findings"},
}

// Webhook subjects of the security events, which tie a delivery to the
// subscriptions it may have changed.
const (
	subjectCodeScanning   = "security:code_scanning"
	subjectSecretScanning = "security:secret_scanning"
	subjectDependabot     = "security:dependabot"
)

// securityWebhookEvents are the webhook events that signal a change to the
// lists the security events read. Repository security advisories have a
// webhook for publication and for reports only, which leaves their drafts,
// edits, closures and withdrawals unsignalled, so they are always read from the
// API; so are code quality findings, which have no webhook, and the global
// advisory database, which is not tied to a repository.
var securityWebhookEvents = []string{"code_scanning_alert", "dependabot_alert", "secret_scanning_alert"}

func repositoryTarget(subject string) forwardedTarget {
	return func(sub events.Subscription) (string, string, string, bool) {
		switch args := sub.Arguments.(type) {
		case SecurityAlertArgs:
			return args.Owner, args.Repo, subject, true
		case SecretScanningAlertArgs:
			return args.Owner, args.Repo, subject, true
		case CodeScanningAlertAppearedInBranchArgs:
			return args.Owner, args.Repo, subject, true
		}
		return "", "", "", false
	}
}

var securityForwardedTargets = map[string]forwardedTarget{
	EventCodeScanningAlertChanged:          repositoryTarget(subjectCodeScanning),
	EventCodeScanningAlertAppearedInBranch: repositoryTarget(subjectCodeScanning),
	EventSecretScanningAlertChanged:        repositoryTarget(subjectSecretScanning),
	EventDependabotAlertChanged:            repositoryTarget(subjectDependabot),
}

// securityDeliverySubjects names what a delivery of a security webhook may have
// changed. Every action of these webhooks can change a list, and a needless
// read costs one conditional request, so none is filtered out. Other
// deliveries name nothing.
func securityDeliverySubjects(d webhookforward.Delivery) []string {
	switch d.Event {
	case "code_scanning_alert":
		return []string{subjectCodeScanning}
	case "secret_scanning_alert":
		return []string{subjectSecretScanning}
	case "dependabot_alert":
		return []string{subjectDependabot}
	}
	return nil
}
