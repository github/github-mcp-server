package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/shurcooL/githubv4"
)

// EventBackends supplies the backend that produces each event type, keyed by
// event name. An event without a backend is not offered, and a backend that
// cannot poll leaves events.Backend.Poller nil rather than implementing a poll
// it cannot serve.
type EventBackends map[string]events.Backend

// RESTEventBackends polls the GitHub REST API with the caller's own client,
// for every event an area reads from it. With GraphQLEventBackends it is the
// OSS source of occurrences; a deployment with native delivery can supply other
// backends for the same contracts through MCPServerConfig.EventBackends.
func RESTEventBackends(client func(ctx context.Context) (*gogithub.Client, error)) EventBackends {
	backends := EventBackends{}
	for _, area := range registeredEvents.rest {
		addEventBackends(backends, area(client))
	}
	return backends
}

// GraphQLEventBackends polls the GitHub GraphQL API with the caller's own
// client, for every event an area reads from it.
func GraphQLEventBackends(client func(ctx context.Context) (*githubv4.Client, error)) EventBackends {
	backends := EventBackends{}
	for _, area := range registeredEvents.graphQL {
		addEventBackends(backends, area(client))
	}
	return backends
}

// addEventBackends adds src to dst. Two backends for one event are a
// programming error, so they panic rather than one silently winning.
func addEventBackends(dst, src EventBackends) {
	for name, backend := range src {
		if _, dup := dst[name]; dup {
			panic(fmt.Sprintf("github: event %q has more than one backend", name))
		}
		dst[name] = backend
	}
}

// eventsClientFunc returns the REST client for the caller of the current
// request, so a poll reads with exactly the access the caller's token grants.
type eventsClientFunc func(ctx context.Context) (*gogithub.Client, error)

func (f eventsClientFunc) resolve(ctx context.Context) (*gogithub.Client, error) {
	client, err := f(ctx)
	if err != nil {
		return nil, fmt.Errorf("creating GitHub client: %w", err)
	}
	if client == nil {
		return nil, errors.New("no GitHub client is available")
	}
	return client, nil
}

// eventDefinition ties an event type to the tool that reads the same data, so
// an event is never offered where the corresponding read is not.
type eventDefinition struct {
	contract *events.Contract
	// reader is the tool whose availability gates the event.
	reader string
	// lister, when set, is the tool that lists what a subscription watching a
	// whole repository reads: one whose arguments implement
	// repositoryListing and report it. Where it is not available such
	// subscriptions are refused, while the event and its subscriptions to
	// single items stay available; their polls are challenged for its scopes.
	lister string
	// withheldInLockdown keeps the event from connections in lockdown mode,
	// whose reads of the same data are restricted.
	withheldInLockdown bool
}

// repositoryListing is implemented by subscription arguments that can watch a
// whole repository rather than one item in it, which is what the event
// definition's lister tool lists.
type repositoryListing interface {
	listsRepository() bool
}

func listsRepository(arguments any) bool {
	l, ok := arguments.(repositoryListing)
	return ok && l.listsRepository()
}

// eventArea is one area's contribution to the events extension: its event
// types and the OSS pollers that read them. Each area registers its own with
// registerEventArea from an init function in its own files, so areas are
// added and extended without editing shared lists. How an area's events are
// woken by webhooks is registered separately, with registerEventForwarding.
type eventArea struct {
	definitions []eventDefinition
	// rest returns the area's REST pollers, keyed by event name.
	rest func(client eventsClientFunc) EventBackends
	// graphQL returns the area's GraphQL pollers, keyed by event name.
	graphQL func(client func(ctx context.Context) (*githubv4.Client, error)) EventBackends
}

// eventCatalog is what the areas have registered.
type eventCatalog struct {
	// definitions are sorted by event name, so events are listed in the same
	// order whatever order the areas register in.
	definitions []eventDefinition
	rest        []func(eventsClientFunc) EventBackends
	graphQL     []func(func(ctx context.Context) (*githubv4.Client, error)) EventBackends
}

var registeredEvents eventCatalog

func registerEventArea(area eventArea) { registeredEvents.register(area) }

// register adds an area's events. Defining an event twice, or without a
// contract or a reader, is a programming error and panics when the package is
// initialized, as registering a database/sql driver twice does.
func (c *eventCatalog) register(area eventArea) {
	for _, def := range area.definitions {
		if def.contract == nil || def.reader == "" {
			panic("github: an event definition needs a contract and a reader tool")
		}
		name := def.contract.Definition.Name
		if slices.ContainsFunc(c.definitions, func(d eventDefinition) bool { return d.contract.Definition.Name == name }) {
			panic(fmt.Sprintf("github: event %q is defined twice", name))
		}
		c.definitions = append(c.definitions, def)
	}
	slices.SortFunc(c.definitions, func(a, b eventDefinition) int {
		return strings.Compare(a.contract.Definition.Name, b.contract.Definition.Name)
	})
	if area.rest != nil {
		c.rest = append(c.rest, area.rest)
	}
	if area.graphQL != nil {
		c.graphQL = append(c.graphQL, area.graphQL)
	}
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
	return registeredEvents.registry(backends, access)
}

