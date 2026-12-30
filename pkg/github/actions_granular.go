package github

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"

	ghErrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/scopes"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type RunActionsWorkflowInput struct {
	Owner      string         `json:"owner"`
	Repo       string         `json:"repo"`
	WorkflowID string         `json:"workflow_id"`
	Ref        string         `json:"ref"`
	Inputs     map[string]any `json:"inputs,omitempty"`
}

// Run details are absent when the server predates return_run_details and
// responds 204 without a body.
type RunActionsWorkflowOutput struct {
	WorkflowID    string  `json:"workflow_id"`
	Ref           string  `json:"ref"`
	WorkflowRunID *int64  `json:"workflow_run_id,omitempty"`
	RunURL        *string `json:"run_url,omitempty"`
	HTMLURL       *string `json:"html_url,omitempty"`
}

var runActionsWorkflowOutputSchema = sync.OnceValue(func() *jsonschema.Schema {
	return actionsOutputSchema[RunActionsWorkflowOutput]()
})

// GranularRunActionsWorkflow creates a tool that only dispatches a workflow,
// so callers can grant it without also granting rerun, cancel or log deletion.
func GranularRunActionsWorkflow(t translations.TranslationHelperFunc) inventory.ServerTool {
	st := NewTool(
		ToolsetMetadataActions,
		mcp.Tool{
			Name:         "run_actions_workflow",
			OutputSchema: runActionsWorkflowOutputSchema(),
			Description:  t("TOOL_RUN_ACTIONS_WORKFLOW_DESCRIPTION", "Run a GitHub Actions workflow by creating a workflow_dispatch event. The workflow must be configured with the workflow_dispatch trigger."),
			Annotations: &mcp.ToolAnnotations{
				Title:           t("TOOL_RUN_ACTIONS_WORKFLOW_USER_TITLE", "Run Actions Workflow"),
				ReadOnlyHint:    false,
				DestructiveHint: new(true),
				OpenWorldHint:   new(true),
			},
			InputSchema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"owner": {
						Type:        "string",
						Description: "Repository owner (username or organization)",
					},
					"repo": {
						Type:        "string",
						Description: "Repository name",
					},
					"workflow_id": {
						Type:        "string",
						Description: "The workflow ID (numeric) or workflow file name (e.g., main.yml, ci.yaml)",
					},
					"ref": {
						Type:        "string",
						Description: "The branch or tag name to run the workflow on",
					},
					"inputs": {
						Type:        "object",
						Description: "Inputs defined by the workflow's workflow_dispatch trigger. Omitted inputs use the workflow's defaults.",
						Properties:  map[string]*jsonschema.Schema{},
					},
				},
				Required: []string{"owner", "repo", "workflow_id", "ref"},
			},
		},
		scopes.RequireAll(scopes.Repo),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, args RunActionsWorkflowInput) (*mcp.CallToolResult, *RunActionsWorkflowOutput, error) {
			client, err := deps.GetClient(ctx)
			if err != nil {
				return utils.NewToolResultErrorFromErr("failed to get GitHub client", err), nil, nil
			}

			event := github.CreateWorkflowDispatchEventRequest{
				Ref:              args.Ref,
				Inputs:           args.Inputs,
				ReturnRunDetails: new(true),
			}

			var details *github.WorkflowDispatchRunDetails
			var resp *github.Response
			if numericID, parseErr := strconv.ParseInt(args.WorkflowID, 10, 64); parseErr == nil {
				details, resp, err = client.Actions.CreateWorkflowDispatchEventByID(ctx, args.Owner, args.Repo, numericID, event)
			} else {
				details, resp, err = client.Actions.CreateWorkflowDispatchEventByFileName(ctx, args.Owner, args.Repo, args.WorkflowID, event)
			}
			if err != nil {
				return ghErrors.NewGitHubAPIErrorResponse(ctx, "failed to run workflow", resp, err), nil, nil
			}
			defer func() { _ = resp.Body.Close() }()

			output := &RunActionsWorkflowOutput{WorkflowID: args.WorkflowID, Ref: args.Ref}
			if details != nil {
				output.WorkflowRunID = details.WorkflowRunID
				output.RunURL = details.RunURL
				output.HTMLURL = details.HTMLURL
			}

			r, err := json.Marshal(output)
			if err != nil {
				return utils.NewToolResultErrorFromErr("failed to marshal response", err), nil, nil
			}
			return utils.NewToolResultText(string(r)), output, nil
		},
		normalizeRunActionsWorkflowArguments,
	)
	st.FeatureRule = actionsGranularFeatureRule
	return st
}

// normalizeRunActionsWorkflowArguments rejects empty required strings, which
// schema validation alone accepts.
func normalizeRunActionsWorkflowArguments(raw json.RawMessage) (json.RawMessage, error) {
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, &inventory.ToolInputError{Message: "invalid arguments: " + err.Error()}
	}
	if args == nil {
		return nil, &inventory.ToolInputError{Message: "invalid arguments: arguments must be a JSON object"}
	}
	for _, field := range []string{"owner", "repo", "workflow_id", "ref"} {
		if _, err := RequiredParam[string](args, field); err != nil {
			return nil, &inventory.ToolInputError{Message: err.Error()}
		}
	}
	if _, err := OptionalParam[map[string]any](args, "inputs"); err != nil {
		return nil, &inventory.ToolInputError{Message: err.Error()}
	}
	return raw, nil
}
