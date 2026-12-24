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
comment node ID. Comment and creation events add the Unix second of the
activity. A state change (`edited` through `transferred`) instead adds a hash
of the relevant before/after state and a transition sequence carried in the
cursor, so two changes in one second, such as an answer replaced within that
second, stay distinct, and replay from the same cursor repeats the ID. Its
timestamp is `lastEditedAt`, `answerChosenAt` or `closedAt` where GitHub
records one, and otherwise `updatedAt`. Multiple changes between GraphQL
snapshots can collapse, including label changes (one event per direction, up
to 100 labels). `get_discussion` returns the discussion's `locked` state and
the names of its first 100 labels.

Creation watches the newest 100 discussions. Comment polls inspect the last
100 top-level comments and the last 100 replies per thread. `truncated` warns
when this window may miss activity: always when top-level comments are
omitted, and for new comments when a thread's omitted replies may be as new as
the cursor. Edits and deletions can touch any omitted reply. Only comments
retained with a `deletedAt` timestamp (deleted parents with replies) report
deletion. Disappearing discussions, comments and replies are not proof of
deletion: access can change. `get_discussion_comments` returns the first 100
replies per thread, so a reply an event names beyond those cannot be read
with it. Activity cursors start at the subscription's first poll, so older
activity that later enters a window is not reported.
Every discussion poll reads by the subscribed repository and number.
`transferred` is reported when that lookup finds the same discussion node in
a different repository; the number is the original one. A move that the
lookup no longer resolves ends the subscription as not found. Cursors hold
only fingerprints of related node IDs (repository, category, answer and
labels), never the IDs.

With [webhook forwarding](../feature-flags.md#webhook-forwarding-stdio-optional),
a `discussion` creation wakes the repository's creation poll. Other `discussion`
actions wake state polls for that number, and `discussion_comment` wakes its
comment polls. Deliveries are hints only; GraphQL supplies every occurrence.

## Gists

| Event | Subscription arguments | Occurrence `data` | Needs tool |
|-------|------------------------|-------------------|------------|
| `gists.gist.created` | optional `username` (default: authenticated user) | `gist_id` | `list_gists` |
| `gists.gist.updated` | `gist_id` | `gist_id`, `revision` | `list_gist_commits` |
| `gists.gist.forked` | `gist_id` | `gist_id`, `fork_id` | `list_gist_forks` |
| `gists.gist.commented` | `gist_id` | `gist_id`, `comment_id` | `list_gist_comments` |
| `gists.gist.starred` | `gist_id` | `gist_id` | `list_starred_gists` (`stargazers` toolset) |

`eventId` combines the event name and gist ID with the revision, fork ID,
comment ID or cursor's star sequence when applicable, separated by colons.
Gist polls use REST lists of gists, commits, forks and comments. An update is
a new revision, not a change to `updated_at`. Each batch is oldest first,
but the cursor follows revision order even if commit dates run backwards.
`starred` is the authenticated user's observed transition from unstarred
to starred, timestamped locally at observation. It reads
`GET /gists/{gist_id}/star` alone, whose 404 an unstarred and an inaccessible
gist share, so an inaccessible gist counts as unstarred. It is gated by
`list_starred_gists` because `get_gist` does not expose the caller's stars.
Each other gist event is gated by the tool that lists the same revisions,
forks or comments, so an occurrence can be re-read. REST does not provide
other users' star history.
Deduplicate observed transitions within a cursor history, not across
independently started subscriptions.

Gists have no repository webhook. List polls use conditional requests where
available, honor `X-Poll-Interval`, and read at most five pages per poll. A
comment or fork page holding a full 100 rows is re-read unconditionally, since
a `304` for it carries no `Link` header and would hide a new next page. While
`X-Poll-Interval` is in force, a backlog that needs another request is reported
with `hasMore: false` and that interval.
For both gists and discussions, time-based list cursors track up to 48 IDs at
a timestamp and flag overflow with `truncated`. Comment and fork polls do not
step back over rows tied at an overflowed second, so a backlog keeps draining
forward.
