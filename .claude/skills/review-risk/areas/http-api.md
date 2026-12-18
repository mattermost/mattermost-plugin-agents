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

- `route-contract-change`: changes an existing route's request or response
  shape, status codes or error codes, or adds an external or bridge HTTP route.
- `audit-coverage-change`: adds a state-changing route without an audit event,
  or removes an existing audit event or required object identifier.
- `request-lifecycle`: changes auth, audit or recovery middleware, request
  cancellation or timeouts, or makes an `mmapi` wrapper swallow errors.

## Low

- `mmapi-wrapper-addition`: adds or refactors `mmapi` wrapper methods that
  propagate errors and preserve caller session context.
- `handler-refactor`: moves or renames handler code with the same routes,
  checks and responses.
- `log-wording`: log text and levels with no content or credentials added.

## Focus hints

Anchor on the route registration or handler line. In `check`, name the caller
that would break or the audit record field to inspect.
