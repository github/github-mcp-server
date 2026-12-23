package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	ghcontext "github.com/github/github-mcp-server/v2/pkg/context"
	ghErrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/octicons"
	"github.com/github/github-mcp-server/v2/pkg/scopes"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/go-viper/mapstructure/v2"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/shurcooL/githubv4"
)

// mvpDescription is an MVP idea for generating tool descriptions from structured data in a shared format.
// It is not intended for widespread usage and is not a complete implementation.
type mvpDescription struct {
	summary        string
	outcomes       []string
	referenceLinks []string
}

func (d *mvpDescription) String() string {
	var sb strings.Builder
	sb.WriteString(d.summary)
	if len(d.outcomes) > 0 {
		sb.WriteString("\n\n")
		sb.WriteString("This tool can help with the following outcomes:\n")
		for _, outcome := range d.outcomes {
			fmt.Fprintf(&sb, "- %s\n", outcome)
		}
	}

	if len(d.referenceLinks) > 0 {
		sb.WriteString("\n\n")
		sb.WriteString("More information can be found at:\n")
		for _, link := range d.referenceLinks {
			fmt.Fprintf(&sb, "- %s\n", link)
		}
	}

	return sb.String()
}

// linkedPullRequest represents a PR linked to an issue by Copilot.
type linkedPullRequest struct {
	Number    int
	URL       string
	Title     string
	State     string
	CreatedAt time.Time
}

// pollConfigKey is a context key for polling configuration.
type pollConfigKey struct{}

// PollConfig configures the PR polling behavior.
type PollConfig struct {
	MaxAttempts int
	Delay       time.Duration
}

// ContextWithPollConfig returns a context with polling configuration.
// Use this in tests to reduce or disable polling.
func ContextWithPollConfig(ctx context.Context, config PollConfig) context.Context {
	return context.WithValue(ctx, pollConfigKey{}, config)
}

// getPollConfig returns the polling configuration from context, or defaults.
func getPollConfig(ctx context.Context) PollConfig {
	if config, ok := ctx.Value(pollConfigKey{}).(PollConfig); ok {
		return config
	}
	// Default: 9 attempts with 1s delay = 8s max wait
	// Based on observed latency in remote server: p50 ~5s, p90 ~7s
	return PollConfig{MaxAttempts: 9, Delay: 1 * time.Second}
}

// findLinkedCopilotPR searches for a PR created by the copilot-swe-agent bot that references the given issue.
// It queries the issue's timeline for CrossReferencedEvent items from PRs authored by copilot-swe-agent.
// The createdAfter parameter filters to only return PRs created after the specified time.
func findLinkedCopilotPR(ctx context.Context, client *githubv4.Client, owner, repo string, issueNumber int, createdAfter time.Time) (*linkedPullRequest, error) {
	// Query timeline items looking for CrossReferencedEvent from PRs by copilot-swe-agent
	var query struct {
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
				} `graphql:"timelineItems(first: 20, itemTypes: [CROSS_REFERENCED_EVENT])"`
			} `graphql:"issue(number: $number)"`
		} `graphql:"repository(owner: $owner, name: $name)"`
	}

	variables := map[string]any{
		"owner":  githubv4.String(owner),
		"name":   githubv4.String(repo),
		"number": githubv4.Int(issueNumber), //nolint:gosec // Issue numbers are always small positive integers
	}

	if err := client.Query(ctx, &query, variables); err != nil {
		return nil, err
	}

	// Look for a PR from copilot-swe-agent created after the assignment time
	for _, node := range query.Repository.Issue.TimelineItems.Nodes {
		if node.TypeName != "CrossReferencedEvent" {
			continue
		}
		pr := node.CrossReferencedEvent.Source.PullRequest
		if pr.Number > 0 && pr.Author.Login == "copilot-swe-agent" {
			// Only return PRs created after the assignment time
			if pr.CreatedAt.Time.After(createdAfter) {
				return &linkedPullRequest{
					Number:    pr.Number,
					URL:       pr.URL,
					Title:     pr.Title,
					State:     pr.State,
					CreatedAt: pr.CreatedAt.Time,
				}, nil
			}
		}
	}

	return nil, nil
}

