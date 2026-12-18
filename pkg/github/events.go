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
		EventWorkflowRunCompleted: {Poller: newRESTWorkflowRunPoller(client)},
		EventIssueLifecycleChange: {Poller: newRESTIssueLifecyclePoller(client)},
	}
}

// eventDefinition ties an event type to the toolset whose enablement exposes
// it, so events never reach beyond what the connection's tools allow.
type eventDefinition struct {
	contract *events.Contract
	toolset  inventory.ToolsetMetadata
}

var eventDefinitions = []eventDefinition{
	{WorkflowRunCompletedContract, ToolsetMetadataActions},
	{IssueLifecycleChangedContract, ToolsetMetadataIssues},
}

// NewEventsRegistry registers the events whose toolset is enabled and whose
// backend is supplied.
func NewEventsRegistry(backends EventBackends, toolsetEnabled func(inventory.ToolsetID) bool) (*events.Registry, error) {
	registry := events.NewRegistry()
	for _, def := range eventDefinitions {
		backend, ok := backends[def.contract.Definition.Name]
		if !ok || !toolsetEnabled(def.toolset.ID) {
			continue
		}
		if err := registry.Register(def.contract, backend); err != nil {
			return nil, err
		}
	}
	return registry, nil
}

// eventsPublisher returns the events extension for this connection, or nil when
// the feature is off or no event can be served.
//
// Availability follows the connection's configured tools, read with
// ConfiguredTools because discovery requests narrow the inventory they
// register: an event is offered only when a tool from its toolset is, so
// toolset selection, read-only mode, exclusions and token-scope filtering all
// apply. Polls then run with the caller's own client, so what a caller can
// receive is what the token can read.
func eventsPublisher(ctx context.Context, cfg *MCPServerConfig, deps ToolDependencies, inv *inventory.Inventory) (*events.Publisher, error) {
	if !deps.IsFeatureEnabled(ctx, FeatureFlagEvents) {
		return nil, nil
	}

	enabled := make(map[inventory.ToolsetID]bool)
	for _, tool := range inv.ConfiguredTools(ctx) {
		enabled[tool.Toolset.ID] = true
	}
	backends := cfg.EventBackends
	if backends == nil {
		backends = RESTEventBackends(deps.GetClient)
	}
	registry, err := NewEventsRegistry(backends, func(id inventory.ToolsetID) bool { return enabled[id] })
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
