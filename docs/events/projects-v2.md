# Projects v2 events

With [MCP events](../feature-flags.md#mcp-events) on and the `projects` toolset
(tool `projects_get`) available, a client can wait for changes to one user or
organization Projects v2 project instead of listing its items in a loop. All
three events take `owner` (a user or organization login) and `project_number`
(the number in the project's URL).

| Event | Reports | `eventId` |
|-------|---------|-----------|
| `projects_v2.lifecycle.changed` | the project, its items and their field values | `projects-v2:<project_id>:<action>[:<item_id>[:<field_id>]]:<unix seconds>` |
| `projects_v2.item.changed` | what happened to an item that `item_updated` does not say: archived, restored, converted, reordered | `projects-v2:<project_id>:item_<action>:<item_id>:<unix seconds>` |
| `projects_v2.status_update.changed` | project status updates posted, edited or deleted | `projects-v2:<project_id>:status_update_<action>:<status update ID>:<unix seconds>` |

`projects_v2.lifecycle.changed` has the same definition wherever it is served;
the other two are additions, so a client that wants only the shared contract
subscribes to the first.

Field values, draft text, the content of linked issues and pull requests, and
actors are never read. The project's title, description and readme (by hash)
are compared to notice edits but never put in a payload.

## `projects_v2.lifecycle.changed`

Payload: `project_id` and `action`, plus `item_id` for item actions and
`item_id`, `field_id` and `is_status` for field actions. IDs are database IDs,
the ones `projects_get` and `projects_write` take. `is_status` is true for the
single-select field named `Status`, so a status change is a field occurrence
with `is_status: true`; read the value with `projects_get`.

| `action` | When |
|----------|------|
| `created` | A project that was not readable when the subscription started appears |
| `edited` | Title, short description, visibility or template flag, or the readme, changed |
| `closed`, `reopened` | The project was closed or reopened |
| `removed` | The project can no longer be read. Deletion and loss of access look the same to the API, so they are reported the same |
| `restored` | A project reported `removed` is readable again |
| `item_added` | An item (issue, pull request or draft) appeared in the project |
| `item_updated` | An item was archived, restored, converted from a draft or moved; `projects_v2.item.changed` says which |
| `item_removed` | An item was deleted from the project |
| `field_set` | A field value was set on an item, including the values an added item arrives with |
| `field_changed` | A field value was written again |
| `field_cleared` | A field value was cleared |

## `projects_v2.item.changed`

Payload: `project_id`, `item_id`, `action` (`archived`, `restored`, `converted`,
`reordered`). Each is also reported as `item_updated` by the lifecycle event at
the same time. `converted` is a draft issue becoming an issue (the item's type
changing from `DRAFT_ISSUE`); it was not exercised against GitHub. `reordered`
is an item whose own timestamp moved and whose position changed relative to the
items that did not move.

## `projects_v2.status_update.changed`

Payload: `project_id`, `status_update_id` (the node ID `projects_get` takes for
`get_project_status_update`), `action` (`created`, `edited`, `deleted`) and
`status` (`INACTIVE`, `ON_TRACK`, `AT_RISK`, `OFF_TRACK`, `COMPLETE`; left out
for a status the server does not know). The text is not reported. A deleted
update is reported with the status it last had.

## How changes are found

GraphQL has no event feed for Projects v2, so changes are found by comparing
reads. A project is tracked once per credential, however many subscriptions
and event types follow it.

- A cheap read (one request, at most every 5 seconds per project) reads the
  project, its item count and its ten newest status updates. Status updates do
  not move the project's `updatedAt`, so they are compared on every read.
- Lifecycle and item subscriptions refresh items only when the project's
  `updatedAt` or item count moved: a request per 100 items, then the field
  values of only the items whose own `updatedAt` moved. Items that left the
  list are looked up by ID, which tells deleted from archived. Their first poll
  reads every item and value once. Status-update subscriptions never read
  items.
- A refresh is spaced by its cost (4 seconds per page of items, at least 5),
  `nextPollMs` is at least 15 seconds, and a refresh is applied only if every
  read in it succeeded, so a failed read loses nothing.
- Timestamps have one-second resolution and the item list can lag a change by
  a couple of seconds, so a refresh that found changes, or found nothing after
  the project moved, is repeated once.
- An item newly in the list is `item_added` if created after the items were
  last read (less a 30 second allowance for the list's lag), and otherwise an
  archived item that was `restored`. A project's `restored` is stamped when
  seen, as `removed` is.

## Limits

- **Poll state is in memory.** A poll that reaches another process, or whose
  tracker was evicted, gets `truncated: true` and starts again from now. A
  tracker is evicted after 15 minutes without a poll, or to make room: a
  process tracks at most 128 projects and one credential at most 64, so a
  caller asking about many projects replaces its own trackers; when the
  process is full, the credential holding the most gives one up. With several
  server instances, give a client's polls one instance or expect `truncated`.
- A project with more than 2000 non-archived items cannot be watched for item
  changes: lifecycle and item subscriptions fail with `ResourceExhausted`;
  status-update subscriptions are unaffected.
- Subscribing to a project number that does not exist yet (or a mistyped one)
  waits and reports `created` when it appears. A mistyped owner is `NotFound`.
  After `removed`, further polls are `NotFound`.
- Item changes made while a project was unreadable are not reported: its items
  are read again silently when it returns.
- A read costs GraphQL points against the caller's limit, a few per refresh;
  busy and large projects cost more.

### Not reported

- **Deleting an archived item.** An archived item is not listed, so only a
  deletion of an item that was in the list is reported (`item_removed`).
- **A draft item's title or body being edited**, which is content these events
  never read.
- **Values derived from an item's content**: labels, assignees, milestone,
  repository, reviewers, linked pull requests, parent and sub-issue progress.
- **More than ten status-update changes between two polls** can be missed.
- **A status update deleted at the edge of the ten newest.** One that drops out
  of the ten newest is a deletion only if it is newer than the oldest now read;
  one sharing its creation second with that update is not reported. Likewise,
  an update that comes into view because a newer one was deleted is not taken
  for a creation.
- **A second write to the same field in the same second as the first**, as a
  rewrite is recognised by its one-second timestamp.

## Webhook forwarding

[Webhook forwarding](../feature-flags.md#webhook-forwarding-stdio-optional)
covers these events where GitHub has webhooks for them, forwarded as
organizations:

- Projects v2 webhooks (`projects_v2`, `projects_v2_item`,
  `projects_v2_status_update`) exist **only for organization-owned projects, and
  only on organization webhooks**; GitHub rejects them on a repository hook
  (HTTP 422). Forwarding therefore makes a second, organization-level hook for
  each organization whose projects are polled.
- **User-owned projects have no webhooks** and are polled as without the flag.
- Creating an organization hook needs organization owner rights and the
  `admin:org_hook` scope. Without that scope GitHub answers 404 (observed), and
  the organization's projects are polled. When the token's scopes are known and
  lack `admin:org_hook`, no organization hook is attempted.
- Any `projects_v2*` delivery from the organization makes the next poll of each
  of that organization's project subscriptions read the API, because these
  payloads identify a project by node ID and only some by number.
- A poll the tracker would answer from what it already holds (within 5 seconds
  of the project's last read, or an item subscription's poll before its items
  may be read again or while a refresh that found changes is still to be
  repeated) is polled as without the flag, and a delivery stays outstanding
  until a poll that reads.
- Each organization uses one `cli` hook, removed when the socket closes and
  counted against the 10 links the forwarder holds at once. Like the
  repository forwarder, this is not documented by GitHub: it was implemented
  from the behavior of `gh webhook forward --org` and tested against a fake of
  the hooks API; creating an organization hook was not exercised against
  GitHub.
