package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRepositoryResourceCompletionHandler(t *testing.T) {
	tests := []struct {
		name     string
		request  *mcp.CompleteRequest
		expected *mcp.CompleteResult
		wantErr  bool
	}{
		{
			name: "prompt completion request",
			request: &mcp.CompleteRequest{
				Params: &mcp.CompleteParams{
					Ref: &mcp.CompleteReference{
						Type: "ref/prompt",
					},
				},
			},
			expected: &mcp.CompleteResult{
				Completion: mcp.CompletionResultDetails{Values: []string{}},
			},
			wantErr: false,
		},
		{
			name: "invalid ref type",
			request: &mcp.CompleteRequest{
				Params: &mcp.CompleteParams{
					Ref: &mcp.CompleteReference{
						Type: "invalid-ref",
					},
				},
			},
			expected: &mcp.CompleteResult{
				Completion: mcp.CompletionResultDetails{Values: []string{}},
			},
			wantErr: false,
		},
		{
			name: "unknown argument",
			request: &mcp.CompleteRequest{
				Params: &mcp.CompleteParams{
					Ref: &mcp.CompleteReference{
						Type: "ref/resource",
					},
					Context: &mcp.CompleteContext{},
					Argument: mcp.CompleteParamsArgument{
						Name:  "unknown_arg",
						Value: "test",
					},
				},
			},
			expected: nil,
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			getClient := func(_ context.Context) (*github.Client, error) {
				assert.Equal(t, "ref/resource", tt.request.Params.Ref.Type, "non-resource completions must not fetch a client")
				return &github.Client{}, nil
			}

			handler := RepositoryResourceCompletionHandler(getClient)
			result, err := handler(t.Context(), tt.request)

			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.expected, result)
			if !tt.wantErr {
				require.NotNil(t, result)
				data, err := json.Marshal(result)
				require.NoError(t, err)
				assert.JSONEq(t, `{"completion":{"values":[]}}`, string(data))
			}
		})
	}
}

func TestRepositoryResourceCompletionHandler_EmptyResults(t *testing.T) {
	const argumentName = "owner"
	originalResolver := RepositoryResourceArgumentResolvers[argumentName]
	RepositoryResourceArgumentResolvers[argumentName] = func(context.Context, *github.Client, map[string]string, string) ([]string, error) {
		return nil, nil
	}
	t.Cleanup(func() {
		RepositoryResourceArgumentResolvers[argumentName] = originalResolver
	})

	handler := RepositoryResourceCompletionHandler(func(context.Context) (*github.Client, error) {
		return &github.Client{}, nil
	})
	result, err := handler(t.Context(), &mcp.CompleteRequest{
		Params: &mcp.CompleteParams{
			Ref:      &mcp.CompleteReference{Type: "ref/resource"},
			Argument: mcp.CompleteParamsArgument{Name: argumentName},
		},
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, []string{}, result.Completion.Values)
	assert.Equal(t, 0, result.Completion.Total)
	data, err := json.Marshal(result)
	require.NoError(t, err)
	assert.JSONEq(t, `{"completion":{"values":[]}}`, string(data))
}

func TestRepositoryResourceCompletionHandler_GetClientError(t *testing.T) {
	getClient := func(_ context.Context) (*github.Client, error) {
		return nil, errors.New("client error")
	}

	handler := RepositoryResourceCompletionHandler(getClient)
	request := &mcp.CompleteRequest{
		Params: &mcp.CompleteParams{
			Ref: &mcp.CompleteReference{
				Type: "ref/resource",
			},
			Context: &mcp.CompleteContext{
				Arguments: map[string]string{
					"owner": "test",
				},
			},
			Argument: mcp.CompleteParamsArgument{
				Name:  "owner",
				Value: "test",
			},
		},
	}

	result, err := handler(t.Context(), request)
	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "client error")
}

// Test the logical behavior of complete functions with missing dependencies
func TestCompleteRepo_MissingOwner(t *testing.T) {
	ctx := t.Context()
	resolved := map[string]string{} // No owner
	argValue := "test"

	result, err := completeRepo(ctx, nil, resolved, argValue)
	require.Error(t, err)
	assert.Nil(t, result) // Should return nil slice when owner is missing
}