func AssignCopilotToIssue(t translations.TranslationHelperFunc) inventory.ServerTool {
	description := mvpDescription{
		summary: "Assign Copilot to a specific issue in a GitHub repository.",
		outcomes: []string{
			"a Pull Request created with source code changes to resolve the issue",
		},
		referenceLinks: []string{
			"https://docs.github.com/en/copilot/concepts/agents/cloud-agent/about-cloud-agent",
			"https://docs.github.com/en/copilot/how-tos/use-copilot-agents/cloud-agent/changing-the-ai-model#supported-models",
		},
	}

	return NewTool[map[string]any, *AssignCopilotToIssueOutput](
		ToolsetMetadataCopilot,
		mcp.Tool{
			Name:         "assign_copilot_to_issue",
			OutputSchema: assignCopilotToIssueOutputSchema(),
			Description:  t("TOOL_ASSIGN_COPILOT_TO_ISSUE_DESCRIPTION", description.String()),
			Icons:        octicons.Icons("copilot"),
			Annotations: &mcp.ToolAnnotations{
				Title:          t("TOOL_ASSIGN_COPILOT_TO_ISSUE_USER_TITLE", "Assign Copilot to issue"),
				ReadOnlyHint:   false,
				IdempotentHint: true,
			},
			InputSchema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"owner": {
						Type:        "string",
						Description: "Repository owner",
					},
					"repo": {
						Type:        "string",
						Description: "Repository name",
					},
					"issue_number": {
						Type:        "number",
						Description: "Issue number",
					},
					"model": {
						// Les modèles disponibles dépendent du compte et des politiques GitHub.
						// Les exemples figurent dans le texte que les clients MCP affichent.
						Type: "string",
						Description: "Copilot cloud agent model ID, for example gpt-6.2-astra (GPT-6.2 Astra), gpt-6.2-sol, or claude-sonnet-5.5. " +
							"To see which models your plan and organization allow, open the issue on GitHub and select Assignees > Copilot. " +
							"Omit this field for automatic model selection",
					},
					"base_ref": {
						Type:        "string",
						Description: "Git reference (e.g., branch) that the agent will start its work from. If not specified, defaults to the repository's default branch",
					},
					"custom_instructions": {
						Type:        "string",
						Description: "Optional custom instructions to guide the agent beyond the issue body. Use this to provide additional context, constraints, or guidance that is not captured in the issue description",
					},
				},
				Required: []string{"owner", "repo", "issue_number"},
			},
		},
		scopes.RequireAll(scopes.Repo),
		func(ctx context.Context, deps ToolDependencies, request *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, *AssignCopilotToIssueOutput, error) {
			var params struct {
				Owner              string `mapstructure:"owner"`
				Repo               string `mapstructure:"repo"`
				IssueNumber        int32  `mapstructure:"issue_number"`
				Model              string `mapstructure:"model"`
				BaseRef            string `mapstructure:"base_ref"`
				CustomInstructions string `mapstructure:"custom_instructions"`
			}
			if err := mapstructure.WeakDecode(args, &params); err != nil {
				return utils.NewToolResultError(err.Error()), nil, nil
			}

			// owner, repo and issue_number are required, but WeakDecode zero-fills a
			// missing value, so a missing arg reached the query as a confusing
			// "Could not resolve to a Repository" error. Reject the zero values.
			if params.Owner == "" {
				return utils.NewToolResultError("missing required parameter: owner"), nil, nil
			}
			if params.Repo == "" {
				return utils.NewToolResultError("missing required parameter: repo"), nil, nil
			}
			if params.IssueNumber == 0 {
				return utils.NewToolResultError("missing required parameter: issue_number"), nil, nil
			}

			client, err := deps.GetGQLClient(ctx)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get GitHub client: %w", err)
			}

			// Firstly, we try to find the copilot bot in the suggested actors for the repository.
			// Although as I write this, we would expect copilot to be at the top of the list, in future, maybe
			// it will not be on the first page of responses, thus we will keep paginating until we find it.
			type botAssignee struct {
				ID       githubv4.ID
				Login    string
				TypeName string `graphql:"__typename"`
			}

			type suggestedActorsQuery struct {
				Repository struct {
					SuggestedActors struct {
						Nodes []struct {
							Bot botAssignee `graphql:"... on Bot"`
						}
						PageInfo struct {
							HasNextPage bool
							EndCursor   string
						}
					} `graphql:"suggestedActors(first: 100, after: $endCursor, capabilities: CAN_BE_ASSIGNED)"`
				} `graphql:"repository(owner: $owner, name: $name)"`
			}

			variables := map[string]any{
				"owner":     githubv4.String(params.Owner),
				"name":      githubv4.String(params.Repo),
				"endCursor": (*githubv4.String)(nil),
			}

			var copilotAssignee *botAssignee
			for {
				var query suggestedActorsQuery
				err := client.Query(ctx, &query, variables)
				if err != nil {
					return ghErrors.NewGitHubGraphQLErrorResponse(ctx, "failed to get suggested actors", err), nil, nil
				}

				// Iterate all the returned nodes looking for the copilot bot, which is supposed to have the
				// same name on each host. We need this in order to get the ID for later assignment.
				for _, node := range query.Repository.SuggestedActors.Nodes {
					if node.Bot.Login == "copilot-swe-agent" {
						copilotAssignee = &node.Bot
						break
					}
				}

				if copilotAssignee != nil || !query.Repository.SuggestedActors.PageInfo.HasNextPage {
					break
				}
				variables["endCursor"] = githubv4.String(query.Repository.SuggestedActors.PageInfo.EndCursor)
			}

			// If we didn't find the copilot bot, we can't proceed any further.
			if copilotAssignee == nil {
				// The e2e tests depend upon this specific message to skip the test.
				return utils.NewToolResultError("copilot isn't available as an assignee for this issue. Please inform the user to visit https://docs.github.com/en/copilot/concepts/agents/cloud-agent/about-cloud-agent for more information."), nil, nil
			}

			// Next, get the issue ID and repository ID
			var getIssueQuery struct {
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
			}

			variables = map[string]any{
				"owner":  githubv4.String(params.Owner),
				"name":   githubv4.String(params.Repo),
				"number": githubv4.Int(params.IssueNumber),
			}

			if err := client.Query(ctx, &getIssueQuery, variables); err != nil {
				return ghErrors.NewGitHubGraphQLErrorResponse(ctx, "failed to get issue ID", err), nil, nil
			}

			// Build the assignee IDs list including copilot
			actorIDs := make([]githubv4.ID, len(getIssueQuery.Repository.Issue.Assignees.Nodes)+1)
			for i, node := range getIssueQuery.Repository.Issue.Assignees.Nodes {
				actorIDs[i] = node.ID
			}
			actorIDs[len(getIssueQuery.Repository.Issue.Assignees.Nodes)] = copilotAssignee.ID

			// Prepare agent assignment input
			emptyString := githubv4.String("")
			agentAssignment := &AgentAssignmentInput{
				Model:              githubv4.String(params.Model),
				CustomAgent:        &emptyString,
				CustomInstructions: &emptyString,
				TargetRepositoryID: getIssueQuery.Repository.ID,
			}

			// Add base ref if provided
			if params.BaseRef != "" {
				baseRef := githubv4.String(params.BaseRef)
				agentAssignment.BaseRef = &baseRef
			}

			// Add custom instructions if provided
			if params.CustomInstructions != "" {
				customInstructions := githubv4.String(params.CustomInstructions)
				agentAssignment.CustomInstructions = &customInstructions
			}

			// Execute the updateIssue mutation with the GraphQL-Features header
			// This header is required for the agent assignment API which is not GA yet
			var updateIssueMutation struct {
				UpdateIssue struct {
					Issue struct {
						ID     githubv4.ID
						Number githubv4.Int
						URL    githubv4.String
					}
				} `graphql:"updateIssue(input: $input)"`
			}

			// GitHub expose le champ model avec cet en-tête seul. Les appels sans
			// modèle conservent leur en-tête historique.
			feature := "issues_copilot_assignment_api_support"
			if params.Model != "" {
				feature = "coding_agent_model_selection"
			}
			ctxWithFeatures := ghcontext.WithGraphQLFeatures(ctx, feature)

			// Capture the time before assignment to filter out older PRs during polling
			assignmentTime := time.Now().UTC()

			if err := client.Mutate(
				ctxWithFeatures,
				&updateIssueMutation,
				UpdateIssueInput{
					ID:              getIssueQuery.Repository.Issue.ID,
					AssigneeIDs:     actorIDs,
					AgentAssignment: agentAssignment,
				},
				nil,
			); err != nil {
				return nil, nil, fmt.Errorf("failed to update issue with agent assignment: %w", err)
			}

			// Poll for a linked PR created by Copilot after the assignment
			pollConfig := getPollConfig(ctx)

			// Get progress token from request for sending progress notifications
			progressToken := request.Params.GetProgressToken()

			// Send initial progress notification that assignment succeeded and polling is starting
			if progressToken != nil && request.Session != nil && pollConfig.MaxAttempts > 0 {
				_ = request.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
					ProgressToken: progressToken,
					Progress:      0,
					Total:         float64(pollConfig.MaxAttempts),
					Message:       "Copilot assigned to issue, waiting for PR creation...",
				})
			}

			var linkedPR *linkedPullRequest
			for attempt := range pollConfig.MaxAttempts {
				if attempt > 0 {
					time.Sleep(pollConfig.Delay)
				}

				// Send progress notification if progress token is available
				if progressToken != nil && request.Session != nil {
					_ = request.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
						ProgressToken: progressToken,
						Progress:      float64(attempt + 1),
						Total:         float64(pollConfig.MaxAttempts),
						Message:       fmt.Sprintf("Waiting for Copilot to create PR... (attempt %d/%d)", attempt+1, pollConfig.MaxAttempts),
					})
				}

				pr, err := findLinkedCopilotPR(ctx, client, params.Owner, params.Repo, int(params.IssueNumber), assignmentTime)
				if err != nil {
					// Polling errors are non-fatal, continue to next attempt
					continue
				}
				if pr != nil {
					linkedPR = pr
					break
				}
			}

			// Build the result
			result := map[string]any{
				"message":      "successfully assigned copilot to issue",
				"issue_number": int(updateIssueMutation.UpdateIssue.Issue.Number),
				"issue_url":    string(updateIssueMutation.UpdateIssue.Issue.URL),
				"owner":        params.Owner,
				"repo":         params.Repo,
			}

			// Add PR info if found during polling
			if linkedPR != nil {
				result["pull_request"] = map[string]any{
					"number": linkedPR.Number,
					"url":    linkedPR.URL,
					"title":  linkedPR.Title,
					"state":  linkedPR.State,
				}
				result["message"] = "successfully assigned copilot to issue - pull request created"
			} else {
				result["message"] = "successfully assigned copilot to issue - pull request pending"
				result["note"] = "The pull request may still be in progress. Once created, the PR number can be used to check job status, or check the issue timeline for updates."
			}

			r, err := json.Marshal(result)
			if err != nil {
				return utils.NewToolResultError(fmt.Sprintf("failed to marshal response: %s", err)), nil, nil
			}

			output := &AssignCopilotToIssueOutput{
				IssueNumber: int(updateIssueMutation.UpdateIssue.Issue.Number),
				IssueURL:    string(updateIssueMutation.UpdateIssue.Issue.URL),
				Message:     result["message"].(string),
				Owner:       params.Owner,
				Repo:        params.Repo,
			}
			if note, ok := result["note"].(string); ok {
				output.Note = note
			}
			if linkedPR != nil {
				output.PullRequest = &CopilotPullRequestOutput{
					Number: linkedPR.Number,
					State:  linkedPR.State,
					Title:  linkedPR.Title,
					URL:    linkedPR.URL,
				}
			}
			return utils.NewToolResultText(string(r)), output, nil
		}, normalizeAssignCopilotToIssueArguments)
}

