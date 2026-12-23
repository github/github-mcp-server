package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/internal/githubv4mock"
	"github.com/github/github-mcp-server/v2/internal/toolsnaps"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAssignCopilotToIssue(t *testing.T) {
	t.Parallel()

	// Verify tool definition
	serverTool := AssignCopilotToIssue(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "assign_copilot_to_issue", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, tool.InputSchema.(*jsonschema.Schema).Properties, "owner")
	assert.Contains(t, tool.InputSchema.(*jsonschema.Schema).Properties, "repo")
	assert.Contains(t, tool.InputSchema.(*jsonschema.Schema).Properties, "issue_number")
	assert.Contains(t, tool.InputSchema.(*jsonschema.Schema).Properties, "base_ref")
	assert.Contains(t, tool.InputSchema.(*jsonschema.Schema).Properties, "custom_instructions")
	assert.ElementsMatch(t, tool.InputSchema.(*jsonschema.Schema).Required, []string{"owner", "repo", "issue_number"})

	// Helper function to create pointer to githubv4.String
	ptrGitHubv4String := func(s string) *githubv4.String {
		v := githubv4.String(s)
		return &v
	}

	var pageOfFakeBots = func(n int) []struct{} {
		// We don't _really_ need real bots here, just objects that count as entries for the page
		bots := make([]struct{}, n)
		for i := range n {
			bots[i] = struct{}{}
		}
		return bots
	}

	tests := []struct {
		name               string
		requestArgs        map[string]any
		mockedClient       *http.Client
		expectToolError    bool
		expectedToolErrMsg string
	}{
		{
			name: "missing owner is rejected",
			requestArgs: map[string]any{
				"repo":         "repo",
				"issue_number": float64(123),
			},
			mockedClient:       githubv4mock.NewMockedHTTPClient(),
			expectToolError:    true,
			expectedToolErrMsg: "missing required parameter: owner",
		},
		{
			name: "missing repo is rejected",
			requestArgs: map[string]any{
				"owner":        "owner",
				"issue_number": float64(123),
			},
			mockedClient:       githubv4mock.NewMockedHTTPClient(),
			expectToolError:    true,
			expectedToolErrMsg: "missing required parameter: repo",
		},
		{
			name: "missing issue_number is rejected",
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			mockedClient:       githubv4mock.NewMockedHTTPClient(),
			expectToolError:    true,
			expectedToolErrMsg: "missing required parameter: issue_number",
		},
		{
			name: "successful assignment when there are no existing assignees",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(123),
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							SuggestedActors struct {
								Nodes []struct {
									Bot struct {
										ID       githubv4.ID
										Login    githubv4.String
										TypeName string `graphql:"__typename"`
									} `graphql:"... on Bot"`
								}
								PageInfo struct {
									HasNextPage bool
									EndCursor   string
								}
							} `graphql:"suggestedActors(first: 100, after: $endCursor, capabilities: CAN_BE_ASSIGNED)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":     githubv4.String("owner"),
						"name":      githubv4.String("repo"),
						"endCursor": (*githubv4.String)(nil),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"suggestedActors": map[string]any{
								"nodes": []any{
									map[string]any{
										"id":         githubv4.ID("copilot-swe-agent-id"),
										"login":      githubv4.String("copilot-swe-agent"),
										"__typename": "Bot",
									},
								},
							},
						},
					}),
				),
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							ID    githubv4.ID
							Issue struct {
								ID        githubv4.ID
								Assignees struct {
									Nodes []struct {
										ID githubv4.ID
									}
								} `graphql:"assignees(first: 100)"`
							} `graphql:"issue(number: $number)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":  githubv4.String("owner"),
						"name":   githubv4.String("repo"),
						"number": githubv4.Int(123),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"id": githubv4.ID("test-repo-id"),
							"issue": map[string]any{
								"id": githubv4.ID("test-issue-id"),
								"assignees": map[string]any{
									"nodes": []any{},
								},
							},
						},
					}),
				),
				githubv4mock.NewMutationMatcher(
					struct {
						UpdateIssue struct {
							Issue struct {
								ID     githubv4.ID
								Number githubv4.Int
								URL    githubv4.String
							}
						} `graphql:"updateIssue(input: $input)"`
					}{},
					UpdateIssueInput{
						ID:          githubv4.ID("test-issue-id"),
						AssigneeIDs: []githubv4.ID{githubv4.ID("copilot-swe-agent-id")},
						AgentAssignment: &AgentAssignmentInput{
							BaseRef:            nil,
							CustomAgent:        ptrGitHubv4String(""),
							CustomInstructions: ptrGitHubv4String(""),
							TargetRepositoryID: githubv4.ID("test-repo-id"),
						},
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"updateIssue": map[string]any{
							"issue": map[string]any{
								"id":     githubv4.ID("test-issue-id"),
								"number": githubv4.Int(123),
								"url":    githubv4.String("https://github.com/owner/repo/issues/123"),
							},
						},
					}),
				),
			),
		},
		{
			name: "successful assignment with string issue_number",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": "123", // Some MCP clients send numeric values as strings
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							SuggestedActors struct {
								Nodes []struct {
									Bot struct {
										ID       githubv4.ID
										Login    githubv4.String
										TypeName string `graphql:"__typename"`
									} `graphql:"... on Bot"`
								}
								PageInfo struct {
									HasNextPage bool
									EndCursor   string
								}
							} `graphql:"suggestedActors(first: 100, after: $endCursor, capabilities: CAN_BE_ASSIGNED)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":     githubv4.String("owner"),
						"name":      githubv4.String("repo"),
						"endCursor": (*githubv4.String)(nil),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"suggestedActors": map[string]any{
								"nodes": []any{
									map[string]any{
										"id":         githubv4.ID("copilot-swe-agent-id"),
										"login":      githubv4.String("copilot-swe-agent"),
										"__typename": "Bot",
									},
								},
							},
						},
					}),
				),
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							ID    githubv4.ID
							Issue struct {
								ID        githubv4.ID
								Assignees struct {
									Nodes []struct {
										ID githubv4.ID
									}
								} `graphql:"assignees(first: 100)"`
							} `graphql:"issue(number: $number)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":  githubv4.String("owner"),
						"name":   githubv4.String("repo"),
						"number": githubv4.Int(123),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"id": githubv4.ID("test-repo-id"),
							"issue": map[string]any{
								"id": githubv4.ID("test-issue-id"),
								"assignees": map[string]any{
									"nodes": []any{},
								},
							},
						},
					}),
				),
				githubv4mock.NewMutationMatcher(
					struct {
						UpdateIssue struct {
							Issue struct {
								ID     githubv4.ID
								Number githubv4.Int
								URL    githubv4.String
							}
						} `graphql:"updateIssue(input: $input)"`
					}{},
					UpdateIssueInput{
						ID:          githubv4.ID("test-issue-id"),
						AssigneeIDs: []githubv4.ID{githubv4.ID("copilot-swe-agent-id")},
						AgentAssignment: &AgentAssignmentInput{
							BaseRef:            nil,
							CustomAgent:        ptrGitHubv4String(""),
							CustomInstructions: ptrGitHubv4String(""),
							TargetRepositoryID: githubv4.ID("test-repo-id"),
						},
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"updateIssue": map[string]any{
							"issue": map[string]any{
								"id":     githubv4.ID("test-issue-id"),
								"number": githubv4.Int(123),
								"url":    githubv4.String("https://github.com/owner/repo/issues/123"),
							},
						},
					}),
				),
			),
		},
		{
			name: "successful assignment when there are existing assignees",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(123),
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							SuggestedActors struct {
								Nodes []struct {
									Bot struct {
										ID       githubv4.ID
										Login    githubv4.String
										TypeName string `graphql:"__typename"`
									} `graphql:"... on Bot"`
								}
								PageInfo struct {
									HasNextPage bool
									EndCursor   string
								}
							} `graphql:"suggestedActors(first: 100, after: $endCursor, capabilities: CAN_BE_ASSIGNED)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":     githubv4.String("owner"),
						"name":      githubv4.String("repo"),
						"endCursor": (*githubv4.String)(nil),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"suggestedActors": map[string]any{
								"nodes": []any{
									map[string]any{
										"id":         githubv4.ID("copilot-swe-agent-id"),
										"login":      githubv4.String("copilot-swe-agent"),
										"__typename": "Bot",
									},
								},
							},
						},
					}),
				),
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							ID    githubv4.ID
							Issue struct {
								ID        githubv4.ID
								Assignees struct {
									Nodes []struct {
										ID githubv4.ID
									}
								} `graphql:"assignees(first: 100)"`
							} `graphql:"issue(number: $number)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":  githubv4.String("owner"),
						"name":   githubv4.String("repo"),
						"number": githubv4.Int(123),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"id": githubv4.ID("test-repo-id"),
							"issue": map[string]any{
								"id": githubv4.ID("test-issue-id"),
								"assignees": map[string]any{
									"nodes": []any{
										map[string]any{
											"id": githubv4.ID("existing-assignee-id"),
										},
										map[string]any{
											"id": githubv4.ID("existing-assignee-id-2"),
										},
									},
								},
							},
						},
					}),
				),
				githubv4mock.NewMutationMatcher(
					struct {
						UpdateIssue struct {
							Issue struct {
								ID     githubv4.ID
								Number githubv4.Int
								URL    githubv4.String
							}
						} `graphql:"updateIssue(input: $input)"`
					}{},
					UpdateIssueInput{
						ID: githubv4.ID("test-issue-id"),
						AssigneeIDs: []githubv4.ID{
							githubv4.ID("existing-assignee-id"),
							githubv4.ID("existing-assignee-id-2"),
							githubv4.ID("copilot-swe-agent-id"),
						},
						AgentAssignment: &AgentAssignmentInput{
							BaseRef:            nil,
							CustomAgent:        ptrGitHubv4String(""),
							CustomInstructions: ptrGitHubv4String(""),
							TargetRepositoryID: githubv4.ID("test-repo-id"),
						},
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"updateIssue": map[string]any{
							"issue": map[string]any{
								"id":     githubv4.ID("test-issue-id"),
								"number": githubv4.Int(123),
								"url":    githubv4.String("https://github.com/owner/repo/issues/123"),
							},
						},
					}),
				),
			),
		},
		{
			name: "stops paginating suggested actors once copilot bot is found",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(123),
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							SuggestedActors struct {
								Nodes []struct {
									Bot struct {
										ID       githubv4.ID
										Login    githubv4.String
										TypeName string `graphql:"__typename"`
									} `graphql:"... on Bot"`
								}
								PageInfo struct {
									HasNextPage bool
									EndCursor   string
								}
							} `graphql:"suggestedActors(first: 100, after: $endCursor, capabilities: CAN_BE_ASSIGNED)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":     githubv4.String("owner"),
						"name":      githubv4.String("repo"),
						"endCursor": (*githubv4.String)(nil),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"suggestedActors": map[string]any{
								"nodes": []any{
									map[string]any{
										"id":         githubv4.ID("copilot-swe-agent-id"),
										"login":      githubv4.String("copilot-swe-agent"),
										"__typename": "Bot",
									},
								},
								"pageInfo": map[string]any{
									"hasNextPage": true,
									"endCursor":   githubv4.String("next-page-cursor"),
								},
							},
						},
					}),
				),
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							ID    githubv4.ID
							Issue struct {
								ID        githubv4.ID
								Assignees struct {
									Nodes []struct {
										ID githubv4.ID
									}
								} `graphql:"assignees(first: 100)"`
							} `graphql:"issue(number: $number)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":  githubv4.String("owner"),
						"name":   githubv4.String("repo"),
						"number": githubv4.Int(123),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"id": githubv4.ID("test-repo-id"),
							"issue": map[string]any{
								"id": githubv4.ID("test-issue-id"),
								"assignees": map[string]any{
									"nodes": []any{},
								},
							},
						},
					}),
				),
				githubv4mock.NewMutationMatcher(
					struct {
						UpdateIssue struct {
							Issue struct {
								ID     githubv4.ID
								Number githubv4.Int
								URL    githubv4.String
							}
						} `graphql:"updateIssue(input: $input)"`
					}{},
					UpdateIssueInput{
						ID:          githubv4.ID("test-issue-id"),
						AssigneeIDs: []githubv4.ID{githubv4.ID("copilot-swe-agent-id")},
						AgentAssignment: &AgentAssignmentInput{
							BaseRef:            nil,
							CustomAgent:        ptrGitHubv4String(""),
							CustomInstructions: ptrGitHubv4String(""),
							TargetRepositoryID: githubv4.ID("test-repo-id"),
						},
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"updateIssue": map[string]any{
							"issue": map[string]any{
								"id":     githubv4.ID("test-issue-id"),
								"number": githubv4.Int(123),
								"url":    githubv4.String("https://github.com/owner/repo/issues/123"),
							},
						},
					}),
				),
			),
		},
		{
			name: "copilot bot not on first page of suggested actors",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(123),
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				// First page of suggested actors
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							SuggestedActors struct {
								Nodes []struct {
									Bot struct {
										ID       githubv4.ID
										Login    githubv4.String
										TypeName string `graphql:"__typename"`
									} `graphql:"... on Bot"`
								}
								PageInfo struct {
									HasNextPage bool
									EndCursor   string
								}
							} `graphql:"suggestedActors(first: 100, after: $endCursor, capabilities: CAN_BE_ASSIGNED)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":     githubv4.String("owner"),
						"name":      githubv4.String("repo"),
						"endCursor": (*githubv4.String)(nil),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"suggestedActors": map[string]any{
								"nodes": pageOfFakeBots(100),
								"pageInfo": map[string]any{
									"hasNextPage": true,
									"endCursor":   githubv4.String("next-page-cursor"),
								},
							},
						},
					}),
				),
				// Second page of suggested actors
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							SuggestedActors struct {
								Nodes []struct {
									Bot struct {
										ID       githubv4.ID
										Login    githubv4.String
										TypeName string `graphql:"__typename"`
									} `graphql:"... on Bot"`
								}
								PageInfo struct {
									HasNextPage bool
									EndCursor   string
								}
							} `graphql:"suggestedActors(first: 100, after: $endCursor, capabilities: CAN_BE_ASSIGNED)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":     githubv4.String("owner"),
						"name":      githubv4.String("repo"),
						"endCursor": githubv4.String("next-page-cursor"),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"suggestedActors": map[string]any{
								"nodes": []any{
									map[string]any{
										"id":         githubv4.ID("copilot-swe-agent-id"),
										"login":      githubv4.String("copilot-swe-agent"),
										"__typename": "Bot",
									},
								},
							},
						},
					}),
				),
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							ID    githubv4.ID
							Issue struct {
								ID        githubv4.ID
								Assignees struct {
									Nodes []struct {
										ID githubv4.ID
									}
								} `graphql:"assignees(first: 100)"`
							} `graphql:"issue(number: $number)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":  githubv4.String("owner"),
						"name":   githubv4.String("repo"),
						"number": githubv4.Int(123),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"id": githubv4.ID("test-repo-id"),
							"issue": map[string]any{
								"id": githubv4.ID("test-issue-id"),
								"assignees": map[string]any{
									"nodes": []any{},
								},
							},
						},
					}),
				),
				githubv4mock.NewMutationMatcher(
					struct {
						UpdateIssue struct {
							Issue struct {
								ID     githubv4.ID
								Number githubv4.Int
								URL    githubv4.String
							}
						} `graphql:"updateIssue(input: $input)"`
					}{},
					UpdateIssueInput{
						ID:          githubv4.ID("test-issue-id"),
						AssigneeIDs: []githubv4.ID{githubv4.ID("copilot-swe-agent-id")},
						AgentAssignment: &AgentAssignmentInput{
							BaseRef:            nil,
							CustomAgent:        ptrGitHubv4String(""),
							CustomInstructions: ptrGitHubv4String(""),
							TargetRepositoryID: githubv4.ID("test-repo-id"),
						},
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"updateIssue": map[string]any{
							"issue": map[string]any{
								"id":     githubv4.ID("test-issue-id"),
								"number": githubv4.Int(123),
								"url":    githubv4.String("https://github.com/owner/repo/issues/123"),
							},
						},
					}),
				),
			),
		},
		{
			name: "copilot not a suggested actor",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(123),
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							SuggestedActors struct {
								Nodes []struct {
									Bot struct {
										ID       githubv4.ID
										Login    githubv4.String
										TypeName string `graphql:"__typename"`
									} `graphql:"... on Bot"`
								}
								PageInfo struct {
									HasNextPage bool
									EndCursor   string
								}
							} `graphql:"suggestedActors(first: 100, after: $endCursor, capabilities: CAN_BE_ASSIGNED)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":     githubv4.String("owner"),
						"name":      githubv4.String("repo"),
						"endCursor": (*githubv4.String)(nil),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"suggestedActors": map[string]any{
								"nodes": []any{},
							},
						},
					}),
				),
			),
			expectToolError:    true,
			expectedToolErrMsg: "copilot isn't available as an assignee for this issue. Please inform the user to visit https://docs.github.com/en/copilot/concepts/agents/cloud-agent/about-cloud-agent for more information.",
		},
		{
			name: "successful assignment with base_ref specified",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(123),
				"base_ref":     "feature-branch",
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							SuggestedActors struct {
								Nodes []struct {
									Bot struct {
										ID       githubv4.ID
										Login    githubv4.String
										TypeName string `graphql:"__typename"`
									} `graphql:"... on Bot"`
								}
								PageInfo struct {
									HasNextPage bool
									EndCursor   string
								}
							} `graphql:"suggestedActors(first: 100, after: $endCursor, capabilities: CAN_BE_ASSIGNED)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":     githubv4.String("owner"),
						"name":      githubv4.String("repo"),
						"endCursor": (*githubv4.String)(nil),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"suggestedActors": map[string]any{
								"nodes": []any{
									map[string]any{
										"id":         githubv4.ID("copilot-swe-agent-id"),
										"login":      githubv4.String("copilot-swe-agent"),
										"__typename": "Bot",
									},
								},
							},
						},
					}),
				),
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							ID    githubv4.ID
							Issue struct {
								ID        githubv4.ID
								Assignees struct {
									Nodes []struct {
										ID githubv4.ID
									}
								} `graphql:"assignees(first: 100)"`
							} `graphql:"issue(number: $number)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":  githubv4.String("owner"),
						"name":   githubv4.String("repo"),
						"number": githubv4.Int(123),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"id": githubv4.ID("test-repo-id"),
							"issue": map[string]any{
								"id": githubv4.ID("test-issue-id"),
								"assignees": map[string]any{
									"nodes": []any{},
								},
							},
						},
					}),
				),
				githubv4mock.NewMutationMatcher(
					struct {
						UpdateIssue struct {
							Issue struct {
								ID     githubv4.ID
								Number githubv4.Int
								URL    githubv4.String
							}
						} `graphql:"updateIssue(input: $input)"`
					}{},
					UpdateIssueInput{
						ID:          githubv4.ID("test-issue-id"),
						AssigneeIDs: []githubv4.ID{githubv4.ID("copilot-swe-agent-id")},
						AgentAssignment: &AgentAssignmentInput{
							BaseRef:            ptrGitHubv4String("feature-branch"),
							CustomAgent:        ptrGitHubv4String(""),
							CustomInstructions: ptrGitHubv4String(""),
							TargetRepositoryID: githubv4.ID("test-repo-id"),
						},
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"updateIssue": map[string]any{
							"issue": map[string]any{
								"id":     githubv4.ID("test-issue-id"),
								"number": githubv4.Int(123),
								"url":    githubv4.String("https://github.com/owner/repo/issues/123"),
							},
						},
					}),
				),
			),
		},
		{
			name: "successful assignment with custom_instructions specified",
			requestArgs: map[string]any{
				"owner":               "owner",
				"repo":                "repo",
				"issue_number":        float64(123),
				"custom_instructions": "Please ensure all code follows PEP 8 style guidelines and includes comprehensive docstrings",
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							SuggestedActors struct {
								Nodes []struct {
									Bot struct {
										ID       githubv4.ID
										Login    githubv4.String
										TypeName string `graphql:"__typename"`
									} `graphql:"... on Bot"`
								}
								PageInfo struct {
									HasNextPage bool
									EndCursor   string
								}
							} `graphql:"suggestedActors(first: 100, after: $endCursor, capabilities: CAN_BE_ASSIGNED)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":     githubv4.String("owner"),
						"name":      githubv4.String("repo"),
						"endCursor": (*githubv4.String)(nil),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"suggestedActors": map[string]any{
								"nodes": []any{
									map[string]any{
										"id":         githubv4.ID("copilot-swe-agent-id"),
										"login":      githubv4.String("copilot-swe-agent"),
										"__typename": "Bot",
									},
								},
							},
						},
					}),
				),
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							ID    githubv4.ID
							Issue struct {
								ID        githubv4.ID
								Assignees struct {
									Nodes []struct {
										ID githubv4.ID
									}
								} `graphql:"assignees(first: 100)"`
							} `graphql:"issue(number: $number)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":  githubv4.String("owner"),
						"name":   githubv4.String("repo"),
						"number": githubv4.Int(123),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"id": githubv4.ID("test-repo-id"),
							"issue": map[string]any{
								"id": githubv4.ID("test-issue-id"),
								"assignees": map[string]any{
									"nodes": []any{},
								},
							},
						},
					}),
				),
				githubv4mock.NewMutationMatcher(
					struct {
						UpdateIssue struct {
							Issue struct {
								ID     githubv4.ID
								Number githubv4.Int
								URL    githubv4.String
							}
						} `graphql:"updateIssue(input: $input)"`
					}{},
					UpdateIssueInput{
						ID:          githubv4.ID("test-issue-id"),
						AssigneeIDs: []githubv4.ID{githubv4.ID("copilot-swe-agent-id")},
						AgentAssignment: &AgentAssignmentInput{
							BaseRef:            nil,
							CustomAgent:        ptrGitHubv4String(""),
							CustomInstructions: ptrGitHubv4String("Please ensure all code follows PEP 8 style guidelines and includes comprehensive docstrings"),
							TargetRepositoryID: githubv4.ID("test-repo-id"),
						},
					},
					nil,
					githubv4mock.DataResponse(map[string]any{
						"updateIssue": map[string]any{
							"issue": map[string]any{
								"id":     githubv4.ID("test-issue-id"),
								"number": githubv4.Int(123),
								"url":    githubv4.String("https://github.com/owner/repo/issues/123"),
							},
						},
					}),
				),
			),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {

			t.Parallel()
			// Setup client with mock
			client := githubv4.NewClient(tc.mockedClient)
			deps := BaseDeps{
				GQLClient: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Disable polling in tests to avoid timeouts
			ctx := ContextWithPollConfig(context.Background(), PollConfig{MaxAttempts: 0})
			ctx = ContextWithDeps(ctx, deps)

			// Call handler
			result, err := handler(ctx, &request)
			require.NoError(t, err)

			textContent := getTextResult(t, result)

			if tc.expectToolError {
				require.True(t, result.IsError)
				assert.Contains(t, textContent.Text, tc.expectedToolErrMsg)
				return
			}

			require.False(t, result.IsError, fmt.Sprintf("expected there to be no tool error, text was %s", textContent.Text))

			// Verify the JSON response contains expected fields
			var response map[string]any
			err = json.Unmarshal([]byte(textContent.Text), &response)
			require.NoError(t, err, "response should be valid JSON")
			assert.Equal(t, float64(123), response["issue_number"])
			assert.Equal(t, "https://github.com/owner/repo/issues/123", response["issue_url"])
			assert.Equal(t, "owner", response["owner"])
			assert.Equal(t, "repo", response["repo"])
			assert.Contains(t, response["message"], "successfully assigned copilot to issue")
		})
	}
}

