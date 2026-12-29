package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	"github.com/github/github-mcp-server/v2/pkg/utils"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ValidateRepositoryIdentifier checks a raw owner or repository name without
// imposing GitHub naming policy. Empty values retain the tool's existing
// required/optional parameter semantics.
func ValidateRepositoryIdentifier(value string) error {
	if value == "." || value == ".." || strings.ContainsAny(value, `/\?#%`) ||
		strings.ContainsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return errors.New("repository path segments cannot be '.' or '..' and must not contain URL delimiters, whitespace, or control characters")
	}
	return nil
}

func repositoryIdentifierMiddleware(_ any) inventory.ToolHandlerMiddleware {
	return func(next mcp.ToolHandler) mcp.ToolHandler {
		return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if req != nil && req.Params != nil {
				if err := validateRepositoryIdentifierArguments(req.Params.Arguments); err != nil {
					return utils.NewToolResultError(err.Error()), nil
				}
			}
			return next(ctx, req)
		}
	}
}

func validateRepositoryIdentifierArguments(arguments json.RawMessage) error {
	if len(arguments) == 0 {
		return nil
	}
	if !json.Valid(arguments) {
		return errors.New("arguments must be valid JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	start, err := decoder.Token()
	if err != nil {
		return err
	}
	if start != json.Delim('{') {
		return errors.New("arguments must be a JSON object")
	}
	// Inspect every occurrence, including duplicate and case-insensitive keys:
	// compatibility decoders can consume values a map-only check would miss.
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return err
		}
		var value any
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		name := key.(string)
		if !strings.EqualFold(name, "owner") && !strings.EqualFold(name, "repo") {
			continue
		}
		if identifier, ok := value.(string); ok {
			if err := ValidateRepositoryIdentifier(identifier); err != nil {
				return fmt.Errorf("invalid %s: %w", strings.ToLower(name), err)
			}
		}
	}
	return nil
}
