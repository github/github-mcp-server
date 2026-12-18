package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	ghErrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// stripQuotedSpans replaces double-quoted spans with empty quotes so qualifiers
// inside quoted search phrases are ignored while qualifier:"value" retains a
// non-whitespace value token. Escaped characters (including \") are skipped
// both outside and inside quotes.
func stripQuotedSpans(query string) string {
	var b strings.Builder
	b.Grow(len(query))

	inQuote := false
	for i := 0; i < len(query); i++ {
		if query[i] == '\\' && i+1 < len(query) {
			if !inQuote {
				b.WriteByte(query[i])
				b.WriteByte(query[i+1])
			}
			i++
			continue
		}
		if query[i] == '"' {
			if !inQuote {
				b.WriteString(`""`)
			}
			inQuote = !inQuote
			continue
		}
		if !inQuote {
			b.WriteByte(query[i])
		}
	}
	return b.String()
}

func hasFilter(query, filterType string) bool {
	// Match filter at start of string, after whitespace, or after '('; case-insensitive.
	// Negated qualifiers (e.g. -repo:...) and quoted phrases (e.g. "repo:...") do not count.
	pattern := fmt.Sprintf(`(?i)(?:^|\s|\()%s:\S+`, regexp.QuoteMeta(filterType))
	matched, _ := regexp.MatchString(pattern, stripQuotedSpans(query))
	return matched
}

func hasSpecificFilter(query, filterType, filterValue string) bool {
	// Match specific filter:value at start, after whitespace, or after '(',
	// ending at end of string, whitespace, or ')'; case-insensitive.
	pattern := fmt.Sprintf(`(?i)(?:^|\s|\()%s:%s(?:$|\s|\))`, regexp.QuoteMeta(filterType), regexp.QuoteMeta(filterValue))
	matched, _ := regexp.MatchString(pattern, stripQuotedSpans(query))
	return matched
}

func hasRepoFilter(query string) bool {
	return hasFilter(query, "repo")
}

func hasTypeFilter(query string) bool {
	return hasFilter(query, "type")
}

// searchPostProcessFn is invoked after a successful search response, before
// the call result is returned. It may attach additional metadata (such as IFC
// labels) to the call result based on the search payload.
type searchPostProcessFn func(ctx context.Context, result *github.IssuesSearchResult, callResult *mcp.CallToolResult)

type searchConfig struct {
	postProcess searchPostProcessFn
	// fields, when non-empty, restricts each result item to the requested
	// subset of fields. fieldsTool and fieldsDeps identify the calling tool and
	// its dependencies so fields telemetry can be recorded.
	fields     []string
	fieldsTool string
	fieldsDeps ToolDependencies
}

type SearchIssuesInput struct {
	Query   string   `json:"query"`
	Owner   string   `json:"owner,omitempty"`
	Repo    string   `json:"repo,omitempty"`
	Sort    string   `json:"sort,omitempty"`
	Order   string   `json:"order,omitempty"`
	Fields  []string `json:"fields,omitempty"`
	Page    *int     `json:"page,omitempty"`
	PerPage *int     `json:"perPage,omitempty"`
}

type searchOption func(*searchConfig)

// withSearchPostProcess registers a callback invoked after a successful search
// response. The callback may mutate the call result (e.g. to attach _meta.ifc).
func withSearchPostProcess(fn searchPostProcessFn) searchOption {
	return func(c *searchConfig) { c.postProcess = fn }
}

// withFieldsFiltering enables the optional `fields` response filtering for a
// search tool. When fields is non-empty, each result item is reduced to the
// requested subset while the total_count / incomplete_results wrapper is
// preserved. tool and deps identify the caller so fields telemetry (adoption and
// realized savings) can be recorded.
func withFieldsFiltering(deps ToolDependencies, tool string, fields []string) searchOption {
	return func(c *searchConfig) {
		c.fieldsDeps = deps
		c.fieldsTool = tool
		c.fields = fields
	}
}

// searchMode selects the engine used to run a search. It maps to the endpoint's
// search_type parameter.
type searchMode int

const (
	// searchModeLexical is the API default, so search_type can be omitted.
	searchModeLexical searchMode = iota
	searchModeSemantic
)

// prepareSearchArgs resolves the search query string and REST search options from the tool args,
// applying the standard is:<type> / repo:<owner>/<repo> munging shared by search_issues and
// search_pull_requests.
func prepareSearchArgs(input SearchIssuesInput, targetType string, mode searchMode) (string, *github.SearchOptions, error) {
	query := input.Query
	if query == "" {
		return "", nil, fmt.Errorf("missing required parameter: query")
	}

	if !hasSpecificFilter(query, "is", targetType) {
		query = fmt.Sprintf("is:%s %s", targetType, query)
	}

	if input.Owner != "" && input.Repo != "" && !hasRepoFilter(query) {
		query = fmt.Sprintf("repo:%s/%s %s", input.Owner, input.Repo, query)
	}

	pagination := PaginationParams{Page: 1, PerPage: 30}
	if input.Page != nil {
		pagination.Page = *input.Page
	}
	if input.PerPage != nil {
		pagination.PerPage = *input.PerPage
	}

	opts := &github.SearchOptions{
		Sort:    input.Sort,
		Order:   input.Order,
		Page:    pagination.Page,
		PerPage: pagination.PerPage,
	}

	// field.<name>:<value> qualifiers require the advanced search API.
	if strings.Contains(query, "field.") {
		opts.AdvancedSearch = new(true)
	}

	// Lexical is the API default, so it leaves search_type unset.
	if mode == searchModeSemantic {
		query = applySemanticSearch(query, opts)
	}

	return query, opts, nil
}

