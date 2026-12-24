package github

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/internal/githubv4mock"
	"github.com/github/github-mcp-server/v2/internal/requeststate"
	"github.com/github/github-mcp-server/v2/internal/toolsnaps"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/raw"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/shurcooL/githubv4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type repositoryRequestCountingTransport struct {
	inner http.RoundTripper
	count int
}

func (t *repositoryRequestCountingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.count++
	return t.inner.RoundTrip(req)
}

type repositoryReadFixture struct {
	contents any
	blobs    map[string][]byte
	trees    map[string]*github.Tree
	inspect  func(*http.Request)
	features []inventory.FeatureFlag
}

func runRepositoryReadFixture(t *testing.T, fixture repositoryReadFixture, args map[string]any) (*mcp.CallToolResult, int) {
	t.Helper()
	backend := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		"": func(w http.ResponseWriter, r *http.Request) {
			if fixture.inspect != nil {
				fixture.inspect(r)
			}
			switch {
			case strings.Contains(r.URL.Path, "/contents/"):
				mockResponse(t, http.StatusOK, fixture.contents)(w, r)
			case strings.Contains(r.URL.Path, "/git/blobs/"):
				sha := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
				content, ok := fixture.blobs[sha]
				require.True(t, ok, "unexpected blob request: %s", sha)
				_, _ = w.Write(content)
			case strings.Contains(r.URL.Path, "/git/trees/"):
				treeish := r.URL.Path[strings.Index(r.URL.Path, "/git/trees/")+len("/git/trees/"):]
				tree, ok := fixture.trees[treeish]
				require.True(t, ok, "unexpected tree request: %s", treeish)
				mockResponse(t, http.StatusOK, tree)(w, r)
			default:
				http.NotFound(w, r)
			}
		},
	})
	counter := &repositoryRequestCountingTransport{inner: backend.Transport}
	client := mustNewGHClient(t, &http.Client{Transport: counter})
	deps := BaseDeps{Client: client, featureChecker: featureCheckerFor(fixture.features...)}
	tool := GetFileContents(translations.NullTranslationHelper)
	handler := tool.Handler(deps)
	request := createMCPRequest(args)
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	return result, counter.count
}

func repositoryPathMetadataFromResult(t *testing.T, result *mcp.CallToolResult) repositoryPathMetadata {
	t.Helper()
	require.NotEmpty(t, result.Content)
	text, ok := result.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	var metadata repositoryPathMetadata
	require.NoError(t, json.Unmarshal([]byte(text.Text), &metadata))
	return metadata
}

func Test_GetFileContents(t *testing.T) {
	// Verify tool definition once
	serverTool := GetFileContents(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "get_file_contents", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "path")
	assert.Contains(t, schema.Properties, "ref")
	assert.Contains(t, schema.Properties, "sha")
	assert.Contains(t, schema.Properties, "fields")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	// Mock response for raw content
	mockRawContent := []byte("# Test Repository\n\nThis is a test repository.")

	// Setup mock directory content for success case
	mockDirContent := []*github.RepositoryContent{
		{
			Type:    new("file"),
			Name:    new("README.md"),
			Path:    new("README.md"),
			SHA:     new(gitBlobSHA(mockRawContent)),
			Size:    new(42),
			HTMLURL: new("https://github.com/owner/repo/blob/main/README.md"),
		},
		{
			Type:    new("dir"),
			Name:    new("src"),
			Path:    new("src"),
			SHA:     new("def456"),
			HTMLURL: new("https://github.com/owner/repo/tree/main/src"),
		},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedResult any
		expectedErrMsg string
		expectStatus   int
		expectedMsg    string // optional: expected message text to verify in result
	}{
		{
			name: "successful text content fetch",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposGitRefByOwnerByRepoByRef: mockResponse(t, http.StatusOK, "{\"ref\": \"refs/heads/main\", \"object\": {\"sha\": \"\"}}"),
				GetReposByOwnerByRepo:            mockResponse(t, http.StatusOK, "{\"name\": \"repo\", \"default_branch\": \"main\"}"),
				GetReposContentsByOwnerByRepoByPath: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
					fileContent := &github.RepositoryContent{
						Name:    new("README.md"),
						Path:    new("README.md"),
						SHA:     new(gitBlobSHA(mockRawContent)),
						Type:    new("file"),
						Content: new(string(mockRawContent)),
						Size:    new(len(mockRawContent)),
					}
					contentBytes, _ := json.Marshal(fileContent)
					_, _ = w.Write(contentBytes)
				},
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"path":  "README.md",
				"ref":   "refs/heads/main",
			},
			expectError: false,
			expectedResult: mcp.ResourceContents{
				URI:      "repo://owner/repo/refs/heads/main/contents/README.md",
				Text:     "# Test Repository\n\nThis is a test repository.",
				MIMEType: "text/plain; charset=utf-8",
			},
			expectedMsg: "SHA: " + gitBlobSHA(mockRawContent),
		},
		{
			name: "successful binary file content fetch (PNG)",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposGitRefByOwnerByRepoByRef: mockResponse(t, http.StatusOK, "{\"ref\": \"refs/heads/main\", \"object\": {\"sha\": \"\"}}"),
				GetReposByOwnerByRepo:            mockResponse(t, http.StatusOK, "{\"name\": \"repo\", \"default_branch\": \"main\"}"),
				GetReposContentsByOwnerByRepoByPath: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
					// PNG magic bytes followed by some data
					pngContent := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01")
					encodedContent := base64.StdEncoding.EncodeToString(pngContent)
					fileContent := &github.RepositoryContent{
						Name:     new("test.png"),
						Path:     new("test.png"),
						SHA:      new(gitBlobSHA(pngContent)),
						Type:     new("file"),
						Content:  new(encodedContent),
						Size:     new(len(pngContent)),
						Encoding: new("base64"),
					}
					contentBytes, _ := json.Marshal(fileContent)
					_, _ = w.Write(contentBytes)
				},
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"path":  "test.png",
				"ref":   "refs/heads/main",
			},
			expectError: false,
			expectedResult: mcp.ResourceContents{
				URI:      "repo://owner/repo/refs/heads/main/contents/test.png",
				Blob:     []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01"),
				MIMEType: "image/png",
			},
		},
		{
			name: "successful binary file content fetch (PDF)",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposGitRefByOwnerByRepoByRef: mockResponse(t, http.StatusOK, "{\"ref\": \"refs/heads/main\", \"object\": {\"sha\": \"\"}}"),
				GetReposByOwnerByRepo:            mockResponse(t, http.StatusOK, "{\"name\": \"repo\", \"default_branch\": \"main\"}"),
				GetReposContentsByOwnerByRepoByPath: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
					// PDF magic bytes
					pdfContent := []byte("%PDF-1.4 fake pdf content")
					encodedContent := base64.StdEncoding.EncodeToString(pdfContent)
					fileContent := &github.RepositoryContent{
						Name:     new("document.pdf"),
						Path:     new("document.pdf"),
						SHA:      new(gitBlobSHA(pdfContent)),
						Type:     new("file"),
						Content:  new(encodedContent),
						Size:     new(len(pdfContent)),
						Encoding: new("base64"),
					}
					contentBytes, _ := json.Marshal(fileContent)
					_, _ = w.Write(contentBytes)
				},
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"path":  "document.pdf",
				"ref":   "refs/heads/main",
			},
			expectError: false,
			expectedResult: mcp.ResourceContents{
				URI:      "repo://owner/repo/refs/heads/main/contents/document.pdf",
				Blob:     []byte("%PDF-1.4 fake pdf content"),
				MIMEType: "application/pdf",
			},
		},
		{
			name: "successful directory content fetch",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposByOwnerByRepo:            mockResponse(t, http.StatusOK, "{\"name\": \"repo\", \"default_branch\": \"main\"}"),
				GetReposGitRefByOwnerByRepoByRef: mockResponse(t, http.StatusOK, "{\"ref\": \"refs/heads/main\", \"object\": {\"sha\": \"\"}}"),
				GetReposContentsByOwnerByRepoByPath: expectQueryParams(t, map[string]string{}).andThen(
					mockResponse(t, http.StatusOK, mockDirContent),
				),
				GetRawReposContentsByOwnerByRepoByPath: expectQueryParams(t, map[string]string{"branch": "main"}).andThen(
					mockResponse(t, http.StatusNotFound, nil),
				),
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"path":  "src/",
			},
			expectError:    false,
			expectedResult: mockDirContent,
		},
		{
			name: "successful text content fetch with leading slash in path",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposGitRefByOwnerByRepoByRef: mockResponse(t, http.StatusOK, "{\"ref\": \"refs/heads/main\", \"object\": {\"sha\": \"\"}}"),
				GetReposByOwnerByRepo:            mockResponse(t, http.StatusOK, "{\"name\": \"repo\", \"default_branch\": \"main\"}"),
				GetReposContentsByOwnerByRepoByPath: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
					// Base64 encode the content as GitHub API does
					encodedContent := base64.StdEncoding.EncodeToString(mockRawContent)
					fileContent := &github.RepositoryContent{
						Name:     new("README.md"),
						Path:     new("README.md"),
						SHA:      new(gitBlobSHA(mockRawContent)),
						Type:     new("file"),
						Content:  new(encodedContent),
						Size:     new(len(mockRawContent)),
						Encoding: new("base64"),
					}
					contentBytes, _ := json.Marshal(fileContent)
					_, _ = w.Write(contentBytes)
				},
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"path":  "/README.md",
				"ref":   "refs/heads/main",
			},
			expectError: false,
			expectedResult: mcp.ResourceContents{
				URI:      "repo://owner/repo/refs/heads/main/contents/README.md",
				Text:     "# Test Repository\n\nThis is a test repository.",
				MIMEType: "text/plain; charset=utf-8",
			},
		},
		{
			name: "successful text content fetch with note when ref falls back to default branch",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposByOwnerByRepo: mockResponse(t, http.StatusOK, "{\"name\": \"repo\", \"default_branch\": \"develop\"}"),
				GetReposGitRefByOwnerByRepoByRef: func(w http.ResponseWriter, r *http.Request) {
					path := strings.ReplaceAll(r.URL.Path, "%2F", "/")
					switch {
					case strings.Contains(path, "heads/main"):
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Not Found"}`))
					case strings.Contains(path, "heads/develop"):
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write([]byte(`{"ref": "refs/heads/develop", "object": {"sha": "abc123def456abc123def456abc123def456abc1", "type": "commit", "url": "https://api.github.com/repos/owner/repo/git/commits/abc123def456abc123def456abc123def456abc1"}}`))
					default:
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Not Found"}`))
					}
				},
				"GET /repos/{owner}/{repo}/git/refs/{ref}": func(w http.ResponseWriter, r *http.Request) {
					path := strings.ReplaceAll(r.URL.Path, "%2F", "/")
					switch {
					case strings.Contains(path, "heads/main"):
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Not Found"}`))
					case strings.Contains(path, "heads/develop"):
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write([]byte(`{"ref": "refs/heads/develop", "object": {"sha": "abc123def456abc123def456abc123def456abc1", "type": "commit", "url": "https://api.github.com/repos/owner/repo/git/commits/abc123def456abc123def456abc123def456abc1"}}`))
					default:
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Not Found"}`))
					}
				},
				"GET /repos/{owner}/{repo}/git/refs/{ref:.*}": func(w http.ResponseWriter, r *http.Request) {
					path := strings.ReplaceAll(r.URL.Path, "%2F", "/")
					switch {
					case strings.Contains(path, "heads/main"):
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Not Found"}`))
					case strings.Contains(path, "heads/develop"):
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write([]byte(`{"ref": "refs/heads/develop", "object": {"sha": "abc123def456abc123def456abc123def456abc1", "type": "commit", "url": "https://api.github.com/repos/owner/repo/git/commits/abc123def456abc123def456abc123def456abc1"}}`))
					default:
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Not Found"}`))
					}
				},
				"GET /repos/owner/repo/git/ref/heads/main": func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message": "Not Found"}`))
				},
				"GET /repos/owner/repo/git/ref/heads/develop": func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"ref": "refs/heads/develop", "object": {"sha": "abc123def456abc123def456abc123def456abc1", "type": "commit", "url": "https://api.github.com/repos/owner/repo/git/commits/abc123def456abc123def456abc123def456abc1"}}`))
				},
				GetReposContentsByOwnerByRepoByPath: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
					// Base64 encode the content as GitHub API does
					encodedContent := base64.StdEncoding.EncodeToString(mockRawContent)
					fileContent := &github.RepositoryContent{
						Name:     new("README.md"),
						Path:     new("README.md"),
						SHA:      new(gitBlobSHA(mockRawContent)),
						Type:     new("file"),
						Content:  new(encodedContent),
						Size:     new(len(mockRawContent)),
						Encoding: new("base64"),
					}
					contentBytes, _ := json.Marshal(fileContent)
					_, _ = w.Write(contentBytes)
				},
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"path":  "README.md",
				"ref":   "main",
			},
			expectError: false,
			expectedResult: mcp.ResourceContents{
				URI:      "repo://owner/repo/sha/abc123def456abc123def456abc123def456abc1/contents/README.md",
				Text:     "# Test Repository\n\nThis is a test repository.",
				MIMEType: "text/plain; charset=utf-8",
			},
			expectedMsg: " Note: the provided ref 'main' does not exist, default branch 'refs/heads/develop' was used instead.",
		},
		{
			name: "large file returns ResourceLink",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposGitRefByOwnerByRepoByRef: mockResponse(t, http.StatusOK, "{\"ref\": \"refs/heads/main\", \"object\": {\"sha\": \"\"}}"),
				GetReposByOwnerByRepo:            mockResponse(t, http.StatusOK, "{\"name\": \"repo\", \"default_branch\": \"main\"}"),
				"GET /repos/owner/repo/git/trees/refs/heads/main": mockResponse(t, http.StatusOK, &github.Tree{
					Entries: []*github.TreeEntry{{
						Path: new("large-file.bin"),
						Mode: new("100644"),
						Type: new("blob"),
						SHA:  new(strings.Repeat("a", 40)),
					}},
				}),
				GetReposContentsByOwnerByRepoByPath: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
					// File larger than 1MB - Contents API returns metadata but no content
					fileContent := &github.RepositoryContent{
						Name:        new("large-file.bin"),
						Path:        new("large-file.bin"),
						SHA:         new(strings.Repeat("a", 40)),
						Type:        new("file"),
						Size:        new(2 * 1024 * 1024), // 2MB
						DownloadURL: new("https://raw.githubusercontent.com/owner/repo/main/large-file.bin"),
					}
					contentBytes, _ := json.Marshal(fileContent)
					_, _ = w.Write(contentBytes)
				},
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"path":  "large-file.bin",
				"ref":   "refs/heads/main",
			},
			expectError: false,
			expectedResult: &mcp.ResourceLink{
				URI:   "repo://owner/repo/refs/heads/main/contents/large-file.bin",
				Name:  "large-file.bin",
				Title: "File: large-file.bin",
			},
		},
		{
			name: "successful empty file content fetch",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposGitRefByOwnerByRepoByRef: mockResponse(t, http.StatusOK, "{\"ref\": \"refs/heads/main\", \"object\": {\"sha\": \"\"}}"),
				GetReposByOwnerByRepo:            mockResponse(t, http.StatusOK, "{\"name\": \"repo\", \"default_branch\": \"main\"}"),
				GetReposContentsByOwnerByRepoByPath: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
					fileContent := &github.RepositoryContent{
						Name:     new(".gitkeep"),
						Path:     new(".gitkeep"),
						SHA:      new(gitBlobSHA(nil)),
						Type:     new("file"),
						Content:  nil,
						Size:     new(0),
						Encoding: new("base64"),
					}
					contentBytes, _ := json.Marshal(fileContent)
					_, _ = w.Write(contentBytes)
				},
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"path":  ".gitkeep",
				"ref":   "refs/heads/main",
			},
			expectError: false,
			expectedResult: mcp.ResourceContents{
				URI:      "repo://owner/repo/refs/heads/main/contents/.gitkeep",
				Text:     "",
				MIMEType: "text/plain",
			},
			expectedMsg: "successfully downloaded empty file",
		},
		{
			name: "content fetch fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposGitRefByOwnerByRepoByRef: mockResponse(t, http.StatusOK, "{\"ref\": \"refs/heads/main\", \"object\": {\"sha\": \"\"}}"),
				GetReposContentsByOwnerByRepoByPath: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message": "Not Found"}`))
				},
				GetRawReposContentsByOwnerByRepoByPath: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message": "Not Found"}`))
				},
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"path":  "nonexistent.md",
				"ref":   "refs/heads/main",
			},
			expectError:    false,
			expectedResult: utils.NewToolResultError("Failed to get file contents. The path does not point to a file or directory, or the file does not exist in the repository."),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			mockRawClient, err := raw.NewClient(client, &url.URL{Scheme: "https", Host: "raw.example.com", Path: "/"})
			require.NoError(t, err)
			deps := BaseDeps{
				Client:    client,
				RawClient: mockRawClient,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				textContent := getErrorResult(t, result)
				assert.Contains(t, textContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			// Use the correct result helper based on the expected type
			switch expected := tc.expectedResult.(type) {
			case mcp.ResourceContents:
				// Handle both text and blob resources
				resource := getResourceResult(t, result)
				assert.Equal(t, expected, *resource)

				wireBytes, err := json.Marshal(result)
				require.NoError(t, err)
				var wireResult struct {
					Content []struct {
						Type     string `json:"type"`
						Resource *struct {
							MIMEType string `json:"mimeType"`
							Text     string `json:"text"`
							Blob     string `json:"blob"`
						} `json:"resource"`
					} `json:"content"`
				}
				require.NoError(t, json.Unmarshal(wireBytes, &wireResult))
				require.Len(t, wireResult.Content, 2)
				require.Equal(t, "resource", wireResult.Content[1].Type)
				require.NotNil(t, wireResult.Content[1].Resource)
				wireResource := wireResult.Content[1].Resource
				require.Equal(t, expected.MIMEType, wireResource.MIMEType)

				if expected.Blob != nil {
					decodedBlob, err := base64.StdEncoding.DecodeString(wireResource.Blob)
					require.NoError(t, err)
					require.Equal(t, expected.Blob, decodedBlob)
					if expected.MIMEType == "image/png" {
						require.True(t, strings.HasPrefix(string(decodedBlob), "\x89PNG\r\n\x1a\n"))
					}
				} else {
					require.Empty(t, wireResource.Blob)
					require.Equal(t, expected.Text, wireResource.Text)
				}

				// If expectedMsg is set, verify the message text
				if tc.expectedMsg != "" {
					require.Len(t, result.Content, 2)
					textContent, ok := result.Content[0].(*mcp.TextContent)
					require.True(t, ok, "expected Content[0] to be TextContent")
					assert.Contains(t, textContent.Text, tc.expectedMsg)
				}
			case []*github.RepositoryContent:
				// Directory content fetch returns a text result (JSON array)
				textContent := getTextResult(t, result)
				var returnedContents []*github.RepositoryContent
				err = json.Unmarshal([]byte(textContent.Text), &returnedContents)
				require.NoError(t, err, "Failed to unmarshal directory content result: %v", textContent.Text)
				assert.Len(t, returnedContents, len(expected))
				for i, content := range returnedContents {
					assert.Equal(t, *expected[i].Name, *content.Name)
					assert.Equal(t, *expected[i].Path, *content.Path)
					assert.Equal(t, *expected[i].Type, *content.Type)
				}
			case *mcp.ResourceLink:
				// Large file returns a ResourceLink
				require.Len(t, result.Content, 2)
				resourceLink, ok := result.Content[1].(*mcp.ResourceLink)
				require.True(t, ok, "expected Content[1] to be ResourceLink")
				assert.Equal(t, expected.URI, resourceLink.URI)
				assert.Equal(t, expected.Name, resourceLink.Name)
				assert.Equal(t, expected.Title, resourceLink.Title)
			case mcp.TextContent:
				textContent := getErrorResult(t, result)
				require.Equal(t, textContent, expected)
			}
		})
	}
}

func Test_GetFileContents_UsesUTF8ResourceURI(t *testing.T) {
	content := []byte("package example")
	sha := strings.Repeat("a", 40)
	result, _ := runRepositoryReadFixture(t, repositoryReadFixture{
		contents: &github.RepositoryContent{
			Name:    new("Þfoo.go"),
			Path:    new("test/Þfoo.go"),
			SHA:     new(gitBlobSHA(content)),
			Type:    new("file"),
			Content: new(string(content)),
			Size:    new(len(content)),
		},
	}, map[string]any{
		"owner": "owner",
		"repo":  "repo",
		"path":  "test/Þfoo.go",
		"sha":   sha,
	})

	resource := getResourceResult(t, result)
	require.Equal(t, "repo://owner/repo/sha/"+sha+"/contents/test/%C3%9Efoo.go", resource.URI)
}

func Test_GetFileContents_DisableEmbeddedResources(t *testing.T) {
	pngBytes := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	binBytes := []byte{0x00, 0x01, 0x02, 0x03, 0xff, 0xfe, 0x00, 0x00}
	textBytes := []byte("package example")

	fileContent := func(name string, data []byte, encode bool) *github.RepositoryContent {
		c := &github.RepositoryContent{
			Name: new(name),
			Path: new(name),
			SHA:  new(gitBlobSHA(data)),
			Type: new("file"),
			Size: new(len(data)),
		}
		if encode {
			c.Encoding = new("base64")
			c.Content = new(base64.StdEncoding.EncodeToString(data))
		} else {
			c.Content = new(string(data))
		}
		return c
	}

	tests := []struct {
		name     string
		file     *github.RepositoryContent
		features []inventory.FeatureFlag
		check    func(t *testing.T, result *mcp.CallToolResult, out *RepositoryContentsOutput)
	}{
		{
			name: "flag off text is embedded resource",
			file: fileContent("a.go", textBytes, false),
			check: func(t *testing.T, result *mcp.CallToolResult, _ *RepositoryContentsOutput) {
				resource := getResourceResult(t, result)
				assert.Equal(t, string(textBytes), resource.Text)
			},
		},
		{
			name: "flag off image is embedded resource",
			file: fileContent("a.png", pngBytes, true),
			check: func(t *testing.T, result *mcp.CallToolResult, _ *RepositoryContentsOutput) {
				resource := getResourceResult(t, result)
				assert.Equal(t, pngBytes, resource.Blob)
			},
		},
		{
			name:     "flag on text is TextContent",
			file:     fileContent("a.go", textBytes, false),
			features: []inventory.FeatureFlag{FeatureFlagDisableEmbeddedResources},
			check: func(t *testing.T, result *mcp.CallToolResult, _ *RepositoryContentsOutput) {
				require.Len(t, result.Content, 2)
				text, ok := result.Content[1].(*mcp.TextContent)
				require.True(t, ok, "got %T", result.Content[1])
				assert.Equal(t, string(textBytes), text.Text)
				assert.Contains(t, text.Meta["mimeType"], "text/")
				assert.Contains(t, text.Meta["uri"], "contents/a.go")
			},
		},
		{
			name:     "flag on image is ImageContent",
			file:     fileContent("a.png", pngBytes, true),
			features: []inventory.FeatureFlag{FeatureFlagDisableEmbeddedResources},
			check: func(t *testing.T, result *mcp.CallToolResult, out *RepositoryContentsOutput) {
				require.Len(t, result.Content, 2)
				img, ok := result.Content[1].(*mcp.ImageContent)
				require.True(t, ok, "got %T", result.Content[1])
				assert.Equal(t, pngBytes, img.Data)
				assert.Equal(t, "image/png", img.MIMEType)
				assert.Equal(t, "image/png", out.Content.Content[1].Resource.Resource.MIMEType)
				assert.Equal(t, base64.StdEncoding.EncodeToString(pngBytes), *out.Content.Content[1].Resource.Resource.Blob)
			},
		},
		{
			name:     "flag on non-image binary stays embedded resource",
			file:     fileContent("a.bin", binBytes, true),
			features: []inventory.FeatureFlag{FeatureFlagDisableEmbeddedResources},
			check: func(t *testing.T, result *mcp.CallToolResult, _ *RepositoryContentsOutput) {
				resource := getResourceResult(t, result)
				assert.Equal(t, binBytes, resource.Blob)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result, _ := runRepositoryReadFixture(t, repositoryReadFixture{contents: tc.file, features: tc.features},
				map[string]any{"owner": "owner", "repo": "repo", "path": tc.file.GetPath(), "sha": strings.Repeat("a", 40)})
			require.False(t, result.IsError)
			out, err := repositoryContentOutput(result)
			require.NoError(t, err)
			tc.check(t, result, out)
		})
	}
}

func Test_GetFileContents_LargeFileUsesUTF8ResourceURI(t *testing.T) {
	sha := strings.Repeat("a", 40)
	result, _ := runRepositoryReadFixture(t, repositoryReadFixture{
		contents: &github.RepositoryContent{
			Name:        new("Þlarge.bin"),
			Path:        new("test/Þlarge.bin"),
			SHA:         new(sha),
			Type:        new("file"),
			Size:        new(2 * 1024 * 1024),
			DownloadURL: new("https://raw.example.com/owner/repo/" + sha + "/test/%C3%9Elarge.bin"),
		},
		trees: map[string]*github.Tree{
			sha: {Entries: []*github.TreeEntry{{
				Path: new("test"),
				Mode: new("040000"),
				Type: new("tree"),
				SHA:  new("b"),
			}}},
			"b": {Entries: []*github.TreeEntry{{
				Path: new("Þlarge.bin"),
				Mode: new("100644"),
				Type: new("blob"),
				SHA:  new(sha),
			}}},
		},
	}, map[string]any{
		"owner": "owner",
		"repo":  "repo",
		"path":  "test/Þlarge.bin",
		"sha":   sha,
	})

	require.Len(t, result.Content, 2)
	resource, ok := result.Content[1].(*mcp.ResourceLink)
	require.True(t, ok)
	require.Equal(t, "repo://owner/repo/sha/"+sha+"/contents/test/%C3%9Elarge.bin", resource.URI)
}

