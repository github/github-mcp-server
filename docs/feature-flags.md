# Feature Flags

Feature flags let you opt into experimental tool behavior on top of the default
GitHub MCP Server surface. Insiders Mode turns on a curated subset of these
flags automatically — see [Insiders Features](./insiders-features.md) for that
specific set.

For background on how flags resolve at request time, see the [resolution
section in the Insiders docs](./insiders-features.md#how-feature-flags-are-resolved).

## Enabling a flag

| Method | Remote Server | Local Server |
|--------|---------------|--------------|
| Header | `X-MCP-Features: <flag>,<flag>` | N/A |
| URL query parameter | `?features=<flag>,<flag>` on the server URL | N/A |
| CLI flag | N/A | `--features=<flag>,<flag>` |
| Environment variable | N/A | `GITHUB_FEATURES=<flag>,<flag>` |

The URL query parameter exists for clients that compose the server URL on the
user's behalf (hosted IDEs, agent platforms) and cannot set custom headers.
When both the query parameter and the header are present, the header wins —
even when its value is empty, whitespace-only, or contains only unknown flags.
The two channels are never combined.

The complete query string is preserved during OAuth protected-resource metadata
discovery because it is part of the canonical resource identifier. Query
parameters also participate in HTTP cache keys, while MCP responses vary on
`X-MCP-Features` so a header override cannot reuse a response selected for a
different feature set. Feature names are configuration identifiers, not
secrets; as with any URL query value, they may appear in client history, proxy
logs, and server access logs.

Only flags listed in
[`AllowedFeatureFlags`](../pkg/github/feature_flags.go) can be enabled by
end users. Insiders-only flags are not user-toggleable.

## Experimental file downloads

The `files_extension` flag opts into the draft `io.modelcontextprotocol/files`
extension. It is off by default and is not enabled by Insiders Mode. Clients
must use MCP 2026-07-28 or later and declare the download capability on each
tool call. For public github.com repositories, `get_file_contents` can return
a commit-pinned anonymous raw-content URL instead of inline file bytes. Private
repositories, GitHub Enterprise, and clients without the capability retain the
existing behavior. Uploads and authenticated private downloads are not supported.
Library integrations may provide a separate credential-free transport for the
anonymous raw-content request; it must not reuse the authenticated GitHub
transport. The download rejects redirects.

Enable it with `--features=files_extension`, `GITHUB_FEATURES=files_extension`,
or the remote server's features header or query parameter.

## Issue-to-fix review

The `issue_to_fix_review` flag changes the `issue_to_fix_workflow` prompt to
request agreement on the final issue and Copilot launch details before creation
and assignment. It is off by default, including in Insiders Mode. Opt in with
`--features=issue_to_fix_review`, `GITHUB_FEATURES=issue_to_fix_review`, or
the remote header or URL query parameter described above.

## Copilot assignment approval

The `copilot_assignment_approval` flag makes the `AssignCodingAgent` prompt
require user approval before assigning issues. It is off by default and is not
enabled automatically in Insiders Mode. Opt in explicitly with
`--features=copilot_assignment_approval` or
`GITHUB_FEATURES=copilot_assignment_approval` locally, or with
`X-MCP-Features: copilot_assignment_approval` (or the `features` URL query
parameter) on remote servers.

## Raw pull request file patches

The `get_files_raw_patch` flag changes the output of `pull_request_read`'s
`get_files` method to avoid JSON-escaping large patches in text content. It is
off by default and is not enabled automatically in Insiders Mode. Enable it
locally with `--features=get_files_raw_patch` or
`GITHUB_FEATURES=get_files_raw_patch`, or remotely with
`X-MCP-Features: get_files_raw_patch` or `?features=get_files_raw_patch`.

With the flag enabled, text content block 0 is a JSON array of file metadata
with each `patch` omitted. Each subsequent block is `File: "<filename>"\n<patch>`
for a file with a patch. Filenames are quoted and escaped so control characters
cannot add lines to the header. In modern protocol responses,
`structuredContent` remains a JSON array of the complete file objects, including
their patches. With the flag disabled, the existing response is unchanged.

## `search_code` timeout retry

The `search_code_retry_408` flag enables one retry of a code search after an
HTTP 408 response, with a 100 ms delay. It is off by default and is not enabled
automatically in Insiders Mode. Opt in explicitly with
`--features=search_code_retry_408` or `GITHUB_FEATURES=search_code_retry_408`
locally, or with `X-MCP-Features: search_code_retry_408` (or the `features` URL
query parameter) on remote servers. Other status codes are not retried.

## MCP skills

The `skills` flag replaces server instructions with bundled workflow skills
served through the `io.modelcontextprotocol/skills` extension. It is off by
default and enabled automatically in Insiders Mode:

```bash
github-mcp-server stdio --features=skills
# Equivalent opt-in: GITHUB_FEATURES=skills
github-mcp-server stdio --insiders
```

When enabled, both initialization and `server/discover` omit instructions entirely.
There is no discovery blurb or fallback instructions for clients without skills
support. Without the flag, the existing server instructions are unchanged and
the skills extension is not advertised.

Clients discover skills with paginated `skills/list`, resolve one with
`skills/get`, and read `skill://github.com/<name>/SKILL.md` and supporting files
through `resources/read`. Directory reads are also supported. Entries contain
the file manifests, byte lengths and SHA-256 digests defined by the
[beta extension specification](https://github.com/modelcontextprotocol/ext-skills/blob/main/specification/beta/skills.mdx).

The catalog is filtered against the current connection's tools: toolsets,
explicit tools, exclusions, read-only mode, feature variants and token-scope
filters apply. All required core tools must be available; missing optional tools
are allowed. A withheld skill is unavailable through listing, direct get,
directory reads and file reads alike. Tool associations remain server-side:
there is no `allowed-tools` frontmatter or skill metadata on tools, and loading
a skill grants no tool permissions.

For a Copilot CLI build with experimental MCP skills support, enable
`MCP_SKILLS=true` and add a stdio server:

```bash
MCP_SKILLS=true copilot --additional-mcp-config \
  '{"mcpServers":{"github":{"type":"local","command":"/absolute/path/to/github-mcp-server","args":["stdio","--features=skills","--toolsets=context"],"tools":["*"]}}}'
```

In the CLI, use `/skills list` and invoke the discovered server-qualified skill
command. For the `github` server above, the account skill command is
`/mcp:github:skill:github.com:account-and-team-context`. Remove the context-only
toolset restriction to expose workflows supported by the default toolsets.

Supply credentials through the normal server environment, not configuration
arguments or transcripts. Skill activation requires the client's explicit skill
consent even with `/allow-all` or `--yolo`. Discovery, command naming and consent
behavior depend on the CLI build; this flag alone does not establish client
conformance.

VS Code Insiders can opt into its skills client with
`chat.agentHost.mcpSkills.enabled: true`, using the same server configuration.
That setting is a client prerequisite, not a claim that every VS Code build
supports every extension feature.

Library integrators can extend `catalog.Source()` using `Registry.WithSkills`
and supply the resulting registry as `MCPServerConfig.SkillsSource`. Set each
additional skill's `RequiredTools` (groups of alternative tool names) and
`OptionalTools` before building the registry. The shared constructor filters the
catalog per request and removes instructions when its feature checker enables
`github.FeatureFlagSkillsExtension`.

## MCP events

The `events` flag serves the [MCP Events
extension](https://github.com/modelcontextprotocol/ext-events/blob/537c03d0815f422ce2b347651185164d53abbd32/specification/beta/events/events.mdx)
(`io.modelcontextprotocol/events`) so a client can wait for GitHub activity by
polling instead of repeatedly calling read tools. It is **off by default**,
including in Insiders mode:

```bash
github-mcp-server stdio --features=events
# Equivalent opt-in: GITHUB_FEATURES=events
```

The extension is defined for protocol 2026-07-28 and later, and is served only
there. It is advertised in `server/discover` only when at least one event is
available. On earlier protocol revisions the capability is left out of the
`initialize` result (other capabilities are unchanged) and `events/list` and
`events/poll` are unknown methods. Clients list events with `events/list` and
read them with `events/poll`; only the `poll` delivery mode is offered.

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool |
|-------|------------------------|-------------------|-----------|------------|
| `actions.workflow_run.requested`, `actions.workflow_run.in_progress` | `owner`, `repo`, optional `run_id` | `owner`, `repo`, `run_id`, `run_attempt`, `status` | `<event>:<run_id>:<run_attempt>` | `actions_get` |
| `actions.workflow_run.completed` | `owner`, `repo`, optional `run_id` | `owner`, `repo`, `run_id`, `run_attempt`, `status`, `conclusion` when available | `actions-run:<run_id>:<run_attempt>` | `actions_get` |
| `actions.workflow_dispatch.completed` | `owner`, `repo`, optional `run_id` | Same as run completion, only for `workflow_dispatch` runs | `<event>:<run_id>:<run_attempt>` | `actions_get` |
| `actions.workflow_job.queued`, `actions.workflow_job.waiting`, `actions.workflow_job.in_progress`, `actions.workflow_job.completed` | `owner`, `repo`, `job_id` | `owner`, `repo`, `job_id`, `status`, `previous_status`, optional `conclusion` | `<event>:<job_id>:<transition>` | `actions_get` |
| `actions.check_run.changed`, `actions.check_suite.changed` | `owner`, `repo`, `check_run_id` or `check_suite_id` respectively | `owner`, `repo`, the same ID, `status`, `previous_status`, optional `conclusion` | `<event>:<id>:<transition>` | `actions_get` |
| `actions.deployment.created` | `owner`, `repo` | `owner`, `repo`, `deployment_id` | `<event>:<deployment_id>` | `actions_get` |
| `actions.deployment_status.created` | `owner`, `repo`, `deployment_id` | `owner`, `repo`, `deployment_id`, `status_id`, `state` | `<event>:<status_id>` | `actions_get` |
| `issues.lifecycle.changed` | `owner`, `repo`, `issue_number` | `issue_number`, `action` (`closed`, `reopened`, `labeled`, `unlabeled`, `assigned`, `unassigned`), plus `label` or `assignee_id` where relevant | decimal GitHub issue event ID | `issue_read` |

```json
{"name":"actions.workflow_run.completed","arguments":{"owner":"octo","repo":"widgets","run_id":1234},"cursor":null,"maxEvents":50}
```

For Actions, `owner` and `repo` are annotated with `x-mcp-header`. The server
uses the caller's token and the corresponding REST API:

- **Runs:** Omit `run_id` to watch the 30 most recently created runs in the
  repository. The cursor tracks each run separately because runs finish out
  of order. This window can miss reruns of older runs; `truncated` signals
  detected gaps, including pending runs falling out of the window. Supply a
  `run_id` to watch just that run and catch up on earlier attempts via the
  run attempts API. `requested` identifies a new run or attempt, even when
  the first poll already sees it running. `in_progress` requires observing
  that state: cancellation before execution is possible. Each rerun has a
  higher `run_attempt` and its own completion ID.
- **Dispatches:** Subscribe before triggering a workflow. The dispatch
  completion event watches runs with `event=workflow_dispatch`, including
  reruns. It reports the run ID and conclusion, not the inputs. A dispatch
  accepted without a run ID cannot be correlated to a particular request
  when several dispatches overlap. Use `run_id` if known.
- **Jobs and checks:** Watch an existing job, check run or check suite by ID.
  The first snapshot establishes the baseline. Jobs report entry into the
  selected state; check suites report status changes and check runs also
  report conclusion changes. `previous_status` is the previous observed
  state. These APIs do not provide a transition log: a state that starts
  and ends between polls can be missed. If GitHub gives no transition time,
  the timestamp is the observation time.
- **Deployments:** Watch new deployments in the repository, then use a
  `deployment_id` to watch its status records, including repeated states.
  Each poll reads at most five pages of 100 records. Older unseen records
  beyond that bound cause `truncated: true`.

Every close, reopen, label or assignment
change of an issue is its own occurrence, so repeated transitions are never
collapsed. Pull requests share the issue number space but are never reported:
subscribing to one fails with `NotFound`. Payloads carry identifiers and
outcomes only, never titles, bodies, branch names or actors.

An event is offered only when its reader tool is available to the connection:
`actions_get` for Actions and `issue_read` for issues.
Toolset selection, tool allowlists and exclusions, read-only mode and
token-scope filtering therefore apply as they do to tools; enabling another
tool of the toolset does not offer the event. Issue events are also withheld
in lockdown mode, where `issue_read` restricts what it returns, so a locked
down connection never receives issue data a normal read would withhold.
GitHub separately enforces Actions, Checks and Deployments read permissions
on the corresponding REST requests.

Polling follows the extension's rules:

- `cursor: null` (or absent) starts from now and replays nothing. Subscribe
  first, then read current state with a tool, so a change between the two is
  not missed.
- Cursors are opaque, bound to their subscription, and limited to 2 KiB.
  Persist the one returned by each poll, including empty ones.
- `maxEvents` defaults to 50 and is capped at 100. When `hasMore` is true,
  poll again at once; otherwise wait `nextPollMs`.
- `truncated: true` means events may have been skipped (for example, a
  `maxAgeMs` window cut off older occurrences); re-read state with a tool.
- A poll reads a bounded number of GitHub API pages and returns immediately; a
  long backlog drains over successive polls. Each poll costs a few REST
  requests against the caller's rate limit, and rate limiting is reported as
  `ResourceExhausted`.
- Actions polls revalidate unchanged resources with `If-None-Match` or
  `If-Modified-Since` when GitHub supplies a validator. Concurrent interests
  using the same client and conditional request share the in-flight read.
  `nextPollMs` accounts for GitHub's `X-Poll-Interval` recommendation.

Over Streamable HTTP, `events/poll` requires an `Mcp-Name` header equal to
`params.name` (or its `=?base64?...?=` form). The HTTP server in `pkg/http`
rejects a missing or different value with HTTP `400` and JSON-RPC error
`-32020` (`HeaderMismatch`) before the request reaches the MCP server. This
applies only to an enabled extension, so other methods, older protocol
revisions and connections without events are unaffected. An embedder that
serves `pkg/github` through its own HTTP front end still gets the `-32020`
error from the method handler, but the SDK then answers with HTTP `200`; it
can call `events.ValidateNameHeader` before routing to return `400`.

Polling the REST API is the OSS source of occurrences. Event definitions,
validation, identifiers and cursor handling live in `pkg/events` and the
contracts in `pkg/github/events_contracts.go` and
`pkg/github/events_actions_contracts.go`, separate from the REST pollers.
An integrator can supply different backends for the same contracts through
`MCPServerConfig.EventBackends`; a backend that cannot poll leaves its poller
nil, is not listed, and does not change what clients see for the others.

### Webhook forwarding (stdio, optional)

Polling spends API requests even when nothing happens, and it only notices a
change on the next poll. The separate `events_forwarding` flag, which also needs
`events`, lets the stdio server hear about changes through a webhook instead and
read the API only when something may have changed:

```bash
github-mcp-server stdio --features=events,events_forwarding --toolsets=actions,issues
```

It is **off by default, including in Insiders mode**, because it creates
repository webhooks. For each repository you poll an event for, it creates one
temporary webhook of the kind `gh webhook forward` uses (natively; the server
never runs or needs the `gh` CLI), connects to GitHub's forwarding socket and
activates the hook. It is used only where the token can do that: it needs admin
rights on the repository and a token that may manage repository webhooks
(`repo`, `admin:repo_hook` or `write:repo_hook`). Everywhere else, and in
read-only mode (which must not create webhooks), events are polled exactly as
without the flag. Organization webhooks are not used.

A delivery is only a hint. Occurrences are always read from the REST API by the
same pollers, so `eventId`s, payloads and cursors are identical with and without
forwarding (issue webhook payloads carry no issue event ID, so they could not be
used directly), the two never disagree, and a client can switch between them
mid-stream. What changes is when the API is read:

- While a repository's link is up, a poll that no delivery has touched, whose
  cursor is the one the last read returned, is answered without any API request,
  and `nextPollMs` is 5 seconds.
- A relevant `issues`, `workflow_run`, `workflow_job`, `check_run`,
  `check_suite`, `deployment` or `deployment_status` delivery makes the next
  poll of the matching resource read the API. A dispatch outcome is signaled
  by `workflow_run.completed`, not by the dispatch request.
- Polling resumes at once, with its usual `nextPollMs`, while the link is down.
  After a reconnect, the first poll of each subscription reads the API, so
  nothing delivered during the gap is missed.
- Each subscription is read from the API at least every 5 minutes whatever
  forwarding reports, which bounds how long a delivery GitHub never sent can
  hide a change.

Things to know:

- It relies on a beta GitHub mechanism that is not publicly documented: its
  behavior can change, and it has been verified with OAuth tokens only, not with
  classic or fine-grained personal access tokens. If it is refused, the
  repository falls back to polling and is retried with a growing delay.
- Hooks are removed when the connection closes, on exit (the server waits up to
  10 seconds for this) and, if the process is killed, by GitHub when the socket
  drops. A hook that was created but never connected is not removed by GitHub;
  the server deletes such a hook when a connection fails and reuses an inactive
  one at least two minutes old. A repository allows one such hook, so a second
  process, `gh webhook forward` included, on the same repository makes this
  server fall back to polling there.
- At most 10 repositories are forwarded at once, and a repository is released
  after 10 minutes without polling.
- The token is sent only to the forwarding address GitHub returns, and only if
  it is a `wss` address on the same parent domain as the API host.
- GitHub Enterprise Server and organization-owned forwarding have not been
  tested.

## Declaring tool availability

### Agent automations

Enable `--features=agent_automations` (or `GITHUB_FEATURES=agent_automations`)
to expose the repository automation tools in the opt-in `copilot_automations`
toolset (enable it with `--toolsets=copilot_automations` or `all`). This flag
is **off by default**, including in Insiders mode. The MCP flag only exposes
the tools; GitHub API access still depends on the authenticated client's
permissions and access to the explicitly named repository. Read-only mode
exposes only the read tools.

### Issue artifacts

Enable `--features=issue_artifacts` (or `GITHUB_FEATURES=issue_artifacts`) to
expose `issue_artifact_read` (`method: list | get`) and `issue_artifact_write`
(`method: create | update | delete`) in the `issues` toolset.
This flag is **off by default**, including in Insiders mode. Read-only mode
exposes only `issue_artifact_read`.

The MCP flag only exposes tools; it does not grant API access. The tools
use the configured authenticated GitHub client and base URL without an
endpoint-specific preview header. They declare `repo` in their OAuth challenge
metadata; API access also depends on the token's permissions and repository
access. API failures are returned explicitly; writes are not retried.

Artifact numbers are scoped to their owning issue, not global IDs. Updates
preserve omitted fields, allow `body: ""` to clear the body, and cannot change
type. Lists return one explicit `page`/`perPage` with bodies; request successive
pages until fewer than `perPage` artifacts are returned. This works with or
without REST `Link` headers; the tools do not expose those headers.
Artifact names and bodies are sanitized as user-authored content.
Both tools fail closed in lockdown mode because the reference artifact
response does not identify authors for content-trust checks.

All methods require `owner`, `repo`, and `issue_number`. Get, update, and delete
also require `artifact_number`. Create requires `type`, `name`, and `body`;
an empty body is allowed. Update requires `name`, `body`, or both. Method-specific
fields are rejected when used with another method.

Create and list's optional type filter support the existing REST API types:
`generic`, `link`, `plan`, and `embedded_html`. For `embedded_html`, supply HTML
source in `body`. Returned artifact types remain unrestricted for forward
compatibility.

Get, create, and update return an `artifact` object. List returns a `list` object
containing `artifacts`, `page`, and `perPage`; delete returns a `deleted` object
containing `issue_number`, `artifact_number`, and a confirmation message.

### Pull request artifacts

Enable `--features=pull_request_artifacts` (or
`GITHUB_FEATURES=pull_request_artifacts`) to expose
`pull_request_artifact_read` (`method: list | get`) and
`pull_request_artifact_write` (`method: publish | update | delete`) in the
`pull_requests` toolset. This flag is **off by default**, including in Insiders
mode. Read-only mode exposes only the read tool. Both tools reject calls in
lockdown mode.

All operations require `owner`, `repo`, and `pull_number`. The tools resolve
the repository's numeric ID and use the configured authenticated GitHub
client and API base URL. They declare `repo` in OAuth challenge metadata;
the API separately enforces pull request read access for list/get and artifact
write access for publish/update/delete, including repository writeability and
storage availability. No endpoint-specific preview header is added.

Get, update, and delete use the positive PR-scoped `artifact_number` returned
as `number`, not the global ID or sanitized name. Publish uses exactly one of
`name` (the exact original name) or `name_key` (the lossless key returned by
reads and writes). Returned names are sanitized for display; pass `name_key`
verbatim to publish an artifact discovered through a read. Keys use unpadded
URL-safe Base64 encoding and are not authorization tokens.

Publish creates or replaces the authenticated caller's artifact with that
name, sending the name as the final path segment. It requires a nonempty
`body` and optionally accepts `type` and a full `commit_oid`. Type defaults to
`generic` on creation and update; use `embedded_html` on every publish of an
HTML artifact, whose type cannot be changed. Publish accepts both creation (201)
and replacement (200) responses. Update requires a nonempty `body`, a full
`commit_oid`, or both; omitting `commit_oid` keeps the previous version's
association, and associations cannot be cleared. Each update adds a version.
Bodies are sent unchanged and the API validates their content, names, commit
OIDs, and other constraints.
Delete accepts neither body nor commit association.
Before deletion, the client must obtain explicit user confirmation of the exact
repository, PR number, and artifact number through form elicitation. Confirmation
requires MCP protocol `2026-07-28` or later and configured request-state protection.
The protected state binds approval to the target repository ID, PR, and artifact
number and expires after ten minutes. Missing, invalid, expired, declined, or
canceled confirmation prevents deletion, as does a changed repository identity.
Clients without the required protocol or form-elicitation support cannot delete;
list, get, publish, and update remain available. This relies on the client to
present the confirmation to the user rather than answer on the model's behalf.
Writes are not automatically retried; API errors, including conflicts,
validation failures, throttling, and storage failures, are returned explicitly.

List includes artifact bodies and accepts `commit_oid`: omit it or use
`current` for the PR's current head, use `all` for the newest retained version
of each artifact regardless of commit, or supply a full commit OID. Commit
selection falls back to the newest version without a commit association when
there is no match; artifacts with neither are omitted. For a stable commit
selection across pages, use an explicit OID instead of a moving PR head. List
returns one requested page (`page` defaults to 1, `perPage` defaults to 30 and
is limited to 100).
Request `next_page` when present; its value comes from the API's REST Link
header, not the number of returned artifacts.

Get returns one page of the artifact's retained versions, newest first, using
the same `page` and `perPage` defaults and limits; it does not accept
`commit_oid`. Request `next_page` when present; it is derived from the API's
`has_next_page` flag.

Publish and update return an `artifact` object. Get returns a `get` object
containing `artifact`, `versions`, `page`, `perPage`, and optional
`next_page`. List returns a `list` object containing `artifacts`, `page`,
`perPage`, and optional `next_page`. Delete returns a `deleted` object
containing `pull_number`, `artifact_number`, and a confirmation message.
Artifact IDs are global integers and are never mutation identifiers. Results
preserve nullable commit, `updated_by_actor`, and timestamp metadata; list
metadata and `updated_by_actor` describe the returned artifact version, and
each version includes its own `actor`. Names and actor logins receive
plain-text sanitization, and bodies use the existing content sanitizer,
preserving HTML source while filtering invisible characters.

Tools, resources, and prompts use `inventory.NewFeatureRule` when feature flags
change whether they are available. Each rule declares the flags it references
and evaluates them with a fail-closed `FeatureResolver`, so normal Go boolean
expressions can represent AND, OR, NOT, and mixed conditions:

```go
tool.FeatureRule = inventory.NewFeatureRule(
	[]inventory.FeatureFlag{x, y},
	func(featureAsBool inventory.FeatureResolver) bool {
		return !(featureAsBool(x) && featureAsBool(y))
	},
)
```

Library consumers migrating existing inventory declarations should replace
`FeatureFlagEnable`, `FeatureFlagEnableAll`, and `FeatureFlagDisable` on
`ServerTool`, `ServerResourceTemplate`, and `ServerPrompt` with `FeatureRule`.
`FeatureFlagChecker` and `ToolDependencies.IsFeatureEnabled` continue to accept
string flag names.

Rules are evaluated lazily after request narrowing and static availability
filters. Normal Go short-circuiting avoids checks that cannot affect the result,
while one request-owned memo ensures each flag actually reached is resolved at
most once across tools, resources, prompts, and `deps.IsFeatureEnabled`.
Unavailable named tool calls skip rule evaluation but remain registered so the
handler can return the specific client-availability error.

Feature predicates are pure and may depend only on their resolver. Construction
validates every combination of up to 16 declared flags, so an undeclared lookup
fails immediately even when ordinary evaluation would short-circuit that
branch.

The inventory's string-based checker owns request feature state. Once installed,
that state is authoritative; a checker stored on tool dependencies is used only
as a fallback when handlers are invoked directly without request state.
Feature checkers must not call `ResolveFeature`; nested resolution fails the
owning check closed.

---

## Tools affected by each flag

The list below is regenerated by comparing the default tool surface with each
user-controllable flag enabled individually. Complex multi-flag rules may
require separate documentation. Flags that only affect runtime behavior (such
as output formatting) won't appear here.

<!-- START AUTOMATED FEATURE FLAG TOOLS -->

### `issues_granular`

- **add_issue_comment_reaction** - Add Reaction to Issue or Pull Request Comment
  - **OAuth Challenge Scopes**: `repo`
  - `comment_id`: The issue or pull request comment ID (number, required)
  - `content`: The emoji reaction type (string, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `repo`: Repository name (string, required)

- **add_issue_reaction** - Add Reaction to Issue or Pull Request
  - **OAuth Challenge Scopes**: `repo`
  - `content`: The emoji reaction type (string, required)
  - `issue_number`: The issue number (number, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `repo`: Repository name (string, required)

- **add_sub_issue** - Add Sub-Issue
  - **OAuth Challenge Scopes**: `repo`
  - `issue_number`: The parent issue number (number, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `replace_parent`: If true, reparent the sub-issue if it already has a parent (boolean, optional)
  - `repo`: Repository name (string, required)
  - `sub_issue_id`: The ID of the sub-issue to add. ID is not the same as issue number (number, required)

- **create_issue** - Create Issue
  - **OAuth Challenge Scopes**: `repo`
  - `body`: Issue body content (optional) (string, optional)
  - `owner`: Repository owner (username or organization) (string, required)
  - `parent_issue_number`: Issue number of the parent issue. The new issue is created and attached to this parent in the same operation. (number, optional)
  - `parent_owner`: Repository owner of the parent issue. Must be provided with parent_repo. Omit both to use owner and repo. Only used when parent_issue_number is provided. (string, optional)
  - `parent_repo`: Repository name of the parent issue. Must be provided with parent_owner. Omit both to use owner and repo. Only used when parent_issue_number is provided. (string, optional)
  - `repo`: Repository name (string, required)
  - `status`: Initial planning status (create only). Only open statuses are supported. Draft and Backlog are backlog; Todo is planned; In progress and In review are started. Omit to use the default status, Backlog. (string, optional)
  - `title`: Issue title (string, required)

- **hide_issue_comment** - Hide Issue Comment
  - **OAuth Challenge Scopes**: `repo`
  - `classifier`: The reason for hiding the comment (string, required)
  - `comment_id`: The numeric ID of the issue or pull request conversation comment (number, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `repo`: Repository name (string, required)

- **remove_issue_comment_reaction** - Remove Reaction from Issue or Pull Request Comment
  - **OAuth Challenge Scopes**: `repo`
  - `comment_id`: The issue or pull request comment ID (number, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `reaction_id`: The reaction ID to remove (number, required)
  - `repo`: Repository name (string, required)

- **remove_issue_reaction** - Remove Reaction from Issue or Pull Request
  - **OAuth Challenge Scopes**: `repo`
  - `issue_number`: The issue number (number, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `reaction_id`: The reaction ID to remove (number, required)
  - `repo`: Repository name (string, required)

- **remove_sub_issue** - Remove Sub-Issue
  - **OAuth Challenge Scopes**: `repo`
  - `issue_number`: The parent issue number (number, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `repo`: Repository name (string, required)
  - `sub_issue_id`: The ID of the sub-issue to remove. ID is not the same as issue number (number, required)

- **reprioritize_sub_issue** - Reprioritize Sub-Issue
  - **OAuth Challenge Scopes**: `repo`
  - `after_id`: The ID of the sub-issue to place this after (either after_id OR before_id should be specified) (number, optional)
  - `before_id`: The ID of the sub-issue to place this before (either after_id OR before_id should be specified) (number, optional)
  - `issue_number`: The parent issue number (number, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `repo`: Repository name (string, required)
  - `sub_issue_id`: The ID of the sub-issue to reorder. ID is not the same as issue number (number, required)

- **set_issue_fields** - Set Issue Fields
  - **OAuth Challenge Scopes**: `repo`
  - `fields`: Array of issue field values to set. Each element must have a 'field_id' (string, the GraphQL node ID of the field) and exactly one value field: 'text_value' for text fields, 'number_value' for number fields, 'date_value' (ISO 8601 date string) for date fields, or 'single_select_option_id' (the GraphQL node ID of the option) for single select fields. Set 'delete' to true to remove a field value. (object[], required)
  - `issue_number`: The issue number to update (number, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `repo`: Repository name (string, required)

- **unhide_issue_comment** - Unhide Issue Comment
  - **OAuth Challenge Scopes**: `repo`
  - `comment_id`: The numeric ID of the issue or pull request conversation comment (number, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `repo`: Repository name (string, required)

- **update_issue_assignees** - Update Issue Assignees
  - **OAuth Challenge Scopes**: `repo`
  - `assignees`: GitHub usernames to assign to this issue. ([], required)
  - `issue_number`: The issue number to update (number, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `repo`: Repository name (string, required)

- **update_issue_body** - Update Issue Body
  - **OAuth Challenge Scopes**: `repo`
  - `body`: The new body content for the issue (string, required)
  - `issue_number`: The issue number to update (number, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `repo`: Repository name (string, required)

- **update_issue_labels** - Update Issue Labels
  - **OAuth Challenge Scopes**: `repo`
  - `issue_number`: The issue number to update (number, required)
  - `labels`: Labels to apply to this issue. ([], required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `repo`: Repository name (string, required)

- **update_issue_milestone** - Update Issue Milestone
  - **OAuth Challenge Scopes**: `repo`
  - `issue_number`: The issue number to update (number, required)
  - `milestone`: The milestone number to set on the issue (integer, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `repo`: Repository name (string, required)

- **update_issue_state** - Update Issue State
  - **OAuth Challenge Scopes**: `repo`
  - `confidence`: How confident you are in this choice. Use 'HIGH' for clear signal or explicit user request, 'MEDIUM' for reasonable inference with some ambiguity, 'LOW' for best guess with limited signal. (string, optional)
  - `duplicate_of`: The issue number of the canonical issue this issue duplicates. Only valid when state_reason is 'duplicate'. Required when is_suggestion is true and state_reason is 'duplicate'. The issue number is resolved to a database ID before being sent to the API. (number, optional)
  - `is_suggestion`: If true, this state change is sent to the API as a suggestion (suggest:true) rather than an applied change. Whether the change is applied or recorded as a proposal is determined by the API. (boolean, optional)
  - `issue_number`: The issue number to update (number, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `rationale`: One concise sentence explaining what specifically about the issue led you to choose this state. State the concrete signal (e.g. 'The reported crash is fixed in v2.1' → completed). (string, optional)
  - `repo`: Repository name (string, required)
  - `state`: The new state for the issue (string, required)
  - `state_reason`: The reason for the state change (only for closed state) (string, optional)

- **update_issue_title** - Update Issue Title
  - **OAuth Challenge Scopes**: `repo`
  - `issue_number`: The issue number to update (number, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `repo`: Repository name (string, required)
  - `title`: The new title for the issue (string, required)

- **update_issue_type** - Update Issue Type
  - **OAuth Challenge Scopes**: `repo`
  - `confidence`: How confident you are in this choice. Use 'HIGH' for clear signal or explicit user request, 'MEDIUM' for reasonable inference with some ambiguity, 'LOW' for best guess with limited signal. (string, optional)
  - `is_suggestion`: If true, this issue type change is sent to the API as a suggestion (suggest:true) rather than an applied value. Whether the type is applied or recorded as a proposal is determined by the API. (boolean, optional)
  - `issue_number`: The issue number to update (number, required)
  - `issue_type`: The issue type to set, or null to remove the current type (string | null, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `rationale`: One concise sentence explaining what specifically about the issue led you to choose this type. State the concrete signal (e.g. 'Reports a crash when saving' → bug, 'Asks for dark mode support' → feature). (string, optional)
  - `repo`: Repository name (string, required)

### `pull_requests_granular`

- **add_pull_request_review_comment** - Add Pull Request Review Comment
  - **OAuth Challenge Scopes**: `repo`
  - `body`: The comment body (string, required)
  - `line`: The line number in the diff to comment on (optional) (number, optional)
  - `owner`: Repository owner (username or organization) (string, required)
  - `path`: The relative path of the file to comment on (string, required)
  - `pullNumber`: The pull request number (number, required)
  - `repo`: Repository name (string, required)
  - `side`: The side of the diff to comment on (optional) (string, optional)
  - `startLine`: The start line of a multi-line comment (optional) (number, optional)
  - `startSide`: The start side of a multi-line comment (optional) (string, optional)
  - `subjectType`: The subject type of the comment (string, required)

- **add_pull_request_review_comment_reaction** - Add Pull Request Review Comment Reaction
  - **OAuth Challenge Scopes**: `repo`
  - `comment_id`: The numeric pull request review comment ID. Use the number from a #discussion_r... anchor, not the GraphQL thread node ID (PRRT_...). (number, required)
  - `content`: The emoji reaction type (string, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `repo`: Repository name (string, required)

- **create_pull_request_review** - Create Pull Request Review
  - **OAuth Challenge Scopes**: `repo`
  - `body`: The review body text (optional) (string, optional)
  - `commitID`: The SHA of the commit to review (optional, defaults to latest) (string, optional)
  - `event`: The review action to perform. If omitted, creates a pending review. (string, optional)
  - `owner`: Repository owner (username or organization) (string, required)
  - `pullNumber`: The pull request number (number, required)
  - `repo`: Repository name (string, required)

- **delete_pending_pull_request_review** - Delete Pending Pull Request Review
  - **OAuth Challenge Scopes**: `repo`
  - `owner`: Repository owner (username or organization) (string, required)
  - `pullNumber`: The pull request number (number, required)
  - `repo`: Repository name (string, required)

- **enable_pull_request_auto_merge** - Enable Pull Request Auto-Merge
  - **OAuth Challenge Scopes**: `repo`
  - `commit_message`: Extra detail for merge commit (string, optional)
  - `commit_title`: Title for merge commit (string, optional)
  - `expected_head_sha`: The expected SHA of the pull request's HEAD ref (string, optional)
  - `merge_method`: Merge method. Defaults to merge when omitted. (string, optional)
  - `owner`: Repository owner (string, required)
  - `pull_number`: Pull request number (number, required)
  - `repo`: Repository name (string, required)

- **hide_pull_request_review** - Hide Pull Request Review
  - **OAuth Challenge Scopes**: `repo`
  - `classifier`: The reason for hiding the comment (string, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `pullNumber`: The pull request number (number, required)
  - `repo`: Repository name (string, required)
  - `review_id`: The numeric ID of the pull request review (number, required)

- **hide_pull_request_review_comment** - Hide Pull Request Review Comment
  - **OAuth Challenge Scopes**: `repo`
  - `classifier`: The reason for hiding the comment (string, required)
  - `comment_id`: The numeric pull request review comment ID. Use the number from a #discussion_r... anchor, not the GraphQL thread node ID (PRRT_...). (number, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `repo`: Repository name (string, required)

- **remove_pull_request_review_comment_reaction** - Remove Pull Request Review Comment Reaction
  - **OAuth Challenge Scopes**: `repo`
  - `comment_id`: The numeric pull request review comment ID. Use the number from a #discussion_r... anchor, not the GraphQL thread node ID (PRRT_...). (number, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `reaction_id`: The reaction ID to remove (number, required)
  - `repo`: Repository name (string, required)

- **request_pull_request_reviewers** - Request Pull Request Reviewers
  - **OAuth Challenge Scopes**: `repo`
  - `owner`: Repository owner (username or organization) (string, required)
  - `pullNumber`: The pull request number (number, required)
  - `repo`: Repository name (string, required)
  - `reviewers`: GitHub usernames or ORG/team-slug team reviewers to request reviews from (string[], required)

- **resolve_review_thread** - Resolve Review Thread
  - **OAuth Challenge Scopes**: `repo`
  - `resolutionReason`: Optional reason for resolving a Copilot code review thread: addressed, wont-fix, or invalid. (string, optional)
  - `threadID`: The node ID of the review thread to resolve (e.g., PRRT_kwDOxxx) (string, required)

- **submit_pending_pull_request_review** - Submit Pending Pull Request Review
  - **OAuth Challenge Scopes**: `repo`
  - `body`: The review body text (optional) (string, optional)
  - `event`: The review action to perform (string, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `pullNumber`: The pull request number (number, required)
  - `repo`: Repository name (string, required)

- **unhide_pull_request_review** - Unhide Pull Request Review
  - **OAuth Challenge Scopes**: `repo`
  - `owner`: Repository owner (username or organization) (string, required)
  - `pullNumber`: The pull request number (number, required)
  - `repo`: Repository name (string, required)
  - `review_id`: The numeric ID of the pull request review (number, required)

- **unhide_pull_request_review_comment** - Unhide Pull Request Review Comment
  - **OAuth Challenge Scopes**: `repo`
  - `comment_id`: The numeric pull request review comment ID. Use the number from a #discussion_r... anchor, not the GraphQL thread node ID (PRRT_...). (number, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `repo`: Repository name (string, required)

- **unresolve_review_thread** - Unresolve Review Thread
  - **OAuth Challenge Scopes**: `repo`
  - `threadID`: The node ID of the review thread to unresolve (e.g., PRRT_kwDOxxx) (string, required)

- **update_pull_request_body** - Update Pull Request Body
  - **OAuth Challenge Scopes**: `repo`
  - `body`: The new body content for the pull request (string, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `pullNumber`: The pull request number (number, required)
  - `repo`: Repository name (string, required)

- **update_pull_request_draft_state** - Update Pull Request Draft State
  - **OAuth Challenge Scopes**: `repo`
  - `draft`: Set to true to convert to draft, false to mark as ready for review (boolean, required)
  - `owner`: Repository owner (username or organization) (string, required)
  - `pullNumber`: The pull request number (number, required)
  - `repo`: Repository name (string, required)

- **update_pull_request_state** - Update Pull Request State
  - **OAuth Challenge Scopes**: `repo`
  - `owner`: Repository owner (username or organization) (string, required)
  - `pullNumber`: The pull request number (number, required)
  - `repo`: Repository name (string, required)
  - `state`: The new state for the pull request (string, required)

- **update_pull_request_title** - Update Pull Request Title
  - **OAuth Challenge Scopes**: `repo`
  - `owner`: Repository owner (username or organization) (string, required)
  - `pullNumber`: The pull request number (number, required)
  - `repo`: Repository name (string, required)
  - `title`: The new title for the pull request (string, required)

### `issue_dependencies`

- **issue_dependency_read** - Read issue dependencies
  - **OAuth Challenge Scopes**: `repo`
  - `issue_number`: The number of the issue (number, required)
  - `method`: The read operation to perform on a single issue's dependencies.
    Options are:
    1. get_blocked_by - List the issues that block this issue (this issue is blocked by them).
    2. get_blocking - List the issues that this issue blocks.
     (string, required)
  - `owner`: The owner of the repository (string, required)
  - `page`: Page number for pagination (min 1) (number, optional)
  - `perPage`: Results per page for pagination (min 1, max 100) (number, optional)
  - `repo`: The name of the repository (string, required)

- **issue_dependency_write** - Change issue dependency
  - **OAuth Challenge Scopes**: `repo`
  - `issue_number`: The number of the subject issue (number, required)
  - `method`: The action to perform.
    Options are:
    - 'add' - create the dependency relationship.
    - 'remove' - delete the dependency relationship. (string, required)
  - `owner`: The owner of the subject issue's repository (string, required)
  - `related_issue_number`: The number of the related issue to link or unlink (number, required)
  - `related_owner`: The owner of the related issue's repository. Defaults to 'owner' when omitted. (string, optional)
  - `related_repo`: The name of the related issue's repository. Defaults to 'repo' when omitted. (string, optional)
  - `repo`: The name of the subject issue's repository (string, required)
  - `type`: The relationship direction relative to the subject issue.
    Options are:
    - 'blocked_by' - the subject issue is blocked by the related issue.
    - 'blocking' - the subject issue blocks the related issue. (string, required)

### `issue_artifacts`

- **issue_artifact_read** - Read issue artifacts
  - **OAuth Challenge Scopes**: `repo`
  - `artifact_number`: Required for get: positive issue-scoped artifact number, not its global ID (integer, optional)
  - `issue_number`: Positive issue number (integer, required)
  - `method`:  (string, required)
  - `owner`: Repository owner (string, required)
  - `page`: For list only: page number, starting at 1 (default 1) (integer, optional)
  - `perPage`: For list only: results per page, from 1 to 100 (default 30) (integer, optional)
  - `repo`: Repository name (string, required)
  - `type`:  (string, optional)

- **issue_artifact_write** - Write issue artifacts
  - **OAuth Challenge Scopes**: `repo`
  - `artifact_number`: Required for update and delete: positive issue-scoped artifact number, not its global ID (integer, optional)
  - `body`: Required for create, optional for update: artifact content (HTML source for embedded_html); an empty string clears it (string, optional)
  - `issue_number`: Positive issue number (integer, required)
  - `method`:  (string, required)
  - `name`: Required for create, optional for update: nonempty artifact name (string, optional)
  - `owner`: Repository owner (string, required)
  - `repo`: Repository name (string, required)
  - `type`:  (string, optional)

### `pull_request_artifacts`

- **pull_request_artifact_read** - Read pull request artifacts
  - **OAuth Challenge Scopes**: `repo`
  - `artifact_number`: Positive PR-scoped artifact number; required for get (integer, optional)
  - `commit_oid`: List commit selection: omitted or current for the PR head, all for the newest version regardless of commit, or an explicit commit OID (string, optional)
  - `method`:  (string, required)
  - `owner`: Repository owner (string, required)
  - `page`: Page number, starting at 1 (default 1); pages artifacts for list and retained versions for get (integer, optional)
  - `perPage`: Results per page, from 1 to 100 (default 30); pages artifacts for list and retained versions for get (integer, optional)
  - `pull_number`: Positive pull request number (integer, required)
  - `repo`: Repository name (string, required)

- **pull_request_artifact_write** - Write pull request artifacts
  - **OAuth Challenge Scopes**: `repo`
  - `artifact_number`: Positive PR-scoped artifact number; required for update and delete (integer, optional)
  - `body`: Nonempty artifact content; required for publish, optional for update (string, optional)
  - `commit_oid`: Full commit OID to associate with the written version; optional for publish and update. Update keeps the previous association when omitted (string, optional)
  - `method`:  (string, required)
  - `name`: Exact artifact name for publish; mutually exclusive with name_key. Do not copy sanitized display names from read results (string, optional)
  - `name_key`: Lossless name key returned by artifact reads or writes for publish; mutually exclusive with name (string, optional)
  - `owner`: Repository owner (string, required)
  - `pull_number`: Positive pull request number (integer, required)
  - `repo`: Repository name (string, required)
  - `type`: Artifact type for publish: generic or embedded_html; omission defaults to generic (string, optional)

### `agent_automations`

- **add_automation_to_group** - Add Automation to group
  - **OAuth Challenge Scopes**: `repo`
  - `automation_id`: The automation identifier. (string, required)
  - `group_id`: Exact existing Automation group identifier. (string, required)
  - `owner`: Repository owner (string, required)
  - `repo`: Repository name (string, required)

- **create_automation** - Create a repository automation
  - **OAuth Challenge Scopes**: `repo`
  - `continuous_history`: Whether the automation keeps a continuous conversation history. (boolean, optional)
  - `enabled`: Whether the automation is enabled. (boolean, optional)
  - `model`: The model used by the automation. (string, optional)
  - `name`: The name of the automation. (string, required)
  - `owner`: Repository owner (string, required)
  - `prompt`: The prompt used when the automation runs. (string, required)
  - `reasoning_effort`: The reasoning effort used by the automation. (string, optional)
  - `repo`: Repository name (string, required)
  - `require_actor_write_permission`: Whether the triggering actor must have write permission. (boolean, optional)
  - `tools`: The tools enabled for the automation. (string[], optional)
  - `triggers`: Trigger configuration for the automation. (object, optional)
  - `type`: The automation type. (string, optional)

- **create_automation_group** - Create Automation group
  - **OAuth Challenge Scopes**: `repo`
  - `description`: Optional group description. (string, optional)
  - `name`: Explicitly approved group name. (string, required)
  - `owner`: Repository owner (string, required)
  - `repo`: Repository name (string, required)

- **delete_automation** - Delete a repository automation
  - **OAuth Challenge Scopes**: `repo`
  - `automation_id`: The automation identifier. (string, required)
  - `owner`: Repository owner (string, required)
  - `repo`: Repository name (string, required)

- **get_automation** - Get a repository automation
  - **OAuth Challenge Scopes**: `repo`
  - `automation_id`: The automation identifier. (string, required)
  - `owner`: Repository owner (string, required)
  - `repo`: Repository name (string, required)

- **get_automation_group** - Get Automation group
  - **OAuth Challenge Scopes**: `repo`
  - `group_id`: Exact Automation group identifier. (string, required)
  - `owner`: Repository owner (string, required)
  - `repo`: Repository name (string, required)

- **get_automation_revision** - Get an automation revision
  - **OAuth Challenge Scopes**: `repo`
  - `automation_id`: The automation identifier. (string, required)
  - `owner`: Repository owner (string, required)
  - `repo`: Repository name (string, required)
  - `revision_id`: The revision identifier. (string, required)

- **get_automations_configuration_for_repository** - Get repository automation configuration
  - **OAuth Challenge Scopes**: `repo`
  - `owner`: Repository owner (string, required)
  - `repo`: Repository name (string, required)

- **get_copilot_task_status** - Get Copilot task status
  - `task_id`: Exact hyphenated task UUID from an existing task URL or task response id, not an automation_id. (string, required)

- **list_automation_groups** - List Automation groups
  - **OAuth Challenge Scopes**: `repo`
  - `owner`: Repository owner (string, required)
  - `repo`: Repository name (string, required)

- **list_automation_revisions** - List automation revisions
  - **OAuth Challenge Scopes**: `repo`
  - `automation_id`: The automation identifier. (string, required)
  - `cursor`: Opaque pagination cursor. (string, optional)
  - `owner`: Repository owner (string, required)
  - `perPage`: Results per page, from 1 to 100. (integer, optional)
  - `repo`: Repository name (string, required)

- **list_automations** - List repository automations
  - **OAuth Challenge Scopes**: `repo`
  - `owner`: Repository owner (string, required)
  - `page`: Page number, starting at 1. (integer, optional)
  - `perPage`: Results per page, from 1 to 100. (integer, optional)
  - `repo`: Repository name (string, required)
  - `type`: Filter automations by type. (string, optional)

- **list_available_automation_tools** - List available automation tools
  - **OAuth Challenge Scopes**: `repo`
  - `owner`: Repository owner (string, required)
  - `repo`: Repository name (string, required)

- **list_available_automation_triggers** - List available automation triggers
  - **OAuth Challenge Scopes**: `repo`
  - `owner`: Repository owner (string, required)
  - `repo`: Repository name (string, required)

- **remove_automation_from_group** - Remove Automation from group
  - **OAuth Challenge Scopes**: `repo`
  - `automation_id`: The automation identifier. (string, required)
  - `group_id`: Exact existing Automation group identifier. (string, required)
  - `owner`: Repository owner (string, required)
  - `repo`: Repository name (string, required)

- **run_automation** - Run a repository automation
  - **OAuth Challenge Scopes**: `repo`
  - `automation_id`: The automation identifier. (string, required)
  - `context`: Optional context for the automation run, up to 10,000 characters. (string, optional)
  - `event`: The event to trigger. Only manual runs are supported. (string, required)
  - `owner`: Repository owner (string, required)
  - `repo`: Repository name (string, required)

- **update_automation** - Update a repository automation
  - **OAuth Challenge Scopes**: `repo`
  - `automation_id`: The automation identifier. (string, required)
  - `continuous_history`: Whether the automation keeps a continuous conversation history. (boolean, optional)
  - `enabled`: Whether the automation is enabled. (boolean, optional)
  - `model`: The model used by the automation. (string, optional)
  - `name`: The name of the automation. (string, optional)
  - `owner`: Repository owner (string, required)
  - `prompt`: The prompt used when the automation runs. (string, optional)
  - `reasoning_effort`: The reasoning effort used by the automation. (string, optional)
  - `repo`: Repository name (string, required)
  - `require_actor_write_permission`: Whether the triggering actor must have write permission. (boolean, optional)
  - `tools`: The tools enabled for the automation. (string[], optional)
  - `triggers`: Trigger configuration for the automation. (object, optional)

### `duplicate_detection`

- **find_duplicate** - Find duplicate issues
  - **OAuth Challenge Scopes**: `repo`
  - `confidence_threshold`: Minimum similarity threshold a candidate must meet to be returned; higher values are stricter. When omitted, the API's high-precision default is used. The scale is defined by the API, so no client-side bounds are enforced. (number, optional)
  - `issue_number`: The number of the existing issue to find duplicates for (number, required)
  - `owner`: The owner of the repository (string, required)
  - `page`: Page number for pagination (min 0). Zero is forwarded for the GitHub API default. (number, optional)
  - `perPage`: Results per page for pagination (min 0, max 100). Zero is forwarded for the GitHub API default. (number, optional)
  - `repo`: The name of the repository (string, required)

<!-- END AUTOMATED FEATURE FLAG TOOLS -->