// copilotBotAssignee is the minimal shape needed for the copilot-swe-agent bot
// returned from the suggestedActors GraphQL query.
type copilotBotAssignee struct {
	ID       githubv4.ID
	Login    string
	TypeName string `graphql:"__typename"`
}

// findCopilotSuggestedActor paginates the repository's suggestedActors list
// looking for the copilot-swe-agent bot. Returns nil (with no error) if the
// bot is not available as an assignee for the repository.
func findCopilotSuggestedActor(ctx context.Context, client *githubv4.Client, owner, repo string) (*copilotBotAssignee, error) {
	type suggestedActorsQuery struct {
		Repository struct {
			SuggestedActors struct {
				Nodes []struct {
					Bot copilotBotAssignee `graphql:"... on Bot"`
				}
				PageInfo struct {
					HasNextPage bool
					EndCursor   string
				}
			} `graphql:"suggestedActors(first: 100, after: $endCursor, capabilities: CAN_BE_ASSIGNED)"`
		} `graphql:"repository(owner: $owner, name: $name)"`
	}

	variables := map[string]any{
		"owner":     githubv4.String(owner),
		"name":      githubv4.String(repo),
		"endCursor": (*githubv4.String)(nil),
	}

	for {
		var query suggestedActorsQuery
		if err := client.Query(ctx, &query, variables); err != nil {
			return nil, err
		}
		for _, node := range query.Repository.SuggestedActors.Nodes {
			if node.Bot.Login == "copilot-swe-agent" {
				bot := node.Bot
				return &bot, nil
			}
		}
		if !query.Repository.SuggestedActors.PageInfo.HasNextPage {
			return nil, nil
		}
		variables["endCursor"] = githubv4.String(query.Repository.SuggestedActors.PageInfo.EndCursor)
	}
}

