package github

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_UpdateRepository(t *testing.T) {
	serverTool := UpdateRepository(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "update_repository", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.False(t, tool.Annotations.ReadOnlyHint)
	require.NotNil(t, tool.Annotations.DestructiveHint)
	assert.True(t, *tool.Annotations.DestructiveHint)
	for _, name := range []string{"owner", "repo", "description", "homepage", "topics", "visibility", "default_branch", "archived", "has_issues", "has_wiki", "has_projects"} {
		assert.Contains(t, schema.Properties, name)
	}
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	updatedRepo := &github.Repository{
		ID:      new(int64(42)),
		HTMLURL: new("https://github.com/owner/repo"),
	}

	type apiCall struct {
		method string
		body   map[string]any
	}

	tests := []struct {
		name           string
		requestArgs    map[string]any
		patchStatus    int
		topicsStatus   int
		expectedCalls  []apiCall
		expectedErrMsg string
		// unexpectedErrMsg must not be in the error message.
		unexpectedErrMsg string
	}{
		{
			name: "updates only the provided settings",
			requestArgs: map[string]any{
				"owner":          "owner",
				"repo":           "repo",
				"description":    "New description",
				"homepage":       "https://example.com",
				"visibility":     "private",
				"default_branch": "develop",
				"has_issues":     true,
				"has_wiki":       false,
				"has_projects":   false,
			},
			expectedCalls: []apiCall{{
				method: http.MethodPatch,
				body: map[string]any{
					"description":    "New description",
					"homepage":       "https://example.com",
					"visibility":     "private",
					"default_branch": "develop",
					"has_issues":     true,
					"has_wiki":       false,
					"has_projects":   false,
				},
			}},
		},
		{
			name:        "empty description clears it",
			requestArgs: map[string]any{"owner": "owner", "repo": "repo", "description": ""},
			expectedCalls: []apiCall{{
				method: http.MethodPatch,
				body:   map[string]any{"description": ""},
			}},
		},
		{
			name:        "topics only replaces topics and reads the repository",
			requestArgs: map[string]any{"owner": "owner", "repo": "repo", "topics": []any{"go", "mcp"}},
			expectedCalls: []apiCall{
				{method: http.MethodPut, body: map[string]any{"names": []any{"go", "mcp"}}},
				{method: http.MethodGet},
			},
		},
		{
			name:        "empty topics list removes all topics",
			requestArgs: map[string]any{"owner": "owner", "repo": "repo", "topics": []any{}},
			expectedCalls: []apiCall{
				{method: http.MethodPut, body: map[string]any{"names": []any{}}},
				{method: http.MethodGet},
			},
		},
		{
			name:        "topics are replaced before the repository is archived",
			requestArgs: map[string]any{"owner": "owner", "repo": "repo", "topics": []any{"old"}, "archived": true},
			expectedCalls: []apiCall{
				{method: http.MethodPut, body: map[string]any{"names": []any{"old"}}},
				{method: http.MethodPatch, body: map[string]any{"archived": true}},
			},
		},
		{
			name:        "topics are replaced after the repository is unarchived",
			requestArgs: map[string]any{"owner": "owner", "repo": "repo", "topics": []any{"active"}, "archived": false},
			expectedCalls: []apiCall{
				{method: http.MethodPatch, body: map[string]any{"archived": false}},
				{method: http.MethodPut, body: map[string]any{"names": []any{"active"}}},
			},
		},
		{
			name:           "no fields to update",
			requestArgs:    map[string]any{"owner": "owner", "repo": "repo"},
			expectedErrMsg: "provide at least one field to update",
		},
		{
			name:           "invalid visibility",
			requestArgs:    map[string]any{"owner": "owner", "repo": "repo", "visibility": "secret"},
			expectedErrMsg: "visibility must be public or private",
		},
		{
			name:           "missing repo",
			requestArgs:    map[string]any{"owner": "owner", "description": "x"},
			expectedErrMsg: "missing required parameter: repo",
		},
		{
			name:           "settings update fails",
			requestArgs:    map[string]any{"owner": "owner", "repo": "repo", "description": "x"},
			patchStatus:    http.StatusForbidden,
			expectedCalls:  []apiCall{{method: http.MethodPatch, body: map[string]any{"description": "x"}}},
			expectedErrMsg: "failed to update repository",
		},
		{
			name:        "settings update fails after topics were replaced",
			requestArgs: map[string]any{"owner": "owner", "repo": "repo", "topics": []any{"go"}, "description": "x"},
			patchStatus: http.StatusUnprocessableEntity,
			expectedCalls: []apiCall{
				{method: http.MethodPut, body: map[string]any{"names": []any{"go"}}},
				{method: http.MethodPatch, body: map[string]any{"description": "x"}},
			},
			expectedErrMsg: "repository topics were updated, but failed to update the other repository settings",
		},
		{
			name:         "topics update fails after the repository is unarchived",
			requestArgs:  map[string]any{"owner": "owner", "repo": "repo", "topics": []any{"active"}, "archived": false},
			topicsStatus: http.StatusUnprocessableEntity,
			expectedCalls: []apiCall{
				{method: http.MethodPatch, body: map[string]any{"archived": false}},
				{method: http.MethodPut, body: map[string]any{"names": []any{"active"}}},
			},
			// The repository stays unarchived, so the error tells that the settings were updated.
			expectedErrMsg: "repository settings were updated, but failed to update repository topics",
		},
		{
			name:        "unarchive fails and topics are not replaced",
			requestArgs: map[string]any{"owner": "owner", "repo": "repo", "topics": []any{"active"}, "archived": false},
			patchStatus: http.StatusForbidden,
			expectedCalls: []apiCall{
				{method: http.MethodPatch, body: map[string]any{"archived": false}},
			},
			expectedErrMsg:   "failed to update repository",
			unexpectedErrMsg: "topics were updated",
		},
		{
			name:           "topics update fails",
			requestArgs:    map[string]any{"owner": "owner", "repo": "repo", "topics": []any{"Invalid Topic"}},
			topicsStatus:   http.StatusUnprocessableEntity,
			expectedCalls:  []apiCall{{method: http.MethodPut, body: map[string]any{"names": []any{"Invalid Topic"}}}},
			expectedErrMsg: "failed to update repository topics",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var calls []apiCall
			record := func(status int) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					call := apiCall{method: r.Method}
					if r.Method != http.MethodGet {
						require.NoError(t, json.NewDecoder(r.Body).Decode(&call.body))
					}
					calls = append(calls, call)
					switch {
					case status != 0:
						mockResponse(t, status, map[string]string{"message": "request failed"})(w, r)
					case r.Method == http.MethodPut:
						mockResponse(t, http.StatusOK, map[string]any{"names": call.body["names"]})(w, r)
					default:
						mockResponse(t, http.StatusOK, updatedRepo)(w, r)
					}
				}
			}
			client := mustNewGHClient(t, NewMockedHTTPClient(
				WithRequestMatchHandler(EndpointPattern("PATCH /repos/owner/repo"), record(tc.patchStatus)),
				WithRequestMatchHandler(EndpointPattern("PUT /repos/owner/repo/topics"), record(tc.topicsStatus)),
				WithRequestMatchHandler(EndpointPattern("GET /repos/owner/repo"), record(0)),
			))
			deps := BaseDeps{Client: client}
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedCalls, calls)

			if tc.expectedErrMsg != "" {
				require.True(t, result.IsError)
				errorText := getErrorResult(t, result).Text
				assert.Contains(t, errorText, tc.expectedErrMsg)
				if tc.unexpectedErrMsg != "" {
					assert.NotContains(t, errorText, tc.unexpectedErrMsg)
				}
				return
			}

			require.False(t, result.IsError)
			var response MinimalResponse
			require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &response))
			assert.Equal(t, MinimalResponse{ID: "42", URL: "https://github.com/owner/repo"}, response)
		})
	}
}
