package log

import (
	"encoding/hex"
	"io"
	"regexp"

	"log/slog"
)

// tokenQueryPattern matches URL query tokens (such as the temporary token on
// GitHub download URLs). The value ends at a query separator, a JSON escape or
// a quote, so it also matches inside JSON-encoded messages.
var tokenQueryPattern = regexp.MustCompile(`(?i)((?:access_|private_)?token=)[^&"\\\s]+`)

// githubusercontentQueryPattern matches the whole query or fragment of
// githubusercontent.com URLs (including a trailing-dot host or a port), so
// signed download URLs are redacted whatever the parameter is named.
var githubusercontentQueryPattern = regexp.MustCompile(`(?i)(githubusercontent\.com\.?(?::\d+)?/[^\s"\\?#]*[?#])(?:[^\s"\\]|\\u0026)+`)

// userinfoPattern matches credentials embedded in a URL authority.
var userinfoPattern = regexp.MustCompile(`(?i)(https?://)[^\s"\\/@]+@`)

// percentEncodedPattern matches a percent-encoded byte.
var percentEncodedPattern = regexp.MustCompile(`%[0-9a-fA-F]{2}`)

// decodePercent decodes valid percent-encoded bytes so that encoded parameter
// names or separators (%74oken=, token%3D) cannot hide a token from the
// patterns. It only affects the logged copy.
func decodePercent(s string) string {
	return percentEncodedPattern.ReplaceAllStringFunc(s, func(m string) string {
		b, err := hex.DecodeString(m[1:])
		if err != nil {
			return m
		}
		return string(b)
	})
}

// redactTokens removes URL credentials from a copy of a message for logging.
// Each call sees one chunk: a secret split across two Write calls is not
// recognized, but the MCP SDK writes each message in a single call.
func redactTokens(data []byte) string {
	redacted := decodePercent(string(data))
	redacted = userinfoPattern.ReplaceAllString(redacted, "${1}[REDACTED]@")
	redacted = githubusercontentQueryPattern.ReplaceAllString(redacted, "${1}[REDACTED]")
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
