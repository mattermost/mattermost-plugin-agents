# HTTP API, audit and the LLM Bridge client

Owners: @crspeller, @nickmisasi
Why it matters: plugin routes are the boundary for the webapp, other plugins
and LLM Bridge callers. `public/bridgeclient` is a frozen API that other
plugins compile against, and every state-changing route must leave an audit
record without content in it.
Reference: `AGENTS.md` ("Audit logging"), `docs/llm_bridge.md`,
`public/bridgeclient/README.md`.

## High

- `route-auth-missing`: adds or changes a route without session,
  permission or license checks matching the routes beside it, or moves a route
  out of its authenticated router group.
- `bridgeclient-breaking`: changes an exported identifier, signature, wire
  format or default in `public/bridgeclient` in a way existing callers notice.
- `audit-content-leak`: puts prompts, tool arguments or results, message
  content, credentials, config values or free-form error text in an audit
  record.

## Medium

- `route-contract-change`: adds a route, or changes a route's request or
  response shape, status codes or error codes.
- `audit-coverage-change`: adds a state-changing route without an audit event,
  or changes which events or parameters are recorded.
- `request-lifecycle`: changes middleware, request cancellation, timeouts,
  recovery or how errors and status codes are logged.
- `mmapi-wrapper-change`: changes how `mmapi` wraps Mattermost API calls,
  including error mapping and retries.

## Low

- `handler-refactor`: moves or renames handler code with the same routes,
  checks and responses.
- `log-wording`: log text and levels with no content or credentials added.

## Focus hints

Anchor on the route registration or handler line. In `check`, name the caller
that would break or the record field to inspect, and confirm the audit test
asserts sentinel content is absent.
