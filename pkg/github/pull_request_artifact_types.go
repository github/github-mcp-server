package github

// PullRequestArtifact is an artifact returned by the PR API.
type PullRequestArtifact struct {
	ID             int64                       `json:"id" jsonschema:"Global artifact ID; use number to address an artifact"`
	Number         int                         `json:"number" jsonschema:"Artifact number within the pull request"`
	Name           string                      `json:"name" jsonschema:"Sanitized display name"`
	NameKey        string                      `json:"name_key" jsonschema:"Lossless base64url-encoded artifact name; pass verbatim as name_key for publish"`
	Type           string                      `json:"type" jsonschema:"Artifact type, such as generic or embedded_html"`
	Body           string                      `json:"body"`
	CommitOID      *string                     `json:"commit_oid"`
	Creator        *PullRequestArtifactCreator `json:"creator" jsonschema:"User or integration that created the artifact"`
	UpdatedByActor *PullRequestArtifactCreator `json:"updated_by_actor" jsonschema:"User or integration that wrote the returned version"`
	CreatedAt      *string                     `json:"created_at"`
	UpdatedAt      *string                     `json:"updated_at"`
}

// PullRequestArtifactVersion is one retained version of a pull request artifact.
type PullRequestArtifactVersion struct {
	Version   int                         `json:"version" jsonschema:"Sequential version number"`
	Name      string                      `json:"name" jsonschema:"Sanitized display name at this version"`
	Body      string                      `json:"body"`
	CommitOID *string                     `json:"commit_oid"`
	Actor     *PullRequestArtifactCreator `json:"actor" jsonschema:"User or integration that wrote this version"`
	CreatedAt *string                     `json:"created_at"`
}

// PullRequestArtifactCreator identifies a user or integration that wrote an artifact.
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
	Page           int    `json:"page,omitempty" jsonschema:"Page number, starting at 1 (default 1); pages artifacts for list and retained versions for get"`
	PerPage        int    `json:"perPage,omitempty" jsonschema:"Results per page, from 1 to 100 (default 30); pages artifacts for list and retained versions for get"`
}

// PullRequestArtifactWriteInput publishes by name or updates or deletes by number.
type PullRequestArtifactWriteInput struct {
	PullRequestArtifactCoordinates
	Method         string  `json:"method" jsonschema:"Write operation: publish, update, or delete"`
	ArtifactNumber int     `json:"artifact_number,omitempty" jsonschema:"Positive PR-scoped artifact number; required for update and delete"`
	Name           string  `json:"name,omitempty" jsonschema:"Exact artifact name for publish; mutually exclusive with name_key. At most 231 characters; start with a Unicode letter or number and use only Unicode letters and numbers with optional combining marks separated by spaces, periods, hyphens, or underscores. Must not end with a separator or consist only of ASCII digits. Do not copy sanitized display names from read results"`
	NameKey        string  `json:"name_key,omitempty" jsonschema:"Lossless name key returned by artifact reads or writes for publish; mutually exclusive with name. Pass verbatim without decoding. The decoded name must satisfy the same restrictions as name"`
	Type           string  `json:"type,omitempty" jsonschema:"Artifact type for publish: generic or embedded_html; omission defaults to generic"`
	Body           *string `json:"body,omitempty" jsonschema:"Nonempty artifact content; required for publish, optional for update"`
	CommitOID      *string `json:"commit_oid,omitempty" jsonschema:"Full commit OID to associate with the written version; optional for publish and update. Update keeps the previous association when omitted"`
}

// PullRequestArtifactReadOutput contains a page of artifacts or an individual artifact.
type PullRequestArtifactReadOutput struct {
	List *ListPullRequestArtifactsOutput `json:"list,omitempty"`
	Get  *GetPullRequestArtifactOutput   `json:"get,omitempty"`
}

// ListPullRequestArtifactsOutput includes REST Link-based pagination.
type ListPullRequestArtifactsOutput struct {
	Artifacts []PullRequestArtifact `json:"artifacts"`
	Page      int                   `json:"page"`
	PerPage   int                   `json:"perPage"`
	NextPage  int                   `json:"next_page,omitempty" jsonschema:"Next page from the API Link header; absent when there is no next page"`
}

// GetPullRequestArtifactOutput contains an artifact and a page of its retained versions.
type GetPullRequestArtifactOutput struct {
	Artifact PullRequestArtifact          `json:"artifact"`
	Versions []PullRequestArtifactVersion `json:"versions" jsonschema:"Retained versions, newest first"`
	Page     int                          `json:"page"`
	PerPage  int                          `json:"perPage"`
	NextPage int                          `json:"next_page,omitempty" jsonschema:"Next page of versions; absent when there is no next page"`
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
