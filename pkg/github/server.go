package github

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	gherrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/octicons"
	"github.com/github/github-mcp-server/v2/pkg/skills"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type MCPServerConfig struct {
	// Version of the server
	Version string

	// IconBaseURL is the public directory URL serving the bundled icon PNGs.
	// Leave empty to advertise inline icons.
	IconBaseURL string

	// GitHub Host to target for API requests (e.g. github.com or github.enterprise.com)
	Host string

	// GitHub Token to authenticate with the GitHub API
	Token string

	// EnabledToolsets is a list of toolsets to enable
	// See: https://github.com/github/github-mcp-server?tab=readme-ov-file#tool-configuration
	EnabledToolsets []string

	// EnabledTools is a list of specific tools to enable (additive to toolsets)
	// When specified, these tools are registered in addition to any specified toolset tools
	EnabledTools []string

	// EnabledFeatures is a list of feature flags that are enabled
	// Tool feature rules evaluate entries in this list.
	EnabledFeatures []string

	// ReadOnly indicates if we should only offer read-only tools
	ReadOnly bool

	// Translator provides translated text for the server tooling
	Translator translations.TranslationHelperFunc

	// Content window size
	ContentWindowSize int

	// LockdownMode indicates if we should enable lockdown mode
	LockdownMode bool

	// InsidersMode expands to the curated set of feature flags enabled for insiders.
	InsidersMode bool

	// Logger is used for logging within the server
	Logger *slog.Logger
	// RepoAccessTTL overrides the default TTL for repository access cache entries.
	RepoAccessTTL *time.Duration

	// ExcludeTools is a list of tool names that should be disabled regardless of
	// other configuration. These tools will be excluded even if their toolset is enabled
	// or they are explicitly listed in EnabledTools.
	ExcludeTools []string

	// SkillsSource overrides the bundled skill catalog when skills are enabled.
	// Extend catalog.Source() with Registry.WithSkills to add integrator skills.
	// The catalog is filtered against this request's configured tools.
	SkillsSource *skills.Registry

	// EventBackends overrides how events are produced when the events feature
	// is enabled; nil polls the GitHub REST API as the caller. A backend
	// replaces how an event is sourced, never its definition: contracts,
	// payloads and event IDs stay those of this package.
	EventBackends EventBackends

	// EventForwarding, when non-nil, gates event pollers on webhook
	// forwarding, whichever backend supplies them. See EventForwarding.
	EventForwarding *EventForwarding

	// EventAuthorization, when non-nil, runs before every events/poll that
	// passed validation, ahead of any backend. A non-nil error is returned to
	// the client in place of the poll. events/poll is not a tool call, so
	// ToolHandlerMiddleware never sees it; a deployment that authorizes
	// lazily in tool middleware does the same for events here.
	EventAuthorization func(ctx context.Context) error

	// TokenScopes contains the OAuth scopes available to the token.
	// When non-nil, tools requiring scopes not in this list will be hidden.
	// This is used for PAT scope filtering where we can't issue scope challenges.
	TokenScopes []string

	// TokenProvider, when non-nil, supplies the GitHub token for each API
	// request instead of the static Token.
	TokenProvider func() string

	// LogToolCalls enables tool completion events for this server instance.
	// It is disabled by default. Hosted integrations with existing MCP request
	// logging should leave it disabled to avoid duplicate telemetry.
	LogToolCalls bool

	// ToolHandlerMiddleware wraps every registered tool handler. Unlike MCP
	// receiving middleware, these wrappers execute inside Server.callTool, so
	// SDK result finalization still runs on results they return.
	ToolHandlerMiddleware []inventory.ToolHandlerMiddleware

	// Additional server options to apply
	ServerOptions []MCPServerOption
}

type MCPServerOption func(*mcp.ServerOptions)

