package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	ghErrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/ifc"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/sanitize"
	"github.com/github/github-mcp-server/v2/pkg/scopes"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	deletePullRequestArtifactConfirmationID    = "delete_pull_request_artifact_confirmation"
	deletePullRequestArtifactConfirmationField = "artifact_target"
	deletePullRequestArtifactConfirmationTTL   = 10 * time.Minute
	pullRequestArtifactNameMaxLength           = 231
	pullRequestArtifactNamePattern             = `^[\p{L}\p{N}]\p{M}*([ ._-]*[\p{L}\p{N}]\p{M}*)*$`
)

var pullRequestArtifactNameRegexp = regexp.MustCompile(pullRequestArtifactNamePattern)

type deletePullRequestArtifactState struct {
	PullRequestArtifactCoordinates
	Operation      string `json:"operation"`
	ArtifactNumber int    `json:"artifact_number"`
	RepositoryID   int64  `json:"repository_id"`
	ExpiresAt      int64  `json:"expires_at"`
}

func newPullRequestArtifactTool[In, Out any](t translations.TranslationHelperFunc, name, title, description string, readOnly bool, methods []string,
	handler func(context.Context, ToolDependencies, *mcp.CallToolRequest, In) (*mcp.CallToolResult, Out, error),
) inventory.ServerTool {
	key := "TOOL_" + strings.ToUpper(name)
	schema := issueDTOschema[In]()
	schema.Properties["method"] = inventory.EnumSchema(methods...)
	for _, field := range []string{"pull_number", "artifact_number", "page", "perPage"} {
		if property := schema.Properties[field]; property != nil {
			property.Minimum = new(1.0)
		}
	}
	for _, field := range []string{"owner", "repo", "name", "name_key"} {
		if property := schema.Properties[field]; property != nil {
			property.MinLength = new(1)
		}
	}
	if property := schema.Properties["name"]; property != nil {
		property.MaxLength = new(pullRequestArtifactNameMaxLength)
		property.Pattern = pullRequestArtifactNamePattern
		property.Not = &jsonschema.Schema{Pattern: `^[0-9]+$`}
	}
	for _, field := range []string{"body", "commit_oid"} {
		if property := schema.Properties[field]; property != nil {
			property.Type, property.Types = "string", nil
		}
	}
	if property := schema.Properties["perPage"]; property != nil {
		property.Maximum = new(100.0)
	}
	if property := schema.Properties["type"]; property != nil {
		property.Enum = []any{"generic", "embedded_html"}
	}
	st := NewToolWithSchemaOptions(ToolsetMetadataPullRequests, mcp.Tool{
		Name: name, Description: t(key+"_DESCRIPTION", description),
		InputSchema: schema,
		Annotations: &mcp.ToolAnnotations{
			Title: t(key+"_USER_TITLE", title), ReadOnlyHint: readOnly,
			DestructiveHint: new(!readOnly),
		},
	}, scopes.RequireAll(scopes.Repo), inventory.TypedSchemaOptions{PreserveHandlerContent: true}, handler)
	st.FeatureRule = featureEnabledRule(FeatureFlagPullRequestArtifacts)
	return st
}

