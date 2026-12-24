# Projects v2 events

With the [`events` flag](../feature-flags.md#mcp-events) on and the `projects`
toolset (tool `projects_get`) available, a client can wait for changes to one
user or organization Projects v2 project instead of listing its items in a loop.
Three events cover the projects tools' lifecycles. All take the same
subscription arguments:

```json
{"name":"projects_v2.lifecycle.changed","arguments":{"owner":"octo","project_number":3},"cursor":null}
```

`owner` is a user or organization login and `project_number` the number shown in
the project's URL. Only the caller's own token is used, so a caller never
receives a change to a project it could not read with `projects_get`.

| Event | Reports | `eventId` |
|-------|---------|-----------|
| `projects_v2.lifecycle.changed` | the project, its items and their field values | `projects-v2:<project_id>:<action>[:<item_id>[:<field_id>]]:<unix seconds>` |
| `projects_v2.item.changed` | what happened to an item that `item_updated` does not say: archived, restored, converted, reordered | `projects-v2:<project_id>:item_<action>:<item_id>:<unix seconds>` |
| `projects_v2.status_update.changed` | project status updates posted, edited or deleted | `projects-v2:<project_id>:status_update_<action>:<status update ID>:<unix seconds>` |

`projects_v2.lifecycle.changed` has the same definition (name, arguments,
payload schema, `Mcp-Param` header on `owner`) wherever it is served. The other
two are additions that follow the same conventions. A client that wants only the
shared contract subscribes to the first and never sees the others.

## `projects_v2.lifecycle.changed`

Payload: `project_id` and `action`, plus `item_id` for item actions and
`item_id`, `field_id` and `is_status` for field actions. IDs are database IDs,
the ones `projects_get` and `projects_write` take. `is_status` is true for the
single-select field named `Status`.

| `action` | When | Read from |
|----------|------|-----------|
| `created` | A project that was not readable when the subscription started appears | project read |
| `edited` | Title, short description, visibility or template flag, or the readme, changed | project read; readme compared by hash |
| `closed`, `reopened` | The project was closed or reopened | project read |
| `removed` | The project can no longer be read. Deletion and loss of access look the same to the API, so they are reported the same | project read |
| `restored` | A project reported `removed` is readable again | project read |
| `item_added` | An item (issue, pull request or draft) appeared in the project | item listing |
| `item_updated` | An item was archived, restored, converted from a draft or moved; `projects_v2.item.changed` says which | item listing, item lookup |
| `item_removed` | An item was deleted from the project | item lookup by ID |
| `field_set` | A field value was set on an item, including the values an added item arrives with | item field values |
| `field_changed` | A field value was written again | item field values |
| `field_cleared` | A field value was cleared | item field values |

Field values are never in the payload: `field_id` and `is_status` say which
field changed, and `projects_get` reads the value. A status change is the
`field_changed` (or `field_set`, `field_cleared`) occurrence with `is_status:
true`.

Field values, draft text, and the content of linked issues and pull requests
are never read, and actors are not read at all. The project's title and
description are compared to notice edits and its readme is hashed for the same
purpose; none of them is ever put in a payload. A reader that cannot read an
item's issue or pull request therefore learns no more from an event than from
the project.

## `projects_v2.item.changed`

Payload: `project_id`, `item_id`, `action` (`archived`, `restored`, `converted`,
`reordered`). Each is also reported as `item_updated` by the lifecycle event,
for the item, at the same time. `converted` is a draft issue becoming an issue,
detected as the item's type changing from `DRAFT_ISSUE`; this one was not
exercised against GitHub, which would have needed a repository to convert into.
`reordered` is an item whose own timestamp moved and whose position changed
relative to the items that did not move.

## `projects_v2.status_update.changed`

Payload: `project_id`, `status_update_id` (the node ID `projects_get` takes for
`get_project_status_update`), `action` (`created`, `edited`, `deleted`) and
`status` (`INACTIVE`, `ON_TRACK`, `AT_RISK`, `OFF_TRACK`, `COMPLETE`; left out
for a status the server does not know). The status update's text is not
reported. A deleted update is reported with the status it last had.

## How changes are found

GraphQL is the only API that serves Projects v2, and it has no event feed, so
changes are found by comparing what is read with what was read before. The
comparison is shared: a project is tracked once per credential, however many
subscriptions and event types follow it.

- **The cheap read** is one request, at most once every 5 seconds per tracked
  project. It reads the project (timestamps, closed, title, visibility), its
  item count and its ten newest status updates. A project's `updatedAt` moves
  for every item, field value, close and edit, but not for status updates, so
  status updates are compared on every read.
- **An items refresh** happens only for lifecycle and item subscriptions, when
  the project's `updatedAt` or item count moved. It reads the project's item
  list (a request per 100 items) and then the field values of only the items
  whose own `updatedAt` moved, by ID. Items that left the list are looked up by
  ID, which tells deleted from archived. It works from the last cheap read, whichever
  event type's poll made it, so polling status updates, however often, never
  keeps a lifecycle or item subscription from seeing a change.
- The first poll of a lifecycle or item subscription reads every item and its
  values once, so that only later changes are reported.
- A refresh is spaced by its cost (4 seconds per page of items, at least 5), and
  `nextPollMs` is at least 15 seconds. A refresh is applied only if every read
  in it succeeded, so a failed read loses nothing.
- A status-update subscription never reads items.

Timestamps have one-second resolution and the item list can lag a change by a
couple of seconds. A refresh that found changes, or that ran because the project
moved and found nothing to show for it, is therefore repeated once, to catch
what the first could not yet show.

An item that is in the list but was not there before is `item_added` if it was
created after the items were last read (less a 30 second allowance for the
list's lag), and otherwise an item that was archived and has been `restored`:
it is measured against when the items were last read, not against the project's
own `updatedAt`, which can be long before. A restoration of the project itself
is stamped with when it was seen, as a removal is, because regaining access does
not change the project's timestamps.

## Limits and behavior to know

- **Poll state is in memory.** A cursor names its tracker. A poll that reaches
  another process, or a tracker that was evicted, gets `truncated: true` and
  starts again from now. A tracker is evicted after 15 minutes without a poll,
  or to make room: a process tracks at most 128 projects and one credential at
  most 64 of them, so a caller asking about many projects replaces its own
  trackers, not other callers'; when the process is full, the credential holding
  the most gives one up. When the server runs as several instances, give a
  client's polls one instance or expect `truncated`.
- **A tracker belongs to one credential.** Requests that carry a token are told
  apart by a digest of it (the token is not kept). Connections that have no token
  in their requests, such as stdio and programs that embed the server, are told
  apart by their GitHub client, so two of them never share what they read.
- A project with more than 2000 non-archived items cannot be watched for item
  changes: lifecycle and item subscriptions fail with `ResourceExhausted`.
  Status-update subscriptions are unaffected.
- Subscribing to a project number that does not exist yet waits and reports
  `created` when it appears; a mistyped number waits too. A mistyped owner is
  `NotFound`. After `removed`, further polls are `NotFound`.
- Deletion and loss of access are the same to the API, so both are `removed`,
  and a project that is readable again is `restored`. Item changes made while a
  project was unreadable are not reported: its items are read again silently
  when it returns.
- Rate limiting and token problems are `ResourceExhausted` and `Forbidden`. A
  read of a project costs GraphQL points against the caller's limit, a few per
  refresh; busy and large projects cost more.

### Not reported

These changes cannot be reported reliably from what the API exposes, and are
left out rather than guessed:

- **Deleting an archived item.** An archived item is not listed and, once
  deleted, looks like any item that was never remembered. Only a deletion of an
  item that was in the project's list is reported (`item_removed`).
- **A draft item's title or body being edited.** They are the item's content,
  which these events never read.
- **Values derived from an item's content**: labels, assignees, milestone,
  repository, reviewers, linked pull requests, parent and sub-issue progress.
  They change with the issue or pull request, not with the project, and are not
  in the project's own field values.
- **More than ten status-update changes between two polls** can be missed.
- **A status update deleted at the edge of the ten newest.** Only the ten newest
  status updates are read, so one that drops out of them is a deletion only if it
  is newer than the oldest now read. One that shares its creation second with
  that update cannot be told from one pushed out by a newer update, and is not
  reported. For the same reason an update that comes into view because a newer
  one was deleted is not taken for a creation.
- **Which actor** did anything. No event carries one.
- **A second write to the same field in the same second as the first.** A value
  is recognised as written again by its timestamp, which has a resolution of one
  second.

## Webhook forwarding

The `events_forwarding` flag (see [Webhook forwarding](../feature-flags.md#webhook-forwarding-stdio-optional))
also covers these events, where GitHub has webhooks for them. Projects are
forwarded as organizations, which the flag's page says an area must state:

- Projects v2 webhooks (`projects_v2`, `projects_v2_item`,
  `projects_v2_status_update`) exist **only for organization-owned projects, and
  only on organization webhooks**. GitHub rejects them on a repository hook:
  creating the repository `cli` hook with `projects_v2_item` returned HTTP 422,
  "These events are not allowed for this hook". The repository hook used for
  issues and workflow runs therefore cannot carry them, and forwarding makes a
  second, organization-level hook for each organization whose projects are
  polled.
- **User-owned projects have no webhooks.** They are polled as without the flag.
- Creating an organization hook needs organization owner rights and the
  `admin:org_hook` scope. Without that scope GitHub answers 404 (observed), the
  organization is marked unavailable and its projects are polled. When the
  token's scopes are known and do not include `admin:org_hook`, no organization
  hook is attempted.
- A delivery is a hint, as everywhere else: any `projects_v2*` delivery from the
  organization makes the next poll of each of that organization's project
  subscriptions read the API, because these payloads identify a project by node
  ID and only some by number. Occurrences are never built from a delivery.
- A poll that the project's tracker would answer from what it already holds is
  not gated by forwarding, but polled as without the flag. That is a poll within
  5 seconds of the project's last read, an item subscription's poll before the
  items may be read again, and an item subscription's poll while a refresh that
  found changes is still to be repeated. Forwarding counts any successful poll
  as a read of GitHub, so gating one of these would let a delivery be taken as
  handled by a poll that read nothing, and the change would wait for forwarding's
  5 minute reconciliation. The delivery stays outstanding until a poll that reads.
- Organization forwarding follows the repository forwarder's behavior (one
  `cli` hook per organization, removed when the socket closes, counted against
  the 10 links the forwarder holds at once), and, like it, is not documented by
  GitHub. It was implemented from the behavior of `gh webhook forward --org` and
  tested against a fake of the hooks API; creating an organization hook was not
  exercised against GitHub because the token available lacked `admin:org_hook`.
