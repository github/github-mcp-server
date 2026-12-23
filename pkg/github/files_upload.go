package github

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	gogithub "github.com/google/go-github/v92/github"
	"golang.org/x/net/http/httpguts"
)

// FileInput describes a user-selected file. Data, when present, is standard
// base64; otherwise the provider transfers the bytes out of band.
type FileInput struct {
	ID       string          `json:"id"`
	Name     string          `json:"name,omitempty"`
	MIMEType string          `json:"mimeType"`
	Size     int64           `json:"size"`
	Digest   FileInputDigest `json:"digest"`
	Data     *string         `json:"data,omitempty"`
}

// FileInputDigest identifies the selected file's bytes. SHA-256 values use
// unpadded base64url encoding.
type FileInputDigest struct {
	Algorithm string `json:"algorithm"`
	Value     string `json:"value"`
}

// FileUploadDestination is derived from validated tool arguments, never from
// provider-supplied state.
type FileUploadDestination struct {
	Owner           string
	Repo            string
	Path            string
	Branch          string
	ExpectedBlobSHA string
}

// FileUploadCall binds a provider operation to one tool call. ArgumentsHash
// must be supplied by the server using CanonicalFileUploadArgumentsHash.
// Providers must obtain the authenticated principal from trusted request
// context, not from these arguments.
type FileUploadCall struct {
	ToolName      string
	ArgumentsHash [32]byte
	Destination   FileUploadDestination
	// Files contain only metadata and, when present, standard-base64 inline data.
	Files []FileInput
}

const maxCanonicalFileUploadJSONDepth = 64

