# Pull request events

Enable [MCP events](../feature-flags.md#mcp-events) and the `pull_requests` toolset.
These events require `pull_request_read` and are unavailable in lockdown mode.
Repository-wide lifecycle subscriptions also require `list_pull_requests`.

`pull_requests.lifecycle.changed` takes just `owner` and `repo` and covers the
whole repository. The other four events require `pull_number` as well. All
payloads include `pull_request_id` (the numeric PR ID, not the issue ID or PR
number) and `action`, and omit titles, bodies, actors and branch names.

| Event | Actions | Other data | REST source |
|---|---|---|---|
| `pull_requests.lifecycle.changed` | `opened`, `ready_for_review`, `converted_to_draft`, `closed` (unmerged), `merged` | `pull_number`, `draft` when known | Pulls sorted by creation, including closed PRs, and repository issue events filtered to PRs |
| `pull_requests.review.changed` | `submitted`, `dismissed` | `review_id`, `state` (`approved`, `changes_requested`, `commented`, `dismissed`) | PR timeline `reviewed` and `review_dismissed` records; pending reviews are excluded |
| `pull_requests.timeline.changed` | `reopened`, `review_requested`, `review_request_removed`, `head_ref_deleted`, `head_ref_restored`, `head_ref_force_pushed` | `reviewer_id` or `team_id` for review requests, when available | PR timeline |
| `pull_requests.state.changed` | `edited`, `synchronize`, `auto_merge_enabled`, `auto_merge_disabled`, `mergeability_changed` | `head_sha` for synchronization; `mergeable` and, when available, `mergeable_state` for mergeability | One GET of the PR compares title, body, base ref, head SHA, auto-merge and mergeability with the previous poll |
| `pull_requests.review_comment.changed` | `created`, `updated` | `comment_id`, `review_id` and `in_reply_to_id` when present | Inline review comments and replies sorted by update time |

## Identifiers and limits

- Opening uses `pull:<id>:opened`; timeline and issue events use
  `pull-event:<event_id>`; review submissions use `pull-review:<review_id>`.
  A merge's accompanying close record does not produce another close.
- State changes use `pull:<id>:<action>:<digest>`. A head update, whether a push
  or an update from the base branch, reports `synchronize`; REST does not say
  which operation changed the SHA. GitHub may return `null` while calculating
  mergeability; the poller waits for a known result and dates that change at
  observation, because checks can change it without updating the PR.
- Comments use `pull-comment:<comment_id>:<updated_at_seconds>`. Updates report
  a new timestamp, not necessarily a body edit. If a `hasMore` drain must track
  more than 64 comment IDs, the poll sets `truncated` and continues from the
  latest update. REST exposes neither a deletion history nor a review thread's
  resolved flag, so there are no deletion, resolved or unresolved occurrences;
  use `pull_request_read` with `get_review_comments` for current thread state.
- Snapshots cannot recover intermediate states between polls, and changes
  within one timestamp tick can coalesce. Each feed reads at most five pages of
  100 items per poll, and lifecycle polls look up at most five additional PRs
  to resolve IDs.
- Review polls revisit pages with pending reviews and report `truncated` if a
  review may have shifted to an unread page or the five-page limit prevents
  checking it. If the initial poll cannot locate the end within five pages, it
  returns `ResourceExhausted` rather than replaying history; a later poll that
  cannot recover its boundary reports `truncated`. Each feed tracks up to 24
  distinct IDs at its checkpoint second; beyond that it reports `truncated`,
  because a late event with a lower ID could be missed.
- With [forwarding](../feature-flags.md#webhook-forwarding-stdio-optional), pull
  request, review, review comment and review thread webhooks wake polls. Thread
  resolution may affect mergeability. Changes without a matching delivery, such
  as a change in checks, may wait for periodic reconciliation.
