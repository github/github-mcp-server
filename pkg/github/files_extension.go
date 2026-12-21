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

	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const filesExtensionID = "io.modelcontextprotocol/files"

func clientAcceptsFileDownloads(req *mcp.CallToolRequest) bool {
	if req == nil || req.Params == nil || req.Params.Meta[mcp.MetaKeyClientCapabilities] == nil {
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

func isPublicGitHubRepository(ctx context.Context, client *github.Client, owner, repo string) bool {
	if client.BaseURL() != "https://api.github.com/" {
		return false
	}
	r, resp, err := client.Repositories.Get(ctx, owner, repo)
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	return err == nil && r != nil && r.Private != nil && !*r.Private && r.GetVisibility() == "public"
}

func publicFileDownload(ctx context.Context, transport http.RoundTripper, owner, repo string, file *github.RepositoryContent, successNote string) *mcp.CallToolResult {
	fail := func() *mcp.CallToolResult {
		return utils.NewToolResultError("public file download is unavailable")
	}
	// Only validated GitHub path segments may be incorporated into the target.
	for _, s := range []string{owner, repo} {
		if s == "" || s == "." || s == ".." || strings.ContainsAny(s, "/\\") || url.PathEscape(s) != s {
			return fail()
		}
	}
	size := int64(file.GetSize())
	if file.Size == nil || size < 0 || size > 100*1024*1024 || !looksLikeSHA(file.GetSHA()) {
		return fail()
	}
	target := fmt.Sprintf("https://api.github.com/repos/%s/%s/git/blobs/%s", owner, repo, file.GetSHA())
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fail()
	}
	request.Header.Set("Accept", "application/vnd.github.raw+json")
	request.Header.Set("User-Agent", "github-mcp-server")
	client := &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(request)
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
			"url": target, "credentials": "omit",
			"headers": map[string]string{"Accept": "application/vnd.github.raw+json"},
			"digest":  map[string]string{"algorithm": "sha-256", "value": base64.RawURLEncoding.EncodeToString(digest.Sum(nil))},
		}},
	}}
	return result
}