func Test_RequestCopilotReview(t *testing.T) {
	t.Parallel()

	serverTool := RequestCopilotReview(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "request_copilot_review", tool.Name)
	assert.NotEmpty(t, tool.Description)
	schema := tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "pullNumber")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "pullNumber"})

	// Setup mock PR for success case
	mockPR := &github.PullRequest{
		Number:  new(42),
		Title:   new("Test PR"),
		State:   new("open"),
		HTMLURL: new("https://github.com/owner/repo/pull/42"),
		Head: &github.PullRequestBranch{
			SHA: new("abcd1234"),
			Ref: new("feature-branch"),
		},
		Base: &github.PullRequestBranch{
			Ref: new("main"),
		},
		Body: new("This is a test PR"),
		User: &github.User{
			Login: new("testuser"),
		},
		RequestedReviewers: []*github.User{
			{Login: new("copilot-pull-request-reviewer[bot]")},
		},
	}

	tests := []struct {
		name             string
		mockedClient     *http.Client
		requestArgs      map[string]any
		expectError      bool
		expectedErrMsg   string
		unexpectedErrMsg string
	}{
		{
			name: "successful request",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsRequestedReviewersByOwnerByRepoByPullNumber: expect(t, expectations{
					path: "/repos/owner/repo/pulls/1/requested_reviewers",
					requestBody: map[string]any{
						"reviewers": []any{"copilot-pull-request-reviewer[bot]"},
					},
				}).andThen(
					mockResponse(t, http.StatusCreated, mockPR),
				),
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(1),
			},
			expectError: false,
		},
		{
			name: "successful API response without Copilot reviewer",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsRequestedReviewersByOwnerByRepoByPullNumber: expect(t, expectations{
					path: "/repos/owner/repo/pulls/1/requested_reviewers",
					requestBody: map[string]any{
						"reviewers": []any{"copilot-pull-request-reviewer[bot]"},
					},
				}).andThen(
					mockResponse(t, http.StatusCreated, &github.PullRequest{
						RequestedReviewers: []*github.User{
							{Login: new("some-other-reviewer")},
						},
					}),
				),
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(1),
			},
			expectError:    true,
			expectedErrMsg: "Copilot code review was not added to the pull request's requested reviewers",
		},
		{
			name: "request fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsRequestedReviewersByOwnerByRepoByPullNumber: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message": "Not Found"}`))
				}),
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(999),
			},
			expectError:    true,
			expectedErrMsg: "failed to request copilot review",
		},
		{
			name: "pull request author without write access",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsRequestedReviewersByOwnerByRepoByPullNumber: mockResponse(t, http.StatusNotFound, map[string]any{"message": "Not Found"}),
				GetReposByOwnerByRepo: mockResponse(t, http.StatusOK, &github.Repository{
					Name: new("repo"),
					Permissions: &github.RepositoryPermissions{
						Pull: new(true),
						Push: new(false),
					},
				}),
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(1),
			},
			expectError:    true,
			expectedErrMsg: "The authenticated user has no write access to owner/repo",
		},
		{
			name: "forbidden is explained the same way as not found",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsRequestedReviewersByOwnerByRepoByPullNumber: mockResponse(t, http.StatusForbidden, map[string]any{"message": "Forbidden"}),
				GetReposByOwnerByRepo: mockResponse(t, http.StatusOK, &github.Repository{
					Name: new("repo"),
					Permissions: &github.RepositoryPermissions{
						Pull: new(true),
						Push: new(false),
					},
				}),
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(1),
			},
			expectError:    true,
			expectedErrMsg: "The authenticated user has no write access to owner/repo",
		},
		{
			name: "write access present points at the pull request instead",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsRequestedReviewersByOwnerByRepoByPullNumber: mockResponse(t, http.StatusNotFound, map[string]any{"message": "Not Found"}),
				GetReposByOwnerByRepo: mockResponse(t, http.StatusOK, &github.Repository{
					Name: new("repo"),
					Permissions: &github.RepositoryPermissions{
						Pull: new(true),
						Push: new(true),
					},
				}),
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(999),
			},
			expectError:    true,
			expectedErrMsg: "check that pull request #999 exists there",
		},
		{
			name: "unreadable repository",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsRequestedReviewersByOwnerByRepoByPullNumber: mockResponse(t, http.StatusNotFound, map[string]any{"message": "Not Found"}),
				GetReposByOwnerByRepo: mockResponse(t, http.StatusNotFound, map[string]any{"message": "Not Found"}),
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(1),
			},
			expectError:    true,
			expectedErrMsg: "owner/repo could not be read with the current credentials",
		},
		{
			name: "server error is not explained as a permission problem",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsRequestedReviewersByOwnerByRepoByPullNumber: mockResponse(t, http.StatusInternalServerError, map[string]any{"message": "Internal Server Error"}),
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(1),
			},
			expectError:      true,
			expectedErrMsg:   "failed to request copilot review",
			unexpectedErrMsg: "write access",
		},
		{
			name: "rate limited forbidden is not explained as a permission problem",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposPullsRequestedReviewersByOwnerByRepoByPullNumber: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`{"message": "API rate limit exceeded"}`))
				},
				GetReposByOwnerByRepo: func(_ http.ResponseWriter, _ *http.Request) {
					t.Error("repository should not be read while rate limited")
				},
			}),
			requestArgs: map[string]any{
				"owner":      "owner",
				"repo":       "repo",
				"pullNumber": float64(1),
			},
			expectError:      true,
			expectedErrMsg:   "rate limit exceeded",
			unexpectedErrMsg: "write access",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			client := mustNewGHClient(t, tc.mockedClient)
			serverTool := RequestCopilotReview(translations.NullTranslationHelper)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)

			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				if tc.unexpectedErrMsg != "" {
					assert.NotContains(t, errorContent.Text, tc.unexpectedErrMsg)
				}
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)
			assert.NotNil(t, result)
			assert.Len(t, result.Content, 1)

			textContent := getTextResult(t, result)
			require.Equal(t, "", textContent.Text)
		})
	}
}

func TestAssignCopilotToIssueWithIntent(t *testing.T) {
	t.Parallel()

	serverTool := AssignCopilotToIssueWithIntent(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	assert.Equal(t, "assign_copilot_to_issue_with_intent", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Equal(t, "copilot_issue_intents", string(serverTool.Toolset.ID),
		"tool must live in the non-default copilot_issue_intents toolset")
	assert.False(t, serverTool.Toolset.Default,
		"copilot_issue_intents toolset must not be a default toolset")

	require.NotNil(t, tool.Annotations)
	assert.False(t, tool.Annotations.ReadOnlyHint, "tool must not be read-only")

	schema := tool.InputSchema.(*jsonschema.Schema)
	for _, prop := range []string{
		"owner", "repo", "issue_number",
		"base_ref", "custom_instructions",
		"rationale", "confidence", "is_suggestion",
	} {
		assert.Contains(t, schema.Properties, prop)
	}
	assert.ElementsMatch(t, schema.Required, []string{
		"owner", "repo", "issue_number",
		"rationale", "confidence", "is_suggestion",
	})

	rationaleSchema := schema.Properties["rationale"]
	require.NotNil(t, rationaleSchema.MaxLength)
	assert.Equal(t, 280, *rationaleSchema.MaxLength)

	confidenceSchema := schema.Properties["confidence"]
	assert.ElementsMatch(t, confidenceSchema.Enum, []any{"LOW", "MEDIUM", "HIGH"})

	// Common query mocks reused across happy-path scenarios.
	suggestedActorsMatcher := func() githubv4mock.Matcher {
		return githubv4mock.NewQueryMatcher(
			struct {
				Repository struct {
					SuggestedActors struct {
						Nodes []struct {
							Bot struct {
								ID       githubv4.ID
								Login    githubv4.String
								TypeName string `graphql:"__typename"`
							} `graphql:"... on Bot"`
						}
						PageInfo struct {
							HasNextPage bool
							EndCursor   string
						}
					} `graphql:"suggestedActors(first: 100, after: $endCursor, capabilities: CAN_BE_ASSIGNED)"`
				} `graphql:"repository(owner: $owner, name: $name)"`
			}{},
			map[string]any{
				"owner":     githubv4.String("owner"),
				"name":      githubv4.String("repo"),
				"endCursor": (*githubv4.String)(nil),
			},
			githubv4mock.DataResponse(map[string]any{
				"repository": map[string]any{
					"suggestedActors": map[string]any{
						"nodes": []any{
							map[string]any{
								"id":         githubv4.ID("copilot-swe-agent-id"),
								"login":      githubv4.String("copilot-swe-agent"),
								"__typename": "Bot",
							},
						},
					},
				},
			}),
		)
	}

	getIssueMatcher := func(existingAssignees []any) githubv4mock.Matcher {
		return githubv4mock.NewQueryMatcher(
			struct {
				Repository struct {
					ID    githubv4.ID
					Issue struct {
						ID        githubv4.ID
						Assignees struct {
							Nodes []struct {
								ID githubv4.ID
							}
						} `graphql:"assignees(first: 100)"`
					} `graphql:"issue(number: $number)"`
				} `graphql:"repository(owner: $owner, name: $name)"`
			}{},
			map[string]any{
				"owner":  githubv4.String("owner"),
				"name":   githubv4.String("repo"),
				"number": githubv4.Int(123),
			},
			githubv4mock.DataResponse(map[string]any{
				"repository": map[string]any{
					"id": githubv4.ID("test-repo-id"),
					"issue": map[string]any{
						"id": githubv4.ID("test-issue-id"),
						"assignees": map[string]any{
							"nodes": existingAssignees,
						},
					},
				},
			}),
		)
	}

	mutationMatcher := func(input UpdateIssueInput) githubv4mock.Matcher {
		return githubv4mock.NewMutationMatcher(
			struct {
				UpdateIssue struct {
					Issue struct {
						ID     githubv4.ID
						Number githubv4.Int
						URL    githubv4.String
					}
				} `graphql:"updateIssue(input: $input)"`
			}{},
			input,
			nil,
			githubv4mock.DataResponse(map[string]any{
				"updateIssue": map[string]any{
					"issue": map[string]any{
						"id":     githubv4.ID("test-issue-id"),
						"number": githubv4.Int(123),
						"url":    githubv4.String("https://github.com/owner/repo/issues/123"),
					},
				},
			}),
		)
	}

	ptrStr := func(s string) *githubv4.String { v := githubv4.String(s); return &v }
	ptrBool := func(b bool) *githubv4.Boolean { v := githubv4.Boolean(b); return &v }
	ptrConfidence := func(c AssignmentConfidenceLevel) *AssignmentConfidenceLevel { return &c }

	tests := []struct {
		name               string
		requestArgs        map[string]any
		mockedClient       *http.Client
		expectToolError    bool
		expectedToolErrMsg string
		expectSuggestion   bool
	}{
		{
			name: "missing owner is rejected",
			requestArgs: map[string]any{
				"repo":          "repo",
				"issue_number":  float64(123),
				"rationale":     "Well-scoped task.",
				"confidence":    "HIGH",
				"is_suggestion": false,
			},
			mockedClient:       githubv4mock.NewMockedHTTPClient(),
			expectToolError:    true,
			expectedToolErrMsg: "missing required parameter: owner",
		},
		{
			name: "direct assignment with rationale and confidence preserves existing assignees",
			requestArgs: map[string]any{
				"owner":         "owner",
				"repo":          "repo",
				"issue_number":  float64(123),
				"rationale":     "Well-scoped task with clear acceptance criteria.",
				"confidence":    "HIGH",
				"is_suggestion": false,
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				suggestedActorsMatcher(),
				getIssueMatcher([]any{
					map[string]any{"id": githubv4.ID("existing-assignee-id")},
				}),
				mutationMatcher(UpdateIssueInput{
					ID: githubv4.ID("test-issue-id"),
					Assignees: []AssigneeUpdateInput{
						{ActorID: githubv4.ID("existing-assignee-id")},
						{
							ActorID:    githubv4.ID("copilot-swe-agent-id"),
							Rationale:  ptrStr("Well-scoped task with clear acceptance criteria."),
							Confidence: ptrConfidence(AssignmentConfidenceLevelHigh),
							Suggest:    ptrBool(false),
						},
					},
					AgentAssignment: &AgentAssignmentInput{
						CustomAgent:        ptrStr(""),
						CustomInstructions: ptrStr(""),
						TargetRepositoryID: githubv4.ID("test-repo-id"),
					},
				}),
			),
		},
		{
			name: "direct assignment with base_ref and custom_instructions",
			requestArgs: map[string]any{
				"owner":               "owner",
				"repo":                "repo",
				"issue_number":        float64(123),
				"base_ref":            "feature-branch",
				"custom_instructions": "Follow PEP 8.",
				"rationale":           "Task benefits from a linting-focused agent.",
				"confidence":          "medium",
				"is_suggestion":       false,
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				suggestedActorsMatcher(),
				getIssueMatcher([]any{}),
				mutationMatcher(UpdateIssueInput{
					ID: githubv4.ID("test-issue-id"),
					Assignees: []AssigneeUpdateInput{
						{
							ActorID:    githubv4.ID("copilot-swe-agent-id"),
							Rationale:  ptrStr("Task benefits from a linting-focused agent."),
							Confidence: ptrConfidence(AssignmentConfidenceLevelMedium),
							Suggest:    ptrBool(false),
						},
					},
					AgentAssignment: &AgentAssignmentInput{
						BaseRef:            ptrStr("feature-branch"),
						CustomAgent:        ptrStr(""),
						CustomInstructions: ptrStr("Follow PEP 8."),
						TargetRepositoryID: githubv4.ID("test-repo-id"),
					},
				}),
			),
		},
		{
			name: "suggestion path omits agentAssignment and returns suggestion-shaped result",
			requestArgs: map[string]any{
				"owner":         "owner",
				"repo":          "repo",
				"issue_number":  float64(123),
				"rationale":     "Looks like a good candidate.",
				"confidence":    "LOW",
				"is_suggestion": true,
				// base_ref and custom_instructions should be ignored when is_suggestion=true.
				"base_ref":            "feature-branch",
				"custom_instructions": "should be ignored",
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				suggestedActorsMatcher(),
				getIssueMatcher([]any{}),
				mutationMatcher(UpdateIssueInput{
					ID: githubv4.ID("test-issue-id"),
					Assignees: []AssigneeUpdateInput{
						{
							ActorID:    githubv4.ID("copilot-swe-agent-id"),
							Rationale:  ptrStr("Looks like a good candidate."),
							Confidence: ptrConfidence(AssignmentConfidenceLevelLow),
							Suggest:    ptrBool(true),
						},
					},
				}),
			),
			expectSuggestion: true,
		},
		{
			name: "existing copilot assignee is deduplicated from preserved assignees",
			requestArgs: map[string]any{
				"owner":         "owner",
				"repo":          "repo",
				"issue_number":  float64(123),
				"rationale":     "Already assigned; refreshing intent.",
				"confidence":    "HIGH",
				"is_suggestion": false,
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				suggestedActorsMatcher(),
				getIssueMatcher([]any{
					map[string]any{"id": githubv4.ID("existing-assignee-id")},
					map[string]any{"id": githubv4.ID("copilot-swe-agent-id")},
				}),
				// Expect copilot to appear only once, carrying the intent metadata.
				mutationMatcher(UpdateIssueInput{
					ID: githubv4.ID("test-issue-id"),
					Assignees: []AssigneeUpdateInput{
						{ActorID: githubv4.ID("existing-assignee-id")},
						{
							ActorID:    githubv4.ID("copilot-swe-agent-id"),
							Rationale:  ptrStr("Already assigned; refreshing intent."),
							Confidence: ptrConfidence(AssignmentConfidenceLevelHigh),
							Suggest:    ptrBool(false),
						},
					},
					AgentAssignment: &AgentAssignmentInput{
						CustomAgent:        ptrStr(""),
						CustomInstructions: ptrStr(""),
						TargetRepositoryID: githubv4.ID("test-repo-id"),
					},
				}),
			),
		},
		{
			name: "missing rationale is rejected",
			requestArgs: map[string]any{
				"owner":         "owner",
				"repo":          "repo",
				"issue_number":  float64(123),
				"confidence":    "HIGH",
				"is_suggestion": false,
			},
			mockedClient:       githubv4mock.NewMockedHTTPClient(),
			expectToolError:    true,
			expectedToolErrMsg: "rationale is required",
		},
		{
			name: "rationale exceeding 280 characters is rejected",
			requestArgs: map[string]any{
				"owner":         "owner",
				"repo":          "repo",
				"issue_number":  float64(123),
				"rationale":     strings.Repeat("a", 281),
				"confidence":    "HIGH",
				"is_suggestion": false,
			},
			mockedClient:       githubv4mock.NewMockedHTTPClient(),
			expectToolError:    true,
			expectedToolErrMsg: "rationale must be 280 characters or less",
		},
		{
			name: "missing confidence is rejected",
			requestArgs: map[string]any{
				"owner":         "owner",
				"repo":          "repo",
				"issue_number":  float64(123),
				"rationale":     "A good candidate.",
				"is_suggestion": false,
			},
			mockedClient:       githubv4mock.NewMockedHTTPClient(),
			expectToolError:    true,
			expectedToolErrMsg: "confidence is required",
		},
		{
			name: "missing is_suggestion is rejected",
			requestArgs: map[string]any{
				"owner":        "owner",
				"repo":         "repo",
				"issue_number": float64(123),
				"rationale":    "A good candidate.",
				"confidence":   "HIGH",
			},
			mockedClient:       githubv4mock.NewMockedHTTPClient(),
			expectToolError:    true,
			expectedToolErrMsg: "is_suggestion is required",
		},
		{
			name: "invalid confidence value is rejected",
			requestArgs: map[string]any{
				"owner":         "owner",
				"repo":          "repo",
				"issue_number":  float64(123),
				"rationale":     "A good candidate.",
				"confidence":    "SUPER_HIGH",
				"is_suggestion": false,
			},
			mockedClient:       githubv4mock.NewMockedHTTPClient(),
			expectToolError:    true,
			expectedToolErrMsg: "confidence must be one of: LOW, MEDIUM, HIGH",
		},
		{
			name: "copilot not a suggested actor",
			requestArgs: map[string]any{
				"owner":         "owner",
				"repo":          "repo",
				"issue_number":  float64(123),
				"rationale":     "A good candidate.",
				"confidence":    "HIGH",
				"is_suggestion": false,
			},
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					struct {
						Repository struct {
							SuggestedActors struct {
								Nodes []struct {
									Bot struct {
										ID       githubv4.ID
										Login    githubv4.String
										TypeName string `graphql:"__typename"`
									} `graphql:"... on Bot"`
								}
								PageInfo struct {
									HasNextPage bool
									EndCursor   string
								}
							} `graphql:"suggestedActors(first: 100, after: $endCursor, capabilities: CAN_BE_ASSIGNED)"`
						} `graphql:"repository(owner: $owner, name: $name)"`
					}{},
					map[string]any{
						"owner":     githubv4.String("owner"),
						"name":      githubv4.String("repo"),
						"endCursor": (*githubv4.String)(nil),
					},
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"suggestedActors": map[string]any{
								"nodes": []any{},
							},
						},
					}),
				),
			),
			expectToolError:    true,
			expectedToolErrMsg: "copilot isn't available as an assignee for this issue",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			client := githubv4.NewClient(tc.mockedClient)
			deps := BaseDeps{GQLClient: client}
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)

			// Disable polling for direct-assignment paths.
			ctx := ContextWithPollConfig(context.Background(), PollConfig{MaxAttempts: 0})
			ctx = ContextWithDeps(ctx, deps)

			result, err := handler(ctx, &request)
			require.NoError(t, err)

			textContent := getTextResult(t, result)

			if tc.expectToolError {
				require.True(t, result.IsError, "expected tool error, got: %s", textContent.Text)
				assert.Contains(t, textContent.Text, tc.expectedToolErrMsg)
				return
			}

			require.False(t, result.IsError, "unexpected tool error: %s", textContent.Text)

			var response map[string]any
			require.NoError(t, json.Unmarshal([]byte(textContent.Text), &response), "response should be valid JSON")
			assert.Equal(t, float64(123), response["issue_number"])
			assert.Equal(t, "https://github.com/owner/repo/issues/123", response["issue_url"])
			assert.Equal(t, "owner", response["owner"])
			assert.Equal(t, "repo", response["repo"])

			if tc.expectSuggestion {
				assert.Equal(t, true, response["is_suggestion"])
				assert.Contains(t, response["message"], "pending copilot assignment suggestion")
				assert.NotContains(t, response, "pull_request",
					"suggestion path must not claim PR creation")
				assert.NotContains(t, response, "note",
					"suggestion path must not include the PR-pending note")
			} else {
				assert.Equal(t, false, response["is_suggestion"])
				assert.Contains(t, response["message"], "successfully assigned copilot to issue")
			}
		})
	}
}

func TestFindLinkedCopilotPR(t *testing.T) {
	t.Parallel()

	type timelineQuery struct {
		Repository struct {
			Issue struct {
				TimelineItems struct {
					Nodes []struct {
						TypeName             string `graphql:"__typename"`
						CrossReferencedEvent struct {
							Source struct {
								PullRequest struct {
									Number    int
									URL       string
									Title     string
									State     string
									CreatedAt githubv4.DateTime
									Author    struct {
										Login string
									}
								} `graphql:"... on PullRequest"`
							}
						} `graphql:"... on CrossReferencedEvent"`
					}
				} `graphql:"timelineItems(last: 20, itemTypes: [CROSS_REFERENCED_EVENT])"`
			} `graphql:"issue(number: $number)"`
		} `graphql:"repository(owner: $owner, name: $name)"`
	}

	assignmentTime := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
	olderCreatedAt := assignmentTime.Add(-10 * time.Minute)
	earlierCreatedAt := assignmentTime.Add(2 * time.Minute)
	latestCreatedAt := assignmentTime.Add(5 * time.Minute)

	expectedVars := map[string]any{
		"owner":  githubv4.String("owner"),
		"name":   githubv4.String("repo"),
		"number": githubv4.Int(123),
	}

	t.Run("queries last 20 cross-references and returns newest copilot PR after assignment", func(t *testing.T) {
		t.Parallel()

		mockedClient := githubv4mock.NewMockedHTTPClient(
			githubv4mock.NewQueryMatcher(
				timelineQuery{},
				expectedVars,
				githubv4mock.DataResponse(map[string]any{
					"repository": map[string]any{
						"issue": map[string]any{
							"timelineItems": map[string]any{
								"nodes": []any{
									map[string]any{
										"__typename": "CrossReferencedEvent",
										"source": map[string]any{
											"number":    10,
											"url":       "https://github.com/owner/repo/pull/10",
											"title":     "Older Copilot PR",
											"state":     "CLOSED",
											"createdAt": olderCreatedAt.Format(time.RFC3339),
											"author": map[string]any{
												"login": "copilot-swe-agent",
											},
										},
									},
									map[string]any{
										"__typename": "CrossReferencedEvent",
										"source": map[string]any{
											"number":    20,
											"url":       "https://github.com/owner/repo/pull/20",
											"title":     "Human PR",
											"state":     "OPEN",
											"createdAt": earlierCreatedAt.Format(time.RFC3339),
											"author": map[string]any{
												"login": "octocat",
											},
										},
									},
									map[string]any{
										"__typename": "CrossReferencedEvent",
										"source": map[string]any{
											"number":    30,
											"url":       "https://github.com/owner/repo/pull/30",
											"title":     "Earlier Copilot PR",
											"state":     "CLOSED",
											"createdAt": earlierCreatedAt.Format(time.RFC3339),
											"author": map[string]any{
												"login": "copilot-swe-agent",
											},
										},
									},
									map[string]any{
										"__typename": "CrossReferencedEvent",
										"source": map[string]any{
											"number":    40,
											"url":       "https://github.com/owner/repo/pull/40",
											"title":     "Latest Copilot PR",
											"state":     "OPEN",
											"createdAt": latestCreatedAt.Format(time.RFC3339),
											"author": map[string]any{
												"login": "copilot-swe-agent",
											},
										},
									},
								},
							},
						},
					},
				}),
			),
		)

		client := githubv4.NewClient(mockedClient)
		pr, err := findLinkedCopilotPR(t.Context(), client, "owner", "repo", 123, assignmentTime)
		require.NoError(t, err)
		require.NotNil(t, pr)
		assert.Equal(t, 40, pr.Number)
		assert.Equal(t, "https://github.com/owner/repo/pull/40", pr.URL)
		assert.Equal(t, "Latest Copilot PR", pr.Title)
		assert.Equal(t, "OPEN", pr.State)
		assert.True(t, pr.CreatedAt.Equal(latestCreatedAt))
	})

	t.Run("returns nil when no copilot PR was created after assignment", func(t *testing.T) {
		t.Parallel()

		mockedClient := githubv4mock.NewMockedHTTPClient(
			githubv4mock.NewQueryMatcher(
				timelineQuery{},
				expectedVars,
				githubv4mock.DataResponse(map[string]any{
					"repository": map[string]any{
						"issue": map[string]any{
							"timelineItems": map[string]any{
								"nodes": []any{
									map[string]any{
										"__typename": "LabeledEvent",
									},
									map[string]any{
										"__typename": "CrossReferencedEvent",
										"source": map[string]any{
											"number":    10,
											"url":       "https://github.com/owner/repo/pull/10",
											"title":     "Older Copilot PR",
											"state":     "CLOSED",
											"createdAt": olderCreatedAt.Format(time.RFC3339),
											"author": map[string]any{
												"login": "copilot-swe-agent",
											},
										},
									},
									map[string]any{
										"__typename": "CrossReferencedEvent",
										"source": map[string]any{
											"number":    20,
											"url":       "https://github.com/owner/repo/pull/20",
											"title":     "Human PR",
											"state":     "OPEN",
											"createdAt": latestCreatedAt.Format(time.RFC3339),
											"author": map[string]any{
												"login": "octocat",
											},
										},
									},
								},
							},
						},
					},
				}),
			),
		)

		client := githubv4.NewClient(mockedClient)
		pr, err := findLinkedCopilotPR(t.Context(), client, "owner", "repo", 123, assignmentTime)
		require.NoError(t, err)
		assert.Nil(t, pr)
	})
}
