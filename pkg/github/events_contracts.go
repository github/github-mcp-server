package github

import (
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
)

// This file holds what every area's event contracts share. Each area defines
// its own event names, arguments, payloads, identifiers and contracts in its
// own files. Those are the client-facing contract: any backend, polling here or
// delivering webhooks elsewhere, must produce occurrences exactly as the area's
// constructors do.

func validateEventRepository(owner, repo string) error {
	if owner == "" || repo == "" {
		return fmt.Errorf("owner and repo are required")
	}
	if err := ValidateRepositoryIdentifier(owner); err != nil {
		return fmt.Errorf("invalid owner: %w", err)
	}
	if err := ValidateRepositoryIdentifier(repo); err != nil {
		return fmt.Errorf("invalid repo: %w", err)
	}
	return nil
}

func objectSchema(properties map[string]*jsonschema.Schema, required ...string) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:                 "object",
		Properties:           properties,
		Required:             required,
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}

func stringSchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Description: description}
}

// withMCPHeader marks a subscription argument to be mirrored into an
// Mcp-Param-{header} request header, as tools mark their owner and repo, so a
// front end can route a poll without parsing its body.
func withMCPHeader(schema *jsonschema.Schema, header string) *jsonschema.Schema {
	schema.Extra = map[string]any{"x-mcp-header": header}
	return schema
}

func integerSchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "integer", Description: description}
}

func stringsToAny(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}
