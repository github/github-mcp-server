# Copilot events

These events let a client wait for the Copilot coding agent, Copilot code review
and agent automations instead of looping on `get_copilot_task_status`,
`list_automations` and similar reads. They are part of [MCP
events](../feature-flags.md#mcp-events), so they need the `events` feature flag, are
delivered by polling only, and follow the same polling rules: `cursor: null`
starts from now, cursors are opaque and bound to their subscription, and
payloads carry identifiers and outcomes only, never titles, prompts, branch
names or actors.

```bash
github-mcp-server stdio --features=events,agent_automations --toolsets=copilot_automations,issues,pull_requests
```

## Events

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

`task_id` is the ID returned by `run_automation` and `get_copilot_task_status`.
`owner` and `repo` carry an `x-mcp-header` annotation, so an HTTP front end can
route a poll by header.

The task and session events use the argument schemas, payload shapes and event
IDs the hosted GitHub MCP server uses for the same names
(`copilot.task.completed`, `copilot.session.completed`,
`copilot.session.activity`); only how they are delivered differs.

## A task, a session and a pause are different things

The agent tasks API reports a state for a task and for each of its sessions:
`queued`, `in_progress`, `waiting_for_user`, `idle`, `completed`, `failed`,
`timed_out` and `cancelled`. Archiving is not one of them: the task carries a
separate `archived_at` time and keeps its state. The events keep these apart:

- `copilot.task.updated` reports every state change of the task, including
  `waiting_for_user` and `idle`, which mean the agent is paused until somebody
  responds. This is the one to use to know a task is queued, running, waiting
  for input or ended. A task being archived or restored with its state
  unchanged is reported too, with `archived` true or false and an event ID
  ending `:archived` or `:unarchived`; archiving is a person tidying up, not the
  task finishing, so it never produces `copilot.task.completed`.
- `copilot.task.completed` reports only the end of the whole task:
  `completed`, `failed`, `timed_out` or `cancelled`, whether or not it is
  archived. `idle` and `waiting_for_user` are **not** terminal, and a session
  ending does not end the task. The API spells the last state `cancelled`; the
  other spelling and any letter case are accepted as the same state, and the
  `state` in the payload is the one the API reported.
- `copilot.session.completed` reports each session of the task that reaches one
  of those four states, once. A task with several sessions can produce several
  of these before, or without, `copilot.task.completed`. Sessions that had
  already ended when you subscribed are not replayed.
- `copilot.session.activity` follows one session: `started` when it leaves
  `queued`, and `failed` when it fails.
- `copilot.task.pull_request_opened` reports a pull request appearing among a
  task's artifacts. The task reports the pull request's database ID and GraphQL
  node ID, not its number; the event's timestamp is the task's last update
  because artifacts carry no time of their own.

For an automation run, `run_automation` returns a `task_id`; subscribe to the
task and session events above to follow the run.

### Issues, pull requests and reviews

- `copilot.issue.pull_request_opened` fires when the Copilot coding agent opens a
  pull request in the same repository that references the issue, as happens
  after `assign_copilot_to_issue` or `assign_copilot_to_issue_with_intent`. It
  reads the issue timeline for cross-references from a pull request in the same
  repository that the agent opened. The agent is recognised by the GitHub App
  the pull request was created through (`copilot-swe-agent`), which is how a
  real agent pull request appears: the person who assigned the work is the
  timeline actor and the pull request's author, so the author is not what marks
  it. A pull request authored by the `Copilot` bot account is accepted too. Any
  other cross-reference, including a pull request made by a person or another
  app, is ignored. Subscribing to a pull request number fails with `NotFound`.
- `copilot.code_review.completed` fires once per review Copilot code review
  submits on a pull request, as happens after `request_copilot_review`. A review
  requested later reports again, under its own review ID. A review keeps the ID
  it was created with when it is submitted, so while a Copilot review is pending
  (only its author can see one, so this is rare) the reviews after it wait, and
  all are reported once it is submitted or deleted.

### Automations

- `copilot.automation.created` fires when a new automation appears in a
  repository's automation list.
- `copilot.automation.changed` fires for each edit of one automation, identified
  by the revision it created, so several edits between polls stay separate
  occurrences. When the automation is deleted it fires once with `action:
  "deleted"` and the subscription then makes no further requests. Subscribing to
  an automation that does not exist fails with `NotFound`.

## Availability

An event is offered only when the tool listed in the last column is available to
the connection, so toolset selection, allowlists and exclusions, and token-scope
filtering apply as they do to tools. Every one of those tools only reads, so all
the events are offered in read-only mode, and excluding a tool that starts the
work (such as `assign_copilot_to_issue`) changes nothing.

- The task, session and automation events need the `agent_automations` feature
  flag and the `copilot_automations` toolset.
- `copilot.issue.pull_request_opened` needs `issue_read` (the `issues` toolset)
  and `copilot.code_review.completed` needs `pull_request_read` (the
  `pull_requests` toolset). No tool reads an issue's timeline or a pull
  request's reviews as such, so each is gated by the read tool of the issue or
  pull request it follows, as `issues.lifecycle.changed` is. The `copilot`
  toolset alone offers neither.
- Lockdown mode withholds both. It filters what `issue_read` and
  `pull_request_read` return by the author's access to the repository (for
  example, it drops reviews by authors without push access), and the pollers
  have no way to apply that filter, so a lockdown connection does not get them
  and cannot poll them by name.