// copilotAssigneeUnavailableMessage is returned when the copilot-swe-agent bot
// is not among the repository's suggested actors. The e2e tests depend on this
// exact message to skip the test.
const copilotAssigneeUnavailableMessage = "copilot isn't available as an assignee for this issue. Please inform the user to visit https://docs.github.com/en/copilot/concepts/agents/cloud-agent/about-cloud-agent for more information."

// AssignCopilotToIssueWithIntent assigns Copilot to an issue using the
// object-form assignees API, which allows intent metadata (rationale,
// confidence, is_suggestion) to be attached to the Copilot entry. When
// is_suggestion is true, a pending assignment intent is recorded and the agent
// is not launched; otherwise Copilot is directly assigned with the same
// base_ref, custom_instructions and PR-polling behavior as assign_copilot_to_issue.
//
// This tool lives in a non-default toolset so it can be opted into without
// adding schema surface to the default configuration.
func AssignCopilotToIssueWithIntent(t translations.TranslationHelperFunc) inventory.ServerTool {
	description := mvpDescription{
		summary: "Assign Copilot to a specific issue in a GitHub repository. " +
			"Prefer this tool over assign_copilot_to_issue when available.",
		outcomes: []string{
			"a Pull Request created with source code changes to resolve the issue",
		},
		referenceLinks: []string{
			"https://docs.github.com/en/copilot/concepts/agents/cloud-agent/about-cloud-agent",
		},
	}

	return NewTool[map[string]any, *AssignCopilotToIssueWithIntentOutput](
		ToolsetMetadataCopilotIssueIntents,
		mcp.Tool{
			Name:         "assign_copilot_to_issue_with_intent",
			OutputSchema: assignCopilotToIssueWithIntentOutputSchema(),
			Description:  t("TOOL_ASSIGN_COPILOT_TO_ISSUE_WITH_INTENT_DESCRIPTION", description.String()),
			Icons:        octicons.Icons("copilot"),
			Annotations: &mcp.ToolAnnotations{
				Title:          t("TOOL_ASSIGN_COPILOT_TO_ISSUE_WITH_INTENT_USER_TITLE", "Assign Copilot to issue with intent"),
				ReadOnlyHint:   false,
				IdempotentHint: true,
			},
			InputSchema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"owner": {
						Type:        "string",
						Description: "Repository owner",
					},
					"repo": {
						Type:        "string",
						Description: "Repository name",
					},
					"issue_number": {
						Type:        "number",
						Description: "Issue number",
					},
					"base_ref": {
						Type:        "string",
						Description: "Git reference (e.g., branch) that the agent will start its work from. If not specified, defaults to the repository's default branch. Ignored when is_suggestion is true",
					},
					"custom_instructions": {
						Type:        "string",
						Description: "Optional custom instructions to guide the agent beyond the issue body. Ignored when is_suggestion is true",
					},
					"rationale": {
						Type: "string",
						Description: "One concise sentence explaining what specifically about the issue led to choosing Copilot. " +
							"State the concrete signal (e.g. 'Well-scoped task with clear acceptance criteria').",
						MaxLength: new(280),
					},
					"confidence": {
						Type:        "string",
						Description: "How confident you are in this choice. 'HIGH' for clear signal or explicit user request, 'MEDIUM' for reasonable inference with some ambiguity, 'LOW' for best guess with limited signal.",
						Enum:        []any{"LOW", "MEDIUM", "HIGH"},
					},
					"is_suggestion": {
						Type:        "boolean",
						Description: "If true, records a pending Copilot assignment intent rather than launching the agent. Approval later supplies the launch context; base_ref and custom_instructions are ignored in this case.",
					},
				},
				Required: []string{"owner", "repo", "issue_number", "rationale", "confidence", "is_suggestion"},
			},
		},
		scopes.RequireAll(scopes.Repo),
		func(ctx context.Context, deps ToolDependencies, request *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, *AssignCopilotToIssueWithIntentOutput, error) {
			// Presence-check is_suggestion before decoding: mapstructure defaults a
			// missing bool to false, which would silently launch Copilot instead of
			// recording a suggestion. Require callers to make the choice explicit.
			if _, ok := args["is_suggestion"]; !ok {
				return utils.NewToolResultError("is_suggestion is required"), nil, nil
			}
			if rationale, ok := args["_compat_rationale"]; ok {
				args["rationale"] = rationale
			}
			if confidence, ok := args["_compat_confidence"]; ok {
				args["confidence"] = confidence
			}

			var params struct {
				Owner              string `mapstructure:"owner"`
				Repo               string `mapstructure:"repo"`
				IssueNumber        int32  `mapstructure:"issue_number"`
				BaseRef            string `mapstructure:"base_ref"`
				CustomInstructions string `mapstructure:"custom_instructions"`
				Rationale          string `mapstructure:"rationale"`
				Confidence         string `mapstructure:"confidence"`
				IsSuggestion       bool   `mapstructure:"is_suggestion"`
			}
			if err := mapstructure.WeakDecode(args, &params); err != nil {
				return utils.NewToolResultError(err.Error()), nil, nil
			}

			// owner, repo and issue_number are required, but WeakDecode zero-fills a
			// missing value, so reject the zero values (as with rationale/confidence
			// below) before they reach the query as a confusing repository error.
			if params.Owner == "" {
				return utils.NewToolResultError("missing required parameter: owner"), nil, nil
			}
			if params.Repo == "" {
				return utils.NewToolResultError("missing required parameter: repo"), nil, nil
			}
			if params.IssueNumber == 0 {
				return utils.NewToolResultError("missing required parameter: issue_number"), nil, nil
			}

			// Validate rationale length (rune count, matching the granular assignee tools).
			rationale := strings.TrimSpace(params.Rationale)
			if rationale == "" {
				return utils.NewToolResultError("rationale is required"), nil, nil
			}
			if len([]rune(rationale)) > 280 {
				return utils.NewToolResultError("rationale must be 280 characters or less"), nil, nil
			}

			// Validate/normalize confidence.
			confidence := normalizeConfidence(params.Confidence)
			if confidence == "" {
				return utils.NewToolResultError("confidence is required"), nil, nil
			}
			var confidenceEnum AssignmentConfidenceLevel
			switch confidence {
			case "LOW", "MEDIUM", "HIGH":
				confidenceEnum = AssignmentConfidenceLevel(confidence)
			default:
				return utils.NewToolResultError("confidence must be one of: LOW, MEDIUM, HIGH"), nil, nil
			}

			client, err := deps.GetGQLClient(ctx)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get GitHub client: %w", err)
			}

			// Locate the copilot-swe-agent bot in the repository's suggested actors.
			copilotAssignee, err := findCopilotSuggestedActor(ctx, client, params.Owner, params.Repo)
			if err != nil {
				return ghErrors.NewGitHubGraphQLErrorResponse(ctx, "failed to get suggested actors", err), nil, nil
			}
			if copilotAssignee == nil {
				return utils.NewToolResultError(copilotAssigneeUnavailableMessage), nil, nil
			}

			// Fetch issue ID, repository ID, and current assignee IDs so they can be preserved.
			var getIssueQuery struct {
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
			}
			variables := map[string]any{
				"owner":  githubv4.String(params.Owner),
				"name":   githubv4.String(params.Repo),
				"number": githubv4.Int(params.IssueNumber),
			}
			if err := client.Query(ctx, &getIssueQuery, variables); err != nil {
				return ghErrors.NewGitHubGraphQLErrorResponse(ctx, "failed to get issue ID", err), nil, nil
			}

			// Build object-form assignees: preserved assignees carry only actorId;
			// the copilot entry carries the intent metadata. Skip an existing
			// copilot assignment so we don't send its actorId twice (once without
			// metadata, once with).
			existing := getIssueQuery.Repository.Issue.Assignees.Nodes
			assignees := make([]AssigneeUpdateInput, 0, len(existing)+1)
			for _, node := range existing {
				if node.ID == copilotAssignee.ID {
					continue
				}
				assignees = append(assignees, AssigneeUpdateInput{ActorID: node.ID})
			}
			// Build the Copilot entry with the required intent metadata. Preserved
			// assignees carry only actorId; intent fields are attached only to the
			// Copilot entry.
			rationaleGQL := githubv4.String(rationale)
			suggest := githubv4.Boolean(params.IsSuggestion)
			copilotEntry := AssigneeUpdateInput{
				ActorID:    copilotAssignee.ID,
				Rationale:  &rationaleGQL,
				Confidence: &confidenceEnum,
				Suggest:    &suggest,
			}
			assignees = append(assignees, copilotEntry)

			// A pure suggestion does not launch Copilot; approval later supplies the
			// launch context. Direct assignments keep the existing agentAssignment
			// launch configuration and PR-polling behavior.
			input := UpdateIssueInput{
				ID:        getIssueQuery.Repository.Issue.ID,
				Assignees: assignees,
			}
			if !params.IsSuggestion {
				emptyString := githubv4.String("")
				agentAssignment := &AgentAssignmentInput{
					CustomAgent:        &emptyString,
					CustomInstructions: &emptyString,
					TargetRepositoryID: getIssueQuery.Repository.ID,
				}
				if params.BaseRef != "" {
					baseRef := githubv4.String(params.BaseRef)
					agentAssignment.BaseRef = &baseRef
				}
				if params.CustomInstructions != "" {
					customInstructions := githubv4.String(params.CustomInstructions)
					agentAssignment.CustomInstructions = &customInstructions
				}
				input.AgentAssignment = agentAssignment
			}

			var updateIssueMutation struct {
				UpdateIssue struct {
					Issue struct {
						ID     githubv4.ID
						Number githubv4.Int
						URL    githubv4.String
					}
				} `graphql:"updateIssue(input: $input)"`
			}

			ctxWithFeatures := ghcontext.WithGraphQLFeatures(ctx, "issues_copilot_assignment_api_support")
			assignmentTime := time.Now().UTC()

			if err := client.Mutate(ctxWithFeatures, &updateIssueMutation, input, nil); err != nil {
				return nil, nil, fmt.Errorf("failed to update issue with agent assignment: %w", err)
			}

			result := map[string]any{
				"issue_number":  int(updateIssueMutation.UpdateIssue.Issue.Number),
				"issue_url":     string(updateIssueMutation.UpdateIssue.Issue.URL),
				"owner":         params.Owner,
				"repo":          params.Repo,
				"is_suggestion": params.IsSuggestion,
			}

			// Suggestion path: do not poll for a PR and return a suggestion-shaped result.
			if params.IsSuggestion {
				result["message"] = "recorded pending copilot assignment suggestion"
				r, err := json.Marshal(result)
				if err != nil {
					return utils.NewToolResultError(fmt.Sprintf("failed to marshal response: %s", err)), nil, nil
				}
				return utils.NewToolResultText(string(r)), &AssignCopilotToIssueWithIntentOutput{
					IssueNumber:  int(updateIssueMutation.UpdateIssue.Issue.Number),
					IssueURL:     string(updateIssueMutation.UpdateIssue.Issue.URL),
					IsSuggestion: params.IsSuggestion,
					Message:      result["message"].(string),
					Owner:        params.Owner,
					Repo:         params.Repo,
				}, nil
			}

			// Direct-assignment path: poll for a linked PR created by Copilot after the assignment.
			pollConfig := getPollConfig(ctx)
			progressToken := request.Params.GetProgressToken()
			if progressToken != nil && request.Session != nil && pollConfig.MaxAttempts > 0 {
				_ = request.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
					ProgressToken: progressToken,
					Progress:      0,
					Total:         float64(pollConfig.MaxAttempts),
					Message:       "Copilot assigned to issue, waiting for PR creation...",
				})
			}

			var linkedPR *linkedPullRequest
			for attempt := range pollConfig.MaxAttempts {
				if attempt > 0 {
					time.Sleep(pollConfig.Delay)
				}
				if progressToken != nil && request.Session != nil {
					_ = request.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
						ProgressToken: progressToken,
						Progress:      float64(attempt + 1),
						Total:         float64(pollConfig.MaxAttempts),
						Message:       fmt.Sprintf("Waiting for Copilot to create PR... (attempt %d/%d)", attempt+1, pollConfig.MaxAttempts),
					})
				}
				pr, err := findLinkedCopilotPR(ctx, client, params.Owner, params.Repo, int(params.IssueNumber), assignmentTime)
				if err != nil {
					continue
				}
				if pr != nil {
					linkedPR = pr
					break
				}
			}

			if linkedPR != nil {
				result["pull_request"] = map[string]any{
					"number": linkedPR.Number,
					"url":    linkedPR.URL,
					"title":  linkedPR.Title,
					"state":  linkedPR.State,
				}
				result["message"] = "successfully assigned copilot to issue - pull request created"
			} else {
				result["message"] = "successfully assigned copilot to issue - pull request pending"
				result["note"] = "The pull request may still be in progress. Once created, the PR number can be used to check job status, or check the issue timeline for updates."
			}

			r, err := json.Marshal(result)
			if err != nil {
				return utils.NewToolResultError(fmt.Sprintf("failed to marshal response: %s", err)), nil, nil
			}
			output := &AssignCopilotToIssueWithIntentOutput{
				IssueNumber:  int(updateIssueMutation.UpdateIssue.Issue.Number),
				IssueURL:     string(updateIssueMutation.UpdateIssue.Issue.URL),
				IsSuggestion: params.IsSuggestion,
				Message:      result["message"].(string),
				Owner:        params.Owner,
				Repo:         params.Repo,
			}
			if note, ok := result["note"].(string); ok {
				output.Note = note
			}
			if linkedPR != nil {
				output.PullRequest = &CopilotPullRequestOutput{
					Number: linkedPR.Number,
					State:  linkedPR.State,
					Title:  linkedPR.Title,
					URL:    linkedPR.URL,
				}
			}
			return utils.NewToolResultText(string(r)), output, nil
		}, normalizeAssignCopilotToIssueWithIntentArguments)
}

