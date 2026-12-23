package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	gogithub "github.com/google/go-github/v92/github"
)

// EventBackends supplies the backend that produces each event type, keyed by
// event name. An event without a backend is not offered, and a backend that
// cannot poll leaves events.Backend.Poller nil rather than implementing a poll
// it cannot serve.
type EventBackends map[string]events.Backend

// RESTEventBackends polls the GitHub REST API with the caller's own client.
// It is the OSS backend; a deployment with native delivery can supply other
// backends for the same contracts through MCPServerConfig.EventBackends.
func RESTEventBackends(client func(ctx context.Context) (*gogithub.Client, error)) EventBackends {
	return EventBackends{
		EventWorkflowRunCompleted:           {Poller: newRESTWorkflowRunPoller(client)},
		EventIssueLifecycleChange:           {Poller: newRESTIssueLifecyclePoller(client)},
		EventPullRequestLifecycleChange:     {Poller: newRESTPullPoller(client, pollPullLifecycle)},
		EventPullRequestReviewChange:        {Poller: newRESTPullPoller(client, pollPullReviews)},
		EventPullRequestTimelineChange:      {Poller: newRESTPullPoller(client, pollPullTimeline)},
		EventPullRequestStateChange:         {Poller: newRESTPullPoller(client, pollPullState)},
		EventPullRequestReviewCommentChange: {Poller: newRESTPullPoller(client, pollPullComments)},
	}
}

// eventDefinition ties an event type to the tool that reads the same data, so
// an event is never offered where the corresponding read is not.
type eventDefinition struct {
	contract *events.Contract
	// reader is the tool whose availability gates the event.
	reader string
	// withheldInLockdown keeps the event from connections in lockdown mode,
	// whose reads of the same data are restricted.
	withheldInLockdown bool
}

var eventDefinitions = []eventDefinition{
	{contract: WorkflowRunCompletedContract, reader: "actions_get"},
	{contract: IssueLifecycleChangedContract, reader: "issue_read", withheldInLockdown: true},
	{contract: PullRequestLifecycleChangedContract, reader: "pull_request_read", withheldInLockdown: true},
	{contract: PullRequestReviewChangedContract, reader: "pull_request_read", withheldInLockdown: true},
	{contract: PullRequestTimelineChangedContract, reader: "pull_request_read", withheldInLockdown: true},
	{contract: PullRequestStateChangedContract, reader: "pull_request_read", withheldInLockdown: true},
	{contract: PullRequestReviewCommentChangedContract, reader: "pull_request_read", withheldInLockdown: true},
}

// EventAccess describes what the current connection may read.
type EventAccess struct {
	// ToolConfigured reports whether a tool is available to the connection
	// after toolsets, allowlists, exclusions, read-only mode and token-scope
	// filtering.
	ToolConfigured func(name string) bool
	// Lockdown reports that lockdown mode is active.
	Lockdown bool
}

// NewEventsRegistry registers the events the connection may read and for which
// a backend is supplied.
func NewEventsRegistry(backends EventBackends, access EventAccess) (*events.Registry, error) {
	registry := events.NewRegistry()
	for _, def := range eventDefinitions {
		backend, ok := backends[def.contract.Definition.Name]
		if !ok || !access.ToolConfigured(def.reader) || (def.withheldInLockdown && access.Lockdown) {
			continue
		}
		if err := registry.Register(def.contract, backend); err != nil {
			return nil, err
		}
	}
	return registry, nil
}

// EventsEnabled reports whether the events extension is served to a connection
// configured like this one.
func EventsEnabled(ctx context.Context, cfg *MCPServerConfig, deps ToolDependencies, inv *inventory.Inventory) bool {
	publisher, err := eventsPublisher(ctx, cfg, deps, inv)
	return err == nil && publisher != nil
}

// eventsPublisher returns the events extension for this connection, or nil when
// the feature is off or no event can be served.
//
// An event is offered only when the tool that reads the same data is
// configured, read with ConfiguredTools because discovery requests narrow the
// inventory they register. Toolset selection, tool allowlists, exclusions,
// read-only mode and token-scope filtering therefore all apply. Issue and pull
// request events are withheld in lockdown mode, where reads are
// restricted. Polls then run with the caller's own client, so what a caller can
// receive is what the token can read.
func eventsPublisher(ctx context.Context, cfg *MCPServerConfig, deps ToolDependencies, inv *inventory.Inventory) (*events.Publisher, error) {
	if !deps.IsFeatureEnabled(ctx, FeatureFlagEvents) {
		return nil, nil
	}

	configured := make(map[string]bool)
	for _, tool := range inv.ConfiguredTools(ctx) {
		configured[tool.Tool.Name] = true
	}
	backends := cfg.EventBackends
	if backends == nil {
		backends = RESTEventBackends(deps.GetClient)
	}
	if cfg.EventForwarding != nil {
		backends = cfg.EventForwarding.Wrap(backends)
	}
	registry, err := NewEventsRegistry(backends, EventAccess{
		ToolConfigured: func(name string) bool { return configured[name] },
		Lockdown:       deps.GetFlags(ctx).LockdownMode,
	})
	if err != nil {
		return nil, fmt.Errorf("build events registry: %w", err)
	}
	publisher := events.NewPublisher(registry)
	if !publisher.Enabled() {
		return nil, nil
	}
	return publisher, nil
}

// eventsAPIError translates a GitHub API failure into the extension's errors:
// a missing or inaccessible target is NotFound, a refusal is Forbidden, and
// rate limiting is ResourceExhausted. Anything else is an internal error.
func eventsAPIError(operation, target string, resp *gogithub.Response, err error) error {
	var rateLimit *gogithub.RateLimitError
	var secondaryLimit *gogithub.AbuseRateLimitError
	switch {
	case errors.As(err, &rateLimit):
		return events.ResourceExhausted("GitHub API rate limit exceeded", "github_api_rate_limit", rateLimit.Rate.Limit)
	case errors.As(err, &secondaryLimit):
		return events.ResourceExhausted("GitHub API secondary rate limit exceeded", "github_api_secondary_rate_limit", 0)
	}
	if resp != nil && resp.Response != nil {
		switch resp.StatusCode {
		case http.StatusNotFound:
			return events.NotFound("subscription", target+" not found or not accessible")
		case http.StatusUnauthorized, http.StatusForbidden:
			return events.Forbidden("access to the " + target + " was denied")
		}
	}
	return fmt.Errorf("%s: %w", operation, err)
}
