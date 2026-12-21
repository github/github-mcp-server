package github

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/translations"
	"github.com/google/go-github/v92/github"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mockDependabotAlertForFields() *github.DependabotAlert {
	return &github.DependabotAlert{
		Number:  new(1),
		State:   new("open"),
		HTMLURL: new("https://github.com/owner/repo/security/dependabot/1"),
		Dependency: &github.Dependency{
			Package:      &github.VulnerabilityPackage{Name: new("lodash"), Ecosystem: new("npm")},
			ManifestPath: new("package-lock.json"),
			Scope:        new("runtime"),
		},
		SecurityAdvisory: &github.DependabotSecurityAdvisory{
			GHSAID:         new("GHSA-aaaa-bbbb-cccc"),
			CVEID:          new("CVE-2021-23337"),
			Summary:        new("Command injection in lodash"),
			Description:    new("Long advisory description that should not be in a filtered response"),
			Severity:       new("high"),
			Classification: new("malware"),
		},
		SecurityVulnerability: &github.AdvisoryVulnerability{
			Package:                &github.VulnerabilityPackage{Name: new("lodash"), Ecosystem: new("npm")},
			Severity:               new("high"),
			VulnerableVersionRange: new("< 4.17.21"),
			FirstPatchedVersion:    &github.FirstPatchedVersion{Identifier: new("4.17.21")},
		},
		CreatedAt: &github.Timestamp{Time: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
		UpdatedAt: &github.Timestamp{Time: time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC)},
	}
}

func mockCodeScanningAlertForFields() *github.Alert {
	return &github.Alert{
		Number:  new(2),
		State:   new("open"),
		HTMLURL: new("https://github.com/owner/repo/security/code-scanning/2"),
		Rule: &github.Rule{
			ID:                    new("go/sql-injection"),
			Severity:              new("error"),
			Description:           new("Long rule description that should not be in a filtered response"),
			Name:                  new("SQL injection"),
			SecuritySeverityLevel: new("high"),
			Help:                  new("Use parameterized queries"),
		},
		MostRecentInstance: &github.MostRecentInstance{
			Ref:       new("refs/heads/main"),
			State:     new("open"),
			CommitSHA: new("abc123"),
			Message:   &github.Message{Text: new("Unsanitized query")},
			Location: &github.Location{
				Path:        new("db/query.go"),
				StartLine:   new(10),
				EndLine:     new(12),
				StartColumn: new(1),
				EndColumn:   new(5),
			},
			HTMLURL: new("https://github.com/owner/repo/blob/main/db/query.go"),
		},
		DismissedReason:  new("used_in_tests"),
		DismissedComment: new("Test only"),
	}
}

func mockSecretScanningAlertForFields() *github.SecretScanningAlert {
	return &github.SecretScanningAlert{
		Number:                new(3),
		State:                 new("open"),
		Resolution:            new("wont_fix"),
		SecretType:            new("github_personal_access_token"),
		SecretTypeDisplayName: new("GitHub Personal Access Token"),
		Secret:                new("synthetic-test-secret"),
		HTMLURL:               new("https://github.com/owner/repo/security/secret-scanning/3"),
		FirstLocationDetected: &github.SecretScanningAlertLocationDetails{
			Path:        new("config/settings.yml"),
			Startline:   new(7),
			EndLine:     new(7),
			CommitSHA:   new("def456"),
			StartColumn: new(1),
			EndColumn:   new(20),
		},
		Validity:               new("active"),
		ResolutionComment:      new("Rotate this credential"),
		PushProtectionBypassed: new(true),
		IsBase64Encoded:        new(false),
		HasMoreLocations:       new(true),
	}
}

func securityAlertFieldsTestTools() []inventory.ServerTool {
	return []inventory.ServerTool{
		ListDependabotAlerts(translations.NullTranslationHelper),
		ListCodeScanningAlerts(translations.NullTranslationHelper),
		ListSecretScanningAlerts(translations.NullTranslationHelper),
	}
}

func securityAlertFieldsTestDeps(t *testing.T) ToolDependencies {
	t.Helper()
	return BaseDeps{
		Client: mustNewGHClient(t, MockHTTPClientWithHandlers(map[string]http.HandlerFunc{
			GetReposDependabotAlertsByOwnerByRepo:     mockResponse(t, http.StatusOK, []*github.DependabotAlert{mockDependabotAlertForFields()}),
			GetReposCodeScanningAlertsByOwnerByRepo:   mockResponse(t, http.StatusOK, []*github.Alert{mockCodeScanningAlertForFields()}),
			GetReposSecretScanningAlertsByOwnerByRepo: mockResponse(t, http.StatusOK, []*github.SecretScanningAlert{mockSecretScanningAlertForFields()}),
		})),
		featureChecker: featureCheckerFor(FeatureFlagIFCLabels),
	}
}

func Test_SecurityAlertListFieldsSchema(t *testing.T) {
	for _, tool := range securityAlertFieldsTestTools() {
		t.Run(tool.Tool.Name, func(t *testing.T) {
			schema, ok := tool.Tool.InputSchema.(*jsonschema.Schema)
			require.True(t, ok)
			fields, ok := schema.Properties["fields"]
			require.True(t, ok, "fields parameter must be advertised")
			assert.Equal(t, "array", fields.Type)
			require.NotNil(t, fields.Items)
			assert.Equal(t, "string", fields.Items.Type)
			assert.NotEmpty(t, fields.Items.Enum)
		})
	}
}

