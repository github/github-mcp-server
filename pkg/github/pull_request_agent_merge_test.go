package github

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/ifc"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const agentMergeEnrollmentResponse = `{"allowed_actions":["fix_ci"],"created_at":"2026-11-30T03:00:00Z","updated_at":"2026-11-30T03:01:00Z","user":{"id":42}}`

func TestGetPullRequestAgentMergeEnrollment(t *testing.T) {
	for _, protocol := range []string{"2025-11-25", inventory.ProtocolVersionMultiRoundTrip} {
		for _, tc := range []struct {
			name, response string
			status         int
			isError        bool
		}{
			{"enabled", agentMergeEnrollmentResponse, http.StatusOK, false},
			{"future action", `{"allowed_actions":["future_action"],"created_at":"2026-11-30T03:00:00Z","updated_at":"2026-11-30T03:01:00Z","user":{"id":42}}`, http.StatusOK, false},
			{"not found", `{"message":"Not Found"}`, http.StatusNotFound, true},
			{"forbidden", `{"message":"Forbidden"}`, http.StatusForbidden, true},
			{"unavailable", `{"message":"Unavailable"}`, http.StatusServiceUnavailable, true},
			{"unexpected status", "", http.StatusNoContent, true},
			{"incomplete", `{}`, http.StatusOK, true},
			{"malformed", `{`, http.StatusOK, true},
		} {
			t.Run(protocol+"/"+tc.name, func(t *testing.T) {
				calls := 0
				deps := &BaseDeps{
					Client: mustNewGHClient(t, MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
						calls++
						assert.Equal(t, "GET /agents/repos/octo/widgets/pulls/42/agent-merge", r.Method+" "+r.URL.Path)
						assert.Equal(t, "2026-03-10", r.Header.Get("X-GitHub-Api-Version"))
						w.WriteHeader(tc.status)
						_, _ = fmt.Fprint(w, tc.response)
					})),
					featureChecker: featureCheckerFor(FeatureFlagIFCLabels),
				}
				server := mcp.NewServer(&mcp.Implementation{Name: "agent-merge-read-test", Version: "1"}, nil)
				server.AddReceivingMiddleware(InjectDepsMiddleware(deps))
				tool := GranularGetPullRequestAgentMergeEnrollment(translations.NullTranslationHelper)
				tool.RegisterFunc(server, deps)
				session := connectCommentVisibilityClient(t, server, protocol)
				result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
					Name: tool.Tool.Name, Arguments: json.RawMessage(`{"owner":"octo","repo":"widgets","pullNumber":42}`),
				})
				require.NoError(t, err)
				assert.Equal(t, 1, calls)
				require.Equal(t, tc.isError, result.IsError, "%+v", result.Content)
				if tc.isError {
					if tc.status == http.StatusNotFound {
						assert.Contains(t, getTextResult(t, result).Text, "404 may mean")
					}
					return
				}
				expected := `{"enabled":true,"enrollment":` + tc.response + `}`
				assert.JSONEq(t, expected, getTextResult(t, result).Text)
				if protocol == inventory.ProtocolVersionMultiRoundTrip {
					assert.JSONEq(t, expected, mustMarshalJSON(t, result.StructuredContent))
				}
				assert.JSONEq(t, mustMarshalJSON(t, ifc.PrivateTrusted()), mustMarshalJSON(t, result.Meta["ifc"]))
			})
		}
	}
}

func TestGetPullRequestAgentMergeEnrollmentValidation(t *testing.T) {
	tool := GranularGetPullRequestAgentMergeEnrollment(translations.NullTranslationHelper)
	calls := 0
	deps := BaseDeps{Client: mustNewGHClient(t, MockHTTPClientWithHandler(func(http.ResponseWriter, *http.Request) {
		calls++
	}))}
	for _, args := range []string{
		`{"owner":" ","repo":"widgets","pullNumber":42}`,
		`{"owner":"octo","repo":"","pullNumber":42}`,
		`{"owner":"octo","repo":"widgets","pullNumber":0}`,
		`{"owner":"octo","repo":"widgets","pullNumber":1.5}`,
	} {
		t.Run(args, func(t *testing.T) {
			var input map[string]any
			require.NoError(t, json.Unmarshal([]byte(args), &input))
			request := createMCPRequest(input)
			result, err := tool.Handler(deps)(ContextWithDeps(t.Context(), deps), &request)
			if err == nil {
				require.NotNil(t, result)
				assert.True(t, result.IsError)
			}
		})
	}
	assert.Zero(t, calls)
}

