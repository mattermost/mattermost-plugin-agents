# Database store, schema and data migrations

Owners: @crspeller, @nickmisasi
Why it matters: migrations run on activation on every installation, while the
previous plugin version may still be running on other HA nodes. A blocking DDL
statement is an outage, and a one-way data migration cannot be rolled back.
Reference: `store/AGENTS.md`, `store/migrations/reviews/`.

## High

- `blocking-ddl`: creates or drops an index without `CONCURRENTLY`, alters a
  column type, adds a foreign key constraint, or runs a full-table `UPDATE` or
  `DELETE` backfill.
- `destructive-migration`: drops or renames a table or column, or deletes or
  rewrites stored rows, config or KV values, without a path back.
- `rolling-upgrade-break`: changes the schema or stored formats so the previous
  plugin version fails or corrupts data while both run during an upgrade.

## Medium

- `additive-migration`: adds a table, nullable column, column with a constant
  default, or an index created concurrently, with paired up and down files and
  a review doc.
- `write-or-transaction-change`: changes store transactions, conditional
  updates (expected prior state), or queries that scan large tables.
- `config-or-data-migration`: changes a Go migration of plugin config,
  agent references or legacy settings that runs on activation.
- `kv-layout-change`: changes KV key names or value formats other code or HA
  nodes read.
- `references-by-name`: stores or migrates references to agents, bots,
  services, users or channels by name instead of ID.

## Low

- `read-query-or-refactor`: read-only queries with unchanged schema and access,
  or moving or renaming store code with the same SQL.
- `migration-docs`: edits to migration review docs only.

## Focus hints

Anchor on the SQL statement or the migration's write. In `check`, say what to
verify: lock behavior on a large table, `-- morph:nontransactional` for
`CONCURRENTLY`, that the down migration reverses it, and the previous plugin
version against the new schema.