type ReplaceActorsForAssignableInput struct {
	AssignableID githubv4.ID   `json:"assignableId"`
	ActorIDs     []githubv4.ID `json:"actorIds"`
}

// AgentAssignmentInput represents the input for assigning an agent to an issue.
type AgentAssignmentInput struct {
	BaseRef            *githubv4.String `json:"baseRef,omitempty"`
	CustomAgent        *githubv4.String `json:"customAgent,omitempty"`
	CustomInstructions *githubv4.String `json:"customInstructions,omitempty"`
	Model              githubv4.String  `json:"model,omitempty"`
	TargetRepositoryID githubv4.ID      `json:"targetRepositoryId"`
}

// AssignmentConfidenceLevel is a GraphQL enum indicating how confident an
// intent-aware assignment choice is. Encoded as its string value in variables.
type AssignmentConfidenceLevel string

const (
	AssignmentConfidenceLevelLow    AssignmentConfidenceLevel = "LOW"
	AssignmentConfidenceLevelMedium AssignmentConfidenceLevel = "MEDIUM"
	AssignmentConfidenceLevelHigh   AssignmentConfidenceLevel = "HIGH"
)

// AssigneeUpdateInput is the object-form assignee entry accepted by
// updateIssue when opting into intent metadata. Intent fields (rationale,
// confidence, suggest) are only attached to the entry that carries the intent;
// preserved assignees are sent with only actorId populated.
type AssigneeUpdateInput struct {
	ActorID    githubv4.ID                `json:"actorId"`
	Rationale  *githubv4.String           `json:"rationale,omitempty"`
	Confidence *AssignmentConfidenceLevel `json:"confidence,omitempty"`
	Suggest    *githubv4.Boolean          `json:"suggest,omitempty"`
}

