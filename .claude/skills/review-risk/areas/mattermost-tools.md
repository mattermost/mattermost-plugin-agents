# Built-in Mattermost tools and MCP server

Owners: @crspeller, @nickmisasi
Why it matters: these tools read and change Mattermost data as the requesting
user, driven by model output that prompt injection can steer. Reviews here
catch writes to the wrong channel or user, scoped-tool leaks and raw errors
returned to the model.
Reference: `mcpserver/AGENTS.md` ("Adding a tool"), `docs/mcp_tools.md`,
`docs/mcp_server.md`.

## High

- `write-tool-misclassified`: registers a state-changing tool with
  `mcpReadTool`, adds a write tool to the vetted auto-run list, or exposes a
  write tool below the Enterprise gate.
- `tool-acts-outside-requester`: lets a tool read or change data with
  credentials or scope beyond the requesting user's session, or skips the
  scoped-session support list for a new read tool.
- `target-resolution-unsafe`: resolves a channel, user or group from a name or
  ID in a way that can pick the wrong target (ID-shaped usernames, display-name
  collisions, ignored lookup errors) before a write.
- `proxy-context-leak`: forwards caller session context, `_meta` keys or
  credentials to a downstream plugin or external server.

## Medium

- `new-tool-or-write-schema`: adds a new tool, or changes a write tool's
  arguments or target parameters.
- `tool-error-leak`: returns raw upstream response bodies, internal server
  errors or credentials to the model on tool failure.
- `plugin-backend-change`: changes plugin-provided tool registration,
  plugin-hosted HTTP endpoints or the external MCP server transports.
- `partial-update-semantics`: changes how omitted fields, concurrent edits or
  stale snapshots are handled by update tools.

## Low

- `tool-output-or-wording`: clearer tool descriptions, guidance text, error
  wording or read-tool result formatting with the same classification,
  permissions and write schema.
- `refactor-same-behavior`: moves or renames code with the same tools,
  classification and results.

## Focus hints

Anchor on the registration or resolver line. In `check`, say what a steered
model could make the tool do, and whether `scoped_support.go` and
`vetted_tools.go` agree with the change.
