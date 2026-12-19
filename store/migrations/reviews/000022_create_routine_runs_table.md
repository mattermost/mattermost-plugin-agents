# Schema Migration Review: 000022 — Create Agents_RoutineRuns

> **Context:** Per-fire history for Routines (admin PR1). One row per claim/finalize
> so managers can view success, failure, and skip reasons. Empty until fires run;
> bounded by schedule rate and per-agent Routine limits.

## Schema Changes
- [x] New table(s): `Agents_RoutineRuns`
- [ ] New column(s): —
- [ ] New index(es): — (RoutineID listing index in 000023)
- [ ] Modified column(s): —
- [ ] Dropped object(s): —

## Safety Analysis

| Check | Status | Notes |
|-------|--------|-------|
| No ALTER COLUMN TYPE | ✅ | Only CREATE TABLE. |
| CREATE INDEX uses CONCURRENTLY | N/A | No explicit indexes here. |
| DROP INDEX uses CONCURRENTLY | N/A | No DROP INDEX. |
| No FOREIGN KEY via ALTER TABLE | ✅ | No FKs; RoutineID is application-validated. |
| No full-table DELETE/UPDATE | ✅ | No DML. |
| morph:nontransactional where needed | N/A | Pure transactional DDL. |
| Down migration exists | ✅ | `DROP TABLE IF EXISTS Agents_RoutineRuns;` |
| Transactional/nontransactional split correct | ✅ | Single transactional statement. |

## Backwards Compatibility
- Compatible with previous ESR: Yes (plugin-owned table).
- Can previous Mattermost version run with new schema: Yes — additive.
- Impact if not compatible: N/A.

## Observations
- Does not store prompt text (status/IDs only).
- Soft-deleted Routines may still have run rows; UI lists by RoutineID for managers.

## Table Locks & Impact
- Tables affected: `Agents_RoutineRuns` (newly created).
- Lock types acquired: ACCESS EXCLUSIVE during CREATE TABLE.
- Impact to concurrent operations: None.

## Zero Downtime
- Possible: Yes.
- Reason: Pure additive DDL on a new object.

## Large-Dataset Testing Recommendation
- **Recommended: No**
- Reason: Empty new table; growth bounded by Routine fire rate.

## Test Results

| DB | Table Size | Row Count | Duration | Instance |
|----|-----------|----------|----------|----------|
| PostgreSQL | | | | |

## SQL Queries
```sql
CREATE TABLE IF NOT EXISTS Agents_RoutineRuns (
    ID VARCHAR(26) PRIMARY KEY,
    RoutineID VARCHAR(26) NOT NULL,
    AgentID VARCHAR(26) NOT NULL,
    ScheduledFor BIGINT NOT NULL,
    StartedAt BIGINT NOT NULL,
    FinishedAt BIGINT NOT NULL DEFAULT 0,
    Status VARCHAR(32) NOT NULL,
    SkipReason VARCHAR(64) NOT NULL DEFAULT '',
    ConversationID VARCHAR(26) NOT NULL DEFAULT '',
    PostID VARCHAR(26) NOT NULL DEFAULT '',
    CreateAt BIGINT NOT NULL
);
```
