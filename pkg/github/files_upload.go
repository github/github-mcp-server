package github

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"time"

	"github.com/github/github-mcp-server/v2/pkg/inventory"
	gogithub "github.com/google/go-github/v92/github"
	"github.com/modelcontextprotocol/go-sdk/mcp"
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
// must be supplied using the agreed caller/server canonicalization contract.
// Providers must obtain the authenticated principal from trusted request
// context, not from these arguments.
type FileUploadCall struct {
	ToolName      string
	ArgumentsHash [32]byte
	Destination   FileUploadDestination
	// Files contain only metadata and, when present, standard-base64 inline data.
	Files []FileInput
}

// FileUploadOffer is returned only to the host/runtime transfer path. It must
// never be placed in text or structured tool content or written to logs.
type FileUploadOffer struct {
	RequestState string
	ExpiresAt    time.Time
	Uploads      []FileUploadOfferItem
}

// MRTRWireVersion identifies the v2.4.2-style files extension snapshot that
// uses resultType input_required and uploads in _meta. This is distinct from
// SEP-3635 snapshot 8a859b8.
const MRTRWireVersion = "de5d3fb0e82cbc6ed3c5f2644704f6d81897106b"

// UploadRequiredWireVersion identifies the SEP-3635 snapshot that uses
// top-level resultType upload_required and top-level uploads/requestState.
const UploadRequiredWireVersion = "8a859b8f268926fe4beb84d78565e7cc6f9fa617"

type FileUploadWireTarget struct {
	FileID       string
	Name         string
	MIMEType     string
	Size         int64
	Digest       FileInputDigest
	Target       FileUploadTarget
	RequestState string
}

type UploadRequiredFileUploadResult struct {
	ResultType   string                     `json:"resultType"`
	RequestState string                     `json:"requestState"`
	Uploads      []FileUploadWireTargetJSON `json:"uploads"`
}

