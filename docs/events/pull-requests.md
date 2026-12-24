# Pull request events

Enable [MCP events](../feature-flags.md#mcp-events) and the `pull_requests` toolset.
These poll-only events require `pull_request_read` and are unavailable in lockdown mode.
Repository-wide lifecycle subscriptions also require `list_pull_requests`.
Start with a null cursor, read current state with the tool, then
poll using the returned cursor. For example, to watch reviews on PR 9:

```json
{"name":"pull_requests.review.changed","arguments":{"owner":"octo","repo":"widgets","pull_number":9},"cursor":null}
```

`pull_requests.lifecycle.changed` takes just `owner` and `repo` and covers the
whole repository. The other four events require `pull_number` as well. All
payloads include `pull_request_id` (the numeric PR ID, not the issue ID or PR
number) and `action`. They omit titles, bodies, actors and branch names.

| Event | Actions | Other data | REST source |
|---|---|---|---|
| `pull_requests.lifecycle.changed` | `opened`, `ready_for_review`, `converted_to_draft`, `closed` (unmerged), `merged` | `pull_number`, `draft` when known | Pulls sorted by creation, including closed PRs, and repository issue events filtered to PRs |
| `pull_requests.review.changed` | `submitted`, `dismissed` | `review_id`, `state` (`approved`, `changes_requested`, `commented`, `dismissed`) | PR timeline `reviewed` and `review_dismissed` records; pending reviews are excluded |
| `pull_requests.timeline.changed` | `reopened`, `review_requested`, `review_request_removed`, `head_ref_deleted`, `head_ref_restored`, `head_ref_force_pushed` | `reviewer_id` or `team_id` for review requests, when available | PR timeline |
| `pull_requests.state.changed` | `edited`, `synchronize`, `auto_merge_enabled`, `auto_merge_disabled`, `mergeability_changed` | `head_sha` for synchronization; `mergeable` and, when available, `mergeable_state` for mergeability | One GET of the PR compares title, body, base ref, head SHA, auto-merge and mergeability with the previous poll |
| `pull_requests.review_comment.changed` | `created`, `updated` | `comment_id`, `review_id` and `in_reply_to_id` when present | Inline review comments and replies sorted by update time |

## Sources and identifiers

- Opening uses `pull:<id>:opened`; timeline and issue events use
  `pull-event:<event_id>`; review submissions use `pull-review:<review_id>`.
  A merge's accompanying close record does not produce another close.
- State changes use `pull:<id>:<action>:<digest>`. A head update, whether a push
  or an update from the base branch, reports `synchronize`; REST does not tell
  us which operation changed the SHA. GitHub may return `null` while calculating
  mergeability. The poller waits for a known result and timestamps that change
  at observation because checks can change it without updating the PR.
- Comments use `pull-comment:<comment_id>:<updated_at_seconds>`. Updates report
  a new timestamp, not necessarily a body edit. While draining `hasMore`, the
  poller tracks delivered creations so later edits report `updated`. If the
  creation history and timestamp boundaries exceed 64 IDs, the poller sets
  `truncated` and uses the latest update cutoff for the next batch.
  Deleted comments disappear from the list. REST exposes neither a deletion
  history nor a review thread's resolved flag, so there are no deletion,
  resolved or unresolved occurrences.
  Use `pull_request_read` with `get_review_comments` for current thread state.
- Snapshots cannot recover intermediate states between polls. Changes within
  one timestamp tick can coalesce. Polls use ETags or Last-Modified when
  available and respect `X-Poll-Interval`. Each feed reads at most five pages
  of 100 items per poll. Lifecycle polls look up at most five additional PRs to
  resolve IDs. Drain `hasMore` promptly and re-read state if `truncated` is set,
  for example when activity pushes a cursor outside a newest-first window.
- Timeline polls recheck pages that can contain events in the checkpoint
  second, even if the last page is unchanged. Review polls also revisit pages
  with pending reviews and report `truncated` if a review may have shifted
  to an unread page or the five-page limit prevents checking it. If the initial
  poll cannot locate the end within five pages, it returns `ResourceExhausted` rather than
  replaying history. A later poll that cannot recover its boundary reports
  `truncated`. Each feed tracks up to 24 distinct IDs at its checkpoint
  second; exceeding that limit also reports `truncated` because a late event
  with a lower ID could be missed.
- With [forwarding](../feature-flags.md#webhook-forwarding-stdio-optional), pull
  request, review, review comment and review thread webhooks are wake-up hints
  only. Thread resolution may affect mergeability. Changes without a matching
  delivery, such as a change in checks, may wait for periodic reconciliation.
