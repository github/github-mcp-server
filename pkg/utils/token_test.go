package utils

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDetectTokenType(t *testing.T) {
	tests := []struct {
		name     string
		token    string
		expected TokenType
	}{
		{"classic PAT", "ghp_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", TokenTypePersonalAccessToken},                         //nolint:gosec // G101: synthetic token fixture cannot authenticate.
		{"fine-grained PAT", "github_pat_xxxxxxxxxxxxxxxxxxxxxxx", TokenTypeFineGrainedPersonalAccessToken},               //nolint:gosec // G101: synthetic token fixture cannot authenticate.
		{"OAuth token", "gho_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", TokenTypeOAuthAccessToken},                            //nolint:gosec // G101: synthetic token fixture cannot authenticate.
		{"user-to-server app token", "ghu_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", TokenTypeUserToServerGitHubAppToken},     //nolint:gosec // G101: synthetic token fixture cannot authenticate.
		{"server-to-server app token", "ghs_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx", TokenTypeServerToServerGitHubAppToken}, //nolint:gosec // G101: synthetic token fixture cannot authenticate.
		{"legacy 40 hex token", "0123456789abcdef0123456789abcdef01234567", TokenTypePersonalAccessToken},                 //nolint:gosec // G101: synthetic token fixture cannot authenticate.
		{"unknown", "not_a_token", TokenTypeUnknown},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, DetectTokenType(tt.token))
		})
	}
}
