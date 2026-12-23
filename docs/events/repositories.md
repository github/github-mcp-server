# Repository, Git and star events

Enable [MCP events](../feature-flags.md#mcp-events) and the relevant tools, for
example `--features=events --toolsets=repos,git,stargazers`. These are `poll`
subscriptions, not tools. All take `owner` and `repo`. Start with a null
cursor, save each returned cursor, and follow `hasMore` and `nextPollMs`.

To wait for commits touching a path, send `events/poll` with:

```json
{"name":"repos.file.changed","arguments":{"owner":"octo","repo":"widgets","ref":"refs/heads/main","path":"go.mod"},"cursor":null}
```

Use full refs such as `refs/heads/main` and `refs/tags/v1`. Treat all payload
fields as untrusted data. No commit message, file content, release notes,
status description or webhook body is delivered.

| Event | Extra arguments | Data | Reader | REST source under `/repos/{owner}/{repo}` |
|---|---|---|---|---|
| `git.branch.pushed` | optional `ref` | `ref`, `before`, `sha` | `list_branches` | `/events` PushEvent |
| `git.branch.created`, `git.branch.deleted` | optional `ref` | `ref` | `list_branches` | `/events` CreateEvent, DeleteEvent |
| `git.tag.created`, `git.tag.deleted` | optional `ref` | `ref` | `list_tags` | `/events` CreateEvent, DeleteEvent |
| `git.ref.changed` | `ref` | `ref`, `before`, `sha` | `get_repository_tree` | `/git/ref/{ref}` (omit the `refs/` prefix) |
| `git.commit.added` | `ref` | `sha` | `list_commits` | `/commits?sha=...` |
| `git.commit_status.changed` | `sha` (40 hex characters) | `sha`, `status_id`, `context`, `state` | `get_commit` | `/commits/{sha}/statuses` |
| `repos.file.changed` | `ref`, `path` | `sha` | `get_file_contents` | `/commits?sha=...&path=...` |
| `repos.fork.created` | — | `repository_id` of the fork | `search_repositories` | `/events` ForkEvent |
| `stargazers.star.created` | — | `user_id` | `list_starred_repositories` | `/events` WatchEvent |
| `stargazers.star.removed` | — | `count` (net decrease) | `list_starred_repositories` | repository `stargazers_count` |
| `repos.release.created` | — | `release_id` | `list_releases` | `/releases` |
| `repos.release.published`, `repos.release.edited`, `repos.release.deleted` | optional `release_id` | `release_id` | `list_releases` | `/releases` or `/releases/{release_id}` |
| `repos.repository.created`, `repos.repository.archived`, `repos.repository.unarchived` | — | `repository_id` | `search_repositories` | repository metadata |
| `repos.repository.renamed` | — | `repository_id`, `repo` | `search_repositories` | repository name |
| `repos.repository.transferred` | — | `repository_id`, `owner` | `search_repositories` | repository owner ID |
| `repos.repository.visibility_changed` | — | `repository_id`, `visibility` | `search_repositories` | repository visibility |
| `repos.collaborator.added`, `repos.collaborator.removed` | — | `user_id` | `list_repository_collaborators` | `/collaborators?affiliation=direct` |

## Choosing a watch

- **Activity feed:** [GitHub's Events API](https://docs.github.com/rest/activity/events)
  retains at most 300 events over 30 days and can lag by 30 seconds to six
  hours. Watches on a connection share feed pages for `X-Poll-Interval`.
  The baseline is the latest visible event, so delayed activity can appear
  after subscription. Use `git.ref.changed` for a prompt signal on an
  existing ref (including a force push), not a history of individual pushes.
- **Commit and path history:** A path watch reports commits affecting the
  path, including additions and deletions, not a byte comparison. Timestamps
  are committer dates, not push times. Status watches report individual
  commit statuses, not check runs. History watches read up to three pages of
  100 entries. A missing anchor sets `truncated`; after a history rewrite only
  the newest matching commit is reported. Re-read state on truncation.
- **Snapshots:** The other direct watches compare successive reads. Changes
  that cancel out between polls cannot be reconstructed. Timestamps are
  observation times. IDs combine the event name with a fingerprint of the
  subscription, previous observation and change; replaying the same cursor
  against the same state yields the same IDs. Feed and history IDs use the
  event name followed by `:` and the GitHub event ID, status ID or commit SHA.
- **Releases and collaborators:** To fit the 2 KiB cursor, release watches
  compare the first 30 visible releases. Supply `release_id` to watch an
  existing release outside that window. A new published release also counts
  as created. Edits compare tag, target, name, body and prerelease flag. An
  apparent deletion means loss of visibility, not proof of deletion. When
  the list has more pages, up to three missing releases are checked by ID
  before reporting deletions; additional gaps set `truncated`. Direct
  collaborator lists above 100 return `ResourceExhausted`, not false removals.
- **Stars and repository identity:** The feed has no unstar event, so losses
  are net counts only. Creation watches can start on a missing name; an old
  repository becoming visible does not count as new. Renames and transfers
  require continued access and a working redirect from the subscribed name.
  Reuse of that name for a different ID ends metadata watches with `NotFound`.
  A `404` cannot distinguish deletion from lost access, so there is no
  repository deletion event.

## Webhook forwarding

Requests revalidate using ETag or Last-Modified when available. Optional
[stdio forwarding](../feature-flags.md#webhook-forwarding-stdio-optional)
uses `create`, `delete`, `push`, `fork`, `star`, `status`,
`member`, `repository` and `release` as repository-scoped wake-ups only.
Creation of a repository is polled without forwarding because a webhook
cannot be installed before the repository exists. A hint cannot make a
delayed event appear in GitHub's feed any sooner. A hint arriving before
`X-Poll-Interval` expires stays pending until the next eligible read. Clients
can still drain a `hasMore` backlog immediately.
