package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func repositoryIdentifierTools() []inventory.ServerTool {
	t := translations.NullTranslationHelper
	return []inventory.ServerTool{
		MarkAllNotificationsRead(t), ManageRepositoryNotificationSubscription(t),
		MergePullRequest(t), UpdatePullRequestBranch(t), CreateOrUpdateFile(t),
	}
}

func repositoryIdentifierArguments() map[string]any {
	return map[string]any{
		"owner": "example-owner", "repo": ".example_repo.git", "action": "watch",
		"pullNumber": "1", "path": "docs/file.txt", "branch": "feature/branch",
		"content": "file content", "message": "Update file",
	}
}

func TestRepositoryIdentifiersRejectBeforeAPI(t *testing.T) {
	for _, protocol := range []string{"2025-11-25", inventory.ProtocolVersionMultiRoundTrip} {
		t.Run(protocol, func(t *testing.T) {
			var requests atomic.Int64
			deps := BaseDeps{Client: mustNewGHClient(t, &http.Client{Transport: recorderTransport{
				handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					requests.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{}`))
				}),
			}})}
			server := mcp.NewServer(&mcp.Implementation{Name: "identifier-test", Version: "v1"}, nil)
			server.AddReceivingMiddleware(InjectDepsMiddleware(deps))
			tools := repositoryIdentifierTools()
			for _, tool := range tools {
				tool.RegisterFunc(server, deps)
			}
			client := connectCommentVisibilityClient(t, server, protocol)
			for _, tool := range tools {
				t.Run(tool.Tool.Name, func(t *testing.T) {
					for _, field := range []string{"owner", "repo"} {
						for _, value := range []string{
							"other/name", `other\name`, "name?query", "name#fragment",
							"name%2fother", "name%2Fother", "name%252fother", "%3f", "%253F",
							"%5c", "%23", "%2e%2e", ".", "..", " name", "name ",
							"name\t", "name\n", "name\x00", "name\u007f", "name\u0085", "name\u00a0",
						} {
							t.Run(fmt.Sprintf("%s=%q", field, value), func(t *testing.T) {
								args := repositoryIdentifierArguments()
								args[field] = value
								before := requests.Load()
								result, err := client.CallTool(context.Background(), &mcp.CallToolParams{
									Name: tool.Tool.Name, Arguments: args,
								})
								require.NoError(t, err)
								assert.True(t, result.IsError)
								require.NotEmpty(t, result.Content)
								assert.Contains(t, result.Content[0].(*mcp.TextContent).Text, "invalid "+field)
								assert.Equal(t, before, requests.Load(), "invalid identifiers must not reach any API, including file preflight")
							})
						}
					}
				})
			}
		})
	}
}

func TestRepositoryIdentifiersDecoderVariants(t *testing.T) {
	for _, protocol := range []string{"2025-11-25", inventory.ProtocolVersionMultiRoundTrip} {
		t.Run(protocol, func(t *testing.T) {
			server := mcp.NewServer(&mcp.Implementation{Name: "identifier-test", Version: "v1"}, nil)
			// No dependencies: neither client creation nor a handler may be reached.
			tools := repositoryIdentifierTools()
			tools = append(tools, GetDiscussion(translations.NullTranslationHelper))
			for _, tool := range tools {
				tool.RegisterFunc(server, nil)
			}
			client := connectCommentVisibilityClient(t, server, protocol)
			for _, tool := range tools {
				for _, field := range []string{"owner", "repo"} {
					for _, key := range []string{field, strings.ToUpper(field), strings.ToUpper(field[:1]) + field[1:]} {
						t.Run(tool.Tool.Name+"/"+key, func(t *testing.T) {
							raw, err := json.Marshal(repositoryIdentifierArguments())
							require.NoError(t, err)
							// Append a duplicate or alternate-case key, including JSON-escaped delimiters.
							for _, suffix := range []string{`"\u002fother\u003f"`, `".."`, `"bad/name", "` + key + `":null`} {
								args := json.RawMessage(string(raw[:len(raw)-1]) + `,"` + key + `":` + suffix + `}`)
								result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: tool.Tool.Name, Arguments: args})
								require.NoError(t, err)
								require.True(t, result.IsError)
								assert.Contains(t, result.Content[0].(*mcp.TextContent).Text, "invalid "+field)
								result, err = tool.Handler(nil)(context.Background(), &mcp.CallToolRequest{
									Params: &mcp.CallToolParamsRaw{Name: tool.Tool.Name, Arguments: args},
								})
								require.NoError(t, err)
								require.True(t, result.IsError)
							}
						})
					}
				}
			}
		})
	}
}

func TestRepositoryIdentifiersPreserveEndpoints(t *testing.T) {
	for _, protocol := range []string{"2025-11-25", inventory.ProtocolVersionMultiRoundTrip} {
		t.Run(protocol, func(t *testing.T) {
			var requests atomic.Int64
			deps := BaseDeps{Client: mustNewGHClient(t, &http.Client{Transport: recorderTransport{
				handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					assert.Empty(t, r.URL.Fragment)
					w.Header().Set("Content-Type", "application/json")
					switch r.Method + " " + r.URL.Path {
					case "PUT /repos/example-owner/.example_repo.git/notifications", "PUT /notifications":
						w.WriteHeader(http.StatusResetContent)
					case "PUT /repos/example-owner/.example_repo.git/subscription":
						_, _ = w.Write([]byte(`{"subscribed":true,"ignored":false}`))
					case "PUT /repos/example-owner/.example_repo.git/pulls/1/merge":
						_, _ = w.Write([]byte(`{"sha":"merged","merged":true,"message":"Merged"}`))
					case "PUT /repos/example-owner/.example_repo.git/pulls/1/update-branch":
						w.WriteHeader(http.StatusAccepted)
						_, _ = w.Write([]byte(`{"message":"Updating"}`))
					case "GET /repos/example-owner/.example_repo.git/contents/docs/file.txt":
						assert.Equal(t, "feature/branch", r.URL.Query().Get("ref"))
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message":"Not Found"}`))
					case "PUT /repos/example-owner/.example_repo.git/contents/docs/file.txt":
						var body struct {
							Branch string `json:"branch"`
						}
						require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
						assert.Equal(t, "feature/branch", body.Branch)
						_, _ = w.Write([]byte(`{"content":{"sha":"blob"},"commit":{"sha":"commit"}}`))
					default:
						t.Errorf("unexpected API request: %s %s", r.Method, r.URL)
						w.WriteHeader(http.StatusBadRequest)
					}
				}),
			}})}
			server := mcp.NewServer(&mcp.Implementation{Name: "identifier-test", Version: "v1"}, nil)
			server.AddReceivingMiddleware(InjectDepsMiddleware(deps))
			tools := repositoryIdentifierTools()
			for _, tool := range tools {
				tool.RegisterFunc(server, deps)
			}
			client := connectCommentVisibilityClient(t, server, protocol)
			for _, tool := range tools {
				t.Run(tool.Tool.Name, func(t *testing.T) {
					before := requests.Load()
					result, err := client.CallTool(context.Background(), &mcp.CallToolParams{
						Name: tool.Tool.Name, Arguments: repositoryIdentifierArguments(),
					})
					require.NoError(t, err)
					require.False(t, result.IsError, "%+v", result.Content)
					count := int64(1)
					if tool.Tool.Name == "create_or_update_file" {
						count = 2
					}
					assert.Equal(t, before+count, requests.Load())
				})
			}
			for _, args := range []map[string]any{
				{}, {"owner": ""}, {"repo": ""}, {"owner": "example-owner"}, {"repo": ".example_repo.git"},
			} {
				before := requests.Load()
				result, err := client.CallTool(context.Background(), &mcp.CallToolParams{
					Name: "mark_all_notifications_read", Arguments: args,
				})
				require.NoError(t, err)
				require.False(t, result.IsError)
				assert.Equal(t, before+1, requests.Load(), "optional notification identifiers retain their omission behavior")
			}
			for _, field := range []string{"owner", "repo"} {
				args := map[string]any{field: "bad/name"}
				before := requests.Load()
				result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "mark_all_notifications_read", Arguments: args})
				require.NoError(t, err)
				require.True(t, result.IsError)
				assert.Equal(t, before, requests.Load(), "invalid partial identifiers must not fall back to all notifications")
			}
			for _, tool := range tools[1:] {
				for _, field := range []string{"owner", "repo"} {
					for _, omit := range []bool{false, true} {
						args := repositoryIdentifierArguments()
						args[field] = ""
						if omit {
							delete(args, field)
						}
						before := requests.Load()
						result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: tool.Tool.Name, Arguments: args})
						require.NoError(t, err)
						require.True(t, result.IsError, "required identifiers must still be required")
						assert.Equal(t, before, requests.Load())
					}
				}
			}
		})
	}
}

