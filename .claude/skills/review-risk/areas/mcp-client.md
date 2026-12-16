# MCP client, OAuth and tool policies

Owners: @crspeller, @nickmisasi, @edgarbellot
Why it matters: the plugin connects to remote and plugin MCP servers with
users' OAuth grants and decides which of their tools auto-run. A leaked grant,
a shared cache of user-scoped data or a looser tool policy reaches every agent.
Reference: `mcp/AGENTS.md`, `docs/mcp_integrations.md`, `docs/tool_approval.md`.

## High

- `oauth-credential-scope`: attaches OAuth tokens or headers to a request
  outside the server's pinned origin, follows cross-origin redirects with
  credentials, or lets a grant follow a server whose URL or host changed.
- `user-data-in-shared-cache`: writes anything from a user's own MCP session
  (server info, instructions, tool lists, results) to a shared cache, KV key or
  global profile another user's request can read.
- `tool-policy-loosened`: changes a vetted tool config, a seeded default or the
  policy lookup so a tool auto-runs that previously asked, or a missing policy
  no longer falls back to asking.

## Medium

- `connection-lifecycle`: changes connect, reconnect, admission, request
  deadlines or plugin MCP server registration and startup ordering in a way
  that can hang or drop MCP connections.
- `oauth-flow-change`: changes OAuth discovery, refresh, revocation or token
  storage without widening where credentials are sent.
- `server-identity-mapping`: changes how servers are identified across URL
  edits, renames or duplicates, which tool grants and user preferences follow.
- `ha-cache-consistency`: changes cache invalidation or KV state that other HA
  nodes rely on.

## Low

- `tool-catalog-change`: changes tool discovery, search ranking, schema
  normalization or skipped-tool handling without changing tool policies or
  user isolation.
- `diagnostics-only`: logging, tracing or error wording for failed calls, with
  no credentials or raw response bodies in them.
- `refactor-same-behavior`: moves or renames code with the same requests,
  caches and policies.

## Focus hints

Anchor on the line that builds the request, writes the cache key or chooses the
policy. In `check`, name whose credentials or data could reach whom, and the
URL edit, redirect or second user that triggers it.