// PullRequestArtifactRead lists artifacts or gets one artifact with its retained versions, including bodies.
func PullRequestArtifactRead(t translations.TranslationHelperFunc) inventory.ServerTool {
	return newPullRequestArtifactTool(t, "pull_request_artifact_read", "Read pull request artifacts",
		"List GitHub pull request artifacts or get one by PR-scoped artifact_number with a page of its retained versions, newest first, including bodies. Names are sanitized for display; use number for get, update, and delete, or name_key for publish. List commit_oid defaults to the current PR head; use all or an explicit commit OID to change the selection. Each call returns one page of artifacts (list) or versions (get); request next_page when present. Repository access and the repository's pull_request_artifacts_api rollout are enforced by GitHub. Unavailable in lockdown mode.",
		true, []string{"list", "get"},
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, input PullRequestArtifactReadInput) (*mcp.CallToolResult, *PullRequestArtifactReadOutput, error) {
			if input.Method != "list" && input.Method != "get" {
				return utils.NewToolResultError("method must be list or get"), nil, nil
			}
			if input.Page < 0 || input.PerPage < 0 || input.PerPage > 100 {
				return utils.NewToolResultError("page must be positive and perPage must be between 1 and 100"), nil, nil
			}
			if input.Page == 0 {
				input.Page = 1
			}
			if input.PerPage == 0 {
				input.PerPage = 30
			}
			query := url.Values{"page": {strconv.Itoa(input.Page)}, "per_page": {strconv.Itoa(input.PerPage)}}
			if input.Method == "get" {
				if input.ArtifactNumber <= 0 || input.CommitOID != "" {
					return utils.NewToolResultError("get requires a positive artifact_number and does not support commit_oid"), nil, nil
				}
				var response struct {
					Artifact    *PullRequestArtifact         `json:"artifact"`
					Versions    []PullRequestArtifactVersion `json:"versions"`
					HasNextPage bool                         `json:"has_next_page"`
				}
				_, repository, failure := pullRequestArtifactRequest(ctx, deps, input.PullRequestArtifactCoordinates, strconv.Itoa(input.ArtifactNumber), http.MethodGet, query, nil, &response, 0, http.StatusOK)
				if failure != nil {
					return failure, nil, nil
				}
				if response.Artifact == nil {
					return utils.NewToolResultError("invalid pull request artifact response: response omitted the artifact"), nil, nil
				}
				if err := validatePullRequestArtifact(response.Artifact); err != nil {
					return utils.NewToolResultErrorFromErr("invalid pull request artifact response", err), nil, nil
				}
				if response.Artifact.Number != input.ArtifactNumber {
					return utils.NewToolResultError("response artifact number does not match requested number"), nil, nil
				}
				if response.Versions == nil || len(response.Versions) > input.PerPage {
					return utils.NewToolResultError("invalid pull request artifact versions response"), nil, nil
				}
				sanitizePullRequestArtifact(response.Artifact)
				for i := range response.Versions {
					if response.Versions[i].Version <= 0 {
						return utils.NewToolResultError("invalid pull request artifact versions response: response omitted a version number"), nil, nil
					}
					sanitizePullRequestArtifactVersion(&response.Versions[i])
				}
				get := &GetPullRequestArtifactOutput{
					Artifact: *response.Artifact, Versions: response.Versions, Page: input.Page, PerPage: input.PerPage,
				}
				if response.HasNextPage {
					get.NextPage = input.Page + 1
				}
				output := &PullRequestArtifactReadOutput{Get: get}
				return pullRequestArtifactResult(ctx, deps, repository, output), output, nil
			}
			if input.ArtifactNumber != 0 {
				return utils.NewToolResultError("artifact_number is not supported for list"), nil, nil
			}
			if input.CommitOID != "" {
				query.Set("commit_oid", input.CommitOID)
			}
			var artifacts []PullRequestArtifact
			response, repository, failure := pullRequestArtifactRequest(ctx, deps, input.PullRequestArtifactCoordinates, "", http.MethodGet, query, nil, &artifacts, 0, http.StatusOK)
			if failure != nil {
				return failure, nil, nil
			}
			if artifacts == nil || len(artifacts) > input.PerPage {
				return utils.NewToolResultError("invalid pull request artifact list response"), nil, nil
			}
			for i := range artifacts {
				if err := validatePullRequestArtifact(&artifacts[i]); err != nil {
					return utils.NewToolResultErrorFromErr("invalid pull request artifact list response", err), nil, nil
				}
				sanitizePullRequestArtifact(&artifacts[i])
			}
			output := &PullRequestArtifactReadOutput{List: &ListPullRequestArtifactsOutput{
				Artifacts: artifacts, Page: input.Page, PerPage: input.PerPage, NextPage: response.NextPage,
			}}
			return pullRequestArtifactResult(ctx, deps, repository, output), output, nil
		})
}