func NewMCPServer(ctx context.Context, cfg *MCPServerConfig, deps ToolDependencies, inv *inventory.Inventory, middleware ...mcp.Middleware) (*mcp.Server, error) {
	ctx = inv.WithFeatureState(ctx)
	if cfg.IconBaseURL != "" {
		ctx = octicons.WithBaseURL(ctx, cfg.IconBaseURL)
	}
	// Create the MCP server
	serverOpts := &mcp.ServerOptions{
		Instructions:      inv.Instructions(),
		Logger:            cfg.Logger,
		CompletionHandler: CompletionsHandler(deps.GetClient),
		// Advertise tools, prompts, and resources without list-changed
		// notifications. The server has a static set of tools/prompts/resources
		// and never mutates them at runtime, so it never emits list_changed
		// notifications. Left unset, the SDK would infer listChanged:true from
		// the presence of items and advertise a capability we don't support -
		// which the 2026-07-28 spec (subscriptions/listen) makes stricter still.
		// Explicitly declaring these keeps the advertised capabilities honest.
		Capabilities: &mcp.ServerCapabilities{
			Tools:     &mcp.ToolCapabilities{},
			Prompts:   &mcp.PromptCapabilities{},
			Resources: &mcp.ResourceCapabilities{},
		},
	}

	// Apply any additional server options
	for _, o := range cfg.ServerOptions {
		o(serverOpts)
	}

	if deps.IsFeatureEnabled(ctx, FeatureFlagFilesExtension) {
		if serverOpts.Capabilities == nil {
			serverOpts.Capabilities = &mcp.ServerCapabilities{}
		}
		if serverOpts.Capabilities.Extensions == nil {
			serverOpts.Capabilities.Extensions = map[string]any{}
		}
		serverOpts.Capabilities.Extensions[filesExtensionID] = map[string]any{}
	}

	publisher, err := skillsPublisher(ctx, cfg, deps, inv)
	if err != nil {
		return nil, err
	}
	if publisher != nil {
		serverOpts.Instructions = ""
		setCacheable := serverOpts.SetCacheable
		serverOpts.SetCacheable = func(ctx context.Context, req mcp.Request, c *mcp.Cacheable) {
			if setCacheable != nil {
				setCacheable(ctx, req, c)
			}
			switch req.(type) {
			case *mcp.ListResourcesRequest, *mcp.ReadResourceRequest:
				c.CacheScope = "private"
			}
		}
		if serverOpts.Capabilities == nil {
			serverOpts.Capabilities = &mcp.ServerCapabilities{}
		}
		publisher.DeclareCapability(serverOpts.Capabilities)
	}

	eventsPub, err := eventsPublisher(ctx, cfg, deps, inv)
	if err != nil {
		return nil, err
	}
	if eventsPub != nil {
		if serverOpts.Capabilities == nil {
			serverOpts.Capabilities = &mcp.ServerCapabilities{}
		}
		eventsPub.DeclareCapability(serverOpts.Capabilities)
	}

	ghServer := newServer(ctx, cfg.Version, cfg.Translator("SERVER_NAME", "github-mcp-server"), cfg.Translator("SERVER_TITLE", "GitHub MCP Server"), serverOpts)
	if publisher != nil {
		if err := publisher.Install(ghServer); err != nil {
			return nil, fmt.Errorf("install skills extension: %w", err)
		}
	}
	if eventsPub != nil {
		if err := eventsPub.Install(ghServer); err != nil {
			return nil, fmt.Errorf("install events extension: %w", err)
		}
	}

	if unrecognized := inv.UnrecognizedToolsets(); len(unrecognized) > 0 {
		cfg.Logger.Warn("Warning: unrecognized toolsets ignored", "toolsets", strings.Join(unrecognized, ", "))
	}

	// Register GitHub tools/resources/prompts from the inventory.
	toolHandlerMiddleware := cfg.ToolHandlerMiddleware
	if cfg.LogToolCalls {
		// Keep logging outermost so its duration and outcome include configured
		// middleware, which may short-circuit (for example during OAuth).
		toolHandlerMiddleware = append([]inventory.ToolHandlerMiddleware{ToolCallLoggingMiddleware()}, toolHandlerMiddleware...)
	}
	inv.RegisterAll(ctx, ghServer, deps, toolHandlerMiddleware...)

	// Add request middleware after registering tools so it wraps the protocol
	// adapter. Preflight and legacy typed calls then receive the same request
	// context as modern typed calls.
	// Middleware order matters: the error context wrapper is applied last so it
	// runs first and can observe errors from every inner middleware.
	ghServer.AddReceivingMiddleware(middleware...)
	ghServer.AddReceivingMiddleware(injectFeatureStateMiddleware(inv))
	ghServer.AddReceivingMiddleware(InjectDepsMiddleware(deps))
	ghServer.AddReceivingMiddleware(addGitHubAPIErrorToContext)

	// Register MCP App UI resources whenever the embedded UI assets are
	// available. The resources are static HTML referenced by tools' _meta.ui
	// block (the inventory strips that block for clients that do not support
	// MCP Apps), so registering them unconditionally is safe.
	// Registering here — rather than in the stdio bootstrap — ensures the
	// remote/HTTP server also serves them, fixing the "-32002 Resource not
	// found" error clients hit after the tool returns a ui:// URI.
	if UIAssetsAvailable() {
		RegisterUIResources(ghServer, cfg.ReadOnly)
	}

	return ghServer, nil
}

