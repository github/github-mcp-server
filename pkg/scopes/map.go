package scopes

import (
	"encoding/json"
	"maps"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
)

// ToolScopeMap maps tool names to their complete scope access policies.
type ToolScopeMap map[string]inventory.ScopeAccess

// ToolScopeAccess is the immutable request-time subset of a tool scope policy.
// Its maximum scopes stay private so callers cannot mutate the global lookup.
type ToolScopeAccess struct {
	maxScopes          []string
	challenge          inventory.ScopeChallenge
	argumentNormalizer inventory.InputNormalizer
}

var globalToolScopeMap map[string]ToolScopeAccess

// SetToolScopeMapFromInventory builds and stores the scope checks from an inventory.
func SetToolScopeMapFromInventory(inv *inventory.Inventory) {
	SetGlobalToolScopeMap(GetToolScopeMapFromInventory(inv))
}

// SetGlobalToolScopeMap sets the scope map directly.
func SetGlobalToolScopeMap(m ToolScopeMap) {
	if m == nil {
		globalToolScopeMap = nil
		return
	}
	globalToolScopeMap = make(map[string]ToolScopeAccess, len(m))
	for name, access := range m {
		if access.Challenge == nil {
			continue
		}
		if access.Dynamic && len(access.Scopes) == 0 {
			panic("dynamic scope challenge requires exhaustive maximum scopes")
		}
		globalToolScopeMap[name] = ToolScopeAccess{
			maxScopes:          append([]string(nil), access.Scopes...),
			challenge:          access.Challenge,
			argumentNormalizer: access.ArgumentNormalizer,
		}
	}
}

// GetToolScopeAccess returns the immutable request-time scope policy for a tool.
func GetToolScopeAccess(toolName string) (ToolScopeAccess, bool) {
	access, ok := globalToolScopeMap[toolName]
	return access, ok
}

var globalEventReaders map[string]string

// SetEventReaders records, for each event name, the tool that reads the same
// data, so a poll of the event is challenged as a call of that tool would be.
func SetEventReaders(readers map[string]string) {
	globalEventReaders = maps.Clone(readers)
}

// GetEventScopeAccess returns the scope policy of the tool that reads an
// event's data. Event arguments are not that tool's arguments, so the tool's
// argument normalizer is left out.
func GetEventScopeAccess(event string) (ToolScopeAccess, bool) {
	tool, ok := globalEventReaders[event]
	if !ok {
		return ToolScopeAccess{}, false
	}
	access, ok := globalToolScopeMap[tool]
	access.argumentNormalizer = nil
	return access, ok
}

// MaximumScopesSatisfied reports whether activeScopes grants the exhaustive
// upper bound for this policy.
func (access ToolScopeAccess) MaximumScopesSatisfied(activeScopes []string) bool {
	return len(access.maxScopes) > 0 && HasAllScopeNames(activeScopes, access.maxScopes)
}

// ResolveChallenge evaluates the call-specific policy.
func (access ToolScopeAccess) ResolveChallenge(arguments map[string]any, activeScopes []string) []string {
	return access.challenge(arguments, activeScopes)
}

// NormalizeArguments applies the tool's compatibility normalizer before
// evaluating its dynamic scope challenge.
func (access ToolScopeAccess) NormalizeArguments(arguments json.RawMessage) (json.RawMessage, bool, error) {
	if access.argumentNormalizer == nil {
		return arguments, false, nil
	}
	if len(arguments) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	normalized, err := access.argumentNormalizer(arguments)
	return normalized, true, err
}

// MaximumScopes returns a copy of the exhaustive upper bound.
func (access ToolScopeAccess) MaximumScopes() []string {
	return append([]string(nil), access.maxScopes...)
}

// GetToolScopeMapFromInventory builds a scope map from an inventory.
func GetToolScopeMapFromInventory(inv *inventory.Inventory) ToolScopeMap {
	result := make(ToolScopeMap)
	for _, tool := range inv.AllTools() {
		if tool.ScopeAccess.Challenge != nil {
			access := tool.ScopeAccess
			access.Scopes = append([]string(nil), access.Scopes...)
			if access.Dynamic {
				access.ArgumentNormalizer = tool.GetInputNormalizer()
			}
			result[tool.Tool.Name] = access
		}
	}
	return result
}