// PullRequestArtifactWrite publishes by name or updates or deletes by number.
func PullRequestArtifactWrite(t translations.TranslationHelperFunc) inventory.ServerTool {
	return newPullRequestArtifactTool(t, "pull_request_artifact_write", "Write pull request artifacts",
		"Publish (create or replace) a GitHub pull request artifact by exact name or lossless name_key, or update or delete it by PR-scoped artifact_number. Publish requires a nonempty body and optionally accepts type and a full commit_oid; omitted type defaults to generic, so specify embedded_html when publishing HTML artifacts. Update requires a nonempty body, a full commit_oid, or both, and keeps the previous commit association when commit_oid is omitted. Delete requires explicit user confirmation through form elicitation with MCP protocol 2026-07-28 or later. Writes are not automatically retried. Repository access and the repository's pull_request_artifacts_api rollout are enforced by GitHub. Unavailable in lockdown mode.",
		false, []string{"publish", "update", "delete"},
		func(ctx context.Context, deps ToolDependencies, req *mcp.CallToolRequest, input PullRequestArtifactWriteInput) (*mcp.CallToolResult, *PullRequestArtifactWriteOutput, error) {
			switch input.Method {
			case "publish":
				if input.ArtifactNumber != 0 {
					return utils.NewToolResultError("artifact_number is not supported for publish"), nil, nil
				}
				if input.Type != "" && input.Type != "generic" && input.Type != "embedded_html" {
					return utils.NewToolResultError("type must be generic or embedded_html"), nil, nil
				}
				if input.NameKey != "" {
					if input.Name != "" {
						return utils.NewToolResultError("provide exactly one of name or name_key"), nil, nil
					}
					name, err := base64.RawURLEncoding.DecodeString(input.NameKey)
					if err != nil || !utf8.Valid(name) || base64.RawURLEncoding.EncodeToString(name) != input.NameKey {
						return utils.NewToolResultError("name_key must be a valid lossless key returned by artifact reads or writes"), nil, nil
					}
					input.Name = string(name)
				}
				if utf8.RuneCountInString(input.Name) > pullRequestArtifactNameMaxLength ||
					!pullRequestArtifactNameRegexp.MatchString(input.Name) || strings.Trim(input.Name, "0123456789") == "" {
					return utils.NewToolResultError("name must be at most 231 characters, start with a Unicode letter or number, and contain only Unicode letters and numbers with optional combining marks separated by spaces, periods, hyphens, or underscores; it must not end with a separator or consist only of ASCII digits"), nil, nil
				}
				if input.Body == nil || *input.Body == "" {
					return utils.NewToolResultError("a nonempty body is required for publish"), nil, nil
				}
				body := struct {
					Type      string  `json:"type,omitempty"`
					Body      string  `json:"body"`
					CommitOID *string `json:"commit_oid,omitempty"`
				}{input.Type, *input.Body, input.CommitOID}
				var artifact PullRequestArtifact
				_, repository, failure := pullRequestArtifactRequest(ctx, deps, input.PullRequestArtifactCoordinates, input.Name, http.MethodPut, nil, body, &artifact, 0, http.StatusOK, http.StatusCreated)
				if failure != nil {
					return failure, nil, nil
				}
				if err := validatePullRequestArtifact(&artifact); err != nil {
					return utils.NewToolResultErrorFromErr("invalid pull request artifact response", err), nil, nil
				}
				if artifact.Name != input.Name {
					return utils.NewToolResultError("response artifact name does not match requested name"), nil, nil
				}
				sanitizePullRequestArtifact(&artifact)
				output := &PullRequestArtifactWriteOutput{Artifact: &artifact}
				return pullRequestArtifactResult(ctx, deps, repository, output), output, nil
			case "update":
				if input.ArtifactNumber <= 0 || input.Name != "" || input.NameKey != "" || input.Type != "" || (input.Body == nil && input.CommitOID == nil) || (input.Body != nil && *input.Body == "") {
					return utils.NewToolResultError("update requires a positive artifact_number and a nonempty body, a commit_oid, or both; name, name_key, and type are not supported"), nil, nil
				}
				body := struct {
					Body      *string `json:"body,omitempty"`
					CommitOID *string `json:"commit_oid,omitempty"`
				}{input.Body, input.CommitOID}
				var artifact PullRequestArtifact
				_, repository, failure := pullRequestArtifactRequest(ctx, deps, input.PullRequestArtifactCoordinates, strconv.Itoa(input.ArtifactNumber), http.MethodPatch, nil, body, &artifact, 0, http.StatusOK)
				if failure != nil {
					return failure, nil, nil
				}
				if err := validatePullRequestArtifact(&artifact); err != nil {
					return utils.NewToolResultErrorFromErr("invalid pull request artifact response", err), nil, nil
				}
				if artifact.Number != input.ArtifactNumber {
					return utils.NewToolResultError("response artifact number does not match requested number"), nil, nil
				}
				sanitizePullRequestArtifact(&artifact)
				output := &PullRequestArtifactWriteOutput{Artifact: &artifact}
				return pullRequestArtifactResult(ctx, deps, repository, output), output, nil
			case "delete":
				if input.ArtifactNumber <= 0 || input.Name != "" || input.NameKey != "" || input.Type != "" || input.Body != nil || input.CommitOID != nil {
					return utils.NewToolResultError("delete requires a positive artifact_number and does not support name, name_key, type, body, or commit_oid"), nil, nil
				}
				repositoryID, confirmation := confirmPullRequestArtifactDeletion(ctx, deps, req, input)
				if confirmation != nil {
					return confirmation, nil, nil
				}
				if _, _, failure := pullRequestArtifactRequest(ctx, deps, input.PullRequestArtifactCoordinates, strconv.Itoa(input.ArtifactNumber), http.MethodDelete, nil, nil, nil, repositoryID, http.StatusNoContent); failure != nil {
					return failure, nil, nil
				}
				output := &PullRequestArtifactWriteOutput{Deleted: &DeletePullRequestArtifactOutput{
					PullNumber: input.PullNumber, ArtifactNumber: input.ArtifactNumber, Message: "artifact deleted",
				}}
				return MarshalledTextResult(output), output, nil
			default:
				return utils.NewToolResultError("method must be publish, update, or delete"), nil, nil
			}
		})
}