func TestCompleteBranch_MissingDependencies(t *testing.T) {
	ctx := t.Context()

	// Test missing owner
	resolved := map[string]string{"repo": "testrepo"}
	result, err := completeBranch(ctx, nil, resolved, "main")
	require.Error(t, err)
	assert.Nil(t, result) // Returns nil slice when dependencies are missing

	// Test missing repo
	resolved = map[string]string{"owner": "testowner"}
	result, err = completeBranch(ctx, nil, resolved, "main")
	require.Error(t, err)
	assert.Nil(t, result) // Returns nil slice when dependencies are missing
}

func TestCompleteSHA_MissingDependencies(t *testing.T) {
	ctx := t.Context()

	// Test missing owner
	resolved := map[string]string{"repo": "testrepo"}
	result, err := completeSHA(ctx, nil, resolved, "abc123")
	require.Error(t, err)
	assert.Nil(t, result) // Returns nil slice when dependencies are missing

	// Test missing repo
	resolved = map[string]string{"owner": "testowner"}
	result, err = completeSHA(ctx, nil, resolved, "abc123")
	require.Error(t, err)
	assert.Nil(t, result) // Returns nil slice when dependencies are missing
}

func TestCompleteTag_MissingDependencies(t *testing.T) {
	ctx := t.Context()

	// Test missing owner
	resolved := map[string]string{"repo": "testrepo"}
	result, err := completeTag(ctx, nil, resolved, "v1.0")
	require.Error(t, err)
	assert.Nil(t, result) // completeTag returns nil for missing dependencies

	// Test missing repo
	resolved = map[string]string{"owner": "testowner"}
	result, err = completeTag(ctx, nil, resolved, "v1.0")
	require.Error(t, err)
	assert.Nil(t, result)
}

func TestCompletePRNumber_MissingDependencies(t *testing.T) {
	ctx := t.Context()

	// Test missing owner
	resolved := map[string]string{"repo": "testrepo"}
	result, err := completePRNumber(ctx, nil, resolved, "1")
	require.Error(t, err)
	assert.Nil(t, result) // Returns nil slice when dependencies are missing

	// Test missing repo
	resolved = map[string]string{"owner": "testowner"}
	result, err = completePRNumber(ctx, nil, resolved, "1")
	require.Error(t, err)
	assert.Nil(t, result) // Returns nil slice when dependencies are missing
}

func TestCompletePath_MissingDependencies(t *testing.T) {
	ctx := t.Context()

	// Test missing owner
	resolved := map[string]string{"repo": "testrepo"}
	result, err := completePath(ctx, nil, resolved, "src/")
	require.Error(t, err)
	assert.Nil(t, result) // completePath returns nil for missing dependencies

	// Test missing repo
	resolved = map[string]string{"owner": "testowner"}
	result, err = completePath(ctx, nil, resolved, "src/")
	require.Error(t, err)
	assert.Nil(t, result)
}

func TestCompletePath_RefSelection(t *testing.T) {
	// Test the logic for selecting the ref (branch, sha, tag, or HEAD)
	// We test this by verifying the function handles different ref combinations
	// without making API calls (since we can't mock them easily)

	ctx := t.Context()

	// Test that the function returns nil when dependencies are missing
	resolved := map[string]string{
		"owner": "",
		"repo":  "",
	}
	result, err := completePath(ctx, nil, resolved, "src/")
	require.Error(t, err)
	assert.Nil(t, result)

	// When owner is present but repo is missing
	resolved = map[string]string{
		"owner": "testowner",
		"repo":  "",
	}
	result, err = completePath(ctx, nil, resolved, "src/")
	require.Error(t, err)
	assert.Nil(t, result)
}

