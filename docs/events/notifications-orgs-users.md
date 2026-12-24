# Events: notifications, organizations, teams, users and governance

These [MCP events](../feature-flags.md#mcp-events) cover the account side of
GitHub: the authenticated user's notifications, organization and team
membership, followers, profiles, and rulesets and custom properties.
`notifications.inbox.updated` can serve as one general "something happened to
me" feed (review requests, mentions, assignments, CI activity), with the other
events added for specific changes. Payloads never carry free text such as
titles, names, descriptions, branch names or property values; read them with
the matching tool.

## Events

### Notifications (`notifications` toolset)

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool |
|-------|------------------------|-------------------|-----------|------------|
| `notifications.inbox.updated` | optional `reasons`, `owner` and `repo` together, `participating` | `thread_id`, `reason`, `owner`, `repo`, `subject_type`, `subject_number` (issues and pull requests), `unread` | `notification:<thread_id>:<updated_at unix>` | `list_notifications` |
| `notifications.inbox.read` | optional `owner` and `repo` together | `thread_id` | `notification:<thread_id>:read:<batch>` | `list_notifications` |
| `notifications.thread.changed` | `thread_id` | `thread_id`, `action` (`updated`, `read`, `done`, `subscribed`, `ignored`, `unsubscribed`), `reason` for `updated` | `notification:<thread_id>:<updated_at unix>` for `updated`, `…:<action>:<batch>`, `…:done` | `get_notification_details` |
| `notifications.repository_subscription.changed` | `owner`, `repo` | `owner`, `repo`, `action` (`subscribed`, `ignored`, `unsubscribed`) | `repo-subscription:<owner/repo>:<action>:<batch>` | `list_notifications` |

`notifications.inbox.updated` reports a thread each time it has new activity,
whatever the reason (`review_requested`, `mention`, `team_mention`, `assign`,
`author`, `comment`, `ci_activity`, `state_change`, `subscribed`,
`security_alert` and so on). `reasons` filters by them, and `participating`
limits it to threads the user takes part in. Marking a thread read does not move
its `updated_at`, so it is not an update; `notifications.inbox.read` and
`notifications.thread.changed` report it.

GitHub's `X-Poll-Interval` for notifications is 60 seconds. The list is not
ordered by time, so a poll asks for everything updated since the cursor's
second and reads up to 5 pages; if more remain, the poll reports
`truncated: true`.

```json
{"name":"notifications.inbox.updated","arguments":{"reasons":["review_requested","mention"]},"cursor":null,"maxEvents":50}
```

### Organizations (`orgs` toolset)

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool |
|-------|------------------------|-------------------|-----------|------------|
| `orgs.membership.changed` | `org`, optional `username` | `org`, `action` (`invited`, `added`, `removed`, `invitation_closed`, `role_changed`), `user_id` or `invitation_id`, `login`, `role` | `org-membership:<org>:<u<id>\|i<id>\|login>:<action>:<batch>` | `list_org_members` |
| `orgs.my_membership.changed` | none | `org_id`, `org`, `action` (as above), `role` | `my-org-membership:<org_id>:<action>:<batch>` | `list_my_org_memberships` |

An accepted invitation is reported as `invitation_closed` for the invitation and
`added` for the new member, in one poll. `login` is not set for `removed`, as the
person is no longer listed. A deleted organization, like a deleted team, reads
as everyone having left.

### Teams (`context` toolset)

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool |
|-------|------------------------|-------------------|-----------|------------|
| `teams.team.changed` | `org` | `org`, `team_id`, `slug`, `action` (`created`, `updated`, `deleted`) | `team:<org>:<team_id>:<action>:<batch>` | `get_teams` |
| `teams.membership.changed` | `org`, `team_slug`, optional `username` | `org`, `team_slug`, `action` (as for organizations), `user_id` or `invitation_id`, `login`, `role` (`member`, `maintainer`) | `team-membership:<org/team>:<…>:<action>:<batch>` | `get_team_members` |
| `teams.my_membership.changed` | none | `team_id`, `org`, `slug`, `action` (`added`, `removed`) | `my-team-membership:<team_id>:<action>:<batch>` | `get_teams` |
| `teams.repository.changed` | `org`, `team_slug` | `org`, `team_slug`, `action` (`added`, `removed`, `permission_changed`), `repository_id`, `repository`, `permission` | `team-repository:<org/team>:<repository_id>:<action>:<batch>` | `list_team_repositories` |

`teams.team.changed` reports a team edit (name, description, privacy,
notification setting, permission or parent) as `updated`. Members of child teams
count as members of the parent, as in the API.

`teams.membership.changed` reports `role` for members and for a person added or
removed, but not for an invitation, whose API role is the person's role in the
organization, not the team. Unlike `get_team_members`, it is not limited to the
first 100 members. When a team is deleted (or any `404`, including a team the
caller can no longer see), the next poll of `teams.membership.changed` and
`teams.repository.changed` reports every member, invitation and repository as
removed or closed instead of failing with `NotFound`; the first poll of a team
that does not exist still fails.

### Users (`users` and `context` toolsets)

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool |
|-------|------------------------|-------------------|-----------|------------|
| `users.follower.changed` | optional `username` (the authenticated user by default) | `username`, `action` (`gained`, `lost`), `user_id`, `login` | `users.follower.changed:<username>:<user_id>:<action>:<batch>` | `search_users` |
| `users.following.changed` | optional `username` | `username`, `action` (`followed`, `unfollowed`), `user_id`, `login` | `users.following.changed:<username>:<user_id>:<action>:<batch>` | `search_users` |
| `users.profile.changed` | optional `username` | `username`, `user_id`, `field` | `profile:<username>:<field>:<batch>` | `get_me` |

`users.profile.changed` watches `login`, `name`, `company`, `blog`, `location`,
`email`, `hireable`, `bio` and `twitter_username`, and for the authenticated
user `two_factor_authentication` and `plan` (by name). Each changed field is its
own occurrence and never carries its value. A user who is renamed or deleted can
no longer be found by login, and the subscription then fails with `NotFound`.

### Governance (`governance` toolset)

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool |
|-------|------------------------|-------------------|-----------|------------|
| `governance.ruleset.changed` | `level` (`repository`, `organization`, `enterprise`) with `owner` and `repo`, `org` or `enterprise` | `level`, `scope`, `ruleset_id`, `action` (`created`, `updated`, `deleted`), `enforcement` | `ruleset:<id>:created:<created_at unix>`, `ruleset:<id>:updated:<updated_at unix>:<batch>`, `ruleset:<id>:deleted` | `repository_ruleset_read` |
| `governance.rule_suite.evaluated` | `level` (`repository`, `organization`) with `owner` and `repo` or `org`, optional `result` (`pass`, `fail`, `bypass`) | `level`, `scope`, `rule_suite_id`, `result`, `evaluation_result`, `before_sha`, `after_sha`, `repository_id`, `repository`, `actor_id` | `rule-suite:<id>` | `repository_ruleset_read` |
| `governance.custom_property.changed` | `level` (`organization`, `enterprise`) with `org` or `enterprise` | `level`, `scope`, `property_name`, `action` (`created`, `updated`, `deleted`) | `custom-property:<scope>:<name>:<action>:<batch>` | `custom_properties_read` |
| `governance.repository_properties.changed` | `owner`, `repo` | `owner`, `repo`, `property_name`, `action` (`set`, `updated`, `unset`) | `repo-property:<owner/repo>:<name>:<action>:<batch>` | `custom_properties_read` |

A repository is watched for the rulesets defined on it; rulesets it inherits
from its organization are watched at the organization level. Reading rule
suites needs administrator access. The enterprise ruleset endpoints are not in
the public REST description and have not been run against a live enterprise.

The ruleset list shows neither rules, conditions nor bypass actors, and
`updated_at` has one-second resolution, so each poll also reads every listed
ruleset by ID and compares all of it; a poll makes up to 1 + N requests.
GitHub allows 75 rulesets per repository or organization; more than 100 fails
the poll with `tracked_set_size`. A read that fails fails the poll rather than
reporting a change. A ruleset that is listed but answers `404` is not reported created or
deleted until the list says so. The batch number in an `updated` `eventId`
tells two edits within one second apart.

`governance.rule_suite.evaluated` keeps a position in time. Suites are listed
newest first, so when more are listed than a poll reads (5 pages), the poll is
`truncated` only if the suites it read do not reach back past the position.
Once a poll has read everything listed, the position moves to ten minutes
behind GitHub's clock, so a quiet feed does not age out of the month the API
lists. A suite listed more than ten minutes after its `pushed_at` could be
missed; how soon after a push a suite is listed has not been measured.

## Set events and their cursors

Most of these events have no change feed in the REST API, only the current
members, teams, rulesets or followers. Each poll of such a *set event* reads
the current set and reports what differs from the set remembered in the
client's cursor, so a change is reported exactly once however many polls were
missed, but a change and its reversal between two polls (such as a member
removed and re-added) are not reported.

- A set too large for the cursor (more than about 900 bytes encoded: a few
  hundred followers, or some fifty teams or rulesets) is held in server
  memory, and the cursor carries a reference tied to the subscription. If that
  set is gone (a restart, eviction, or a request that reached another replica
  of a multi-instance HTTP deployment), the poll restarts from the current set
  and reports `truncated: true`.
- In-memory sets are evicted least recently used first; one caller may hold at
  most 64 sets and 100000 entries of the 256 sets and 250000 entries the
  process holds, so a caller that polls a great deal evicts its own older sets
  first.
- Changes are reported oldest first by the time the API gives for them, and
  in key order otherwise. Only rulesets have such a time (`updated_at`); other
  changes are stamped with the time of the poll, so `maxAgeMs` skips only
  ruleset changes.
- `eventId`s end in a per-subscription batch number carried by the cursor, so
  polling again with the same cursor repeats the same `eventId`s, and two
  subscriptions to the same set never share them.
- At most 1000 entries are tracked (for memberships, members and invitations
  together, including invitations a cursor keeps while they cannot be listed).
  A larger set fails with `ResourceExhausted` (`tracked_set_size`); subscribe
  to one person with `username` (`orgs.membership.changed` and
  `teams.membership.changed`) when the organization or team is bigger.

## Webhook wake-up hints

With [webhook forwarding](../feature-flags.md#webhook-forwarding-stdio-optional),
these deliveries wake polls early. Organization hooks need an organization
owner's token with `admin:org_hook`.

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

A team's members include those of its child teams, so a membership change or a
team move or deletion can change its ancestors' members, which a delivery does
not name; hence the last row. An organization delivery only wakes
subscriptions to that organization, and a repository delivery only that
repository's.

These are not forwarded, so their events are polled:

- Notifications, thread and repository subscriptions, followers, following,
  profiles, rule suites, and a user's own organization and team memberships have
  no webhook.
- Enterprise rulesets and custom properties: the forwarder does not create
  enterprise hooks.
- `member` is for repository collaborators, not organization members.
- Changes with no delivery of their own, such as a member's organization role
  or a team member becoming a maintainer, are seen at the five-minute
  reconciliation.

## Limits and what polling cannot tell apart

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
  reported, and invitations that were pending stay pending until the list can
  be read again and shows what happened to them. An invitation first seen once
  access appears is reported as `invited`.
- **No names for leavers.** Members, followers, teams and repositories that
  left are reported by ID, because they are no longer listed.

## What is not covered

- The enterprise audit log, which would give a complete organization change
  feed but is Enterprise-only.
- Data that no tool of these toolsets reads or acts on: pending repository
  invitations for the user, blocked users, and account credentials such as
  emails and keys (the last deliberately, as they are sensitive). Notifications
  for those arrive through `notifications.inbox.updated`.
- Search results (`search_users`, `search_orgs`), which are queries, not objects
  with a lifecycle.