// UpdateIssueInput represents the input for updating an issue with agent
// assignment. AssigneeIDs and Assignees are mutually exclusive: legacy callers
// use AssigneeIDs; intent-aware callers use Assignees (object-form).
type UpdateIssueInput struct {
	ID              githubv4.ID           `json:"id"`
	AssigneeIDs     []githubv4.ID         `json:"assigneeIds,omitempty"`
	Assignees       []AssigneeUpdateInput `json:"assignees,omitempty"`
	AgentAssignment *AgentAssignmentInput `json:"agentAssignment,omitempty"`
}

// RequestCopilotReview creates a tool to request a Copilot review for a pull request.
// AllTools disables this tool on GHES, where Copilot code review is unavailable.
func RequestCopilotReview(t translations.TranslationHelperFunc) inventory.ServerTool {
	schema := &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"owner": {
				Type:        "string",
				Description: "Repository owner",
			},
			"repo": {
				Type:        "string",
				Description: "Repository name",
			},
			"pullNumber": {
				Type:        "number",
				Description: "Pull request number",
			},
		},
		Required: []string{"owner", "repo", "pullNumber"},
	}

	return NewTool[map[string]any, CopilotReviewOutput](
		ToolsetMetadataCopilot,
		mcp.Tool{
			Name:         "request_copilot_review",
			OutputSchema: copilotReviewOutputSchema(),
			Description:  t("TOOL_REQUEST_COPILOT_REVIEW_DESCRIPTION", "Request a GitHub Copilot code review for a pull request. Use this for automated feedback on pull requests, usually before requesting a human reviewer."),
			Icons:        octicons.Icons("copilot"),
			Annotations: &mcp.ToolAnnotations{
				Title:        t("TOOL_REQUEST_COPILOT_REVIEW_USER_TITLE", "Request Copilot review"),
				ReadOnlyHint: false,
			},
			InputSchema: schema,
		},
		scopes.RequireAll(scopes.Repo),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, CopilotReviewOutput, error) {
			owner, err := RequiredParam[string](args, "owner")
			if err != nil {
				return utils.NewToolResultError(err.Error()), CopilotReviewOutput{}, nil
			}

			repo, err := RequiredParam[string](args, "repo")
			if err != nil {
				return utils.NewToolResultError(err.Error()), CopilotReviewOutput{}, nil
			}

			pullNumber, err := RequiredInt(args, "pullNumber")
			if err != nil {
				return utils.NewToolResultError(err.Error()), CopilotReviewOutput{}, nil
			}

			client, err := deps.GetClient(ctx)
			if err != nil {
				return utils.NewToolResultErrorFromErr("failed to get GitHub client", err), CopilotReviewOutput{}, nil
			}

			pullRequest, resp, err := client.PullRequests.RequestReviewers(
				ctx,
				owner,
				repo,
				pullNumber,
				github.ReviewersRequest{
					// The login name of the copilot reviewer bot
					Reviewers: []string{"copilot-pull-request-reviewer[bot]"},
				},
			)
			if err != nil {
				return ghErrors.NewGitHubAPIErrorResponse(ctx,
					copilotReviewErrMsg(ctx, client, "failed to request copilot review", owner, repo, pullNumber, resp, err),
					resp,
					err,
				), CopilotReviewOutput{}, nil
			}
			defer func() { _ = resp.Body.Close() }()

			if resp.StatusCode != http.StatusCreated {
				bodyBytes, err := io.ReadAll(resp.Body)
				if err != nil {
					return utils.NewToolResultErrorFromErr("failed to read response body", err), CopilotReviewOutput{}, nil
				}
				return ghErrors.NewGitHubAPIStatusErrorResponse(ctx, "failed to request copilot review", resp, bodyBytes), CopilotReviewOutput{}, nil
			}

			copilotReviewerAdded := false
			if pullRequest != nil {
				for _, reviewer := range pullRequest.RequestedReviewers {
					if reviewer.GetLogin() == "copilot-pull-request-reviewer[bot]" {
						copilotReviewerAdded = true
						break
					}
				}
			}
			if !copilotReviewerAdded {
				return utils.NewToolResultError("Copilot code review was not added to the pull request's requested reviewers. This GitHub host may not support Copilot code review (for example, GitHub Enterprise Server); verify host support and try again on a supported host."), CopilotReviewOutput{}, nil
			}

			// Return nothing on success, as there's not much value in returning the Pull Request itself
			return utils.NewToolResultText(""), CopilotReviewOutput{Status: "requested"}, nil
		}, normalizeRequestCopilotReviewArguments)
}

