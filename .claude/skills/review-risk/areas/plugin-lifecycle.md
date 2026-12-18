# Plugin lifecycle, bots and observability

Owners: @crspeller, @davidkrauser, @carlisgg
Why it matters: activation, cluster events and bot management run on every HA
node and every upgrade. Mistakes here leave agents deactivated, bots with the
wrong username, or derived state stale on other nodes; tracing must not carry
request content.
Reference: `AGENTS.md` ("OpenTelemetry tracing", HA rules), `docs/observability.md`.

## High

- `activation-regression`: makes activation fail, or skip required migrations
  or checks, on a configuration that worked before.
- `bot-identity-change`: changes how agent bots are created, renamed,
  deactivated or reactivated so a bot can end up with the wrong username,
  owner or active state.
- `telemetry-content-leak`: adds prompts, message content, tool arguments,
  query text, credentials or raw upstream bodies to spans, logs at info or
  above, metrics labels or the support packet.

## Medium

- `cluster-event-change`: changes cluster events or how derived state (active
  agents, caches, migrated config) is recomputed on config or license change
  on every node.
- `lifecycle-ordering`: changes activation, deactivation or background job
  ordering, including startup races with other plugins.
- `server-hook-change`: changes a plugin hook (`MessageHasBeenPosted`,
  `OnConfigurationChange`, `ServeHTTP` routing and others) or the minimum server
  version it needs.
- `agent-domain-change`: changes agent restore or import in a way that can
  overwrite or corrupt stored agent config or import secrets or permissions
  unsafely.

## Low

- `tracing-and-logging`: adds or updates spans, attributes, log wording or
  metric descriptions with no prompts, message content, query text or
  credentials in them.
- `refactor-same-behavior`: moves or renames code with the same hooks, events
  and state.

## Focus hints

Anchor on the hook, event handler or span attribute that changed. In `check`,
name the HA or upgrade sequence to verify (node A applies config, node B serves
the next request) or the attribute value to inspect.
