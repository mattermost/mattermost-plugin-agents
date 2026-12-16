# Build, dependencies and CI

Owners: @crspeller, @esarafianou
Why it matters: build and CI changes run with repository secrets and produce
the shipped plugin, including the FIPS build. Workflow injection or a weakened
FIPS or signing check affects every release; routine test, eval and lint CI
changes stay Low.
Reference: `AGENTS.md` (Go version bumps, nested modules), `build/fips.mk`.

## High

- `workflow-injection`: interpolates PR- or user-controlled values (titles,
  branch names, comments, `vars` an attacker can influence) into `run:` steps,
  or runs untrusted code with secrets or write permissions
  (`pull_request_target`, `workflow_run`).
- `fips-or-signing-weakened`: weakens FIPS build verification, release
  signing or what the release artifact contains.

## Medium

- `dependency-change`: adds a shipped Go or npm dependency, upgrades one by a
  major version, or upgrades `@mattermost/compass-ui` or the Mattermost server
  dependency.
- `release-or-permissions-change`: changes workflow permissions, secret access,
  or deploy and release publishing steps without exposing secrets to untrusted
  code.
- `shipped-build-change`: changes webpack bundling, plugin manifest generation,
  or FIPS build configuration in a way that alters the shipped plugin artifact.

## Low

- `patch-dependency-bump`: patch or minor updates to existing dependencies
  (`go.mod` and `go.sum`, or `package.json` and `package-lock.json`).
- `ci-test-and-lint`: changes to CI test, e2e, eval, lint or caching jobs,
  Go or Node toolchain versions, lint configs, custom lint rules, or local
  build and dev scripts without changing release publishing, secrets or
  workflow permissions.

## Focus hints

Anchor on the workflow step, Makefile line or manifest entry. In `check`, say
which secrets or permissions the step has and what a PR author controls in it.
