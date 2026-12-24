package ghmcp

import (
	"context"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/github"
	"github.com/github/github-mcp-server/v2/pkg/observability"
	"github.com/github/github-mcp-server/v2/pkg/observability/metrics"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEventForwardingNeedsItsOwnOptInAndAWritableTarget(t *testing.T) {
	t.Parallel()
	events := github.FeatureFlagEvents
	forwarding := github.FeatureFlagEventsForwarding

	tests := []struct {
		name     string
		features []string
		insiders bool
		tune     func(*github.MCPServerConfig)
		want     bool
	}{
		{name: "nothing enabled"},
		{name: "events alone", features: []string{events}},
		{name: "forwarding alone", features: []string{forwarding}},
		{name: "insiders mode does not opt in", insiders: true},
		{name: "both flags", features: []string{events, forwarding}, want: true},
		{name: "not in read-only mode", features: []string{events, forwarding}, tune: func(c *github.MCPServerConfig) { c.ReadOnly = true }},
		{name: "a token with repo scope", features: []string{events, forwarding}, tune: func(c *github.MCPServerConfig) { c.TokenScopes = []string{"read:org", "repo"} }, want: true},
		{name: "a token with a hook scope", features: []string{events, forwarding}, tune: func(c *github.MCPServerConfig) { c.TokenScopes = []string{"write:repo_hook"} }, want: true},
		{name: "a token that cannot manage hooks", features: []string{events, forwarding}, tune: func(c *github.MCPServerConfig) { c.TokenScopes = []string{"read:org", "public_repo"} }},
		{name: "a token with unknown scopes", features: []string{events, forwarding}, tune: func(c *github.MCPServerConfig) { c.TokenScopes = nil }, want: true},
		{name: "a custom event source", features: []string{events, forwarding}, tune: func(c *github.MCPServerConfig) { c.EventBackends = github.EventBackends{} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := github.MCPServerConfig{Token: "fixture-token", Translator: translations.NullTranslationHelper, Logger: discardLogger()}
			if tt.tune != nil {
				tt.tune(&cfg)
			}
			obs, err := observability.NewExporters(cfg.Logger, metrics.NewNoopMetrics())
			require.NoError(t, err)
			deps := github.NewBaseDeps(nil, nil, nil, nil, cfg.Translator, github.FeatureFlags{}, 0, createFeatureChecker(tt.features, tt.insiders), obs)

			ef := newEventForwarding(context.Background(), cfg, deps, nil)
			if !tt.want {
				assert.Nil(t, ef)
				return
			}
			require.NotNil(t, ef)
			// Nothing has been asked of GitHub until a repository is polled.
			assert.NoError(t, ef.Close(context.Background()))
		})
	}
}

func TestForwardableWebhookEventsFollowTheTokensScopes(t *testing.T) {
	t.Parallel()
	repoEvents, orgEvents := []string{"issues"}, []string{"projects_v2_item"}
	tests := []struct {
		name      string
		scopes    []string
		repo, org []string
	}{
		{name: "unknown scopes allow both", scopes: nil, repo: repoEvents, org: orgEvents},
		{name: "repository hooks only", scopes: []string{"repo"}, repo: repoEvents},
		{name: "organization hooks only", scopes: []string{"read:project", "admin:org_hook"}, org: orgEvents},
		{name: "both kinds of hook", scopes: []string{"admin:repo_hook", "admin:org_hook"}, repo: repoEvents, org: orgEvents},
		{name: "neither", scopes: []string{"read:org", "public_repo"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			repo, org := forwardableWebhookEvents(tt.scopes, repoEvents, orgEvents)
			assert.Equal(t, tt.repo, repo)
			assert.Equal(t, tt.org, org)
		})
	}
}

func TestStdioServerReleasesForwardingOnRequest(t *testing.T) {
	t.Parallel()
	cfg := github.MCPServerConfig{
		Version: "test", Token: "fixture-token", Translator: translations.NullTranslationHelper, Logger: discardLogger(),
		EnabledToolsets: []string{"issues", "actions"}, EnabledFeatures: []string{github.FeatureFlagEvents, github.FeatureFlagEventsForwarding},
	}
	server, release, err := newStdioMCPServer(t.Context(), cfg)
	require.NoError(t, err)
	require.NotNil(t, server)
	require.NotNil(t, release)
	assert.NoError(t, release(context.Background()))
	assert.NoError(t, release(context.Background()), "releasing twice is harmless")

	_, release, err = newStdioMCPServer(t.Context(), github.MCPServerConfig{Version: "test", Token: "fixture-token", Translator: translations.NullTranslationHelper, Logger: discardLogger()})
	require.NoError(t, err)
	require.NotNil(t, release, "there is always something to call")
	assert.NoError(t, release(context.Background()))
}