func TestCompletePath_RequestsTreeForResolvedRef(t *testing.T) {
	tests := []struct {
		name         string
		resolved     map[string]string
		expectedTree string
	}{
		{
			name:         "branch",
			resolved:     map[string]string{"branch": "main"},
			expectedTree: "main",
		},
		{
			name:         "sha",
			resolved:     map[string]string{"sha": "abc123"},
			expectedTree: "abc123",
		},
		{
			name:         "tag",
			resolved:     map[string]string{"tag": "v1.0.0"},
			expectedTree: "v1.0.0",
		},
		{
			name:         "pull request head",
			resolved:     map[string]string{"prNumber": "42"},
			expectedTree: "refs/pull/42/head",
		},
		{
			name:         "default branch",
			resolved:     map[string]string{},
			expectedTree: "HEAD",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requestedTrees []string
			client := mustNewGHClient(t, NewMockedHTTPClient(func(handlers map[string]http.HandlerFunc) {
				handlers[""] = func(w http.ResponseWriter, r *http.Request) {
					tree, ok := strings.CutPrefix(r.URL.Path, "/repos/owner/repo/git/trees/")
					if !ok {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					requestedTrees = append(requestedTrees, tree)
					mockResponse(t, http.StatusOK, &github.Tree{
						Entries: []*github.TreeEntry{{Path: new("README.md"), Type: new("blob")}},
					})(w, r)
				}
			}))

			resolved := map[string]string{"owner": "owner", "repo": "repo"}
			maps.Copy(resolved, tt.resolved)

			values, err := completePath(t.Context(), client, resolved, "")
			require.NoError(t, err)
			assert.Equal(t, []string{tt.expectedTree}, requestedTrees)
			assert.Equal(t, []string{"README.md"}, values)
		})
	}
}