type FileUploadWireTargetJSON struct {
	FileID      string            `json:"fileId"`
	Name        string            `json:"name,omitempty"`
	MIMEType    string            `json:"mimeType,omitempty"`
	Size        int64             `json:"size"`
	Digest      FileInputDigest   `json:"digest,omitempty"`
	Method      string            `json:"method,omitempty"`
	URL         string            `json:"url,omitempty"`
	Path        string            `json:"path,omitempty"`
	Form        map[string]any    `json:"form,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Credentials string            `json:"credentials,omitempty"`
	ExpiresAt   string            `json:"expiresAt,omitempty"`
}

// UploadRequiredResult returns the structural top-level 8a859b8 snapshot.
// It does not construct or advertise an SDK call result.
func (offer FileUploadOffer) UploadRequiredResult() (*UploadRequiredFileUploadResult, error) {
	if offer.RequestState == "" || len(offer.Uploads) == 0 {
		return nil, errors.New("file upload offer is incomplete")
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
		uploads = append(uploads, FileUploadWireTargetJSON{
			FileID: item.FileID, Name: item.Name, MIMEType: item.MIMEType,
			Size: item.Size, Digest: item.Digest,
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
	if item.FileID == "" || item.Size < 0 ||
		(item.Target.URL == "") == (item.Target.Path == "") {
		return errors.New("file upload target is invalid")
	}
	if item.Target.Credentials != "" &&
		item.Target.Credentials != "omit" &&
		item.Target.Credentials != "include" {
		return errors.New("file upload target credentials mode is invalid")
	}
	expiresAt := item.Target.ExpiresAt
	if expiresAt.IsZero() {
		expiresAt = offerExpiresAt
	}
	if expiresAt.IsZero() {
		return nil
	}
	if time.Now().After(expiresAt) {
		return errors.New("file upload target is expired")
	}
	return nil
}

func fileUploadWireExpiresAt(expiresAt time.Time) string {
	if expiresAt.IsZero() {
		return ""
	}
	return expiresAt.UTC().Format(time.RFC3339)
}

// MRTRExtensionMeta returns only the de5d3fb-style files-extension _meta
// projection. It is not the 8a859b8 wire shape.
func (offer FileUploadOffer) MRTRExtensionMeta() (mcp.Meta, error) {
	if offer.RequestState == "" || len(offer.Uploads) == 0 {
		return nil, errors.New("file upload offer is incomplete")
	}
	uploads := make([]map[string]any, 0, len(offer.Uploads))
	for _, item := range offer.Uploads {
		if item.FileID == "" || item.Size < 0 ||
			(item.Target.URL == "") == (item.Target.Path == "") {
			return nil, errors.New("file upload target is invalid")
		}
		if item.Target.Credentials != "" &&
			item.Target.Credentials != "omit" &&
			item.Target.Credentials != "include" {
			return nil, errors.New("file upload target credentials mode is invalid")
		}
		targetExpires := item.Target.ExpiresAt
		if targetExpires.IsZero() {
			targetExpires = offer.ExpiresAt
		}
		target := map[string]any{}
		if item.Target.Method != "" {
			target["method"] = item.Target.Method
		}
		if item.Target.URL != "" {
			target["url"] = item.Target.URL
		} else {
			target["path"] = item.Target.Path
		}
		if !targetExpires.IsZero() {
			target["expiresAt"] = targetExpires.UTC().Format(time.RFC3339)
		}
		if len(item.Target.Headers) > 0 {
			target["headers"] = item.Target.Headers
		}
		if len(item.Target.Form) > 0 {
			target["form"] = item.Target.Form
		}
		if item.Target.Credentials != "" {
			target["credentials"] = item.Target.Credentials
		}
		uploads = append(uploads, map[string]any{
			"fileId":   item.FileID,
			"name":     item.Name,
			"mimeType": item.MIMEType,
			"size":     item.Size,
			"digest": map[string]string{
				"algorithm": item.Digest.Algorithm,
				"value":     item.Digest.Value,
			},
			"target": target,
		})
	}
	return mcp.Meta{filesExtensionID: map[string]any{"uploads": uploads}}, nil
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
	Form        map[string]any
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

// BeginFileUpload validates the requested file descriptors and creates the
// multi-round-trip result used by the host/runtime transfer integration.
func BeginFileUpload(ctx context.Context, provider FileUploadProvider, call FileUploadCall) (*mcp.CallToolResult, error) {
	if provider == nil {
		return nil, errors.New("file uploads are unavailable")
	}
	if call.ToolName == "" || len(call.Files) != 1 {
		return nil, errors.New("file upload request is incomplete")
	}
	if err := validateFileUploadDestination(call.Destination); err != nil {
		return nil, err
	}
	maxBytes, err := provider.MaxFileSize(ctx, call.Destination)
	if err != nil {
		return nil, errors.New("file upload limit is unavailable")
	}
	if maxBytes <= 0 {
		return nil, errors.New("file uploads are unavailable without a configured limit")
	}
	for _, file := range call.Files {
		if err := validateFileUploadMetadata(file, maxBytes); err != nil {
			return nil, err
		}
	}
	offer, err := provider.BeginFileUpload(ctx, call)
	if err != nil {
		return nil, errors.New("file upload could not be initialized")
	}
	if len(offer.Uploads) != len(call.Files) {
		return nil, errors.New("file upload offer does not match the request")
	}
	for i := range call.Files {
		item := offer.Uploads[i]
		file := call.Files[i]
		if item.FileID != file.ID || item.Size != file.Size ||
			item.Digest != file.Digest || item.MIMEType != file.MIMEType {
			return nil, errors.New("file upload offer does not match the request")
		}
	}
	result, err := fileUploadInputRequiredResult(offer)
	if err != nil {
		return nil, errors.New("file upload offer is invalid")
	}
	return result, nil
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
	if err := validateFileUploadMetadata(file, maxBytes); err != nil {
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

// clientAcceptsFileUploads mirrors the existing files download capability
// negotiation. It requires a per-request opt-in, the empty revision used by
// the draft, and a non-null upload object.
func clientAcceptsFileUploads(req *mcp.CallToolRequest) bool {
	if req == nil || req.Params == nil || req.ProtocolVersion() < inventory.ProtocolVersionMultiRoundTrip ||
		req.Params.Meta[mcp.MetaKeyClientCapabilities] == nil {
		return false
	}
	raw, err := json.Marshal(req.Params.Meta[mcp.MetaKeyClientCapabilities])
	if err != nil {
		return false
	}
	var caps struct {
		Extensions map[string]json.RawMessage `json:"extensions"`
	}
	if json.Unmarshal(raw, &caps) != nil {
		return false
	}
	var value struct {
		Upload   json.RawMessage `json:"upload"`
		Revision string          `json:"revision"`
	}
	if json.Unmarshal(caps.Extensions[filesExtensionID], &value) != nil || value.Revision != "" {
		return false
	}
	var upload map[string]any
	return json.Unmarshal(value.Upload, &upload) == nil && upload != nil
}

// fileUploadInputRequiredResult builds the draft multi-round-trip shape:
// requestState is a top-level sibling of _meta, inputRequests and content are
// absent, and upload targets are confined to files extension metadata. The
// host must strip sensitive metadata before sending any model-visible prompt.
func fileUploadInputRequiredResult(offer FileUploadOffer) (*mcp.CallToolResult, error) {
	meta, err := offer.MRTRExtensionMeta()
	if err != nil {
		return nil, err
	}
	return &mcp.CallToolResult{
		RequestState: offer.RequestState,
		Meta:         meta,
		// InputRequests must remain nil: an empty map is invalid for this host
		// shape and would imply elicitation requests instead of runtime transfer.
		InputRequests: nil,
	}, nil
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
	if file.ID == "" || file.MIMEType == "" {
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
