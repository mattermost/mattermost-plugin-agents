# Docs, tests, translations

Owners: @crspeller, @nickmisasi
Why it matters: these files do not ship as plugin code, so most changes here
need only an acknowledgement. The exceptions are docs that misstate a privacy
or security guarantee, tests that stop catching a regression, and leaked
secrets.
Reference: `docs/AGENTS.md`, `e2e/AGENTS.md`.

## High

- `secret-committed`: adds a credential, token, private key, license key or
  real customer data to any file.

## Medium

- `privacy-or-security-claim`: adds or changes docs that state what data is
  sent to providers or MCP servers, what is stored, who can see it, or which
  tools need approval.
- `admin-procedure-docs`: changes steps admins follow for upgrades, backups,
  migrations, credentials or access control.
- `tests-weakened`: deletes or skips tests, loosens assertions, adds `.only`,
  replaces a condition wait with a fixed wait, or makes a test pass without
  the behavior it names.
- `test-infrastructure`: changes e2e fixtures, container setup, shard groups
  or test helpers that many specs use.
- `i18n-placeholder-changed`: changes or removes a placeholder or plural
  structure of an existing message in `en.json`.

## Low

- `docs-content`: documentation text, images and examples with no privacy,
  security or admin procedure change.
- `tests-added-or-updated`: tests added, or updated to match a production
  change, without weakening what they check.
- `translations`: new or edited translation strings that keep their
  placeholders.
- `agent-instructions`: edits to `AGENTS.md` or `CLAUDE.md` files.

## Focus hints

Anchor `tests-weakened` on the removed or loosened assertion and name the
production behavior it covered in `relatedLocation`. Anchor
`privacy-or-security-claim` on the sentence and say which code path to compare
it with. For `secret-committed`, anchor on the line and never repeat the value.
