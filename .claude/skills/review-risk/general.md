# General rubric

Used for the area `general`: files that no area in `areas.yaml` matches.

## High

- `security-boundary`: changes authentication, authorization, permission,
  license or session checks, token handling, cryptography, or input
  sanitization.
- `secret-committed`: adds a credential, token, private key, license key or
  real customer data to an unmatched file.
- `data-loss`: can delete, overwrite or corrupt stored data (database rows,
  plugin KV, posts), or changes how data is stored or encoded without a
  migration path.
- `breaking-contract`: breaks a contract that something outside the change
  relies on: a plugin REST route or websocket event payload, the
  `public/bridgeclient` API, a config setting, a slash command, or cluster
  messages between plugin versions running side by side in HA.

## Medium

- `behavior-change`: changes what existing production code does for users,
  admins, API clients or other plugins.
- `concurrency`: adds or changes locks, goroutines, channels, shared mutable
  state, caching, retries, or a state transition that two requests, HA nodes
  or a background job can race on.
- `error-handling`: changes how errors are handled, so a failure may be
  swallowed, turned into an empty or default result, or retried differently.
- `hot-path-cost`: adds a database query, KV call, network call or LLM call to
  code that runs per post, per websocket event or per streamed token.
- `new-dependency`: adds a third-party Go or npm dependency, or upgrades one by
  a major version.

## Low

- `no-behavior-change`: a refactor, rename or move that keeps behavior.
- `unreachable-addition`: new code that no existing code path calls yet.
- `non-production`: comments, log wording, tests, evals, test helpers,
  developer tooling or local dev config.
