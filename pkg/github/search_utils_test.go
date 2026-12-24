package github

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func Test_hasFilter(t *testing.T) {
	tests := []struct {
		name       string
		query      string
		filterType string
		expected   bool
	}{
		{
			name:       "query has is:issue filter",
			query:      "is:issue bug report",
			filterType: "is",
			expected:   true,
		},
		{
			name:       "query has repo: filter",
			query:      "repo:github/github-mcp-server critical bug",
			filterType: "repo",
			expected:   true,
		},
		{
			name:       "query has multiple is: filters",
			query:      "is:issue is:open bug",
			filterType: "is",
			expected:   true,
		},
		{
			name:       "query has filter at the beginning",
			query:      "is:issue some text",
			filterType: "is",
			expected:   true,
		},
		{
			name:       "query has filter in the middle",
			query:      "some text is:issue more text",
			filterType: "is",
			expected:   true,
		},
		{
			name:       "query has filter at the end",
			query:      "some text is:issue",
			filterType: "is",
			expected:   true,
		},
		{
			name:       "query does not have the filter",
			query:      "bug report critical",
			filterType: "is",
			expected:   false,
		},
		{
			name:       "query has similar text but not the filter",
			query:      "this issue is important",
			filterType: "is",
			expected:   false,
		},
		{
			name:       "empty query",
			query:      "",
			filterType: "is",
			expected:   false,
		},
		{
			name:       "query has label: filter but looking for is:",
			query:      "label:bug critical",
			filterType: "is",
			expected:   false,
		},
		{
			name:       "query has author: filter",
			query:      "author:octocat bug",
			filterType: "author",
			expected:   true,
		},
		{
			name:       "query with complex OR expression",
			query:      "repo:github/github-mcp-server is:issue (label:critical OR label:urgent)",
			filterType: "is",
			expected:   true,
		},
		{
			name:       "query with complex OR expression checking repo",
			query:      "repo:github/github-mcp-server is:issue (label:critical OR label:urgent)",
			filterType: "repo",
			expected:   true,
		},
		{
			name:       "filter in parentheses at start",
			query:      "(label:bug OR owner:bob) is:issue",
			filterType: "label",
			expected:   true,
		},
		{
			name:       "filter after opening parenthesis",
			query:      "is:issue (label:critical OR repo:test/test)",
			filterType: "label",
			expected:   true,
		},
		{
			name:       "negated filter is not a positive qualifier",
			query:      "bug -repo:github/docs",
			filterType: "repo",
			expected:   false,
		},
		{
			name:       "quoted filter-looking text is not a qualifier",
			query:      `"repo:github/docs" bug`,
			filterType: "repo",
			expected:   false,
		},
		{
			name:       "filter in quoted text after an opening parenthesis is ignored",
			query:      `("repo:github/docs" OR label:bug)`,
			filterType: "repo",
			expected:   false,
		},
		{
			name:       "case-insensitive filter after OR in parentheses",
			query:      "(label:bug OR Repo:github/docs)",
			filterType: "repo",
			expected:   true,
		},
		{
			name:       "hyphenated text before qualifier is not a boundary",
			query:      "bug-repo:github/docs",
			filterType: "repo",
			expected:   false,
		},
		{
			name:       "quoted qualifier value is still a qualifier",
			query:      `repo:"github/docs" bug`,
			filterType: "repo",
			expected:   true,
		},
		{
			name:       "empty quoted qualifier value does not hide a later qualifier",
			query:      `repo:"" repo:other/x`,
			filterType: "repo",
			expected:   true,
		},
		{
			name:       "escaped quote does not end a quoted phrase",
			query:      `"phrase with \" repo:github/docs" bug`,
			filterType: "repo",
			expected:   false,
		},
		{
			name:       "qualifier after escaped quote phrase is recognized",
			query:      `"phrase with \" repo:github/docs" repo:other/x`,
			filterType: "repo",
			expected:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := hasFilter(tt.query, tt.filterType)
			assert.Equal(t, tt.expected, result, "hasFilter(%q, %q) = %v, expected %v", tt.query, tt.filterType, result, tt.expected)
		})
	}
}

