package github

import (
	"slices"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
)

// MCPAppsDisableFormDeferralFeatureFlag disables handing write-tool calls off
// to MCP App forms while preserving MCP Apps UI metadata and result views.
const MCPAppsDisableFormDeferralFeatureFlag = "mcp_apps_disable_form_deferral"

// FeatureFlagCSVOutput is the feature flag name for CSV output on list tools.
const FeatureFlagCSVOutput = "csv_output"

// FeatureFlagIFCLabels is the feature flag name for IFC security labels in tool results.
const FeatureFlagIFCLabels = "ifc_labels"

// FeatureFlagIssueDependencies is the feature flag name for the issue dependency
// tools (issue_dependency_read / issue_dependency_write), which read and edit an
// issue's blocked-by / blocking relationships. It is gated so these tools are not
// advertised in the default surface, keeping the fixed tool-schema cost small
// unless explicitly opted in.
const FeatureFlagIssueDependencies = "issue_dependencies"

// FeatureFlagIssueArtifacts explicitly opts into the issue artifact
// endpoints. Access requirements are unverified; insiders mode does not enable it.
const FeatureFlagIssueArtifacts = "issue_artifacts"

// FeatureFlagPullRequestArtifacts exposes the PR artifact tools. The API
// separately enforces pull_request_artifacts_api for the target repository.
const FeatureFlagPullRequestArtifacts = "pull_request_artifacts"

// FeatureFlagGetFilesRawPatch returns pull request file patches as raw text
// instead of embedding them in the JSON file list.
const FeatureFlagGetFilesRawPatch = "get_files_raw_patch"

// FeatureFlagAgentAutomations explicitly opts into the repository automation tools.
const FeatureFlagAgentAutomations = "agent_automations"

// FeatureFlagIssueToFixReview requires review in the issue-to-fix prompt.
const FeatureFlagIssueToFixReview = "issue_to_fix_review"

// FeatureFlagCopilotAssignmentApproval enables the approval-required
// AssignCodingAgent prompt.
const FeatureFlagCopilotAssignmentApproval = "copilot_assignment_approval"

// FeatureFlagSearchCode408Retry enables one retry for search_code requests that
// receive an HTTP 408 response.
const FeatureFlagSearchCode408Retry = "search_code_retry_408"

// FeatureFlagDuplicateDetection is the feature flag name for the find_duplicate
// tool, which returns ranked duplicate candidates for an existing issue. It is
// gated so the extra tool is not advertised by default, and is deliberately
// excluded from insiders mode so duplicate detection is only ever an explicit
// opt-in.
const FeatureFlagDuplicateDetection = "duplicate_detection"

// FeatureFlagSkillsExtension replaces server instructions with MCP-served skills.
const FeatureFlagSkillsExtension = "skills"

// FeatureFlagFilesExtension enables experimental public file download targets.
const FeatureFlagFilesExtension = "files_extension"

// FeatureFlagEvents serves the MCP Events extension (events/list and
// events/poll) for events whose toolset is enabled. It is an explicit opt-in
// and is not part of insiders mode.
const FeatureFlagEvents = "events"

// FeatureFlagEventsForwarding lets the local stdio server create a webhook on
// repositories whose events are polled, and receive its deliveries over
// GitHub's websocket forwarder, to learn of changes without polling the API.
// It acts only together with FeatureFlagEvents. It changes repository
// settings, so it is an explicit opt-in and is not part of insiders mode.
const FeatureFlagEventsForwarding = "events_forwarding"

// FeatureFlagDisableEmbeddedResources makes get_file_contents return text and
// image files as plain MCP content instead of embedded resources, for clients
// that do not support embedded resources.
const FeatureFlagDisableEmbeddedResources = "disable_embedded_resources"

