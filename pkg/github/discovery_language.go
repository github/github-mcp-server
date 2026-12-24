package github

import (
	"context"
	"maps"
	"sync"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var discoveryLanguages = []string{"en", "es", "fr"}

func discoveryLanguageMiddleware(defaultLanguage string, implementation *mcp.Implementation) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, req)
			if err != nil {
				return result, err
			}
			preference := mcp.AcceptLanguage(req)
			if preference == "" {
				return result, nil
			}
			language := mcp.NegotiateLanguage(preference, discoveryLanguages, defaultLanguage)
			switch response := result.(type) {
			case *mcp.InitializeResult:
				result = localizeDiscoveryInitialize(response, language)
			case *mcp.ListToolsResult:
				result = localizeDiscoveryTools(response, language, defaultLanguage)
			case *mcp.DiscoverResult:
				copyResult := *response
				result = &copyResult
			default:
				return result, nil
			}

			meta := maps.Clone(result.GetMeta())
			if meta == nil {
				meta = mcp.Meta{}
			}
			version, _ := req.GetParams().GetMeta()[mcp.MetaKeyProtocolVersion].(string)
			if method == inventory.MCPMethodDiscover || inventory.ProtocolEraForVersion(version) == inventory.ProtocolEraModern {
				// The stateless SDK fills in serverInfo only when it is absent.
				if _, exists := meta[mcp.MetaKeyServerInfo]; !exists {
					info := *implementation
					info.Description = discoveryServerDescription(language)
					meta[mcp.MetaKeyServerInfo] = &info
				}
			}
			result.SetMeta(meta)
			mcp.SetContentLanguage(result, language)
			return result, nil
		}
	}
}

type discoveryToolTitles struct {
	title           string
	annotationTitle string
}

// Build once from the same definitions used for inventory registration, so
// catalog keys need not match tool names (including consolidated tools).
var discoveryTitleCatalog = sync.OnceValue(func() map[string]map[string]discoveryToolTitles {
	catalog := make(map[string]map[string]discoveryToolTitles, len(discoveryLanguages))
	for _, language := range discoveryLanguages {
		t := translations.WithToolTitleLanguage(translations.NullTranslationHelper, language, true)
		tools := AllTools(t)
		titles := make(map[string]discoveryToolTitles, len(tools))
		for _, tool := range tools {
			entry := discoveryToolTitles{title: tool.Tool.Title}
			if tool.Tool.Annotations != nil {
				entry.annotationTitle = tool.Tool.Annotations.Title
			}
			titles[tool.Tool.Name] = entry
		}
		catalog[language] = titles
	}
	return catalog
})

func localizeDiscoveryTools(list *mcp.ListToolsResult, language, defaultLanguage string) *mcp.ListToolsResult {
	catalog := discoveryTitleCatalog()
	localized := *list
	if language == defaultLanguage || list.Tools == nil {
		return &localized
	}
	localized.Tools = make([]*mcp.Tool, len(list.Tools))
	for i, tool := range list.Tools {
		localized.Tools[i] = tool
		titles := catalog[language][tool.Name]
		defaults := catalog[defaultLanguage][tool.Name]
		if titles == defaults {
			continue
		}
		copyTool := *tool
		if tool.Title != "" && tool.Title == defaults.title && titles.title != "" {
			copyTool.Title = titles.title
		}
		if tool.Annotations != nil && tool.Annotations.Title != "" && tool.Annotations.Title == defaults.annotationTitle && titles.annotationTitle != "" {
			annotations := *tool.Annotations
			annotations.Title = titles.annotationTitle
			copyTool.Annotations = &annotations
		}
		localized.Tools[i] = &copyTool
	}
	return &localized
}

func localizeDiscoveryInitialize(result *mcp.InitializeResult, language string) *mcp.InitializeResult {
	localized := *result
	if result.ServerInfo != nil {
		info := *result.ServerInfo
		info.Description = discoveryServerDescription(language)
		localized.ServerInfo = &info
	}
	return &localized
}

const serverDescription = "Use GitHub tools to work with repositories, issues, pull requests, and more."

func discoveryServerDescription(language string) string {
	switch language {
	case "es":
		return "Usa las herramientas de GitHub para trabajar con repositorios, issues, pull requests y más."
	case "fr":
		return "Utilisez les outils GitHub pour travailler avec des dépôts, des issues, des pull requests et plus encore."
	default:
		return serverDescription
	}
}