// CanonicalFileUploadArgumentsHash hashes a validated MCP arguments object
// without converting JSON numbers through float64. Object key order,
// insignificant whitespace, and equivalent decimal spellings do not affect
// the result; arrays, scalar types, and string values do. Duplicate object
// keys are rejected. maxBytes must be the configured bound for raw arguments.
// This versioned canonicalizer must be adopted by every caller/provider that
// compares argument hashes; a hash supplied by an MCP client is never trusted.
func CanonicalFileUploadArgumentsHash(arguments []byte, maxBytes int) ([32]byte, error) {
	if maxBytes <= 0 || len(arguments) == 0 || len(arguments) > maxBytes ||
		!utf8.Valid(arguments) || !validCanonicalFileUploadUnicodeEscapes(arguments) {
		return [32]byte{}, errors.New("file upload arguments are invalid or exceed the configured limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.UseNumber()
	value, err := readCanonicalFileUploadJSON(decoder, 0)
	if err != nil {
		return [32]byte{}, errors.New("file upload arguments are invalid")
	}
	if _, ok := value.(map[string]any); !ok {
		return [32]byte{}, errors.New("file upload arguments must be a JSON object")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return [32]byte{}, errors.New("file upload arguments contain trailing data")
	}
	var canonical bytes.Buffer
	if err := writeCanonicalFileUploadJSON(&canonical, value); err != nil {
		return [32]byte{}, errors.New("file upload arguments are invalid")
	}
	hash := sha256.New()
	_, _ = hash.Write([]byte("github-mcp-server/files-upload-arguments/v1\x00"))
	_, _ = hash.Write(canonical.Bytes())
	var digest [32]byte
	copy(digest[:], hash.Sum(nil))
	return digest, nil
}

func readCanonicalFileUploadJSON(decoder *json.Decoder, depth int) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	delimiter, isDelimiter := token.(json.Delim)
	if !isDelimiter {
		switch token.(type) {
		case nil, bool, string, json.Number:
			return token, nil
		default:
			return nil, errors.New("unsupported JSON value")
		}
	}
	if depth >= maxCanonicalFileUploadJSONDepth {
		return nil, errors.New("JSON nesting exceeds the supported depth")
	}
	switch delimiter {
	case '{':
		object := make(map[string]any)
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			key, ok := keyToken.(string)
			if !ok {
				return nil, errors.New("object key is not a string")
			}
			if _, duplicate := object[key]; duplicate {
				return nil, errors.New("duplicate object key")
			}
			value, err := readCanonicalFileUploadJSON(decoder, depth+1)
			if err != nil {
				return nil, err
			}
			object[key] = value
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim('}') {
			return nil, errors.New("object is not terminated")
		}
		return object, nil
	case '[':
		array := make([]any, 0)
		for decoder.More() {
			value, err := readCanonicalFileUploadJSON(decoder, depth+1)
			if err != nil {
				return nil, err
			}
			array = append(array, value)
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim(']') {
			return nil, errors.New("array is not terminated")
		}
		return array, nil
	default:
		return nil, errors.New("unexpected JSON delimiter")
	}
}

func writeCanonicalFileUploadJSON(output *bytes.Buffer, value any) error {
	switch typed := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		output.WriteByte('{')
		for index, key := range keys {
			if index > 0 {
				output.WriteByte(',')
			}
			writeCanonicalFileUploadString(output, key)
			output.WriteByte(':')
			if err := writeCanonicalFileUploadJSON(output, typed[key]); err != nil {
				return err
			}
		}
		output.WriteByte('}')
	case []any:
		output.WriteByte('[')
		for index, item := range typed {
			if index > 0 {
				output.WriteByte(',')
			}
			if err := writeCanonicalFileUploadJSON(output, item); err != nil {
				return err
			}
		}
		output.WriteByte(']')
	case string:
		writeCanonicalFileUploadString(output, typed)
	case json.Number:
		normalized, err := canonicalFileUploadNumber(typed.String())
		if err != nil {
			return err
		}
		output.WriteString(normalized)
	case bool:
		if typed {
			output.WriteString("true")
		} else {
			output.WriteString("false")
		}
	case nil:
		output.WriteString("null")
	default:
		return errors.New("unsupported JSON value")
	}
	return nil
}

func validCanonicalFileUploadUnicodeEscapes(input []byte) bool {
	inString := false
	for index := 0; index < len(input); index++ {
		if !inString {
			inString = input[index] == '"'
			continue
		}
		switch input[index] {
		case '"':
			inString = false
		case '\\':
			index++
			if index >= len(input) {
				return false
			}
			if input[index] != 'u' {
				continue
			}
			if index+4 >= len(input) {
				return false
			}
			codeUnit, ok := parseCanonicalFileUploadCodeUnit(input[index+1 : index+5])
			if !ok {
				return false
			}
			index += 4
			if codeUnit >= 0xD800 && codeUnit <= 0xDBFF {
				if index+6 >= len(input) || input[index+1] != '\\' || input[index+2] != 'u' {
					return false
				}
				lowSurrogate, ok := parseCanonicalFileUploadCodeUnit(input[index+3 : index+7])
				if !ok || lowSurrogate < 0xDC00 || lowSurrogate > 0xDFFF {
					return false
				}
				index += 6
			} else if codeUnit >= 0xDC00 && codeUnit <= 0xDFFF {
				return false
			}
		}
	}
	return !inString
}

func parseCanonicalFileUploadCodeUnit(input []byte) (uint16, bool) {
	if len(input) != 4 {
		return 0, false
	}
	var value uint16
	for _, character := range input {
		value <<= 4
		switch {
		case character >= '0' && character <= '9':
			value |= uint16(character - '0')
		case character >= 'a' && character <= 'f':
			value |= uint16(character-'a') + 10
		case character >= 'A' && character <= 'F':
			value |= uint16(character-'A') + 10
		default:
			return 0, false
		}
	}
	return value, true
}

func canonicalFileUploadNumber(value string) (string, error) {
	sign := ""
	if strings.HasPrefix(value, "-") {
		sign = "-"
		value = value[1:]
	}
	mantissa, exponentText, hasExponent := strings.Cut(strings.ToLower(value), "e")
	exponent := new(big.Int)
	if hasExponent {
		if _, ok := exponent.SetString(exponentText, 10); !ok {
			return "", errors.New("invalid number exponent")
		}
	}
	integer, fraction, hasFraction := strings.Cut(mantissa, ".")
	digits := integer + fraction
	scale := int64(0)
	if hasFraction {
		scale = int64(len(fraction))
	}
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		return "0e0", nil
	}
	trimmedDigits := strings.TrimRight(digits, "0")
	trailingZeros := int64(len(digits) - len(trimmedDigits))
	exponent.Sub(exponent, big.NewInt(scale))
	exponent.Add(exponent, big.NewInt(trailingZeros))
	return sign + trimmedDigits + "e" + exponent.String(), nil
}

