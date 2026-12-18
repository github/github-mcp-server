package github

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/github/github-mcp-server/v2/internal/toolsnaps"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_GetActionsBilling(t *testing.T) {
	toolDef := GetActionsBilling(translations.NullTranslationHelper)
	require.NoError(t, toolsnaps.Test(toolDef.Tool.Name, toolDef.Tool))

	assert.Equal(t, "get_actions_billing", toolDef.Tool.Name)
	assert.Equal(t, ToolsetMetadataActions.ID, toolDef.Toolset.ID)
	require.NotNil(t, toolDef.Tool.Annotations)
	assert.True(t, toolDef.Tool.Annotations.ReadOnlyHint)
	inputSchema := toolDef.Tool.InputSchema.(*jsonschema.Schema)
	assert.Contains(t, inputSchema.Properties, "owner")
	assert.Contains(t, inputSchema.Properties, "owner_type")
	assert.Contains(t, inputSchema.Properties, "year")
	assert.Contains(t, inputSchema.Properties, "month")
	assert.ElementsMatch(t, inputSchema.Required, []string{"owner", "owner_type"})
	assert.ElementsMatch(t, inputSchema.Properties["owner_type"].Enum, []any{"user", "org"})
}

func Test_GetActionsBilling_ScopeAccess(t *testing.T) {
	toolDef := GetActionsBilling(translations.NullTranslationHelper)
	access := toolDef.ScopeAccess

	// Visible to every token so fine-grained PAT users can discover it.
	assert.True(t, access.Visible(nil))
	assert.True(t, access.Visible([]string{"repo"}))
	assert.ElementsMatch(t, access.Scopes, []string{"user", "admin:org"})

	// User billing challenges for the classic "user" scope.
	assert.Equal(t, []string{"user"}, access.Challenge(
		map[string]any{"owner": "monalisa", "owner_type": "user"}, []string{"repo", "read:user"}))
	assert.Empty(t, access.Challenge(
		map[string]any{"owner": "monalisa", "owner_type": "user"}, []string{"user"}))

	// Org billing challenges for "admin:org"; read:org/repo are not enough.
	assert.Equal(t, []string{"admin:org"}, access.Challenge(
		map[string]any{"owner": "acme", "owner_type": "org"}, []string{"repo", "read:org"}))
	assert.Empty(t, access.Challenge(
		map[string]any{"owner": "acme", "owner_type": "org"}, []string{"admin:org"}))

	// Missing/invalid owner_type produces no challenge; handler validation
	// reports the error instead.
	assert.Empty(t, access.Challenge(map[string]any{"owner": "acme"}, nil))
	assert.Empty(t, access.Challenge(map[string]any{"owner": "acme", "owner_type": "enterprise"}, nil))
}

func actionsBillingReport(user, org *string) *github.UsageSummaryReport {
	month := 12
	return &github.UsageSummaryReport{
		TimePeriod:   github.UsageSummaryTimePeriod{Year: 2026, Month: &month},
		User:         user,
		Organization: org,
		UsageItems: []*github.UsageSummaryItem{
			{
				Product: "Actions", SKU: "actions_linux", UnitType: "minutes",
				PricePerUnit: 0.008, GrossQuantity: 1000, GrossAmount: 8,
				DiscountQuantity: 600, DiscountAmount: 4.8,
				NetQuantity: 400, NetAmount: 3.2,
			},
			{
				// Duplicate SKU at the same price: must be combined.
				Product: "Actions", SKU: "actions_linux", UnitType: "minutes",
				PricePerUnit: 0.008, GrossQuantity: 500, GrossAmount: 4,
				DiscountQuantity: 0, DiscountAmount: 0,
				NetQuantity: 500, NetAmount: 4,
			},
			{
				Product: "Actions", SKU: "actions_macos", UnitType: "minutes",
				PricePerUnit: 0.08, GrossQuantity: 100, GrossAmount: 8,
				DiscountQuantity: 100, DiscountAmount: 8,
				NetQuantity: 0, NetAmount: 0,
			},
			{
				// Non-minute Actions row (storage): must be excluded.
				Product: "Actions", SKU: "actions_storage", UnitType: "gigabyte-hours",
				PricePerUnit: 0.01, GrossQuantity: 9999, GrossAmount: 99.99,
				NetQuantity: 9999, NetAmount: 99.99,
			},
			{
				// Other product: must be excluded even though it is minutes.
				Product: "Codespaces", SKU: "codespaces_linux", UnitType: "minutes",
				PricePerUnit: 0.01, GrossQuantity: 7777, GrossAmount: 77.77,
				NetQuantity: 7777, NetAmount: 77.77,
			},
		},
	}
}

func runActionsBilling(t *testing.T, mockedClient *http.Client, args map[string]any) (bool, string) {
	t.Helper()
	toolDef := GetActionsBilling(translations.NullTranslationHelper)
	client := mustNewGHClient(t, mockedClient)
	deps := BaseDeps{Client: client}
	handler := toolDef.Handler(deps)
	request := createMCPRequest(args)
	result, err := handler(ContextWithDeps(context.Background(), deps), &request)
	require.NoError(t, err)
	return result.IsError, getTextResult(t, result).Text
}

