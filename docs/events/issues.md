# Issues events

These events are served with the `events` feature flag. See [MCP
events](../feature-flags.md#mcp-events) for how to enable them, how polling
works, and how events are gated.

| Event | Subscription arguments | Occurrence `data` | `eventId` | Needs tool |
|-------|------------------------|-------------------|-----------|------------|
| `issues.lifecycle.changed` | `owner`, `repo`, `issue_number` | `issue_number`, `action` (`closed`, `reopened`, `labeled`, `unlabeled`, `assigned`, `unassigned`), plus `label` or `assignee_id` where relevant | decimal GitHub issue event ID | `issue_read` |

```json
{"name":"issues.lifecycle.changed","arguments":{"owner":"octo","repo":"widgets","issue_number":42},"cursor":null,"maxEvents":50}
```

Every close, reopen, label or assignment change of an issue is its own
occurrence, so repeated transitions are never collapsed. Pull requests share
the issue number space but are never reported: subscribing to one fails with
`NotFound`. Payloads carry identifiers and outcomes only, never titles, bodies
or actors.

Issue events are withheld in lockdown mode, where `issue_read` restricts what
it returns, so a locked down connection never receives issue data a normal read
would withhold.

## Webhook forwarding

With [webhook forwarding](../feature-flags.md#webhook-forwarding-stdio-optional),
the repository's hook subscribes to `issues`. A `closed`, `reopened`, `labeled`,
`unlabeled`, `assigned` or `unassigned` delivery makes the next poll of that
issue read the API; other actions do not.