func Test_SecurityAlertListFieldsFiltering(t *testing.T) {
	tests := []struct {
		name      string
		toolName  string
		fields    []any
		assertion func(*testing.T, string)
		fullCheck func(*testing.T, string)
	}{
		{
			name:     "dependabot",
			toolName: "list_dependabot_alerts",
			fields:   []any{"number", "dependency.package.name", "security_vulnerability.first_patched_version", "security_advisory.severity"},
			assertion: func(t *testing.T, text string) {
				var response struct {
					Alerts   []map[string]any `json:"alerts"`
					PageInfo map[string]any   `json:"pageInfo"`
				}
				require.NoError(t, json.Unmarshal([]byte(text), &response))
				require.Len(t, response.Alerts, 1)
				alert := response.Alerts[0]
				require.Len(t, alert, 4)
				assert.Contains(t, alert, "number")
				assert.Equal(t, "lodash", alert["dependency"].(map[string]any)["package"].(map[string]any)["name"])
				assert.Equal(t, "4.17.21", alert["security_vulnerability"].(map[string]any)["first_patched_version"])
				assert.Equal(t, "high", alert["security_advisory"].(map[string]any)["severity"])
				assert.NotContains(t, text, "Long advisory description")
			},
			fullCheck: func(t *testing.T, text string) {
				assert.Contains(t, text, "Long advisory description")
			},
		},
		{
			name:     "code scanning",
			toolName: "list_code_scanning_alerts",
			fields:   []any{"number", "rule.id", "most_recent_instance.location.path"},
			assertion: func(t *testing.T, text string) {
				var alerts []map[string]any
				require.NoError(t, json.Unmarshal([]byte(text), &alerts))
				require.Len(t, alerts, 1)
				alert := alerts[0]
				require.Len(t, alert, 3)
				assert.Contains(t, alert, "number")
				assert.Equal(t, "go/sql-injection", alert["rule"].(map[string]any)["id"])
				assert.Equal(t, "db/query.go", alert["most_recent_instance"].(map[string]any)["location"].(map[string]any)["path"])
				assert.NotContains(t, text, "Long rule description")
			},
			fullCheck: func(t *testing.T, text string) {
				assert.Contains(t, text, "Long rule description")
			},
		},
		{
			name:     "secret scanning",
			toolName: "list_secret_scanning_alerts",
			fields:   []any{"number", "secret_type", "first_location_detected.path"},
			assertion: func(t *testing.T, text string) {
				var alerts []map[string]any
				require.NoError(t, json.Unmarshal([]byte(text), &alerts))
				require.Len(t, alerts, 1)
				alert := alerts[0]
				require.Len(t, alert, 3)
				assert.Contains(t, alert, "number")
				assert.Equal(t, "github_personal_access_token", alert["secret_type"])
				assert.Equal(t, "config/settings.yml", alert["first_location_detected"].(map[string]any)["path"])
				assert.NotContains(t, text, `"secret":`)
			},
			fullCheck: func(t *testing.T, text string) {
				assert.Contains(t, text, "synthetic-test-secret")
			},
		},
	}

	deps := securityAlertFieldsTestDeps(t)
	for i, tc := range tests {
		tool := securityAlertFieldsTestTools()[i]
		t.Run(tc.name+"/filtered", func(t *testing.T) {
			handler := tool.Handler(deps)
			request := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo", "fields": tc.fields})
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			require.False(t, result.IsError)
			tc.assertion(t, getTextResult(t, result).Text)
		})
		t.Run(tc.name+"/unfiltered", func(t *testing.T) {
			handler := tool.Handler(deps)
			request := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo"})
			result, err := handler(ContextWithDeps(context.Background(), deps), &request)
			require.NoError(t, err)
			require.False(t, result.IsError)
			tc.fullCheck(t, getTextResult(t, result).Text)
		})
	}
}

func Test_SecurityAlertListFieldsStructuredOutput(t *testing.T) {
	deps := securityAlertFieldsTestDeps(t)
	fields := map[string][]any{
		"list_dependabot_alerts":      {"number", "dependency.package.name", "security_vulnerability.first_patched_version"},
		"list_code_scanning_alerts":   {"number", "rule.id"},
		"list_secret_scanning_alerts": {"number", "secret_type"},
	}
	for _, tool := range securityAlertFieldsTestTools() {
		name := tool.Tool.Name
		t.Run(name, func(t *testing.T) {
			server := mcp.NewServer(&mcp.Implementation{Name: "security-alert-fields-test", Version: "v1"}, nil)
			server.AddReceivingMiddleware(InjectDepsMiddleware(deps))
			tool.RegisterFunc(server, deps)
			session := connectCommentVisibilityClient(t, server, inventory.ProtocolVersionMultiRoundTrip)
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      name,
				Arguments: map[string]any{"owner": "owner", "repo": "repo", "fields": fields[name]},
			})
			require.NoError(t, err)
			require.False(t, result.IsError)
			require.NotNil(t, result.StructuredContent)
			structuredJSON := mustMarshalJSON(t, result.StructuredContent)
			assert.JSONEq(t, structuredJSON, getTextResult(t, result).Text)
		})
	}
}
