package github

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_CreateBranch_LinkedIssue(t *testing.T) {
	const sha = "abc123def456"

	const success = `{"data":{"createLinkedBranch":{"linkedBranch":{
		"id":"LB_1",
		"ref":{
			"id":"REF_1",
			"name":"new-feature",
			"prefix":"refs/heads/",
			"target":{"__typename":"Commit","oid":"abc123def456"}
		}
	}}}}`

	tests := []struct {
		name           string
		issueNumber    int
		defaultBranch  bool
		sourceBody     string
		queryResult    string
		mutationResult string
		mutationErr    error
		readbackStatus int
		readbackBody   string
		wantError      string
		wantQueries    int
		wantMutations  int
		wantReadbacks  int
	}{
		{
			name:        "missing source object",
			issueNumber: 42,
			sourceBody:  `{"ref":"refs/heads/main"}`,
			wantError:   "source branch has no commit SHA",
		},
		{
			name:        "missing source SHA",
			issueNumber: 42,
			sourceBody:  `{"ref":"refs/heads/main","object":{"type":"commit"}}`,
			wantError:   "source branch has no commit SHA",
		},
		{
			name:        "empty source SHA",
			issueNumber: 42,
			sourceBody:  `{"ref":"refs/heads/main","object":{"sha":"","type":"commit"}}`,
			wantError:   "source branch has no commit SHA",
		},
		{
			name:          "explicit source branch",
			issueNumber:   42,
			wantQueries:   1,
			wantMutations: 1,
			wantReadbacks: 1,
		},
		{
			name:          "default source branch",
			issueNumber:   42,
			defaultBranch: true,
			wantQueries:   1,
			wantMutations: 1,
			wantReadbacks: 1,
		},
		{
			name:        "invalid zero issue number",
			issueNumber: 0,
			wantError:   "issue_number",
		},
		{
			name:        "negative issue number",
			issueNumber: -1,
			wantError:   "issue_number",
		},
		{
			name:        "out of range issue number",
			issueNumber: 2147483648,
			wantError:   "issue_number",
		},
		{
			name:        "missing issue",
			issueNumber: 42,
			queryResult: `{"data":{"repository":{"issue":null}}}`,
			wantError:   "issue not found",
			wantQueries: 1,
		},
		{
			name:        "issue lookup failure",
			issueNumber: 42,
			queryResult: `{"errors":[{"message":"Could not resolve to an Issue"}]}`,
			wantError:   "Could not resolve to an Issue",
			wantQueries: 1,
		},
		{
			name:           "permission denied",
			issueNumber:    42,
			mutationResult: `{"errors":[{"message":"Resource not accessible by personal access token"}]}`,
			wantError:      "Resource not accessible",
			wantQueries:    1,
			wantMutations:  1,
		},
		{
			name:           "duplicate branch null result",
			issueNumber:    42,
			mutationResult: `{"data":{"createLinkedBranch":{"linkedBranch":null}}}`,
			wantError:      "complete linked branch",
			wantQueries:    1,
			wantMutations:  1,
		},
		{
			name:           "missing mutation payload",
			issueNumber:    42,
			mutationResult: `{"data":{"createLinkedBranch":null}}`,
			wantError:      "complete linked branch",
			wantQueries:    1,
			wantMutations:  1,
		},
		{
			name:           "missing reference",
			issueNumber:    42,
			mutationResult: `{"data":{"createLinkedBranch":{"linkedBranch":{"id":"LB_1","ref":null}}}}`,
			wantError:      "complete linked branch",
			wantQueries:    1,
			wantMutations:  1,
		},
		{
			name:           "missing commit SHA",
			issueNumber:    42,
			mutationResult: `{"data":{"createLinkedBranch":{"linkedBranch":{"id":"LB_1","ref":{"id":"REF_1","name":"new-feature","prefix":"refs/heads/","target":null}}}}}`,
			wantError:      "complete linked branch",
			wantQueries:    1,
			wantMutations:  1,
		},
		{
			name:        "pull request number instead of issue",
			issueNumber: 2,
			queryResult: `{"data":{"repository":{"issue":null}},"errors":[{"type":"NOT_FOUND","message":"Could not resolve to an Issue with the number of 2."}]}`,
			wantError:   "Could not resolve to an Issue",
			wantQueries: 1,
		},
		{
			name:           "partial mutation response with errors",
			issueNumber:    42,
			mutationResult: `{"data":{"createLinkedBranch":{"linkedBranch":{"id":"LB_1","ref":null}}},"errors":[{"message":"Partial response failure"}]}`,
			wantError:      "Partial response failure",
			wantQueries:    1,
			wantMutations:  1,
		},
		{
			name:           "incorrect returned commit SHA",
			issueNumber:    42,
			mutationResult: `{"data":{"createLinkedBranch":{"linkedBranch":{"id":"LB_1","ref":{"id":"REF_1","name":"new-feature","prefix":"refs/heads/","target":{"__typename":"Commit","oid":"incorrect-sha"}}}}}}`,
			wantError:      "complete linked branch",
			wantQueries:    1,
			wantMutations:  1,
		},
		{
			name:           "incorrect returned branch name",
			issueNumber:    42,
			mutationResult: `{"data":{"createLinkedBranch":{"linkedBranch":{"id":"LB_1","ref":{"id":"REF_1","name":"wrong-branch","prefix":"refs/heads/","target":{"__typename":"Commit","oid":"abc123def456"}}}}}}`,
			wantError:      "complete linked branch",
			wantQueries:    1,
			wantMutations:  1,
		},
		{
			name:           "REST readback failure",
			issueNumber:    42,
			readbackStatus: http.StatusNotFound,
			readbackBody:   `{"message":"Reference not found"}`,
			wantError:      "linked branch created but failed to retrieve reference",
			wantQueries:    1,
			wantMutations:  1,
			wantReadbacks:  1,
		},
		{
			name:          "REST readback SHA mismatch",
			issueNumber:   42,
			readbackBody:  `{"ref":"refs/heads/new-feature","object":{"sha":"wrong-sha","type":"commit"}}`,
			wantError:     "linked branch created but reference verification failed",
			wantQueries:   1,
			wantMutations: 1,
			wantReadbacks: 1,
		},
		{
			name:          "REST readback missing object",
			issueNumber:   42,
			readbackBody:  `{"ref":"refs/heads/new-feature"}`,
			wantError:     "linked branch created but reference verification failed",
			wantQueries:   1,
			wantMutations: 1,
			wantReadbacks: 1,
		},
		{
			name:          "mutation canceled",
			issueNumber:   42,
			mutationErr:   context.Canceled,
			wantError:     "the branch may have been created; verify branch state before retrying",
			wantQueries:   1,
			wantMutations: 1,
		},
		{
			name:          "mutation deadline exceeded",
			issueNumber:   42,
			mutationErr:   context.DeadlineExceeded,
			wantError:     "the branch may have been created; verify branch state before retrying",
			wantQueries:   1,
			wantMutations: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			queries, mutations, readbacks := 0, 0, 0
			restCalls := 0

			restClient := &http.Client{
				Transport: recorderTransport{
					handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						restCalls++
						w.Header().Set("Content-Type", "application/json")

						require.Equal(t, http.MethodGet, r.Method,
							"linked branch creation must never call REST CreateRef")

						switch r.URL.Path {
						case "/repos/owner/repo":
							require.True(t, tc.defaultBranch)
							_, _ = w.Write([]byte(`{"default_branch":"main"}`))
						case "/repos/owner/repo/git/ref/heads/main":
							if tc.sourceBody != "" {
								_, _ = w.Write([]byte(tc.sourceBody))
								return
							}

							_, _ = w.Write([]byte(`{"ref":"refs/heads/main","object":{"sha":"abc123def456","type":"commit"}}`))
						case "/repos/owner/repo/git/ref/heads/new-feature":
							readbacks++
							if tc.readbackStatus != 0 {
								w.WriteHeader(tc.readbackStatus)
							}
							if tc.readbackBody != "" {
								_, _ = w.Write([]byte(tc.readbackBody))
								return
							}
							_, _ = w.Write([]byte(`{"ref":"refs/heads/new-feature","node_id":"REF_1","object":{"sha":"abc123def456","type":"commit"}}`))
						default:
							t.Fatalf("unexpected REST request: %s %s", r.Method, r.URL.Path)
						}
					}),
				},
			}

			gqlClient := &http.Client{
				Transport: linkedBranchTestTransport{
					mutationErr: tc.mutationErr,
					handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						var request struct {
							Query     string         `json:"query"`
							Variables map[string]any `json:"variables"`
						}

						require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
						w.Header().Set("Content-Type", "application/json")

						if strings.HasPrefix(request.Query, "query") {
							queries++
							assert.Contains(t, request.Query, "issue(number:")
							assert.Equal(t, map[string]any{
								"owner":       "owner",
								"repo":        "repo",
								"issueNumber": float64(tc.issueNumber),
							}, request.Variables)

							body := tc.queryResult
							if body == "" {
								body = `{"data":{"repository":{"issue":{"id":"I_1"}}}}`
							}
							_, _ = w.Write([]byte(body))
							return
						}

						mutations++
						require.Contains(t, request.Query, "createLinkedBranch(")
						assert.JSONEq(t,
							`{"issueId":"I_1","oid":"abc123def456","name":"new-feature"}`,
							mustMarshalJSON(t, request.Variables["input"]),
						)

						body := tc.mutationResult
						if body == "" {
							body = success
						}
						_, _ = w.Write([]byte(body))
					}),
				},
			}

			deps := BaseDeps{
				Client:    mustNewGHClient(t, restClient),
				GQLClient: githubv4.NewClient(gqlClient),
			}

			args := map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"branch":       "new-feature",
				"issue_number": tc.issueNumber,
			}

			if !tc.defaultBranch {
				args["from_branch"] = "main"
			}

			request := createMCPRequest(args)
			tool := CreateBranch(translations.NullTranslationHelper)

			result, err := tool.Handler(deps)(
				ContextWithDeps(context.Background(), deps),
				&request,
			)

			require.NoError(t, err)
			require.NotNil(t, result)

			if tc.sourceBody != "" {
				assert.Equal(t, 1, restCalls)
			}
			assert.Equal(t, tc.wantQueries, queries)
			assert.Equal(t, tc.wantMutations, mutations)
			assert.Equal(t, tc.wantReadbacks, readbacks)

			if tc.wantQueries == 0 && tc.sourceBody == "" {
				assert.Zero(t, restCalls, "invalid input must not make API calls")
			}

			if tc.wantError != "" {
				require.True(t, result.IsError)
				assert.Contains(t, getErrorResult(t, result).Text, tc.wantError)
				return
			}

			require.False(t, result.IsError)

			var returned struct {
				Ref    string `json:"ref"`
				Object struct {
					SHA  string `json:"sha"`
					Type string `json:"type"`
				} `json:"object"`
			}

			require.NoError(t, json.Unmarshal(
				[]byte(getTextResult(t, result).Text),
				&returned,
			))

			assert.Equal(t, "refs/heads/new-feature", returned.Ref)
			assert.Equal(t, sha, returned.Object.SHA)
			assert.Equal(t, "commit", returned.Object.Type)
		})
	}
}

// linkedBranchTestTransport simulates a transport failure after the
// mutation request has reached the transport.
type linkedBranchTestTransport struct {
	handler     http.Handler
	mutationErr error
}

func (rt linkedBranchTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := (recorderTransport{handler: rt.handler}).RoundTrip(req)
	if err != nil {
		return nil, err
	}

	if rt.mutationErr != nil {
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}

		if bytes.Contains(body, []byte("createLinkedBranch")) {
			return nil, rt.mutationErr
		}

		resp.Body = io.NopCloser(bytes.NewReader(body))
	}

	return resp, nil
}
