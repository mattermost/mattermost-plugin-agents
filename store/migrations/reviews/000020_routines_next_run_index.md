# Schema Migration Review: 000020 — Agents_Routines next-run index

> **Context:** Partial index on `NextRunAt` for due queries and admin “what’s due”
> safety-net scans. Filtered to enabled, non-deleted rows.

## Schema Changes
- [ ] New table(s): —
- [ ] New column(s): —
- [x] New index(es): `idx_agents_routines_next_run` on `Agents_Routines (NextRunAt) WHERE Enabled = TRUE AND DeleteAt = 0`
- [ ] Modified column(s): —
- [ ] Dropped object(s): —

## Safety Analysis

| Check | Status | Notes |
|-------|--------|-------|
| No ALTER COLUMN TYPE | ✅ | Index only. |
| CREATE INDEX uses CONCURRENTLY | ✅ | `CREATE INDEX CONCURRENTLY IF NOT EXISTS`. |
| DROP INDEX uses CONCURRENTLY | ✅ | Down uses `DROP INDEX CONCURRENTLY IF EXISTS`. |
| No FOREIGN KEY via ALTER TABLE | ✅ | — |
| No full-table DELETE/UPDATE | ✅ | — |
| morph:nontransactional where needed | ✅ | `-- morph:nontransactional` on line 1. |
| Down migration exists | ✅ | Yes. |
| Transactional/nontransactional split correct | ✅ | Concurrent DDL alone. |

## Backwards Compatibility
- Compatible with previous ESR: Yes.
- Can previous Mattermost version run with new schema: Yes — additive index.
- Impact if not compatible: N/A.

## Observations
- A failed concurrent build can leave an `INVALID` index; `IF NOT EXISTS` will skip retry.
  Recovery: check `pg_index.indisvalid`, `DROP INDEX CONCURRENTLY` the invalid index, rerun.

## Table Locks & Impact
- Tables affected: `Agents_Routines`.
- Lock types: SHARE UPDATE EXCLUSIVE (concurrent index build).
- Impact: Writes continue; brief stronger lock at end of build.

## Zero Downtime
- Possible: Yes.
- Reason: Concurrent index build.

## Large-Dataset Testing Recommendation
- **Recommended: No** for v1 empty/small table.

## SQL Queries
```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agents_routines_next_run
    ON Agents_Routines (NextRunAt)
    WHERE Enabled = TRUE AND DeleteAt = 0;
```