// AllowedFeatureFlags is the allowlist of feature flags that can be enabled
// by users via --features CLI flag, X-MCP-Features HTTP header, or the
// features URL query parameter.
// Only flags in this list are accepted; unknown flags are silently ignored.
// This is the single source of truth for which flags are user-controllable.
var AllowedFeatureFlags = []string{
	MCPAppsDisableFormDeferralFeatureFlag,
	FeatureFlagCSVOutput,
	FeatureFlagIFCLabels,
	FeatureFlagIssuesGranular,
	FeatureFlagPullRequestsGranular,
	FeatureFlagIssueDependencies,
	FeatureFlagIssueArtifacts,
	FeatureFlagPullRequestArtifacts,
	FeatureFlagGetFilesRawPatch,
	FeatureFlagAgentAutomations,
	FeatureFlagIssueToFixReview,
	FeatureFlagCopilotAssignmentApproval,
	FeatureFlagSearchCode408Retry,
	FeatureFlagDuplicateDetection,
	FeatureFlagSkillsExtension,
	FeatureFlagFilesExtension,
	FeatureFlagEvents,
	FeatureFlagEventsForwarding,
	FeatureFlagDisableEmbeddedResources,
}

// InsidersFeatureFlags is the list of feature flags that insiders mode enables.
// When insiders mode is active, all flags in this list are treated as enabled.
// This is the single source of truth for what "insiders" means in terms of
// feature flag expansion.
var InsidersFeatureFlags = []string{
	FeatureFlagCSVOutput,
	FeatureFlagIssueDependencies,
	FeatureFlagSkillsExtension,
}

// FeatureFlags defines runtime feature toggles that adjust tool behavior.
type FeatureFlags struct {
	LockdownMode bool
}

func featureEnabledRule(feature string) inventory.FeatureRule {
	flag := inventory.FeatureFlag(feature)
	return inventory.NewFeatureRule(
		[]inventory.FeatureFlag{flag},
		func(featureAsBool inventory.FeatureResolver) bool {
			return featureAsBool(flag)
		},
	)
}

func featureDisabledRule(feature string) inventory.FeatureRule {
	flag := inventory.FeatureFlag(feature)
	return inventory.NewFeatureRule(
		[]inventory.FeatureFlag{flag},
		func(featureAsBool inventory.FeatureResolver) bool {
			return !featureAsBool(flag)
		},
	)
}

var (
	issuesGranularFeatureRule       = featureEnabledRule(FeatureFlagIssuesGranular)
	issuesConsolidatedFeatureRule   = featureDisabledRule(FeatureFlagIssuesGranular)
	pullRequestsGranularFeatureRule = featureEnabledRule(FeatureFlagPullRequestsGranular)
	pullRequestsConsolidatedRule    = featureDisabledRule(FeatureFlagPullRequestsGranular)
)

// ResolveFeatureFlags computes the effective set of enabled feature flags by:
//  1. Taking the user-supplied flags (from --features or HTTP request
//     configuration) and
//     keeping only those present in AllowedFeatureFlags. Unknown or unsafe
//     flags from request input are silently dropped here.
//  2. If insiders mode is on, unioning in every flag from InsidersFeatureFlags.
//     Insiders is a server-controlled meta switch, so its expansion is NOT
//     re-validated against AllowedFeatureFlags.
//
// AllowedFeatureFlags and InsidersFeatureFlags are independent sets:
//   - A flag in AllowedFeatureFlags but not InsidersFeatureFlags is a regular
//     opt-in flag that insiders mode does not turn on automatically.
//   - A flag in InsidersFeatureFlags but not AllowedFeatureFlags is reachable
//     only through insiders mode and cannot be enabled by user input.
//
// Returns a set (map) for O(1) lookup by the feature checker.
func ResolveFeatureFlags(enabledFeatures []string, insidersMode bool) map[string]bool {
	effective := make(map[string]bool)
	for _, feature := range enabledFeatures {
		if slices.Contains(AllowedFeatureFlags, feature) {
			effective[feature] = true
		}
	}
	if insidersMode {
		for _, f := range InsidersFeatureFlags {
			effective[f] = true
		}
	}
	return effective
}