func Test_GetFileContents_SymlinkDisclosure(t *testing.T) {
	commitSHA := strings.Repeat("c", 40)
	args := func(path string) map[string]any {
		return map[string]any{"owner": "owner", "repo": "repo", "path": path, "sha": commitSHA}
	}

	t.Run("normal file remains one request", func(t *testing.T) {
		content := []byte("ordinary content")
		result, requests := runRepositoryReadFixture(t, repositoryReadFixture{
			contents: &github.RepositoryContent{
				Type: new("file"), Path: new("README.md"), SHA: new(gitBlobSHA(content)),
				Content: new(string(content)), Size: new(len(content)),
			},
		}, args("README.md"))
		require.False(t, result.IsError)
		assert.Equal(t, 1, requests)
		assert.Equal(t, string(content), getResourceResult(t, result).Text)
	})

	for _, tc := range []struct {
		name    string
		content []byte
		mime    string
	}{
		{name: "text", content: []byte("resolved text"), mime: "text/plain; charset=utf-8"},
		{name: "binary", content: []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), mime: "image/png"},
	} {
		t.Run("internal "+tc.name, func(t *testing.T) {
			target := "../target/" + tc.name
			linkSHA := gitBlobSHA([]byte(target))
			result, requests := runRepositoryReadFixture(t, repositoryReadFixture{
				contents: &github.RepositoryContent{
					Type: new("file"), Path: new("docs/link"), SHA: new(linkSHA),
					Content:  new(base64.StdEncoding.EncodeToString(tc.content)),
					Encoding: new("base64"), Size: new(len(tc.content)),
				},
				blobs: map[string][]byte{linkSHA: []byte(target)},
			}, args("docs/link"))
			require.False(t, result.IsError)
			assert.Equal(t, 2, requests)
			metadata := repositoryPathMetadataFromResult(t, result)
			assert.Equal(t, "symlink", metadata.Type)
			assert.Equal(t, "docs/link", metadata.Path)
			assert.Equal(t, linkSHA, metadata.SHA)
			assert.Equal(t, target, metadata.Target)
			assert.Equal(t, "target/"+tc.name, metadata.ResolvedTargetPath)
			assert.Equal(t, "dereferenced_target", metadata.Content)
			resource := getResourceResult(t, result)
			assert.Equal(t, tc.mime, resource.MIMEType)
			if tc.name == "text" {
				assert.Equal(t, string(tc.content), resource.Text)
			} else {
				assert.Equal(t, tc.content, resource.Blob)
			}
		})
	}

	t.Run("internal text in a SHA-256 repository", func(t *testing.T) {
		target, content := "../target/text", []byte("resolved text")
		linkSHA := hashGitBlob(sha256.New(), []byte(target))
		require.Len(t, linkSHA, 64)
		result, requests := runRepositoryReadFixture(t, repositoryReadFixture{
			contents: &github.RepositoryContent{
				Type: new("file"), Path: new("docs/link"), SHA: new(linkSHA),
				Content:  new(base64.StdEncoding.EncodeToString(content)),
				Encoding: new("base64"), Size: new(len(content)),
			},
			blobs: map[string][]byte{linkSHA: []byte(target)},
		}, args("docs/link"))
		require.False(t, result.IsError)
		assert.Equal(t, 2, requests)
		metadata := repositoryPathMetadataFromResult(t, result)
		assert.Equal(t, "symlink", metadata.Type)
		assert.Equal(t, linkSHA, metadata.SHA)
		assert.Equal(t, target, metadata.Target)
		assert.Equal(t, "target/text", metadata.ResolvedTargetPath)
		assert.Equal(t, string(content), getResourceResult(t, result).Text)
	})

	t.Run("SHA-256 blob that does not match its ID fails closed", func(t *testing.T) {
		content := []byte("resolved text")
		linkSHA := hashGitBlob(sha256.New(), []byte("../target/text"))
		result, requests := runRepositoryReadFixture(t, repositoryReadFixture{
			contents: &github.RepositoryContent{
				Type: new("file"), Path: new("docs/link"), SHA: new(linkSHA),
				Content: new(string(content)), Size: new(len(content)),
			},
			blobs: map[string][]byte{linkSHA: []byte("../target/other")},
		}, args("docs/link"))
		assert.Equal(t, 2, requests)
		assert.Contains(t, getErrorResult(t, result).Text, "does not match SHA")
	})

	t.Run("explicit dangling or outside link", func(t *testing.T) {
		target := "../../outside"
		result, requests := runRepositoryReadFixture(t, repositoryReadFixture{
			contents: &github.RepositoryContent{
				Type: new("symlink"), Path: new("docs/link"),
				SHA: new(gitBlobSHA([]byte(target))), Target: new(target),
			},
		}, args("docs/link"))
		require.False(t, result.IsError)
		assert.Equal(t, 1, requests)
		metadata := repositoryPathMetadataFromResult(t, result)
		assert.Equal(t, gitBlobSHA([]byte(target)), metadata.SHA)
		assert.Equal(t, target, metadata.Target)
		assert.Empty(t, metadata.ResolvedTargetPath)
		assert.Equal(t, "not_returned", metadata.Content)
		require.Len(t, result.Content, 1)
	})

	t.Run("explicit link returns supplied content", func(t *testing.T) {
		target, content := "target.txt", []byte("resolved")
		result, requests := runRepositoryReadFixture(t, repositoryReadFixture{
			contents: &github.RepositoryContent{
				Type: new("symlink"), Path: new("docs/link"),
				SHA: new(gitBlobSHA([]byte(target))), Target: new(target),
				Content: new(string(content)), Size: new(len(content)),
			},
		}, args("docs/link"))
		require.False(t, result.IsError)
		assert.Equal(t, 1, requests)
		assert.Equal(t, "dereferenced_target", repositoryPathMetadataFromResult(t, result).Content)
		assert.Equal(t, string(content), getResourceResult(t, result).Text)
	})

	t.Run("submodule is explicit", func(t *testing.T) {
		result, requests := runRepositoryReadFixture(t, repositoryReadFixture{
			contents: &github.RepositoryContent{
				Type: new("submodule"), Path: new("vendor/module"),
				SHA: new(strings.Repeat("d", 40)), SubmoduleGitURL: new("https://example.com/module.git"),
			},
		}, args("vendor/module"))
		require.False(t, result.IsError)
		assert.Equal(t, 1, requests)
		metadata := repositoryPathMetadataFromResult(t, result)
		assert.Equal(t, "submodule", metadata.Type)
		assert.Equal(t, "https://example.com/module.git", metadata.GitURL)
	})

	t.Run("SHA-256 repository file remains one request", func(t *testing.T) {
		content := []byte("hello\n")
		result, requests := runRepositoryReadFixture(t, repositoryReadFixture{
			contents: &github.RepositoryContent{
				Type: new("file"), Path: new("README.md"), SHA: new(sha256HelloBlob),
				Content: new(string(content)), Size: new(len(content)),
			},
		}, args("README.md"))
		require.False(t, result.IsError)
		assert.Equal(t, 1, requests)
		assert.Equal(t, string(content), getResourceResult(t, result).Text)
	})

	t.Run("malformed and anomalous mismatches fail closed", func(t *testing.T) {
		content := []byte("resolved")
		result, requests := runRepositoryReadFixture(t, repositoryReadFixture{
			contents: &github.RepositoryContent{
				Type: new("file"), Path: new("bad"), SHA: new("bad-sha"),
				Content: new(string(content)), Size: new(len(content)),
			},
		}, args("bad"))
		assert.Equal(t, 1, requests)
		assert.Contains(t, getErrorResult(t, result).Text, "malformed Git blob SHA")

		pathBlob := []byte("not\na\ntarget")
		pathSHA := gitBlobSHA(pathBlob)
		result, requests = runRepositoryReadFixture(t, repositoryReadFixture{
			contents: &github.RepositoryContent{
				Type: new("file"), Path: new("bad"), SHA: new(pathSHA),
				Content: new(string(content)), Size: new(len(content)),
			},
			blobs: map[string][]byte{pathSHA: pathBlob},
		}, args("bad"))
		assert.Equal(t, 2, requests)
		assert.Contains(t, getErrorResult(t, result).Text, "not a valid internal symbolic link target")
	})
}

// Reference blob IDs for "hello\n" and the empty blob, generated with
// `git init --object-format=sha256` and `git hash-object`.
const (
	sha1HelloBlob   = "ce013625030ba8dba906f756967f9e9ca394464a"
	sha256HelloBlob = "2cf8d83d9ee29543b34a87727421fdecb7e3f3a183d337639025de576db9ebb4"
	sha256EmptyBlob = "473a0f4c3be8a93681a267e3b1e9a7dcda1185436fe141f7749120a303721813"
)

func Test_gitBlobSHAMatches(t *testing.T) {
	hello := []byte("hello\n")
	assert.Equal(t, sha1HelloBlob, gitBlobSHA(hello))
	assert.True(t, gitBlobSHAMatches(hello, sha1HelloBlob))
	assert.True(t, gitBlobSHAMatches(hello, strings.ToUpper(sha256HelloBlob)))
	assert.True(t, gitBlobSHAMatches(hello, sha256HelloBlob))
	assert.True(t, gitBlobSHAMatches(nil, sha256EmptyBlob))
	assert.False(t, gitBlobSHAMatches([]byte("other\n"), sha256HelloBlob))
	assert.False(t, gitBlobSHAMatches(hello, sha256EmptyBlob))
	// A SHA-1 ID zero-padded to 64 characters must not pass as a SHA-256 ID.
	assert.False(t, gitBlobSHAMatches(hello, sha1HelloBlob+strings.Repeat("0", 24)))
}

func Test_GetFileContents_ContentlessRequestCounts(t *testing.T) {
	commitSHA := strings.Repeat("c", 40)
	fileSHA := strings.Repeat("a", 40)
	const largeSize = 2 * 1024 * 1024
	args := func(path string) map[string]any {
		return map[string]any{"owner": "owner", "repo": "repo", "path": path, "sha": commitSHA}
	}

	t.Run("normal large file", func(t *testing.T) {
		result, requests := runRepositoryReadFixture(t, repositoryReadFixture{
			contents: &github.RepositoryContent{
				Type: new("file"), Path: new("large.bin"), SHA: new(fileSHA), Size: new(largeSize),
			},
			trees: map[string]*github.Tree{commitSHA: {Entries: []*github.TreeEntry{
				{Path: new("large.bin"), Mode: new("100644"), Type: new("blob"), SHA: new(fileSHA)},
			}}},
		}, args("large.bin"))
		require.False(t, result.IsError)
		assert.Equal(t, 2, requests)
		_, ok := result.Content[1].(*mcp.ResourceLink)
		require.True(t, ok)
	})

	t.Run("large file with encoding none", func(t *testing.T) {
		result, requests := runRepositoryReadFixture(t, repositoryReadFixture{
			contents: &github.RepositoryContent{
				Type: new("file"), Path: new("large.bin"), SHA: new(fileSHA), Size: new(largeSize),
				Content: new(""), Encoding: new("none"),
			},
			trees: map[string]*github.Tree{commitSHA: {Entries: []*github.TreeEntry{
				{Path: new("large.bin"), Mode: new("100644"), Type: new("blob"), SHA: new(fileSHA)},
			}}},
		}, args("large.bin"))
		require.False(t, result.IsError)
		assert.Equal(t, 2, requests)
		_, ok := result.Content[1].(*mcp.ResourceLink)
		require.True(t, ok)
	})

	t.Run("internal large link uses exact-path tree descent", func(t *testing.T) {
		target := "../target.bin"
		linkSHA := gitBlobSHA([]byte(target))
		result, requests := runRepositoryReadFixture(t, repositoryReadFixture{
			contents: &github.RepositoryContent{
				Type: new("file"), Path: new("docs/link"), SHA: new(linkSHA), Size: new(largeSize),
			},
			blobs: map[string][]byte{linkSHA: []byte(target)},
			trees: map[string]*github.Tree{
				commitSHA: {Entries: []*github.TreeEntry{
					{Path: new("docs"), Mode: new("040000"), Type: new("tree"), SHA: new("docs-tree")},
				}},
				"docs-tree": {Entries: []*github.TreeEntry{
					{Path: new("link"), Mode: new(gitSymlinkMode), Type: new("blob"), SHA: new(linkSHA)},
				}},
			},
			inspect: func(r *http.Request) {
				if strings.Contains(r.URL.Path, "/contents/") {
					assert.Equal(t, commitSHA, r.URL.Query().Get("ref"))
				}
			},
		}, args("docs/link"))
		require.False(t, result.IsError)
		assert.Equal(t, 4, requests)
		metadata := repositoryPathMetadataFromResult(t, result)
		assert.Equal(t, "target.bin", metadata.ResolvedTargetPath)
		assert.Equal(t, "not_returned", metadata.Content)
	})

	t.Run("truncated tree fails closed", func(t *testing.T) {
		result, requests := runRepositoryReadFixture(t, repositoryReadFixture{
			contents: &github.RepositoryContent{
				Type: new("file"), Path: new("large.bin"), SHA: new(fileSHA), Size: new(largeSize),
			},
			trees: map[string]*github.Tree{commitSHA: {Truncated: new(true)}},
		}, args("large.bin"))
		assert.Equal(t, 2, requests)
		assert.Contains(t, getErrorResult(t, result).Text, "truncated")
	})

	t.Run("directory remains one request", func(t *testing.T) {
		result, requests := runRepositoryReadFixture(t, repositoryReadFixture{
			contents: []*github.RepositoryContent{{
				Type: new("file"), Path: new("docs/readme"), SHA: new(fileSHA),
			}},
		}, args("docs"))
		require.False(t, result.IsError)
		assert.Equal(t, 1, requests)
	})
}

func Test_GetFileContents_DirectoryFieldFiltering(t *testing.T) {
	mockDirContent := []*github.RepositoryContent{
		{
			Type:        new("file"),
			Name:        new("README.md"),
			Path:        new("README.md"),
			SHA:         new("abc123"),
			Size:        new(42),
			URL:         new("https://api.github.com/repos/owner/repo/contents/README.md"),
			HTMLURL:     new("https://github.com/owner/repo/blob/main/README.md"),
			DownloadURL: new("https://raw.githubusercontent.com/owner/repo/main/README.md"),
		},
		{
			Type:    new("dir"),
			Name:    new("src"),
			Path:    new("src"),
			SHA:     new("def456"),
			HTMLURL: new("https://github.com/owner/repo/tree/main/src"),
		},
	}

	serverTool := GetFileContents(translations.NullTranslationHelper)
	client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		GetReposByOwnerByRepo:            mockResponse(t, http.StatusOK, "{\"name\": \"repo\", \"default_branch\": \"main\"}"),
		GetReposGitRefByOwnerByRepoByRef: mockResponse(t, http.StatusOK, "{\"ref\": \"refs/heads/main\", \"object\": {\"sha\": \"\"}}"),
		GetReposContentsByOwnerByRepoByPath: expectQueryParams(t, map[string]string{}).andThen(
			mockResponse(t, http.StatusOK, mockDirContent),
		),
		GetRawReposContentsByOwnerByRepoByPath: expectQueryParams(t, map[string]string{"branch": "main"}).andThen(
			mockResponse(t, http.StatusNotFound, nil),
		),
	}))
	deps := BaseDeps{Client: client}
	handler := serverTool.Handler(deps)

	request := createMCPRequest(map[string]any{
		"owner":  "owner",
		"repo":   "repo",
		"path":   "src/",
		"fields": []any{"name", "type"},
	})

	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	require.False(t, result.IsError)

	textContent := getTextResult(t, result)

	// Each directory entry is reduced to the requested fields only; heavier
	// fields such as html_url and download_url are dropped.
	var returned []map[string]any
	require.NoError(t, json.Unmarshal([]byte(textContent.Text), &returned))
	require.Len(t, returned, len(mockDirContent))
	for _, entry := range returned {
		require.Len(t, entry, 2)
		assert.Contains(t, entry, "name")
		assert.Contains(t, entry, "type")
	}

	assert.NotContains(t, textContent.Text, "html_url")
	assert.NotContains(t, textContent.Text, "download_url")
}

func Test_GetFileContents_DirectoryFieldsTelemetry(t *testing.T) {
	mockDirContent := []*github.RepositoryContent{
		{
			Type:        new("file"),
			Name:        new("README.md"),
			Path:        new("README.md"),
			SHA:         new("abc123"),
			Size:        new(42),
			URL:         new("https://api.github.com/repos/owner/repo/contents/README.md"),
			HTMLURL:     new("https://github.com/owner/repo/blob/main/README.md"),
			DownloadURL: new("https://raw.githubusercontent.com/owner/repo/main/README.md"),
		},
	}

	serverTool := GetFileContents(translations.NullTranslationHelper)
	client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		GetReposByOwnerByRepo:            mockResponse(t, http.StatusOK, "{\"name\": \"repo\", \"default_branch\": \"main\"}"),
		GetReposGitRefByOwnerByRepoByRef: mockResponse(t, http.StatusOK, "{\"ref\": \"refs/heads/main\", \"object\": {\"sha\": \"\"}}"),
		GetReposContentsByOwnerByRepoByPath: expectQueryParams(t, map[string]string{}).andThen(
			mockResponse(t, http.StatusOK, mockDirContent),
		),
		GetRawReposContentsByOwnerByRepoByPath: expectQueryParams(t, map[string]string{"branch": "main"}).andThen(
			mockResponse(t, http.StatusNotFound, nil),
		),
	}))
	deps, rec := depsWithRecordingMetrics(t, BaseDeps{Client: client})
	handler := serverTool.Handler(deps)

	request := createMCPRequest(map[string]any{
		"owner":  "owner",
		"repo":   "repo",
		"path":   "src/",
		"fields": []any{"name", "type"},
	})

	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	require.False(t, result.IsError)

	call, ok := rec.increment(metricFieldsToolCall)
	require.True(t, ok)
	assert.Equal(t, "get_file_contents", call.tags["tool"])
	assert.Equal(t, "true", call.tags["filtered"])

	full, ok := rec.counter(metricFieldsBytesFull)
	require.True(t, ok)
	sent, ok := rec.counter(metricFieldsBytesSent)
	require.True(t, ok)
	assert.Greater(t, full.value, sent.value, "filtering should remove bytes")
}

func Test_GetFileContents_IFC_InsidersMode(t *testing.T) {
	t.Parallel()

	serverTool := GetFileContents(translations.NullTranslationHelper)

	mockRawContent := []byte("hello")

	makeMockClient := func(isPrivate bool) *http.Client {
		return MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			GetReposGitRefByOwnerByRepoByRef: mockResponse(t, http.StatusOK, "{\"ref\": \"refs/heads/main\", \"object\": {\"sha\": \"\"}}"),
			GetReposByOwnerByRepo: mockResponse(t, http.StatusOK, map[string]any{
				"name":           "repo",
				"default_branch": "main",
				"private":        isPrivate,
			}),
			GetReposContentsByOwnerByRepoByPath: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				encodedContent := base64.StdEncoding.EncodeToString(mockRawContent)
				fileContent := &github.RepositoryContent{
					Name:     new("README.md"),
					Path:     new("README.md"),
					SHA:      new(gitBlobSHA(mockRawContent)),
					Type:     new("file"),
					Content:  new(encodedContent),
					Size:     new(len(mockRawContent)),
					Encoding: new("base64"),
				}
				contentBytes, _ := json.Marshal(fileContent)
				_, _ = w.Write(contentBytes)
			},
		})
	}

	reqParams := map[string]any{
		"owner": "octocat",
		"repo":  "repo",
		"path":  "README.md",
		"ref":   "refs/heads/main",
	}

	t.Run("insiders mode disabled omits ifc label from result meta", func(t *testing.T) {
		deps := BaseDeps{
			Client: mustNewGHClient(t, makeMockClient(false)),
		}
		handler := serverTool.Handler(deps)

		request := createMCPRequest(reqParams)
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.False(t, result.IsError)

		assert.Nil(t, result.Meta, "result meta should be nil when insiders mode is disabled")
	})

	t.Run("insiders mode enabled on public repo emits public untrusted label", func(t *testing.T) {
		deps := BaseDeps{
			Client:         mustNewGHClient(t, makeMockClient(false)),
			featureChecker: featureCheckerFor(FeatureFlagIFCLabels),
		}
		handler := serverTool.Handler(deps)

		request := createMCPRequest(reqParams)
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.False(t, result.IsError)

		require.NotNil(t, result.Meta)
		ifcLabel, ok := result.Meta["ifc"]
		require.True(t, ok, "result meta should contain ifc key")

		ifcJSON, err := json.Marshal(ifcLabel)
		require.NoError(t, err)
		var ifcMap map[string]any
		require.NoError(t, json.Unmarshal(ifcJSON, &ifcMap))

		assert.Equal(t, "untrusted", ifcMap["integrity"])
		assert.Equal(t, "public", ifcMap["confidentiality"])
	})

	t.Run("insiders mode enabled on private repo emits private trusted label", func(t *testing.T) {
		deps := BaseDeps{
			Client:         mustNewGHClient(t, makeMockClient(true)),
			featureChecker: featureCheckerFor(FeatureFlagIFCLabels),
		}
		handler := serverTool.Handler(deps)

		request := createMCPRequest(reqParams)
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.False(t, result.IsError)

		require.NotNil(t, result.Meta)
		ifcLabel, ok := result.Meta["ifc"]
		require.True(t, ok, "result meta should contain ifc key")

		ifcJSON, err := json.Marshal(ifcLabel)
		require.NoError(t, err)
		var ifcMap map[string]any
		require.NoError(t, json.Unmarshal(ifcJSON, &ifcMap))

		assert.Equal(t, "trusted", ifcMap["integrity"])
		assert.Equal(t, "private", ifcMap["confidentiality"])
	})

	t.Run("insiders mode skips ifc label when visibility lookup fails", func(t *testing.T) {
		mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			GetReposGitRefByOwnerByRepoByRef: mockResponse(t, http.StatusOK, "{\"ref\": \"refs/heads/main\", \"object\": {\"sha\": \"\"}}"),
			GetReposByOwnerByRepo:            mockResponse(t, http.StatusInternalServerError, "boom"),
			GetReposContentsByOwnerByRepoByPath: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				encodedContent := base64.StdEncoding.EncodeToString(mockRawContent)
				fileContent := &github.RepositoryContent{
					Name:     new("README.md"),
					Path:     new("README.md"),
					SHA:      new(gitBlobSHA(mockRawContent)),
					Type:     new("file"),
					Content:  new(encodedContent),
					Size:     new(len(mockRawContent)),
					Encoding: new("base64"),
				}
				contentBytes, _ := json.Marshal(fileContent)
				_, _ = w.Write(contentBytes)
			},
		})
		deps := BaseDeps{
			Client:         mustNewGHClient(t, mockedClient),
			featureChecker: featureCheckerFor(FeatureFlagIFCLabels),
		}
		handler := serverTool.Handler(deps)

		request := createMCPRequest(reqParams)
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.False(t, result.IsError, "tool call should still succeed when visibility lookup fails")

		if result.Meta != nil {
			_, hasIFC := result.Meta["ifc"]
			assert.False(t, hasIFC, "ifc label should be omitted when visibility lookup fails")
		}
	})

	t.Run("detected symlink preserves ifc label", func(t *testing.T) {
		target, content := []byte("target.txt"), []byte("resolved")
		linkSHA := gitBlobSHA(target)
		client := mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			GetReposGitRefByOwnerByRepoByRef: mockResponse(t, http.StatusOK, "{\"ref\": \"refs/heads/main\", \"object\": {\"sha\": \"\"}}"),
			GetReposByOwnerByRepo:            mockResponse(t, http.StatusOK, map[string]any{"private": false}),
			GetReposContentsByOwnerByRepoByPath: mockResponse(t, http.StatusOK, &github.RepositoryContent{
				Type: new("file"), Path: new("link"), SHA: new(linkSHA),
				Content: new(string(content)), Size: new(len(content)),
			}),
			GetReposGitBlobsByOwnerByRepoByFileSHA: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(target)
			},
		}))
		deps := BaseDeps{Client: client, featureChecker: featureCheckerFor(FeatureFlagIFCLabels)}
		handler := serverTool.Handler(deps)
		request := createMCPRequest(map[string]any{
			"owner": "octocat", "repo": "repo", "path": "link", "ref": "refs/heads/main",
		})
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.False(t, result.IsError)
		assert.Equal(t, "symlink", repositoryPathMetadataFromResult(t, result).Type)
		require.Contains(t, result.Meta, "ifc")
	})
}

