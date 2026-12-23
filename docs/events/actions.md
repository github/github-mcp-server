# Actions events

These events are served with the `events` feature flag. See [MCP
events](../feature-flags.md#mcp-events) for how to enable them, how polling
works, and how events are gated.

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool |
|-------|------------------------|-------------------|-----------|------------|
| `actions.workflow_run.completed` | `owner`, `repo`, `run_id` | `owner`, `repo`, `run_id`, `run_attempt`, `status`, `conclusion` | `actions-run:<run_id>:<run_attempt>` | `actions_get` |

```json
{"name":"actions.workflow_run.completed","arguments":{"owner":"octo","repo":"widgets","run_id":1234},"cursor":null,"maxEvents":50}
```

A run completes once per attempt, so a rerun reports again with a higher
`run_attempt` and a new `eventId`. Payloads carry identifiers and outcomes
only, never titles, branch names or actors.

## Webhook forwarding

With [webhook forwarding](../feature-flags.md#webhook-forwarding-stdio-optional),
the repository's hook subscribes to `workflow_run`. A `completed` delivery makes
the next poll of that run read the API; `requested` and `in_progress` do not.
