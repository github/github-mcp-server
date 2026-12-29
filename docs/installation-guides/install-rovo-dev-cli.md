# Install GitHub MCP Server in Rovo CLI

[Rovo CLI](https://community.atlassian.com/forums/discussion/3315222/introducing-rovo-cli-beta) (`rovo`) is Atlassian's terminal agent. It replaces Rovo Dev CLI (`acli rovodev`).

## Prerequisites

1. Rovo CLI installed. On macOS or Linux, run `bash <(curl -fsSL https://teamwork-graph.atlassian.com/cli/rovo-install)`. For Windows, see [Install and run Rovo CLI](https://community.atlassian.com/forums/discussion/3315222/introducing-rovo-cli-beta).
2. [GitHub Personal Access Token](https://github.com/settings/personal-access-tokens/new) with appropriate scopes

## MCP Server Setup

Uses GitHub's hosted server at https://api.githubcopilot.com/mcp/.

### Install steps

1. Run `rovo mcp` to open `~/.rovo/mcp.json` in your default editor
2. Add the configuration from the example below
3. Replace `YOUR_GITHUB_PAT` with your actual [GitHub Personal Access Token](https://github.com/settings/tokens)
4. Save the file and restart Rovo CLI with `rovo`
5. Rovo CLI asks you to review new MCP servers before it loads them. Allow the `github` server.

### Example configuration

```json
{
  "mcpServers": {
    "github": {
      "url": "https://api.githubcopilot.com/mcp/",
      "headers": {
        "Authorization": "Bearer YOUR_GITHUB_PAT"
      },
      "transport": "http"
    }
  }
}
```

### Using an environment variable for the PAT

Rovo CLI replaces `${VAR_NAME}` in header values with that environment variable (the braces are required). To keep your PAT out of `mcp.json`, use:

```json
"Authorization": "Bearer ${GITHUB_PERSONAL_ACCESS_TOKEN}"
```

Then set `GITHUB_PERSONAL_ACCESS_TOKEN` in your shell before starting `rovo`.

## Verification

Start `rovo` and run `/mcp`. The `github` server should be listed with its tools.

## Rovo Dev CLI

Rovo Dev CLI reaches end of life in early 2027. Until then, the same entry works in `~/.rovodev/mcp.json`: run `acli rovodev mcp` to open it, then restart with `acli rovodev`. To move your MCP servers to Rovo CLI, see [Move from Rovo Dev CLI to Rovo CLI](https://community.atlassian.com/forums/discussion/3315222/introducing-rovo-cli-beta).