func confirmPullRequestArtifactDeletion(ctx context.Context, deps ToolDependencies, req *mcp.CallToolRequest, input PullRequestArtifactWriteInput) (int64, *mcp.CallToolResult) {
	if failure := validatePullRequestArtifactCoordinates(ctx, deps, input.PullRequestArtifactCoordinates); failure != nil {
		return 0, failure
	}
	if req == nil || req.Params == nil || req.ProtocolVersion() < inventory.ProtocolVersionMultiRoundTrip {
		return 0, utils.NewToolResultError("Artifact deletion requires MCP protocol version 2026-07-28 or later and form elicitation.")
	}
	capabilities := req.ClientCapabilities()
	if capabilities == nil || capabilities.Elicitation == nil || (capabilities.Elicitation.Form == nil && capabilities.Elicitation.URL != nil) {
		return 0, utils.NewToolResultError("Artifact deletion requires client support for form elicitation.")
	}
	sealer := requestStateSealerFromDeps(deps)
	if sealer == nil {
		return 0, utils.NewToolResultError("Artifact deletion is unavailable because request-state protection is not configured.")
	}
	target := fmt.Sprintf("%s/%s#%d artifact #%d", input.Owner, input.Repo, input.PullNumber, input.ArtifactNumber)
	response, ok := req.Params.InputResponses[deletePullRequestArtifactConfirmationID]
	if !ok {
		_, repository, failure := resolvePullRequestArtifactRepository(ctx, deps, input.PullRequestArtifactCoordinates)
		if failure != nil {
			return 0, failure
		}
		state, err := json.Marshal(deletePullRequestArtifactState{
			PullRequestArtifactCoordinates: input.PullRequestArtifactCoordinates,
			Operation:                      "pull_request_artifact_write:delete",
			ArtifactNumber:                 input.ArtifactNumber, RepositoryID: repository.GetID(),
			ExpiresAt: time.Now().Add(deletePullRequestArtifactConfirmationTTL).Unix(),
		})
		if err != nil {
			return 0, utils.NewToolResultErrorFromErr("failed to marshal artifact deletion state", err)
		}
		requestState, err := sealer.Seal(ctx, state)
		if err != nil {
			return 0, utils.NewToolResultErrorFromErr("failed to seal artifact deletion state", err)
		}
		return 0, &mcp.CallToolResult{
			InputRequests: mcp.InputRequestMap{
				deletePullRequestArtifactConfirmationID: &mcp.ElicitParams{
					Mode:    "form",
					Message: fmt.Sprintf("Type %q to confirm deletion of this pull request artifact.", target),
					RequestedSchema: &jsonschema.Schema{
						Type: "object",
						Properties: map[string]*jsonschema.Schema{
							deletePullRequestArtifactConfirmationField: {
								Type: "string", Title: "Artifact target",
								Description: fmt.Sprintf("Enter %s exactly to confirm deletion", target),
							},
						},
						Required: []string{deletePullRequestArtifactConfirmationField},
					},
				},
			},
			RequestState: requestState,
		}
	}
	stateJSON, err := sealer.Open(req.Params.RequestState)
	if err != nil {
		return 0, utils.NewToolResultError("Artifact deletion confirmation state was missing or invalid. The artifact was not deleted.")
	}
	var state deletePullRequestArtifactState
	if err := json.Unmarshal(stateJSON, &state); err != nil {
		return 0, utils.NewToolResultError("Artifact deletion confirmation state was invalid. The artifact was not deleted.")
	}
	if state.Operation != "pull_request_artifact_write:delete" || state.PullRequestArtifactCoordinates != input.PullRequestArtifactCoordinates || state.ArtifactNumber != input.ArtifactNumber || state.RepositoryID <= 0 {
		return 0, utils.NewToolResultError("Artifact deletion target changed or confirmation state was invalid. The artifact was not deleted.")
	}
	if state.ExpiresAt <= time.Now().Unix() {
		return 0, utils.NewToolResultError("Artifact deletion confirmation expired. The artifact was not deleted.")
	}
	confirmation, ok := response.(*mcp.ElicitResult)
	if !ok || confirmation == nil || confirmation.Action != "accept" {
		return 0, utils.NewToolResultError("Artifact deletion was not confirmed. The artifact was not deleted.")
	}
	if confirmedTarget, ok := confirmation.Content[deletePullRequestArtifactConfirmationField].(string); !ok || confirmedTarget != target {
		return 0, utils.NewToolResultError("Artifact target confirmation did not match. The artifact was not deleted.")
	}
	return state.RepositoryID, nil
}