func TestRepositoryIdentifiersSharedConstructors(t *testing.T) {
	schema := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{
		"owner": {Type: "string"}, "repo": {Type: "string"},
	}}
	unreachable := func(context.Context, ToolDependencies, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		t.Fatal("invalid identifiers reached the handler")
		return nil, nil
	}
	tools := []inventory.ServerTool{
		NewToolWithSchemaOptions(
			ToolsetMetadataRepos, mcp.Tool{Name: "typed", InputSchema: schema}, inventory.ScopeAccess{},
			inventory.TypedSchemaOptions{Preflight: func(context.Context, *mcp.CallToolRequest) (context.Context, *mcp.CallToolResult, error) {
				t.Fatal("invalid identifiers reached preflight")
				return nil, nil, nil
			}},
			func(ctx context.Context, deps ToolDependencies, req *mcp.CallToolRequest, _ RepositoryInput) (*mcp.CallToolResult, RepositoryMessageOutput, error) {
				result, err := unreachable(ctx, deps, req)
				return result, RepositoryMessageOutput{}, err
			},
		),
		NewTool(ToolsetMetadataRepos, mcp.Tool{Name: "untyped", InputSchema: schema}, inventory.ScopeAccess{},
			func(ctx context.Context, deps ToolDependencies, req *mcp.CallToolRequest, _ RepositoryInput) (*mcp.CallToolResult, any, error) {
				result, err := unreachable(ctx, deps, req)
				return result, nil, err
			}),
		NewToolFromHandler(ToolsetMetadataRepos, mcp.Tool{Name: "raw", InputSchema: schema}, inventory.ScopeAccess{}, unreachable),
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "identifier-test", Version: "v1"}, nil)
	for _, tool := range tools {
		tool.RegisterFunc(server, nil)
	}
	client := connectCommentVisibilityClient(t, server, inventory.ProtocolVersionMultiRoundTrip)
	for _, tool := range tools {
		for _, field := range []string{"owner", "repo"} {
			args := map[string]any{"owner": "owner", "repo": "repo"}
			args[field] = "bad/name"
			raw, err := json.Marshal(args)
			require.NoError(t, err)
			result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: tool.Tool.Name, Arguments: raw})
			require.NoError(t, err)
			require.True(t, result.IsError)
			result, err = tool.Handler(nil)(context.Background(), &mcp.CallToolRequest{
				Params: &mcp.CallToolParamsRaw{Name: tool.Tool.Name, Arguments: raw},
			})
			require.NoError(t, err)
			require.True(t, result.IsError)
		}
	}
}

func TestValidateRepositoryIdentifier(t *testing.T) {
	for _, value := range []string{"", "owner", ".github", "name.with.dots", "name_with-underscores.git", "...", "\u00e9quipe", "\u4ed3\u5e93"} {
		t.Run(fmt.Sprintf("valid=%q", value), func(t *testing.T) {
			assert.NoError(t, ValidateRepositoryIdentifier(value))
		})
	}
	for _, value := range []string{
		".", "..", "/", `\`, "?", "#", "%", "%2f", "%252F", "%3f", "%253F",
		"%5c", "%255c", "%23", "%2523", "%2e", "%252e%252e",
		" name", "name ", "a b", "a\tb", "a\nb", "\r", "\x00", "\x1f", "\x7f", "\u0085", "\u00a0", "\u2003",
	} {
		t.Run(fmt.Sprintf("invalid=%q", value), func(t *testing.T) {
			assert.Error(t, ValidateRepositoryIdentifier(value))
		})
	}
}
