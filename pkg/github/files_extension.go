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

// FileDownloadTransportProvider is an optional dependency extension for
// deployments that need to instrument anonymous public download requests.
// The transport must be credential-free and must not reuse the authenticated
// GitHub transport.
type FileDownloadTransportProvider interface {
	GetFileDownloadTransport(context.Context) http.RoundTripper
}

func fileDownloadTransport(ctx context.Context, deps ToolDependencies) http.RoundTripper {
	if provider, ok := deps.(FileDownloadTransportProvider); ok {
		return provider.GetFileDownloadTransport(ctx)
	}
	return nil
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

// githubRepositoryVisibility classifies a github.com repository from an
// explicit visibility value; anything else (internal, missing, unknown) is
// neither public nor private. fullName is the canonical owner/repo.
func githubRepositoryVisibility(ctx context.Context, client *github.Client, owner, repo string) (fullName string, public, private bool) {
	if client.BaseURL() != "https://api.github.com/" {
		return "", false, false
	}
	r, resp, err := client.Repositories.Get(ctx, owner, repo)
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil || r == nil || r.Private == nil || r.GetFullName() == "" {
		return "", false, false
	}
	switch {
	case !*r.Private && r.GetVisibility() == "public":
		return r.GetFullName(), true, false
	case *r.Private && r.GetVisibility() == "private":
		return r.GetFullName(), false, true
	}
	return "", false, false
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

const (
	// GitHub documents no lifetime for these tokens. They are assumed to last
	// about a minute from issue, which is unverified at runtime, so the
	// advertised expiry subtracts a safety margin from that assumption.
	assumedSignedFileDownloadTTL   = 60 * time.Second
	signedFileDownloadExpiryMargin = 30 * time.Second
	maxFileDownloadSize            = 100 * 1024 * 1024
	lfsPointerPrefix               = "version https://git-lfs.github.com/spec/v1"
)

// signedDownloadHosts are the only hosts a Contents API download_url may point
// at before it is handed to a client. Media (LFS) and render hosts are not
// verified and are therefore excluded.
var signedDownloadHosts = map[string]bool{"raw.githubusercontent.com": true}

func isLFSPointer(file *github.RepositoryContent) bool {
	content, err := file.GetContent()
	return err == nil && strings.HasPrefix(content, lfsPointerPrefix)
}

// validSignedDownloadURL reports whether rawURL is exactly the GitHub
// raw-content URL for the canonical repository, one of the accepted ref
// spellings and the requested path. The URL carries a bearer token, so nothing
// about it may be echoed in errors or logs.
func validSignedDownloadURL(rawURL, repository, ref, path string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Port() != "" ||
		!signedDownloadHosts[strings.ToLower(u.Hostname())] {
		return false
	}
	escaped := strings.ToLower(u.EscapedPath())
	if strings.Contains(escaped, "%2f") || strings.Contains(escaped, "%5c") || strings.Contains(u.Path, "\\") {
		return false
	}
	if !strings.HasPrefix(u.Path, "/") {
		return false
	}
	for segment := range strings.SplitSeq(u.Path[1:], "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	refs := []string{ref}
	for _, prefix := range []string{"refs/heads/", "refs/tags/"} {
		if short, ok := strings.CutPrefix(ref, prefix); ok {
			refs = append(refs, short)
		}
	}
	for _, candidate := range refs {
		if candidate == "" {
			continue
		}
		suffix := "/" + candidate + "/" + path
		repoPart, ok := strings.CutSuffix(u.Path, suffix)
		if ok && strings.EqualFold(repoPart, "/"+repository) {
			return true
		}
	}
	return false
}

// signedFileDownload hands GitHub's short-lived Contents API download_url to
// an opted-in client in the extension _meta only. The URL is a bearer
// capability: anyone holding it can fetch the file until it expires. Callers
// must have checked the flag, the client's download capability and that the
// repository is private. A nil result means the legacy behavior applies.
//
// requestStart must be captured before the Contents API call: the token is
// issued during that call, so counting from it can never outlive the token.
func signedFileDownload(repository, ref, path string, requestStart time.Time, file *github.RepositoryContent, successNote string) *mcp.CallToolResult {
	if isLFSPointer(file) {
		return nil
	}
	expiresAt := requestStart.Add(assumedSignedFileDownloadTTL - signedFileDownloadExpiryMargin).Truncate(time.Second)
	size := int64(file.GetSize())
	if file.Size == nil || size < 0 || size > maxFileDownloadSize || !validSignedDownloadURL(file.GetDownloadURL(), repository, ref, path) || !expiresAt.After(time.Now()) {
		return utils.NewToolResultError("file download is unavailable")
	}
	result := utils.NewToolResultText(fmt.Sprintf("File %s is available for download until %s (SHA: %s).%s", file.GetName(), expiresAt.UTC().Format(time.RFC3339), file.GetSHA(), successNote))
	result.Meta = mcp.Meta{filesExtensionID: map[string]any{
		"downloads": []any{map[string]any{
			"name": file.GetName(), "mimeType": "application/octet-stream", "size": size,
			"url": file.GetDownloadURL(), "credentials": "omit",
			"expiresAt": expiresAt.UTC().Format(time.RFC3339),
		}},
	}}
	return result
}

// tokenBearingDownloadURL reports whether a Contents API download_url may carry
// a credential. It is a fail-closed allowlist: a URL is shown only if it is an
// absolute http(s) URL with a host, no userinfo, and no '?', '#' or ';', and
// every percent-escape decodes to a byte that is neither a query/path-parameter
// delimiter (/ ? # ; & = %) nor a control character. Everything else is treated
// as a bearer credential that must never reach the model, logs or telemetry.
func tokenBearingDownloadURL(rawURL string) bool {
	if rawURL == "" {
		return false
	}
	if strings.ContainsAny(rawURL, "?#;") {
		return true
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return true
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "https" && scheme != "http") || strings.Trim(u.Hostname(), ".") == "" {
		return true
	}
	for i := range len(rawURL) {
		if rawURL[i] != '%' {
			continue
		}
		if i+2 >= len(rawURL) {
			return true
		}
		decoded, err := hex.DecodeString(rawURL[i+1 : i+3])
		if err != nil || decoded[0] < 0x20 || decoded[0] == 0x7f || strings.IndexByte("/?#;&=%", decoded[0]) >= 0 {
			return true
		}
	}
	return false
}
