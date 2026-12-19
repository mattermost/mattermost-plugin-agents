# Schema Migration Review: 000023 — Routine runs by RoutineID index

> **Context:** Listing fire history for one Routine ordered by start time.

## Schema Changes
- [ ] New table(s): —
- [ ] New column(s): —
- [x] New index(es): `idx_agents_routine_runs_routine` on `(RoutineID, StartedAt DESC)`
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
| morph:nontransactional where needed | ✅ | Line 1 `-- morph:nontransactional`. |
| Down migration exists | ✅ | Yes. |
| Transactional/nontransactional split correct | ✅ | Index-only nontransactional migration. |

## Backwards Compatibility
- Compatible with previous ESR: Yes (additive index).
- Can previous Mattermost version run with new schema: Yes.
- Impact if not compatible: N/A.

## Observations
- If a concurrent build fails, Postgres may leave an `INVALID` index that
  `IF NOT EXISTS` will skip on retry. Recovery: find invalid indexes on
  `Agents_RoutineRuns`, `DROP INDEX CONCURRENTLY`, then rerun.

## Table Locks & Impact
- Tables affected: `Agents_RoutineRuns`.
- Lock types acquired: SHARE UPDATE EXCLUSIVE (concurrent index build).
- Impact to concurrent operations: Writes continue; brief CPU/IO during build.

## Zero Downtime
- Possible: Yes.
- Reason: Concurrent index build.

## Large-Dataset Testing Recommendation
- **Recommended: No**
- Reason: Table starts empty in PR1.

## Test Results

| DB | Table Size | Row Count | Duration | Instance |
|----|-----------|----------|----------|----------|
| PostgreSQL | | | | |

## SQL Queries
```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agents_routine_runs_routine
    ON Agents_RoutineRuns (RoutineID, StartedAt DESC);
```