func writeCanonicalFileUploadString(output *bytes.Buffer, value string) {
	const hex = "0123456789abcdef"
	output.WriteByte('"')
	for _, character := range []byte(value) {
		switch character {
		case '"', '\\':
			output.WriteByte('\\')
			output.WriteByte(character)
		case '\b':
			output.WriteString("\\b")
		case '\f':
			output.WriteString("\\f")
		case '\n':
			output.WriteString("\\n")
		case '\r':
			output.WriteString("\\r")
		case '\t':
			output.WriteString("\\t")
		default:
			if character < 0x20 {
				output.WriteString("\\u00")
				output.WriteByte(hex[character>>4])
				output.WriteByte(hex[character&0x0f])
			} else {
				output.WriteByte(character)
			}
		}
	}
	output.WriteByte('"')
}

// FileUploadOffer is returned only to the host/runtime transfer path. It must
// never be placed in text or structured tool content or written to logs.
type FileUploadOffer struct {
	RequestState string
	ExpiresAt    time.Time
	Uploads      []FileUploadOfferItem
}

// UploadRequiredWireVersion identifies the SEP-3635 snapshot that uses
// top-level resultType upload_required and top-level uploads/requestState.
const UploadRequiredWireVersion = "8a859b8f268926fe4beb84d78565e7cc6f9fa617"

type UploadRequiredFileUploadResult struct {
	ResultType   string                     `json:"resultType"`
	RequestState string                     `json:"requestState"`
	Uploads      []FileUploadWireTargetJSON `json:"uploads"`
}

