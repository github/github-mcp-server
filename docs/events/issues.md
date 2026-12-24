# Issues events

Served with the `events` feature flag; see [MCP events](../feature-flags.md#mcp-events).
The `issues` and `labels` toolsets offer two events.

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool |
|-------|------------------------|-------------------|-----------|------------|
| `issues.lifecycle.changed` | `owner`, `repo`, optional `issue_number` | `owner`, `repo`, `issue_number`, `issue_id`, `action` (see below), plus the fields the action describes | decimal GitHub issue event ID, or a derived ID | `issue_read` |
| `labels.lifecycle.changed` | `owner`, `repo` | `owner`, `repo`, `action` (`created`, `edited`, `deleted`), plus the label's fields | derived | `list_label` |

Without `issue_number`, `issues.lifecycle.changed` reports every issue in the
repository, and also needs `list_issues`; with it, one issue. Every transition
is its own occurrence, so repeated closes and reopens are never collapsed. Pull
requests share the issue number space but are never reported: subscribing to
one fails with `NotFound`, and repository-wide feeds drop them. Payloads carry
identifiers and the names a consumer filters on (labels, issue types,
statuses, milestones), never titles, bodies, label descriptions or actors.
Issue events are withheld in lockdown mode.

## Compatibility

`issues.lifecycle.changed` extends its first version without changing what that
version reported: `issue_number` was required and is now optional, and the
payload fields, event IDs and cursors of the first version keep working. Its
arguments and payload schema match the hosted GitHub MCP server's for the same
event, extended with more actions and with `milestone`, `lock_reason`,
`previous_issue_type`, `previous_issue_type_id` and `changes`.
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
| `edited` with `changes: ["body"]` | a digest of the issue body, kept in the cursor | `issue-edited:<issue_id>:<revision>` | one issue |
| `status_changed` | the issue's native `status` compared with the last one seen | `issue-status:<issue_id>:<status_id>:<revision>` | one issue |
| `field_value_changed` | `GET /issues/{n}/issue-field-values` compared with the last values seen (`operation` is `update` or `delete`) | `issue-field:<issue_id>:<field_id>:<digest>:<revision>` | one issue |
| `sub_issues_reprioritized` | `GET /issues/{n}/sub_issues` order compared with the last one seen | `sub-issues-reprioritized:<issue_id>:<digest>:<revision>` | one issue |
| `transferred_out` | a redirect of the issue to another repository (see [Limits and gaps](#limits-and-gaps)); reported once, after which the subscription is `NotFound` | `issue-transferred-out:<issue_id>` | one issue |

Ordinary issue event IDs are GitHub's own. The other IDs are derived from the
position the poll resumed from, so polling the same cursor again, for instance
after a lost response, names each occurrence as it did before, while the same
change made again later is a new occurrence. The *revision* in the IDs above is
a counter kept in the cursor that moves when such a change is reported. Event
types that are not part of the lifecycle (subscriptions, mentions,
cross-references, project changes, Copilot work) are consumed without being
reported.

### Cost

A poll reads at most 5 pages of events, 5 of comments and 3 of issues. When a
repository-wide backlog is longer, the older part is skipped and the poll says
`truncated`. A subscription begins at the newest event of an issue; if that
needs more pages than one poll reads, it begins at the newest event reached,
says `truncated`, and older events from before it may then be reported. When a
repository's comments updated in one second outnumber what a poll reads and
every comment read is already consumed, the rest of that second is skipped and
the poll says `truncated`. If an issue's history has become shorter, so that
the position's page is further from its end than a poll may walk back, the poll
delivers nothing, keeps the position and the page it reached, and says it has
more, so the next poll goes on from there at once; only when the history, once
reached, begins after the last event consumed is the poll `truncated`. In a
repository-wide subscription each comment costs one read to tell an issue from
a pull request (remembered afterwards), and only as many comments are read as a
batch can report.

## `labels.lifecycle.changed`

| `action` | Source | `eventId` |
|----------|--------|-----------|
| `created` | label list | `label-created:<label_id>` |
| `edited` (`changes` lists `name`, `color` and `description`; `previous_label` is set on a rename) | label list | `label-edited:<label_id>:<digest before>:<digest after>:<revision>` |
| `deleted` | label list | `label-deleted:<label_id>` |

Labels have no event feed and no timestamps, so changes are found by comparing
the label list with a snapshot held by the server process (bounded to 50,000
labels in total, evicting the one used least recently). Consequently:

- Changes are dated when they were seen, and changes between two polls are
  coalesced: a label renamed twice is one `edited`, and one created and deleted
  in between is not seen.
- After a restart, or if the snapshot has been evicted, the next poll reports
  `truncated: true` with no events and continues from the labels as they are.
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
wake nothing. `sub_issues_reprioritized` has no webhook, so it is seen at the
periodic reconciliation (every 5 minutes) when forwarding covers a
subscription.

## Limits and gaps

- **`related_added`, `related_removed`** (listed in the hosted contract) are not
  produced: no REST issue event reports a related-issue link, and this server
  has no tool that changes them.
- **Body edits, status, field values and sub-issue order** have no REST event,
  so they are found by comparing the issue with what was last seen, which only
  a subscription to one issue can do. Repository-wide subscriptions do not
  report `edited` for bodies, `status_changed`, `field_value_changed` or
  `sub_issues_reprioritized`. Edits made between two polls are coalesced into
  one occurrence. `status_id` is omitted when it is 0 (the Draft status).
- **`transferred_out`** is only reported to a subscription to one issue; a
  repository-wide subscription cannot tell a transfer from a deletion. A
  transferred issue may keep its ID and even its number, so a transfer is told
  by the request for the issue being redirected to another repository while the
  repository itself is still found under its own name (a renamed repository
  redirects every request and is not a transfer); that costs one more read when
  a redirect is seen. If the caller cannot read the issue's new repository, the
  next poll is `NotFound`. `transferred_in` is reported where the new repository
  is watched.
- **Issues transferred in** keep their creation date under a new number, so
  the destination's issue list, ordered by creation, may not reach them; the
  `transferred` event reports them. A transferred-in issue can therefore be
  reported as `transferred_in`, `opened`, or both.
- **Order across polls**: comments are listed by update and reported at their
  creation time, so when `maxEvents` cuts a batch, a comment created earlier
  than one already reported may come in the next poll.
- **Issue field values** beyond 32 per issue cannot be held in a cursor; a read
  that finds more says `truncated`.
- **Titles** are reported from the `renamed` issue event; title edits that
  predate the subscription are not replayed.
- **`state_reason`** of `closed`, when the event has none, is the issue's
  current reason, which can be stale for a close that is not the issue's latest.
- **Comment deletions** and comment reactions are not reported.
- Derived occurrences (the ones whose ID has a time or revision above) are dated
  when they were observed, not when the change was made.