func validatePullRequestArtifactCoordinates(ctx context.Context, deps ToolDependencies, coordinates PullRequestArtifactCoordinates) *mcp.CallToolResult {
	for _, segment := range []string{coordinates.Owner, coordinates.Repo} {
		if strings.TrimSpace(segment) == "" || segment == "." || segment == ".." || strings.ContainsAny(segment, "/\\") {
			return utils.NewToolResultError("owner and repo must be nonempty repository path segments")
		}
	}
	if coordinates.PullNumber <= 0 {
		return utils.NewToolResultError("pull_number must be positive")
	}
	if deps.GetFlags(ctx).LockdownMode {
		return utils.NewToolResultError("pull request artifacts are unavailable in lockdown mode")
	}
	return nil
}

func resolvePullRequestArtifactRepository(ctx context.Context, deps ToolDependencies, coordinates PullRequestArtifactCoordinates) (*gogithub.Client, *gogithub.Repository, *mcp.CallToolResult) {
	if failure := validatePullRequestArtifactCoordinates(ctx, deps, coordinates); failure != nil {
		return nil, nil, failure
	}
	client, err := deps.GetClient(ctx)
	if err != nil {
		return nil, nil, utils.NewToolResultErrorFromErr("failed to get GitHub client", err)
	}
	repository, repoResponse, err := client.Repositories.Get(ctx, url.PathEscape(coordinates.Owner), url.PathEscape(coordinates.Repo))
	if repoResponse != nil {
		defer func() { _ = repoResponse.Body.Close() }()
	}
	if err != nil {
		return nil, nil, ghErrors.NewGitHubAPIErrorResponse(ctx, "failed to resolve pull request artifact repository", repoResponse, err)
	}
	if repository == nil || repository.GetID() <= 0 {
		return nil, nil, utils.NewToolResultError("repository response omitted a positive repository ID")
	}
	return client, repository, nil
}

