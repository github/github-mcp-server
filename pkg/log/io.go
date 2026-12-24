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
var urlPattern = regexp.MustCompile(`(?i)[a-z][a-z0-9+.\-]*://(?:[^\s"\\]|\\u0026)+`)

// httpSchemePattern finds where another http(s) URL starts inside a span, so
// adjacent URLs without a separator are judged one by one.
var httpSchemePattern = regexp.MustCompile(`(?i)https?://`)

// percentEncodedPattern matches a percent-encoded byte.
var percentEncodedPattern = regexp.MustCompile(`%[0-9a-fA-F]{2}`)

// secretQueryPattern matches query parameter names that carry credentials.
var secretQueryPattern = regexp.MustCompile(`(?i)[?&;#](?:[\w.\-]*(?:token|secret|passw(?:or)?d)[\w.\-]*|sig|signature)=`)

// dotLookalikes maps characters that normalize to "." in hostnames.
var dotLookalikes = strings.NewReplacer("\uff0e", ".", "\u3002", ".", "\uff61", ".")

const maxDecodePasses = 5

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
	schemeEnd := strings.Index(raw, "://") + 3
	scheme := raw[:schemeEnd]
	rawAuthority := raw[schemeEnd:]
	if end := strings.IndexAny(rawAuthority, "/?#"); end >= 0 {
		rawAuthority = rawAuthority[:end]
	}
	decoded := dotLookalikes.Replace(decodeForDetection(strings.ReplaceAll(raw, `\u0026`, "&")))
	decodedRest := decoded[schemeEnd:]
	if end := strings.IndexAny(decodedRest, "/?#"); end >= 0 {
		decodedRest = decodedRest[:end]
	}
	if strings.Contains(rawAuthority, "@") || strings.Contains(decodedRest, "@") {
		return scheme + "[REDACTED]"
	}
	idx := strings.IndexAny(raw, "?#")
	if idx < 0 {
		return raw
	}
	host := strings.TrimRight(strings.ToLower(decodedRest), ".")
	if strings.Contains(host, "githubusercontent.com") ||
		secretQueryPattern.MatchString(decoded[strings.IndexAny(decoded, "?#"):]) {
		return raw[:idx+1] + "[REDACTED]"
	}
	return raw
}

// redactSpan redacts each http(s) URL inside a span separately.
func redactSpan(span string) string {
	starts := httpSchemePattern.FindAllStringIndex(span, -1)
	var b strings.Builder
	prev := 0
	for _, m := range starts {
		if m[0] == 0 {
			continue
		}
		b.WriteString(redactURL(span[prev:m[0]]))
		prev = m[0]
	}
	b.WriteString(redactURL(span[prev:]))
	return b.String()
}

// redactTokens removes URL credentials from a copy of a message for logging.
// Each call sees one chunk: a secret split across two Write calls is not
// recognized, but the MCP SDK writes each message in a single call.
func redactTokens(data []byte) string {
	redacted := urlPattern.ReplaceAllStringFunc(string(data), redactSpan)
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
