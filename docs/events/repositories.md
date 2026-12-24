# Repository, Git and star events

Enable [MCP events](../feature-flags.md#mcp-events) and the relevant tools, for
example `--features=events --toolsets=repos,git,stargazers,pull_requests`. These are `poll`
subscriptions, not tools. All take `owner` and `repo`. Start with a null
cursor and save each returned cursor. Over Streamable HTTP, send the event
name in `Mcp-Name` and mirror `owner` and `repo` in the `Mcp-Param-owner`
and `Mcp-Param-repo` headers.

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
| `git.commit.added` | `ref` | `sha` | `list_commits` | `/commits?sha=...`, `/compare/{base}...{head}` |
| `git.commit_status.changed` | `sha` (40 hex characters) | `sha`, `status_id`, `context`, `state` | `pull_request_read` (`get_status`) | `/commits/{sha}/statuses` |
| `repos.file.changed` | `ref`, `path` | `sha` | `get_file_contents` | Same comparison, filtered by `/commits?sha={head}&path=...` |
| `repos.fork.created` | — | `repository_id` of the fork | `search_repositories` | `/events` ForkEvent |
| `stargazers.star.created` | — | `count` (one per star, no user ID) | `list_starred_repositories` | `/events` WatchEvent |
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
  hours. Watches on the same fixed-token client share the first feed page
  for `X-Poll-Interval`. Later pages and clients with a token provider
  always go back to GitHub. A missing feed anchor sets `truncated`.
  The baseline is the latest visible event, so delayed activity can appear
  after subscription. Use `git.ref.changed` for a prompt signal on an
  existing ref (including a force push), not a history of individual pushes.
- **Commit and path history:** Comparing successive ref tips includes newly
  reachable side-branch commits after a merge. Path watches report only
  commits also listed in GitHub's path history at the new tip, not byte
  differences. Both tips stay fixed while draining a batch. Timestamps are
  committer dates, not push times. Status watches report individual commit
  statuses, not check runs. Each history or comparison reads at most three
  pages of 100 entries. A page limit, missing status anchor or history
  rewrite sets `truncated`; if GitHub cannot find a comparison, the watch
  resumes at the new tip. Re-read state on truncation.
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
  repository becoming visible does not count as new. Creation must be later
  than the previous observation, not in the same second. Renames and transfers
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
delayed event appear in GitHub's feed any sooner. When GitHub supplies
`X-Poll-Interval`, forwarding checks the feed again once the interval
passes, even without another hint. When `hasMore` is true, poll again
immediately, for example to drain a cached first page. If resuming requires
another request to GitHub and an upstream interval applies, `hasMore` is
false. Wait `nextPollMs` before polling with the saved cursor.