func (c *eventCatalog) registry(backends EventBackends, access EventAccess) (*events.Registry, error) {
	registry := events.NewRegistry()
	for _, def := range c.definitions {
		backend, ok := backends[def.contract.Definition.Name]
		if !ok || !access.ToolConfigured(def.reader) || (def.withheldInLockdown && access.Lockdown) {
			continue
		}
		if def.lister != "" && !access.ToolConfigured(def.lister) && backend.Poller != nil {
			backend.Poller = unlistedPoller{lister: def.lister, poller: backend.Poller}
		}
		if err := registry.Register(def.contract, backend); err != nil {
			return nil, err
		}
	}
	return registry, nil
}

// unlistedPoller refuses subscriptions that watch a whole repository, for a
// connection without the tool that lists what they read.
type unlistedPoller struct {
	lister string
	poller events.Poller
}

// Poll implements events.Poller.
func (p unlistedPoller) Poll(ctx context.Context, sub events.Subscription, req events.PollRequest) (events.PollResult, error) {
	if listsRepository(sub.Arguments) {
		return events.PollResult{}, events.InvalidParams("watching a whole repository needs the %s tool, which this connection does not have; name a single item instead", p.lister)
	}
	return p.poller.Poll(ctx, sub, req)
}

// EventReader returns the tool whose scope policy a poll of the named event
// with these arguments is held to: the event's lister for a subscription that
// watches a whole repository, and its reader otherwise. Arguments the event
// does not accept are left to its reader, and the poll reports them.
func EventReader(name string, arguments json.RawMessage) (string, bool) {
	return registeredEvents.reader(name, arguments)
}

func (c *eventCatalog) reader(name string, arguments json.RawMessage) (string, bool) {
	for _, def := range c.definitions {
		if def.contract.Definition.Name != name {
			continue
		}
		if def.lister != "" {
			if sub, err := def.contract.Subscribe(arguments); err == nil && listsRepository(sub.Arguments) {
				return def.lister, true
			}
		}
		return def.reader, true
	}
	return "", false
}

// ValidateEventParamHeaders checks the Mcp-Param-* headers of an events/poll
// against its arguments, as events.ValidateParamHeaders describes, using the
// named event's contract. It needs no connection, so an HTTP front end can
// check a poll before serving it. An unknown event is left for the poll to
// report.
func ValidateEventParamHeaders(header http.Header, name string, arguments json.RawMessage) error {
	for _, def := range registeredEvents.definitions {
		if def.contract.Definition.Name == name {
			return events.ValidateParamHeaders(header, def.contract.Definition.InputSchema, arguments)
		}
	}
	return nil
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
// read-only mode and token-scope filtering therefore all apply. Events whose
// reads are restricted in lockdown mode are withheld there. Polls then run
// with the caller's own client, so what a caller can receive is what the token
// can read.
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
		addEventBackends(backends, GraphQLEventBackends(deps.GetGQLClient))
	}
	if cfg.EventForwarding != nil {
		backends = cfg.EventForwarding.Wrap(backends)
	}
	if cfg.EventAuthorization != nil {
		backends = authorizeEventPolls(backends, cfg.EventAuthorization)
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

// authorizeEventPolls returns backends whose pollers run authorize first, so
// no backend, forwarded or not, reads before it succeeds.
func authorizeEventPolls(backends EventBackends, authorize func(ctx context.Context) error) EventBackends {
	wrapped := make(EventBackends, len(backends))
	for name, backend := range backends {
		if backend.Poller != nil {
			backend.Poller = authorizedPoller{authorize: authorize, poller: backend.Poller}
		}
		wrapped[name] = backend
	}
	return wrapped
}

type authorizedPoller struct {
	authorize func(ctx context.Context) error
	poller    events.Poller
}

// Poll implements events.Poller.
func (p authorizedPoller) Poll(ctx context.Context, sub events.Subscription, req events.PollRequest) (events.PollResult, error) {
	if err := p.authorize(ctx); err != nil {
		return events.PollResult{}, err
	}
	return p.poller.Poll(ctx, sub, req)
}

// eventsAPIError translates a GitHub API failure into the extension's errors:
// a missing, removed or inaccessible target is NotFound, a refusal is
// Forbidden, and rate limiting is ResourceExhausted. Anything else is an
// internal error.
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
		case http.StatusNotFound, http.StatusGone:
			return events.NotFound("subscription", target+" not found or not accessible")
		case http.StatusUnauthorized, http.StatusForbidden:
			return events.Forbidden("access to the " + target + " was denied")
		}
	}
	return fmt.Errorf("%s: %w", operation, err)
}

func encodeEventState(state any) json.RawMessage {
	// State types are small structs of integers, which always encode.
	raw, _ := json.Marshal(state)
	return raw
}