type FileUploadWireTargetJSON struct {
	FileID      string            `json:"fileId"`
	Method      string            `json:"method,omitempty"`
	URL         string            `json:"url,omitempty"`
	Path        string            `json:"path,omitempty"`
	Form        *FileUploadForm   `json:"form,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Credentials string            `json:"credentials,omitempty"`
	ExpiresAt   string            `json:"expiresAt,omitempty"`
}

type FileUploadForm struct {
	Fields    []FileUploadFormField `json:"fields"`
	FileField string                `json:"fileField"`
}

type FileUploadFormField struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// UploadRequiredResult returns the structural top-level 8a859b8 snapshot.
// It does not construct or advertise an SDK call result.
func (offer FileUploadOffer) UploadRequiredResult() (*UploadRequiredFileUploadResult, error) {
	if offer.RequestState == "" || len(offer.Uploads) == 0 {
		return nil, errors.New("file upload offer is incomplete")
	}
	if offer.ExpiresAt.IsZero() || !time.Now().Before(offer.ExpiresAt) {
		return nil, errors.New("file upload offer is expired or has no expiry")
	}
	uploads := make([]FileUploadWireTargetJSON, 0, len(offer.Uploads))
	for _, item := range offer.Uploads {
		if err := validateFileUploadWireTarget(offer.ExpiresAt, item); err != nil {
			return nil, err
		}
		expiresAt := item.Target.ExpiresAt
		if expiresAt.IsZero() {
			expiresAt = offer.ExpiresAt
		}
		if expiresAt.After(offer.ExpiresAt) {
			return nil, errors.New("file upload target outlives its request state")
		}
		uploads = append(uploads, FileUploadWireTargetJSON{
			FileID: item.FileID,
			Method: item.Target.Method, URL: item.Target.URL, Path: item.Target.Path,
			Form: item.Target.Form, Headers: item.Target.Headers,
			Credentials: item.Target.Credentials,
			ExpiresAt:   fileUploadWireExpiresAt(expiresAt),
		})
	}
	return &UploadRequiredFileUploadResult{
		ResultType:   "upload_required",
		RequestState: offer.RequestState,
		Uploads:      uploads,
	}, nil
}

func validateFileUploadWireTarget(offerExpiresAt time.Time, item FileUploadOfferItem) error {
	if item.FileID == "" || len(item.FileID) > 128 || item.Size <= 0 ||
		(item.Target.URL == "") == (item.Target.Path == "") {
		return errors.New("file upload target is invalid")
	}
	if item.Target.Path != "" && !validFileUploadTargetPath(item.Target.Path) {
		return errors.New("file upload target path is invalid")
	}
	if item.Target.URL != "" && !validFileUploadTargetURL(item.Target.URL) {
		return errors.New("file upload target URL is invalid")
	}
	if item.Target.Credentials != "omit" && item.Target.Credentials != "include" {
		return errors.New("file upload target credentials mode is invalid")
	}
	if item.Target.Method != "" && item.Target.Method != http.MethodPut && item.Target.Method != http.MethodPost {
		return errors.New("file upload target method is invalid")
	}
	if item.Target.Form != nil {
		if item.Target.Method != http.MethodPost || !validFileUploadForm(*item.Target.Form) {
			return errors.New("file upload form target is invalid")
		}
	}
	if !validFileUploadTargetHeaders(item.Target.Headers, item.Target.Path != "", item.Target.Credentials, item.Target.Form != nil) {
		return errors.New("file upload target headers are invalid")
	}
	expiresAt := item.Target.ExpiresAt
	if expiresAt.IsZero() {
		expiresAt = offerExpiresAt
	}
	if expiresAt.IsZero() || !time.Now().Before(expiresAt) {
		return errors.New("file upload target is expired or has no expiry")
	}
	return nil
}

func validFileUploadTargetURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	return err == nil && parsed.IsAbs() && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil
}

func validFileUploadForm(form FileUploadForm) bool {
	if form.Fields == nil || !validFileUploadFormName(form.FileField) {
		return false
	}
	for _, field := range form.Fields {
		if !validFileUploadFormName(field.Name) || field.Name == form.FileField ||
			strings.ContainsAny(field.Value, "\r\n\x00") {
			return false
		}
	}
	return true
}

func validFileUploadFormName(name string) bool {
	if name == "" || strings.ContainsAny(name, `"\\`) {
		return false
	}
	for _, character := range name {
		if unicode.IsControl(character) {
			return false
		}
	}
	return true
}

func validFileUploadTargetHeaders(headers map[string]string, pathTarget bool, credentials string, formTarget bool) bool {
	for name, value := range headers {
		if !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) {
			return false
		}
		lowerName := strings.ToLower(name)
		if isForbiddenFileUploadHeader(lowerName) {
			return false
		}
		if (pathTarget || credentials == "include") &&
			(isPathSensitiveFileUploadHeader(lowerName) || strings.HasPrefix(lowerName, "x-forwarded-")) {
			return false
		}
		if formTarget && isFormForbiddenFileUploadHeader(lowerName) {
			return false
		}
	}
	return true
}

func isForbiddenFileUploadHeader(name string) bool {
	if strings.HasPrefix(name, "proxy-") || strings.HasPrefix(name, "sec-") {
		return true
	}
	switch name {
	case "authorization", "cookie", "cookie2", "accept-charset", "accept-encoding",
		"access-control-request-headers", "access-control-request-method", "connection",
		"content-length", "date", "dnt", "expect", "host", "keep-alive", "origin",
		"permissions-policy", "referer", "te", "trailer", "transfer-encoding", "upgrade", "via":
		return true
	default:
		return false
	}
}

func isPathSensitiveFileUploadHeader(name string) bool {
	switch name {
	case "forwarded", "x-original-url", "x-rewrite-url", "x-http-method-override",
		"x-http-method", "x-method-override":
		return true
	default:
		return false
	}
}

