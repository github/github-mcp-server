# Events: notifications, organizations, teams, users and governance

These events extend [MCP events](../feature-flags.md#mcp-events) to the account
side of GitHub: the authenticated user's notifications, organization and team
membership, followers, profiles, and rulesets and custom properties. They need
the `events` feature flag and are polled with `events/poll` exactly like the
workflow run and issue events; nothing here changes how clients subscribe.

An agent can subscribe to `notifications.inbox.updated` as one general
"something happened to me" feed (review requests, mentions, assignments, CI
activity) instead of running its own read loop, and add the other events for
the specific changes it must react to.

Every event is read from the GitHub REST API with the caller's own token. No
event is ever built from a webhook payload (see [webhook
hints](#webhook-wake-up-hints)). Payloads carry identifiers and outcomes, never
free text such as titles, names, descriptions, branch names or property values:
read them with the matching tool when needed.

## Events

Each event is offered only when the tool that reads the same data is available
to the connection, so toolset selection, allowlists, exclusions, read-only mode
and token-scope filtering apply as they do to tools. Enabling another tool of
the toolset does not offer the event.

An event follows the tool that reads the same data. `orgs.membership.changed`
follows `list_org_members`, which lists members by role and, with
`state: pending`, invitations; `orgs.my_membership.changed` follows
`list_my_org_memberships`; and `teams.repository.changed` follows
`list_team_repositories`. What an event reports is still
bounded by the caller's own token: the API answers with what that token may
read, and `403` or `404` otherwise.

### Notifications (`notifications` toolset)

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool | Source |
|-------|------------------------|-------------------|-----------|------------|--------|
| `notifications.inbox.updated` | optional `reasons`, `owner` and `repo` together, `participating` | `thread_id`, `reason`, `owner`, `repo`, `subject_type`, `subject_number` (issues and pull requests), `unread` | `notification:<thread_id>:<updated_at unix>` | `list_notifications` | `GET /notifications` (or `/repos/{owner}/{repo}/notifications`) with `all=true&since=` |
| `notifications.inbox.read` | optional `owner` and `repo` together | `thread_id` | `notification:<thread_id>:read:<batch>` | `list_notifications` | first page of the unread list; leavers confirmed with `GET /notifications/threads/{id}` |
| `notifications.thread.changed` | `thread_id` | `thread_id`, `action` (`updated`, `read`, `done`, `subscribed`, `ignored`, `unsubscribed`), `reason` for `updated` | `notification:<thread_id>:<updated_at unix>` for `updated`, `…:<action>:<batch>`, `…:done` | `get_notification_details` | `GET /notifications/threads/{id}` and `…/subscription` |
| `notifications.repository_subscription.changed` | `owner`, `repo` | `owner`, `repo`, `action` (`subscribed`, `ignored`, `unsubscribed`) | `repo-subscription:<owner/repo>:<action>:<batch>` | `list_notifications` | `GET /repos/{owner}/{repo}/subscription` |

`notifications.inbox.updated` reports a thread each time it has new activity,
whatever the reason (`review_requested`, `mention`, `team_mention`, `assign`,
`author`, `comment`, `ci_activity`, `state_change`, `subscribed`,
`security_alert` and so on). `reasons` filters by them, and `participating`
limits it to threads the user takes part in. Marking a thread read does not move
its `updated_at`, so it is not an update; `notifications.inbox.read` and
`notifications.thread.changed` report it.

The notifications API is built for polling and these pollers follow it:

- Reads are conditional requests (`If-None-Match` with the ETag the API sent;
  `If-Modified-Since` is sent too, but was observed to be ignored for
  notifications). A quiet inbox answers `304 Not Modified`, which GitHub does
  not count against the primary rate limit.
- `X-Poll-Interval` (60 seconds for notifications) becomes `nextPollMs`, so a
  client that waits as told never polls faster than GitHub asks.
- The list is not ordered by time, so a poll asks for everything updated since
  the cursor's second and reads up to 5 pages. If more pages remain, the poll
  reports `truncated: true`.
- While a backlog larger than `maxEvents` is being drained (`hasMore: true`),
  every poll asks for the same URL, so the polls that finish it are `304`
  revalidations of what the first one read. `hasMore` itself tells the client
  to poll again at once, as it does for every event; the pace of `X-Poll-Interval`
  applies to the polls after the backlog is drained.
- Threads that share one second are told apart by ID. If more than 50 share the
  newest second, the cursor remembers the 50 highest and a watermark below
  them; a thread of that second with a lower ID than the watermark that only
  shows up after the cursor has passed it is not reported.

### Organizations (`orgs` toolset)

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool | Source |
|-------|------------------------|-------------------|-----------|------------|--------|
| `orgs.membership.changed` | `org`, optional `username` | `org`, `action` (`invited`, `added`, `removed`, `invitation_closed`, `role_changed`), `user_id` or `invitation_id`, `login`, `role` | `org-membership:<org>:<u<id>|i<id>|login>:<action>:<batch>` | `list_org_members` | `GET /orgs/{org}/members?role=all` and `role=admin`, `GET /orgs/{org}/invitations`; with `username`, `GET /orgs/{org}/memberships/{username}` |
| `orgs.my_membership.changed` | none | `org_id`, `org`, `action` (as above), `role` | `my-org-membership:<org_id>:<action>:<batch>` | `list_my_org_memberships` | `GET /user/memberships/orgs` |

An accepted invitation is reported as `invitation_closed` for the invitation and
`added` for the new member, in one poll. `login` is not set for `removed`, as the
person is no longer listed. Pending invitations are visible only to organization
owners; for anyone else the invitation list is skipped and only members are
reported. If the invitation list stops being readable after a subscription has
started (a permission change, say), the invitations that were pending stay
pending, and are reported again only once the list can be read and shows what
happened to them. Members and invitations together count towards the 1000
entries that can be tracked. A deleted organization, like a deleted team, reads
as everyone having left.

### Teams (`context` toolset)

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool | Source |
|-------|------------------------|-------------------|-----------|------------|--------|
| `teams.team.changed` | `org` | `org`, `team_id`, `slug`, `action` (`created`, `updated`, `deleted`) | `team:<org>:<team_id>:<action>:<batch>` | `get_teams` | `GET /orgs/{org}/teams` |
| `teams.membership.changed` | `org`, `team_slug`, optional `username` | `org`, `team_slug`, `action` (as for organizations), `user_id` or `invitation_id`, `login`, `role` (`member`, `maintainer`) | `team-membership:<org/team>:<…>:<action>:<batch>` | `get_team_members` | `GET /orgs/{org}/teams/{slug}/members?role=all` and `role=maintainer`, `…/invitations`; with `username`, `…/memberships/{username}` |
| `teams.my_membership.changed` | none | `team_id`, `org`, `slug`, `action` (`added`, `removed`) | `my-team-membership:<team_id>:<action>:<batch>` | `get_teams` | `GET /user/teams` |
| `teams.repository.changed` | `org`, `team_slug` | `org`, `team_slug`, `action` (`added`, `removed`, `permission_changed`), `repository_id`, `repository`, `permission` | `team-repository:<org/team>:<repository_id>:<action>:<batch>` | `list_team_repositories` | `GET /orgs/{org}/teams/{slug}/repos` |

`teams.team.changed` reports a team edit (name, description, privacy,
notification setting, permission or parent) as `updated`. Members of child teams
count as members of the parent, as in the API.

`teams.membership.changed` reports `role` for members and for a person added or
removed, but not for an invitation: the role the API gives a team invitation is
the person's role in the organization, which says nothing of their role in the
team. It follows `get_team_members` only to decide whether the event is offered;
it reads the roster itself, page by page, so it is not limited to the first 100
members that tool returns. When a team is deleted, its members, its invitations and its repositories
are listed as not found; the next poll of `teams.membership.changed` and
`teams.repository.changed` reports every one of them as removed or closed
instead of failing with `NotFound` (the first poll of a team that does not
exist still fails). Any `404` reads this way, including one for a team the
caller can no longer see.

### Users (`users` and `context` toolsets)

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool | Source |
|-------|------------------------|-------------------|-----------|------------|--------|
| `users.follower.changed` | optional `username` (the authenticated user by default) | `username`, `action` (`gained`, `lost`), `user_id`, `login` | `users.follower.changed:<username>:<user_id>:<action>:<batch>` | `search_users` | `GET /user/followers` or `/users/{username}/followers` |
| `users.following.changed` | optional `username` | `username`, `action` (`followed`, `unfollowed`), `user_id`, `login` | `users.following.changed:<username>:<user_id>:<action>:<batch>` | `search_users` | `GET /user/following` or `/users/{username}/following` |
| `users.profile.changed` | optional `username` | `username`, `user_id`, `field` | `profile:<username>:<field>:<batch>` | `get_me` | `GET /user` or `/users/{username}` |

`users.profile.changed` watches `login`, `name`, `company`, `blog`, `location`,
`email`, `hireable`, `bio` and `twitter_username`, and for the authenticated
user `two_factor_authentication` and `plan` (by name). Each changed field is its
own occurrence and never carries its value. A user who is renamed or deleted can
no longer be found by login, and the subscription then fails with `NotFound`.

### Governance (`governance` toolset)

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool | Source |
|-------|------------------------|-------------------|-----------|------------|--------|
| `governance.ruleset.changed` | `level` (`repository`, `organization`, `enterprise`) with `owner` and `repo`, `org` or `enterprise` | `level`, `scope`, `ruleset_id`, `action` (`created`, `updated`, `deleted`), `enforcement` | `ruleset:<id>:created:<created_at unix>`, `ruleset:<id>:updated:<updated_at unix>:<batch>`, `ruleset:<id>:deleted` | `repository_ruleset_read` | `GET /repos/{owner}/{repo}/rulesets?includes_parents=false`, `/orgs/{org}/rulesets`, `/enterprises/{enterprise}/rulesets`, and each ruleset by ID |
| `governance.rule_suite.evaluated` | `level` (`repository`, `organization`) with `owner` and `repo` or `org`, optional `result` (`pass`, `fail`, `bypass`) | `level`, `scope`, `rule_suite_id`, `result`, `evaluation_result`, `before_sha`, `after_sha`, `repository_id`, `repository`, `actor_id` | `rule-suite:<id>` | `repository_ruleset_read` | `GET …/rulesets/rule-suites` with `time_period` chosen from the cursor's age |
| `governance.custom_property.changed` | `level` (`organization`, `enterprise`) with `org` or `enterprise` | `level`, `scope`, `property_name`, `action` (`created`, `updated`, `deleted`) | `custom-property:<scope>:<name>:<action>:<batch>` | `custom_properties_read` | `GET /orgs/{org}/properties/schema`, `/enterprises/{enterprise}/properties/schema` |
| `governance.repository_properties.changed` | `owner`, `repo` | `owner`, `repo`, `property_name`, `action` (`set`, `updated`, `unset`) | `repo-property:<owner/repo>:<name>:<action>:<batch>` | `custom_properties_read` | `GET /repos/{owner}/{repo}/properties/values` |

A repository is watched for the rulesets defined on it. Rulesets it inherits
from its organization are watched at the organization level. Reading rule
suites needs administrator access.

The enterprise ruleset list is not documented in the public REST description,
and the repository's own tool reads it as an object, `{"total_count": n,
"rulesets": [...]}`. The poller accepts that object or a bare array. Reading
one enterprise ruleset (`GET /enterprises/{enterprise}/rulesets/{ruleset_id}`)
is what that tool uses too. Neither has been run against a live enterprise.

`updated_at` has a resolution of one second, and the list shows neither a
ruleset's rules, conditions nor bypass actors. So each poll also reads every
listed ruleset by ID and compares all of it, which is how an edit within the
same second as the last, or to the rules alone, is seen. These reads are
conditional, so a ruleset that has not changed answers `304`, which is not
counted against the primary rate limit; the first read and each changed ruleset
are full requests, and a poll makes up to 1 + N of them. GitHub allows 75
rulesets per repository or organization; more than 100 fails the poll with
`tracked_set_size`. At most 8 reads run at once, none starts once one has
failed (a rate limit included), and the longest `X-Poll-Interval` any of them
returned is passed on as `nextPollMs`. A read that fails fails the poll rather
than reporting a change. A ruleset that is listed but answers `404` is left
alone: it is not reported created if it is new, and not deleted if it is
known, until the list says so. The batch number in the `eventId` of an
`updated` occurrence tells two edits within one second apart.

`governance.rule_suite.evaluated` keeps a position in time. Suites are listed
newest first, so when more suites are listed than a poll reads (5 pages), the
poll is `truncated` only if the suites it read do not reach back past the
position; pages that hold only suites already seen are not a gap. Once a poll
has read everything listed, the position moves to ten minutes behind GitHub's
clock, so a feed that stays quiet does not age out of the month the API lists.
A suite that is listed more than ten minutes after its `pushed_at` could be
missed once the position has moved past it. How soon after a push its suite is
listed has not been measured.

```json
{"name":"notifications.inbox.updated","arguments":{"reasons":["review_requested","mention"]},"cursor":null,"maxEvents":50}
```

## Set events and their cursors

Most of these events have no change feed in the REST API: it lists the current
members, teams, rulesets or followers, and nothing says what changed. Those
events are *set events*. Each poll reads the current set and reports what
differs from the set remembered in the client's cursor, so a change is reported
exactly once however long ago it happened and however many polls were missed.

- A new subscription (`cursor: null`) records the current set and reports
  nothing.
- The cursor holds a version of each entry, not the entry: integer keys are
  delta-encoded, and a version is an exact code where there are few values (a
  role, a state) or a 128-bit digest where there are not (a team's description,
  a ruleset's rules, a property's value). A set that does not fit in a cursor
  (more than about 900 bytes encoded: a few hundred followers, or some fifty
  teams or rulesets, which each carry a digest)
  is held in server memory, and the cursor carries a random reference tied to
  the subscription.
- Changes are reported oldest first by the time the API gives for them (a
  ruleset's `updated_at`), and in key order otherwise, so the same two sets
  always give the same occurrences. `maxEvents` cuts the newest off, and the
  next poll reports them. `eventId`s end in a per-subscription batch number
  carried by the cursor, so polling again with the same cursor repeats the same
  `eventId`s, and two subscriptions to the same set never share them.
- At most 1000 entries are tracked, counting the invitations a cursor keeps
  while they cannot be listed. A larger set fails with `ResourceExhausted`
  (`tracked_set_size`) instead of silently missing changes. Subscribe to one
  person with `username` (`orgs.membership.changed` and
  `teams.membership.changed`) when the organization or team is bigger.
- `maxAgeMs` skips a change whose time is older (only rulesets have one; the
  rest are stamped with the time of the poll), consumes it, and reports
  `truncated: true`.
- A cursor whose in-memory set is gone (a restart, eviction, or a request that
  reached another replica of a multi-instance HTTP deployment) restarts from the
  current set and the poll reports `truncated: true`: re-read state with a tool.
- The in-memory sets are evicted least recently used first, and one caller (told
  apart by a hash of its token) may hold at most 64 sets and 100000 entries of
  the 256 sets and 250000 entries the process holds, so a caller that polls a
  great deal evicts its own older sets before anyone else's.
- A set that no longer exists is not an error after the subscription has
  started: the members and repositories of a team that was deleted are reported
  as removed.

A poll that finds no change returns the same cursor and reads the API with
conditional requests, so it usually costs a `304`. Responses are remembered per
caller token (by a hash of it, on a server that sees tokens per request) or, on
a server that does not, per client, so independently authenticated clients never
share validators or bodies. A remembered body is only used when GitHub answers
`304` to a request carrying its validators, and a `304` that carries a new
`Link` header moves the list's next page with it.

## Webhook wake-up hints

With [webhook forwarding](../feature-flags.md#webhook-forwarding-stdio-optional)
on, a webhook can wake a poll early. It is only a hint: an occurrence always
comes from the REST poller, so event IDs, payloads and cursors are the same with
and without forwarding.

A repository's hook subscribes to `repository_ruleset` and
`custom_property_values`. An organization's hook subscribes to `custom_property`,
`membership`, `organization`, `repository_ruleset` and `team`, which GitHub
delivers to organization webhooks. It is created only for an organization
owner's token with the `admin:org_hook` scope; without that, the organization's
events are polled exactly as without the flag.

| Webhook event (actions) | Received by | Wakes the poll of |
|-------------------------|-------------|-------------------|
| `repository_ruleset` (`created`, `edited`, `deleted`) | repository hook | `governance.ruleset.changed` for that repository |
| `repository_ruleset` | organization hook | `governance.ruleset.changed` for the organization |
| `custom_property_values` (`updated`) | repository hook | `governance.repository_properties.changed` |
| `custom_property` (`created`, `updated`, `deleted`, `promoted_to_enterprise`) | organization hook | `governance.custom_property.changed` for the organization |
| `organization` (`member_added`, `member_invited`, `member_removed`) | organization hook | `orgs.membership.changed` |
| `team` (`created`, `edited`, `deleted`) | organization hook | `teams.team.changed` |
| `team` (`edited`, `deleted`, `added_to_repository`, `removed_from_repository`) | organization hook | `teams.repository.changed` for the team the delivery names |
| `team` (`created`, `edited`, `deleted`) and `membership` (`added`, `removed`) | organization hook | `teams.membership.changed` for every team of the organization, not only the one the delivery names |

A team's members include those of its child teams, so a change to one team's
membership, or moving or deleting a team, can change the members of its
ancestors, which a delivery does not name. Those deliveries wake every
`teams.membership.changed` subscription to the organization; each then reads
its own team and reports only what differs.

These are not forwarded, so their events are polled:

- Notifications, thread and repository subscriptions, followers, following,
  profiles, rule suites, and a user's own organization and team memberships have
  no webhook.
- Enterprise rulesets and custom properties: the forwarder does not create
  enterprise hooks.
- `member` is for repository collaborators, not organization members.
- Changes with no delivery of their own, such as a member's organization role
  or a team member becoming a maintainer. A covered subscription is still read
  from the API at least every five minutes, so they are seen then.

An organization delivery only wakes subscriptions to that organization, and a
repository delivery only that repository's, even though both hooks can name the
same webhook event.

## Limits and what polling cannot tell apart

These are documented rather than hidden, because each can look like an event
that did not happen:

- **Not found reads as absent.** The repository subscription and single-person
  membership endpoints answer `404` for "not subscribed", "not a member", "the
  repository does not exist" and "you cannot see it", so all of them are
  reported as `unsubscribed` or `removed`. Subscriptions that must exist
  (a thread, an organization, a team, a user) fail with `NotFound` at the first
  poll instead.
- **`done` versus deleted.** A notification thread marked done and a thread that
  was deleted both answer `404`; both are reported as `done`. Unsubscribing and
  a thread disappearing are told apart only when the thread itself still exists.
- **Unread window.** `notifications.inbox.read` watches the 100 most recent
  unread threads. A thread pushed out of that window by newer ones is confirmed
  against the thread itself (at most 20 reads per poll, the rest on the next
  poll with `hasMore`) and is not reported as read unless it was.
- **Same-second replay.** A notification updated in the same second a
  subscription began can be reported as an update once; the API's timestamps
  have one-second resolution.
- **Late arrivals within a second.** When more than 50 notifications or rule
  suites share the newest second, one that shows up later with an ID lower than
  the ones already passed in that second is not reported.
- **Rule suite history.** The API keeps a month of rule suites. A cursor older
  than that reports `truncated: true`.
- **Invitations.** Pending organization invitations are visible to owners only
  and team invitations to maintainers; without access, only members are
  reported, and invitations that were pending stay pending until the list can be
  read again. An invitation first seen once access appears is reported as
  `invited`.
- **No names for leavers.** Members, followers, teams and repositories that
  left are reported by ID, because they are no longer listed.
- **Reversals.** A change and its reversal between two polls, such as a member
  removed and re-added, are not reported: only the difference between the
  cursor's set and the current one is.

## What is not covered

- Webhook hints for the events that have no webhook, and for enterprises (see
  above); those are polled.
- Organization membership and team sets of more than 1000 entries, except per
  person.
- The enterprise audit log, which would give a complete organization change
  feed but is Enterprise-only.
- Data that no tool of these toolsets reads or acts on: pending repository
  invitations for the user, blocked users, and account credentials such as
  emails and keys (the last deliberately, as they are sensitive). Notifications
  for those arrive through `notifications.inbox.updated`.
- Search results (`search_users`, `search_orgs`), which are queries, not objects
  with a lifecycle.
