# Docs, tests, evals and translations

Owners: @crspeller, @nickmisasi
Why it matters: these files do not ship as plugin code, so changes here —
including all unit tests, e2e tests, evals and test infrastructure — stay Low.
The only exceptions are leaked secrets, docs that misstate privacy or security
guarantees, and admin procedures for upgrades, migrations or access control.
Reference: `docs/AGENTS.md`, `e2e/AGENTS.md`.

## High

- `secret-committed`: adds a credential, token, private key, license key or
  real customer data to a doc, test, fixture or translation file.

## Medium

- `privacy-or-security-claim`: adds or changes docs that state what data is
  sent to providers or MCP servers, what is stored, who can see it, or which
  tools need approval.
- `admin-procedure-docs`: changes steps admins follow for upgrades, migrations,
  credentials or access control.

## Low

- `docs-content`: documentation text, images and examples with no privacy,
  security or admin procedure change.
- `tests-and-evals`: any change to unit tests, e2e tests, evals, eval viewer,
  load tests, test infrastructure, fixtures or test helpers, including adding,
  updating, skipping or removing tests.
- `translations`: new or edited translation strings and catalog updates.
- `agent-instructions`: edits to `AGENTS.md` or `CLAUDE.md` files.

## Focus hints

Anchor `privacy-or-security-claim` on the sentence and say which code path to
compare it with. For `secret-committed`, anchor on the line and never repeat
the value.