func isFormForbiddenFileUploadHeader(name string) bool {
	switch name {
	case "content-type", "content-encoding", "content-range", "content-digest", "repr-digest":
		return true
	default:
		return false
	}
}

func validFileUploadTargetPath(path string) bool {
	if !strings.HasPrefix(path, "/") {
		return false
	}
	for _, segment := range strings.Split(path[1:], "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
		for _, character := range []byte(segment) {
			if !(character >= 'a' && character <= 'z') &&
				!(character >= 'A' && character <= 'Z') &&
				!(character >= '0' && character <= '9') &&
				character != '-' && character != '_' && character != '~' && character != '.' {
				return false
			}
		}
	}
	return true
}

func fileUploadWireExpiresAt(expiresAt time.Time) string {
	if expiresAt.IsZero() {
		return ""
	}
	return expiresAt.UTC().Format(time.RFC3339)
}

type FileUploadOfferItem struct {
	FileID   string
	Name     string
	MIMEType string
	Size     int64
	Digest   FileInputDigest
	Target   FileUploadTarget
}

// FileUploadTarget is an opaque, short-lived agent-controlled transfer target.
// Exactly one of URL or Path is set. Targets are sensitive and must not be
// exposed to model prompts, logs, or telemetry.
type FileUploadTarget struct {
	Method      string
	URL         string
	Path        string
	Form        *FileUploadForm
	Headers     map[string]string
	ExpiresAt   time.Time
	Credentials string
}

// FileUploadCompletion carries the exact call binding that Complete must
// verify before atomically claiming staged bytes.
type FileUploadCompletion struct {
	ToolName      string
	ArgumentsHash [32]byte
	RequestState  string
	Destination   FileUploadDestination
	Files         []FileInput
}

func (call FileUploadCall) Completion(requestState string) FileUploadCompletion {
	return FileUploadCompletion{
		ToolName:      call.ToolName,
		ArgumentsHash: call.ArgumentsHash,
		RequestState:  requestState,
		Destination:   call.Destination,
		Files:         call.Files,
	}
}

// FileUploadOutcome records whether the destination write completed.
type FileUploadOutcome string

const (
	FileUploadSucceeded FileUploadOutcome = "succeeded"
	FileUploadRejected  FileUploadOutcome = "rejected"
	FileUploadUnknown   FileUploadOutcome = "unknown"
)

// FileUploadSession returns the same immutable staged bytes on every call to
// OpenReader until Finish. Finish must be idempotent and clean up staged bytes.
type FileUploadSession interface {
	OpenReader(context.Context) (io.ReadCloser, error)
	Finish(context.Context, FileUploadOutcome) error
}

// FileUploadProvider is a remote-only integration seam. BeginFileUpload is
// called after the host selected the source and approved disclosing its bytes.
// The runtime separately approves the concrete destination before retrying
// with RequestState. The provider must bind the trusted principal, tool,
// argument hash, destination, file metadata, target, expiry, and one-time
// state. Complete must recheck that binding and atomically claim the staged
// upload before returning a session. A successful claim must retain enough
// staging quota and concurrent-read capacity until Finish. Use the same
// request-scoped GitHub client for the final API write.
type FileUploadProvider interface {
	// MaxFileSize returns the explicit effective limit supported by the
	// deployment, staging provider, and destination API. Zero disables uploads.
	MaxFileSize(context.Context, FileUploadDestination) (int64, error)
	BeginFileUpload(context.Context, FileUploadCall) (FileUploadOffer, error)
	CompleteFileUpload(context.Context, FileUploadCompletion) (FileUploadSession, error)
}

