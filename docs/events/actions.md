# Actions events

Served with the `events` feature flag; see [MCP events](../feature-flags.md#mcp-events).

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool |
|-------|------------------------|-------------------|-----------|------------|
| `actions.workflow_run.requested`, `actions.workflow_run.in_progress` | `owner`, `repo`, optional `run_id` | `owner`, `repo`, `run_id`, `run_attempt`, `status` | `<event>:<run_id>:<run_attempt>` | `actions_get` |
| `actions.workflow_run.completed` | `owner`, `repo`, optional `run_id` | `owner`, `repo`, `run_id`, `run_attempt`, `status`, `conclusion` when available | `actions-run:<run_id>:<run_attempt>` | `actions_get` |
| `actions.workflow_dispatch.completed` | `owner`, `repo`, optional `run_id` | Same as run completion, only for `workflow_dispatch` runs | `<event>:<run_id>:<run_attempt>` | `actions_get` |
| `actions.workflow_job.queued`, `actions.workflow_job.waiting`, `actions.workflow_job.in_progress`, `actions.workflow_job.completed` | `owner`, `repo`, `job_id` | `owner`, `repo`, `job_id`, `status`, `previous_status`, optional `conclusion` | `<event>:<job_id>:<transition>` | `actions_get` |
| `actions.check_run.changed`, `actions.check_suite.changed` | `owner`, `repo`, `check_run_id` or `check_suite_id` respectively | `owner`, `repo`, the same ID, `status`, `previous_status`, optional `conclusion` | `<event>:<id>:<transition>` | `actions_get` |
| `actions.deployment.created` | `owner`, `repo` | `owner`, `repo`, `deployment_id` | `<event>:<deployment_id>` | `actions_get` |
| `actions.deployment_status.created` | `owner`, `repo`, `deployment_id` | `owner`, `repo`, `deployment_id`, `status_id`, `state` | `<event>:<status_id>` | `actions_get` |

A run completes once per attempt, so a rerun reports again with a higher
`run_attempt` and a new `eventId`. Repository-wide watches (runs or dispatches
without `run_id`, and `actions.deployment.created`) also require `actions_list`.

## Limits

- **Runs:** Without `run_id`, the 30 most recently created runs in the
  repository are watched. This window can miss reruns of older runs;
  `truncated` signals detected gaps, including pending runs falling out of the
  window. With `run_id`, earlier attempts are caught up via the run attempts
  API. A new run or attempt counts as `requested` even if already running when
  first observed after subscription. `in_progress` requires observing that
  state: cancellation before execution is possible.
- **Dispatches:** Watches runs with `event=workflow_dispatch`, including
  reruns, and reports the run ID and conclusion, not the inputs. A dispatch
  accepted without a run ID cannot be correlated to a particular request when
  several dispatches overlap. Use `run_id` if known.
- **Jobs and checks:** Jobs report entry into the selected state; check suites
  report status changes and check runs also report conclusion changes.
  `previous_status` is the previous observed state. These APIs have no
  transition log, so a state that starts and ends between polls can be missed.
  A conclusion-only edit uses `updated_at`, not the original completion time;
  with no change time from GitHub, the timestamp is the observation time.
  GitHub supplies no transition ID, so `<transition>` includes the cursor
  stream's ID and a revision that advances with each observed change:
  deduplicate within one cursor stream. A null cursor starts a new stream.
- **Deployments:** Watch new deployments in the repository, then use a
  `deployment_id` to watch its status records, including repeated states.
  Each poll reads at most five pages of 100 records; older unseen records
  beyond that cause `truncated: true`.

## Webhook forwarding

With [webhook forwarding](../feature-flags.md#webhook-forwarding-stdio-optional),
the repository's hook subscribes to `workflow_run`, `workflow_job`,
`deployment` and `deployment_status`. Run completions also wake dispatch
watches. Because GitHub skips the `requested` webhook on reruns, later run
actions also wake earlier milestones. Job actions wake all interests in that
job so the next poll can track `previous_status`. Check runs and suites keep
polling REST even when forwarding is active: GitHub does not send a webhook for
every change, such as entering `in_progress`.