// Test_GetCommit_IFC_FeatureFlag verifies that the IFC security label is only
// attached to get_commit results when the ifc_labels feature flag is enabled,
// and that the label content matches the commit-contents rule (untrusted on
// public repos, trusted on private). It also confirms the label is omitted
// when the repository visibility lookup fails, so the result is never
// misclassified. get_commit is representative of every tool wired through the
// shared attachRepoVisibilityIFCLabel helper.
func Test_GetCommit_IFC_FeatureFlag(t *testing.T) {
	t.Parallel()

	serverTool := GetCommit(translations.NullTranslationHelper)

	mockCommit := &github.RepositoryCommit{
		SHA:     new("abc123def456"),
		Commit:  &github.Commit{Message: new("First commit")},
		HTMLURL: new("https://github.com/owner/repo/commit/abc123def456"),
	}

	makeMockClient := func(isPrivate bool) *http.Client {
		return MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			GetReposCommitsByOwnerByRepoByRef: mockResponse(t, http.StatusOK, mockCommit),
			GetReposByOwnerByRepo: mockResponse(t, http.StatusOK, map[string]any{
				"name":    "repo",
				"private": isPrivate,
			}),
		})
	}

	reqParams := map[string]any{
		"owner": "owner",
		"repo":  "repo",
		"sha":   "abc123def456",
	}

	t.Run("feature flag disabled omits ifc label from result meta", func(t *testing.T) {
		deps := BaseDeps{
			Client: mustNewGHClient(t, makeMockClient(false)),
		}
		handler := serverTool.Handler(deps)

		request := createMCPRequest(reqParams)
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.False(t, result.IsError)

		assert.Nil(t, result.Meta, "result meta should be nil when IFC labels are disabled")
	})

	t.Run("feature flag enabled on public repo emits public untrusted label", func(t *testing.T) {
		deps := BaseDeps{
			Client:         mustNewGHClient(t, makeMockClient(false)),
			featureChecker: featureCheckerFor(FeatureFlagIFCLabels),
		}
		handler := serverTool.Handler(deps)

		request := createMCPRequest(reqParams)
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.False(t, result.IsError)

		require.NotNil(t, result.Meta)
		ifcLabel, ok := result.Meta["ifc"]
		require.True(t, ok, "result meta should contain ifc key")

		ifcJSON, err := json.Marshal(ifcLabel)
		require.NoError(t, err)
		var ifcMap map[string]any
		require.NoError(t, json.Unmarshal(ifcJSON, &ifcMap))

		assert.Equal(t, "untrusted", ifcMap["integrity"])
		assert.Equal(t, "public", ifcMap["confidentiality"])
	})

	t.Run("feature flag enabled on private repo emits private trusted label", func(t *testing.T) {
		deps := BaseDeps{
			Client:         mustNewGHClient(t, makeMockClient(true)),
			featureChecker: featureCheckerFor(FeatureFlagIFCLabels),
		}
		handler := serverTool.Handler(deps)

		request := createMCPRequest(reqParams)
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.False(t, result.IsError)

		require.NotNil(t, result.Meta)
		ifcLabel, ok := result.Meta["ifc"]
		require.True(t, ok, "result meta should contain ifc key")

		ifcJSON, err := json.Marshal(ifcLabel)
		require.NoError(t, err)
		var ifcMap map[string]any
		require.NoError(t, json.Unmarshal(ifcJSON, &ifcMap))

		assert.Equal(t, "trusted", ifcMap["integrity"])
		assert.Equal(t, "private", ifcMap["confidentiality"])
	})

	t.Run("feature flag enabled skips ifc label when visibility lookup fails", func(t *testing.T) {
		mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			GetReposCommitsByOwnerByRepoByRef: mockResponse(t, http.StatusOK, mockCommit),
			GetReposByOwnerByRepo:             mockResponse(t, http.StatusInternalServerError, "boom"),
		})
		deps := BaseDeps{
			Client:         mustNewGHClient(t, mockedClient),
			featureChecker: featureCheckerFor(FeatureFlagIFCLabels),
		}
		handler := serverTool.Handler(deps)

		request := createMCPRequest(reqParams)
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.False(t, result.IsError, "tool call should still succeed when visibility lookup fails")

		if result.Meta != nil {
			_, hasIFC := result.Meta["ifc"]
			assert.False(t, hasIFC, "ifc label should be omitted when visibility lookup fails")
		}
	})
}

func Test_ForkRepository(t *testing.T) {
	// Verify tool definition once
	serverTool := ForkRepository(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "fork_repository", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "organization")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	// Setup mock forked repo for success case
	mockForkedRepo := &github.Repository{
		ID:       new(int64(123456)),
		Name:     new("repo"),
		FullName: new("new-owner/repo"),
		Owner: &github.User{
			Login: new("new-owner"),
		},
		HTMLURL:       new("https://github.com/new-owner/repo"),
		DefaultBranch: new("main"),
		Fork:          new(true),
		ForksCount:    new(0),
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedRepo   *github.Repository
		expectedErrMsg string
	}{
		{
			name: "successful repository fork",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposForksByOwnerByRepo: mockResponse(t, http.StatusAccepted, mockForkedRepo),
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			expectError:  false,
			expectedRepo: mockForkedRepo,
		},
		{
			name: "repository fork fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PostReposForksByOwnerByRepo: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`{"message": "Forbidden"}`))
				},
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			expectError:    true,
			expectedErrMsg: "failed to fork repository",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			assert.Contains(t, textContent.Text, "Fork is in progress")
		})
	}
}

func Test_CreateBranch(t *testing.T) {
	// Verify tool definition once
	serverTool := CreateBranch(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "create_branch", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "branch")
	assert.Contains(t, schema.Properties, "from_branch")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "branch"})

	// Setup mock repository for default branch test
	mockRepo := &github.Repository{
		DefaultBranch: new("main"),
	}

	// Setup mock reference for from_branch tests
	mockSourceRef := &github.Reference{
		Ref: new("refs/heads/main"),
		Object: &github.GitObject{
			SHA: new("abc123def456"),
		},
	}

	// Setup mock created reference
	mockCreatedRef := &github.Reference{
		Ref: new("refs/heads/new-feature"),
		Object: &github.GitObject{
			SHA: new("abc123def456"),
		},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedRef    *github.Reference
		expectedErrMsg string
		unexpectedErrs []string
	}{
		{
			name: "successful branch creation with from_branch",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposGitRefByOwnerByRepoByRef:           mockResponse(t, http.StatusOK, mockSourceRef),
				"GET /repos/owner/repo/git/ref/heads/main": mockResponse(t, http.StatusOK, mockSourceRef),
				PostReposGitRefsByOwnerByRepo:              mockResponse(t, http.StatusCreated, mockCreatedRef),
			}),
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"branch":      "new-feature",
				"from_branch": "main",
			},
			expectError: false,
			expectedRef: mockCreatedRef,
		},
		{
			name: "successful branch creation with default branch",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposByOwnerByRepo:                      mockResponse(t, http.StatusOK, mockRepo),
				GetReposGitRefByOwnerByRepoByRef:           mockResponse(t, http.StatusOK, mockSourceRef),
				"GET /repos/owner/repo/git/ref/heads/main": mockResponse(t, http.StatusOK, mockSourceRef),
				PostReposGitRefsByOwnerByRepo: expectRequestBody(t, map[string]any{
					"ref": "refs/heads/new-feature",
					"sha": "abc123def456",
				}).andThen(
					mockResponse(t, http.StatusCreated, mockCreatedRef),
				),
			}),
			requestArgs: map[string]any{
				"owner":  "owner",
				"repo":   "repo",
				"branch": "new-feature",
			},
			expectError: false,
			expectedRef: mockCreatedRef,
		},
		{
			name: "fail to get repository",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposByOwnerByRepo: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message": "Repository not found"}`))
				},
			}),
			requestArgs: map[string]any{
				"owner":  "owner",
				"repo":   "nonexistent-repo",
				"branch": "new-feature",
			},
			expectError:    true,
			expectedErrMsg: "failed to get repository",
		},
		{
			name: "fail to get reference",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposGitRefByOwnerByRepoByRef: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message": "Reference not found"}`))
				},
			}),
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"branch":      "new-feature",
				"from_branch": "nonexistent-branch",
			},
			expectError:    true,
			expectedErrMsg: "failed to get reference",
		},
		{
			name: "fail to create branch",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposGitRefByOwnerByRepoByRef:           mockResponse(t, http.StatusOK, mockSourceRef),
				"GET /repos/owner/repo/git/ref/heads/main": mockResponse(t, http.StatusOK, mockSourceRef),
				PostReposGitRefsByOwnerByRepo: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = w.Write([]byte(`{"message": "Reference already exists"}`))
				},
			}),
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"branch":      "existing-branch",
				"from_branch": "main",
			},
			expectError:    true,
			expectedErrMsg: "Reference already exists",
			unexpectedErrs: []string{"422", "http://", "https://"},
		},
		{
			name: "create branch surfaces ruleset validation details",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposGitRefByOwnerByRepoByRef:           mockResponse(t, http.StatusOK, mockSourceRef),
				"GET /repos/owner/repo/git/ref/heads/main": mockResponse(t, http.StatusOK, mockSourceRef),
				PostReposGitRefsByOwnerByRepo: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = w.Write([]byte(`{
						"message": "Validation Failed",
						"documentation_url": "https://docs.github.com/rest/git/refs#create-a-reference",
						"errors": [
							{
								"resource": "GitRef",
								"field": "ref",
								"code": "custom",
								"message": "ref name does not match the required pattern 'feature/*'"
							}
						]
					}`))
				},
			}),
			requestArgs: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"branch":      "hotfix",
				"from_branch": "main",
			},
			expectError:    true,
			expectedErrMsg: "ref name does not match the required pattern 'feature/*'",
			unexpectedErrs: []string{"422", "https://docs.github.com"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				for _, unexpectedErr := range tc.unexpectedErrs {
					assert.NotContains(t, errorContent.Text, unexpectedErr)
				}
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Unmarshal and verify the result
			var returnedRef github.Reference
			err = json.Unmarshal([]byte(textContent.Text), &returnedRef)
			require.NoError(t, err)
			assert.Equal(t, *tc.expectedRef.Ref, *returnedRef.Ref)
			assert.Equal(t, *tc.expectedRef.Object.SHA, *returnedRef.Object.SHA)
		})
	}
}

func Test_GetCommit(t *testing.T) {
	// Verify tool definition once
	serverTool := GetCommit(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "get_commit", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "sha")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "sha"})

	mockCommit := &github.RepositoryCommit{
		SHA: new("abc123def456"),
		Commit: &github.Commit{
			Message: new("First commit"),
			Author: &github.CommitAuthor{
				Name:  new("Test User"),
				Email: new("test@example.com"),
				Date:  &github.Timestamp{Time: time.Now().Add(-48 * time.Hour)},
			},
		},
		Author: &github.User{
			Login: new("testuser"),
		},
		HTMLURL: new("https://github.com/owner/repo/commit/abc123def456"),
		Stats: &github.CommitStats{
			Additions: new(10),
			Deletions: new(2),
			Total:     new(12),
		},
		Files: []*github.CommitFile{
			{
				Filename:  new("file1.go"),
				Status:    new("modified"),
				Additions: new(10),
				Deletions: new(2),
				Changes:   new(12),
				Patch:     new("@@ -1,2 +1,10 @@"),
			},
		},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedCommit *github.RepositoryCommit
		expectedErrMsg string
	}{
		{
			name: "successful commit fetch",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposCommitsByOwnerByRepoByRef: mockResponse(t, http.StatusOK, mockCommit),
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"sha":   "abc123def456",
			},
			expectError:    false,
			expectedCommit: mockCommit,
		},
		{
			name: "commit fetch fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposCommitsByOwnerByRepoByRef: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message": "Not Found"}`))
				},
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"sha":   "nonexistent-sha",
			},
			expectError:    true,
			expectedErrMsg: "failed to get commit",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Unmarshal and verify the result
			var returnedCommit github.RepositoryCommit
			err = json.Unmarshal([]byte(textContent.Text), &returnedCommit)
			require.NoError(t, err)

			assert.Equal(t, *tc.expectedCommit.SHA, *returnedCommit.SHA)
			assert.Equal(t, *tc.expectedCommit.Commit.Message, *returnedCommit.Commit.Message)
			assert.Equal(t, *tc.expectedCommit.Author.Login, *returnedCommit.Author.Login)
			assert.Equal(t, *tc.expectedCommit.HTMLURL, *returnedCommit.HTMLURL)
		})
	}
}

func Test_GetCommit_Detail(t *testing.T) {
	mockCommit := &github.RepositoryCommit{
		SHA:     new("abc123def456"),
		HTMLURL: new("https://github.com/owner/repo/commit/abc123def456"),
		Commit: &github.Commit{
			Message: new("First commit"),
		},
		Stats: &github.CommitStats{
			Additions: new(10),
			Deletions: new(2),
			Total:     new(12),
		},
		Files: []*github.CommitFile{
			{
				Filename:  new("file1.go"),
				Status:    new("modified"),
				Additions: new(10),
				Deletions: new(2),
				Changes:   new(12),
				Patch:     new("@@ -1,2 +1,10 @@\n+new line"),
			},
		},
	}

	cases := []struct {
		name        string
		args        map[string]any
		expectFiles bool
		expectStats bool
		expectPatch bool
		expectError string
	}{
		{
			name:        "default returns stats",
			args:        map[string]any{"owner": "owner", "repo": "repo", "sha": "abc123def456"},
			expectFiles: true,
			expectStats: true,
			expectPatch: false,
		},
		{
			name:        "detail=none omits stats and files",
			args:        map[string]any{"owner": "owner", "repo": "repo", "sha": "abc123def456", "detail": "none"},
			expectFiles: false,
			expectStats: false,
			expectPatch: false,
		},
		{
			name:        "detail=stats returns metadata without patch",
			args:        map[string]any{"owner": "owner", "repo": "repo", "sha": "abc123def456", "detail": "stats"},
			expectFiles: true,
			expectStats: true,
			expectPatch: false,
		},
		{
			name:        "detail=full_patch includes patch text",
			args:        map[string]any{"owner": "owner", "repo": "repo", "sha": "abc123def456", "detail": "full_patch"},
			expectFiles: true,
			expectStats: true,
			expectPatch: true,
		},
		{
			name:        "invalid detail value is rejected",
			args:        map[string]any{"owner": "owner", "repo": "repo", "sha": "abc123def456", "detail": "everything"},
			expectError: `invalid detail "everything"`,
		},
	}

	serverTool := GetCommit(translations.NullTranslationHelper)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposCommitsByOwnerByRepoByRef: mockResponse(t, http.StatusOK, mockCommit),
			})
			client := mustNewGHClient(t, mockedClient)
			deps := BaseDeps{Client: client}
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.args)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)

			if tc.expectError != "" {
				require.True(t, result.IsError)
				assert.Contains(t, getErrorResult(t, result).Text, tc.expectError)
				return
			}
			require.False(t, result.IsError)

			var returned MinimalCommit
			require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &returned))

			if tc.expectStats {
				require.NotNil(t, returned.Stats)
				assert.Equal(t, 12, returned.Stats.Total)
			} else {
				assert.Nil(t, returned.Stats)
			}

			if tc.expectFiles {
				require.Len(t, returned.Files, 1)
				assert.Equal(t, "file1.go", returned.Files[0].Filename)
				if tc.expectPatch {
					assert.Equal(t, "@@ -1,2 +1,10 @@\n+new line", returned.Files[0].Patch)
				} else {
					assert.Empty(t, returned.Files[0].Patch)
				}
			} else {
				assert.Empty(t, returned.Files)
			}
		})
	}
}

func Test_GetCommit_MoreFiles(t *testing.T) {
	mockCommit := &github.RepositoryCommit{
		SHA:     new("abc123def456"),
		HTMLURL: new("https://github.com/owner/repo/commit/abc123def456"),
		Commit:  &github.Commit{Message: new("Large commit")},
		Files: []*github.CommitFile{
			{Filename: new("file1.go"), Status: new("modified")},
		},
	}

	cases := []struct {
		name         string
		link         string
		args         map[string]any
		wantMore     bool
		wantNextPage float64
	}{
		{
			name:         "next page of files is reported",
			link:         `<https://api.github.com/repos/owner/repo/commits/abc123def456?page=2&per_page=30>; rel="next"`,
			args:         map[string]any{"owner": "owner", "repo": "repo", "sha": "abc123def456"},
			wantMore:     true,
			wantNextPage: 2,
		},
		{
			name: "last page has no more files",
			args: map[string]any{"owner": "owner", "repo": "repo", "sha": "abc123def456", "page": 3},
		},
		{
			name: "detail=none does not report files",
			link: `<https://api.github.com/repos/owner/repo/commits/abc123def456?page=2&per_page=30>; rel="next"`,
			args: map[string]any{"owner": "owner", "repo": "repo", "sha": "abc123def456", "detail": "none"},
		},
	}

	serverTool := GetCommit(translations.NullTranslationHelper)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposCommitsByOwnerByRepoByRef: func(w http.ResponseWriter, _ *http.Request) {
					if tc.link != "" {
						w.Header().Set("Link", tc.link)
					}
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(mockCommit)
				},
			})
			client := mustNewGHClient(t, mockedClient)
			deps := BaseDeps{Client: client}
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.args)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			require.False(t, result.IsError)

			var returned map[string]any
			require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &returned))

			if tc.wantMore {
				assert.Equal(t, true, returned["has_more_files"])
				assert.Equal(t, tc.wantNextPage, returned["next_files_page"])
			} else {
				assert.NotContains(t, returned, "has_more_files")
				assert.NotContains(t, returned, "next_files_page")
			}
		})
	}
}

