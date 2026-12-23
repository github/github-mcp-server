# Issues events

These events are served with the `events` feature flag. See [MCP
events](../feature-flags.md#mcp-events) for how to enable them, how polling
works, and how events are gated.

The `issues` and `labels` toolsets offer two events. Both are read by polling
the REST API with conditional requests; with [webhook
forwarding](../feature-flags.md#webhook-forwarding-stdio-optional) a webhook
only wakes a poll early.

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool |
|-------|------------------------|-------------------|-----------|------------|
| `issues.lifecycle.changed` | `owner`, `repo` (both `x-mcp-header`), optional `issue_number` | `owner`, `repo`, `issue_number`, `issue_id`, `action` (see below), plus the fields the action describes | decimal GitHub issue event ID, or a derived ID | `issue_read` |
| `labels.lifecycle.changed` | `owner`, `repo` (both `x-mcp-header`) | `owner`, `repo`, `action` (`created`, `edited`, `deleted`), plus the label's fields | derived | `list_label` |

```json
{"name":"issues.lifecycle.changed","arguments":{"owner":"octo","repo":"widgets","issue_number":42},"cursor":null,"maxEvents":50}
```

Without `issue_number`, `issues.lifecycle.changed` reports every issue in the
repository; with it, one issue. Every transition is its own occurrence, so
repeated closes and reopens are never collapsed. Pull requests share the issue
number space but are never reported: subscribing to one fails with `NotFound`,
and repository-wide feeds drop them. Payloads carry identifiers and the names a
consumer filters on (labels, issue types, statuses, milestones), never titles,
bodies, label descriptions or actors.

Issue events are withheld in lockdown mode, where `issue_read` restricts what
it returns, so a locked down connection never receives issue data a normal read
would withhold.

## Compatibility

`issues.lifecycle.changed` extends its first version without changing what that
version reported. `issue_number` was required and is now optional; the
`issue_number`, `action`, `label` and `assignee_id` payload fields, the event
IDs of the actions it already reported and the cursors it issued all keep
working. Its arguments and payload schema match the ones the hosted GitHub MCP
server publishes for the same event (`owner`, `repo`, `issue_id`, `action`,
`state_reason`, `label`, `assignee_id`, `comment_id`, `issue_type`,
`issue_type_id`, `field_id`, `operation`, `status`, `status_id`,
`previous_status`, `previous_status_id`, `category`, `related_issue_number` and
`related_issue_id`), and extend it with more actions and with `milestone`,
`lock_reason`, `previous_issue_type`, `previous_issue_type_id` and `changes`.
`related_issue_number` is set only when the other issue is in the same
repository, as the caller was checked for access to this one.

## `issues.lifecycle.changed`

| `action` | Source | `eventId` | Scope |
|----------|--------|-----------|-------|
| `opened` | `GET /repos/{o}/{r}/issues`, newest first | `issue-opened:<issue_id>` | repository |
| `closed`, `reopened` | issue events (`state_reason` from the event, else the issue's) | event ID | both |
| `labeled`, `unlabeled` | issue events (`label`) | event ID | both |
| `assigned`, `unassigned` | issue events (`assignee_id`) | event ID | both |
| `milestoned`, `demilestoned` | issue events (`milestone`) | event ID | both |
| `locked`, `unlocked` | issue events (`lock_reason`) | event ID | both |
| `pinned`, `unpinned` | issue events | event ID | both |
| `marked_as_duplicate`, `unmarked_as_duplicate` | issue events | event ID | both |
| `converted_to_discussion` | issue events | event ID | both |
| `typed`, `untyped` | issue events `issue_type_added`, `issue_type_changed`, `issue_type_removed` (`issue_type`, `previous_issue_type`) | event ID | both |
| `transferred_in` | issue event `transferred` | event ID | both |
| `sub_issue_added`, `sub_issue_removed` | issue events (`related_issue_number`) | event ID | both |
| `parent_issue_added`, `parent_issue_removed` | issue events (`related_issue_number`) | event ID | both |
| `blocked_by_added`, `blocked_by_removed`, `blocking_added`, `blocking_removed` | issue events (`related_issue_number`) | event ID | both |
| `commented` | comments updated since the position, created after it | `issue-comment:<comment_id>` | both |
| `comment_edited` | the same list, created before the position | `issue-comment-edited:<comment_id>:<unix time of the edit>` | both |
| `edited` with `changes: ["title"]` | issue event `renamed` | event ID | both |
| `edited` with `changes: ["body"]` | a digest of the issue body, kept in the cursor | `issue-edited:<issue_id>:<time>` | one issue |
| `status_changed` | the issue's native `status` compared with the last one seen | `issue-status:<issue_id>:<status_id>:<time>` | one issue |
| `field_value_changed` | `GET /issues/{n}/issue-field-values` compared with the last values seen (`operation` is `update` or `delete`) | `issue-field:<issue_id>:<field_id>:<digest>:<time>` | one issue |
| `sub_issues_reprioritized` | `GET /issues/{n}/sub_issues` order compared with the last one seen | `sub-issues-reprioritized:<issue_id>:<digest>:<time>` | one issue |
| `transferred_out` | the issue number now resolves to another issue (GitHub redirects it); reported once, after which the subscription is `NotFound` | `issue-transferred-out:<issue_id>` | one issue |

Issue events, comments and the issue list are read newest first or oldest first
as the API serves them and merged by time, so one poll of a busy repository
returns occurrences in the order the changes happened, and `maxEvents` cuts the
batch without losing or repeating anything. Ordinary issue event IDs are
GitHub's own; the other IDs are derived and stable for a given cursor. Event
types that are not part of the lifecycle (subscriptions, mentions,
cross-references, project changes, Copilot work) are consumed without being
reported.

### Cost

Every list is read with `If-None-Match` (and `X-Poll-Interval` is honoured when
GitHub sends it), and the entity tags are kept in the cursor, so a poll in which
nothing changed costs no rate limit. An entity tag is kept only while it
describes everything the poll read, so a backlog that spans several pages is
read unconditionally until it has drained. A poll reads a bounded number of pages
(5 of events, 5 of comments, 3 of issues); a longer backlog drains over
successive polls, and when a repository-wide backlog is longer than the budget
the older part is skipped and the poll says `truncated`.

## `labels.lifecycle.changed`

| `action` | Source | `eventId` |
|----------|--------|-----------|
| `created` | label list | `label-created:<label_id>` |
| `edited` (`changes` lists `name`, `color` and `description`; `previous_label` is set on a rename) | label list | `label-edited:<label_id>:<digest before>:<digest after>:<unix time seen>` |
| `deleted` | label list | `label-deleted:<label_id>` |

Labels have no event feed and no timestamps, so changes are found by comparing
the label list (read page by page with entity tags) with a snapshot of it.
The cursor names the snapshot by digest and carries the entity tags; the
snapshot is held by the server process, bounded to 50,000 labels in total.
Consequently:

- Changes are dated when they were seen, and changes between two polls are
  coalesced: a label renamed twice is one `edited`, and one created and deleted
  in between is not seen.
- After a restart, or if the snapshot has been evicted, the next poll cannot say
  what changed and reports `truncated: true` with no events; polling then
  continues from the labels as they are.
- Up to 2,000 labels per repository are watched; a repository with more fails
  with `ResourceExhausted`.

## Webhook forwarding

With [webhook forwarding](../feature-flags.md#webhook-forwarding-stdio-optional),
the repository's hook also subscribes to `issue_comment`, `sub_issues`,
`issue_dependencies` and `label`, besides `issues`. A delivery wakes the poll of
the subscriptions it can affect: the `issues` actions `opened`, `edited`,
`closed`, `reopened`, `labeled`, `unlabeled`, `assigned`, `unassigned`,
`milestoned`, `demilestoned`, `locked`, `unlocked`, `transferred`, `typed`,
`untyped`, `status_changed`, `field_added`, `field_removed`, `pinned` and
`unpinned`; `issue_comment` `created` and `edited` on issues; every
`sub_issues` and `issue_dependencies` delivery, for both issues it names; and
`label` `created`, `edited` and `deleted`. A delivery wakes the subscription of
the issue it names and repository-wide subscriptions of that repository. Other
deliveries, deliveries about pull requests and deliveries that cannot be read
wake nothing. Occurrences always come from the REST pollers.
`sub_issues_reprioritized` has no webhook, so it is seen at the periodic
reconciliation (every 5 minutes) when forwarding covers a subscription.

## Limits and gaps

These are the places where REST cannot report a change reliably, so the event
does not claim to:

- **`related_added`, `related_removed`** (listed in the hosted contract) are not
  produced: no REST issue event reports a related-issue link, and this server
  has no tool that changes them.
- **Body edits, status, field values and sub-issue order** have no event in the
  REST API, so they are found by comparing the issue with what was last seen.
  That works for a subscription to one issue, whose cursor can hold the
  comparison. It cannot work for a whole repository without reading every issue
  on every poll, so repository-wide subscriptions do not report `edited` for
  bodies, `status_changed`, `field_value_changed` or `sub_issues_reprioritized`.
  Edits made between two polls are coalesced into one occurrence.
  `status_id` is omitted when it is 0 (the Draft status).
- **`transferred_out`** is only reported to a subscription to one issue. A
  repository-wide subscription cannot tell a transfer from a deletion. If the
  caller cannot read the issue's new repository, the next poll is `NotFound`.
  `transferred_in` is reported where the new repository is watched.
- **Titles** are reported from the `renamed` issue event; edits to a title that
  predate the subscription are not replayed.
- **`state_reason`** of `closed` is the event's own when it has one, otherwise
  the issue's current reason, which can be stale for a close that is not the
  issue's latest.
- **Comment deletions** and comment reactions are not reported.
- **`opened`** is reported only for repository-wide subscriptions; an issue
  subscription starts from an issue that already exists.
- Derived occurrences (the ones marked with a time above) are dated when they
  were observed, not when the change was made.
- The timeline endpoint is not used: it lists one issue only, oldest first, and
  cannot be filtered by update time, so it cannot serve repository-wide
  subscriptions or find edited comments.
