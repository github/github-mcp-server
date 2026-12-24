package log

import (
	"encoding/hex"
	"io"
	"regexp"
	"strings"

	"log/slog"
)

// tokenQueryPattern matches URL query tokens (such as the temporary token on
// GitHub download URLs). The value ends at a query separator, a JSON escape or
// a quote, so it also matches inside JSON-encoded messages.
var tokenQueryPattern = regexp.MustCompile(`(?i)((?:access_|private_)?token=)[^&"\\\s]+`)

// urlPattern matches an http(s) URL up to the next raw whitespace, quote or
// backslash. A JSON-escaped ampersand (\u0026) is part of the URL.
var urlPattern = regexp.MustCompile(`(?i)https?://(?:[^\s"\\]|\\u0026)+`)

// percentEncodedPattern matches a percent-encoded byte.
var percentEncodedPattern = regexp.MustCompile(`%[0-9a-fA-F]{2}`)

// secretQueryPattern matches query parameter names that carry credentials.
var secretQueryPattern = regexp.MustCompile(`(?i)token|sig|secret|password`)

const maxDecodePasses = 3

// decodeForDetection percent-decodes s a bounded number of times. The result is
// only used to detect sensitive URLs; it is never logged.
func decodeForDetection(s string) string {
	for range maxDecodePasses {
		decoded := percentEncodedPattern.ReplaceAllStringFunc(s, func(m string) string {
			b, err := hex.DecodeString(m[1:])
			if err != nil {
				return m
			}
			return string(b)
		})
		if decoded == s {
			break
		}
		s = decoded
	}
	return s
}

// redactURL redacts credentials in one URL, leaving non-sensitive text exactly
// as it was. Detection looks at the decoded URL, so encoded names and values
// cannot hide a credential, but redaction replaces the original text up to the
// next raw terminator, so an encoded value cannot end the redaction early.
func redactURL(raw string) string {
	decoded := decodeForDetection(raw)
	rest := decoded[strings.Index(decoded, "://")+3:]
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	authority := strings.ToLower(rest[:end])
	if strings.Contains(authority, "@") {
		scheme := raw[:strings.Index(raw, "://")+3]
		return scheme + "[REDACTED]"
	}
	idx := strings.IndexAny(raw, "?#")
	if idx < 0 {
		return raw
	}
	if strings.Contains(strings.TrimRight(authority, "."), "githubusercontent.com") ||
		secretQueryPattern.MatchString(decoded[strings.IndexAny(decoded, "?#"):]) {
		return raw[:idx+1] + "[REDACTED]"
	}
	return raw
}

// redactTokens removes URL credentials from a copy of a message for logging.
// Each call sees one chunk: a secret split across two Write calls is not
// recognized, but the MCP SDK writes each message in a single call.
func redactTokens(data []byte) string {
	redacted := urlPattern.ReplaceAllStringFunc(string(data), redactURL)
	return tokenQueryPattern.ReplaceAllString(redacted, "${1}[REDACTED]")
}

// IOLogger is a wrapper around io.Reader and io.Writer that can be used
// to log the data being read and written from the underlying streams
type IOLogger struct {
	io.ReadWriteCloser

	reader io.Reader
	writer io.Writer
	logger *slog.Logger
}

// NewIOLogger creates a new IOLogger instance
func NewIOLogger(r io.Reader, w io.Writer, logger *slog.Logger) *IOLogger {
	return &IOLogger{
		reader: r,
		writer: w,
		logger: logger,
	}
}

// Read reads data from the underlying io.Reader and logs it.
func (l *IOLogger) Read(p []byte) (n int, err error) {
	if l.reader == nil {
		return 0, io.EOF
	}
	n, err = l.reader.Read(p)
	if n > 0 {
		l.logger.Info("[stdin]: received bytes", "count", n, "data", redactTokens(p[:n]))
	}
	return n, err
}

// Write writes data to the underlying io.Writer and logs it.
func (l *IOLogger) Write(p []byte) (n int, err error) {
	if l.writer == nil {
		return 0, io.ErrClosedPipe
	}
	l.logger.Info("[stdout]: sending bytes", "count", len(p), "data", redactTokens(p))
	return l.writer.Write(p)
}

func (l *IOLogger) Close() error {
	var errReader, errWriter error
	if closer, ok := l.reader.(io.Closer); ok {
		errReader = closer.Close()
	}
	if closer, ok := l.writer.(io.Closer); ok {
		errWriter = closer.Close()
	}
	if errReader != nil {
		return errReader
	}
	return errWriter
}
