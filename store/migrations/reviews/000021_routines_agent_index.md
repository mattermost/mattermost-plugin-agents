# Schema Migration Review: 000021 — Agents_Routines agent index

> **Context:** Partial index on `AgentID` for per-agent list/count (max scheduled
> Routines per agent).

## Schema Changes
- [ ] New table(s): —
- [ ] New column(s): —
- [x] New index(es): `idx_agents_routines_agent` on `Agents_Routines (AgentID) WHERE DeleteAt = 0`
- [ ] Modified column(s): —
- [ ] Dropped object(s): —

## Safety Analysis

| Check | Status | Notes |
|-------|--------|-------|
| No ALTER COLUMN TYPE | ✅ | Index only. |
| CREATE INDEX uses CONCURRENTLY | ✅ | Yes. |
| DROP INDEX uses CONCURRENTLY | ✅ | Down uses concurrent drop. |
| No FOREIGN KEY via ALTER TABLE | ✅ | — |
| No full-table DELETE/UPDATE | ✅ | — |
| morph:nontransactional where needed | ✅ | `-- morph:nontransactional` on line 1. |
| Down migration exists | ✅ | Yes. |
| Transactional/nontransactional split correct | ✅ | Concurrent DDL alone. |

## Backwards Compatibility
- Compatible with previous ESR: Yes.
- Can previous Mattermost version run with new schema: Yes.
- Impact if not compatible: N/A.

## Observations
- Same INVALID-index recovery as 000020 if a concurrent build fails.

## Table Locks & Impact
- Tables affected: `Agents_Routines`.
- Lock types: SHARE UPDATE EXCLUSIVE.
- Impact: Minimal; concurrent build.

## Zero Downtime
- Possible: Yes.

## Large-Dataset Testing Recommendation
- **Recommended: No** for v1.

## SQL Queries
```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agents_routines_agent
    ON Agents_Routines (AgentID)
    WHERE DeleteAt = 0;
```
