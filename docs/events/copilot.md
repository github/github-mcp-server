# Copilot events

These [MCP events](../feature-flags.md#mcp-events) let a client wait for the
Copilot coding agent, Copilot code review and agent automations instead of
looping on `get_copilot_task_status`, `list_automations` and similar reads.
Payloads never carry titles, prompts, branch names or actors.

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool |
|-------|------------------------|-------------------|-----------|------------|
| `copilot.task.updated` | `task_id` | `task_id`, `state`, `archived` | `<task_id>:task:<state>:<task updated_at>`, or the same with `:archived` or `:unarchived` when only archiving changed | `get_copilot_task_status` |
| `copilot.task.completed` | `task_id` | `task_id`, `state` (`completed`, `failed`, `timed_out` or `cancelled`) | same as above | `get_copilot_task_status` |
| `copilot.task.pull_request_opened` | `task_id` | `task_id`, `pull_request_id`, `pull_request_node_id` | `<task_id>:pull:<pull_request_id>` | `get_copilot_task_status` |
| `copilot.session.activity` | `task_id`, `session_id` | `session_id`, `activity` (`started` or `failed`) | `<session_id>:activity:<activity>:<timestamp>` | `get_copilot_task_status` |
| `copilot.session.completed` | `task_id` | `task_id`, `session_id`, `state` | `<task_id>:session:<session_id>:<state>:<timestamp>` | `get_copilot_task_status` |
| `copilot.issue.pull_request_opened` | `owner`, `repo`, `issue_number` | `issue_number`, `pull_number` | `copilot-pr:<owner>/<repo>#<issue>:<pull>` | `issue_read` |
| `copilot.code_review.completed` | `owner`, `repo`, `pull_number` | `pull_number`, `review_id`, `state` | `copilot-review:<review_id>` | `pull_request_read` |
| `copilot.automation.created` | `owner`, `repo` | `automation_id` | `automation:<id>:created` | `list_automations` |
| `copilot.automation.changed` | `owner`, `repo`, `automation_id` | `automation_id`, `action` (`edited` or `deleted`), `revision_number` for edits | `automation:<id>:revision:<n>` or `automation:<id>:deleted` | `get_automation` |

`task_id` is the ID returned by `run_automation` and `get_copilot_task_status`;
subscribe to the task and session events to follow an automation run. The task
and session events use the argument schemas, payload shapes and event IDs the
hosted GitHub MCP server uses for the same names; only delivery differs.

## Availability

All gating tools only read, so the events are offered in read-only mode, and
excluding a tool that starts the work (such as `assign_copilot_to_issue`)
changes nothing.

- The task, session and automation events need the `agent_automations` feature
  flag and the `copilot_automations` toolset.
- `copilot.issue.pull_request_opened` needs `issue_read` (the `issues` toolset)
  and `copilot.code_review.completed` needs `pull_request_read` (the
  `pull_requests` toolset). The `copilot` toolset alone offers neither.
- Lockdown mode withholds both: it filters what `issue_read` and
  `pull_request_read` return by the author's access to the repository, and the
  pollers cannot apply that filter.

## Tasks and sessions

The agent tasks API reports a state for a task and for each of its sessions:
`queued`, `in_progress`, `waiting_for_user`, `idle`, `completed`, `failed`,
`timed_out` and `cancelled`. Archiving is separate: the task carries an
`archived_at` time and keeps its state.

- `copilot.task.updated` reports every state change of the task, including
  `waiting_for_user` and `idle`, which mean the agent is paused until somebody
  responds. Archiving or restoring a task with its state unchanged is reported
  with `archived` true or false and an event ID ending `:archived` or
  `:unarchived`; it never produces `copilot.task.completed`.
- `copilot.task.completed` reports only the end of the whole task (`completed`,
  `failed`, `timed_out` or `cancelled`), archived or not. `idle` and
  `waiting_for_user` are **not** terminal, and a session ending does not end
  the task. `canceled` and any letter case are accepted as `cancelled`; the
  payload's `state` is the one the API reported.
- `copilot.session.completed` reports each session that reaches one of those
  four states, once, so a task can produce several before, or without,
  `copilot.task.completed`. Sessions that had ended before you subscribed are
  not replayed.
- `copilot.session.activity` reports `started` when the session leaves
  `queued`, and `failed` when it fails.
- `copilot.task.pull_request_opened` reports a pull request appearing among a
  task's artifacts, by database and GraphQL node ID (task artifacts carry no PR
  number). Its timestamp is the task's last update, as artifacts carry no time.

## Issues, pull requests and reviews

- `copilot.issue.pull_request_opened` fires when the Copilot coding agent opens a
  pull request in the same repository that references the issue (as after
  `assign_copilot_to_issue` or `assign_copilot_to_issue_with_intent`). The
  agent is recognised by the GitHub App the pull request was created through
  (`copilot-swe-agent`), not by its author, which is the person who assigned the
  work; a pull request authored by the `Copilot` bot account is accepted too.
  Any other cross-reference is ignored. Subscribing to a pull request number
  fails with `NotFound`.
- `copilot.code_review.completed` fires once per review Copilot code review
  submits; a review requested later reports again under its own review ID.
  While a Copilot review is pending (only its author can see one, so this is
  rare) the reviews after it wait, and all are reported once it is submitted or
  deleted.

## Automations

- `copilot.automation.created` fires when a new automation appears in a
  repository's automation list.
- `copilot.automation.changed` fires for each edit, identified by the revision
  it created, so several edits between polls stay separate. A deletion fires
  once with `action: "deleted"`, after which the subscription makes no further
  requests. Subscribing to an automation that does not exist fails with
  `NotFound`.

## Cost and limits

Polls that watch the same task share one read of it for a few seconds. The
agent tasks and automations endpoints send no validators, so every poll of them
costs a request; the tasks endpoint is rate limited to about 60 requests a
minute. While a task is `queued` or `in_progress`, `nextPollMs` is 15 seconds.

A subscription that would have to drop something to fit its cursor fails with
`ResourceExhausted` (after delivering the events already found) instead of
missing or repeating events: more than 32 Copilot pull requests referencing one
issue, or more than 64 pull request artifacts on one task. An automation that
first appears with the same creation time as one already reported and a lower
ID is missed.

## Not covered

- **Intermediate task states.** `copilot.task.updated` sees the state at each
  poll; a task that moves through two states between polls reports the later
  one.
- **Undocumented states** are passed through by `copilot.task.updated` but never
  count as terminal for `copilot.task.completed` or `copilot.session.completed`.
- **`turn_ended`** (documented for `copilot.session.activity` on the hosted
  server) is never emitted: REST exposes `idle` but does not document it as the
  end of a turn. `copilot.task.updated` reports `idle` and `waiting_for_user`.
- **`copilot.job.updated` and `copilot.automation_run.updated`** are not
  offered: no tool here calls the Copilot jobs service, and REST has no
  automation-run outcome. A task's state is not a run verdict (a completed task
  can hold a failed session, and most tasks end `idle`); `copilot.task.updated`
  covers the job lifecycle for any task ID.
- **Issue intents** recorded by `assign_copilot_to_issue_with_intent` cannot be
  read back. The assignment shows up in `issues.lifecycle.changed` (`assigned`)
  and `copilot.issue.pull_request_opened`.
- **Copilot Spaces** have no events: Spaces is a remote-only toolset here,
  with no tool and no public REST endpoint to poll.
- **Branch artifacts** of a task are not reported, only pull requests.
- **Automation deletions** are reported only to a subscription to that one
  automation, not by `copilot.automation.created`.
- **Webhook forwarding** does not apply; Copilot events are always polled.
