package github

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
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
			PublishedAt:    &github.Timestamp{Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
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
			CommitURL:   new("https://github.com/owner/repo/commit/def456"),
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

func securityAlertFieldsTestDeps(t *testing.T) BaseDeps {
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
				patched, ok := alert["security_vulnerability"].(map[string]any)["first_patched_version"].(map[string]any)
				require.True(t, ok, "legacy first_patched_version must remain an object")
				assert.Equal(t, "4.17.21", patched["identifier"])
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

func alertItemFromText(t *testing.T, toolName, text string) map[string]any {
	t.Helper()
	if toolName == "list_dependabot_alerts" {
		var response struct {
			Alerts []map[string]any `json:"alerts"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &response))
		require.Len(t, response.Alerts, 1)
		return response.Alerts[0]
	}
	var alerts []map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &alerts))
	require.Len(t, alerts, 1)
	return alerts[0]
}

func alertFieldAtPath(t *testing.T, item map[string]any, path string) any {
	t.Helper()
	var current any = item
	for part := range strings.SplitSeq(path, ".") {
		object, ok := current.(map[string]any)
		require.Truef(t, ok, "path %s is not an object at %s", path, part)
		value, ok := object[part]
		require.Truef(t, ok, "path %s missing %s", path, part)
		current = value
	}
	return current
}

func Test_SecurityAlertListLegacyFieldsPreserveRawShape(t *testing.T) {
	cases := []struct {
		name       string
		fields     []any
		valuePaths []string
	}{
		{
			name:       "dependabot",
			fields:     []any{"number", "security_vulnerability.first_patched_version", "security_advisory"},
			valuePaths: []string{"security_vulnerability.first_patched_version", "security_advisory.published_at"},
		},
		{
			name:       "code scanning",
			fields:     []any{"number", "most_recent_instance.message"},
			valuePaths: []string{"most_recent_instance.message"},
		},
		{
			name:       "secret scanning",
			fields:     []any{"number", "first_location_detected"},
			valuePaths: []string{"first_location_detected.commit_url"},
		},
	}

	deps := securityAlertFieldsTestDeps(t)
	tools := securityAlertFieldsTestTools()
	for i, tc := range cases {
		tool := tools[i]
		t.Run(tc.name, func(t *testing.T) {
			handler := tool.Handler(deps)

			unfilteredReq := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo"})
			unfilteredResult, err := handler(ContextWithDeps(context.Background(), deps), &unfilteredReq)
			require.NoError(t, err)
			require.False(t, unfilteredResult.IsError)
			unfilteredItem := alertItemFromText(t, tool.Tool.Name, getTextResult(t, unfilteredResult).Text)

			filteredReq := createMCPRequest(map[string]any{"owner": "owner", "repo": "repo", "fields": tc.fields})
			filteredResult, err := handler(ContextWithDeps(context.Background(), deps), &filteredReq)
			require.NoError(t, err)
			require.False(t, filteredResult.IsError)
			filteredItem := alertItemFromText(t, tool.Tool.Name, getTextResult(t, filteredResult).Text)

			require.Len(t, filteredItem, len(tc.fields))
			for _, path := range tc.valuePaths {
				assert.Equal(t, alertFieldAtPath(t, unfilteredItem, path), alertFieldAtPath(t, filteredItem, path), path)
			}
		})
	}
}

func Test_SecurityAlertListFieldsTelemetryUsesActiveProtocol(t *testing.T) {
	fields := map[string][]any{
		"list_dependabot_alerts":      {"number", "dependency.package.name"},
		"list_code_scanning_alerts":   {"number", "rule.id"},
		"list_secret_scanning_alerts": {"number", "secret_type"},
	}

	for _, tool := range securityAlertFieldsTestTools() {
		name := tool.Tool.Name
		t.Run(name, func(t *testing.T) {
			deps := securityAlertFieldsTestDeps(t)
			server := mcp.NewServer(&mcp.Implementation{Name: "security-alert-fields-test", Version: "v1"}, nil)
			server.AddReceivingMiddleware(InjectDepsMiddleware(deps))
			tool.RegisterFunc(server, deps)
			session := connectCommentVisibilityClient(t, server, inventory.ProtocolVersionMultiRoundTrip)

			unfiltered, err := session.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      name,
				Arguments: map[string]any{"owner": "owner", "repo": "repo"},
			})
			require.NoError(t, err)
			require.False(t, unfiltered.IsError)
			unfilteredBytes := len(getTextResult(t, unfiltered).Text)

			metricDeps, rec := depsWithRecordingMetrics(t, securityAlertFieldsTestDeps(t))
			metricServer := mcp.NewServer(&mcp.Implementation{Name: "security-alert-fields-test", Version: "v1"}, nil)
			metricServer.AddReceivingMiddleware(InjectDepsMiddleware(metricDeps))
			tool.RegisterFunc(metricServer, metricDeps)
			metricSession := connectCommentVisibilityClient(t, metricServer, inventory.ProtocolVersionMultiRoundTrip)

			filtered, err := metricSession.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      name,
				Arguments: map[string]any{"owner": "owner", "repo": "repo", "fields": fields[name]},
			})
			require.NoError(t, err)
			require.False(t, filtered.IsError)
			filteredBytes := len(getTextResult(t, filtered).Text)

			full, ok := rec.counter(metricFieldsBytesFull)
			require.True(t, ok)
			sent, ok := rec.counter(metricFieldsBytesSent)
			require.True(t, ok)
			assert.Equal(t, int64(unfilteredBytes), full.value)
			assert.Equal(t, int64(filteredBytes), sent.value)
		})
	}
}
