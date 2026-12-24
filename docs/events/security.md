# MCP events: security

With [MCP events](../feature-flags.md#mcp-events) on, these events report the
lifecycle of the alerts and advisories the security toolsets read, so an agent
can wait for "a code scanning alert on this repository was fixed" instead of
looping over a list tool. Each alert family has one event whose payload names
the transition in `action`, so a subscription follows every transition or only
the ones in its `actions` list:

```json
{"name":"dependabot.alert.changed","arguments":{"owner":"octo","repo":"widgets","actions":["fixed","dismissed"]},"cursor":null,"maxEvents":50}
```

| Event | Subscription arguments | `action` | Needs tool |
|-------|------------------------|----------|------------|
| `code_scanning.alert.changed` | `owner`, `repo`, optional `actions` | `created`, `fixed`, `dismissed`, `reopened` | `list_code_scanning_alerts` |
| `code_scanning.alert.appeared_in_branch` | `owner`, `repo`, `ref` | (none: appearance only) | `list_code_scanning_alerts` |
| `secret_scanning.alert.changed` | `owner`, `repo`, optional `actions`, optional `secret_types` | `created`, `resolved`, `reopened`, `validity_changed`, `push_protection_bypassed` | `list_secret_scanning_alerts` |
| `dependabot.alert.changed` | `owner`, `repo`, optional `actions` | `created`, `fixed`, `dismissed`, `auto_dismissed`, `reopened` | `list_dependabot_alerts` |
| `security_advisories.repository_advisory.changed` | `owner`, `repo`, optional `actions` | `created`, `published`, `updated`, `closed`, `withdrawn` | `list_repository_security_advisories` |
| `security_advisories.global_advisory.changed` | `ecosystem` and/or `affects`; optional `severity`, `type`, `actions` | `published`, `updated`, `withdrawn` | `list_global_security_advisories` |
| `code_quality.finding.created` | `owner`, `repo` | (creation only) | `list_code_quality_findings` |

## Payloads and identifiers

Alert and advisory text, rule messages, file paths and actors are never
included; read the object with the matching tool, using the number or GHSA ID in
the payload.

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
identifiers.

`state` is the alert's state when the poll read it, so an earlier transition can
carry a later state. Use `action` for what happened and the list tool for what
is true now.

`secret_types` takes the secret types to include (at most 20, lowercase
identifiers such as `password`). The API lists its default patterns without
being asked and lists generic patterns, such as passwords, only when they are
named, so a subscription that must follow them names them here.

**Secret scanning never carries the secret.** The request asks the API not to
send it (`hide_secret=true`), and the payload has no field for it or for where
it was found.

## How transitions are detected

Every transition GitHub dates (`created_at`, `fixed_at`, `dismissed_at`,
`auto_dismissed_at`, `resolved_at`, `push_protection_bypassed_at`, and for
advisories `published_at`, `closed_at` and `withdrawn_at`) becomes an
occurrence, reported oldest first; a burst inside one second is neither repeated
nor skipped when a poll or `maxEvents` falls in the middle of it. The rest is
bounded:

- `reopened` (all alert families) and `validity_changed` (secret scanning) have
  no timestamp. They are found by comparing an alert's state with a ledger, in
  the cursor, of the 40 most recently updated alerts, and dated by the alert's
  `updated_at`. An alert closed and reopened between two polls, or not among the
  40 when the subscription last read, is not reported as reopened.
- Transitions read but not delivered because of `maxEvents` stay pending in the
  cursor. If the alert changes again or leaves the list before the next poll,
  or more than 40 alerts are pending, the poll sets `truncated: true` instead.
- Only transitions a subscription asked for can make a poll `truncated` because
  of `maxAgeMs`; others are passed over silently.
- Advisory `updated` is reported when `updated_at` is later than the last dated
  lifecycle step, so publishing is not also an update. A published advisory
  that has a `withdrawn_at` is `withdrawn`, whatever `state` says.
- `code_scanning.alert.appeared_in_branch` compares the open alerts of one `ref`
  poll to poll, because GitHub does not date an alert appearing on another ref.
  It is dated when observed; an alert that leaves the ref and returns is
  reported again. A ref with more than 150 open alerts fails with
  `ResourceExhausted`. Undelivered appearances are kept in the cursor; one whose
  alert has left the ref by the next poll is a gap (`truncated`). Its `eventId`
  uses the ref, an epoch (the API's time when the subscription started) and a
  generation (the number of polls that saw an alert leave the ref), not the
  commit, so an alert re-analysed at a new commit is the same occurrence, while
  one that leaves and returns, or a later subscription, gets a new identifier.
- `code_quality.finding.created` reads open and dismissed findings, so a finding
  created and dismissed between two polls is still reported.
- `code_scanning.alert.changed` covers the default branch only; use
  `appeared_in_branch` for other refs.

A poll never moves its position ahead of the API's clock less one minute. So a
transition that became listable more than a minute after its date is not seen,
and nor is one that becomes visible, within the same second, with a timestamp
earlier than one already delivered.

## Limits

- A poll reads at most 3 pages of 100 items. If more changed than that, the
  oldest changes are out of reach and the poll sets `truncated: true`. This
  holds for the global advisory feed too, which asks only for what changed since
  its position: an advisory's transitions can be older than the update that
  lists it, so the feed is read newest first and a gap is reported, not skipped.
- `nextPollMs` follows the API's `X-Poll-Interval` when it sends one, and is
  30 seconds otherwise. Missing or hidden resources are `NotFound`, and a token
  that cannot read the alerts is `Forbidden`.
- The code quality findings API needs write access to the repository, so
  `code_quality.finding.created` fails with `Forbidden` or `NotFound` for a
  caller who lacks it. It could not be exercised against the live API (the
  response shape is that of `list_code_quality_findings`), so it is covered by
  recorded fixtures only.
- While information flow control labels (`ifc_labels`) are enabled, these
  events are not served: a poll fails with `Unsupported` and
  `{"reason":"ifc_labels"}` and reads nothing, because a poll result cannot yet
  carry the private-security-data label the matching tools apply.

## Webhook forwarding

With [webhook forwarding](../feature-flags.md#webhook-forwarding-stdio-optional),
`code_scanning_alert`, `secret_scanning_alert` and `dependabot_alert` deliveries
(any action) wake the matching subscriptions of the repository; code scanning
deliveries wake both code scanning events. Whether a validity change or a push
protection bypass is delivered as one of the `secret_scanning_alert` actions
(`created`, `resolved`, `reopened`, `validated`) was not verified, so those two
are only as prompt as polling. The other events are always polled:
`repository_advisory` is sent only when an advisory is reported or published,
code quality findings have no webhook, and the global advisory database is not
tied to a repository.

## Gaps

| Lifecycle | Status |
|-----------|--------|
| Code scanning: created, fixed, dismissed | Exact, from the alert's own timestamps. |
| Code scanning: reopened | Detected from the ledger; not exhaustive. |
| Code scanning: appeared in a branch | Observed appearance, dated at observation, limited to 150 open alerts per ref. |
| Secret scanning: created, resolved, push protection bypassed | Exact, from the alert's own timestamps. |
| Secret scanning: reopened, validity changed | Detected from the ledger; dated by `updated_at`; not exhaustive. |
| Dependabot: created, fixed, dismissed, auto-dismissed | Exact, from the alert's own timestamps. |
| Dependabot: reopened | Detected from the ledger; not exhaustive. |
| Repository advisories: created, published, closed, withdrawn, updated | Exact where GitHub dates the step; `updated` is inferred from `updated_at`. |
| Global advisories: published, updated, withdrawn | Not tied to a repository. Whether an advisory affects *this repository* is what `dependabot.alert.changed` reports. |
| Code quality: created | Exact for findings the API lists, which includes dismissed ones. Dismissal and fixing are not reported: the findings API does not date dismissals and does not return fixed findings. |