func Test_GetActionsBilling_UserSuccess(t *testing.T) {
	var gotPath, gotQuery string
	mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		GetUsersBillingUsageSummary: func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotQuery = r.URL.RawQuery
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(actionsBillingReport(new("monalisa"), nil))
		},
	})

	isError, text := runActionsBilling(t, mockedClient, map[string]any{
		"owner": "monalisa", "owner_type": "user", "year": 2026, "month": 12,
	})
	require.False(t, isError, text)
	assert.Equal(t, "/users/monalisa/settings/billing/usage/summary", gotPath)
	assert.Contains(t, gotQuery, "product=Actions")
	assert.Contains(t, gotQuery, "year=2026")
	assert.Contains(t, gotQuery, "month=12")

	var output GetActionsBillingOutput
	require.NoError(t, json.Unmarshal([]byte(text), &output))
	assert.Equal(t, "monalisa", output.Owner)
	assert.Equal(t, "user", output.OwnerType)
	assert.Equal(t, 2026, output.TimePeriod.Year)
	require.NotNil(t, output.TimePeriod.Month)
	assert.Equal(t, 12, *output.TimePeriod.Month)

	// 1000 + 500 linux + 100 macos; storage and Codespaces rows excluded.
	assert.InDelta(t, 1600, output.TotalGrossMinutes, 0.001)
	assert.InDelta(t, 700, output.TotalDiscountedMinutes, 0.001)
	assert.InDelta(t, 900, output.TotalNetMinutes, 0.001)
	assert.InDelta(t, 20, output.TotalGrossAmount, 0.001)
	assert.InDelta(t, 12.8, output.TotalDiscountAmount, 0.001)
	assert.InDelta(t, 7.2, output.TotalNetAmount, 0.001)
	assert.NotContains(t, text, "included_minutes")
	assert.NotContains(t, text, "remaining_minutes")

	require.Len(t, output.Breakdown, 2)
	linux := output.Breakdown[0]
	assert.Equal(t, "actions_linux", linux.SKU)
	assert.Equal(t, "minutes", linux.UnitType)
	assert.InDelta(t, 1500, linux.GrossMinutes, 0.001)
	assert.InDelta(t, 600, linux.DiscountedMinutes, 0.001)
	assert.InDelta(t, 900, linux.NetMinutes, 0.001)
	macos := output.Breakdown[1]
	assert.Equal(t, "actions_macos", macos.SKU)
	assert.InDelta(t, 100, macos.GrossMinutes, 0.001)
	assert.InDelta(t, 0, macos.NetMinutes, 0.001)
}

func Test_GetActionsBilling_OrgSuccessNoPeriod(t *testing.T) {
	var gotPath, gotQuery string
	mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		GetOrgsBillingUsageSummary: func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotQuery = r.URL.RawQuery
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(actionsBillingReport(nil, new("acme")))
		},
	})

	isError, text := runActionsBilling(t, mockedClient, map[string]any{
		"owner": "acme", "owner_type": "org",
	})
	require.False(t, isError, text)
	assert.Equal(t, "/organizations/acme/settings/billing/usage/summary", gotPath)
	assert.Contains(t, gotQuery, "product=Actions")
	assert.NotContains(t, gotQuery, "year=")
	assert.NotContains(t, gotQuery, "month=")

	var output GetActionsBillingOutput
	require.NoError(t, json.Unmarshal([]byte(text), &output))
	assert.Equal(t, "acme", output.Owner)
	assert.Equal(t, "org", output.OwnerType)
	assert.InDelta(t, 1600, output.TotalGrossMinutes, 0.001)
}

func Test_GetActionsBilling_EmptyUsage(t *testing.T) {
	mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		GetUsersBillingUsageSummary: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(&github.UsageSummaryReport{
				TimePeriod: github.UsageSummaryTimePeriod{Year: 2026},
				User:       new("monalisa"),
				UsageItems: []*github.UsageSummaryItem{},
			})
		},
	})

	isError, text := runActionsBilling(t, mockedClient, map[string]any{
		"owner": "monalisa", "owner_type": "user", "year": 2026,
	})
	require.False(t, isError, text)
	var output GetActionsBillingOutput
	require.NoError(t, json.Unmarshal([]byte(text), &output))
	assert.Zero(t, output.TotalGrossMinutes)
	assert.Zero(t, output.TotalNetMinutes)
	assert.Empty(t, output.Breakdown)
	// Breakdown must serialize as [] rather than null.
	assert.Contains(t, text, `"breakdown":[]`)
}

func Test_GetActionsBilling_Validation(t *testing.T) {
	// No handlers: validation failures must not reach the API.
	mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{})

	tests := []struct {
		name string
		args map[string]any
		msg  string
	}{
		{"missing owner", map[string]any{"owner_type": "user"}, "owner"},
		{"blank owner", map[string]any{"owner": "  ", "owner_type": "user"}, "owner"},
		{"missing owner_type", map[string]any{"owner": "monalisa"}, "owner_type"},
		{"invalid owner_type", map[string]any{"owner": "monalisa", "owner_type": "enterprise"}, "owner_type"},
		{"month without year", map[string]any{"owner": "monalisa", "owner_type": "user", "month": 12}, "month requires year"},
		{"month too large", map[string]any{"owner": "monalisa", "owner_type": "user", "year": 2026, "month": 13}, "month"},
		{"month zero", map[string]any{"owner": "monalisa", "owner_type": "user", "year": 2026, "month": 0}, "month"},
		{"year not four digits", map[string]any{"owner": "monalisa", "owner_type": "user", "year": 26}, "year"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			isError, text := runActionsBilling(t, mockedClient, tc.args)
			assert.True(t, isError, text)
			assert.Contains(t, text, tc.msg)
		})
	}
}

func Test_GetActionsBilling_APIError(t *testing.T) {
	mockedClient := MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
		GetOrgsBillingUsageSummary: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"message": "Must be an organization administrator",
			})
		},
	})

	isError, text := runActionsBilling(t, mockedClient, map[string]any{
		"owner": "acme", "owner_type": "org",
	})
	assert.True(t, isError)
	assert.Contains(t, text, "failed to get Actions billing usage summary")
}