// BeginFileUpload validates the requested descriptors and creates an offer
// for the SEP-pinned upload_required adapter. It does not construct an MCP SDK
// result because the current SDK does not implement that result type.
func BeginFileUpload(ctx context.Context, provider FileUploadProvider, call FileUploadCall) (FileUploadOffer, error) {
	if provider == nil {
		return FileUploadOffer{}, errors.New("file uploads are unavailable")
	}
	if call.ToolName == "" || len(call.Files) != 1 {
		return FileUploadOffer{}, errors.New("file upload request is incomplete")
	}
	if err := validateFileUploadDestination(call.Destination); err != nil {
		return FileUploadOffer{}, err
	}
	maxBytes, err := provider.MaxFileSize(ctx, call.Destination)
	if err != nil {
		return FileUploadOffer{}, errors.New("file upload limit is unavailable")
	}
	if maxBytes <= 0 {
		return FileUploadOffer{}, errors.New("file uploads are unavailable without a configured limit")
	}
	for _, file := range call.Files {
		if err := validateOutOfBandFileUploadMetadata(file, maxBytes); err != nil {
			return FileUploadOffer{}, err
		}
	}
	offer, err := provider.BeginFileUpload(ctx, call)
	if err != nil {
		return FileUploadOffer{}, errors.New("file upload could not be initialized")
	}
	if len(offer.Uploads) != len(call.Files) {
		return FileUploadOffer{}, errors.New("file upload offer does not match the request")
	}
	for i := range call.Files {
		item := offer.Uploads[i]
		file := call.Files[i]
		if item.FileID != file.ID || item.Size != file.Size ||
			item.Digest != file.Digest || item.MIMEType != file.MIMEType {
			return FileUploadOffer{}, errors.New("file upload offer does not match the request")
		}
	}
	if _, err := offer.UploadRequiredResult(); err != nil {
		return FileUploadOffer{}, errors.New("file upload offer is invalid")
	}
	return offer, nil
}

// CompleteFileUpload claims the provider session and writes verified bytes
// with the request-scoped GitHub client. It does not retry the destination write.
func CompleteFileUpload(
	ctx context.Context,
	client *gogithub.Client,
	provider FileUploadProvider,
	completion FileUploadCompletion,
	message string,
) (*gogithub.RepositoryContentResponse, *gogithub.Response, error) {
	if provider == nil {
		return nil, nil, errors.New("file uploads are unavailable")
	}
	if completion.ToolName == "" || completion.RequestState == "" || len(completion.Files) != 1 {
		return nil, nil, errors.New("file upload continuation is incomplete")
	}
	if err := validateFileUploadDestination(completion.Destination); err != nil {
		return nil, nil, err
	}
	maxBytes, err := provider.MaxFileSize(ctx, completion.Destination)
	if err != nil || maxBytes <= 0 {
		return nil, nil, errors.New("file uploads are unavailable without a configured limit")
	}
	file := completion.Files[0]
	if err := validateOutOfBandFileUploadMetadata(file, maxBytes); err != nil {
		return nil, nil, err
	}
	session, err := provider.CompleteFileUpload(ctx, completion)
	if err != nil {
		return nil, nil, errors.New("file upload could not be claimed")
	}
	return createFileFromUploadSession(
		ctx, client, completion.Destination, message, file, maxBytes, session,
	)
}

func validateFileUploadDestination(destination FileUploadDestination) error {
	path, err := validateRelativePath(destination.Path)
	if err != nil || path != destination.Path || destination.Owner == "" ||
		destination.Repo == "" || destination.Branch == "" {
		return errors.New("file upload destination is invalid")
	}
	return nil
}

func validateFileUploadMetadata(file FileInput, maxBytes int64) error {
	if maxBytes <= 0 || file.Size < 0 || file.Size > maxBytes {
		return errors.New("file exceeds the configured upload limit")
	}
	if file.ID == "" || len(file.ID) > 128 || file.MIMEType == "" {
		return errors.New("file upload metadata is incomplete")
	}
	if file.Digest.Algorithm != "sha-256" {
		return errors.New("unsupported file digest")
	}
	digest, err := base64.RawURLEncoding.Strict().DecodeString(file.Digest.Value)
	if err != nil || len(digest) != sha256.Size {
		return errors.New("invalid file digest")
	}
	if file.Data != nil {
		if _, err := decodeInlineFileInput(file, maxBytes); err != nil {
			return err
		}
	}
	return nil
}

