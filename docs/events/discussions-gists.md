# Discussion and gist events

These events use the `events` feature flag and poll delivery only. See
[MCP events](../feature-flags.md#mcp-events) for configuration, reader
permissions and cursor handling. Payloads contain identifiers, not titles,
comment text, gist files or actors.

## Discussions

| Event | Subscription arguments | Occurrence `data` | Needs tool |
|-------|------------------------|-------------------|------------|
| `discussions.discussion.created` | `owner`, `repo` | `discussion_number`, `discussion_id` | `list_discussions` |
| `discussions.discussion.` + `edited`, `answered`, `unanswered`, `closed`, `reopened`, `category_changed`, `labeled`, `unlabeled`, `locked`, `unlocked` or `transferred` | `owner`, `repo`, `discussion_number` | `discussion_number`, `discussion_id` | `get_discussion` |
| `discussions.comment.` + `created`, `edited` or `deleted` | `owner`, `repo`, `discussion_number` | `discussion_number`, `discussion_id`, `comment_id` | `get_discussion_comments` |

To wait for a new comment or reply:

```json
{"name":"discussions.comment.created","arguments":{"owner":"octo","repo":"widgets","discussion_number":42},"cursor":null}
```

`eventId` includes the event name, discussion node ID and, for comments,
comment node ID. Timestamped events use the Unix second of the event:
edits use `lastEditedAt`, answers use `answerChosenAt`, and closures use
`closedAt`. Repeated edits in the same second can share an ID. For changes
without a dedicated timestamp, `updatedAt` supplies the time but not the
identity. The ID uses the relevant before/after state and a sequence carried
in the cursor, so replay after an unrelated edit preserves the ID. Multiple
changes between GraphQL snapshots can collapse, including label changes
(one event per direction, up to 100 labels).

Creation watches the newest 100 discussions. Comment polls inspect the last
100 top-level comments and the last 100 replies per thread. `truncated` warns
when this window may miss activity. Only comments retained with a `deletedAt`
timestamp (deleted parents with replies) report deletion. Disappearing
discussions, comments and replies are not proof of deletion: access can change.
`transferred` requires the same readable discussion node in a different
repository; the number is the original one.

With [webhook forwarding](../feature-flags.md#webhook-forwarding-stdio-optional),
a `discussion` creation wakes the repository's creation poll. Other `discussion`
actions wake state polls for that number, and `discussion_comment` wakes its
comment polls. Deliveries are hints only; GraphQL supplies every occurrence.

## Gists

| Event | Subscription arguments | Occurrence `data` | Needs tool |
|-------|------------------------|-------------------|------------|
| `gists.gist.created` | optional `username` (default: authenticated user) | `gist_id` | `list_gists` |
| `gists.gist.` + `updated`, `forked` or `commented` | `gist_id` | `gist_id` plus `revision`, `fork_id` or `comment_id` | `get_gist` |
| `gists.gist.starred` | `gist_id` | `gist_id` | `list_starred_gists` (`stargazers` toolset) |

`eventId` combines the event name and gist ID with the revision, fork ID,
comment ID or cursor's star sequence when applicable, separated by colons.
Gist polls use REST lists of gists, commits, forks and comments. An update is
a new revision, not a change to `updated_at`. Each batch is oldest first,
but the cursor follows revision order even if commit dates run backwards.
`starred` is the authenticated user's observed transition from unstarred
to starred, timestamped locally at observation. It reads
`GET /gists/{gist_id}/star`, confirming visibility before recording a 404 as
unstarred, and is gated by `list_starred_gists` because `get_gist` does not
expose the caller's stars. REST does not provide other users' star history.
Deduplicate observed transitions within a cursor history, not across
independently started subscriptions.

Gists have no repository webhook. List polls use conditional requests where
available, honor `X-Poll-Interval`, and read at most five pages per poll.
For both gists and discussions, time-based list cursors track up to 48 IDs at
a timestamp and flag overflow with `truncated`.