func Test_hasRepoFilter(t *testing.T) {
	tests := []struct {
		name     string
		query    string
		expected bool
	}{
		{
			name:     "query with repo: filter at beginning",
			query:    "repo:github/github-mcp-server is:issue",
			expected: true,
		},
		{
			name:     "query with repo: filter in middle",
			query:    "is:issue repo:octocat/Hello-World bug",
			expected: true,
		},
		{
			name:     "query with repo: filter at end",
			query:    "is:issue critical repo:owner/repo-name",
			expected: true,
		},
		{
			name:     "query with complex repo name",
			query:    "repo:microsoft/vscode-extension-samples bug",
			expected: true,
		},
		{
			name:     "query without repo: filter",
			query:    "is:issue bug critical",
			expected: false,
		},
		{
			name:     "query with malformed repo: filter (no slash)",
			query:    "repo:github bug",
			expected: true, // hasRepoFilter only checks for repo: prefix, not format
		},
		{
			name:     "empty query",
			query:    "",
			expected: false,
		},
		{
			name:     "query with multiple repo: filters",
			query:    "repo:github/first repo:octocat/second",
			expected: true,
		},
		{
			name:     "query with repo: in text but not as filter",
			query:    "this repo: is important",
			expected: false,
		},
		{
			name:     "query with complex OR expression",
			query:    "repo:github/github-mcp-server is:issue (label:critical OR label:urgent)",
			expected: true,
		},
		{
			name:     "negated repo filter does not count",
			query:    "bug -repo:github/docs",
			expected: false,
		},
		{
			name:     "quoted repo filter does not count",
			query:    `"repo:foo/bar" bug`,
			expected: false,
		},
		{
			name:     "case-insensitive repo filter matches",
			query:    "Repo:other/x bug",
			expected: true,
		},
		{
			name:     "uppercase repo filter matches",
			query:    "REPO:github/docs bug",
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := hasRepoFilter(tt.query)
			assert.Equal(t, tt.expected, result, "hasRepoFilter(%q) = %v, expected %v", tt.query, result, tt.expected)
		})
	}
}

func Test_hasSpecificFilter(t *testing.T) {
	tests := []struct {
		name        string
		query       string
		filterType  string
		filterValue string
		expected    bool
	}{
		{
			name:        "query has exact is:issue filter",
			query:       "is:issue bug report",
			filterType:  "is",
			filterValue: "issue",
			expected:    true,
		},
		{
			name:        "query has is:open but looking for is:issue",
			query:       "is:open bug report",
			filterType:  "is",
			filterValue: "issue",
			expected:    false,
		},
		{
			name:        "query has both is:issue and is:open, looking for is:issue",
			query:       "is:issue is:open bug",
			filterType:  "is",
			filterValue: "issue",
			expected:    true,
		},
		{
			name:        "query has both is:issue and is:open, looking for is:open",
			query:       "is:issue is:open bug",
			filterType:  "is",
			filterValue: "open",
			expected:    true,
		},
		{
			name:        "query has is:issue at the beginning",
			query:       "is:issue some text",
			filterType:  "is",
			filterValue: "issue",
			expected:    true,
		},
		{
			name:        "query has is:issue in the middle",
			query:       "some text is:issue more text",
			filterType:  "is",
			filterValue: "issue",
			expected:    true,
		},
		{
			name:        "query has is:issue at the end",
			query:       "some text is:issue",
			filterType:  "is",
			filterValue: "issue",
			expected:    true,
		},
		{
			name:        "query does not have is:issue",
			query:       "bug report critical",
			filterType:  "is",
			filterValue: "issue",
			expected:    false,
		},
		{
			name:        "query has similar text but not the exact filter",
			query:       "this issue is important",
			filterType:  "is",
			filterValue: "issue",
			expected:    false,
		},
		{
			name:        "empty query",
			query:       "",
			filterType:  "is",
			filterValue: "issue",
			expected:    false,
		},
		{
			name:        "partial match should not count",
			query:       "is:issues bug", // "issues" vs "issue"
			filterType:  "is",
			filterValue: "issue",
			expected:    false,
		},
		{
			name:        "complex query with parentheses",
			query:       "repo:github/github-mcp-server is:issue (label:critical OR label:urgent)",
			filterType:  "is",
			filterValue: "issue",
			expected:    true,
		},
		{
			name:        "filter:value in parentheses at start",
			query:       "(is:issue OR is:pr) label:bug",
			filterType:  "is",
			filterValue: "issue",
			expected:    true,
		},
		{
			name:        "filter:value after opening parenthesis",
			query:       "repo:test/repo (is:issue AND label:bug)",
			filterType:  "is",
			filterValue: "issue",
			expected:    true,
		},
		{
			name:        "quoted filter-looking text is not a qualifier",
			query:       `"is:issue" bug`,
			filterType:  "is",
			filterValue: "issue",
			expected:    false,
		},
		{
			name:        "negated filter is not a positive qualifier",
			query:       "bug -is:issue",
			filterType:  "is",
			filterValue: "issue",
			expected:    false,
		},
		{
			name:        "case-insensitive filter in OR group",
			query:       "(label:bug OR IS:ISSUE)",
			filterType:  "is",
			filterValue: "issue",
			expected:    true,
		},
		{
			name:        "quoted filter value is recognized",
			query:       `is:"issue" bug`,
			filterType:  "is",
			filterValue: "issue",
			expected:    true,
		},
		{
			name:        "filter with a longer value is not an exact match",
			query:       "is:issues bug",
			filterType:  "is",
			filterValue: "issue",
			expected:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := hasSpecificFilter(tt.query, tt.filterType, tt.filterValue)
			assert.Equal(t, tt.expected, result, "hasSpecificFilter(%q, %q, %q) = %v, expected %v", tt.query, tt.filterType, tt.filterValue, result, tt.expected)
		})
	}
}

