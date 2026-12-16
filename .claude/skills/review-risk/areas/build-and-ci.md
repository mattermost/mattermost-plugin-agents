# Build, dependencies and CI

Owners: @crspeller, @esarafianou
Why it matters: build and CI changes run with repository secrets and produce
the shipped plugin, including the FIPS build. Workflow injection, a weakened
FIPS check or a skipped required check affects every release.
Reference: `AGENTS.md` (Go version bumps, nested modules), `build/fips.mk`.

## High

- `workflow-injection`: interpolates PR- or user-controlled values (titles,
  branch names, comments, `vars` an attacker can influence) into `run:` steps,
  or runs untrusted code with secrets or write permissions
  (`pull_request_target`, `workflow_run`).
- `fips-or-signing-weakened`: weakens FIPS build verification, release
  signing or what the release artifact contains.
- `required-check-skipped`: removes or makes non-blocking a lint, test,
  drift or govet check that CI enforced.

## Medium

- `dependency-change`: adds a Go or npm dependency, upgrades one by a major
  version, or upgrades `@mattermost/compass-ui` or the Mattermost server
  dependency.
- `toolchain-change`: changes Go or Node versions, golangci-lint or ESLint
  configuration, or custom lint rules.
- `workflow-change`: changes CI triggers, permissions, caching, release or
  release-notes workflows without running untrusted code.
- `build-output-change`: changes Makefile targets, webpack config or the
  plugin manifest build.

## Low

- `patch-dependency-bump`: patch or minor dependency updates with lockfile
  changes only.
- `ci-tuning`: timeouts, shard balancing, retries or job names.

## Focus hints

Anchor on the workflow step, Makefile line or manifest entry. In `check`, say
which secrets or permissions the step has and what a PR author controls in it.