func Test_ListCommits(t *testing.T) {
	// Verify tool definition once
	serverTool := ListCommits(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "list_commits", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "sha")
	assert.Contains(t, schema.Properties, "author")
	assert.Contains(t, schema.Properties, "path")
	assert.Contains(t, schema.Properties, "since")
	assert.Contains(t, schema.Properties, "until")
	assert.Contains(t, schema.Properties, "page")
	assert.Contains(t, schema.Properties, "perPage")
	assert.Contains(t, schema.Properties, "fields")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	// Setup mock commits for success case
	mockCommits := []*github.RepositoryCommit{
		{
			SHA: new("abc123def456"),
			Commit: &github.Commit{
				Message: new("First commit"),
				Author: &github.CommitAuthor{
					Name:  new("Test User"),
					Email: new("test@example.com"),
					Date:  &github.Timestamp{Time: time.Now().Add(-48 * time.Hour)},
				},
			},
			Author: &github.User{
				Login:     new("testuser"),
				ID:        new(int64(12345)),
				HTMLURL:   new("https://github.com/testuser"),
				AvatarURL: new("https://github.com/testuser.png"),
			},
			HTMLURL: new("https://github.com/owner/repo/commit/abc123def456"),
			Stats: &github.CommitStats{
				Additions: new(10),
				Deletions: new(5),
				Total:     new(15),
			},
			Files: []*github.CommitFile{
				{
					Filename:  new("src/main.go"),
					Status:    new("modified"),
					Additions: new(8),
					Deletions: new(3),
					Changes:   new(11),
				},
				{
					Filename:  new("README.md"),
					Status:    new("added"),
					Additions: new(2),
					Deletions: new(2),
					Changes:   new(4),
				},
			},
		},
		{
			SHA: new("def456abc789"),
			Commit: &github.Commit{
				Message: new("Second commit"),
				Author: &github.CommitAuthor{
					Name:  new("Another User"),
					Email: new("another@example.com"),
					Date:  &github.Timestamp{Time: time.Now().Add(-24 * time.Hour)},
				},
			},
			Author: &github.User{
				Login:     new("anotheruser"),
				ID:        new(int64(67890)),
				HTMLURL:   new("https://github.com/anotheruser"),
				AvatarURL: new("https://github.com/anotheruser.png"),
			},
			HTMLURL: new("https://github.com/owner/repo/commit/def456abc789"),
			Stats: &github.CommitStats{
				Additions: new(20),
				Deletions: new(10),
				Total:     new(30),
			},
			Files: []*github.CommitFile{
				{
					Filename:  new("src/utils.go"),
					Status:    new("added"),
					Additions: new(20),
					Deletions: new(10),
					Changes:   new(30),
				},
			},
		},
	}

	tests := []struct {
		name            string
		mockedClient    *http.Client
		requestArgs     map[string]any
		expectError     bool
		expectedCommits []*github.RepositoryCommit
		expectedErrMsg  string
	}{
		{
			name: "successful commits fetch with default params",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposCommitsByOwnerByRepo: mockResponse(t, http.StatusOK, mockCommits),
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			expectError:     false,
			expectedCommits: mockCommits,
		},
		{
			name: "successful commits fetch with branch",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposCommitsByOwnerByRepo: expectQueryParams(t, map[string]string{
					"author":   "username",
					"sha":      "main",
					"page":     "1",
					"per_page": "30",
				}).andThen(
					mockResponse(t, http.StatusOK, mockCommits),
				),
			}),
			requestArgs: map[string]any{
				"owner":  "owner",
				"repo":   "repo",
				"sha":    "main",
				"author": "username",
			},
			expectError:     false,
			expectedCommits: mockCommits,
		},
		{
			name: "successful commits fetch with path filter",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposCommitsByOwnerByRepo: expectQueryParams(t, map[string]string{
					"path":     "src/main.go",
					"page":     "1",
					"per_page": "30",
				}).andThen(
					mockResponse(t, http.StatusOK, mockCommits),
				),
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"path":  "src/main.go",
			},
			expectError:     false,
			expectedCommits: mockCommits,
		},
		{
			name: "successful commits fetch with since and until",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposCommitsByOwnerByRepo: expectQueryParams(t, map[string]string{
					"since":    "2023-01-01T00:00:00Z",
					"until":    "2023-12-31T23:59:59Z",
					"page":     "1",
					"per_page": "30",
				}).andThen(
					mockResponse(t, http.StatusOK, mockCommits),
				),
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"since": "2023-01-01T00:00:00Z",
				"until": "2023-12-31T23:59:59Z",
			},
			expectError:     false,
			expectedCommits: mockCommits,
		},
		{
			name: "successful commits fetch with path, since, and author",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposCommitsByOwnerByRepo: expectQueryParams(t, map[string]string{
					"path":     "projects/plugins/boost",
					"since":    "2023-06-15T00:00:00Z",
					"author":   "username",
					"page":     "1",
					"per_page": "30",
				}).andThen(
					mockResponse(t, http.StatusOK, mockCommits),
				),
			}),
			requestArgs: map[string]any{
				"owner":  "owner",
				"repo":   "repo",
				"path":   "projects/plugins/boost",
				"since":  "2023-06-15T00:00:00Z",
				"author": "username",
			},
			expectError:     false,
			expectedCommits: mockCommits,
		},
		{
			name:         "invalid since timestamp returns error",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"since": "not-a-date",
			},
			expectError:    true,
			expectedErrMsg: "invalid since timestamp",
		},
		{
			name: "successful commits fetch with pagination",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposCommitsByOwnerByRepo: expectQueryParams(t, map[string]string{
					"page":     "2",
					"per_page": "10",
				}).andThen(
					mockResponse(t, http.StatusOK, mockCommits),
				),
			}),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"page":    float64(2),
				"perPage": float64(10),
			},
			expectError:     false,
			expectedCommits: mockCommits,
		},
		{
			name: "commits fetch fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposCommitsByOwnerByRepo: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message": "Not Found"}`))
				},
			}),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "nonexistent-repo",
			},
			expectError:    true,
			expectedErrMsg: "failed to list commits",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Unmarshal and verify the result
			var returnedCommits []MinimalCommit
			err = json.Unmarshal([]byte(textContent.Text), &returnedCommits)
			require.NoError(t, err)
			assert.Len(t, returnedCommits, len(tc.expectedCommits))
			for i, commit := range returnedCommits {
				assert.Equal(t, tc.expectedCommits[i].GetSHA(), commit.SHA)
				assert.Equal(t, tc.expectedCommits[i].GetHTMLURL(), commit.HTMLURL)
				if tc.expectedCommits[i].Commit != nil {
					assert.Equal(t, tc.expectedCommits[i].Commit.GetMessage(), commit.Commit.Message)
				}
				if tc.expectedCommits[i].Author != nil {
					assert.Equal(t, tc.expectedCommits[i].Author.GetLogin(), commit.Author.Login)
				}

				// Files and stats are never included in list_commits
				assert.Nil(t, commit.Files)
				assert.Nil(t, commit.Stats)
			}
		})
	}
}

func Test_CreateOrUpdateFile(t *testing.T) {
	// Verify tool definition once
	serverTool := CreateOrUpdateFile(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "create_or_update_file", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.NotContains(t, tool.Description, "git rev-parse")
	assert.Contains(t, tool.Description, "get_file_contents")
	assert.Contains(t, tool.Description, "set its ref parameter to this tool's branch value")
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "path")
	assert.Contains(t, schema.Properties, "content")
	assert.Contains(t, schema.Properties, "message")
	assert.Contains(t, schema.Properties, "branch")
	assert.Contains(t, schema.Properties, "sha")
	assert.Contains(t, schema.Properties, "allow_symlink_write")
	assert.Contains(t, schema.Properties["sha"].Description, "with ref set to this tool's branch value")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "path", "content", "message", "branch"})

	// Setup mock file content response
	mockFileResponse := &github.RepositoryContentResponse{
		Content: &github.RepositoryContent{
			Name:        new("example.md"),
			Path:        new("docs/example.md"),
			SHA:         new("abc123def456"),
			Size:        new(42),
			HTMLURL:     new("https://github.com/owner/repo/blob/main/docs/example.md"),
			DownloadURL: new("https://raw.githubusercontent.com/owner/repo/main/docs/example.md"),
		},
		SHA:     new("def456abc789"),
		Message: new("Add example file"),
		Author: &github.CommitAuthor{
			Name:  new("Test User"),
			Email: new("test@example.com"),
			Date:  &github.Timestamp{Time: time.Now()},
		},
		HTMLURL: new("https://github.com/owner/repo/commit/def456abc789"),
	}
	symlinkTarget := []byte("other.md")
	symlinkSHA := gitBlobSHA(symlinkTarget)
	mockPathTree := func(mode string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var tree *github.Tree
			switch {
			case strings.HasSuffix(r.URL.Path, "/main"), strings.HasSuffix(r.URL.Path, "/release/#candidate"):
				tree = &github.Tree{
					Entries: []*github.TreeEntry{
						{
							Path: new("docs"),
							Mode: new("040000"),
							Type: new("tree"),
							SHA:  new("docs-tree"),
						},
					},
				}
			case strings.HasSuffix(r.URL.Path, "/docs-tree"):
				entrySHA := strings.Repeat("e", 40)
				if mode == gitSymlinkMode {
					entrySHA = symlinkSHA
				}
				tree = &github.Tree{
					Entries: []*github.TreeEntry{
						{
							Path: new("example.md"),
							Mode: new(mode),
							Type: new("blob"),
							SHA:  new(entrySHA),
						},
					},
				}
			default:
				require.FailNow(t, "unexpected tree request", r.URL.Path)
			}
			mockResponse(t, http.StatusOK, tree)(w, r)
		}
	}

	tests := []struct {
		name                 string
		mockedClient         *http.Client
		requestArgs          map[string]any
		expectError          bool
		expectedContent      *github.RepositoryContentResponse
		expectedErrMsg       string
		expectedErrMsgs      []string
		unexpectedErrMsgs    []string
		expectedRequestCount int
	}{
		{
			name: "successful file creation",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PutReposContentsByOwnerByRepoByPath: expectRequestBody(t, map[string]any{
					"message": "Add example file",
					"content": "IyBFeGFtcGxlCgpUaGlzIGlzIGFuIGV4YW1wbGUgZmlsZS4=", // Base64 encoded content
					"branch":  "main",
				}).andThen(
					mockResponse(t, http.StatusOK, mockFileResponse),
				),
				"PUT /repos/{owner}/{repo}/contents/{path:.*}": expectRequestBody(t, map[string]any{
					"message": "Add example file",
					"content": "IyBFeGFtcGxlCgpUaGlzIGlzIGFuIGV4YW1wbGUgZmlsZS4=", // Base64 encoded content
					"branch":  "main",
				}).andThen(
					mockResponse(t, http.StatusOK, mockFileResponse),
				),
			}),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"path":    "docs/example.md",
				"content": "# Example\n\nThis is an example file.",
				"message": "Add example file",
				"branch":  "main",
			},
			expectError:          false,
			expectedContent:      mockFileResponse,
			expectedRequestCount: 2,
		},
		{
			name: "successful file update with SHA",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposGitTreesByOwnerByRepoByTree: mockPathTree("100644"),
				"GET /repos/owner/repo/contents/docs/example.md": mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:  new("abc123def456"),
					Type: new("file"),
				}),
				"GET /repos/{owner}/{repo}/contents/{path:.*}": mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:  new("abc123def456"),
					Type: new("file"),
				}),
				PutReposContentsByOwnerByRepoByPath: expectRequestBody(t, map[string]any{
					"message": "Update example file",
					"content": "IyBVcGRhdGVkIEV4YW1wbGUKClRoaXMgZmlsZSBoYXMgYmVlbiB1cGRhdGVkLg==", // Base64 encoded content
					"branch":  "main",
					"sha":     "abc123def456",
				}).andThen(
					mockResponse(t, http.StatusOK, mockFileResponse),
				),
				"PUT /repos/{owner}/{repo}/contents/{path:.*}": expectRequestBody(t, map[string]any{
					"message": "Update example file",
					"content": "IyBVcGRhdGVkIEV4YW1wbGUKClRoaXMgZmlsZSBoYXMgYmVlbiB1cGRhdGVkLg==", // Base64 encoded content
					"branch":  "main",
					"sha":     "abc123def456",
				}).andThen(
					mockResponse(t, http.StatusOK, mockFileResponse),
				),
			}),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"path":    "docs/example.md",
				"content": "# Updated Example\n\nThis file has been updated.",
				"message": "Update example file",
				"branch":  "main",
				"sha":     "abc123def456",
			},
			expectError:          false,
			expectedContent:      mockFileResponse,
			expectedRequestCount: 4,
		},
		{
			name: "file creation fails",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				PutReposContentsByOwnerByRepoByPath: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = w.Write([]byte(`{"message": "Invalid request"}`))
				},
				"PUT /repos/{owner}/{repo}/contents/{path:.*}": func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = w.Write([]byte(`{"message": "Invalid request"}`))
				},
			}),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"path":    "docs/example.md",
				"content": "#Invalid Content",
				"message": "Invalid request",
				"branch":  "nonexistent-branch",
			},
			expectError:          true,
			expectedErrMsg:       "failed to create/update file",
			expectedRequestCount: 2,
		},
		{
			name: "sha validation - current sha matches",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposGitTreesByOwnerByRepoByTree: mockPathTree("100644"),
				"GET /repos/owner/repo/contents/docs/example.md": mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:  new("abc123def456"),
					Type: new("file"),
				}),
				"GET /repos/{owner}/{repo}/contents/{path:.*}": mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:  new("abc123def456"),
					Type: new("file"),
				}),
				PutReposContentsByOwnerByRepoByPath: expectRequestBody(t, map[string]any{
					"message": "Update example file",
					"content": "IyBVcGRhdGVkIEV4YW1wbGUKClRoaXMgZmlsZSBoYXMgYmVlbiB1cGRhdGVkLg==",
					"branch":  "main",
					"sha":     "abc123def456",
				}).andThen(
					mockResponse(t, http.StatusOK, mockFileResponse),
				),
				"PUT /repos/{owner}/{repo}/contents/{path:.*}": expectRequestBody(t, map[string]any{
					"message": "Update example file",
					"content": "IyBVcGRhdGVkIEV4YW1wbGUKClRoaXMgZmlsZSBoYXMgYmVlbiB1cGRhdGVkLg==",
					"branch":  "main",
					"sha":     "abc123def456",
				}).andThen(
					mockResponse(t, http.StatusOK, mockFileResponse),
				),
			}),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"path":    "docs/example.md",
				"content": "# Updated Example\n\nThis file has been updated.",
				"message": "Update example file",
				"branch":  "main",
				"sha":     "abc123def456",
			},
			expectError:          false,
			expectedContent:      mockFileResponse,
			expectedRequestCount: 4,
		},
		{
			name: "rejects symbolic link update without explicit opt-in",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposGitTreesByOwnerByRepoByTree: mockPathTree("120000"),
				GetReposGitBlobsByOwnerByRepoByFileSHA: func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write(symlinkTarget)
				},
				"GET /repos/owner/repo/contents/docs/example.md": mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:  new("abc123def456"),
					Type: new("file"),
				}),
				"GET /repos/{owner}/{repo}/contents/{path:.*}": mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:  new("abc123def456"),
					Type: new("file"),
				}),
			}),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"path":    "docs/example.md",
				"content": "# Content returned by get_file_contents",
				"message": "Update linked file",
				"branch":  "main",
				"sha":     "abc123def456",
			},
			expectError:    true,
			expectedErrMsg: `"error":"symlink_write_requires_opt_in"`,
			expectedErrMsgs: []string{
				`"target":"other.md"`,
				`"resolved_path":"docs/other.md"`,
				`create_or_update_file path="docs/other.md"`,
				`allow_symlink_write=true`,
				`push_files path="docs/example.md"`,
			},
			expectedRequestCount: 4,
		},
		{
			name: "escapes special-character branch before inspecting symlink",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				"GET /repos/owner/repo/git/trees/release/#candidate": func(w http.ResponseWriter, r *http.Request) {
					assert.Contains(t, r.URL.EscapedPath(), "/git/trees/release/%23candidate")
					mockPathTree("120000")(w, r)
				},
				GetReposGitTreesByOwnerByRepoByTree: mockPathTree("120000"),
				GetReposGitBlobsByOwnerByRepoByFileSHA: func(w http.ResponseWriter, _ *http.Request) {
					_, _ = w.Write(symlinkTarget)
				},
				"GET /repos/owner/repo/contents/docs/example.md": mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:  new("abc123def456"),
					Type: new("file"),
				}),
				"GET /repos/{owner}/{repo}/contents/{path:.*}": mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:  new("abc123def456"),
					Type: new("file"),
				}),
			}),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"path":    "docs/example.md",
				"content": "# Content returned by get_file_contents",
				"message": "Update linked file",
				"branch":  "release/#candidate",
				"sha":     "abc123def456",
			},
			expectError:          true,
			expectedErrMsg:       `"error":"symlink_write_requires_opt_in"`,
			expectedRequestCount: 4,
		},
		{
			name: "allows intentional symbolic link update with explicit opt-in",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				"GET /repos/owner/repo/contents/docs/example.md": mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:  new("abc123def456"),
					Type: new("file"),
				}),
				"GET /repos/{owner}/{repo}/contents/{path:.*}": mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:  new("abc123def456"),
					Type: new("file"),
				}),
				PutReposContentsByOwnerByRepoByPath: expectRequestBody(t, map[string]any{
					"message": "Change link target",
					"content": "b3RoZXIubWQ=",
					"branch":  "main",
					"sha":     "abc123def456",
				}).andThen(
					mockResponse(t, http.StatusOK, mockFileResponse),
				),
				"PUT /repos/{owner}/{repo}/contents/{path:.*}": expectRequestBody(t, map[string]any{
					"message": "Change link target",
					"content": "b3RoZXIubWQ=",
					"branch":  "main",
					"sha":     "abc123def456",
				}).andThen(
					mockResponse(t, http.StatusOK, mockFileResponse),
				),
			}),
			requestArgs: map[string]any{
				"owner":               "owner",
				"repo":                "repo",
				"path":                "docs/example.md",
				"content":             "other.md",
				"message":             "Change link target",
				"branch":              "main",
				"sha":                 "abc123def456",
				"allow_symlink_write": true,
			},
			expectError:          false,
			expectedContent:      mockFileResponse,
			expectedRequestCount: 2,
		},
		{
			name: "rejects explicit symbolic link response without tree inspection",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				"GET /repos/owner/repo/contents/docs/example.md": mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:    new("abc123def456"),
					Type:   new("symlink"),
					Target: new("../../outside"),
				}),
				"GET /repos/{owner}/{repo}/contents/{path:.*}": mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:    new("abc123def456"),
					Type:   new("symlink"),
					Target: new("../../outside"),
				}),
			}),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"path":    "docs/example.md",
				"content": "new-target",
				"message": "Update linked file",
				"branch":  "main",
				"sha":     "abc123def456",
			},
			expectError:    true,
			expectedErrMsg: `"target":"../../outside"`,
			expectedErrMsgs: []string{
				`"error":"symlink_write_requires_opt_in"`,
				`Target is outside this repository`,
				`push_files path="docs/example.md"`,
			},
			expectedRequestCount: 1,
		},
		{
			name: "fails closed when git tree is truncated",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				GetReposGitTreesByOwnerByRepoByTree: mockResponse(t, http.StatusOK, &github.Tree{
					Truncated: new(true),
				}),
				"GET /repos/owner/repo/contents/docs/example.md": mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:  new("abc123def456"),
					Type: new("file"),
				}),
				"GET /repos/{owner}/{repo}/contents/{path:.*}": mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:  new("abc123def456"),
					Type: new("file"),
				}),
			}),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"path":    "docs/example.md",
				"content": "updated",
				"message": "Update file",
				"branch":  "main",
				"sha":     "abc123def456",
			},
			expectError:          true,
			expectedErrMsg:       "failed to verify whether file path is a symbolic link",
			expectedRequestCount: 2,
		},
		{
			name: "sha validation - stale sha detected",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				"GET /repos/owner/repo/contents/docs/example.md": expectQueryParams(t, map[string]string{
					"ref": "main",
				}).andThen(mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:    new(symlinkSHA),
					Type:   new("symlink"),
					Target: new(string(symlinkTarget)),
				})),
				"GET /repos/{owner}/{repo}/contents/{path:.*}": expectQueryParams(t, map[string]string{
					"ref": "main",
				}).andThen(mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:    new(symlinkSHA),
					Type:   new("symlink"),
					Target: new(string(symlinkTarget)),
				})),
			}),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"path":    "docs/example.md",
				"content": "# Updated Example\n\nThis file has been updated.",
				"message": "Update example file",
				"branch":  "main",
				"sha":     "oldsha123456",
			},
			expectError: true,
			expectedErrMsgs: []string{
				"SHA mismatch: provided SHA oldsha123456 is stale. Current file SHA is " + symlinkSHA,
				`Call get_file_contents with owner="owner", repo="repo", path="docs/example.md", and ref="main"`,
				"its first text result reports the blob SHA for the requested path",
				"retry with the sha parameter set to the SHA that call reports",
			},
			expectedRequestCount: 1,
		},
		{
			name: "sha validation - api error is surfaced",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				"GET /repos/owner/repo/contents/docs/example.md": mockResponse(t, http.StatusForbidden, map[string]any{
					"message": "Resource not accessible",
				}),
				"GET /repos/{owner}/{repo}/contents/{path:.*}": mockResponse(t, http.StatusForbidden, map[string]any{
					"message": "Resource not accessible",
				}),
			}),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"path":    "docs/example.md",
				"content": "updated",
				"message": "Update example file",
				"branch":  "main",
				"sha":     "oldsha123456",
			},
			expectError:          true,
			expectedErrMsg:       "failed to verify file SHA",
			expectedRequestCount: 1,
		},
		{
			name: "sha validation - file doesn't exist (404), proceed with create",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				"GET /repos/owner/repo/contents/docs/example.md": func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
				},
				"GET /repos/{owner}/{repo}/contents/{path:.*}": func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
				},
				PutReposContentsByOwnerByRepoByPath: expectRequestBody(t, map[string]any{
					"message": "Create new file",
					"content": "IyBOZXcgRmlsZQoKVGhpcyBpcyBhIG5ldyBmaWxlLg==",
					"branch":  "main",
					"sha":     "ignoredsha", // SHA is sent but GitHub API ignores it for new files
				}).andThen(
					mockResponse(t, http.StatusCreated, mockFileResponse),
				),
				"PUT /repos/{owner}/{repo}/contents/{path:.*}": expectRequestBody(t, map[string]any{
					"message": "Create new file",
					"content": "IyBOZXcgRmlsZQoKVGhpcyBpcyBhIG5ldyBmaWxlLg==",
					"branch":  "main",
					"sha":     "ignoredsha", // SHA is sent but GitHub API ignores it for new files
				}).andThen(
					mockResponse(t, http.StatusCreated, mockFileResponse),
				),
			}),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"path":    "docs/example.md",
				"content": "# New File\n\nThis is a new file.",
				"message": "Create new file",
				"branch":  "main",
				"sha":     "ignoredsha",
			},
			expectError:          false,
			expectedContent:      mockFileResponse,
			expectedRequestCount: 2,
		},
		{
			name: "no sha provided - file exists, rejects update",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				"GET /repos/owner/repo/contents/docs/example.md": expectQueryParams(t, map[string]string{
					"ref": "release/#candidate",
				}).andThen(mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:  new("existing123"),
					Type: new("file"),
				})),
				"GET /repos/{owner}/{repo}/contents/{path:.*}": expectQueryParams(t, map[string]string{
					"ref": "release/#candidate",
				}).andThen(mockResponse(t, http.StatusOK, &github.RepositoryContent{
					SHA:  new("existing123"),
					Type: new("file"),
				})),
			}),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"path":    "docs/example.md",
				"content": "# Updated\n\nUpdated without SHA.",
				"message": "Update without SHA",
				"branch":  "release/#candidate",
			},
			expectError: true,
			expectedErrMsgs: []string{
				"File already exists at docs/example.md",
				`Call get_file_contents with owner="owner", repo="repo", path="docs/example.md", and ref="release/#candidate"`,
				"its first text result reports the blob SHA for the requested path",
				"retry with the sha parameter set to the blob SHA that call reports",
			},
			// A caller that never supplied a SHA has not read this file, so the
			// error must not hand it one to overwrite with.
			unexpectedErrMsgs:    []string{"existing123"},
			expectedRequestCount: 1,
		},
		{
			name: "no sha provided - api error is surfaced",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				"GET /repos/owner/repo/contents/docs/example.md": mockResponse(t, http.StatusInternalServerError, map[string]any{
					"message": "Internal Server Error",
				}),
				"GET /repos/{owner}/{repo}/contents/{path:.*}": mockResponse(t, http.StatusInternalServerError, map[string]any{
					"message": "Internal Server Error",
				}),
			}),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"path":    "docs/example.md",
				"content": "updated",
				"message": "Update example file",
				"branch":  "main",
			},
			expectError:          true,
			expectedErrMsg:       "failed to check if file exists",
			expectedRequestCount: 1,
		},
		{
			name: "no sha provided - file doesn't exist, no warning",
			mockedClient: MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
				"GET /repos/owner/repo/contents/docs/example.md": func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
				},
				"GET /repos/{owner}/{repo}/contents/{path:.*}": func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
				},
				PutReposContentsByOwnerByRepoByPath: expectRequestBody(t, map[string]any{
					"message": "Create new file",
					"content": "IyBOZXcgRmlsZQoKQ3JlYXRlZCB3aXRob3V0IFNIQQ==",
					"branch":  "main",
				}).andThen(
					mockResponse(t, http.StatusCreated, mockFileResponse),
				),
				"PUT /repos/{owner}/{repo}/contents/{path:.*}": expectRequestBody(t, map[string]any{
					"message": "Create new file",
					"content": "IyBOZXcgRmlsZQoKQ3JlYXRlZCB3aXRob3V0IFNIQQ==",
					"branch":  "main",
				}).andThen(
					mockResponse(t, http.StatusCreated, mockFileResponse),
				),
			}),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"path":    "docs/example.md",
				"content": "# New File\n\nCreated without SHA",
				"message": "Create new file",
				"branch":  "main",
			},
			expectError:          false,
			expectedContent:      mockFileResponse,
			expectedRequestCount: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			requestCounter := &repositoryRequestCountingTransport{inner: tc.mockedClient.Transport}
			client := mustNewGHClient(t, &http.Client{Transport: requestCounter})
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			if tc.expectedRequestCount > 0 {
				assert.Equal(t, tc.expectedRequestCount, requestCounter.count)
			}

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				var errorText strings.Builder
				for _, content := range result.Content {
					textContent, ok := content.(*mcp.TextContent)
					require.True(t, ok, "expected error content to be TextContent")
					errorText.WriteString(textContent.Text)
					errorText.WriteByte('\n')
				}
				assert.Contains(t, errorText.String(), tc.expectedErrMsg)
				for _, expectedErrMsg := range tc.expectedErrMsgs {
					assert.Contains(t, errorText.String(), expectedErrMsg)
				}
				for _, unexpectedErrMsg := range tc.unexpectedErrMsgs {
					assert.NotContains(t, errorText.String(), unexpectedErrMsg)
				}
				// The caller of this tool works over the API and has no working
				// tree, so errors must never ask it to run a local git command.
				assert.NotContains(t, errorText.String(), "git rev-parse")
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// If expectedErrMsg is set (but expectError is false), this is a warning case
			if tc.expectedErrMsg != "" {
				assert.Contains(t, textContent.Text, tc.expectedErrMsg)
				return
			}

			// Unmarshal and verify the result
			var returnedContent MinimalFileContentResponse
			err = json.Unmarshal([]byte(textContent.Text), &returnedContent)
			require.NoError(t, err)

			// Verify content
			assert.Equal(t, tc.expectedContent.Content.GetName(), returnedContent.Content.Name)
			assert.Equal(t, tc.expectedContent.Content.GetPath(), returnedContent.Content.Path)
			assert.Equal(t, tc.expectedContent.Content.GetSHA(), returnedContent.Content.SHA)
			assert.Equal(t, tc.expectedContent.Content.GetSize(), returnedContent.Content.Size)
			assert.Equal(t, tc.expectedContent.Content.GetHTMLURL(), returnedContent.Content.HTMLURL)

			// Verify commit
			assert.Equal(t, tc.expectedContent.Commit.GetSHA(), returnedContent.Commit.SHA)
			assert.Equal(t, tc.expectedContent.Commit.GetMessage(), returnedContent.Commit.Message)
			assert.Equal(t, tc.expectedContent.Commit.GetHTMLURL(), returnedContent.Commit.HTMLURL)

			// Verify commit author
			require.NotNil(t, returnedContent.Commit.Author)
			assert.Equal(t, tc.expectedContent.Commit.Author.GetName(), returnedContent.Commit.Author.Name)
			assert.Equal(t, tc.expectedContent.Commit.Author.GetEmail(), returnedContent.Commit.Author.Email)
			assert.NotEmpty(t, returnedContent.Commit.Author.Date)
		})
	}
}

func Test_CreateRepository(t *testing.T) {
	// Verify tool definition once
	serverTool := CreateRepository(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "create_repository", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "name")
	assert.Contains(t, schema.Properties, "description")
	assert.Contains(t, schema.Properties, "organization")
	assert.Contains(t, schema.Properties, "private")
	assert.Contains(t, schema.Properties, "autoInit")
	assert.ElementsMatch(t, schema.Required, []string{"name"})

	// Setup mock repository response
	mockRepo := &github.Repository{
		Name:        new("test-repo"),
		Description: new("Test repository"),
		Private:     new(true),
		HTMLURL:     new("https://github.com/testuser/test-repo"),
		CreatedAt:   &github.Timestamp{Time: time.Now()},
		Owner: &github.User{
			Login: new("testuser"),
		},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedRepo   *github.Repository
		expectedErrMsg string
	}{
		{
			name: "successful repository creation with all parameters",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					EndpointPattern("POST /user/repos"),
					expectRequestBody(t, map[string]any{
						"name":        "test-repo",
						"description": "Test repository",
						"private":     true,
						"auto_init":   true,
					}).andThen(
						mockResponse(t, http.StatusCreated, mockRepo),
					),
				),
			),
			requestArgs: map[string]any{
				"name":        "test-repo",
				"description": "Test repository",
				"private":     true,
				"autoInit":    true,
			},
			expectError:  false,
			expectedRepo: mockRepo,
		},
		{
			name: "successful repository creation in organization",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					EndpointPattern("POST /orgs/testorg/repos"),
					expectRequestBody(t, map[string]any{
						"name":        "test-repo",
						"description": "Test repository",
						"private":     false,
						"auto_init":   true,
					}).andThen(
						mockResponse(t, http.StatusCreated, mockRepo),
					),
				),
			),
			requestArgs: map[string]any{
				"name":         "test-repo",
				"description":  "Test repository",
				"organization": "testorg",
				"private":      false,
				"autoInit":     true,
			},
			expectError:  false,
			expectedRepo: mockRepo,
		},
		{
			name: "successful repository creation with minimal parameters defaults to private",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					EndpointPattern("POST /user/repos"),
					expectRequestBody(t, map[string]any{
						"name":        "test-repo",
						"auto_init":   false,
						"description": "",
						"private":     true,
					}).andThen(
						mockResponse(t, http.StatusCreated, mockRepo),
					),
				),
			),
			requestArgs: map[string]any{
				"name": "test-repo",
			},
			expectError:  false,
			expectedRepo: mockRepo,
		},
		{
			name: "successful public repository creation when private is explicitly false",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					EndpointPattern("POST /user/repos"),
					expectRequestBody(t, map[string]any{
						"name":        "test-repo",
						"auto_init":   false,
						"description": "",
						"private":     false,
					}).andThen(
						mockResponse(t, http.StatusCreated, mockRepo),
					),
				),
			),
			requestArgs: map[string]any{
				"name":    "test-repo",
				"private": false,
			},
			expectError:  false,
			expectedRepo: mockRepo,
		},
		{
			name: "repository creation fails",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					EndpointPattern("POST /user/repos"),
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusUnprocessableEntity)
						_, _ = w.Write([]byte(`{"message": "Repository creation failed"}`))
					}),
				),
			),
			requestArgs: map[string]any{
				"name": "invalid-repo",
			},
			expectError:    true,
			expectedErrMsg: "failed to create repository",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Unmarshal and verify the minimal result
			var returnedRepo MinimalResponse
			err = json.Unmarshal([]byte(textContent.Text), &returnedRepo)
			assert.NoError(t, err)

			// Verify repository details
			assert.Equal(t, tc.expectedRepo.GetHTMLURL(), returnedRepo.URL)
		})
	}
}

func Test_PushFiles(t *testing.T) {
	// Verify tool definition once
	serverTool := PushFiles(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "push_files", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "branch")
	assert.Contains(t, schema.Properties, "files")
	assert.Contains(t, schema.Properties, "message")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "branch", "files", "message"})

	// Setup mock objects
	mockRef := &github.Reference{
		Ref: new("refs/heads/main"),
		Object: &github.GitObject{
			SHA: new("abc123"),
			URL: new("https://api.github.com/repos/owner/repo/git/trees/abc123"),
		},
	}

	mockCommit := &github.Commit{
		SHA: new("abc123"),
		Tree: &github.Tree{
			SHA: new("def456"),
		},
	}

	mockTree := &github.Tree{
		SHA: new("ghi789"),
	}

	mockNewCommit := &github.Commit{
		SHA:     new("jkl012"),
		Message: new("Update multiple files"),
		HTMLURL: new("https://github.com/owner/repo/commit/jkl012"),
	}

	mockUpdatedRef := &github.Reference{
		Ref: new("refs/heads/main"),
		Object: &github.GitObject{
			SHA: new("jkl012"),
			URL: new("https://api.github.com/repos/owner/repo/git/trees/jkl012"),
		},
	}

	// Define test cases
	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedRef    *github.Reference
		expectedErrMsg string
	}{
		{
			name: "successful push of multiple files",
			mockedClient: NewMockedHTTPClient(
				// Get branch reference
				WithRequestMatch(
					GetReposGitRefByOwnerByRepoByRef,
					mockRef,
				),
				// Get commit
				WithRequestMatch(
					GetReposGitCommitsByOwnerByRepoByCommitSHA,
					mockCommit,
				),
				// Create tree
				WithRequestMatchHandler(
					PostReposGitTreesByOwnerByRepo,
					expectRequestBody(t, map[string]any{
						"base_tree": "def456",
						"tree": []any{
							map[string]any{
								"path":    "README.md",
								"mode":    "100644",
								"type":    "blob",
								"content": "# Updated README\n\nThis is an updated README file.",
							},
							map[string]any{
								"path":    "docs/example.md",
								"mode":    "100644",
								"type":    "blob",
								"content": "# Example\n\nThis is an example file.",
							},
						},
					}).andThen(
						mockResponse(t, http.StatusCreated, mockTree),
					),
				),
				// Create commit
				WithRequestMatchHandler(
					PostReposGitCommitsByOwnerByRepo,
					expectRequestBody(t, map[string]any{
						"message": "Update multiple files",
						"tree":    "ghi789",
						"parents": []any{"abc123"},
					}).andThen(
						mockResponse(t, http.StatusCreated, mockNewCommit),
					),
				),
				// Update reference
				WithRequestMatchHandler(
					PatchReposGitRefsByOwnerByRepoByRef,
					expectRequestBody(t, map[string]any{
						"sha":   "jkl012",
						"force": false,
					}).andThen(
						mockResponse(t, http.StatusOK, mockUpdatedRef),
					),
				),
			),
			requestArgs: map[string]any{
				"owner":  "owner",
				"repo":   "repo",
				"branch": "main",
				"files": []any{
					map[string]any{
						"path":    "README.md",
						"content": "# Updated README\n\nThis is an updated README file.",
					},
					map[string]any{
						"path":    "docs/example.md",
						"content": "# Example\n\nThis is an example file.",
					},
				},
				"message": "Update multiple files",
			},
			expectError: false,
			expectedRef: mockUpdatedRef,
		},
		{
			name:         "fails when files parameter is invalid",
			mockedClient: NewMockedHTTPClient(
			// No requests expected
			),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"branch":  "main",
				"files":   "invalid-files-parameter", // Not an array
				"message": "Update multiple files",
			},
			expectError:    false, // This returns a tool error, not a Go error
			expectedErrMsg: "files parameter must be an array",
		},
		{
			name: "fails when files contains object without path",
			mockedClient: NewMockedHTTPClient(
				// Get branch reference
				WithRequestMatch(
					GetReposGitRefByOwnerByRepoByRef,
					mockRef,
				),
				// Get commit
				WithRequestMatch(
					GetReposGitCommitsByOwnerByRepoByCommitSHA,
					mockCommit,
				),
			),
			requestArgs: map[string]any{
				"owner":  "owner",
				"repo":   "repo",
				"branch": "main",
				"files": []any{
					map[string]any{
						"content": "# Missing path",
					},
				},
				"message": "Update file",
			},
			expectError:    false, // This returns a tool error, not a Go error
			expectedErrMsg: "each file must have a path",
		},
		{
			name: "fails when files contains object without content",
			mockedClient: NewMockedHTTPClient(
				// Get branch reference
				WithRequestMatch(
					GetReposGitRefByOwnerByRepoByRef,
					mockRef,
				),
				// Get commit
				WithRequestMatch(
					GetReposGitCommitsByOwnerByRepoByCommitSHA,
					mockCommit,
				),
			),
			requestArgs: map[string]any{
				"owner":  "owner",
				"repo":   "repo",
				"branch": "main",
				"files": []any{
					map[string]any{
						"path": "README.md",
						// Missing content
					},
				},
				"message": "Update file",
			},
			expectError:    false, // This returns a tool error, not a Go error
			expectedErrMsg: "each file must have content",
		},
		{
			name: "fails to get branch reference",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetReposGitRefByOwnerByRepoByRef,
					mockResponse(t, http.StatusNotFound, nil),
				),
				// Mock Repositories.Get to fail when trying to create branch from default
				WithRequestMatchHandler(
					GetReposByOwnerByRepo,
					mockResponse(t, http.StatusNotFound, nil),
				),
			),
			requestArgs: map[string]any{
				"owner":  "owner",
				"repo":   "repo",
				"branch": "non-existent-branch",
				"files": []any{
					map[string]any{
						"path":    "README.md",
						"content": "# README",
					},
				},
				"message": "Update file",
			},
			expectError:    false,
			expectedErrMsg: "failed to create branch from default",
		},
		{
			name: "fails to get base commit",
			mockedClient: NewMockedHTTPClient(
				// Get branch reference
				WithRequestMatch(
					GetReposGitRefByOwnerByRepoByRef,
					mockRef,
				),
				// Fail to get commit
				WithRequestMatchHandler(
					GetReposGitCommitsByOwnerByRepoByCommitSHA,
					mockResponse(t, http.StatusNotFound, nil),
				),
			),
			requestArgs: map[string]any{
				"owner":  "owner",
				"repo":   "repo",
				"branch": "main",
				"files": []any{
					map[string]any{
						"path":    "README.md",
						"content": "# README",
					},
				},
				"message": "Update file",
			},
			expectError:    true,
			expectedErrMsg: "failed to get base commit",
		},
		{
			name: "fails to create tree",
			mockedClient: NewMockedHTTPClient(
				// Get branch reference
				WithRequestMatch(
					GetReposGitRefByOwnerByRepoByRef,
					mockRef,
				),
				// Get commit
				WithRequestMatch(
					GetReposGitCommitsByOwnerByRepoByCommitSHA,
					mockCommit,
				),
				// Fail to create tree
				WithRequestMatchHandler(
					PostReposGitTreesByOwnerByRepo,
					mockResponse(t, http.StatusInternalServerError, nil),
				),
			),
			requestArgs: map[string]any{
				"owner":  "owner",
				"repo":   "repo",
				"branch": "main",
				"files": []any{
					map[string]any{
						"path":    "README.md",
						"content": "# README",
					},
				},
				"message": "Update file",
			},
			expectError:    true,
			expectedErrMsg: "failed to create tree",
		},
		{
			name: "successful push to empty repository",
			mockedClient: NewMockedHTTPClient(
				// Get branch reference - first returns 409 for empty repo, second returns success after init
				WithRequestMatchHandler(
					GetReposGitRefByOwnerByRepoByRef,
					func() http.HandlerFunc {
						callCount := 0
						return func(w http.ResponseWriter, _ *http.Request) {
							w.Header().Set("Content-Type", "application/json")
							callCount++
							if callCount == 1 {
								// First call: empty repo
								w.WriteHeader(http.StatusConflict)
								response := map[string]any{
									"message": "Git Repository is empty.",
								}
								_ = json.NewEncoder(w).Encode(response)
							} else {
								// Second call: return the created reference
								w.WriteHeader(http.StatusOK)
								_ = json.NewEncoder(w).Encode(mockRef)
							}
						}
					}(),
				),
				// Mock Repositories.Get to return default branch for initialization
				WithRequestMatch(
					GetReposByOwnerByRepo,
					&github.Repository{
						DefaultBranch: new("main"),
					},
				),
				// Create initial file using Contents API
				WithRequestMatchHandler(
					PutReposContentsByOwnerByRepoByPath,
					http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						var body map[string]any
						err := json.NewDecoder(r.Body).Decode(&body)
						require.NoError(t, err)
						require.Equal(t, "Initial commit", body["message"])
						require.Equal(t, "main", body["branch"])
						w.WriteHeader(http.StatusCreated)
						response := &github.RepositoryContentResponse{
							SHA: new("abc123"),
						}
						b, _ := json.Marshal(response)
						_, _ = w.Write(b)
					}),
				),
				// Get the commit after initialization
				WithRequestMatch(
					GetReposGitCommitsByOwnerByRepoByCommitSHA,
					mockCommit,
				),
				// Create tree
				WithRequestMatch(
					PostReposGitTreesByOwnerByRepo,
					mockTree,
				),
				// Create commit
				WithRequestMatch(
					PostReposGitCommitsByOwnerByRepo,
					mockNewCommit,
				),
				// Update reference
				WithRequestMatch(
					PatchReposGitRefsByOwnerByRepoByRef,
					mockUpdatedRef,
				),
			),
			requestArgs: map[string]any{
				"owner":  "owner",
				"repo":   "repo",
				"branch": "main",
				"files": []any{
					map[string]any{
						"path":    "README.md",
						"content": "# Initial README\n\nFirst commit to empty repository.",
					},
				},
				"message": "Initial commit",
			},
			expectError: false,
			expectedRef: mockUpdatedRef,
		},
		{
			name: "successful push multiple files to empty repository",
			mockedClient: NewMockedHTTPClient(
				// Get branch reference - called twice: first for empty check, second after file creation
				WithRequestMatchHandler(
					GetReposGitRefByOwnerByRepoByRef,
					func() http.HandlerFunc {
						callCount := 0
						return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
							callCount++
							if callCount == 1 {
								// First call: returns 409 Conflict for empty repo
								w.Header().Set("Content-Type", "application/json")
								w.WriteHeader(http.StatusConflict)
								response := map[string]any{
									"message": "Git Repository is empty.",
								}
								_ = json.NewEncoder(w).Encode(response)
							} else {
								// Second call: returns the updated reference after first file creation
								w.WriteHeader(http.StatusOK)
								b, _ := json.Marshal(&github.Reference{
									Ref:    new("refs/heads/main"),
									Object: &github.GitObject{SHA: new("init456")},
								})
								_, _ = w.Write(b)
							}
						})
					}(),
				),
				// Mock Repositories.Get to return default branch for initialization
				WithRequestMatch(
					GetReposByOwnerByRepo,
					&github.Repository{
						DefaultBranch: new("main"),
					},
				),
				// Create initial empty README.md file using Contents API to initialize repo
				WithRequestMatchHandler(
					PutReposContentsByOwnerByRepoByPath,
					http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						var body map[string]any
						err := json.NewDecoder(r.Body).Decode(&body)
						require.NoError(t, err)
						require.Equal(t, "Initial commit", body["message"])
						require.Equal(t, "main", body["branch"])
						// Verify it's an empty file
						expectedContent := base64.StdEncoding.EncodeToString([]byte(""))
						require.Equal(t, expectedContent, body["content"])
						w.WriteHeader(http.StatusCreated)
						response := &github.RepositoryContentResponse{
							Content: &github.RepositoryContent{
								SHA: new("readme123"),
							},
							SHA: new("init456"),
							Tree: &github.Tree{
								SHA: new("tree456"),
							},
						}
						b, _ := json.Marshal(response)
						_, _ = w.Write(b)
					}),
				),
				// Get the commit to retrieve parent SHA
				WithRequestMatchHandler(
					GetReposGitCommitsByOwnerByRepoByCommitSHA,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusOK)
						response := &github.Commit{
							SHA: new("init456"),
							Tree: &github.Tree{
								SHA: new("tree456"),
							},
						}
						b, _ := json.Marshal(response)
						_, _ = w.Write(b)
					}),
				),
				// Create tree with all user files
				WithRequestMatchHandler(
					PostReposGitTreesByOwnerByRepo,
					expectRequestBody(t, map[string]any{
						"base_tree": "tree456",
						"tree": []any{
							map[string]any{
								"path":    "README.md",
								"mode":    "100644",
								"type":    "blob",
								"content": "# Project\n\nProject README",
							},
							map[string]any{
								"path":    ".gitignore",
								"mode":    "100644",
								"type":    "blob",
								"content": "node_modules/\n*.log\n",
							},
							map[string]any{
								"path":    "src/main.js",
								"mode":    "100644",
								"type":    "blob",
								"content": "console.log('Hello World');\n",
							},
						},
					}).andThen(
						mockResponse(t, http.StatusCreated, mockTree),
					),
				),
				// Create commit with all user files
				WithRequestMatchHandler(
					PostReposGitCommitsByOwnerByRepo,
					expectRequestBody(t, map[string]any{
						"message": "Initial project setup",
						"tree":    "ghi789",
						"parents": []any{"init456"},
					}).andThen(
						mockResponse(t, http.StatusCreated, mockNewCommit),
					),
				),
				// Update reference
				WithRequestMatchHandler(
					PatchReposGitRefsByOwnerByRepoByRef,
					expectRequestBody(t, map[string]any{
						"sha":   "jkl012",
						"force": false,
					}).andThen(
						mockResponse(t, http.StatusOK, mockUpdatedRef),
					),
				),
			),
			requestArgs: map[string]any{
				"owner":  "owner",
				"repo":   "repo",
				"branch": "main",
				"files": []any{
					map[string]any{
						"path":    "README.md",
						"content": "# Project\n\nProject README",
					},
					map[string]any{
						"path":    ".gitignore",
						"content": "node_modules/\n*.log\n",
					},
					map[string]any{
						"path":    "src/main.js",
						"content": "console.log('Hello World');\n",
					},
				},
				"message": "Initial project setup",
			},
			expectError: false,
			expectedRef: mockUpdatedRef,
		},
		{
			name: "fails to create initial file in empty repository",
			mockedClient: NewMockedHTTPClient(
				// Get branch reference returns 409 Conflict for empty repo
				WithRequestMatchHandler(
					GetReposGitRefByOwnerByRepoByRef,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusConflict)
						response := map[string]any{
							"message": "Git Repository is empty.",
						}
						_ = json.NewEncoder(w).Encode(response)
					}),
				),
				// Mock Repositories.Get to return default branch
				WithRequestMatch(
					GetReposByOwnerByRepo,
					&github.Repository{
						DefaultBranch: new("main"),
					},
				),
				// Fail to create initial file using Contents API
				WithRequestMatchHandler(
					PutReposContentsByOwnerByRepoByPath,
					mockResponse(t, http.StatusInternalServerError, nil),
				),
			),
			requestArgs: map[string]any{
				"owner":  "owner",
				"repo":   "repo",
				"branch": "main",
				"files": []any{
					map[string]any{
						"path":    "README.md",
						"content": "# README",
					},
				},
				"message": "Initial commit",
			},
			expectError:    false,
			expectedErrMsg: "failed to initialize repository",
		},
		{
			name: "fails to get reference after creating initial file in empty repository",
			mockedClient: NewMockedHTTPClient(
				// Get branch reference - called twice
				WithRequestMatchHandler(
					GetReposGitRefByOwnerByRepoByRef,
					func() http.HandlerFunc {
						callCount := 0
						return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
							callCount++
							if callCount == 1 {
								// First call: returns 409 Conflict for empty repo
								w.Header().Set("Content-Type", "application/json")
								w.WriteHeader(http.StatusConflict)
								response := map[string]any{
									"message": "Git Repository is empty.",
								}
								_ = json.NewEncoder(w).Encode(response)
							} else {
								// Second call: fails
								w.WriteHeader(http.StatusInternalServerError)
							}
						})
					}(),
				),
				// Mock Repositories.Get to return default branch
				WithRequestMatch(
					GetReposByOwnerByRepo,
					&github.Repository{
						DefaultBranch: new("main"),
					},
				),
				// Create initial file using Contents API
				WithRequestMatch(
					PutReposContentsByOwnerByRepoByPath,
					&github.RepositoryContentResponse{
						Content: &github.RepositoryContent{SHA: new("readme123")},
						SHA:     new("init456"),
					},
				),
			),
			requestArgs: map[string]any{
				"owner":  "owner",
				"repo":   "repo",
				"branch": "main",
				"files": []any{
					map[string]any{
						"path":    "README.md",
						"content": "# README",
					},
				},
				"message": "Initial commit",
			},
			expectError:    false,
			expectedErrMsg: "failed to initialize repository",
		},
		{
			name: "fails to get commit in empty repository with multiple files",
			mockedClient: NewMockedHTTPClient(
				// Get branch reference returns 409 Conflict for empty repo
				WithRequestMatchHandler(
					GetReposGitRefByOwnerByRepoByRef,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusConflict)
						response := map[string]any{
							"message": "Git Repository is empty.",
						}
						_ = json.NewEncoder(w).Encode(response)
					}),
				),
				// Mock Repositories.Get to return default branch
				WithRequestMatch(
					GetReposByOwnerByRepo,
					&github.Repository{
						DefaultBranch: new("main"),
					},
				),
				// Create initial file using Contents API
				WithRequestMatch(
					PutReposContentsByOwnerByRepoByPath,
					&github.RepositoryContentResponse{
						Content: &github.RepositoryContent{SHA: new("readme123")},
						SHA:     new("init456"),
					},
				),
				// Fail to get commit
				WithRequestMatchHandler(
					GetReposGitCommitsByOwnerByRepoByCommitSHA,
					mockResponse(t, http.StatusInternalServerError, nil),
				),
			),
			requestArgs: map[string]any{
				"owner":  "owner",
				"repo":   "repo",
				"branch": "main",
				"files": []any{
					map[string]any{
						"path":    "README.md",
						"content": "# README",
					},
					map[string]any{
						"path":    "LICENSE",
						"content": "MIT",
					},
				},
				"message": "Initial commit",
			},
			expectError:    false,
			expectedErrMsg: "failed to initialize repository",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			if tc.expectedErrMsg != "" {
				require.NotNil(t, result)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Unmarshal and verify the result
			var returnedRef github.Reference
			err = json.Unmarshal([]byte(textContent.Text), &returnedRef)
			require.NoError(t, err)

			assert.Equal(t, *tc.expectedRef.Ref, *returnedRef.Ref)
			assert.Equal(t, *tc.expectedRef.Object.SHA, *returnedRef.Object.SHA)
		})
	}
}

func Test_DeleteRepository(t *testing.T) {
	serverTool := DeleteRepository(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")
	assert.Equal(t, "delete_repository", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.ElementsMatch(t, []string{"owner", "repo"}, schema.Required)
	require.NotNil(t, tool.Annotations)
	require.NotNil(t, tool.Annotations.DestructiveHint)
	assert.True(t, *tool.Annotations.DestructiveHint)
	assert.Equal(t, inventory.ProtocolVersionMultiRoundTrip, serverTool.MinimumProtocolVersion)
	assert.Equal(t, inventory.ElicitationModeForm, serverTool.RequiredElicitationMode)
	assert.Equal(t, []string{"delete_repo", "repo"}, serverTool.ScopeAccess.Scopes)
	assert.NotNil(t, serverTool.ScopeAccess.Visible)
	assert.NotNil(t, serverTool.ScopeAccess.Challenge)

	t.Run("requests exact repository name through elicitation", func(t *testing.T) {
		client := NewMockedHTTPClient(
			WithRequestMatchHandler(
				GetReposByOwnerByRepo,
				mockResponse(t, http.StatusOK, map[string]any{"id": 123}),
			),
		)
		result := invokeDeleteRepository(t, serverTool, client, nil)

		require.False(t, result.IsError)
		require.Len(t, result.InputRequests, 1)
		inputRequest, ok := result.InputRequests[deleteRepositoryConfirmationID].(*mcp.ElicitParams)
		require.True(t, ok)
		assert.Equal(t, "form", inputRequest.Mode)
		assert.Contains(t, inputRequest.Message, `"owner/repo"`)

		requestedSchema, ok := inputRequest.RequestedSchema.(*jsonschema.Schema)
		require.True(t, ok)
		assert.ElementsMatch(t, []string{deleteRepositoryConfirmationField}, requestedSchema.Required)
		assert.Contains(t, requestedSchema.Properties, deleteRepositoryConfirmationField)
	})

	t.Run("deletes after exact confirmation", func(t *testing.T) {
		client := NewMockedHTTPClient(
			WithRequestMatchHandler(
				GetReposByOwnerByRepo,
				mockResponse(t, http.StatusOK, map[string]any{"id": 123}),
			),
			WithRequestMatchHandler(
				DeleteReposByOwnerByRepo,
				mockResponse(t, http.StatusNoContent, nil),
			),
		)
		result := invokeDeleteRepository(t, serverTool, client, &mcp.ElicitResult{
			Action: "accept",
			Content: map[string]any{
				deleteRepositoryConfirmationField: "owner/repo",
			},
		})

		require.False(t, result.IsError)
		assert.Contains(t, getTextResult(t, result).Text, "owner/repo was deleted")
	})

	t.Run("refuses deletion without request-state protection", func(t *testing.T) {
		deps := BaseDeps{Client: mustNewGHClient(t, NewMockedHTTPClient())}
		handler := serverTool.Handler(deps)
		request := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo"})
		request.Params.InputResponses = mcp.InputResponseMap{
			deleteRepositoryConfirmationID: &mcp.ElicitResult{
				Action: "accept",
				Content: map[string]any{
					deleteRepositoryConfirmationField: "owner/repo",
				},
			},
		}

		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.True(t, result.IsError)
		assert.Contains(t, getErrorResult(t, result).Text, "request-state protection is not configured")
	})

	t.Run("refuses confirmation without request state", func(t *testing.T) {
		sealer, err := requeststate.NewRandom()
		require.NoError(t, err)
		deps := BaseDeps{
			Client:      mustNewGHClient(t, NewMockedHTTPClient()),
			StateSealer: sealer,
		}
		handler := serverTool.Handler(deps)
		request := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo"})
		request.Params.InputResponses = mcp.InputResponseMap{
			deleteRepositoryConfirmationID: &mcp.ElicitResult{
				Action: "accept",
				Content: map[string]any{
					deleteRepositoryConfirmationField: "owner/repo",
				},
			},
		}

		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.True(t, result.IsError)
		assert.Contains(t, getErrorResult(t, result).Text, "state was missing")
	})

	t.Run("seals and verifies the deletion target", func(t *testing.T) {
		sealer, err := requeststate.New(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
		require.NoError(t, err)
		client := NewMockedHTTPClient(
			WithRequestMatchHandler(
				GetReposByOwnerByRepo,
				mockResponse(t, http.StatusOK, map[string]any{"id": 123}),
			),
			WithRequestMatchHandler(
				DeleteReposByOwnerByRepo,
				mockResponse(t, http.StatusNoContent, nil),
			),
		)
		deps := BaseDeps{
			Client:      mustNewGHClient(t, client),
			StateSealer: sealer,
		}
		handler := serverTool.Handler(deps)

		firstRequest := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo"})
		firstResult, err := handler(ContextWithDeps(context.Background(), deps), &firstRequest)
		require.NoError(t, err)
		require.NotEmpty(t, firstResult.RequestState)

		retry := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo"})
		retry.Params.RequestState = firstResult.RequestState
		retry.Params.InputResponses = mcp.InputResponseMap{
			deleteRepositoryConfirmationID: &mcp.ElicitResult{
				Action: "accept",
				Content: map[string]any{
					deleteRepositoryConfirmationField: "owner/repo",
				},
			},
		}
		result, err := handler(ContextWithDeps(context.Background(), deps), &retry)
		require.NoError(t, err)
		require.False(t, result.IsError)
		assert.Contains(t, getTextResult(t, result).Text, "owner/repo was deleted")
	})

	t.Run("refuses tampered deletion state", func(t *testing.T) {
		sealer, err := requeststate.New(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
		require.NoError(t, err)
		deps := BaseDeps{
			Client:      mustNewGHClient(t, NewMockedHTTPClient()),
			StateSealer: sealer,
		}
		handler := serverTool.Handler(deps)

		request := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo"})
		request.Params.RequestState = "tampered"
		request.Params.InputResponses = mcp.InputResponseMap{
			deleteRepositoryConfirmationID: &mcp.ElicitResult{
				Action: "accept",
				Content: map[string]any{
					deleteRepositoryConfirmationField: "owner/repo",
				},
			},
		}
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.True(t, result.IsError)
		assert.Contains(t, getErrorResult(t, result).Text, "state was invalid")
	})

	t.Run("refuses expired deletion state", func(t *testing.T) {
		sealer, err := requeststate.New(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
		require.NoError(t, err)
		stateJSON, err := json.Marshal(deleteRepositoryState{
			Owner:        "owner",
			Repo:         "repo",
			RepositoryID: 123,
			ExpiresAt:    time.Now().Add(-time.Minute).Unix(),
		})
		require.NoError(t, err)
		state, err := sealer.Seal(context.Background(), stateJSON)
		require.NoError(t, err)
		deps := BaseDeps{
			Client:      mustNewGHClient(t, NewMockedHTTPClient()),
			StateSealer: sealer,
		}
		handler := serverTool.Handler(deps)

		request := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo"})
		request.Params.RequestState = state
		request.Params.InputResponses = mcp.InputResponseMap{
			deleteRepositoryConfirmationID: &mcp.ElicitResult{
				Action: "accept",
				Content: map[string]any{
					deleteRepositoryConfirmationField: "owner/repo",
				},
			},
		}
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.True(t, result.IsError)
		assert.Contains(t, getErrorResult(t, result).Text, "confirmation expired")
	})

	t.Run("refuses a changed deletion target", func(t *testing.T) {
		sealer, err := requeststate.New(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
		require.NoError(t, err)
		deps := BaseDeps{
			Client: mustNewGHClient(t, NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetReposByOwnerByRepo,
					mockResponse(t, http.StatusOK, map[string]any{"id": 123}),
				),
			)),
			StateSealer: sealer,
		}
		handler := serverTool.Handler(deps)

		firstRequest := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo"})
		firstResult, err := handler(ContextWithDeps(context.Background(), deps), &firstRequest)
		require.NoError(t, err)

		retry := createMCPRequest(map[string]any{"owner": "owner", "repo": "another"})
		retry.Params.RequestState = firstResult.RequestState
		retry.Params.InputResponses = mcp.InputResponseMap{
			deleteRepositoryConfirmationID: &mcp.ElicitResult{
				Action: "accept",
				Content: map[string]any{
					deleteRepositoryConfirmationField: "owner/repo",
				},
			},
		}
		result, err := handler(ContextWithDeps(context.Background(), deps), &retry)
		require.NoError(t, err)
		require.True(t, result.IsError)
		assert.Contains(t, getErrorResult(t, result).Text, "target changed")
	})

	t.Run("refuses a recreated repository", func(t *testing.T) {
		sealer, err := requeststate.New(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
		require.NoError(t, err)
		var repositoryLookups int
		client := NewMockedHTTPClient(
			WithRequestMatchHandler(
				GetReposByOwnerByRepo,
				http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					repositoryLookups++
					id := 123
					if repositoryLookups > 1 {
						id = 456
					}
					w.WriteHeader(http.StatusOK)
					require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"id": id}))
				}),
			),
		)
		deps := BaseDeps{
			Client:      mustNewGHClient(t, client),
			StateSealer: sealer,
		}
		handler := serverTool.Handler(deps)

		firstRequest := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo"})
		firstResult, err := handler(ContextWithDeps(context.Background(), deps), &firstRequest)
		require.NoError(t, err)

		retry := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo"})
		retry.Params.RequestState = firstResult.RequestState
		retry.Params.InputResponses = mcp.InputResponseMap{
			deleteRepositoryConfirmationID: &mcp.ElicitResult{
				Action: "accept",
				Content: map[string]any{
					deleteRepositoryConfirmationField: "owner/repo",
				},
			},
		}
		result, err := handler(ContextWithDeps(context.Background(), deps), &retry)
		require.NoError(t, err)
		require.True(t, result.IsError)
		assert.Contains(t, getErrorResult(t, result).Text, "identity changed")
	})

	t.Run("completes multi-round-trip elicitation before deleting", func(t *testing.T) {
		httpClient := NewMockedHTTPClient(
			WithRequestMatchHandler(
				GetReposByOwnerByRepo,
				mockResponse(t, http.StatusOK, map[string]any{"id": 123}),
			),
			WithRequestMatchHandler(
				DeleteReposByOwnerByRepo,
				mockResponse(t, http.StatusNoContent, nil),
			),
		)
		sealer, err := requeststate.NewRandom()
		require.NoError(t, err)
		deps := BaseDeps{
			Client:      mustNewGHClient(t, httpClient),
			StateSealer: sealer,
		}

		inv, err := inventory.NewBuilder().
			SetTools([]inventory.ServerTool{serverTool}).
			WithToolsets([]string{"all"}).
			Build()
		require.NoError(t, err)

		server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "v0.0.1"}, nil)
		server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
				return next(ContextWithDeps(ctx, deps), method, request)
			}
		})
		inv.RegisterTools(context.Background(), server, deps)

		serverTransport, clientTransport := mcp.NewInMemoryTransports()
		serverSession, err := server.Connect(context.Background(), serverTransport, nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = serverSession.Close() })

		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.1"}, &mcp.ClientOptions{
			ElicitationHandler: func(_ context.Context, _ *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				return &mcp.ElicitResult{
					Action: "accept",
					Content: map[string]any{
						deleteRepositoryConfirmationField: "owner/repo",
					},
				}, nil
			},
		})
		clientSession, err := client.Connect(context.Background(), clientTransport, nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = clientSession.Close() })

		result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "delete_repository",
			Arguments: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
		})
		require.NoError(t, err)
		require.False(t, result.IsError)
		assert.Contains(t, getTextResult(t, result).Text, "owner/repo was deleted")
	})

	t.Run("refuses mismatched confirmation", func(t *testing.T) {
		client := NewMockedHTTPClient(
			WithRequestMatchHandler(
				GetReposByOwnerByRepo,
				mockResponse(t, http.StatusOK, map[string]any{"id": 123}),
			),
		)
		result := invokeDeleteRepository(t, serverTool, client, &mcp.ElicitResult{
			Action: "accept",
			Content: map[string]any{
				deleteRepositoryConfirmationField: "owner/another-repo",
			},
		})

		require.True(t, result.IsError)
		assert.Contains(t, getErrorResult(t, result).Text, "did not match")
	})

	t.Run("refuses declined confirmation", func(t *testing.T) {
		client := NewMockedHTTPClient(
			WithRequestMatchHandler(
				GetReposByOwnerByRepo,
				mockResponse(t, http.StatusOK, map[string]any{"id": 123}),
			),
		)
		result := invokeDeleteRepository(t, serverTool, client, &mcp.ElicitResult{
			Action: "decline",
		})

		require.True(t, result.IsError)
		assert.Contains(t, getErrorResult(t, result).Text, "was not confirmed")
	})

	t.Run("returns GitHub API errors", func(t *testing.T) {
		client := NewMockedHTTPClient(
			WithRequestMatchHandler(
				GetReposByOwnerByRepo,
				mockResponse(t, http.StatusOK, map[string]any{"id": 123}),
			),
			WithRequestMatchHandler(
				DeleteReposByOwnerByRepo,
				mockResponse(t, http.StatusForbidden, map[string]any{"message": "Requires admin permissions"}),
			),
		)
		result := invokeDeleteRepository(t, serverTool, client, &mcp.ElicitResult{
			Action: "accept",
			Content: map[string]any{
				deleteRepositoryConfirmationField: "owner/repo",
			},
		})

		require.True(t, result.IsError)
		assert.Contains(t, getErrorResult(t, result).Text, "failed to delete repository")
	})
}

func invokeDeleteRepository(t *testing.T, tool inventory.ServerTool, httpClient *http.Client, confirmation *mcp.ElicitResult) *mcp.CallToolResult {
	t.Helper()

	sealer, err := requeststate.NewRandom()
	require.NoError(t, err)
	deps := BaseDeps{
		Client:      mustNewGHClient(t, httpClient),
		StateSealer: sealer,
	}
	handler := tool.Handler(deps)
	firstRequest := createMCPRequest(map[string]any{
		"owner": "owner",
		"repo":  "repo",
	})
	result, err := handler(ContextWithDeps(context.Background(), deps), &firstRequest)
	require.NoError(t, err)
	require.NotNil(t, result)
	if confirmation == nil {
		return result
	}

	retry := createMCPRequest(map[string]any{
		"owner": "owner",
		"repo":  "repo",
	})
	retry.Params.RequestState = result.RequestState
	retry.Params.InputResponses = mcp.InputResponseMap{
		deleteRepositoryConfirmationID: confirmation,
	}
	result, err = handler(ContextWithDeps(context.Background(), deps), &retry)
	require.NoError(t, err)
	require.NotNil(t, result)
	return result
}

func Test_ListBranches(t *testing.T) {
	// Verify tool definition once
	serverTool := ListBranches(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "list_branches", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "page")
	assert.Contains(t, schema.Properties, "perPage")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	// Setup mock branches for success case
	mockBranches := []*github.Branch{
		{
			Name:   new("main"),
			Commit: &github.RepositoryCommit{SHA: new("abc123")},
		},
		{
			Name:   new("develop"),
			Commit: &github.RepositoryCommit{SHA: new("def456")},
		},
	}

	// Test cases
	tests := []struct {
		name          string
		args          map[string]any
		mockResponses []MockBackendOption
		wantErr       bool
		errContains   string
	}{
		{
			name: "success",
			args: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"page":  float64(2),
			},
			mockResponses: []MockBackendOption{
				WithRequestMatch(
					GetReposBranchesByOwnerByRepo,
					mockBranches,
				),
			},
			wantErr: false,
		},
		{
			name: "missing owner",
			args: map[string]any{
				"repo": "repo",
			},
			mockResponses: []MockBackendOption{},
			wantErr:       false,
			errContains:   "missing required parameter: owner",
		},
		{
			name: "missing repo",
			args: map[string]any{
				"owner": "owner",
			},
			mockResponses: []MockBackendOption{},
			wantErr:       false,
			errContains:   "missing required parameter: repo",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create mock client
			mockClient := mustNewGHClient(t, NewMockedHTTPClient(tt.mockResponses...))
			deps := BaseDeps{
				Client: mockClient,
			}
			handler := serverTool.Handler(deps)

			// Create request
			request := createMCPRequest(tt.args)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			if tt.wantErr {
				require.NoError(t, err)
				if tt.errContains != "" {
					textContent := getErrorResult(t, result)
					assert.Contains(t, textContent.Text, tt.errContains)
				}
				return
			}

			require.NoError(t, err)
			require.NotNil(t, result)

			if tt.errContains != "" {
				textContent := getTextResult(t, result)
				assert.Contains(t, textContent.Text, tt.errContains)
				return
			}

			textContent := getTextResult(t, result)
			require.NotEmpty(t, textContent.Text)

			// Verify response
			var branches []*github.Branch
			err = json.Unmarshal([]byte(textContent.Text), &branches)
			require.NoError(t, err)
			assert.Len(t, branches, 2)
			assert.Equal(t, "main", *branches[0].Name)
			assert.Equal(t, "develop", *branches[1].Name)
		})
	}
}

func Test_DeleteFile(t *testing.T) {
	// Verify tool definition once
	serverTool := DeleteFile(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "delete_file", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "path")
	assert.Contains(t, schema.Properties, "message")
	assert.Contains(t, schema.Properties, "branch")
	// SHA is no longer required since we're using Git Data API
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "path", "message", "branch"})

	// Setup mock objects for Git Data API
	mockRef := &github.Reference{
		Ref: new("refs/heads/main"),
		Object: &github.GitObject{
			SHA: new("abc123"),
		},
	}

	mockCommit := &github.Commit{
		SHA: new("abc123"),
		Tree: &github.Tree{
			SHA: new("def456"),
		},
	}

	mockTree := &github.Tree{
		SHA: new("ghi789"),
	}

	mockNewCommit := &github.Commit{
		SHA:     new("jkl012"),
		Message: new("Delete example file"),
		HTMLURL: new("https://github.com/owner/repo/commit/jkl012"),
	}

	tests := []struct {
		name              string
		mockedClient      *http.Client
		requestArgs       map[string]any
		expectError       bool
		expectedCommitSHA string
		expectedErrMsg    string
	}{
		{
			name: "successful file deletion using Git Data API",
			mockedClient: NewMockedHTTPClient(
				// Get branch reference
				WithRequestMatch(
					GetReposGitRefByOwnerByRepoByRef,
					mockRef,
				),
				// Get commit
				WithRequestMatch(
					GetReposGitCommitsByOwnerByRepoByCommitSHA,
					mockCommit,
				),
				// Create tree
				WithRequestMatchHandler(
					PostReposGitTreesByOwnerByRepo,
					expectRequestBody(t, map[string]any{
						"base_tree": "def456",
						"tree": []any{
							map[string]any{
								"path": "docs/example.md",
								"mode": "100644",
								"type": "blob",
								"sha":  nil,
							},
						},
					}).andThen(
						mockResponse(t, http.StatusCreated, mockTree),
					),
				),
				// Create commit
				WithRequestMatchHandler(
					PostReposGitCommitsByOwnerByRepo,
					expectRequestBody(t, map[string]any{
						"message": "Delete example file",
						"tree":    "ghi789",
						"parents": []any{"abc123"},
					}).andThen(
						mockResponse(t, http.StatusCreated, mockNewCommit),
					),
				),
				// Update reference
				WithRequestMatchHandler(
					PatchReposGitRefsByOwnerByRepoByRef,
					expectRequestBody(t, map[string]any{
						"sha":   "jkl012",
						"force": false,
					}).andThen(
						mockResponse(t, http.StatusOK, &github.Reference{
							Ref: new("refs/heads/main"),
							Object: &github.GitObject{
								SHA: new("jkl012"),
							},
						}),
					),
				),
			),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"path":    "docs/example.md",
				"message": "Delete example file",
				"branch":  "main",
			},
			expectError:       false,
			expectedCommitSHA: "jkl012",
		},
		{
			name: "file deletion fails - branch not found",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetReposGitRefByOwnerByRepoByRef,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Reference not found"}`))
					}),
				),
			),
			requestArgs: map[string]any{
				"owner":   "owner",
				"repo":    "repo",
				"path":    "docs/nonexistent.md",
				"message": "Delete nonexistent file",
				"branch":  "nonexistent-branch",
			},
			expectError:    true,
			expectedErrMsg: "failed to get branch reference",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Unmarshal and verify the result
			var response map[string]any
			err = json.Unmarshal([]byte(textContent.Text), &response)
			require.NoError(t, err)

			// Verify the response contains the expected commit
			commit, ok := response["commit"].(map[string]any)
			require.True(t, ok)
			commitSHA, ok := commit["sha"].(string)
			require.True(t, ok)
			assert.Equal(t, tc.expectedCommitSHA, commitSHA)
		})
	}
}

