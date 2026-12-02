package github

import "encoding/json"

// PullRequestArtifact is an artifact or artifact version returned by the PR API.
type PullRequestArtifact struct {
	ID        json.RawMessage             `json:"id" jsonschema:"Opaque global artifact ID; use number to address an artifact"`
	Number    int                         `json:"number" jsonschema:"Artifact number within the pull request"`
	Name      string                      `json:"name" jsonschema:"Sanitized display name"`
	NameKey   string                      `json:"name_key" jsonschema:"Lossless base64url-encoded artifact name; pass verbatim as name_key for upsert"`
	Type      string                      `json:"type" jsonschema:"Artifact type, such as generic or embedded_html"`
	Body      string                      `json:"body"`
	CommitOID *string                     `json:"commit_oid"`
	Creator   *PullRequestArtifactCreator `json:"creator"`
	CreatedAt *string                     `json:"created_at"`
	UpdatedAt *string                     `json:"updated_at"`
}

// PullRequestArtifactCreator identifies the actor who wrote an artifact version.
type PullRequestArtifactCreator struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
}

// PullRequestArtifactCoordinates identifies the target pull request.
type PullRequestArtifactCoordinates struct {
	Owner      string `json:"owner" jsonschema:"Repository owner"`
	Repo       string `json:"repo" jsonschema:"Repository name"`
	PullNumber int    `json:"pull_number" jsonschema:"Positive pull request number"`
}

// PullRequestArtifactReadInput selects a page or an individual pull request artifact.
type PullRequestArtifactReadInput struct {
	PullRequestArtifactCoordinates
	Method         string `json:"method" jsonschema:"Read operation: list or get"`
	ArtifactNumber int    `json:"artifact_number,omitempty" jsonschema:"Positive PR-scoped artifact number; required for get"`
	CommitOID      string `json:"commit_oid,omitempty" jsonschema:"List commit selection: omitted or current for the PR head, all for the newest version regardless of commit, or an explicit commit OID"`
	Page           int    `json:"page,omitempty" jsonschema:"Page number, starting at 1 (default 1)"`
	PerPage        int    `json:"perPage,omitempty" jsonschema:"Results per page, from 1 to 100 (default 30)"`
}

// PullRequestArtifactWriteInput upserts by name or updates or deletes by number.
type PullRequestArtifactWriteInput struct {
	PullRequestArtifactCoordinates
	Method         string  `json:"method" jsonschema:"Write operation: upsert, update, or delete"`
	ArtifactNumber int     `json:"artifact_number,omitempty" jsonschema:"Positive PR-scoped artifact number; required for update and delete"`
	Name           string  `json:"name,omitempty" jsonschema:"Exact artifact name for upsert; mutually exclusive with name_key. Do not copy sanitized display names from read results"`
	NameKey        string  `json:"name_key,omitempty" jsonschema:"Lossless name key returned by artifact reads or writes for upsert; mutually exclusive with name"`
	Type           string  `json:"type,omitempty" jsonschema:"Artifact type for upsert: generic or embedded_html; omission defaults to generic"`
	Body           *string `json:"body,omitempty" jsonschema:"Required for upsert and update: artifact content"`
	CommitOID      *string `json:"commit_oid,omitempty" jsonschema:"Optional for upsert; required for update, with an empty string clearing the association"`
}

// PullRequestArtifactReadOutput contains a page of artifacts or an individual artifact.
type PullRequestArtifactReadOutput struct {
	List     *ListPullRequestArtifactsOutput `json:"list,omitempty"`
	Artifact *PullRequestArtifact            `json:"artifact,omitempty"`
}

// ListPullRequestArtifactsOutput includes REST Link-based pagination.
type ListPullRequestArtifactsOutput struct {
	Artifacts []PullRequestArtifact `json:"artifacts"`
	Page      int                   `json:"page"`
	PerPage   int                   `json:"perPage"`
	NextPage  int                   `json:"next_page,omitempty" jsonschema:"Next page from the API Link header; absent when there is no next page"`
}

// PullRequestArtifactWriteOutput contains a write result or delete confirmation.
type PullRequestArtifactWriteOutput struct {
	Artifact *PullRequestArtifact             `json:"artifact,omitempty"`
	Deleted  *DeletePullRequestArtifactOutput `json:"deleted,omitempty"`
}

// DeletePullRequestArtifactOutput confirms the numbered artifact that was deleted.
type DeletePullRequestArtifactOutput struct {
	PullNumber     int    `json:"pull_number"`
	ArtifactNumber int    `json:"artifact_number"`
	Message        string `json:"message"`
}
