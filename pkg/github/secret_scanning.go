package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"

	ghErrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/ifc"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/scopes"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func GetSecretScanningAlert(t translations.TranslationHelperFunc) inventory.ServerTool {
	return NewTool[GetSecretScanningAlertInput, *SecretScanningAlertOutput](
		ToolsetMetadataSecretProtection,
		mcp.Tool{
			Name:        "get_secret_scanning_alert",
			Description: t("TOOL_GET_SECRET_SCANNING_ALERT_DESCRIPTION", "Get details of a specific secret scanning alert in a GitHub repository."),
			Annotations: &mcp.ToolAnnotations{
				Title:        t(translations.ToolTitleKeyGetSecretScanningAlert, "Get secret scanning alert"),
				ReadOnlyHint: true,
			},
			InputSchema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"owner": {
						Type:        "string",
						Description: "The owner of the repository.",
					},
					"repo": {
						Type:        "string",
						Description: "The name of the repository.",
					},
					"alertNumber": {
						Type:        "number",
						Description: "The number of the alert.",
					},
					"hide_secret": {
						Type:        "boolean",
						Description: "Whether to exclude the secret value from the response. Defaults to false.",
					},
				},
				Required: []string{"owner", "repo", "alertNumber"},
			},
		},
		scopes.RequireAll(scopes.SecurityEvents),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, args GetSecretScanningAlertInput) (*mcp.CallToolResult, *SecretScanningAlertOutput, error) {
			if args.Owner == "" {
				return utils.NewToolResultError("missing required parameter: owner"), nil, nil
			}
			if args.Repo == "" {
				return utils.NewToolResultError("missing required parameter: repo"), nil, nil
			}
			if args.AlertNumber == 0 {
				return utils.NewToolResultError("missing required parameter: alertNumber"), nil, nil
			}

			client, err := deps.GetClient(ctx)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get GitHub client: %w", err)
			}

			apiURL := fmt.Sprintf("repos/%s/%s/secret-scanning/alerts/%d", url.PathEscape(args.Owner), url.PathEscape(args.Repo), args.AlertNumber)
			if args.HideSecret != nil {
				apiURL += "?hide_secret=" + strconv.FormatBool(*args.HideSecret)
			}
			req, err := client.NewRequest(ctx, http.MethodGet, apiURL, nil)
			if err != nil {
				return utils.NewToolResultErrorFromErr("failed to create request", err), nil, nil
			}
			var alert *github.SecretScanningAlert
			resp, err := client.Do(req, &alert)
			if resp != nil {
				defer func() { _ = resp.Body.Close() }()
			}
			if err != nil {
				return ghErrors.NewGitHubAPIErrorResponse(ctx,
					fmt.Sprintf("failed to get alert with number '%d'", args.AlertNumber),
					resp,
					err,
				), nil, nil
			}
			if resp.StatusCode != http.StatusOK {
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					return nil, nil, fmt.Errorf("failed to read response body: %w", err)
				}
				return ghErrors.NewGitHubAPIStatusErrorResponse(ctx, "failed to get alert", resp, body), nil, nil
			}

			r, err := json.Marshal(alert) //nolint:gosec // G117: This security_events-scoped tool intentionally returns the alert's secret; the result is labeled private-untrusted.
			if err != nil {
				return nil, nil, fmt.Errorf("failed to marshal alert: %w", err)
			}

			result := utils.NewToolResultText(string(r))
			// Secret scanning alerts are access-restricted regardless of repo
			// visibility and surface the matched secret material itself, so the
			// label is always private-untrusted.
			result = attachStaticIFCLabel(ctx, deps, result, ifc.LabelSecurityAlert())
			return result, secretScanningAlertOutput(alert), nil
		},
		normalizeSecurityIntegerArguments("alertNumber"),
	)
}