func Test_prepareSearchArgsQualifierScoping(t *testing.T) {
	tests := []struct {
		name       string
		query      string
		targetType string
		expected   string
	}{
		{
			name:       "negated repo filter does not suppress repository scope",
			query:      "bug -repo:github/docs",
			targetType: "issue",
			expected:   "repo:github/github-mcp-server is:issue bug -repo:github/docs",
		},
		{
			name:       "quoted repo text does not suppress repository scope",
			query:      `"repo:foo/bar" bug`,
			targetType: "issue",
			expected:   `repo:github/github-mcp-server is:issue "repo:foo/bar" bug`,
		},
		{
			name:       "case-insensitive repo filter suppresses duplicate scope",
			query:      "Repo:other/x bug",
			targetType: "issue",
			expected:   "is:issue Repo:other/x bug",
		},
		{
			name:       "repo filter in OR group suppresses duplicate scope",
			query:      "bug (label:urgent OR repo:other/x)",
			targetType: "issue",
			expected:   "is:issue bug (label:urgent OR repo:other/x)",
		},
		{
			name:       "later repo filter is found after an empty quoted value",
			query:      `repo:"" repo:other/x bug`,
			targetType: "issue",
			expected:   `is:issue repo:"" repo:other/x bug`,
		},
		{
			name:       "quoted repo text with escaped quote still receives scope",
			query:      `"phrase with \" repo:other/x" bug`,
			targetType: "issue",
			expected:   `repo:github/github-mcp-server is:issue "phrase with \" repo:other/x" bug`,
		},
		{
			name:       "quoted is filter does not suppress issue type",
			query:      `"is:issue" bug`,
			targetType: "issue",
			expected:   `repo:github/github-mcp-server is:issue "is:issue" bug`,
		},
		{
			name:       "negated is filter does not suppress issue type",
			query:      "bug -is:issue",
			targetType: "issue",
			expected:   "repo:github/github-mcp-server is:issue bug -is:issue",
		},
		{
			name:       "negated repo filter does not suppress pull request scope",
			query:      "fix -repo:github/docs",
			targetType: "pr",
			expected:   "repo:github/github-mcp-server is:pr fix -repo:github/docs",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query, _, err := prepareSearchArgs(SearchIssuesInput{
				Query: tt.query,
				Owner: "github",
				Repo:  "github-mcp-server",
			}, tt.targetType, searchModeLexical)
			assert.NoError(t, err)
			assert.Equal(t, tt.expected, query)
		})
	}
}