var (
	// qualifierPrefixPattern matches a qualifier key immediately preceding an opening quote,
	// e.g. label:"needs triage".
	qualifierPrefixPattern = regexp.MustCompile(`[-\w.]+:$`)
	// qualifierTokenPattern matches a qualifier-like token inside a quoted phrase,
	// e.g. "repo:foo/bar", so stripFreeTextQuotes keeps it quoted and inert.
	qualifierTokenPattern = regexp.MustCompile(`(?:^|\s|\()-?[-\w.]+:\S+`)
)

// findClosingQuote returns the index of the next unescaped '"' starting at start,
// or -1 if no closing quote exists.
func findClosingQuote(s string, start int) int {
	for i := start; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == '"' {
			return i
		}
	}
	return -1
}

// stripFreeTextQuotes removes quotes around free text while preserving them
// around qualifier values (which delimit values containing spaces) and around
// quoted phrases that contain qualifier-like tokens (so they remain inert).
func stripFreeTextQuotes(query string) string {
	var b strings.Builder
	b.Grow(len(query))

	for i := 0; i < len(query); i++ {
		if query[i] == '\\' && i+1 < len(query) {
			b.WriteByte(query[i])
			b.WriteByte(query[i+1])
			i++
			continue
		}
		if query[i] != '"' {
			b.WriteByte(query[i])
			continue
		}

		end := findClosingQuote(query, i+1)
		if end == -1 {
			// Unmatched quote: drop it as free-text punctuation.
			continue
		}

		inner := query[i+1 : end]
		if qualifierPrefixPattern.MatchString(b.String()) || qualifierTokenPattern.MatchString(inner) {
			b.WriteByte('"')
			b.WriteString(inner)
			b.WriteByte('"')
		} else {
			b.WriteString(inner)
		}
		i = end
	}
	return b.String()
}

// applySemanticSearch switches the request to the semantic index.
func applySemanticSearch(query string, opts *github.SearchOptions) string {
	opts.SearchType = "semantic"
	return stripFreeTextQuotes(query)
}

func searchHandler(
	ctx context.Context,
	getClient GetClientFn,
	input SearchIssuesInput,
	targetType string,
	errorPrefix string,
	options ...searchOption,
) (*mcp.CallToolResult, SearchIssuesResponse, error) {
	var output SearchIssuesResponse
	cfg := searchConfig{}
	for _, opt := range options {
		opt(&cfg)
	}
	query, opts, err := prepareSearchArgs(input, targetType, searchModeLexical)
	if err != nil {
		return utils.NewToolResultError(err.Error()), output, nil
	}

	client, err := getClient(ctx)
	if err != nil {
		return utils.NewToolResultErrorFromErr(errorPrefix+": failed to get GitHub client", err), output, nil
	}
	result, resp, err := client.Search.Issues(ctx, query, opts)
	if err != nil {
		return utils.NewToolResultErrorFromErr(errorPrefix, err), output, nil
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return utils.NewToolResultErrorFromErr(errorPrefix+": failed to read response body", err), output, nil
		}
		return ghErrors.NewGitHubAPIStatusErrorResponse(ctx, errorPrefix, resp, body), output, nil
	}

	// result.Issues are raw *github.Issue objects marshaled directly below rather than through
	// a convertToMinimal* helper (see minimal_types.go), so Title/Body must be sanitized here.
	for _, iss := range result.Issues {
		sanitizeIssueTitleAndBody(iss)
	}

	filtered := false
	var payload any = result
	if len(cfg.fields) > 0 {
		filteredItems, err := filterEachField(result.Issues, cfg.fields)
		if err != nil {
			return utils.NewToolResultErrorFromErr(errorPrefix+": failed to filter results", err), output, nil
		}
		payload = map[string]any{
			"total_count":        result.Total,
			"incomplete_results": result.IncompleteResults,
			"items":              filteredItems,
		}
		filtered = true
	}

	r, err := json.Marshal(payload)
	if err != nil {
		return utils.NewToolResultErrorFromErr(errorPrefix+": failed to marshal response", err), output, nil
	}

	if cfg.fieldsTool != "" {
		recordFieldsUsageFor(ctx, cfg.fieldsDeps, cfg.fieldsTool, result, filtered, len(r))
	}

	callResult := utils.NewToolResultText(string(r))
	if cfg.postProcess != nil {
		cfg.postProcess(ctx, result, callResult)
	}
	output = SearchIssuesResponse{
		Total:             result.Total,
		IncompleteResults: result.IncompleteResults,
		Items:             make([]SearchIssueResult, 0, len(result.Issues)),
	}
	for _, issue := range result.Issues {
		output.Items = append(output.Items, SearchIssueResult{Issue: issue})
	}
	return callResult, output, nil
}