func TestUpdatePullRequestAgentMergeEnrollment(t *testing.T) {
	for _, protocol := range []string{"2025-11-25", inventory.ProtocolVersionMultiRoundTrip} {
		for _, tc := range []struct {
			name, actions, method, response, expected string
			status                                    int
			isError                                   bool
		}{
			{"enable", `["fix_ci"]`, http.MethodPut, agentMergeEnrollmentResponse, `{"enabled":true,"enrollment":` + agentMergeEnrollmentResponse + `}`, 201, false},
			{"update", `["fix_ci","resolve_merge_conflicts","respond_to_reviewers","respond_to_copilot_code_reviews","address_ghas_comments"]`, http.MethodPut,
				`{"allowed_actions":["fix_ci","resolve_merge_conflicts","respond_to_reviewers","respond_to_copilot_code_reviews","address_ghas_comments"],"created_at":"2026-11-30T03:00:00Z","updated_at":"2026-11-30T03:01:00Z","user":{"id":42}}`,
				`{"enabled":true,"enrollment":{"allowed_actions":["fix_ci","resolve_merge_conflicts","respond_to_reviewers","respond_to_copilot_code_reviews","address_ghas_comments"],"created_at":"2026-11-30T03:00:00Z","updated_at":"2026-11-30T03:01:00Z","user":{"id":42}}}`, 200, false},
			{"future action in response", `["fix_ci"]`, http.MethodPut,
				`{"allowed_actions":["future_action"],"created_at":"2026-11-30T03:00:00Z","updated_at":"2026-11-30T03:01:00Z","user":{"id":42}}`,
				`{"enabled":true,"enrollment":{"allowed_actions":["future_action"],"created_at":"2026-11-30T03:00:00Z","updated_at":"2026-11-30T03:01:00Z","user":{"id":42}}}`, 200, false},
			{"disable", `[]`, http.MethodDelete, "", `{"enabled":false}`, 204, false},
			{"forbidden", `["fix_ci"]`, http.MethodPut, `{"message":"not eligible"}`, "", 403, true},
			{"conflict", `["fix_ci"]`, http.MethodPut, `{"message":"enrollment changed"}`, "", 409, true},
			{"invalid selection", `["fix_ci"]`, http.MethodPut, `{"message":"ineligible pull request"}`, "", 422, true},
			{"unavailable", `["fix_ci"]`, http.MethodPut, `{"message":"eligibility unavailable"}`, "", 503, true},
			{"disable absent", `[]`, http.MethodDelete, `{"message":"Not Found"}`, "", 404, true},
			{"unexpected status", `[]`, http.MethodDelete, "", "", 200, true},
			{"empty enrollment", `["fix_ci"]`, http.MethodPut, "", "", 201, true},
			{"incomplete enrollment", `["fix_ci"]`, http.MethodPut, `{}`, "", 200, true},
			{"malformed response", `["fix_ci"]`, http.MethodPut, `{`, "", 200, true},
		} {
			t.Run(protocol+"/"+tc.name, func(t *testing.T) {
				calls := 0
				deps := &BaseDeps{Client: mustNewGHClient(t, MockHTTPClientWithHandler(func(w http.ResponseWriter, r *http.Request) {
					calls++
					assert.Equal(t, tc.method+" /agents/repos/octo/widgets/pulls/42/agent-merge", r.Method+" "+r.URL.Path)
					assert.Equal(t, "2026-03-10", r.Header.Get("X-GitHub-Api-Version"))
					if tc.method == http.MethodPut {
						body, err := io.ReadAll(r.Body)
						require.NoError(t, err)
						assert.JSONEq(t, `{"allowed_actions":`+tc.actions+`}`, string(body))
					} else {
						assert.Nil(t, r.Body)
					}
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprint(w, tc.response)
				}))}
				server := mcp.NewServer(&mcp.Implementation{Name: "agent-merge-test", Version: "1"}, nil)
				server.AddReceivingMiddleware(InjectDepsMiddleware(deps))
				tool := GranularUpdatePullRequestAgentMergeEnrollment(translations.NullTranslationHelper)
				tool.RegisterFunc(server, deps)
				session := connectCommentVisibilityClient(t, server, protocol)
				result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
					Name: tool.Tool.Name,
					Arguments: json.RawMessage(`{"owner":"octo","repo":"widgets","pullNumber":42,"allowedActions":` +
						tc.actions + `}`),
				})
				require.NoError(t, err)
				assert.Equal(t, 1, calls)
				require.Equal(t, tc.isError, result.IsError, "%+v", result.Content)
				if !tc.isError {
					assert.JSONEq(t, tc.expected, getTextResult(t, result).Text)
					if protocol == inventory.ProtocolVersionMultiRoundTrip {
						assert.JSONEq(t, tc.expected, mustMarshalJSON(t, result.StructuredContent))
					}
				}
				request, err := deps.Client.NewRequest(t.Context(), http.MethodGet, "repos/octo/widgets", nil)
				require.NoError(t, err)
				assert.Equal(t, "2022-11-28", request.Header.Get("X-GitHub-Api-Version"))
			})
		}
	}
}