func Test_ListTags(t *testing.T) {
	// Verify tool definition once
	serverTool := ListTags(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "list_tags", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	// Setup mock tags for success case
	mockTags := []*github.RepositoryTag{
		{
			Name: new("v1.0.0"),
			Commit: &github.Commit{
				SHA: new("v1.0.0-tag-sha"),
				URL: new("https://api.github.com/repos/owner/repo/commits/abc123"),
			},
			ZipballURL: new("https://github.com/owner/repo/zipball/v1.0.0"),
			TarballURL: new("https://github.com/owner/repo/tarball/v1.0.0"),
		},
		{
			Name: new("v0.9.0"),
			Commit: &github.Commit{
				SHA: new("v0.9.0-tag-sha"),
				URL: new("https://api.github.com/repos/owner/repo/commits/def456"),
			},
			ZipballURL: new("https://github.com/owner/repo/zipball/v0.9.0"),
			TarballURL: new("https://github.com/owner/repo/tarball/v0.9.0"),
		},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedTags   []*github.RepositoryTag
		expectedErrMsg string
	}{
		{
			name: "successful tags list",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetReposTagsByOwnerByRepo,
					expectPath(
						t,
						"/repos/owner/repo/tags",
					).andThen(
						mockResponse(t, http.StatusOK, mockTags),
					),
				),
			),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			expectError:  false,
			expectedTags: mockTags,
		},
		{
			name: "list tags fails",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetReposTagsByOwnerByRepo,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusInternalServerError)
						_, _ = w.Write([]byte(`{"message": "Internal Server Error"}`))
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			expectError:    true,
			expectedErrMsg: "failed to list tags",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Parse and verify the result
			var returnedTags []MinimalTag
			err = json.Unmarshal([]byte(textContent.Text), &returnedTags)
			require.NoError(t, err)

			// Verify each tag
			require.Equal(t, len(tc.expectedTags), len(returnedTags))
			for i, expectedTag := range tc.expectedTags {
				assert.Equal(t, *expectedTag.Name, returnedTags[i].Name)
				assert.Equal(t, *expectedTag.Commit.SHA, returnedTags[i].SHA)
			}
		})
	}
}

