package github

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/events"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/webhookforward"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests cover every event the areas register, so they hold however
// many areas there are and whatever toolsets those use.

func registeredEventNames(keep func(eventDefinition) bool) []string {
	var names []string
	for _, def := range registeredEvents.definitions {
		if keep == nil || keep(def) {
			names = append(names, def.contract.Definition.Name)
		}
	}
	return names
}

func registeredReaders() []string {
	var readers []string
	for _, def := range registeredEvents.definitions {
		readers = append(readers, def.reader)
	}
	slices.Sort(readers)
	return slices.Compact(readers)
}

// everyFeatureFlag enables every flag a deployment can set, for the widest
// inventory.
func everyFeatureFlag() []string {
	return slices.Concat(AllowedFeatureFlags, InsidersFeatureFlags)
}

func withoutFlag(flags []string, flag string) []string {
	return slices.DeleteFunc(slices.Clone(flags), func(f string) bool { return f == flag })
}

func TestEveryRegisteredEventHasOneBackendAndAReaderTool(t *testing.T) {
	t.Parallel()
	backends := RESTEventBackends(func(context.Context) (*gogithub.Client, error) { return nil, nil })
	require.NotPanics(t, func() {
		addEventBackends(backends, GraphQLEventBackends(func(context.Context) (*githubv4.Client, error) { return nil, nil }))
	}, "an event is read from one API")

	tools := map[string]bool{}
	for _, tool := range AllTools(translations.NullTranslationHelper) {
		tools[tool.Tool.Name] = true
	}
	names := registeredEventNames(nil)
	require.NotEmpty(t, names)
	assert.True(t, slices.IsSorted(names), "events are listed in name order")
	for _, def := range registeredEvents.definitions {
		name := def.contract.Definition.Name
		if assert.Contains(t, backends, name, "%s has no OSS backend", name) {
			assert.NotNil(t, backends[name].Poller, "%s cannot be polled", name)
		}
		assert.True(t, tools[def.reader], "%s is gated by %q, which is not a tool", name, def.reader)
	}
	for name := range backends {
		assert.Contains(t, names, name, "a backend is registered for %s, which is not defined", name)
	}

	for name := range registeredForwarding.targets {
		assert.Contains(t, names, name, "a forwarding target is registered for %s, which is not defined", name)
	}
	for _, list := range [][]string{ForwardedWebhookEvents, ForwardedOrgWebhookEvents} {
		assert.True(t, slices.IsSorted(list))
		assert.Equal(t, slices.Compact(slices.Clone(list)), list, "each webhook event is subscribed to once")
	}
}

func TestEventsFollowTheFlagAndTheirReaderToolsInEveryToolset(t *testing.T) {
	t.Parallel()
	_, client := newFakeGitHub(t)
	all := []string{"all"}

	tests := []struct {
		name     string
		flags    []string
		lockdown bool
		tune     func(*MCPServerConfig, *inventory.Builder)
		want     []string
	}{
		{name: "every event with every flag", flags: everyFeatureFlag(), want: registeredEventNames(nil)},
		{name: "nothing without the events flag", flags: withoutFlag(everyFeatureFlag(), FeatureFlagEvents)},
		{
			name: "nothing without the reader tools", flags: everyFeatureFlag(),
			tune: func(_ *MCPServerConfig, b *inventory.Builder) { b.WithExcludeTools(registeredReaders()) },
		},
		{
			name: "lockdown withholds what it restricts", flags: everyFeatureFlag(), lockdown: true,
			want: registeredEventNames(func(def eventDefinition) bool { return !def.withheldInLockdown }),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			session := newEventsServer(t, client, eventsServerOptions{flags: tc.flags, toolsets: all, lockdown: tc.lockdown, tune: tc.tune})
			assert.Equal(t, len(tc.want) > 0, advertisesEvents(session))
			assert.ElementsMatch(t, tc.want, listedEvents(t, session))
		})
	}

	t.Run("read-only mode offers no event gated by a write tool", func(t *testing.T) {
		t.Parallel()
		readOnly := map[string]bool{}
		for _, tool := range AllTools(translations.NullTranslationHelper) {
			readOnly[tool.Tool.Name] = tool.IsReadOnly()
		}
		session := newEventsServer(t, client, eventsServerOptions{flags: everyFeatureFlag(), toolsets: all, tune: func(_ *MCPServerConfig, b *inventory.Builder) {
			b.WithReadOnly(true)
		}})
		listed := listedEvents(t, session)
		assert.NotEmpty(t, listed)
		for _, def := range registeredEvents.definitions {
			if !readOnly[def.reader] {
				assert.NotContains(t, listed, def.contract.Definition.Name)
			}
		}
	})
}

func testContract(name string) *events.Contract {
	empty := &jsonschema.Schema{Type: "object"}
	return events.MustContract[map[string]any](events.Definition{Name: name, InputSchema: empty, PayloadSchema: empty}, nil)
}

// listingArgs watches a whole repository unless it names an item.
type listingArgs struct {
	Owner  string `json:"owner"`
	Repo   string `json:"repo"`
	Number int    `json:"number,omitempty"`
}

func (a listingArgs) listsRepository() bool { return a.Number == 0 }