func TestCompletePath_InvalidPRNumber(t *testing.T) {
	client := mustNewGHClient(t, NewMockedHTTPClient(func(handlers map[string]http.HandlerFunc) {
		handlers[""] = func(_ http.ResponseWriter, r *http.Request) {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))

	values, err := completePath(t.Context(), client, map[string]string{
		"owner":    "owner",
		"repo":     "repo",
		"prNumber": "42/../../main",
	}, "")
	require.Error(t, err)
	assert.Nil(t, values)
}

func TestRepositoryResourceArgumentResolvers_Existence(t *testing.T) {
	// Test that all expected resolvers are present
	expectedResolvers := []string{
		"owner", "repo", "branch", "sha", "tag", "prNumber", "path",
	}

	for _, resolver := range expectedResolvers {
		t.Run(fmt.Sprintf("resolver_%s_exists", resolver), func(t *testing.T) {
			_, exists := RepositoryResourceArgumentResolvers[resolver]
			assert.True(t, exists, "Resolver %s should exist", resolver)
		})
	}

	// Verify the total count
	assert.Len(t, RepositoryResourceArgumentResolvers, len(expectedResolvers))
}

func TestRepositoryResourceCompletionHandler_MaxResults(t *testing.T) {
	// Test that results are limited to 100 items
	getClient := func(_ context.Context) (*github.Client, error) {
		return &github.Client{}, nil
	}

	handler := RepositoryResourceCompletionHandler(getClient)

	// Mock a resolver that returns more than 100 results
	originalResolver := RepositoryResourceArgumentResolvers["owner"]
	RepositoryResourceArgumentResolvers["owner"] = func(_ context.Context, _ *github.Client, _ map[string]string, _ string) ([]string, error) {
		// Return 150 results
		results := make([]string, 150)
		for i := range 150 {
			results[i] = fmt.Sprintf("user%d", i)
		}
		return results, nil
	}

	request := &mcp.CompleteRequest{
		Params: &mcp.CompleteParams{
			Ref: &mcp.CompleteReference{
				Type: "ref/resource",
			},
			Context: &mcp.CompleteContext{
				Arguments: map[string]string{
					"owner": "test",
				},
			},
			Argument: mcp.CompleteParamsArgument{
				Name:  "owner",
				Value: "test",
			},
		},
	}

	result, err := handler(t.Context(), request)
	require.NoError(t, err)
	assert.NotNil(t, result)
	assert.LessOrEqual(t, len(result.Completion.Values), 100)
	assert.True(t, result.Completion.HasMore)

	// Restore original resolver
	RepositoryResourceArgumentResolvers["owner"] = originalResolver
}

func TestRepositoryResourceCompletionHandler_WithContext(t *testing.T) {
	// Test that the handler properly passes resolved context arguments
	getClient := func(_ context.Context) (*github.Client, error) {
		return &github.Client{}, nil
	}

	handler := RepositoryResourceCompletionHandler(getClient)

	// Mock a resolver that just returns the resolved arguments for testing
	originalResolver := RepositoryResourceArgumentResolvers["repo"]
	RepositoryResourceArgumentResolvers["repo"] = func(_ context.Context, _ *github.Client, resolved map[string]string, _ string) ([]string, error) {
		if owner, exists := resolved["owner"]; exists {
			return []string{fmt.Sprintf("repo-for-%s", owner)}, nil
		}
		return []string{}, nil
	}

	request := &mcp.CompleteRequest{
		Params: &mcp.CompleteParams{
			Ref: &mcp.CompleteReference{
				Type: "ref/resource",
			},
			Argument: mcp.CompleteParamsArgument{
				Name:  "repo",
				Value: "test",
			},
			Context: &mcp.CompleteContext{
				Arguments: map[string]string{
					"owner": "testowner",
				},
			},
		},
	}

	result, err := handler(t.Context(), request)
	require.NoError(t, err)
	assert.NotNil(t, result)
	assert.Contains(t, result.Completion.Values, "repo-for-testowner")

	// Restore original resolver
	RepositoryResourceArgumentResolvers["repo"] = originalResolver
}

func TestRepositoryResourceCompletionHandler_NilContext(t *testing.T) {
	// Test that the handler handles nil context gracefully
	getClient := func(_ context.Context) (*github.Client, error) {
		return &github.Client{}, nil
	}

	handler := RepositoryResourceCompletionHandler(getClient)

	// Mock a resolver that checks for empty resolved map
	originalResolver := RepositoryResourceArgumentResolvers["repo"]
	RepositoryResourceArgumentResolvers["repo"] = func(_ context.Context, _ *github.Client, resolved map[string]string, _ string) ([]string, error) {
		assert.NotNil(t, resolved, "Resolved map should never be nil")
		return []string{"test-repo"}, nil
	}

	request := &mcp.CompleteRequest{
		Params: &mcp.CompleteParams{
			Ref: &mcp.CompleteReference{
				Type: "ref/resource",
			},
			Argument: mcp.CompleteParamsArgument{
				Name:  "repo",
				Value: "test",
			},
			// Context is not set, so it should default to empty map
			Context: &mcp.CompleteContext{
				Arguments: map[string]string{},
			},
		},
	}

	result, err := handler(t.Context(), request)
	require.NoError(t, err)
	assert.NotNil(t, result)

	// Restore original resolver
	RepositoryResourceArgumentResolvers["repo"] = originalResolver
}

// paginatedNames serves names one page at a time the way the GitHub list
// endpoints do: 30 per page unless per_page is set, with a Link header that
// points at the next page. Each request's query string is recorded.
func paginatedNames(t *testing.T, names []string, toBody func([]string) any, queries *[]string) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		*queries = append(*queries, r.URL.RawQuery)
		perPage, page := 30, 1
		if v := r.URL.Query().Get("per_page"); v != "" {
			perPage, _ = strconv.Atoi(v)
		}
		if v := r.URL.Query().Get("page"); v != "" {
			page, _ = strconv.Atoi(v)
		}
		start := min((page-1)*perPage, len(names))
		end := min(start+perPage, len(names))
		if end < len(names) {
			w.Header().Set("Link", fmt.Sprintf(`<https://api.github.com%s?per_page=%d&page=%d>; rel="next"`, r.URL.Path, perPage, page+1))
		}
		mockResponse(t, http.StatusOK, toBody(names[start:end]))(w, r)
	}
}

func numberedNames(prefix string, n int) []string {
	names := make([]string, n)
	for i := range n {
		names[i] = fmt.Sprintf("%s%03d", prefix, i+1)
	}
	return names
}

func branchesBody(names []string) any {
	branches := make([]*github.Branch, len(names))
	for i, name := range names {
		branches[i] = &github.Branch{Name: new(name)}
	}
	return branches
}

func tagsBody(names []string) any {
	tags := make([]*github.RepositoryTag, len(names))
	for i, name := range names {
		tags[i] = &github.RepositoryTag{Name: new(name)}
	}
	return tags
}

