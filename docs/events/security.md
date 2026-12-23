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
| `secret_scanning.alert.changed` | `owner`, `repo`, optional `actions` | `created`, `resolved`, `reopened`, `validity_changed`, `push_protection_bypassed` | `list_secret_scanning_alerts` | `GET /repos/{owner}/{repo}/secret-scanning/alerts`, `sort=updated`, `hide_secret=true` |
| `dependabot.alert.changed` | `owner`, `repo`, optional `actions` | `created`, `fixed`, `dismissed`, `auto_dismissed`, `reopened` | `list_dependabot_alerts` | `GET /repos/{owner}/{repo}/dependabot/alerts`, `sort=updated` |
| `security_advisories.repository_advisory.changed` | `owner`, `repo`, optional `actions` | `created`, `published`, `updated`, `closed`, `withdrawn` | `list_repository_security_advisories` | `GET /repos/{owner}/{repo}/security-advisories`, `sort=updated` |
| `security_advisories.global_advisory.changed` | `ecosystem` and/or `affects`; optional `severity`, `type`, `actions` | `published`, `updated`, `withdrawn` | `list_global_security_advisories` | `GET /advisories`, `sort=updated`, `updated=>=<position>` |
| `code_quality.finding.created` | `owner`, `repo` | (creation only) | `list_code_quality_findings` | `GET /repos/{owner}/{repo}/code-quality/findings` |

```json
{"name":"dependabot.alert.changed","arguments":{"owner":"octo","repo":"widgets","actions":["fixed","dismissed"]},"cursor":null,"maxEvents":50}
```

### Payloads and identifiers

| Event | Occurrence `data` | `eventId` |
|-------|-------------------|-----------|
| `code_scanning.alert.changed` | `owner`, `repo`, `alert_number`, `action`, `state`, `severity`, `dismissed_reason` | `code-scanning-alert:<owner>/<repo>:<number>:<action>:<unix seconds>` |
| `code_scanning.alert.appeared_in_branch` | `owner`, `repo`, `alert_number`, `ref`, `commit_sha` | `code-scanning-branch:<owner>/<repo>:<number>:<ref hash>:<commit>:<generation>` |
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
- `updated` for advisories is reported when an advisory's `updated_at` is later
  than its last dated lifecycle step, so publishing an advisory is not also
  reported as an update.
- `code_scanning.alert.appeared_in_branch` is a comparison, not a history. GitHub
  does not date the moment an alert appears on another ref, and an alert's
  `updated_at` does not change when it does, so the subscription tracks the open
  alerts of one `ref` and reports numbers that were not there on the previous
  poll. The occurrence is dated when it was observed. A ref with more than 150
  open alerts fails with `ResourceExhausted` instead of silently missing some,
  and an alert that stops being open on the ref and returns is reported again.
  GitHub dates none of this, so the identifier ends in a generation: the number
  of polls, kept in the cursor, that saw an alert leave the ref. An alert that
  returns at the same commit therefore has an identifier of its own.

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
- Every page of a list is requested with `If-None-Match` (or
  `If-Modified-Since`) once it has been read. A quiet list answers `304 Not
  Modified`, which does not count against the primary rate limit, so polling an
  idle repository is almost free. Only the decoded page is cached, in memory,
  per client (token), and the cache is bounded.
- Subscriptions that read the same list, such as one per `actions` value, share
  one request for a couple of seconds. A cached read is never handed to a
  connection that uses a different token.
- `nextPollMs` follows the API's `X-Poll-Interval` when it sends one, and is
  30 seconds otherwise. Rate limiting is reported as `ResourceExhausted`,
  missing or hidden resources as `NotFound`, and a token that cannot read the
  alerts as `Forbidden`.
- Only the caller's own token is used, so a subscription never receives more
  than the matching tool returns.

## Webhook forwarding

With [webhook forwarding](../feature-flags.md#webhook-forwarding-stdio-optional)
(the optional `events_forwarding` flag), the repository webhook the stdio
server creates also subscribes to `code_scanning_alert`, `secret_scanning_alert`,
`dependabot_alert` and `repository_advisory`. A delivery of any action of these
events marks the matching subscriptions of that repository as possibly changed,
and the next poll reads the API; it never creates an occurrence, so `eventId`s
and payloads are those of polling. Code scanning deliveries wake both code
scanning events. There is no repository webhook for code quality findings, and
the global advisory database is not tied to a repository, so those two events
are always polled.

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
| Repository advisories: created, published, closed, withdrawn, updated | Exact where GitHub dates the step; `updated` is inferred from `updated_at`. |
| Global advisories: published, updated, withdrawn | Not tied to a repository, so a subscription names an ecosystem or packages. Whether an advisory affects *this repository* is what `dependabot.alert.changed` reports. |
| Code quality: created | Exact. Dismissal and fixing are not reported: the findings API does not date dismissals and does not return findings once they are fixed. |

Two smaller limits apply to every poller: a change that becomes visible with a
timestamp earlier than one already delivered, within the same second, is not
delivered; and the code quality findings API needs write access to the
repository, so `code_quality.finding.created` fails with `Forbidden` or
`NotFound` for a caller who lacks it. The code quality poller could not be
exercised against the live API in development (the response shape is that of the
existing `list_code_quality_findings` tool), so it is covered by recorded
fixtures only.