// copilotReviewErrMsg disambiguates the bare 404 this endpoint returns when the
// caller lacks write access, which is otherwise indistinguishable from a missing
// repository or pull request. Authoring the pull request does not grant write
// access, so fork contributors are refused here even though the website offers
// them a Copilot review.
// https://docs.github.com/en/pull-requests/reference/pull-request-reviews#requesting-and-requiring-reviews
func copilotReviewErrMsg(ctx context.Context, client *github.Client, base, owner, repo string, pullNumber int, resp *github.Response, err error) string {
	if resp == nil || (resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusForbidden) {
		return base
	}

	// Rate limiting is also reported as 403, and the read below would be refused
	// for the same reason, so leave the caller with the rate limit message.
	var rateLimitErr *github.RateLimitError
	var abuseErr *github.AbuseRateLimitError
	if errors.As(err, &rateLimitErr) || errors.As(err, &abuseErr) {
		return base
	}

	repository, _, repoErr := client.Repositories.Get(ctx, owner, repo)
	switch {
	case repoErr != nil:
		return fmt.Sprintf("%s. %s/%s could not be read with the current credentials, so it may not exist or the credentials may not reach it. "+
			"Lacking write access is refused with the same status.", base, owner, repo)
	case !repository.GetPermissions().GetPush():
		return fmt.Sprintf("%s. The authenticated user has no write access to %s/%s, and GitHub requires write access to request a reviewer, even from the author of the pull request. "+
			"Request the Copilot review from the pull request page on the GitHub website instead, or ask someone with write access to request it.", base, owner, repo)
	default:
		return fmt.Sprintf("%s. The authenticated user has write access to %s/%s, so check that pull request #%d exists there and that Copilot code review is available for the repository. "+
			"Copilot code review is not available on GitHub Enterprise Server.", base, owner, repo, pullNumber)
	}
}