func pullRequestArtifactRequest(ctx context.Context, deps ToolDependencies, coordinates PullRequestArtifactCoordinates, identifier, method string, query url.Values, body, output any, expectedRepositoryID int64, statuses ...int) (*gogithub.Response, *gogithub.Repository, *mcp.CallToolResult) {
	client, repository, failure := resolvePullRequestArtifactRepository(ctx, deps, coordinates)
	if failure != nil {
		return nil, nil, failure
	}
	if expectedRepositoryID != 0 && repository.GetID() != expectedRepositoryID {
		return nil, nil, utils.NewToolResultError("Repository identity changed after artifact deletion confirmation was requested. The artifact was not deleted.")
	}
	path := fmt.Sprintf("repositories/%d/pulls/%d/artifacts", repository.GetID(), coordinates.PullNumber)
	if identifier != "" {
		path += "/" + url.PathEscape(identifier)
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	request, err := client.NewRequest(ctx, method, path, body)
	if err != nil {
		return nil, nil, utils.NewToolResultErrorFromErr("failed to create pull request artifact request", err)
	}
	response, err := client.Do(request, output)
	if response != nil {
		defer func() { _ = response.Body.Close() }()
	}
	if err != nil {
		message := "failed to " + strings.ToLower(method) + " pull request artifact"
		if response != nil && response.StatusCode == http.StatusTooManyRequests {
			if seconds, parseErr := strconv.Atoi(response.Header.Get("Retry-After")); parseErr == nil && seconds > 0 {
				message += fmt.Sprintf("; Retry after %d seconds", seconds)
			}
		}
		return nil, nil, ghErrors.NewGitHubAPIErrorResponse(ctx, message, response, err)
	}
	if !slices.Contains(statuses, response.StatusCode) {
		return nil, nil, ghErrors.NewGitHubAPIStatusErrorResponse(ctx, "unexpected pull request artifact response", response, nil)
	}
	return response, repository, nil
}

func validatePullRequestArtifact(artifact *PullRequestArtifact) error {
	if artifact.ID <= 0 || artifact.Number <= 0 || strings.TrimSpace(artifact.Name) == "" {
		return fmt.Errorf("response omitted required artifact metadata")
	}
	return nil
}

func sanitizePullRequestArtifact(artifact *PullRequestArtifact) {
	artifact.NameKey = base64.RawURLEncoding.EncodeToString([]byte(artifact.Name))
	artifact.Name = sanitize.PlainText(artifact.Name)
	artifact.Type = sanitize.PlainText(artifact.Type)
	artifact.Body = sanitize.Content(artifact.Body)
	sanitizePullRequestArtifactActor(artifact.Creator)
	sanitizePullRequestArtifactActor(artifact.UpdatedByActor)
}

func sanitizePullRequestArtifactVersion(version *PullRequestArtifactVersion) {
	version.Name = sanitize.PlainText(version.Name)
	version.Body = sanitize.Content(version.Body)
	sanitizePullRequestArtifactActor(version.Actor)
}

func sanitizePullRequestArtifactActor(actor *PullRequestArtifactCreator) {
	if actor != nil {
		actor.Login = sanitize.PlainText(actor.Login)
	}
}

func pullRequestArtifactResult(ctx context.Context, deps ToolDependencies, repository *gogithub.Repository, output any) *mcp.CallToolResult {
	label := ifc.PrivateUntrusted()
	if repository.Private != nil && !*repository.Private {
		label = ifc.PublicUntrusted()
	}
	return attachStaticIFCLabel(ctx, deps, MarshalledTextResult(output), label)
}
