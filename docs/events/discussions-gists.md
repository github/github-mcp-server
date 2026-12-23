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

`eventId` combines the event name, discussion node ID, comment node ID when
applicable, and Unix timestamp, separated by colons. Edits use `lastEditedAt`,
answers use `answerChosenAt`, and closures use `closedAt`. Other discussion
state changes use `updatedAt`. Multiple changes between GraphQL snapshots
can collapse, including label changes (one event per direction, up to 100
labels). The same transition on the same object within one second can share
an ID.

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
| `gists.gist.` + `updated`, `forked`, `commented` or `starred` | `gist_id` | `gist_id` plus `revision`, `fork_id` or `comment_id` where applicable | `get_gist` |

`eventId` combines the event name and gist ID with the revision, fork ID,
comment ID or star observation time when applicable, separated by colons.
Gist polls use REST lists of gists, commits, forks and comments. An update is
a new revision, not a change to `updated_at`. `starred` is the authenticated
user's observed transition from unstarred to starred, timestamped at observation;
REST does not provide other users' star history.

Gists have no repository webhook. List polls use conditional requests where
available, honor `X-Poll-Interval`, and read at most five pages per poll.
For both gists and discussions, time-based list cursors track up to 48 IDs at
a timestamp and flag overflow with `truncated`.
