package log

import (
	"bytes"
	"strings"
	"testing"

	"log/slog"

	"github.com/stretchr/testify/assert"
)

func TestLoggedReadWriter(t *testing.T) {
	t.Run("Read method logs and passes data", func(t *testing.T) {
		// Setup
		inputData := "test input data"
		reader := strings.NewReader(inputData)

		// Create logger with buffer to capture output
		var logBuffer bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuffer, &slog.HandlerOptions{ReplaceAttr: removeTimeAttr}))

		lrw := NewIOLogger(reader, nil, logger)

		// Test Read
		buf := make([]byte, 100)
		n, err := lrw.Read(buf)

		// Assertions
		assert.NoError(t, err)
		assert.Equal(t, len(inputData), n)
		assert.Equal(t, inputData, string(buf[:n]))
		assert.Contains(t, logBuffer.String(), "[stdin]")
		assert.Contains(t, logBuffer.String(), inputData)
	})

	t.Run("Write method logs and passes data", func(t *testing.T) {
		// Setup
		outputData := "test output data"
		var writeBuffer bytes.Buffer

		// Create logger with buffer to capture output
		var logBuffer bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuffer, &slog.HandlerOptions{ReplaceAttr: removeTimeAttr}))

		lrw := NewIOLogger(nil, &writeBuffer, logger)

		// Test Write
		n, err := lrw.Write([]byte(outputData))

		// Assertions
		assert.NoError(t, err)
		assert.Equal(t, len(outputData), n)
		assert.Equal(t, outputData, writeBuffer.String())
		assert.Contains(t, logBuffer.String(), "[stdout]")
		assert.Contains(t, logBuffer.String(), outputData)
	})
}

func removeTimeAttr(groups []string, a slog.Attr) slog.Attr {
	if a.Key == slog.TimeKey && len(groups) == 0 {
		return slog.Attr{}
	}
	return a
}

func TestRedactTokens(t *testing.T) {
	for name, in := range map[string]string{ //nolint:gosec // synthetic sentinel
		"plain":                    `https://raw.githubusercontent.com/o/r/main/f?token=SENTINEL`,
		"json escaped":             `"url":"https://raw.githubusercontent.com/o/r/main/f?x=1\u0026token=SENTINEL"`,
		"other name":               `https://raw.githubusercontent.com/o/r/main/f?sig=SENTINEL`,
		"encoded name":             `https://raw.githubusercontent.com/o/r/main/f?%74oken=SENTINEL`,
		"upper case":               `https://raw.githubusercontent.com/o/r/main/f?TOKEN=SENTINEL`,
		"access token":             `https://example.test/f?access_token=SENTINEL`,
		"percent-encoded key":      `https://example.test/f?%74oken=SENTINEL`,
		"encoded equals":           `https://example.test/f?token%3DSENTINEL`,
		"userinfo":                 `https://u:SENTINEL@raw.githubusercontent.com/o/r/c/p`,
		"trailing dot host":        `https://raw.githubusercontent.com./o/r/c/p?sig=SENTINEL`,
		"semicolon query":          `https://example.test/f?a=1;token=SENTINEL`,
		"fragment":                 `https://raw.githubusercontent.com/o/r/c/p#SENTINEL`,
		"encoded space":            `https://raw.githubusercontent.com/o?a=x%20SENTINEL`,
		"encoded backslash":        `https://raw.githubusercontent.com/o?a=x%5CSENTINEL`,
		"encoded quote":            `https://raw.githubusercontent.com/o?x=%22SENTINEL`,
		"encoded ampersand":        `https://x.example/p?token=ab%26SENTINEL`,
		"token encoded space":      `https://x.example/p?token=ab%20SENTINEL`,
		"double encoded":           `https://x.example/p?%2574oken=SENTINEL`,
		"encoded userinfo":         `https://u:SENTINEL%40x.example/p`,
		"userinfo encoded slash":   `https://u:ab%2FSENTINEL@raw.githubusercontent.com/o`,
		"userinfo encoded hash":    `https://u:ab%23SENTINEL@raw.githubusercontent.com/o`,
		"userinfo encoded query":   `https://u:ab%3FSENTINEL@raw.githubusercontent.com/o`,
		"adjacent urls":            `https://github.com/o/r,https://raw.githubusercontent.com/o?x=SENTINEL`,
		"other scheme":             `ftp://u:SENTINEL@host/o`,
		"deeply encoded":           `https://x.example/p?%25252574oken=SENTINEL`,
		"fullwidth dot host":       "https://raw.githubusercontent\uff0ecom/o?x=SENTINEL",
		"signature param":          `https://x.example/p?a=1&signature=SENTINEL`,
		"escaped ampersand sig":    `"https://x.example/p?a=1\u0026sig=SENTINEL"`,
		"escaped ampersand secret": `"https://x.example/p?a=1\u0026client_secret=SENTINEL"`,
		"slog-quoted":              `msg="url=\"https://raw.githubusercontent.com/o/r/f?token=SENTINEL\""`,
	} {
		t.Run(name, func(t *testing.T) {
			out := redactTokens([]byte(in))
			assert.NotContains(t, out, "SENTINEL")
			assert.Contains(t, out, "[REDACTED]")
		})
	}
	assert.Equal(t, "no query here", redactTokens([]byte("no query here")))
}

func TestRedactTokensKeepsNonSensitiveTextExactly(t *testing.T) {
	for _, in := range []string{
		`100%25 done`,
		`https://api.github.com/search?q=is%3Aopen&per_page=5`,
		`https://raw.githubusercontent.com/o/r/c/p`,
		`{"text":"a%20b"}`,
		`https://api.github.com/issues?assignee=bob&q=design`,
		`https://github.com/o/r,https://api.github.com/o?q=1`,
	} {
		assert.Equal(t, in, redactTokens([]byte(in)))
	}
}
