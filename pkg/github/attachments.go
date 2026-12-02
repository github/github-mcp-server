package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	ghErrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/ifc"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The encoded limit leaves about 240 KB for JSON under the default 5 MiB HTTP limit.
const maxAttachmentBytes = 3_750_000

var attachmentURLPattern = regexp.MustCompile(`^https://github\.com/user-attachments/assets/[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

var attachmentMediaTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".mp4": "video/mp4",
}

type UploadAttachmentInput struct {
	Owner         string `json:"owner" jsonschema:"Repository owner"`
	Repo          string `json:"repo" jsonschema:"Repository name"`
	Filename      string `json:"filename" jsonschema:"File name with a PNG, JPEG, GIF, or MP4 extension"`
	ContentBase64 string `json:"content_base64" jsonschema:"File bytes encoded as standard base64. Maximum decoded size is 3.75 MB"`
}

type UploadAttachmentOutput struct {
	URL string `json:"url" jsonschema:"Permanent GitHub attachment URL"`
}

// UploadAttachment creates a tool for uploading media to a GitHub repository.
func UploadAttachment(t translations.TranslationHelperFunc) inventory.ServerTool {
	return NewTool[UploadAttachmentInput, *UploadAttachmentOutput](ToolsetMetadataIssues, mcp.Tool{
		Name:         "upload_attachment",
		Description:  t("TOOL_UPLOAD_ATTACHMENT_DESCRIPTION", "Upload a PNG, JPEG, GIF or MP4 to a GitHub.com repository and return its native attachment URL for use in an issue, pull request or comment. Requires repository write access and a credential supported by GitHub's attachment endpoint."),
		InputSchema:  issueDTOschema[UploadAttachmentInput](),
		OutputSchema: issueDTOschema[UploadAttachmentOutput](),
		Annotations: &mcp.ToolAnnotations{
			Title:        t("TOOL_UPLOAD_ATTACHMENT_USER_TITLE", "Upload a media attachment"),
			ReadOnlyHint: false,
		},
	}, publicRepositoryWriteScopeAccess(), uploadAttachment)
}

func uploadAttachment(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, input UploadAttachmentInput) (*mcp.CallToolResult, *UploadAttachmentOutput, error) {
	if strings.TrimSpace(input.Owner) == "" || strings.TrimSpace(input.Repo) == "" {
		return utils.NewToolResultError("owner and repo are required"), nil, nil
	}
	content, mediaType, err := decodeAttachment(input.Filename, input.ContentBase64)
	if err != nil {
		return utils.NewToolResultError(err.Error()), nil, nil
	}
	client, err := deps.GetClient(ctx)
	if err != nil {
		return utils.NewToolResultErrorFromErr("failed to get GitHub client", err), nil, nil
	}
	if client.UploadURL() != "https://uploads.github.com/" {
		return utils.NewToolResultError("native attachment uploads require GitHub.com"), nil, nil
	}
	target, resp, err := client.Repositories.Get(ctx, input.Owner, input.Repo)
	if err != nil {
		return ghErrors.NewGitHubAPIErrorResponse(ctx, "failed to resolve the attachment repository", resp, err), nil, nil
	}
	if target.GetID() <= 0 {
		return utils.NewToolResultError("GitHub returned no repository ID for the attachment"), nil, nil
	}
	if permissions := target.GetPermissions(); permissions != nil && permissions.Push != nil && !*permissions.Push {
		return utils.NewToolResultError("attaching files requires repository write access"), nil, nil
	}
	asset, err := postAttachment(ctx, client, target.GetID(), input.Filename, mediaType, content)
	if err != nil {
		return utils.NewToolResultErrorFromErr("failed to upload attachment", err), nil, nil
	}
	result := attachStaticIFCLabel(ctx, deps, MarshalledTextResult(asset), ifc.LabelRepoUserContent(target.GetPrivate() || target.GetVisibility() == "internal"))
	return result, asset, nil
}

func decodeAttachment(filename, encoded string) ([]byte, string, error) {
	if filename != strings.TrimSpace(filename) || strings.ContainsAny(filename, `/\`) || strings.IndexFunc(filename, unicode.IsControl) >= 0 {
		return nil, "", errors.New("filename must be a single file name")
	}
	mediaType, supported := attachmentMediaTypes[strings.ToLower(path.Ext(filename))]
	if !supported {
		return nil, "", errors.New("filename must have a PNG, JPEG, GIF, or MP4 extension")
	}
	if len(encoded) > base64.StdEncoding.EncodedLen(maxAttachmentBytes) {
		return nil, "", errors.New("attachments are limited to 3.75 MB")
	}
	content, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil, "", errors.New("content_base64 must contain valid standard base64")
	}
	if len(content) > maxAttachmentBytes {
		return nil, "", errors.New("attachments are limited to 3.75 MB")
	}
	detected := http.DetectContentType(content)
	if mediaType == "video/mp4" && len(content) >= 12 && string(content[4:8]) == "ftyp" {
		detected = "video/mp4"
	}
	if detected != mediaType {
		return nil, "", errors.New("attachment bytes do not match the file extension")
	}
	return content, mediaType, nil
}

func postAttachment(ctx context.Context, client *gogithub.Client, repositoryID int64, filename, mediaType string, content []byte) (*UploadAttachmentOutput, error) {
	params := url.Values{"name": {filename}, "content_type": {mediaType}, "repository_id": {strconv.FormatInt(repositoryID, 10)}}
	req, err := client.NewUploadRequest(ctx, "user-attachments/assets?"+params.Encode(), bytes.NewReader(content), int64(len(content)), "application/octet-stream")
	if err != nil {
		return nil, errors.New("could not prepare the GitHub upload")
	}
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	uploadClient := client.Client()
	uploadClient.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := uploadClient.Do(req)
	if err != nil {
		return nil, errors.New("could not send the file to GitHub")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errors.New("GitHub refused the attachment (HTTP 404). Verify repository write access and credential support")
	}
	if resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("GitHub returned HTTP %d for the attachment upload", resp.StatusCode)
	}
	var asset UploadAttachmentOutput
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&asset); err != nil || !attachmentURLPattern.MatchString(asset.URL) {
		return nil, errors.New("GitHub did not return a native attachment URL")
	}
	return &asset, nil
}