## How they are read

Everything comes from the REST endpoints the Copilot tools already call, with
the caller's own token; nothing is sent to GitHub and no `gh` CLI is used.

| Events | Endpoint |
|--------|----------|
| `copilot.task.*`, `copilot.session.*` | `GET agents/tasks/{task_id}` |
| `copilot.automation.created` | `GET agents/repos/{owner}/{repo}/automations` |
| `copilot.automation.changed` | `GET agents/repos/{owner}/{repo}/automations/{id}`, and its `/revisions` when it changed |
| `copilot.issue.pull_request_opened` | `GET repos/{owner}/{repo}/issues/{n}` and `/timeline` |
| `copilot.code_review.completed` | `GET repos/{owner}/{repo}/pulls/{n}/reviews` |

Polls that watch the same task share one read of it for a few seconds, and a
poll that nothing changed costs one request (a task, an automation) or a short
read of the end of a list. The issue timeline and pull request reviews are
revalidated with `ETag`. The agent tasks and automations endpoints do not send
validators today, so every poll of those costs a request; the tasks endpoint is
rate limited to about 60 requests a minute. While a task is `queued` or
`in_progress`, `nextPollMs` is 15 seconds. Rate limiting is reported as
`ResourceExhausted`.

The shared reads and the `ETag` validators are kept per caller: they are keyed
by the GitHub client that made the request, so one token never receives another
token's cached response. They last as long as the event sources do, which is the
life of the process for the stdio server. A host that builds new event sources,
and a new client, for each request starts with empty caches on every poll, so
there each poll costs the requests described above.

## Limits

A cursor stays small, so a subscription that would have to drop something to fit
fails with `ResourceExhausted` instead of silently missing or repeating events.
Events already found are delivered first. These are the limits:

- more than 32 Copilot pull requests referencing one issue;
- more than 64 pull request artifacts on one task.

Events are delivered oldest first. Automations created at the same moment are
ordered by ID, and sessions are ordered by when they ended. A cursor holds only
the newest creation time and ID, so an automation that first appears with the
same creation time as one already reported and a lower ID is missed.

## What is not covered, and why

- **Intermediate states can be missed.** The API reports a state, not a history,
  so `copilot.task.updated` sees the state at each poll. A task that moves
  through two states between polls reports the later one.
- **A state the API does not document is reported but never terminal.**
  `copilot.task.updated` passes any state through as the API reports it, while
  `copilot.task.completed` and `copilot.session.completed` recognise only the
  four terminal states above. A state added later therefore shows up in
  `copilot.task.updated` first and needs a code change to count as an end.
- **`turn_ended` is never emitted.** `copilot.session.activity` documents
  `turn_ended` on the hosted server, where a push source reports it. REST
  exposes `idle` but does not document it as the end of a turn, so only
  `started` and `failed` are reported here. `copilot.task.updated` reports the
  task becoming `idle` or `waiting_for_user`.
- **`copilot.job.updated` and `copilot.automation_run.updated` are not offered.**
  Coding agent jobs live behind a Copilot service that no tool in this server
  calls, and the REST API has no automation-run outcome. A run's task state is
  not proof that the run succeeded (a completed task can hold a failed session,
  and most tasks end `idle`), so no success or failure verdict is reported.
  `copilot.task.updated` covers the job lifecycle (queued, running, waiting for
  input, completed, failed, timed out, cancelled) for any task ID.
- **Issue intents have no lifecycle to report.** The intent or suggestion
  recorded by `assign_copilot_to_issue_with_intent` cannot be read back through
  the REST API or any tool in this server. The assignment itself shows up in
  `issues.lifecycle.changed` (`assigned`) and `copilot.issue.pull_request_opened`.
- **Copilot Spaces have no events.** Spaces is a remote-only toolset in this
  repository with no tool and no public REST endpoint to poll.
- **Work-started and work-finished timeline events** are not part of the
  documented issue event types, so they are not used. Pull requests the agent
  opens are found from cross-references and task artifacts instead.
- **Branch artifacts** of a task are not reported, only pull requests.
- **Pull request numbers** are not available from task artifacts without a
  GraphQL lookup, so `copilot.task.pull_request_opened` reports the database and
  node IDs. `copilot.issue.pull_request_opened` reports the number.
- **Automation deletions** are reported only for a subscription to that one
  automation; `copilot.automation.created` does not track deletions because a
  cursor cannot hold the full set of automation IDs.
- **Webhook forwarding does not apply.** `events_forwarding` only wakes polls of
  the workflow and issue events; Copilot events are always read by polling.