func TestCompleteBranch_ReadsPastFirstPage(t *testing.T) {
	var queries []string
	names := numberedNames("branch-", 31)
	client := mustNewGHClient(t, NewMockedHTTPClient(
		WithRequestMatchHandler(GetReposBranchesByOwnerByRepo, paginatedNames(t, names, branchesBody, &queries)),
	))

	values, err := completeBranch(t.Context(), client, map[string]string{"owner": "owner", "repo": "repo"}, "")
	require.NoError(t, err)
	assert.Equal(t, names, values)
	assert.Contains(t, values, "branch-031")
}

func TestCompleteTag_ReadsSecondPage(t *testing.T) {
	var queries []string
	names := numberedNames("v1.0.", 130)
	names[119] = "v2.0.0"
	client := mustNewGHClient(t, NewMockedHTTPClient(
		WithRequestMatchHandler(GetReposTagsByOwnerByRepo, paginatedNames(t, names, tagsBody, &queries)),
	))

	values, err := completeTag(t.Context(), client, map[string]string{"owner": "owner", "repo": "repo"}, "v2.")
	require.NoError(t, err)
	assert.Equal(t, []string{"v2.0.0"}, values)
	assert.Len(t, queries, 2)
}

func TestCompleteBranch_StopsAfterLimit(t *testing.T) {
	var queries []string
	client := mustNewGHClient(t, NewMockedHTTPClient(
		WithRequestMatchHandler(GetReposBranchesByOwnerByRepo, paginatedNames(t, numberedNames("branch-", 450), branchesBody, &queries)),
	))

	values, err := completeBranch(t.Context(), client, map[string]string{"owner": "owner", "repo": "repo"}, "")
	require.NoError(t, err)
	assert.Greater(t, len(values), 100)
	// The second page already gives more than the limit, so pages 3-5 are not read.
	assert.Len(t, queries, 2)
}

func TestRepositoryResourceCompletionHandler_BranchHasMore(t *testing.T) {
	tests := []struct {
		name        string
		branches    int
		wantValues  int
		wantTotal   int
		wantHasMore bool
	}{
		{name: "fits in one response", branches: 31, wantValues: 31, wantTotal: 31, wantHasMore: false},
		{name: "more than the limit", branches: 150, wantValues: 100, wantTotal: 0, wantHasMore: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var queries []string
			client := mustNewGHClient(t, NewMockedHTTPClient(
				WithRequestMatchHandler(GetReposBranchesByOwnerByRepo, paginatedNames(t, numberedNames("branch-", tc.branches), branchesBody, &queries)),
			))
			handler := RepositoryResourceCompletionHandler(func(_ context.Context) (*github.Client, error) {
				return client, nil
			})

			result, err := handler(t.Context(), &mcp.CompleteRequest{
				Params: &mcp.CompleteParams{
					Ref:      &mcp.CompleteReference{Type: "ref/resource"},
					Context:  &mcp.CompleteContext{Arguments: map[string]string{"owner": "owner", "repo": "repo"}},
					Argument: mcp.CompleteParamsArgument{Name: "branch", Value: ""},
				},
			})
			require.NoError(t, err)
			assert.Len(t, result.Completion.Values, tc.wantValues)
			assert.Equal(t, tc.wantTotal, result.Completion.Total)
			assert.Equal(t, tc.wantHasMore, result.Completion.HasMore)
		})
	}
}

func TestCompleteBranch_ExactlyLimitMatches(t *testing.T) {
	var queries []string
	names := append(numberedNames("feature-", 100), numberedNames("release-", 50)...)
	client := mustNewGHClient(t, NewMockedHTTPClient(
		WithRequestMatchHandler(GetReposBranchesByOwnerByRepo, paginatedNames(t, names, branchesBody, &queries)),
	))
	handler := RepositoryResourceCompletionHandler(func(_ context.Context) (*github.Client, error) {
		return client, nil
	})

	result, err := handler(t.Context(), &mcp.CompleteRequest{
		Params: &mcp.CompleteParams{
			Ref:      &mcp.CompleteReference{Type: "ref/resource"},
			Context:  &mcp.CompleteContext{Arguments: map[string]string{"owner": "owner", "repo": "repo"}},
			Argument: mcp.CompleteParamsArgument{Name: "branch", Value: "feature-"},
		},
	})
	require.NoError(t, err)
	assert.Len(t, result.Completion.Values, 100)
	assert.Equal(t, 100, result.Completion.Total)
	assert.False(t, result.Completion.HasMore)
	assert.Len(t, queries, 2)
}

