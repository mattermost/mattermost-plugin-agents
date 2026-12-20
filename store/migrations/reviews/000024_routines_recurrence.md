# Schema Migration Review: 000024 — Routines recurrence fields

> **Context:** Google Calendar-style recurrence for Routines (once / daily /
> weekly / monthly / yearly / weekdays / custom). Additive columns on
> `Agents_Routines`; existing day-mask schedules keep working.

## Schema Changes
- [ ] New table(s): —
- [x] New column(s): `Recurrence`, `RecurrenceInterval`, `MonthWeek`, `MonthDay`, `Month` on `Agents_Routines`
- [ ] New index(es): —
- [ ] Modified column(s): —
- [ ] Dropped object(s): —

## Safety Analysis

| Check | Status | Notes |
|-------|--------|-------|
| No ALTER COLUMN TYPE | ✅ | ADD COLUMN + constant DEFAULT only. |
| CREATE INDEX uses CONCURRENTLY | N/A | No indexes. |
| DROP INDEX uses CONCURRENTLY | N/A | No DROP INDEX. |
| No FOREIGN KEY via ALTER TABLE | ✅ | No FKs. |
| No full-table DELETE/UPDATE | ⚠️ | Narrow UPDATE backfill on existing rows only (IsRecurring / DaysOfWeek predicates); bounded by Routine count. |
| morph:nontransactional where needed | N/A | Transactional ADD COLUMN + UPDATE. |
| Down migration exists | ✅ | DROP COLUMN IF EXISTS for each. |
| Transactional/nontransactional split correct | ✅ | Single transactional migration. |

## Backwards Compatibility
- Compatible with previous ESR: Yes — additive columns with defaults; older plugin ignores them and keeps using `DaysOfWeek` / `IsRecurring`.
- Can previous Mattermost version run with new schema: Yes.
- Impact if not compatible: N/A.

## Observations
- Default `Recurrence='weekly'` preserves prior weekday-mask behavior.
- One-shot (`IsRecurring=false`) and Mon–Fri masks are backfilled to `once` / `weekdays`.

## Table Locks & Impact
- Tables affected: `Agents_Routines`.
- Lock types acquired: ACCESS EXCLUSIVE briefly for ADD COLUMN (PG 11+ metadata-only with constant default).
- Impact to concurrent operations: Minimal; Routine tables are small.

## Zero Downtime
- Possible: Yes.
- Reason: Additive DDL with defaults; narrow UPDATE.

## Large-Dataset Testing Recommendation
- **Recommended: No**
- Reason: Row count bounded by scheduled Routines per agent.

## Test Results

| DB | Table Size | Row Count | Duration | Instance |
|----|-----------|----------|----------|----------|
| PostgreSQL | | | | |

## SQL Queries
See `000024_routines_recurrence.up.sql` / `.down.sql`.