func injectFeatureStateMiddleware(inv *inventory.Inventory) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			return next(inv.WithFeatureState(ctx), method, req)
		}
	}
}

// ResolvedEnabledToolsets determines which toolsets should be enabled based on config.
// Returns nil for "use defaults", empty slice for "none", or explicit list.
func ResolvedEnabledToolsets(enabledToolsets []string, enabledTools []string) []string {
	if enabledToolsets != nil {
		return enabledToolsets
	}
	if len(enabledTools) > 0 {
		// When specific tools are requested but no toolsets, don't use default toolsets
		// This matches the original behavior: --tools=X alone registers only X
		return []string{}
	}

	// nil means "use defaults" in WithToolsets
	return nil
}

func addGitHubAPIErrorToContext(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (result mcp.Result, err error) {
		// Ensure the context is cleared of any previous errors
		// as context isn't propagated through middleware
		ctx = gherrors.ContextWithGitHubErrors(ctx)
		return next(ctx, method, req)
	}
}

// NewServer creates a new GitHub MCP server with the given version, server
// name, display title, and options. If name or title are empty the defaults
// "github-mcp-server" and "GitHub MCP Server" are used.
func NewServer(version, name, title string, opts *mcp.ServerOptions) *mcp.Server {
	return newServer(context.Background(), version, name, title, opts)
}

func newServer(ctx context.Context, version, name, title string, opts *mcp.ServerOptions) *mcp.Server {
	if opts == nil {
		opts = &mcp.ServerOptions{}
	}

	if name == "" {
		name = "github-mcp-server"
	}
	if title == "" {
		title = "GitHub MCP Server"
	}

	// Create a new MCP server
	s := mcp.NewServer(&mcp.Implementation{
		Name:    name,
		Title:   title,
		Version: version,
		Icons:   octicons.Resolve(ctx, octicons.Icons("mark-github")),
	}, opts)

	return s
}

func CompletionsHandler(getClient GetClientFn) func(ctx context.Context, req *mcp.CompleteRequest) (*mcp.CompleteResult, error) {
	return func(ctx context.Context, req *mcp.CompleteRequest) (*mcp.CompleteResult, error) {
		if req == nil || req.Params == nil || req.Params.Ref == nil {
			return nil, fmt.Errorf("missing required parameter: ref")
		}
		switch req.Params.Ref.Type {
		case "ref/resource":
			if strings.HasPrefix(req.Params.Ref.URI, "repo://") {
				return RepositoryResourceCompletionHandler(getClient)(ctx, req)
			}
			return nil, fmt.Errorf("unsupported resource URI: %s", req.Params.Ref.URI)
		case "ref/prompt":
			return &mcp.CompleteResult{
				Completion: mcp.CompletionResultDetails{Values: []string{}},
			}, nil
		default:
			return nil, fmt.Errorf("unsupported ref type: %s", req.Params.Ref.Type)
		}
	}
}

func MarshalledTextResult(v any) *mcp.CallToolResult {
	data, err := json.Marshal(v)
	if err != nil {
		return utils.NewToolResultErrorFromErr("failed to marshal text result to json", err)
	}

	return utils.NewToolResultText(string(data))
}