func validateOutOfBandFileUploadMetadata(file FileInput, maxBytes int64) error {
	if file.Size == 0 || file.Data != nil {
		return errors.New("file does not require an out-of-band upload")
	}
	return validateFileUploadMetadata(file, maxBytes)
}

// createFileFromUploadSession verifies immutable staged bytes, then uses the
// request-scoped go-github Contents API. The configured limit bounds the
// temporary byte slice; go-github additionally buffers its JSON/base64 request.
func createFileFromUploadSession(
	ctx context.Context,
	client *gogithub.Client,
	destination FileUploadDestination,
	message string,
	file FileInput,
	maxBytes int64,
	session FileUploadSession,
) (result *gogithub.RepositoryContentResponse, response *gogithub.Response, retErr error) {
	if session == nil {
		return nil, nil, errors.New("file upload session is unavailable")
	}

	outcome := FileUploadRejected
	defer func() {
		if err := session.Finish(context.WithoutCancel(ctx), outcome); err != nil {
			retErr = errors.Join(retErr, errors.New("file upload cleanup failed; destination outcome may be unknown"))
		}
	}()

	if maxBytes <= 0 || file.Size < 0 || file.Size > maxBytes {
		return nil, nil, errors.New("file exceeds the configured upload limit")
	}
	if err := validateFileUploadDestination(destination); err != nil {
		return nil, nil, err
	}
	path, err := validateRelativePath(destination.Path)
	if err != nil {
		return nil, nil, errors.New("file upload destination is invalid")
	}
	reader, err := session.OpenReader(ctx)
	if err != nil {
		return nil, nil, errors.New("uploaded file could not be opened")
	}
	if reader == nil {
		return nil, nil, errors.New("uploaded file reader is unavailable")
	}
	verifyErr := verifyFileUploadReader(file, reader, maxBytes)
	closeErr := reader.Close()
	if verifyErr != nil {
		return nil, nil, verifyErr
	}
	if closeErr != nil {
		return nil, nil, errors.New("uploaded file could not be closed after verification")
	}

	if client == nil {
		return nil, nil, errors.New("GitHub client is unavailable")
	}
	reader, err = session.OpenReader(ctx)
	if err != nil {
		return nil, nil, errors.New("uploaded file could not be reopened")
	}
	if reader == nil {
		return nil, nil, errors.New("uploaded file reader is unavailable")
	}
	if file.Size == math.MaxInt64 {
		if err := reader.Close(); err != nil {
			return nil, nil, errors.New("uploaded file could not be closed after verification")
		}
		return nil, nil, errors.New("uploaded file is too large to buffer for the Contents API")
	}
	content, readErr := io.ReadAll(io.LimitReader(reader, file.Size+1))
	closeErr = reader.Close()
	if readErr != nil {
		return nil, nil, errors.New("uploaded file could not be read for the GitHub request")
	}
	if closeErr != nil {
		return nil, nil, errors.New("uploaded file could not be closed before the GitHub request")
	}
	if int64(len(content)) != file.Size {
		return nil, nil, errors.New("uploaded file size changed after verification")
	}
	digest := sha256.Sum256(content)
	expectedDigest, err := base64.RawURLEncoding.Strict().DecodeString(file.Digest.Value)
	if err != nil || len(expectedDigest) != sha256.Size || !equalDigest(digest[:], expectedDigest) {
		return nil, nil, errors.New("uploaded file digest changed after verification")
	}

	opts := &gogithub.RepositoryContentFileOptions{
		Message: new(message),
		Content: content,
		Branch:  new(destination.Branch),
	}
	if destination.ExpectedBlobSHA != "" {
		opts.SHA = new(destination.ExpectedBlobSHA)
	}

	outcome = FileUploadUnknown
	result, response, retErr = client.Repositories.CreateFile(ctx, destination.Owner, destination.Repo, path, opts)
	if retErr != nil {
		if response != nil && response.StatusCode >= http.StatusBadRequest &&
			response.StatusCode < http.StatusInternalServerError {
			outcome = FileUploadRejected
		}
		return result, response, retErr
	}
	if response == nil {
		return result, nil, errors.New("GitHub did not confirm the file write")
	}
	switch {
	case response.StatusCode == http.StatusOK || response.StatusCode == http.StatusCreated:
		outcome = FileUploadSucceeded
	case response.StatusCode >= http.StatusBadRequest && response.StatusCode < http.StatusInternalServerError:
		outcome = FileUploadRejected
	}
	return result, response, nil
}