func TestUpdatePullRequestAgentMergeEnrollmentValidation(t *testing.T) {
	tool := GranularUpdatePullRequestAgentMergeEnrollment(translations.NullTranslationHelper)
	calls := 0
	deps := BaseDeps{Client: mustNewGHClient(t, MockHTTPClientWithHandler(func(http.ResponseWriter, *http.Request) {
		calls++
	}))}
	for _, args := range []string{
		`{"owner":"octo","repo":"widgets","pullNumber":42}`,
		`{"owner":"octo","repo":"widgets","pullNumber":42,"allowedActions":null}`,
		`{"owner":"octo","repo":"widgets","pullNumber":42,"allowedActions":["unknown"]}`,
		`{"owner":"octo","repo":"widgets","pullNumber":42,"allowedActions":["fix_ci","fix_ci"]}`,
		`{"owner":"octo","repo":"widgets","pullNumber":0,"allowedActions":[]}`,
		`{"owner":"octo","repo":"widgets","pullNumber":1.5,"allowedActions":[]}`,
		`{"owner":" ","repo":"widgets","pullNumber":42,"allowedActions":[]}`,
		`{"owner":"octo","repo":"","pullNumber":42,"allowedActions":[]}`,
	} {
		t.Run(args, func(t *testing.T) {
			var input map[string]any
			require.NoError(t, json.Unmarshal([]byte(args), &input))
			request := createMCPRequest(input)
			result, err := tool.Handler(deps)(ContextWithDeps(t.Context(), deps), &request)
			if err == nil {
				require.NotNil(t, result)
				assert.True(t, result.IsError)
			}
		})
	}
	assert.Zero(t, calls)
}

func TestUpdatePullRequestAgentMergeEnrollmentFeatureGate(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			checker := featureCheckerFor()
			if enabled {
				checker = featureCheckerFor(inventory.FeatureFlag(FeatureFlagPullRequestsGranular))
			}
			inv, err := NewInventory(translations.NullTranslationHelper).WithFeatureChecker(checker).Build()
			require.NoError(t, err)
			found := map[string]bool{}
			for _, tool := range inv.AvailableTools(t.Context()) {
				found[tool.Tool.Name] = true
			}
			assert.Equal(t, enabled, found["get_pull_request_agent_merge_enrollment"])
			assert.Equal(t, enabled, found["update_pull_request_agent_merge_enrollment"])
		})
	}
}
