package github

import (
	"context"
	"fmt"
	"sort"
	"strings"

	ghErrors "github.com/github/github-mcp-server/v2/pkg/errors"
	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/scopes"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Owner types accepted by get_actions_billing.
const (
	actionsBillingOwnerTypeUser = "user"
	actionsBillingOwnerTypeOrg  = "org"
)

// actionsBillingNote is returned with every result so callers do not mistake
// discounted minutes for the account's included-minute allowance. The
// enhanced billing usage summary API does not return the total included
// allowance or the remaining included minutes.
const actionsBillingNote = "Totals cover minute-based GitHub Actions usage only. " +
	"Discounted minutes are usage GitHub did not bill for (for example usage covered by included compute or free standard runners on public repositories); " +
	"they are not the account's total included-minute allowance, and this API does not return included or remaining minutes."

// GetActionsBillingInput is the input for the get_actions_billing tool.
type GetActionsBillingInput struct {
	Owner     string `json:"owner"`
	OwnerType string `json:"owner_type"`
	Year      *int   `json:"year,omitempty"`
	Month     *int   `json:"month,omitempty"`
}

// ActionsBillingTimePeriod mirrors the time period reported by the billing
// usage summary API.
type ActionsBillingTimePeriod struct {
	Year  int  `json:"year" jsonschema:"Year the usage summary covers."`
	Month *int `json:"month,omitempty" jsonschema:"Month the usage summary covers, when the API reports one."`
	Day   *int `json:"day,omitempty" jsonschema:"Day the usage summary covers, when the API reports one."`
}

// ActionsBillingSKUUsage is the aggregated minute usage for one Actions SKU.
type ActionsBillingSKUUsage struct {
	SKU               string  `json:"sku" jsonschema:"Actions billing SKU, for example actions_linux."`
	UnitType          string  `json:"unit_type" jsonschema:"Unit the quantities are measured in; always minutes for rows included here."`
	PricePerUnit      float64 `json:"price_per_unit" jsonschema:"List price per minute for this SKU, in USD."`
	GrossMinutes      float64 `json:"gross_minutes" jsonschema:"Total minutes used before discounts."`
	DiscountedMinutes float64 `json:"discounted_minutes" jsonschema:"Minutes GitHub did not bill for. This is not the included-minute allowance or the remaining included minutes."`
	NetMinutes        float64 `json:"net_minutes" jsonschema:"Billable minutes after discounts."`
	GrossAmount       float64 `json:"gross_amount" jsonschema:"List-price amount before discounts, in USD."`
	DiscountAmount    float64 `json:"discount_amount" jsonschema:"Discounted amount, in USD."`
	NetAmount         float64 `json:"net_amount" jsonschema:"Billable amount after discounts, in USD."`
}

// GetActionsBillingOutput is the output of the get_actions_billing tool.
type GetActionsBillingOutput struct {
	Owner                  string                   `json:"owner" jsonschema:"User or organization login the usage belongs to."`
	OwnerType              string                   `json:"owner_type" jsonschema:"Whether owner is a user or an organization (org)."`
	TimePeriod             ActionsBillingTimePeriod `json:"time_period" jsonschema:"Time period the usage summary covers, as reported by the API."`
	TotalGrossMinutes      float64                  `json:"total_gross_minutes" jsonschema:"Total Actions minutes used before discounts, across all minute-based SKUs."`
	TotalDiscountedMinutes float64                  `json:"total_discounted_minutes" jsonschema:"Total Actions minutes GitHub did not bill for. This is not the included-minute allowance or the remaining included minutes."`
	TotalNetMinutes        float64                  `json:"total_net_minutes" jsonschema:"Total billable Actions minutes after discounts."`
	TotalGrossAmount       float64                  `json:"total_gross_amount" jsonschema:"Total list-price amount before discounts, in USD."`
	TotalDiscountAmount    float64                  `json:"total_discount_amount" jsonschema:"Total discounted amount, in USD."`
	TotalNetAmount         float64                  `json:"total_net_amount" jsonschema:"Total billable amount after discounts, in USD."`
	Breakdown              []ActionsBillingSKUUsage `json:"breakdown" jsonschema:"Per-SKU breakdown of minute-based Actions usage, sorted by SKU."`
	Note                   string                   `json:"note" jsonschema:"Caveats about what these totals do and do not represent."`
}

// actionsBillingScopeAccess declares the argument-dependent OAuth scope
// policy for get_actions_billing. Billing data is not public and ordinary
// repository Actions access is not sufficient:
//
//   - User billing: classic OAuth/PAT tokens need the "user" scope; a
//     fine-grained token needs the "Plan" user permission (read) and the
//     caller must be the account holder.
//   - Organization billing: classic OAuth/PAT tokens need "admin:org"; a
//     fine-grained token needs the "Administration" organization permission
//     (read) and the caller must be an organization administrator (owner or
//     billing manager).
//
// The tool stays visible for every token so fine-grained PAT users, whose
// permissions are not OAuth scopes, can still discover and call it; the API
// enforces the actual permission and returns 403 when it is missing.
func actionsBillingScopeAccess() inventory.ScopeAccess {
	return scopes.DynamicChallenge(
		[]scopes.Scope{scopes.User, scopes.AdminOrg},
		func([]string) bool { return true },
		func(arguments map[string]any, activeScopes []string) []string {
			ownerType, ok := arguments["owner_type"].(string)
			if !ok {
				return nil
			}
			switch strings.ToLower(strings.TrimSpace(ownerType)) {
			case actionsBillingOwnerTypeUser:
				return scopes.ChallengeAll(activeScopes, scopes.User)
			case actionsBillingOwnerTypeOrg:
				return scopes.ChallengeAll(activeScopes, scopes.AdminOrg)
			default:
				return nil
			}
		},
	)
}

// GetActionsBilling returns the tool and handler for reading GitHub Actions
// billing usage (CI minutes) for a user or organization.
//
// It wraps the enhanced billing usage summary endpoints
// (GET /users/{username}/settings/billing/usage/summary and
// GET /organizations/{org}/settings/billing/usage/summary), filtered to the
// Actions product, and aggregates the minute-based rows. Those endpoints do
// not return the account's included-minute allowance or remaining included
// minutes, so the tool reports gross, discounted, and net minutes instead of
// reproducing the older included_minutes response shape.
func GetActionsBilling(t translations.TranslationHelperFunc) inventory.ServerTool {
	return NewTool[GetActionsBillingInput, *GetActionsBillingOutput](
		ToolsetMetadataActions,
		mcp.Tool{
			Name: "get_actions_billing",
			Description: t("TOOL_GET_ACTIONS_BILLING_DESCRIPTION",
				`Get read-only GitHub Actions billing usage (CI minutes) for a user or organization account.
Returns total gross, discounted, and net (billable) Actions minutes with a per-SKU breakdown and amounts, using the enhanced billing usage summary API filtered to Actions.
Only minute-based usage is included; storage and other non-minute SKUs are excluded.
The billing API does not return the account's total included-minute allowance or remaining included minutes, so discounted minutes must not be presented as included or remaining minutes.
Billing data is private: for a user, the caller must be the account holder (fine-grained token: "Plan" user permission, read; classic token: "user" scope).
For an organization, the caller must be an organization administrator such as an owner or billing manager (fine-grained token: "Administration" organization permission, read; classic token: "admin:org" scope).
Only data from the past 24 months is accessible. When year and month are omitted, the API defaults apply (current year).`),
			Annotations: &mcp.ToolAnnotations{
				Title:        t("TOOL_GET_ACTIONS_BILLING_USER_TITLE", "Get GitHub Actions billing usage"),
				ReadOnlyHint: true,
			},
			InputSchema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"owner": {
						Type:        "string",
						Description: "The user or organization login that owns the billing account",
					},
					"owner_type": {
						Type:        "string",
						Description: "Whether owner is a 'user' or an 'org' (organization)",
						Enum:        []any{actionsBillingOwnerTypeUser, actionsBillingOwnerTypeOrg},
					},
					"year": {
						Type:        "integer",
						Description: "Four-digit year to report usage for, for example 2026. Defaults to the current year. Only data from the past 24 months is accessible.",
						Minimum:     new(1000.0),
						Maximum:     new(9999.0),
					},
					"month": {
						Type:        "integer",
						Description: "Month to report usage for, 1-12. Requires year to be set as well.",
						Minimum:     new(1.0),
						Maximum:     new(12.0),
					},
				},
				Required: []string{"owner", "owner_type"},
			},
		},
		actionsBillingScopeAccess(),
		func(ctx context.Context, deps ToolDependencies, _ *mcp.CallToolRequest, args GetActionsBillingInput) (*mcp.CallToolResult, *GetActionsBillingOutput, error) {
			owner := strings.TrimSpace(args.Owner)
			if owner == "" {
				return utils.NewToolResultError("missing required parameter: owner"), nil, nil
			}
			ownerType := strings.ToLower(strings.TrimSpace(args.OwnerType))
			if ownerType != actionsBillingOwnerTypeUser && ownerType != actionsBillingOwnerTypeOrg {
				return utils.NewToolResultError(fmt.Sprintf("invalid owner_type %q: must be %q or %q", args.OwnerType, actionsBillingOwnerTypeUser, actionsBillingOwnerTypeOrg)), nil, nil
			}
			if args.Year != nil && (*args.Year < 1000 || *args.Year > 9999) {
				return utils.NewToolResultError(fmt.Sprintf("invalid year %d: must be a four-digit year", *args.Year)), nil, nil
			}
			if args.Month != nil {
				if args.Year == nil {
					return utils.NewToolResultError("month requires year to be set as well"), nil, nil
				}
				if *args.Month < 1 || *args.Month > 12 {
					return utils.NewToolResultError(fmt.Sprintf("invalid month %d: must be between 1 and 12", *args.Month)), nil, nil
				}
			}

			client, err := deps.GetClient(ctx)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get GitHub client: %w", err)
			}

			opts := &github.UsageSummaryOptions{Product: "Actions"}
			if args.Year != nil {
				opts.Year = *args.Year
			}
			if args.Month != nil {
				opts.Month = *args.Month
			}

			var report *github.UsageSummaryReport
			var resp *github.Response
			if ownerType == actionsBillingOwnerTypeOrg {
				report, resp, err = client.Billing.GetOrganizationUsageSummary(ctx, owner, opts)
			} else {
				report, resp, err = client.Billing.GetUserUsageSummary(ctx, owner, opts)
			}
			if err != nil {
				return ghErrors.NewGitHubAPIErrorResponse(ctx, "failed to get Actions billing usage summary", resp, err), nil, nil
			}
			if resp != nil && resp.Body != nil {
				defer func() { _ = resp.Body.Close() }()
			}

			output := summarizeActionsBilling(owner, ownerType, report)
			return MarshalledTextResult(output), output, nil
		},
	)
}

