package github

import (
	"bufio"
	"context"
	"crypto/sha1" //nolint:gosec // Git object IDs use SHA-1 by definition.
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/raw"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const filesExtensionID = "io.modelcontextprotocol/files"

// FileDownloadOptions configures the public files-extension download path for a
// trusted deployment. A non-standard REST base URL is allowed only when the
// deployment identifies GitHub.com with CUS route-off enabled and the URL
// exactly matches its configured CUS base URL.
type FileDownloadOptions struct {
	GitHubDotCom bool
	CUSRouteOff  bool
	CUSBaseURL   string
	Transport    http.RoundTripper
}

// FileDownloadOptionsProvider is an optional dependency extension for
// deployments that need to opt into trusted CUS routing or instrument anonymous
// public download requests. Transport must be a separate, credential-free
// transport and must not reuse the authenticated GitHub transport.
type FileDownloadOptionsProvider interface {
	GetFileDownloadOptions(context.Context) FileDownloadOptions
}

func fileDownloadOptions(ctx context.Context, deps ToolDependencies) FileDownloadOptions {
	if provider, ok := deps.(FileDownloadOptionsProvider); ok {
		return provider.GetFileDownloadOptions(ctx)
	}
	return FileDownloadOptions{}
}

func clientAcceptsFileDownloads(req *mcp.CallToolRequest) bool {
	if req == nil || req.Params == nil || req.ProtocolVersion() < inventory.ProtocolVersionMultiRoundTrip ||
		req.Params.Meta[mcp.MetaKeyClientCapabilities] == nil {
		return false
	}
	raw, err := json.Marshal(req.Params.Meta[mcp.MetaKeyClientCapabilities])
	if err != nil {
		return false
	}
	var caps struct {
		Extensions map[string]json.RawMessage `json:"extensions"`
	}
	if json.Unmarshal(raw, &caps) != nil {
		return false
	}
	var value struct {
		Download json.RawMessage `json:"download"`
		Revision string          `json:"revision"`
	}
	if json.Unmarshal(caps.Extensions[filesExtensionID], &value) != nil || value.Revision != "" {
		return false
	}
	var download map[string]any
	return json.Unmarshal(value.Download, &download) == nil && download != nil
}

func publicGitHubRepository(ctx context.Context, client *github.Client, owner, repo string, options FileDownloadOptions) (string, bool) {
	standardGitHubAPI := client.BaseURL() == "https://api.github.com/"
	trustedGitHubCUSRoute := options.GitHubDotCom && options.CUSRouteOff &&
		options.CUSBaseURL != "" && client.BaseURL() == options.CUSBaseURL
	if !standardGitHubAPI && !trustedGitHubCUSRoute {
		return "", false
	}
	r, resp, err := client.Repositories.Get(ctx, owner, repo)
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil || r == nil || r.Private == nil || *r.Private || r.GetVisibility() != "public" {
		return "", false
	}
	return r.GetFullName(), true
}

func publicFileDownload(ctx context.Context, client *github.Client, transport http.RoundTripper, repository, path string, ref *raw.ContentOpts, file *github.RepositoryContent, successNote string) *mcp.CallToolResult {
	fail := func() *mcp.CallToolResult {
		return utils.NewToolResultError("public file download is unavailable")
	}
	owner, repo, ok := strings.Cut(repository, "/")
	if !ok {
		return fail()
	}
	for _, s := range []string{owner, repo} {
		if s == "" || s == "." || s == ".." || strings.ContainsAny(s, "/\\") || url.PathEscape(s) != s {
			return fail()
		}
	}
	for s := range strings.SplitSeq(path, "/") {
		if s == "" || s == "." || s == ".." || strings.Contains(s, "\\") {
			return fail()
		}
	}
	size := int64(file.GetSize())
	if file.Size == nil || size < 0 || size > 100*1024*1024 || !looksLikeSHA(file.GetSHA()) {
		return fail()
	}
	commit := ref.SHA
	if !looksLikeSHA(commit) || strings.HasPrefix(ref.Ref, "refs/tags/") {
		// A tag may point to a tag object, and an explicit SHA may be abbreviated.
		commitRef := commit
		if strings.HasPrefix(ref.Ref, "refs/tags/") {
			commitRef = ref.Ref
		}
		resolved, resp, err := client.Repositories.GetCommitSHA1(ctx, owner, repo, commitRef, "")
		if resp != nil && resp.Body != nil {
			defer func() { _ = resp.Body.Close() }()
		}
		if err != nil || !looksLikeSHA(resolved) {
			return fail()
		}
		commit = resolved
	}
	target := url.URL{Scheme: "https", Host: "raw.githubusercontent.com", Path: "/" + owner + "/" + repo + "/" + strings.ToLower(commit) + "/" + path}
	if transport == nil {
		transport = http.DefaultTransport
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return fail()
	}
	anonymous := &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := anonymous.Do(request)
	if err != nil {
		return fail()
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fail()
	}

	reader := bufio.NewReader(io.LimitReader(resp.Body, size+1))
	sample, _ := reader.Peek(512)
	mimeType := http.DetectContentType(sample)
	gitHash := sha1.New() //nolint:gosec // Git object IDs use SHA-1.
	if len(file.GetSHA()) == sha256.Size*2 {
		gitHash = sha256.New()
	}
	_, _ = fmt.Fprintf(gitHash, "blob %d\x00", size)
	digest := sha256.New()
	n, err := io.Copy(io.MultiWriter(gitHash, digest), reader)
	if err != nil || n != size || !strings.EqualFold(hex.EncodeToString(gitHash.Sum(nil)), file.GetSHA()) {
		return fail()
	}
	result := utils.NewToolResultText(fmt.Sprintf("File %s is available for download (SHA: %s).%s", file.GetName(), file.GetSHA(), successNote))
	result.Meta = mcp.Meta{filesExtensionID: map[string]any{
		"downloads": []any{map[string]any{
			"name": file.GetName(), "mimeType": mimeType, "size": size,
			"url": target.String(), "credentials": "omit",
			"digest": map[string]string{"algorithm": "sha-256", "value": base64.RawURLEncoding.EncodeToString(digest.Sum(nil))},
		}},
	}}
	return result
}
