# MCP events: security

The security events extend the [MCP events](../feature-flags.md#mcp-events)
(`events` feature flag, off by default) with the lifecycle of the alerts and
advisories that the security toolsets read, so an agent can wait for "a code
scanning alert on this repository was fixed" instead of looping over a list
tool. They follow the same rules as the other events: poll delivery only,
`cursor: null` starts from now, cursors are opaque and bound to their
subscription, and an event is offered only when the tool that reads the same
data is available to the connection.

```bash
github-mcp-server stdio --features=events --toolsets=code_security,secret_protection,dependabot,security_advisories,code_quality
```

## Events

Event names are `<area>.<object>.<transition>`. Each alert family has one event
whose payload names the transition in `action`, as `issues.lifecycle.changed`
does, so a subscription follows every transition of a repository's alerts or
only the ones in its `actions` list. Every occurrence carries identifiers and
enumerated outcomes only. Alert and advisory text, rule messages, file paths,
and actors are never included, and a consumer reads the object with the matching
tool, using the number or GHSA ID in the payload, when it needs the details.

| Event | Subscription arguments | `action` | Needs tool | Source |
|-------|------------------------|----------|------------|--------|
| `code_scanning.alert.changed` | `owner`, `repo`, optional `actions` | `created`, `fixed`, `dismissed`, `reopened` | `list_code_scanning_alerts` | `GET /repos/{owner}/{repo}/code-scanning/alerts`, `sort=updated` |
| `code_scanning.alert.appeared_in_branch` | `owner`, `repo`, `ref` | (none: appearance only) | `list_code_scanning_alerts` | the same endpoint with `ref` and `state=open`, compared poll to poll |
| `secret_scanning.alert.changed` | `owner`, `repo`, optional `actions`, optional `secret_types` | `created`, `resolved`, `reopened`, `validity_changed`, `push_protection_bypassed` | `list_secret_scanning_alerts` | `GET /repos/{owner}/{repo}/secret-scanning/alerts`, `sort=updated`, `hide_secret=true` |
| `dependabot.alert.changed` | `owner`, `repo`, optional `actions` | `created`, `fixed`, `dismissed`, `auto_dismissed`, `reopened` | `list_dependabot_alerts` | `GET /repos/{owner}/{repo}/dependabot/alerts`, `sort=updated` |
| `security_advisories.repository_advisory.changed` | `owner`, `repo`, optional `actions` | `created`, `published`, `updated`, `closed`, `withdrawn` | `list_repository_security_advisories` | `GET /repos/{owner}/{repo}/security-advisories`, `sort=updated` |
| `security_advisories.global_advisory.changed` | `ecosystem` and/or `affects`; optional `severity`, `type`, `actions` | `published`, `updated`, `withdrawn` | `list_global_security_advisories` | `GET /advisories`, `sort=updated`, `updated=>=<position>` |
| `code_quality.finding.created` | `owner`, `repo` | (creation only) | `list_code_quality_findings` | `GET /repos/{owner}/{repo}/code-quality/findings`, read with `state=open` and `state=dismissed` |

```json
{"name":"dependabot.alert.changed","arguments":{"owner":"octo","repo":"widgets","actions":["fixed","dismissed"]},"cursor":null,"maxEvents":50}
```

Over Streamable HTTP, `owner` and `repo` are mirrored in `Mcp-Param-owner` and `Mcp-Param-repo` headers, as for the other events and for tools.

### Payloads and identifiers

| Event | Occurrence `data` | `eventId` |
|-------|-------------------|-----------|
| `code_scanning.alert.changed` | `owner`, `repo`, `alert_number`, `action`, `state`, `severity`, `dismissed_reason` | `code-scanning-alert:<owner>/<repo>:<number>:<action>:<unix seconds>` |
| `code_scanning.alert.appeared_in_branch` | `owner`, `repo`, `alert_number`, `ref`, `commit_sha` | `code-scanning-branch:<owner>/<repo>:<number>:<ref hash>:<epoch>:<generation>` |
| `secret_scanning.alert.changed` | `owner`, `repo`, `alert_number`, `action`, `state`, `secret_type`, `validity`, `previous_validity`, `resolution` | `secret-scanning-alert:<owner>/<repo>:<number>:<action>:<unix seconds>` |
| `dependabot.alert.changed` | `owner`, `repo`, `alert_number`, `action`, `state`, `severity`, `ecosystem`, `package`, `ghsa_id`, `dismissed_reason` | `dependabot-alert:<owner>/<repo>:<number>:<action>:<unix seconds>` |
| `security_advisories.repository_advisory.changed` | `owner`, `repo`, `ghsa_id`, `action`, `state`, `severity` | `repository-advisory:<owner>/<repo>:<ghsa>:<action>:<unix seconds>` |
| `security_advisories.global_advisory.changed` | `ghsa_id`, `cve_id`, `action`, `type`, `severity`, `packages` (at most 10 of `ecosystem`, `name`) | `global-advisory:<ghsa>:<action>:<unix seconds>` |
| `code_quality.finding.created` | `owner`, `repo`, `finding_number`, `state`, `severity` | `code-quality-finding:<owner>/<repo>:<number>` |

The unix second in an identifier is when GitHub dated the transition, so an
alert that is dismissed, reopened and dismissed again is three occurrences, and
the same transition read twice is one. Values that are not enumerations, such as
package names and secret types, are included only when they look like
identifiers. Everything else is left out.

`state` is the alert's state when the poll read it. For the transition that
last changed the alert it is that transition's outcome; when the alert changed
again between the transition and the poll, an earlier transition carries the
later state. Use `action` for what happened and the list tool for what is true
now.

`secret_types` takes the secret types to include (at most 20, lowercase
identifiers such as `password`). The API lists its default patterns without
being asked and lists generic patterns, such as passwords, only when they are
named in `secret_type`, so a subscription that must follow them names them here.

**Secret scanning never carries the secret.** The request asks the API not to
send it (`hide_secret=true`), the type the response is decoded into has no field
for it, and the payload has no field for it or for where it was found. A secret
scanning occurrence is a number, a type, a state and a validity.

## How transitions are detected

The REST list endpoints return alerts ordered by `updated_at`, newest first, and
every transition that GitHub dates (`created_at`, `fixed_at`, `dismissed_at`,
`auto_dismissed_at`, `resolved_at`, `push_protection_bypassed_at`, and for
advisories `published_at`, `closed_at` and `withdrawn_at`) becomes an
occurrence. A poll reads from the newest alert back to the subscription's
position and reports what happened after it, oldest first. The position is a
timestamp, an alert number and an order within the alert, so a burst of
transitions inside one second is neither repeated nor skipped when a poll or
`maxEvents` falls in the middle of it. A new subscription starts from the
server's own `Date` header, not the local clock, so skew between the two cannot
lose or replay an event.

A few transitions have no timestamp of their own, and they are the reason the
detection is bounded rather than exhaustive:

- `reopened` (all alert families) and `validity_changed` (secret scanning) are
  detected by comparing an alert's state with what the subscription last saw.
  The cursor therefore carries a small ledger (at most 40 alerts, a few hundred
  bytes) of the most recently updated alerts, and these two actions are
  reported for alerts in the ledger. They are dated by the alert's `updated_at`.
  An alert that is closed and reopened between two polls, or that was not
  among the 40 most recently updated when the subscription last read, is not
  reported as reopened. Poll at least as often as alerts change, and treat a
  `truncated` poll as a reason to re-read state with the list tool.
- Transitions that were read but not delivered, because `maxEvents` was
  reached, stay pending: the ledger keeps what the alert showed before them,
  marked with what it showed when they were read, and the next poll derives
  them again. If the alert changed again in between, or is no longer listed,
  they can no longer be told and the poll sets `truncated: true` once. More
  than 40 alerts awaiting delivery is also reported as `truncated`.
- Only transitions that a subscription asked for can make a poll `truncated`
  because of `maxAge`: a transition outside `actions` is passed over silently.
- `updated` for advisories is reported when an advisory's `updated_at` is later
  than its last dated lifecycle step, so publishing an advisory is not also
  reported as an update. A published advisory that has a `withdrawn_at` is
  `withdrawn`, whatever `state` says.
- `code_scanning.alert.appeared_in_branch` is a comparison, not a history. GitHub
  does not date the moment an alert appears on another ref, and an alert's
  `updated_at` does not change when it does, so the subscription tracks the open
  alerts of one `ref` and reports numbers that were not there on the previous
  poll. The occurrence is dated when it was observed. A ref with more than 150
  open alerts fails with `ResourceExhausted` instead of silently missing some,
  and an alert that stops being open on the ref and returns is reported again.
  Appearances that a poll saw and could not deliver because of `maxEvents` are
  kept in the cursor and reported by a later poll; one whose alert has left the
  ref by then is a gap (`truncated`). GitHub dates none of this, so the
  identifier is made of what the subscription knows: the ref, an epoch (the
  API's time when the subscription started) and a generation (the number of
  polls, kept in the cursor, that saw an alert leave the ref). The commit is not
  part of it, so an alert analysed again at a new commit between a poll and its
  retry is still the same occurrence, while an alert that leaves and returns,
  or a subscription started later, has an identifier of its own.
- `code_quality.finding.created` reads the open and the dismissed findings, so a
  finding that was created and dismissed between two polls is still reported.
  `state` is the one the finding had when it was read.

The position a poll leaves is the newest update it read to, never ahead of the
API's own clock less one minute. That bound is what keeps a poll from reading
the same quiet period or a run of updates that are not transitions again and
again. Its cost is a limit: a transition dated more than a minute before a poll
that only became listable after that poll is not seen.

`code_scanning.alert.changed` covers the default branch, which is what the list
endpoint reports without a `ref`. Use `appeared_in_branch` for other refs.

## Rate limit and sharing

- A poll reads a bounded number of pages (at most 3 of 100 items) and returns;
  a long backlog drains over successive polls with `hasMore` when `maxEvents`
  is the limit. If more changed than one poll can read, the oldest changes are
  out of reach and the poll sets `truncated: true`. This holds for the global
  advisory feed too, which asks the API only for what changed since the
  position (`updated=>=`): an advisory's own transitions can be older than the
  update that lists it, so the feed is read newest first and a gap is reported,
  not skipped silently.
- Every read of a page that has been read before is a conditional request
  (`If-None-Match`, or `If-Modified-Since`) made with the caller's own
  credentials. A quiet list answers `304 Not Modified`, which does not count
  against the primary rate limit, so polling an idle repository is almost free.
  A `304` is taken to mean that the page is what it was for these credentials,
  so the decoded page that is kept (in memory, per client, bounded) is handed
  back only after GitHub has confirmed it for the request being made; a page
  is never served from the cache without that round trip.
- Subscriptions that read the same list, such as one per `actions` value, share
  a request only when they ask at the same moment: reads that arrive while a
  request is in flight wait for it and share the next one, which begins after
  they asked, and a read never takes the answer to a request that began before
  it did. A later poll, including one a webhook delivery brought forward, always
  reads afresh. A read is never handed to a connection that uses a different
  client.
- `nextPollMs` follows the API's `X-Poll-Interval` when it sends one, and is
  30 seconds otherwise. Rate limiting is reported as `ResourceExhausted`,
  missing or hidden resources as `NotFound`, and a token that cannot read the
  alerts as `Forbidden`.
- Only the caller's own token is used, so a subscription never receives more
  than the matching tool returns.
- While information flow control labels (`ifc_labels`) are enabled, the security
  events are not served: a poll fails with `Unsupported` and
  `{"reason":"ifc_labels"}`, and reads nothing. The tools that read the same
  data label their results as private security data, and a poll result cannot
  carry a label yet, so serving it would hand that data to a client that treats
  an unlabelled result as public.

## Webhook forwarding

With [webhook forwarding](../feature-flags.md#webhook-forwarding-stdio-optional)
(the optional `events_forwarding` flag), the repository webhook the stdio
server creates also subscribes to `code_scanning_alert`, `secret_scanning_alert`
and `dependabot_alert`. A delivery of any action of these events marks the
matching subscriptions of that repository as possibly changed, and the next poll
reads the API; it never creates an occurrence, so `eventId`s and payloads are
those of polling. Code scanning deliveries wake both code scanning events. The
`secret_scanning_alert` webhook has `created`, `resolved`, `reopened` and
`validated` actions, but whether a validity change or a push protection bypass
is delivered as one of them was not verified, so those two are only as prompt as
polling. There is no repository webhook for the other events, which are always
polled: `repository_advisory` is sent only when an advisory is reported or
published, not for closing, withdrawing or editing one; code quality findings
have no webhook; and the global advisory database is not tied to a repository.

## Gaps

These are limits of what the APIs report, not choices:

| Lifecycle | Status |
|-----------|--------|
| Code scanning: created, fixed, dismissed | Exact, from the alert's own timestamps. |
| Code scanning: reopened | Detected from the ledger; not exhaustive (see above). |
| Code scanning: appeared in a branch | Observed appearance, dated at observation, limited to 150 open alerts per ref. |
| Secret scanning: created, resolved, push protection bypassed | Exact, from the alert's own timestamps. |
| Secret scanning: reopened, validity changed | Detected from the ledger; dated by `updated_at`; not exhaustive. |
| Dependabot: created, fixed, dismissed, auto-dismissed | Exact, from the alert's own timestamps. |
| Dependabot: reopened | Detected from the ledger; not exhaustive. |
| Repository advisories: created, published, closed, withdrawn, updated | Exact where GitHub dates the step; `updated` is inferred from `updated_at`. Always polled: the `repository_advisory` webhook does not cover closing, withdrawing or editing. |
| Global advisories: published, updated, withdrawn | Not tied to a repository, so a subscription names an ecosystem or packages. Whether an advisory affects *this repository* is what `dependabot.alert.changed` reports. |
| Code quality: created | Exact for findings the API lists, which includes dismissed ones. Dismissal and fixing are not reported as events: the findings API does not date dismissals and does not return findings once they are fixed. |

Smaller limits apply to every poller:

- A change that becomes visible with a timestamp earlier than one already
  delivered, within the same second, is not delivered; and, because a poll
  leaves its position a minute behind the API's clock, one that became listable
  more than a minute after its date is not delivered either.
- A transition read but not delivered stays pending in the cursor. If its alert
  changes again before the next poll, or its alert leaves the list, the poll
  reports `truncated`, not the transition.
- The code quality findings API needs write access to the repository, so
  `code_quality.finding.created` fails with `Forbidden` or `NotFound` for a
  caller who lacks it. It could not be exercised against the live API in
  development (the response shape is that of the existing
  `list_code_quality_findings` tool), so it is covered by recorded fixtures only.
- `secret_scanning.alert.changed` follows the secret types the API lists by
  default; generic patterns need `secret_types`. Validity changes and push
  protection bypasses have no webhook action that was verified to carry them.
- Results of these events do not carry information flow control labels, so they
  are not served while those labels are enabled (see above).