func TestWatchingAWholeRepositoryNeedsTheListingTool(t *testing.T) {
	t.Parallel()
	input := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{
		"owner": {Type: "string"}, "repo": {Type: "string"}, "number": {Type: "integer"},
	}}
	contract := events.MustContract[listingArgs](events.Definition{Name: "thing.changed", InputSchema: input, PayloadSchema: &jsonschema.Schema{Type: "object"}}, nil)
	var c eventCatalog
	c.register(eventArea{definitions: []eventDefinition{{contract: contract, reader: "thing_read", lister: "thing_list"}}})
	poller := &countingPoller{}
	backends := EventBackends{"thing.changed": {Poller: poller}}
	repository := json.RawMessage(`{"owner":"octo","repo":"widgets"}`)
	item := json.RawMessage(`{"owner":"octo","repo":"widgets","number":7}`)
	poll := func(reg *events.Registry, args json.RawMessage) error {
		_, err := reg.Poll(context.Background(), events.PollParams{Name: "thing.changed", Arguments: args})
		return err
	}

	readOnly, err := c.registry(backends, EventAccess{ToolConfigured: func(name string) bool { return name == "thing_read" }})
	require.NoError(t, err)
	require.NoError(t, poll(readOnly, item), "an item needs only the reader")
	var rpcErr *jsonrpc.Error
	require.ErrorAs(t, poll(readOnly, repository), &rpcErr)
	assert.EqualValues(t, jsonrpc.CodeInvalidParams, rpcErr.Code)
	assert.Contains(t, rpcErr.Message, "thing_list")
	assert.Equal(t, 1, poller.count(), "a refused subscription reads nothing")

	full, err := c.registry(backends, EventAccess{ToolConfigured: func(string) bool { return true }})
	require.NoError(t, err)
	require.NoError(t, poll(full, repository), "with the lister a whole repository can be watched")

	for args, want := range map[string]string{string(item): "thing_read", string(repository): "thing_list", `{"owner":1}`: "thing_read"} {
		tool, ok := c.reader("thing.changed", json.RawMessage(args))
		assert.True(t, ok)
		assert.Equal(t, want, tool, "the scope challenge for %s", args)
	}
	_, ok := c.reader("other.changed", nil)
	assert.False(t, ok)
}

func TestEventAreasRegisterIndependently(t *testing.T) {
	t.Parallel()

	t.Run("events are listed by name whatever the registration order", func(t *testing.T) {
		var c eventCatalog
		c.register(eventArea{definitions: []eventDefinition{{contract: testContract("zeta.changed"), reader: "z"}}})
		c.register(eventArea{definitions: []eventDefinition{
			{contract: testContract("beta.changed"), reader: "b"},
			{contract: testContract("alpha.changed"), reader: "a"},
		}})
		var names []string
		for _, def := range c.definitions {
			names = append(names, def.contract.Definition.Name)
		}
		assert.Equal(t, []string{"alpha.changed", "beta.changed", "zeta.changed"}, names)
	})

	t.Run("an event defined twice is refused", func(t *testing.T) {
		var c eventCatalog
		c.register(eventArea{definitions: []eventDefinition{{contract: testContract("alpha.changed"), reader: "a"}}})
		assert.PanicsWithValue(t, `github: event "alpha.changed" is defined twice`, func() {
			c.register(eventArea{definitions: []eventDefinition{{contract: testContract("alpha.changed"), reader: "b"}}})
		})
	})

	t.Run("an event needs a contract and a reader", func(t *testing.T) {
		var c eventCatalog
		assert.Panics(t, func() {
			c.register(eventArea{definitions: []eventDefinition{{contract: testContract("alpha.changed")}}})
		})
		assert.Panics(t, func() { c.register(eventArea{definitions: []eventDefinition{{reader: "a"}}}) })
	})

	t.Run("an event with two backends is refused", func(t *testing.T) {
		backends := EventBackends{"alpha.changed": {}}
		assert.PanicsWithValue(t, `github: event "alpha.changed" has more than one backend`, func() {
			addEventBackends(backends, EventBackends{"alpha.changed": {}})
		})
	})
}

func TestForwardingAreasRegisterIndependently(t *testing.T) {
	t.Parallel()
	target := func(events.Subscription) (string, string, string, bool) { return "o", "r", "x", true }

	t.Run("webhook events are shared and listed once", func(t *testing.T) {
		c := forwardingCatalog{targets: map[string]forwardedTarget{}}
		c.register(forwardedArea{webhooks: []string{"push", "issues"}})
		c.register(forwardedArea{webhooks: []string{"issues", "label"}, orgWebhooks: []string{"projects_v2_item"}})
		c.register(forwardedArea{orgWebhooks: []string{"projects_v2_item", "membership"}})
		assert.Equal(t, []string{"issues", "label", "push"}, c.webhooks)
		assert.Equal(t, []string{"membership", "projects_v2_item"}, c.orgWebhooks)
	})

	t.Run("a delivery names the subjects of every area", func(t *testing.T) {
		c := forwardingCatalog{targets: map[string]forwardedTarget{}}
		c.register(forwardedArea{webhooks: []string{"issues"}, subjects: func(d webhookforward.Delivery) []string {
			if d.Event != "issues" {
				return nil
			}
			return []string{"issue:1", "issues"}
		}})
		c.register(forwardedArea{webhooks: []string{"issues"}, subjects: func(d webhookforward.Delivery) []string {
			if d.Event != "issues" {
				return nil
			}
			return []string{"timeline:1"}
		}})
		assert.Equal(t, []string{"issue:1", "issues", "timeline:1"}, c.deliverySubjects(webhookforward.Delivery{Event: "issues"}))
		assert.Empty(t, c.deliverySubjects(webhookforward.Delivery{Event: "ping"}))
	})

	t.Run("an event with two targets is refused", func(t *testing.T) {
		c := forwardingCatalog{targets: map[string]forwardedTarget{}}
		c.register(forwardedArea{targets: map[string]forwardedTarget{"alpha.changed": target}})
		assert.PanicsWithValue(t, `github: event "alpha.changed" has two forwarding targets`, func() {
			c.register(forwardedArea{targets: map[string]forwardedTarget{"alpha.changed": target}})
		})
	})
}