func ListSecretScanningAlerts(t translations.TranslationHelperFunc) inventory.ServerTool {
	schema := &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"owner": {
				Type:        "string",
				Description: "The owner of the repository.",
			},
			"repo": {
				Type:        "string",
				Description: "The name of the repository.",
			},
			"state": {
				Type:        "string",
				Description: "Filter by state",
				Enum:        []any{"open", "resolved"},
			},
			"secret_type": {
				Type:        "string",
				Description: "A comma-separated list of secret types to return. All default secret patterns are returned. To return generic patterns, pass the token name(s) in the parameter.",
			},
			"resolution": {
				Type:        "string",
				Description: "Filter by resolution",
				Enum:        []any{"false_positive", "wont_fix", "revoked", "pattern_edited", "pattern_deleted", "used_in_tests"},
			},
			"hide_secret": {
				Type:        "boolean",
				Description: "Whether to exclude secret values from the response. Defaults to false.",
			},
		},
		Required: []string{"owner", "repo"},
	}
	schema.Properties["fields"] = fieldsSchemaProperty(
		"Subset of fields to return for each alert. If omitted, all fields are returned. Supports dot notation for nested fields (for example 'first_location_detected.path'). Use this to reduce response size when you only need specific fields; omitting fields such as 'secret' and 'first_location_detected' in particular drops the largest per-alert data.",
		secretScanningAlertItemFieldEnum,
	)
	WithPagination(schema)

	return NewTool[ListSecretScanningAlertsInput, []*SecretScanningAlertOutput](
		ToolsetMetadataSecretProtection,
		mcp.Tool{
			Name:        "list_secret_scanning_alerts",
			Description: t("TOOL_LIST_SECRET_SCANNING_ALERTS_DESCRIPTION", "List secret scanning alerts in a GitHub repository."),
			Annotations: &mcp.ToolAnnotations{
				Title:        t(translations.ToolTitleKeyListSecretScanningAlerts, "List secret scanning alerts"),
				ReadOnlyHint: true,
			},
			InputSchema: schema,
		},
		scopes.RequireAll(scopes.SecurityEvents),
		func(ctx context.Context, deps ToolDependencies, req *mcp.CallToolRequest, args ListSecretScanningAlertsInput) (*mcp.CallToolResult, []*SecretScanningAlertOutput, error) {
			if args.Owner == "" {
				return utils.NewToolResultError("missing required parameter: owner"), nil, nil
			}
			if args.Repo == "" {
				return utils.NewToolResultError("missing required parameter: repo"), nil, nil
			}

			pagination := securityPagination(args.Page, args.PerPage)
			client, err := deps.GetClient(ctx)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get GitHub client: %w", err)
			}
			query := url.Values{
				"page":     {strconv.Itoa(pagination.Page)},
				"per_page": {strconv.Itoa(pagination.PerPage)},
			}
			if args.State != "" {
				query.Set("state", args.State)
			}
			if args.SecretType != "" {
				query.Set("secret_type", args.SecretType)
			}
			if args.Resolution != "" {
				query.Set("resolution", args.Resolution)
			}
			if args.HideSecret != nil {
				query.Set("hide_secret", strconv.FormatBool(*args.HideSecret))
			}
			apiURL := fmt.Sprintf("repos/%s/%s/secret-scanning/alerts?%s", url.PathEscape(args.Owner), url.PathEscape(args.Repo), query.Encode())
			apiReq, err := client.NewRequest(ctx, http.MethodGet, apiURL, nil)
			if err != nil {
				return utils.NewToolResultErrorFromErr("failed to create request", err), nil, nil
			}
			var alerts []*github.SecretScanningAlert
			resp, err := client.Do(apiReq, &alerts)
			if resp != nil {
				defer func() { _ = resp.Body.Close() }()
			}
			if err != nil {
				return ghErrors.NewGitHubAPIErrorResponse(ctx,
					fmt.Sprintf("failed to list alerts for repository '%s/%s'", args.Owner, args.Repo),
					resp,
					err,
				), nil, nil
			}
			if resp.StatusCode != http.StatusOK {
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					return nil, nil, fmt.Errorf("failed to read response body: %w", err)
				}
				return ghErrors.NewGitHubAPIStatusErrorResponse(ctx, "failed to list alerts", resp, body), nil, nil
			}

			output := mapSecurityOutputs(alerts, secretScanningAlertOutput)
			modern := securityAlertsUseTypedText(req)
			var payload any = alerts
			var full any = alerts
			if modern {
				payload = output
				full = output
			}
			if len(args.Fields) > 0 {
				projected, err := filterSecurityAlertOutputs(output, args.Fields)
				if err != nil {
					return utils.NewToolResultErrorFromErr("failed to filter alerts", err), nil, nil
				}
				output = projected
				if modern {
					payload = output
				} else {
					filteredAlerts, err := filterEachField(alerts, args.Fields)
					if err != nil {
						return utils.NewToolResultErrorFromErr("failed to filter alerts", err), nil, nil
					}
					payload = filteredAlerts
				}
			}
			r, err := json.Marshal(payload) //nolint:gosec // G117: This security_events-scoped tool intentionally returns alert secrets; the result is labeled private-untrusted.
			if err != nil {
				return nil, nil, fmt.Errorf("failed to marshal alerts: %w", err)
			}
			recordFieldsUsageFor(ctx, deps, "list_secret_scanning_alerts", full, len(args.Fields) > 0, len(r))

			result := utils.NewToolResultText(string(r))
			// Secret scanning alerts are access-restricted regardless of repo
			// visibility and surface the matched secret material itself, so the
			// label is always private-untrusted.
			result = attachStaticIFCLabel(ctx, deps, result, ifc.LabelSecurityAlert())
			return result, output, nil
		},
		normalizeSecurityIntegerArguments("page", "perPage"),
		normalizeTypedReadArguments(nil, false),
	)
}