func Test_GetTag(t *testing.T) {
	// Verify tool definition once
	serverTool := GetTag(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "get_tag", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "tag")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "tag"})

	mockAnnotatedTagRef := &github.Reference{
		Ref: new("refs/tags/v1.0.0"),
		Object: &github.GitObject{
			Type: new("tag"),
			SHA:  new("v1.0.0-tag-sha"),
		},
	}

	mockLightweightTagRef := &github.Reference{
		Ref: new("refs/tags/v1.0.1"),
		Object: &github.GitObject{
			Type: new("commit"),
			SHA:  new("abc123"),
		},
	}

	mockTagObj := &github.Tag{
		SHA:     new("v1.0.0-tag-sha"),
		Tag:     new("v1.0.0"),
		Message: new("Release v1.0.0"),
		Object: &github.GitObject{
			Type: new("commit"),
			SHA:  new("abc123"),
		},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedTag    *github.Tag
		expectedRef    *github.Reference
		expectedErrMsg string
	}{
		{
			name: "successful tag retrieval",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetReposGitRefByOwnerByRepoByRef,
					expectPath(
						t,
						"/repos/owner/repo/git/ref/tags/v1.0.0",
					).andThen(
						mockResponse(t, http.StatusOK, mockAnnotatedTagRef),
					),
				),
				WithRequestMatchHandler(
					GetReposGitTagsByOwnerByRepoByTagSHA,
					expectPath(
						t,
						"/repos/owner/repo/git/tags/v1.0.0-tag-sha",
					).andThen(
						mockResponse(t, http.StatusOK, mockTagObj),
					),
				),
			),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"tag":   "v1.0.0",
			},
			expectError: false,
			expectedTag: mockTagObj,
		},
		{
			name: "tag reference not found",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetReposGitRefByOwnerByRepoByRef,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Reference does not exist"}`))
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"tag":   "v1.0.0",
			},
			expectError:    true,
			expectedErrMsg: "failed to get tag reference",
		},
		{
			name: "tag object not found",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatch(
					GetReposGitRefByOwnerByRepoByRef,
					mockAnnotatedTagRef,
				),
				WithRequestMatchHandler(
					GetReposGitTagsByOwnerByRepoByTagSHA,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Tag object does not exist"}`))
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"tag":   "v1.0.0",
			},
			expectError:    true,
			expectedErrMsg: "failed to get tag object",
		},
		{
			name: "successful lightweight tag retrieval",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetReposGitRefByOwnerByRepoByRef,
					expectPath(
						t,
						"/repos/owner/repo/git/ref/tags/v1.0.1",
					).andThen(
						mockResponse(t, http.StatusOK, mockLightweightTagRef),
					),
				),
			),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"tag":   "v1.0.1",
			},
			expectError: false,
			expectedRef: mockLightweightTagRef,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)

			// Parse the result and get the text content if no error
			textContent := getTextResult(t, result)

			// Parse and verify the result - annotated tag (full tag object)
			if tc.expectedTag != nil {
				var returnedTag github.Tag
				err = json.Unmarshal([]byte(textContent.Text), &returnedTag)
				require.NoError(t, err)

				assert.Equal(t, tc.expectedTag.GetSHA(), returnedTag.GetSHA())
				assert.Equal(t, tc.expectedTag.GetTag(), returnedTag.GetTag())
				assert.Equal(t, tc.expectedTag.GetMessage(), returnedTag.GetMessage())
				assert.Equal(t, tc.expectedTag.Object.GetType(), returnedTag.Object.GetType())
				assert.Equal(t, tc.expectedTag.Object.GetSHA(), returnedTag.Object.GetSHA())
			}

			// Parse and verify the result - lightweight tag (reference only)
			if tc.expectedRef != nil {
				var returnedRef github.Reference
				err = json.Unmarshal([]byte(textContent.Text), &returnedRef)
				require.NoError(t, err)

				assert.Equal(t, tc.expectedRef.GetRef(), returnedRef.GetRef())
				assert.Equal(t, tc.expectedRef.Object.GetType(), returnedRef.Object.GetType())
				assert.Equal(t, tc.expectedRef.Object.GetSHA(), returnedRef.Object.GetSHA())
			}
		})
	}
}

func Test_ListReleases(t *testing.T) {
	serverTool := ListReleases(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "list_releases", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "fields")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	mockReleases := []*github.RepositoryRelease{
		{
			ID:      1,
			TagName: "v1.0.0",
			Name:    new("First Release"),
		},
		{
			ID:      2,
			TagName: "v0.9.0",
			Name:    new("Beta Release"),
		},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedResult []*github.RepositoryRelease
		expectedErrMsg string
	}{
		{
			name: "successful releases list",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatch(
					GetReposReleasesByOwnerByRepo,
					mockReleases,
				),
			),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			expectError:    false,
			expectedResult: mockReleases,
		},
		{
			name: "releases list fails",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetReposReleasesByOwnerByRepo,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Not Found"}`))
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			expectError:    true,
			expectedErrMsg: "failed to list releases",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)
			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			if tc.expectError {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			textContent := getTextResult(t, result)
			var returnedReleases []MinimalRelease
			err = json.Unmarshal([]byte(textContent.Text), &returnedReleases)
			require.NoError(t, err)
			assert.Len(t, returnedReleases, len(tc.expectedResult))
			for i := range returnedReleases {
				assert.Equal(t, tc.expectedResult[i].TagName, returnedReleases[i].TagName)
			}
		})
	}
}

func Test_GetLatestRelease(t *testing.T) {
	serverTool := GetLatestRelease(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "get_latest_release", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	mockRelease := &github.RepositoryRelease{
		ID:      1,
		TagName: "v1.0.0",
		Name:    new("<script>alert(1)</script>can't \"quote\" AT&T\u200B"),
		Body:    new("<script>alert(1)</script><details>Notes</details>\u200B"),
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedResult *github.RepositoryRelease
		expectedErrMsg string
	}{
		{
			name: "successful latest release fetch",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatch(
					GetReposReleasesLatestByOwnerByRepo,
					mockRelease,
				),
			),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			expectError:    false,
			expectedResult: mockRelease,
		},
		{
			name: "latest release fetch fails",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetReposReleasesLatestByOwnerByRepo,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Not Found"}`))
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			expectError:    true,
			expectedErrMsg: "failed to get latest release",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)
			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			if tc.expectError {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			textContent := getTextResult(t, result)
			var returnedRelease github.RepositoryRelease
			err = json.Unmarshal([]byte(textContent.Text), &returnedRelease)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedResult.TagName, returnedRelease.TagName)
			assert.Equal(t, "can't \"quote\" AT&T", *returnedRelease.Name)
			assert.Equal(t, "<script>alert(1)</script><details>Notes</details>", *returnedRelease.Body)
		})
	}
}

func Test_GetReleaseByTag(t *testing.T) {
	serverTool := GetReleaseByTag(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "get_release_by_tag", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "tag")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "tag"})

	mockRelease := &github.RepositoryRelease{
		ID:      1,
		TagName: "v1.0.0",
		Name:    new("<script>alert(1)</script>can't \"quote\" AT&T\u200B"),
		Body:    new("<script>alert(1)</script><details>Notes</details>\u200B"),
		Assets: []*github.ReleaseAsset{
			{
				ID:   new(int64(1)),
				Name: new("release-v1.0.0.tar.gz"),
			},
		},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedResult *github.RepositoryRelease
		expectedErrMsg string
	}{
		{
			name: "successful release by tag fetch",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatch(
					GetReposReleasesTagsByOwnerByRepoByTag,
					mockRelease,
				),
			),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"tag":   "v1.0.0",
			},
			expectError:    false,
			expectedResult: mockRelease,
		},
		{
			name:         "missing owner parameter",
			mockedClient: NewMockedHTTPClient(),
			requestArgs: map[string]any{
				"repo": "repo",
				"tag":  "v1.0.0",
			},
			expectError:    false, // Returns tool error, not Go error
			expectedErrMsg: "missing required parameter: owner",
		},
		{
			name:         "missing repo parameter",
			mockedClient: NewMockedHTTPClient(),
			requestArgs: map[string]any{
				"owner": "owner",
				"tag":   "v1.0.0",
			},
			expectError:    false, // Returns tool error, not Go error
			expectedErrMsg: "missing required parameter: repo",
		},
		{
			name:         "missing tag parameter",
			mockedClient: NewMockedHTTPClient(),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			expectError:    false, // Returns tool error, not Go error
			expectedErrMsg: "missing required parameter: tag",
		},
		{
			name: "release by tag not found",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetReposReleasesTagsByOwnerByRepoByTag,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Not Found"}`))
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"tag":   "v999.0.0",
			},
			expectError:    false, // API errors return tool errors, not Go errors
			expectedErrMsg: "failed to get release by tag: v999.0.0",
		},
		{
			name: "server error",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetReposReleasesTagsByOwnerByRepoByTag,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusInternalServerError)
						_, _ = w.Write([]byte(`{"message": "Internal Server Error"}`))
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "owner",
				"repo":  "repo",
				"tag":   "v1.0.0",
			},
			expectError:    false, // API errors return tool errors, not Go errors
			expectedErrMsg: "failed to get release by tag: v1.0.0",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)

			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			if tc.expectError {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)

			if tc.expectedErrMsg != "" {
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.False(t, result.IsError)

			textContent := getTextResult(t, result)

			var returnedRelease github.RepositoryRelease
			err = json.Unmarshal([]byte(textContent.Text), &returnedRelease)
			require.NoError(t, err)

			assert.Equal(t, tc.expectedResult.ID, returnedRelease.ID)
			assert.Equal(t, tc.expectedResult.TagName, returnedRelease.TagName)
			assert.Equal(t, "can't \"quote\" AT&T", *returnedRelease.Name)
			if tc.expectedResult.Body != nil {
				assert.Equal(t, "<script>alert(1)</script><details>Notes</details>", *returnedRelease.Body)
			}
			if len(tc.expectedResult.Assets) > 0 {
				require.Len(t, returnedRelease.Assets, len(tc.expectedResult.Assets))
				assert.Equal(t, *tc.expectedResult.Assets[0].Name, *returnedRelease.Assets[0].Name)
			}
		})
	}
}

// Test_GetReleaseByTag_IFC_FeatureFlag verifies the IFC label on
// get_release_by_tag. The label is only present when the ifc_labels flag is
// enabled, and confidentiality is public only for a non-draft release on a
// public repo. A draft release is visible only to push-access users, so even
// on a public repo it must be labeled private. Guards against the same
// under-classification fixed for repository security advisories.
func Test_GetReleaseByTag_IFC_FeatureFlag(t *testing.T) {
	t.Parallel()

	serverTool := GetReleaseByTag(translations.NullTranslationHelper)

	makeRelease := func(draft bool) *github.RepositoryRelease {
		return &github.RepositoryRelease{
			ID:      1,
			TagName: "v1.0.0",
			Name:    new("v1.0.0"),
			Draft:   draft,
		}
	}

	makeMockClient := func(isPrivate bool, release *github.RepositoryRelease) *http.Client {
		return MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			GetReposReleasesTagsByOwnerByRepoByTag: mockResponse(t, http.StatusOK, release),
			GetReposByOwnerByRepo: mockResponse(t, http.StatusOK, map[string]any{
				"name":    "repo",
				"private": isPrivate,
			}),
		})
	}

	reqParams := map[string]any{"owner": "owner", "repo": "repo", "tag": "v1.0.0"}

	readIFC := func(t *testing.T, result *mcp.CallToolResult) (map[string]any, bool) {
		t.Helper()
		if result.Meta == nil {
			return nil, false
		}
		label, ok := result.Meta["ifc"]
		if !ok {
			return nil, false
		}
		labelJSON, err := json.Marshal(label)
		require.NoError(t, err)
		var labelMap map[string]any
		require.NoError(t, json.Unmarshal(labelJSON, &labelMap))
		return labelMap, true
	}

	t.Run("feature flag disabled omits ifc label", func(t *testing.T) {
		t.Parallel()
		deps := BaseDeps{Client: mustNewGHClient(t, makeMockClient(false, makeRelease(false)))}
		handler := serverTool.Handler(deps)

		request := createMCPRequest(reqParams)
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.False(t, result.IsError)
		assert.Nil(t, result.Meta)
	})

	t.Run("public repo with published release is public", func(t *testing.T) {
		t.Parallel()
		deps := BaseDeps{
			Client:         mustNewGHClient(t, makeMockClient(false, makeRelease(false))),
			featureChecker: featureCheckerFor(FeatureFlagIFCLabels),
		}
		handler := serverTool.Handler(deps)

		request := createMCPRequest(reqParams)
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.False(t, result.IsError)

		label, ok := readIFC(t, result)
		require.True(t, ok)
		assert.Equal(t, "trusted", label["integrity"])
		assert.Equal(t, "public", label["confidentiality"])
	})

	t.Run("public repo with draft release is private", func(t *testing.T) {
		t.Parallel()
		// Reviewer-class scenario: a draft release on a public repo is not
		// world-readable, so the label must not be public.
		deps := BaseDeps{
			Client:         mustNewGHClient(t, makeMockClient(false, makeRelease(true))),
			featureChecker: featureCheckerFor(FeatureFlagIFCLabels),
		}
		handler := serverTool.Handler(deps)

		request := createMCPRequest(reqParams)
		result, err := handler(ContextWithDeps(context.Background(), deps), &request)
		require.NoError(t, err)
		require.False(t, result.IsError)

		label, ok := readIFC(t, result)
		require.True(t, ok)
		assert.Equal(t, "trusted", label["integrity"])
		assert.Equal(t, "private", label["confidentiality"], "draft release on public repo must be private")
	})
}