// verifyFileUploadReader verifies size and digest without buffering file bytes.
// maxBytes must come from an explicit supported deployment limit; zero means
// the integration has not enabled a safe bounded transfer.
func verifyFileUploadReader(file FileInput, reader io.Reader, maxBytes int64) error {
	if maxBytes <= 0 {
		return errors.New("file uploads are unavailable without a configured limit")
	}
	if file.Size < 0 || file.Size > maxBytes {
		return errors.New("file exceeds the configured upload limit")
	}
	if file.Digest.Algorithm != "sha-256" {
		return errors.New("unsupported file digest")
	}
	expectedDigest, err := base64.RawURLEncoding.Strict().DecodeString(file.Digest.Value)
	if err != nil || len(expectedDigest) != sha256.Size {
		return errors.New("invalid file digest")
	}

	digest := sha256.New()
	n, err := io.CopyBuffer(digest, io.LimitReader(reader, file.Size), make([]byte, 32*1024))
	if err != nil {
		return errors.New("uploaded file could not be read")
	}
	if n != file.Size {
		return errors.New("uploaded file size does not match metadata")
	}
	var extra [1]byte
	extraRead, err := reader.Read(extra[:])
	if extraRead != 0 || (err != nil && err != io.EOF) {
		return errors.New("uploaded file size does not match metadata")
	}
	if !equalDigest(digest.Sum(nil), expectedDigest) {
		return errors.New("uploaded file digest does not match metadata")
	}
	return nil
}

func equalDigest(actual, expected []byte) bool {
	if len(actual) != len(expected) {
		return false
	}
	var diff byte
	for i := range actual {
		diff |= actual[i] ^ expected[i]
	}
	return diff == 0
}

// decodeInlineFileInput decodes standard-base64 data only after checking the
// configured byte limit, so decoding cannot allocate beyond the limit.
func decodeInlineFileInput(file FileInput, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		return nil, errors.New("file uploads are unavailable without a configured limit")
	}
	if file.Size < 0 || file.Size > maxBytes || file.Size > int64(int(^uint(0)>>1)) {
		return nil, errors.New("file exceeds the configured upload limit")
	}
	if file.Digest.Algorithm != "sha-256" {
		return nil, errors.New("unsupported file digest")
	}
	expectedDigest, err := base64.RawURLEncoding.Strict().DecodeString(file.Digest.Value)
	if err != nil || len(expectedDigest) != sha256.Size {
		return nil, errors.New("invalid file digest")
	}
	if file.Data == nil {
		return nil, errors.New("inline file data is missing")
	}
	maxInt := int64(int(^uint(0) >> 1))
	groups := file.Size / 3
	if file.Size%3 != 0 {
		groups++
	}
	if groups > maxInt/4 {
		return nil, errors.New("file exceeds the configured upload limit")
	}
	maxEncoded := int(groups * 4)
	if len(*file.Data) > maxEncoded || int64(len(*file.Data)) != int64(maxEncoded) {
		return nil, errors.New("inline file data length does not match metadata")
	}
	content, err := base64.StdEncoding.Strict().DecodeString(*file.Data)
	if err != nil || int64(len(content)) != file.Size {
		return nil, errors.New("inline file data is not valid standard base64")
	}
	digest := sha256.Sum256(content)
	if !equalDigest(digest[:], expectedDigest) {
		return nil, errors.New("inline file digest does not match metadata")
	}
	return content, nil
}

// createFileWithReader streams base64 JSON to the Contents API instead of
// buffering both the raw file and a second JSON/base64 copy in go-github. Its
// application-level copy buffer is fixed-size; HTTP transport memory remains
// deployment-specific.