func TestCompleteRefs_LaterPageErrorIsReturned(t *testing.T) {
	tests := []struct {
		name     string
		endpoint EndpointPattern
		toBody   func([]string) any
		complete CompleteHandler
	}{
		{name: "branch", endpoint: GetReposBranchesByOwnerByRepo, toBody: branchesBody, complete: completeBranch},
		{name: "tag", endpoint: GetReposTagsByOwnerByRepo, toBody: tagsBody, complete: completeTag},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var queries []string
			pages := paginatedNames(t, numberedNames("ref-", 150), tc.toBody, &queries)
			client := mustNewGHClient(t, NewMockedHTTPClient(
				WithRequestMatchHandler(tc.endpoint, func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("page") == "2" {
						mockResponse(t, http.StatusForbidden, map[string]string{"message": "rate limited"})(w, r)
						return
					}
					pages(w, r)
				}),
			))

			values, err := tc.complete(t.Context(), client, map[string]string{"owner": "owner", "repo": "repo"}, "")
			require.Error(t, err)
			assert.Nil(t, values)
			assert.Contains(t, err.Error(), "rate limited")
		})
	}
}

func TestCompletion_PageBudgetBoundsRequests(t *testing.T) {
	tests := []struct {
		name    string
		argName string
		pattern EndpointPattern
		body    func([]string) any
	}{
		{name: "branch", argName: "branch", pattern: GetReposBranchesByOwnerByRepo, body: branchesBody},
		{name: "tag", argName: "tag", pattern: GetReposTagsByOwnerByRepo, body: tagsBody},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var queries []string
			// 15 pages of refs; the only match is on page 12, past the budget.
			names := numberedNames("ref-", 1500)
			names[1150] = "only-match"
			client := mustNewGHClient(t, NewMockedHTTPClient(
				WithRequestMatchHandler(tc.pattern, paginatedNames(t, names, tc.body, &queries)),
			))
			handler := RepositoryResourceCompletionHandler(func(_ context.Context) (*github.Client, error) {
				return client, nil
			})

			result, err := handler(t.Context(), &mcp.CompleteRequest{
				Params: &mcp.CompleteParams{
					Ref:      &mcp.CompleteReference{Type: "ref/resource"},
					Context:  &mcp.CompleteContext{Arguments: map[string]string{"owner": "owner", "repo": "repo"}},
					Argument: mcp.CompleteParamsArgument{Name: tc.argName, Value: "only-"},
				},
			})
			require.ErrorIs(t, err, errTooManyRefPages)
			assert.Nil(t, result)
			assert.Len(t, queries, completionPageLimit)
		})
	}
}

func TestCompletion_LastPageWithinBudgetIsComplete(t *testing.T) {
	tests := []struct {
		name    string
		pattern EndpointPattern
		body    func([]string) any
		resolve CompleteHandler
	}{
		{name: "branch", pattern: GetReposBranchesByOwnerByRepo, body: branchesBody, resolve: completeBranch},
		{name: "tag", pattern: GetReposTagsByOwnerByRepo, body: tagsBody, resolve: completeTag},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var queries []string
			// Exactly completionPageLimit pages, with the match on the last one.
			names := numberedNames("ref-", completionPageLimit*100)
			names[len(names)-1] = "only-match"
			client := mustNewGHClient(t, NewMockedHTTPClient(
				WithRequestMatchHandler(tc.pattern, paginatedNames(t, names, tc.body, &queries)),
			))

			values, err := tc.resolve(t.Context(), client, map[string]string{"owner": "owner", "repo": "repo"}, "only-")
			require.NoError(t, err)
			assert.Equal(t, []string{"only-match"}, values)
			assert.Len(t, queries, completionPageLimit)
		})
	}
}