func Test_hasTypeFilter(t *testing.T) {
	tests := []struct {
		name     string
		query    string
		expected bool
	}{
		{
			name:     "query with type:user filter at beginning",
			query:    "type:user location:seattle",
			expected: true,
		},
		{
			name:     "query with type:org filter in middle",
			query:    "location:california type:org followers:>100",
			expected: true,
		},
		{
			name:     "query with type:user filter at end",
			query:    "location:seattle followers:>50 type:user",
			expected: true,
		},
		{
			name:     "query without type: filter",
			query:    "location:seattle followers:>50",
			expected: false,
		},
		{
			name:     "empty query",
			query:    "",
			expected: false,
		},
		{
			name:     "query with type: in text but not as filter",
			query:    "this type: is important",
			expected: false,
		},
		{
			name:     "query with multiple type: filters",
			query:    "type:user type:org",
			expected: true,
		},
		{
			name:     "complex query with OR expression",
			query:    "type:user (location:seattle OR location:california)",
			expected: true,
		},
		{
			name:     "case-insensitive type filter",
			query:    "Type:ORG location:seattle",
			expected: true,
		},
		{
			name:     "negated type filter is not a positive qualifier",
			query:    "location:seattle -type:org",
			expected: false,
		},
		{
			name:     "quoted type filter-looking text is not a qualifier",
			query:    `"type:org" location:seattle`,
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := hasTypeFilter(tt.query)
			assert.Equal(t, tt.expected, result, "hasTypeFilter(%q) = %v, expected %v", tt.query, result, tt.expected)
		})
	}
}

func Test_prepareSearchArgs(t *testing.T) {
	tests := []struct {
		name          string
		input         SearchIssuesInput
		targetType    string
		mode          searchMode
		expectedQuery string
	}{
		{
			name: "negated repo qualifier preserves owner/repo scoping",
			input: SearchIssuesInput{
				Query: "bug -repo:github/docs",
				Owner: "github",
				Repo:  "github-mcp-server",
			},
			targetType:    "issue",
			mode:          searchModeLexical,
			expectedQuery: "repo:github/github-mcp-server is:issue bug -repo:github/docs",
		},
		{
			name: "quoted repo qualifier preserves owner/repo scoping",
			input: SearchIssuesInput{
				Query: `"repo:foo/bar" bug`,
				Owner: "github",
				Repo:  "github-mcp-server",
			},
			targetType:    "issue",
			mode:          searchModeLexical,
			expectedQuery: `repo:github/github-mcp-server is:issue "repo:foo/bar" bug`,
		},
		{
			name: "quoted is:issue qualifier still adds is:issue",
			input: SearchIssuesInput{
				Query: `"is:issue" bug`,
				Owner: "github",
				Repo:  "github-mcp-server",
			},
			targetType:    "issue",
			mode:          searchModeLexical,
			expectedQuery: `repo:github/github-mcp-server is:issue "is:issue" bug`,
		},
		{
			name: "case-insensitive repo qualifier prevents duplicate scoping",
			input: SearchIssuesInput{
				Query: "Repo:other/x bug",
				Owner: "github",
				Repo:  "github-mcp-server",
			},
			targetType:    "issue",
			mode:          searchModeLexical,
			expectedQuery: "is:issue Repo:other/x bug",
		},
		{
			name: "case-insensitive is:issue qualifier prevents duplicate type",
			input: SearchIssuesInput{
				Query: "IS:ISSUE bug",
				Owner: "github",
				Repo:  "github-mcp-server",
			},
			targetType:    "issue",
			mode:          searchModeLexical,
			expectedQuery: "repo:github/github-mcp-server IS:ISSUE bug",
		},
		{
			name: "escaped quote before quoted repo qualifier preserves owner/repo scoping",
			input: SearchIssuesInput{
				Query: `\" "foo repo:other/x" bug`,
				Owner: "github",
				Repo:  "github-mcp-server",
			},
			targetType:    "issue",
			mode:          searchModeLexical,
			expectedQuery: `repo:github/github-mcp-server is:issue \" "foo repo:other/x" bug`,
		},
		{
			name: "escaped quote before unquoted repo qualifier preserves existing repo qualifier",
			input: SearchIssuesInput{
				Query: `\" repo:other/x "`,
				Owner: "github",
				Repo:  "github-mcp-server",
			},
			targetType:    "issue",
			mode:          searchModeLexical,
			expectedQuery: `is:issue \" repo:other/x "`,
		},
		{
			name: "semantic mode keeps quoted repo qualifier inert",
			input: SearchIssuesInput{
				Query: `"repo:foo/bar" "sticky sidebar"`,
				Owner: "github",
				Repo:  "github-mcp-server",
			},
			targetType:    "issue",
			mode:          searchModeSemantic,
			expectedQuery: `repo:github/github-mcp-server is:issue "repo:foo/bar" sticky sidebar`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query, _, err := prepareSearchArgs(tt.input, tt.targetType, tt.mode)
			assert.NoError(t, err)
			assert.Equal(t, tt.expectedQuery, query)
		})
	}
}