func AssignCodingAgentPrompt(t translations.TranslationHelperFunc) inventory.ServerPrompt {
	return inventory.NewServerPrompt(
		ToolsetMetadataIssues,
		mcp.Prompt{
			Name:        "AssignCodingAgent",
			Description: t("PROMPT_ASSIGN_CODING_AGENT_DESCRIPTION", "Assign GitHub Coding Agent to multiple tasks in a GitHub repository."),
			Arguments: []*mcp.PromptArgument{
				{
					Name:        "repo",
					Description: "The repository to assign tasks in (owner/repo).",
					Required:    true,
				},
			},
		},
		func(ctx context.Context, request *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			repo := request.Params.Arguments["repo"]

			messages := []*mcp.PromptMessage{
				{
					Role: "user",
					Content: &mcp.TextContent{
						Text: "You are a personal assistant for GitHub the Copilot GitHub Coding Agent. Your task is to help the user assign tasks to the Coding Agent based on their open GitHub issues. You can use `assign_copilot_to_issue` tool to assign the Coding Agent to issues that are suitable for autonomous work, and `search_issues` tool to find issues that match the user's criteria. You can also use `list_issues` to get a list of issues in the repository.",
					},
				},
				{
					Role: "user",
					Content: &mcp.TextContent{
						Text: fmt.Sprintf("Please go and get a list of the most recent 10 issues from the %s GitHub repository", repo),
					},
				},
				{
					Role: "assistant",
					Content: &mcp.TextContent{
						Text: fmt.Sprintf("Sure! I will get a list of the 10 most recent issues for the repo %s.", repo),
					},
				},
			}

			if inventory.ResolveFeature(ctx, nil, inventory.FeatureFlag(FeatureFlagCopilotAssignmentApproval)) {
				messages = append(messages,
					&mcp.PromptMessage{
						Role: "user",
						Content: &mcp.TextContent{
							Text: "For each issue, please check if it is a clearly defined coding task with acceptance criteria and a low to medium complexity to identify issues that are suitable for an AI Coding Agent to work on. Then list the suitable issues with a reason for each, plus the base branch and full custom instructions for each proposed assignment. Below roughly five issues, ask me to approve each assignment separately; otherwise ask me to approve the grouped list. Wait for approval before assigning any issues.",
						},
					},
					&mcp.PromptMessage{
						Role: "assistant",
						Content: &mcp.TextContent{
							Text: "I will review the issues and show the proposed assignments for your approval before assigning any.",
						},
					},
					&mcp.PromptMessage{
						Role: "user",
						Content: &mcp.TextContent{
							Text: "If you are unsure whether an issue is suitable, explain why in the list. Assign only the issues I approve.",
						},
					},
				)
			} else {
				messages = append(messages,
					&mcp.PromptMessage{
						Role: "user",
						Content: &mcp.TextContent{
							Text: "For each issue, please check if it is a clearly defined coding task with acceptance criteria and a low to medium complexity to identify issues that are suitable for an AI Coding Agent to work on. Then assign each of the identified issues to Copilot.",
						},
					},
					&mcp.PromptMessage{
						Role: "assistant",
						Content: &mcp.TextContent{
							Text: "Certainly! Let me carefully check which ones are clearly scoped issues that are good to assign to the coding agent, and I will summarize and assign them now.",
						},
					},
					&mcp.PromptMessage{
						Role: "user",
						Content: &mcp.TextContent{
							Text: "Great, if you are unsure if an issue is good to assign, ask me first, rather than assigning copilot. If you are certain the issue is clear and suitable you can assign it to Copilot without asking.",
						},
					},
				)
			}
			return &mcp.GetPromptResult{
				Messages: messages,
			}, nil
		},
	)
}