func Test_GetTrafficViews(t *testing.T) {
	serverTool := GetTrafficViews(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "get_traffic_views", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "per")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	mockViews := &github.TrafficViews{
		Count:   new(1234),
		Uniques: new(567),
		Views: []*github.TrafficData{
			{
				Timestamp: &github.Timestamp{Time: time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)},
				Count:     new(100),
				Uniques:   new(40),
			},
		},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedCount  int
		expectedErrMsg string
	}{
		{
			name: "successful traffic views fetch",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatch(
					GetReposTrafficViewsByOwnerByRepo,
					mockViews,
				),
			),
			requestArgs:   map[string]any{"owner": "owner", "repo": "repo"},
			expectError:   false,
			expectedCount: 1234,
		},
		{
			name: "successful traffic views fetch with per=week",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatch(
					GetReposTrafficViewsByOwnerByRepo,
					mockViews,
				),
			),
			requestArgs:   map[string]any{"owner": "owner", "repo": "repo", "per": "week"},
			expectError:   false,
			expectedCount: 1234,
		},
		{
			name: "traffic views fetch fails without push access",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetReposTrafficViewsByOwnerByRepo,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusForbidden)
						_, _ = w.Write([]byte(`{"message": "Must have push access to repository"}`))
					}),
				),
			),
			requestArgs:    map[string]any{"owner": "owner", "repo": "repo"},
			expectError:    true,
			expectedErrMsg: "failed to get traffic views",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{Client: client}
			handler := serverTool.Handler(deps)
			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			require.NoError(t, err)
			textContent := getTextResult(t, result)
			if tc.expectError {
				assert.Contains(t, textContent.Text, tc.expectedErrMsg)
				return
			}

			var returned github.TrafficViews
			err = json.Unmarshal([]byte(textContent.Text), &returned)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedCount, returned.GetCount())
			require.Len(t, returned.Views, 1)
			assert.Equal(t, mockViews.Views[0].GetTimestamp().Time, returned.Views[0].GetTimestamp().Time)
			assert.Equal(t, 100, returned.Views[0].GetCount())
		})
	}
}

func Test_GetTrafficClones(t *testing.T) {
	serverTool := GetTrafficClones(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "get_traffic_clones", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "per")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	mockClones := &github.TrafficClones{
		Count:   new(88),
		Uniques: new(42),
		Clones: []*github.TrafficData{
			{Count: new(10), Uniques: new(6)},
		},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedCount  int
		expectedErrMsg string
	}{
		{
			name: "successful traffic clones fetch",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatch(GetReposTrafficClonesByOwnerByRepo, mockClones),
			),
			requestArgs:   map[string]any{"owner": "owner", "repo": "repo"},
			expectError:   false,
			expectedCount: 88,
		},
		{
			name: "traffic clones fetch fails without push access",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetReposTrafficClonesByOwnerByRepo,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusForbidden)
						_, _ = w.Write([]byte(`{"message": "Must have push access to repository"}`))
					}),
				),
			),
			requestArgs:    map[string]any{"owner": "owner", "repo": "repo"},
			expectError:    true,
			expectedErrMsg: "failed to get traffic clones",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{Client: client}
			handler := serverTool.Handler(deps)
			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			require.NoError(t, err)
			textContent := getTextResult(t, result)
			if tc.expectError {
				assert.Contains(t, textContent.Text, tc.expectedErrMsg)
				return
			}

			var returned github.TrafficClones
			err = json.Unmarshal([]byte(textContent.Text), &returned)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedCount, returned.GetCount())
		})
	}
}

func Test_GetTrafficReferrers(t *testing.T) {
	serverTool := GetTrafficReferrers(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "get_traffic_referrers", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.NotContains(t, schema.Properties, "per")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	mockReferrers := []*github.TrafficReferrer{
		{Referrer: new("google.com"), Count: new(120), Uniques: new(50)},
		{Referrer: new("github.com"), Count: new(80), Uniques: new(30)},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedLen    int
		expectedErrMsg string
	}{
		{
			name: "successful referrers fetch",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatch(GetReposTrafficPopularReferrersByOwnerByRepo, mockReferrers),
			),
			requestArgs: map[string]any{"owner": "owner", "repo": "repo"},
			expectError: false,
			expectedLen: 2,
		},
		{
			name: "referrers fetch fails without push access",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetReposTrafficPopularReferrersByOwnerByRepo,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusForbidden)
						_, _ = w.Write([]byte(`{"message": "Must have push access to repository"}`))
					}),
				),
			),
			requestArgs:    map[string]any{"owner": "owner", "repo": "repo"},
			expectError:    true,
			expectedErrMsg: "failed to get traffic referrers",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{Client: client}
			handler := serverTool.Handler(deps)
			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			require.NoError(t, err)
			textContent := getTextResult(t, result)
			if tc.expectError {
				assert.Contains(t, textContent.Text, tc.expectedErrMsg)
				return
			}

			var returned []*github.TrafficReferrer
			err = json.Unmarshal([]byte(textContent.Text), &returned)
			require.NoError(t, err)
			assert.Len(t, returned, tc.expectedLen)
			assert.Equal(t, "google.com", returned[0].GetReferrer())
		})
	}
}

func Test_GetTrafficPaths(t *testing.T) {
	serverTool := GetTrafficPaths(translations.NullTranslationHelper)
	tool := serverTool.Tool
	require.NoError(t, toolsnaps.Test(tool.Name, tool))

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "get_traffic_paths", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.NotContains(t, schema.Properties, "per")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	mockPaths := []*github.TrafficPath{
		{Path: new("/owner/repo"), Title: new("owner/repo"), Count: new(200), Uniques: new(90)},
		{Path: new("/owner/repo/issues"), Title: new("Issues"), Count: new(50), Uniques: new(20)},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedLen    int
		expectedErrMsg string
	}{
		{
			name: "successful paths fetch",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatch(GetReposTrafficPopularPathsByOwnerByRepo, mockPaths),
			),
			requestArgs: map[string]any{"owner": "owner", "repo": "repo"},
			expectError: false,
			expectedLen: 2,
		},
		{
			name: "paths fetch fails without push access",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetReposTrafficPopularPathsByOwnerByRepo,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusForbidden)
						_, _ = w.Write([]byte(`{"message": "Must have push access to repository"}`))
					}),
				),
			),
			requestArgs:    map[string]any{"owner": "owner", "repo": "repo"},
			expectError:    true,
			expectedErrMsg: "failed to get traffic paths",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{Client: client}
			handler := serverTool.Handler(deps)
			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			require.NoError(t, err)
			textContent := getTextResult(t, result)
			if tc.expectError {
				assert.Contains(t, textContent.Text, tc.expectedErrMsg)
				return
			}

			var returned []*github.TrafficPath
			err = json.Unmarshal([]byte(textContent.Text), &returned)
			require.NoError(t, err)
			assert.Len(t, returned, tc.expectedLen)
			assert.Equal(t, "/owner/repo", returned[0].GetPath())
		})
	}
}

func Test_looksLikeSHA(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected bool
	}{
		{
			name:     "full 40-character SHA",
			input:    "abc123def456abc123def456abc123def456abc1",
			expected: true,
		},
		{
			name:     "full 64-character SHA-256 ID",
			input:    sha256HelloBlob,
			expected: true,
		},
		{
			name:     "63 characters",
			input:    sha256HelloBlob[:63],
			expected: false,
		},
		{
			name:     "65 characters",
			input:    sha256HelloBlob + "0",
			expected: false,
		},
		{
			name:     "too short",
			input:    "abc123def456abc123def45",
			expected: false,
		},
		{
			name:     "too long - 41 characters",
			input:    "abc123def456abc123def456abc123def456abc12",
			expected: false,
		},
		{
			name:     "contains invalid character - space",
			input:    "abc123def456abc123def456 bc123def456abc1",
			expected: false,
		},
		{
			name:     "contains invalid character - dash",
			input:    "abc123def456abc123d-f456abc123def456abc1",
			expected: false,
		},
		{
			name:     "contains invalid character - g",
			input:    "abc123def456gbc123def456abc123def456abc1",
			expected: false,
		},
		{
			name:     "branch name with slash",
			input:    "feature/branch",
			expected: false,
		},
		{
			name:     "empty string",
			input:    "",
			expected: false,
		},
		{
			name:     "all zeros SHA",
			input:    "0000000000000000000000000000000000000000",
			expected: true,
		},
		{
			name:     "all f's SHA",
			input:    "ffffffffffffffffffffffffffffffffffffffff",
			expected: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := looksLikeSHA(tc.input)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func Test_filterPaths(t *testing.T) {
	tests := []struct {
		name       string
		tree       []*github.TreeEntry
		path       string
		maxResults int
		expected   []string
	}{
		{
			name: "file name",
			tree: []*github.TreeEntry{
				{Path: new("folder/foo.txt"), Type: new("blob")},
				{Path: new("bar.txt"), Type: new("blob")},
				{Path: new("nested/folder/foo.txt"), Type: new("blob")},
				{Path: new("nested/folder/baz.txt"), Type: new("blob")},
			},
			path:       "foo.txt",
			maxResults: -1,
			expected:   []string{"folder/foo.txt", "nested/folder/foo.txt"},
		},
		{
			name: "dir name",
			tree: []*github.TreeEntry{
				{Path: new("folder"), Type: new("tree")},
				{Path: new("bar.txt"), Type: new("blob")},
				{Path: new("nested/folder"), Type: new("tree")},
				{Path: new("nested/folder/baz.txt"), Type: new("blob")},
			},
			path:       "folder/",
			maxResults: -1,
			expected:   []string{"folder/", "nested/folder/"},
		},
		{
			name: "dir and file match",
			tree: []*github.TreeEntry{
				{Path: new("name"), Type: new("tree")},
				{Path: new("name"), Type: new("blob")},
			},
			path:       "name", // No trailing slash can match both files and directories
			maxResults: -1,
			expected:   []string{"name/", "name"},
		},
		{
			name: "dir only match",
			tree: []*github.TreeEntry{
				{Path: new("name"), Type: new("tree")},
				{Path: new("name"), Type: new("blob")},
			},
			path:       "name/", // Trialing slash ensures only directories are matched
			maxResults: -1,
			expected:   []string{"name/"},
		},
		{
			name: "max results limit 2",
			tree: []*github.TreeEntry{
				{Path: new("folder"), Type: new("tree")},
				{Path: new("nested/folder"), Type: new("tree")},
				{Path: new("nested/nested/folder"), Type: new("tree")},
			},
			path:       "folder/",
			maxResults: 2,
			expected:   []string{"folder/", "nested/folder/"},
		},
		{
			name: "max results limit 1",
			tree: []*github.TreeEntry{
				{Path: new("folder"), Type: new("tree")},
				{Path: new("nested/folder"), Type: new("tree")},
				{Path: new("nested/nested/folder"), Type: new("tree")},
			},
			path:       "folder/",
			maxResults: 1,
			expected:   []string{"folder/"},
		},
		{
			name: "max results limit 0",
			tree: []*github.TreeEntry{
				{Path: new("folder"), Type: new("tree")},
				{Path: new("nested/folder"), Type: new("tree")},
				{Path: new("nested/nested/folder"), Type: new("tree")},
			},
			path:       "folder/",
			maxResults: 0,
			expected:   []string{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := filterPaths(tc.tree, tc.path, tc.maxResults)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func Test_resolveGitReference(t *testing.T) {
	ctx := context.Background()
	owner := "owner"
	repo := "repo"

	tests := []struct {
		name           string
		ref            string
		sha            string
		mockSetup      func() *http.Client
		expectedOutput *raw.ContentOpts
		expectError    bool
		errorContains  string
	}{
		{
			name: "64-character SHA-256 ref is returned as-is",
			ref:  sha256HelloBlob,
			mockSetup: func() *http.Client {
				return NewMockedHTTPClient()
			},
			expectedOutput: &raw.ContentOpts{SHA: sha256HelloBlob},
		},
		{
			name: "sha takes precedence over ref",
			ref:  "refs/heads/main",
			sha:  "123sha456",
			mockSetup: func() *http.Client {
				// No API calls should be made when SHA is provided
				return NewMockedHTTPClient()
			},
			expectedOutput: &raw.ContentOpts{
				SHA: "123sha456",
			},
			expectError: false,
		},
		{
			name: "use default branch if ref and sha both empty",
			ref:  "",
			sha:  "",
			mockSetup: func() *http.Client {
				return NewMockedHTTPClient(
					WithRequestMatchHandler(
						GetReposByOwnerByRepo,
						http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
							w.WriteHeader(http.StatusOK)
							_, _ = w.Write([]byte(`{"name": "repo", "default_branch": "main"}`))
						}),
					),
					WithRequestMatchHandler(
						GetReposGitRefByOwnerByRepoByRef,
						http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							assert.Contains(t, r.URL.Path, "/git/ref/heads/main")
							w.WriteHeader(http.StatusOK)
							_, _ = w.Write([]byte(`{"ref": "refs/heads/main", "object": {"sha": "main-sha"}}`))
						}),
					),
				)
			},
			expectedOutput: &raw.ContentOpts{
				Ref: "refs/heads/main",
				SHA: "main-sha",
			},
			expectError: false,
		},
		{
			name: "fully qualified ref passed through unchanged",
			ref:  "refs/heads/feature-branch",
			sha:  "",
			mockSetup: func() *http.Client {
				return NewMockedHTTPClient(
					WithRequestMatchHandler(
						GetReposGitRefByOwnerByRepoByRef,
						http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							assert.Contains(t, r.URL.Path, "/git/ref/heads/feature-branch")
							w.WriteHeader(http.StatusOK)
							_, _ = w.Write([]byte(`{"ref": "refs/heads/feature-branch", "object": {"sha": "feature-sha"}}`))
						}),
					),
				)
			},
			expectedOutput: &raw.ContentOpts{
				Ref: "refs/heads/feature-branch",
				SHA: "feature-sha",
			},
			expectError: false,
		},
		{
			name: "short branch name resolves to refs/heads/",
			ref:  "main",
			sha:  "",
			mockSetup: func() *http.Client {
				return NewMockedHTTPClient(
					WithRequestMatchHandler(
						GetReposGitRefByOwnerByRepoByRef,
						http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							if strings.Contains(r.URL.Path, "/git/ref/heads/main") {
								w.WriteHeader(http.StatusOK)
								_, _ = w.Write([]byte(`{"ref": "refs/heads/main", "object": {"sha": "main-sha"}}`))
							} else {
								t.Errorf("Unexpected path: %s", r.URL.Path)
								w.WriteHeader(http.StatusNotFound)
							}
						}),
					),
				)
			},
			expectedOutput: &raw.ContentOpts{
				Ref: "refs/heads/main",
				SHA: "main-sha",
			},
			expectError: false,
		},
		{
			name: "short tag name falls back to refs/tags/ when branch not found",
			ref:  "v1.0.0",
			sha:  "",
			mockSetup: func() *http.Client {
				return NewMockedHTTPClient(
					WithRequestMatchHandler(
						GetReposGitRefByOwnerByRepoByRef,
						http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							switch {
							case strings.Contains(r.URL.Path, "/git/ref/heads/v1.0.0"):
								w.WriteHeader(http.StatusNotFound)
								_, _ = w.Write([]byte(`{"message": "Not Found"}`))
							case strings.Contains(r.URL.Path, "/git/ref/tags/v1.0.0"):
								w.WriteHeader(http.StatusOK)
								_, _ = w.Write([]byte(`{"ref": "refs/tags/v1.0.0", "object": {"sha": "tag-sha"}}`))
							default:
								t.Errorf("Unexpected path: %s", r.URL.Path)
								w.WriteHeader(http.StatusNotFound)
							}
						}),
					),
				)
			},
			expectedOutput: &raw.ContentOpts{
				Ref: "refs/tags/v1.0.0",
				SHA: "tag-sha",
			},
			expectError: false,
		},
		{
			name: "heads/ prefix gets refs/ prepended",
			ref:  "heads/feature-branch",
			sha:  "",
			mockSetup: func() *http.Client {
				return NewMockedHTTPClient(
					WithRequestMatchHandler(
						GetReposGitRefByOwnerByRepoByRef,
						http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							assert.Contains(t, r.URL.Path, "/git/ref/heads/feature-branch")
							w.WriteHeader(http.StatusOK)
							_, _ = w.Write([]byte(`{"ref": "refs/heads/feature-branch", "object": {"sha": "feature-sha"}}`))
						}),
					),
				)
			},
			expectedOutput: &raw.ContentOpts{
				Ref: "refs/heads/feature-branch",
				SHA: "feature-sha",
			},
			expectError: false,
		},
		{
			name: "tags/ prefix gets refs/ prepended",
			ref:  "tags/v1.0.0",
			sha:  "",
			mockSetup: func() *http.Client {
				return NewMockedHTTPClient(
					WithRequestMatchHandler(
						GetReposGitRefByOwnerByRepoByRef,
						http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							assert.Contains(t, r.URL.Path, "/git/ref/tags/v1.0.0")
							w.WriteHeader(http.StatusOK)
							_, _ = w.Write([]byte(`{"ref": "refs/tags/v1.0.0", "object": {"sha": "tag-sha"}}`))
						}),
					),
				)
			},
			expectedOutput: &raw.ContentOpts{
				Ref: "refs/tags/v1.0.0",
				SHA: "tag-sha",
			},
			expectError: false,
		},
		{
			name: "invalid short name that doesn't exist as branch or tag",
			ref:  "nonexistent",
			sha:  "",
			mockSetup: func() *http.Client {
				return NewMockedHTTPClient(
					WithRequestMatchHandler(
						GetReposGitRefByOwnerByRepoByRef,
						http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
							// Both branch and tag attempts should return 404
							w.WriteHeader(http.StatusNotFound)
							_, _ = w.Write([]byte(`{"message": "Not Found"}`))
						}),
					),
				)
			},
			expectError:   true,
			errorContains: "could not resolve ref \"nonexistent\" as a branch or a tag",
		},
		{
			name: "fully qualified pull request ref",
			ref:  "refs/pull/123/head",
			sha:  "",
			mockSetup: func() *http.Client {
				return NewMockedHTTPClient(
					WithRequestMatchHandler(
						GetReposGitRefByOwnerByRepoByRef,
						http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							assert.Contains(t, r.URL.Path, "/git/ref/pull/123/head")
							w.WriteHeader(http.StatusOK)
							_, _ = w.Write([]byte(`{"ref": "refs/pull/123/head", "object": {"sha": "pr-sha"}}`))
						}),
					),
				)
			},
			expectedOutput: &raw.ContentOpts{
				Ref: "refs/pull/123/head",
				SHA: "pr-sha",
			},
			expectError: false,
		},
		{
			name: "ref looks like full SHA with empty sha parameter",
			ref:  "abc123def456abc123def456abc123def456abc1",
			sha:  "",
			mockSetup: func() *http.Client {
				// No API calls should be made when ref looks like SHA
				return NewMockedHTTPClient()
			},
			expectedOutput: &raw.ContentOpts{
				SHA: "abc123def456abc123def456abc123def456abc1",
			},
			expectError: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockSetup())
			opts, _, err := resolveGitReference(ctx, client, owner, repo, tc.ref, tc.sha)

			if tc.expectError {
				require.Error(t, err)
				if tc.errorContains != "" {
					assert.Contains(t, err.Error(), tc.errorContains)
				}
				return
			}

			require.NoError(t, err)
			require.NotNil(t, opts)

			if tc.expectedOutput.SHA != "" {
				assert.Equal(t, tc.expectedOutput.SHA, opts.SHA)
			}
			if tc.expectedOutput.Ref != "" {
				assert.Equal(t, tc.expectedOutput.Ref, opts.Ref)
			}
		})
	}
}

func Test_ListStarredRepositories(t *testing.T) {
	// Verify tool definition once
	serverTool := ListStarredRepositories(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "list_starred_repositories", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "username")
	assert.Contains(t, schema.Properties, "sort")
	assert.Contains(t, schema.Properties, "direction")
	assert.Contains(t, schema.Properties, "page")
	assert.Contains(t, schema.Properties, "perPage")
	assert.Empty(t, schema.Required) // All parameters are optional

	// Setup mock starred repositories
	starredAt := time.Now().Add(-24 * time.Hour)
	updatedAt := time.Now().Add(-2 * time.Hour)
	mockStarredRepos := []*github.StarredRepository{
		{
			StarredAt: &github.Timestamp{Time: starredAt},
			Repository: &github.Repository{
				ID:              new(int64(12345)),
				Name:            new("awesome-repo"),
				FullName:        new("owner/awesome-repo"),
				Description:     new("An awesome repository"),
				HTMLURL:         new("https://github.com/owner/awesome-repo"),
				Language:        new("Go"),
				StargazersCount: new(100),
				ForksCount:      new(25),
				OpenIssuesCount: new(5),
				UpdatedAt:       &github.Timestamp{Time: updatedAt},
				Private:         new(false),
				Fork:            new(false),
				Archived:        new(false),
				DefaultBranch:   new("main"),
			},
		},
		{
			StarredAt: &github.Timestamp{Time: starredAt.Add(-12 * time.Hour)},
			Repository: &github.Repository{
				ID:              new(int64(67890)),
				Name:            new("cool-project"),
				FullName:        new("user/cool-project"),
				Description:     new("A very cool project"),
				HTMLURL:         new("https://github.com/user/cool-project"),
				Language:        new("Python"),
				StargazersCount: new(500),
				ForksCount:      new(75),
				OpenIssuesCount: new(10),
				UpdatedAt:       &github.Timestamp{Time: updatedAt.Add(-1 * time.Hour)},
				Private:         new(false),
				Fork:            new(true),
				Archived:        new(false),
				DefaultBranch:   new("master"),
			},
		},
	}

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedErrMsg string
		expectedCount  int
	}{
		{
			name: "successful list for authenticated user",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetUserStarred,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write(MustMarshal(mockStarredRepos))
					}),
				),
			),
			requestArgs:   map[string]any{},
			expectError:   false,
			expectedCount: 2,
		},
		{
			name: "successful list for specific user",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetUsersStarredByUsername,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusOK)
						_, _ = w.Write(MustMarshal(mockStarredRepos))
					}),
				),
			),
			requestArgs: map[string]any{
				"username": "testuser",
			},
			expectError:   false,
			expectedCount: 2,
		},
		{
			name: "list fails",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					GetUserStarred,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Not Found"}`))
					}),
				),
			),
			requestArgs:    map[string]any{},
			expectError:    true,
			expectedErrMsg: "failed to list starred repositories",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NotNil(t, result)
				textResult, ok := result.Content[0].(*mcp.TextContent)
				require.True(t, ok, "Expected text content")
				assert.Contains(t, textResult.Text, tc.expectedErrMsg)
			} else {
				require.NoError(t, err)
				require.NotNil(t, result)

				// Parse the result and get the text content
				textContent := getTextResult(t, result)

				// Unmarshal and verify the result
				var returnedRepos []MinimalRepository
				err = json.Unmarshal([]byte(textContent.Text), &returnedRepos)
				require.NoError(t, err)

				assert.Len(t, returnedRepos, tc.expectedCount)
				if tc.expectedCount > 0 {
					assert.Equal(t, "awesome-repo", returnedRepos[0].Name)
					assert.Equal(t, "owner/awesome-repo", returnedRepos[0].FullName)
				}
			}
		})
	}
}

func Test_StarRepository(t *testing.T) {
	// Verify tool definition once
	serverTool := StarRepository(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "star_repository", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedErrMsg string
	}{
		{
			name: "successful star",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					PutUserStarredByOwnerByRepo,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusNoContent)
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "testowner",
				"repo":  "testrepo",
			},
			expectError: false,
		},
		{
			name: "star fails",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					PutUserStarredByOwnerByRepo,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Not Found"}`))
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "testowner",
				"repo":  "nonexistent",
			},
			expectError:    true,
			expectedErrMsg: "failed to star repository",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NotNil(t, result)
				textResult, ok := result.Content[0].(*mcp.TextContent)
				require.True(t, ok, "Expected text content")
				assert.Contains(t, textResult.Text, tc.expectedErrMsg)
			} else {
				require.NoError(t, err)
				require.NotNil(t, result)

				// Parse the result and get the text content
				textContent := getTextResult(t, result)
				assert.Contains(t, textContent.Text, "Successfully starred repository")
			}
		})
	}
}