// summarizeActionsBilling aggregates the minute-based Actions rows of a
// billing usage summary report into totals and a per-SKU breakdown. Rows for
// other products and non-minute units (for example storage) are excluded so
// quantities are never mixed across units. Duplicate SKUs at the same price
// are combined.
func summarizeActionsBilling(owner, ownerType string, report *github.UsageSummaryReport) *GetActionsBillingOutput {
	output := &GetActionsBillingOutput{
		Owner:     owner,
		OwnerType: ownerType,
		Breakdown: []ActionsBillingSKUUsage{},
		Note:      actionsBillingNote,
	}
	if report == nil {
		return output
	}
	output.TimePeriod = ActionsBillingTimePeriod{
		Year:  report.TimePeriod.Year,
		Month: report.TimePeriod.Month,
		Day:   report.TimePeriod.Day,
	}
	// Prefer the account name the API reports back, when present.
	if ownerType == actionsBillingOwnerTypeOrg && report.Organization != nil && *report.Organization != "" {
		output.Owner = *report.Organization
	}
	if ownerType == actionsBillingOwnerTypeUser && report.User != nil && *report.User != "" {
		output.Owner = *report.User
	}

	type skuKey struct {
		sku          string
		pricePerUnit float64
	}
	bySKU := make(map[skuKey]*ActionsBillingSKUUsage)
	for _, item := range report.UsageItems {
		if item == nil || !strings.EqualFold(item.Product, "Actions") || !isMinuteUnit(item.UnitType) {
			continue
		}
		key := skuKey{sku: item.SKU, pricePerUnit: item.PricePerUnit}
		row, ok := bySKU[key]
		if !ok {
			row = &ActionsBillingSKUUsage{
				SKU:          item.SKU,
				UnitType:     "minutes",
				PricePerUnit: item.PricePerUnit,
			}
			bySKU[key] = row
		}
		row.GrossMinutes += item.GrossQuantity
		row.DiscountedMinutes += item.DiscountQuantity
		row.NetMinutes += item.NetQuantity
		row.GrossAmount += item.GrossAmount
		row.DiscountAmount += item.DiscountAmount
		row.NetAmount += item.NetAmount

		output.TotalGrossMinutes += item.GrossQuantity
		output.TotalDiscountedMinutes += item.DiscountQuantity
		output.TotalNetMinutes += item.NetQuantity
		output.TotalGrossAmount += item.GrossAmount
		output.TotalDiscountAmount += item.DiscountAmount
		output.TotalNetAmount += item.NetAmount
	}

	for _, row := range bySKU {
		output.Breakdown = append(output.Breakdown, *row)
	}
	sort.Slice(output.Breakdown, func(i, j int) bool {
		if output.Breakdown[i].SKU != output.Breakdown[j].SKU {
			return output.Breakdown[i].SKU < output.Breakdown[j].SKU
		}
		return output.Breakdown[i].PricePerUnit < output.Breakdown[j].PricePerUnit
	})
	return output
}

func isMinuteUnit(unitType string) bool {
	switch strings.ToLower(strings.TrimSpace(unitType)) {
	case "minutes", "minute":
		return true
	default:
		return false
	}
}