func Test_UnstarRepository(t *testing.T) {
	// Verify tool definition once
	serverTool := UnstarRepository(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "unstar_repository", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	tests := []struct {
		name           string
		mockedClient   *http.Client
		requestArgs    map[string]any
		expectError    bool
		expectedErrMsg string
	}{
		{
			name: "successful unstar",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					DeleteUserStarredByOwnerByRepo,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusNoContent)
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "testowner",
				"repo":  "testrepo",
			},
			expectError: false,
		},
		{
			name: "unstar fails",
			mockedClient: NewMockedHTTPClient(
				WithRequestMatchHandler(
					DeleteUserStarredByOwnerByRepo,
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"message": "Not Found"}`))
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "testowner",
				"repo":  "nonexistent",
			},
			expectError:    true,
			expectedErrMsg: "failed to unstar repository",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup client with mock
			client := mustNewGHClient(t, tc.mockedClient)
			deps := BaseDeps{
				Client: client,
			}
			handler := serverTool.Handler(deps)

			// Create call request
			request := createMCPRequest(tc.requestArgs)

			// Call handler
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			// Verify results
			if tc.expectError {
				require.NotNil(t, result)
				textResult, ok := result.Content[0].(*mcp.TextContent)
				require.True(t, ok, "Expected text content")
				assert.Contains(t, textResult.Text, tc.expectedErrMsg)
			} else {
				require.NoError(t, err)
				require.NotNil(t, result)

				// Parse the result and get the text content
				textContent := getTextResult(t, result)
				assert.Contains(t, textContent.Text, "Successfully unstarred repository")
			}
		})
	}
}
func Test_GetFileBlame(t *testing.T) {
	// Verify tool definition once
	serverTool := GetFileBlame(translations.NullTranslationHelper)
	tool := serverTool.Tool

	assert.True(t, serverTool.FeatureRule.IsZero(), "get_file_blame is not feature-flag gated")

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")
	assert.Equal(t, "get_file_blame", tool.Name)
	assert.NotEmpty(t, tool.Description)
	for _, key := range []string{"owner", "repo", "path", "ref", "start_line", "end_line", "perPage", "after"} {
		assert.Contains(t, schema.Properties, key, "schema missing property %q", key)
	}
	assert.NotContains(t, schema.Properties, "page")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo", "path"})
	require.NotNil(t, tool.Annotations)
	assert.True(t, tool.Annotations.ReadOnlyHint, "blame is read-only")

	// blameQueryShape is the GraphQL query shape used by all
	// network-touching subtests below. Defined once so changes to the wire
	// schema are made in a single place.
	type blameQueryShape = struct {
		Repository struct {
			DefaultBranchRef struct {
				Name githubv4.String
			}
			Object struct {
				Typename githubv4.String     `graphql:"__typename"`
				Commit   blameCommitFragment `graphql:"... on Commit"`
				Tag      struct {
					Target struct {
						Typename githubv4.String     `graphql:"__typename"`
						Commit   blameCommitFragment `graphql:"... on Commit"`
					}
				} `graphql:"... on Tag"`
			} `graphql:"object(expression: $ref)"`
		} `graphql:"repository(owner: $owner, name: $repo)"`
	}

	makeBlameVars := func(owner, repo, ref, path string) map[string]any {
		return map[string]any{
			"owner": githubv4.String(owner),
			"repo":  githubv4.String(repo),
			"ref":   githubv4.String(ref),
			"path":  githubv4.String(path),
		}
	}

	tests := []struct {
		name             string
		mockedClient     *http.Client
		requestArgs      map[string]any
		expectError      bool
		expectedErrMsg   string
		validateResponse func(t *testing.T, result string)
	}{
		{
			name: "successful blame using default branch (HEAD)",
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					blameQueryShape{},
					makeBlameVars("testowner", "testrepo", "HEAD", "README.md"),
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"defaultBranchRef": map[string]any{"name": "main"},
							"object": map[string]any{
								"__typename": "Commit",
								"blame": map[string]any{
									"ranges": []map[string]any{
										{
											"startingLine": 1, "endingLine": 5, "age": 2,
											"commit": map[string]any{
												"oid":           "abc123def456",
												"message":       "Initial commit\n\nLong body that should not appear in the response.",
												"committedDate": "2024-01-01T12:00:00Z",
												"author": map[string]any{
													"name": "John Doe",
													"user": map[string]any{"login": "johndoe", "url": "https://github.com/johndoe"},
												},
											},
										},
										{
											// Same commit as the first range -> must be deduplicated.
											"startingLine": 6, "endingLine": 7, "age": 2,
											"commit": map[string]any{
												"oid":           "abc123def456",
												"message":       "Initial commit\n\nLong body that should not appear in the response.",
												"committedDate": "2024-01-01T12:00:00Z",
												"author": map[string]any{
													"name": "John Doe",
													"user": map[string]any{"login": "johndoe", "url": "https://github.com/johndoe"},
												},
											},
										},
										{
											"startingLine": 8, "endingLine": 10, "age": 1,
											"commit": map[string]any{
												"oid":           "def456ghi789",
												"message":       "Update README",
												"committedDate": "2024-01-02T15:30:00Z",
												"author": map[string]any{
													"name": "Jane Smith",
													"user": map[string]any{"login": "janesmith", "url": "https://github.com/janesmith"},
												},
											},
										},
									},
								},
							},
						},
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "testowner",
				"repo":  "testrepo",
				"path":  "README.md",
			},
			validateResponse: func(t *testing.T, result string) {
				var br BlameResult
				require.NoError(t, json.Unmarshal([]byte(result), &br))
				assert.Equal(t, "testowner/testrepo", br.Repository)
				assert.Equal(t, "README.md", br.Path)
				assert.Equal(t, "main", br.Ref, "ref should resolve to default branch name")
				assert.False(t, br.Truncated)
				assert.Equal(t, 3, br.TotalRanges)
				assert.False(t, br.PageInfo.HasNextPage)
				assert.False(t, br.PageInfo.HasPreviousPage)
				assert.NotEmpty(t, br.PageInfo.StartCursor)
				assert.NotEmpty(t, br.PageInfo.EndCursor)
				require.Len(t, br.Ranges, 3)
				// Commits map is deduplicated.
				require.Len(t, br.Commits, 2)
				require.Contains(t, br.Commits, "abc123def456")
				require.Contains(t, br.Commits, "def456ghi789")
				// Multi-line message must be reduced to its headline.
				assert.Equal(t, "Initial commit", br.Commits["abc123def456"].MessageHeadline)
				assert.NotContains(t, result, "Long body that should not appear")
				assert.NotContains(t, result, `"email"`)
				assert.NotContains(t, result, "example.com")
				assert.NotContains(t, result, "john@example.com")
				assert.NotContains(t, result, "jane@example.com")
				// Login/URL pointers populated.
				require.NotNil(t, br.Commits["abc123def456"].Author.Login)
				assert.Equal(t, "johndoe", *br.Commits["abc123def456"].Author.Login)
			},
		},
		{
			name: "successful blame with explicit ref",
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					blameQueryShape{},
					makeBlameVars("testowner", "testrepo", "feature-branch", "src/main.go"),
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"defaultBranchRef": map[string]any{"name": "main"},
							"object": map[string]any{
								"__typename": "Commit",
								"blame": map[string]any{
									"ranges": []map[string]any{
										{
											"startingLine": 1, "endingLine": 3, "age": 1,
											"commit": map[string]any{
												"oid":           "xyz789abc123",
												"message":       "Add main function",
												"committedDate": "2024-01-03T10:00:00Z",
												"author": map[string]any{
													"name": "Bob Developer",
													"user": nil,
												},
											},
										},
									},
								},
							},
						},
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "testowner",
				"repo":  "testrepo",
				"path":  "src/main.go",
				"ref":   "feature-branch",
			},
			validateResponse: func(t *testing.T, result string) {
				var br BlameResult
				require.NoError(t, json.Unmarshal([]byte(result), &br))
				assert.Equal(t, "feature-branch", br.Ref, "explicit ref echoed back")
				require.Len(t, br.Ranges, 1)
				require.Contains(t, br.Commits, "xyz789abc123")
				assert.Nil(t, br.Commits["xyz789abc123"].Author.Login, "anonymous author has no login")
			},
		},
		{
			// Commit messages are user-authored and untrusted: the headline must be
			// truncated at the author's real first line break and then sanitized.
			name: "blame commit message headline is sanitized",
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					blameQueryShape{},
					makeBlameVars("testowner", "testrepo", "HEAD", "README.md"),
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"defaultBranchRef": map[string]any{"name": "main"},
							"object": map[string]any{
								"__typename": "Commit",
								"blame": map[string]any{
									"ranges": []map[string]any{
										{
											"startingLine": 1, "endingLine": 3, "age": 1,
											"commit": map[string]any{
												"oid":           "badc0ffee0000",
												"message":       maliciousText + "\n\nLong body that should not appear.",
												"committedDate": "2024-01-03T10:00:00Z",
												"author": map[string]any{
													"name": "Bob Developer",
													"user": nil,
												},
											},
										},
									},
								},
							},
						},
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "testowner",
				"repo":  "testrepo",
				"path":  "README.md",
			},
			validateResponse: func(t *testing.T, result string) {
				var br BlameResult
				require.NoError(t, json.Unmarshal([]byte(result), &br))
				require.Contains(t, br.Commits, "badc0ffee0000")
				assert.Equal(t, sanitizedText, br.Commits["badc0ffee0000"].MessageHeadline)
				assert.NotContains(t, result, "<script>")
				assert.NotContains(t, result, "Long body that should not appear")
			},
		},
		{
			name: "successful blame with annotated tag ref",
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					blameQueryShape{},
					makeBlameVars("testowner", "testrepo", "v1.0.0", "src/tagged.go"),
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"defaultBranchRef": map[string]any{"name": "main"},
							"object": map[string]any{
								"__typename": "Tag",
								"target": map[string]any{
									"__typename": "Commit",
									"blame": map[string]any{
										"ranges": []map[string]any{
											{
												"startingLine": 1, "endingLine": 2, "age": 1,
												"commit": map[string]any{
													"oid":           "taggedcommit123",
													"message":       "Tagged release commit",
													"committedDate": "2024-01-04T10:00:00Z",
													"author":        map[string]any{"name": "Tag Author", "user": nil},
												},
											},
										},
									},
								},
							},
						},
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "testowner",
				"repo":  "testrepo",
				"path":  "src/tagged.go",
				"ref":   "v1.0.0",
			},
			validateResponse: func(t *testing.T, result string) {
				var br BlameResult
				require.NoError(t, json.Unmarshal([]byte(result), &br))
				assert.Equal(t, "v1.0.0", br.Ref, "explicit annotated tag ref echoed back")
				require.Len(t, br.Ranges, 1)
				assert.Equal(t, "taggedcommit123", br.Ranges[0].CommitSHA)
				require.Contains(t, br.Commits, "taggedcommit123")
				assert.Equal(t, "Tagged release commit", br.Commits["taggedcommit123"].MessageHeadline,
					"commit metadata threads through the Tag.Target.Commit path")
				assert.Equal(t, "Tag Author", br.Commits["taggedcommit123"].Author.Name)
			},
		},
		{
			name: "empty blame ranges",
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					blameQueryShape{},
					makeBlameVars("testowner", "testrepo", "HEAD", "EMPTY.md"),
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"defaultBranchRef": map[string]any{"name": "main"},
							"object": map[string]any{
								"__typename": "Commit",
								"blame":      map[string]any{"ranges": []map[string]any{}},
							},
						},
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "testowner",
				"repo":  "testrepo",
				"path":  "EMPTY.md",
			},
			validateResponse: func(t *testing.T, result string) {
				var br BlameResult
				require.NoError(t, json.Unmarshal([]byte(result), &br))
				assert.Equal(t, 0, br.TotalRanges)
				assert.Empty(t, br.Ranges)
				assert.Empty(t, br.Commits)
				assert.False(t, br.PageInfo.HasNextPage)
				assert.False(t, br.PageInfo.HasPreviousPage)
				assert.False(t, br.Truncated)
				// Ranges should marshal as an empty array, not null.
				assert.Contains(t, result, `"ranges":[]`)
			},
		},
		{
			name: "ref resolves to non-commit object",
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					blameQueryShape{},
					makeBlameVars("testowner", "testrepo", "main", "docs"),
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"defaultBranchRef": map[string]any{"name": "main"},
							"object": map[string]any{
								"__typename": "Tree",
								"blame":      map[string]any{"ranges": []map[string]any{}},
							},
						},
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "testowner",
				"repo":  "testrepo",
				"path":  "docs",
				"ref":   "main",
			},
			expectError:    true,
			expectedErrMsg: "did not resolve to a commit",
		},
		{
			name: "ref not found",
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					blameQueryShape{},
					makeBlameVars("testowner", "testrepo", "no-such-ref", "README.md"),
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"defaultBranchRef": map[string]any{"name": "main"},
							"object":           nil,
						},
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "testowner",
				"repo":  "testrepo",
				"path":  "README.md",
				"ref":   "no-such-ref",
			},
			expectError:    true,
			expectedErrMsg: "was not found",
		},
		{
			name: "annotated tag target is not commit",
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					blameQueryShape{},
					makeBlameVars("testowner", "testrepo", "tree-tag", "README.md"),
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"defaultBranchRef": map[string]any{"name": "main"},
							"object": map[string]any{
								"__typename": "Tag",
								"target":     map[string]any{"__typename": "Tree"},
							},
						},
					}),
				),
			),
			requestArgs: map[string]any{
				"owner": "testowner",
				"repo":  "testrepo",
				"path":  "README.md",
				"ref":   "tree-tag",
			},
			expectError:    true,
			expectedErrMsg: "tag target did not resolve to a commit",
		},
		{
			name: "line-range filter clamps and drops ranges",
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					blameQueryShape{},
					makeBlameVars("testowner", "testrepo", "HEAD", "src/big.go"),
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"defaultBranchRef": map[string]any{"name": "main"},
							"object": map[string]any{
								"__typename": "Commit",
								"blame": map[string]any{
									"ranges": []map[string]any{
										{
											"startingLine": 1, "endingLine": 5, "age": 1,
											"commit": map[string]any{
												"oid": "sha-A", "message": "A", "committedDate": "2024-01-01T00:00:00Z",
												"author": map[string]any{"name": "a", "user": nil},
											},
										},
										{
											"startingLine": 6, "endingLine": 12, "age": 1,
											"commit": map[string]any{
												"oid": "sha-B", "message": "B", "committedDate": "2024-01-01T00:00:00Z",
												"author": map[string]any{"name": "b", "user": nil},
											},
										},
										{
											"startingLine": 13, "endingLine": 20, "age": 1,
											"commit": map[string]any{
												"oid": "sha-C", "message": "C", "committedDate": "2024-01-01T00:00:00Z",
												"author": map[string]any{"name": "c", "user": nil},
											},
										},
									},
								},
							},
						},
					}),
				),
			),
			requestArgs: map[string]any{
				"owner":      "testowner",
				"repo":       "testrepo",
				"path":       "src/big.go",
				"start_line": float64(8),
				"end_line":   float64(15),
			},
			validateResponse: func(t *testing.T, result string) {
				var br BlameResult
				require.NoError(t, json.Unmarshal([]byte(result), &br))
				// First range (1-5) is dropped; middle clamped to 8-12;
				// last clamped to 13-15.
				require.Len(t, br.Ranges, 2)
				assert.Equal(t, 8, br.Ranges[0].StartingLine)
				assert.Equal(t, 12, br.Ranges[0].EndingLine)
				assert.Equal(t, "sha-B", br.Ranges[0].CommitSHA)
				assert.Equal(t, 13, br.Ranges[1].StartingLine)
				assert.Equal(t, 15, br.Ranges[1].EndingLine)
				assert.Equal(t, "sha-C", br.Ranges[1].CommitSHA)
				assert.NotContains(t, br.Commits, "sha-A", "filtered-out commit must not appear")
			},
		},
		{
			name: "cursor pagination returns requested page",
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					blameQueryShape{},
					makeBlameVars("testowner", "testrepo", "HEAD", "src/paged.go"),
					githubv4mock.DataResponse(map[string]any{
						"repository": map[string]any{
							"defaultBranchRef": map[string]any{"name": "main"},
							"object": map[string]any{
								"__typename": "Commit",
								"blame": map[string]any{
									"ranges": []map[string]any{
										{
											"startingLine": 1, "endingLine": 1, "age": 1,
											"commit": map[string]any{
												"oid": "sha-A", "message": "A", "committedDate": "2024-01-01T00:00:00Z",
												"author": map[string]any{"name": "a", "user": nil},
											},
										},
										{
											"startingLine": 2, "endingLine": 2, "age": 1,
											"commit": map[string]any{
												"oid": "sha-B", "message": "B", "committedDate": "2024-01-01T00:00:00Z",
												"author": map[string]any{"name": "b", "user": nil},
											},
										},
										{
											"startingLine": 3, "endingLine": 3, "age": 1,
											"commit": map[string]any{
												"oid": "sha-C", "message": "C", "committedDate": "2024-01-01T00:00:00Z",
												"author": map[string]any{"name": "c", "user": nil},
											},
										},
									},
								},
							},
						},
					}),
				),
			),
			requestArgs: map[string]any{
				"owner":   "testowner",
				"repo":    "testrepo",
				"path":    "src/paged.go",
				"perPage": float64(1),
				"after":   encodeBlameCursor(1),
			},
			validateResponse: func(t *testing.T, result string) {
				var br BlameResult
				require.NoError(t, json.Unmarshal([]byte(result), &br))
				assert.Equal(t, 3, br.TotalRanges)
				require.Len(t, br.Ranges, 1)
				assert.Equal(t, "sha-B", br.Ranges[0].CommitSHA)
				require.Len(t, br.Commits, 1)
				require.Contains(t, br.Commits, "sha-B")
				assert.True(t, br.PageInfo.HasNextPage)
				assert.True(t, br.PageInfo.HasPreviousPage)
				assert.Equal(t, encodeBlameCursor(1), br.PageInfo.StartCursor)
				assert.Equal(t, encodeBlameCursor(2), br.PageInfo.EndCursor)
			},
		},
		{
			name: "GraphQL error is surfaced",
			mockedClient: githubv4mock.NewMockedHTTPClient(
				githubv4mock.NewQueryMatcher(
					blameQueryShape{},
					makeBlameVars("testowner", "testrepo", "main", "nonexistent.txt"),
					githubv4mock.ErrorResponse("file not found"),
				),
			),
			requestArgs: map[string]any{
				"owner": "testowner",
				"repo":  "testrepo",
				"path":  "nonexistent.txt",
				"ref":   "main",
			},
			expectError:    true,
			expectedErrMsg: "file not found",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := githubv4.NewClient(tc.mockedClient)
			deps := BaseDeps{GQLClient: client}
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tc.requestArgs)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)

			if tc.expectError {
				require.NoError(t, err)
				require.True(t, result.IsError)
				errorContent := getErrorResult(t, result)
				assert.Contains(t, errorContent.Text, tc.expectedErrMsg)
				return
			}

			require.NoError(t, err)
			require.False(t, result.IsError)
			textContent := getTextResult(t, result)
			if tc.validateResponse != nil {
				tc.validateResponse(t, textContent.Text)
			}
		})
	}

	// Path validation must short-circuit before any network call. We supply
	// a client with no matchers so any HTTP attempt would fail loudly.
	t.Run("path validation rejects bad inputs", func(t *testing.T) {
		client := githubv4.NewClient(githubv4mock.NewMockedHTTPClient())
		deps := BaseDeps{GQLClient: client}
		handler := serverTool.Handler(deps)

		cases := []struct {
			name string
			path string
			want string
		}{
			{"empty", "   ", "must not be empty"},
			{"absolute", "/etc/passwd", "must be relative"},
			{"traversal", "src/../../../etc/passwd", "must not contain '..'"},
			{"control char", "src/\x00bad.go", "control characters"},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				req := createMCPRequest(map[string]any{
					"owner": "o", "repo": "r", "path": c.path,
				})
				result, err := handler(ContextWithDeps(context.Background(), deps), &req)
				require.NoError(t, err)
				require.True(t, result.IsError, "expected validation error for %q", c.path)
				assert.Contains(t, getErrorResult(t, result).Text, c.want)
			})
		}
	})

	// Line-window and cursor pagination validation also short-circuits.
	t.Run("line-range argument validation", func(t *testing.T) {
		client := githubv4.NewClient(githubv4mock.NewMockedHTTPClient())
		deps := BaseDeps{GQLClient: client}
		handler := serverTool.Handler(deps)

		cases := []struct {
			name string
			args map[string]any
			want string
		}{
			{
				"end before start",
				map[string]any{"owner": "o", "repo": "r", "path": "f.go", "start_line": float64(10), "end_line": float64(5)},
				"end_line must be >= start_line when both are provided",
			},
			{
				"start line zero",
				map[string]any{"owner": "o", "repo": "r", "path": "f.go", "start_line": float64(0)},
				"start_line must be omitted or >= 1",
			},
			{
				"end line zero",
				map[string]any{"owner": "o", "repo": "r", "path": "f.go", "end_line": float64(0)},
				"end_line must be omitted or >= 1",
			},
			{
				"page not supported",
				map[string]any{"owner": "o", "repo": "r", "path": "f.go", "page": float64(1)},
				"cursor-based pagination",
			},
			{
				"invalid after cursor",
				map[string]any{"owner": "o", "repo": "r", "path": "f.go", "after": "not-a-cursor"},
				"after cursor is invalid",
			},
			{
				"perPage too large",
				map[string]any{"owner": "o", "repo": "r", "path": "f.go", "perPage": float64(101)},
				"perPage must be between 1 and 100 when provided",
			},
			{
				"perPage zero",
				map[string]any{"owner": "o", "repo": "r", "path": "f.go", "perPage": float64(0)},
				"perPage must be between 1 and 100 when provided",
			},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				req := createMCPRequest(c.args)
				result, err := handler(ContextWithDeps(context.Background(), deps), &req)
				require.NoError(t, err)
				require.True(t, result.IsError)
				assert.Contains(t, getErrorResult(t, result).Text, c.want)
			})
		}
	})

	// Truncation: hand-build a response with > maxBlameRanges to verify
	// the cap is applied and surfaced.
	t.Run("truncation at maxBlameRanges", func(t *testing.T) {
		ranges := make([]map[string]any, 0, maxBlameRanges+5)
		for i := range maxBlameRanges + 5 {
			ranges = append(ranges, map[string]any{
				"startingLine": i + 1, "endingLine": i + 1, "age": 0,
				"commit": map[string]any{
					"oid":           "sha-shared",
					"message":       "shared",
					"committedDate": "2024-01-01T00:00:00Z",
					"author":        map[string]any{"name": "n", "user": nil},
				},
			})
		}
		mocked := githubv4mock.NewMockedHTTPClient(
			githubv4mock.NewQueryMatcher(
				blameQueryShape{},
				makeBlameVars("o", "r", "HEAD", "huge.txt"),
				githubv4mock.DataResponse(map[string]any{
					"repository": map[string]any{
						"defaultBranchRef": map[string]any{"name": "main"},
						"object": map[string]any{
							"__typename": "Commit",
							"blame":      map[string]any{"ranges": ranges},
						},
					},
				}),
			),
		)
		// Use a large perPage so the truncated set is observable on a
		// single page.
		req := createMCPRequest(map[string]any{
			"owner": "o", "repo": "r", "path": "huge.txt", "perPage": float64(100),
		})
		client := githubv4.NewClient(mocked)
		deps := BaseDeps{GQLClient: client}
		handler := serverTool.Handler(deps)
		result, err := handler(ContextWithDeps(context.Background(), deps), &req)
		require.NoError(t, err)
		require.False(t, result.IsError)

		var br BlameResult
		require.NoError(t, json.Unmarshal([]byte(getTextResult(t, result).Text), &br))
		assert.True(t, br.Truncated, "truncation flag must be set")
		assert.Equal(t, maxBlameRanges+5, br.TotalRanges)
		assert.Len(t, br.Ranges, 100, "perPage limits the page size")
		assert.True(t, br.PageInfo.HasNextPage)
		assert.NotEmpty(t, br.PageInfo.EndCursor)
	})
}

func Test_ListRepositoryCollaborators(t *testing.T) {
	// Verify tool definition once
	serverTool := ListRepositoryCollaborators(translations.NullTranslationHelper)
	tool := serverTool.Tool

	schema, ok := tool.InputSchema.(*jsonschema.Schema)
	require.True(t, ok, "InputSchema should be *jsonschema.Schema")

	assert.Equal(t, "list_repository_collaborators", tool.Name)
	assert.NotEmpty(t, tool.Description)
	assert.True(t, tool.Annotations.ReadOnlyHint)
	assert.Contains(t, schema.Properties, "owner")
	assert.Contains(t, schema.Properties, "repo")
	assert.Contains(t, schema.Properties, "affiliation")
	assert.Contains(t, schema.Properties, "page")
	assert.Contains(t, schema.Properties, "perPage")
	assert.ElementsMatch(t, schema.Required, []string{"owner", "repo"})

	mockCollaborators := []*github.User{
		{
			Login:    new("user1"),
			ID:       new(int64(101)),
			RoleName: new("admin"),
		},
		{
			Login:    new("user2"),
			ID:       new(int64(102)),
			RoleName: new("write"),
		},
	}

	tests := []struct {
		name          string
		args          map[string]any
		mockResponses []MockBackendOption
		errContains   string
	}{
		{
			name: "success",
			args: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			mockResponses: []MockBackendOption{
				WithRequestMatch(
					ListCollaborators,
					mockCollaborators,
				),
			},
		},
		{
			name: "success with affiliation filter",
			args: map[string]any{
				"owner":       "owner",
				"repo":        "repo",
				"affiliation": "direct",
			},
			mockResponses: []MockBackendOption{
				WithRequestMatch(
					ListCollaborators,
					mockCollaborators,
				),
			},
		},
		{
			name: "missing owner",
			args: map[string]any{
				"repo": "repo",
			},
			mockResponses: []MockBackendOption{},
			errContains:   "missing required parameter: owner",
		},
		{
			name: "missing repo",
			args: map[string]any{
				"owner": "owner",
			},
			mockResponses: []MockBackendOption{},
			errContains:   "missing required parameter: repo",
		},
		{
			name: "empty collaborators returns empty array",
			args: map[string]any{
				"owner": "owner",
				"repo":  "repo",
			},
			mockResponses: []MockBackendOption{
				WithRequestMatch(
					ListCollaborators,
					[]*github.User{},
				),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockClient := mustNewGHClient(t, NewMockedHTTPClient(tt.mockResponses...))
			deps := BaseDeps{
				Client: mockClient,
			}
			handler := serverTool.Handler(deps)

			request := createMCPRequest(tt.args)
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			require.NotNil(t, result)

			if tt.errContains != "" {
				textContent := getTextResult(t, result)
				assert.Contains(t, textContent.Text, tt.errContains)
				return
			}

			textContent := getTextResult(t, result)
			require.NotEmpty(t, textContent.Text)

			var response struct {
				Items     []MinimalCollaborator `json:"items"`
				NextPage  int                   `json:"nextPage"`
				PrevPage  int                   `json:"prevPage"`
				FirstPage int                   `json:"firstPage"`
				LastPage  int                   `json:"lastPage"`
			}
			err = json.Unmarshal([]byte(textContent.Text), &response)
			require.NoError(t, err)

			if tt.name == "empty collaborators returns empty array" {
				assert.Empty(t, response.Items)
				return
			}

			collaborators := response.Items
			assert.Len(t, collaborators, 2)
			assert.Equal(t, "user1", collaborators[0].Login)
			assert.Equal(t, int64(101), collaborators[0].ID)
			assert.Equal(t, "admin", collaborators[0].RoleName)
			assert.Equal(t, "user2", collaborators[1].Login)
			assert.Equal(t, int64(102), collaborators[1].ID)
			assert.Equal(t, "write", collaborators[1].RoleName)
		})
	}
}
