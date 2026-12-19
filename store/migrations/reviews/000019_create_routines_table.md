# Schema Migration Review: 000019 — Create Agents_Routines

> **Context:** New plugin table for scheduled agent Routines (admin PR1). Rows hold
> schedule, prompt, delivery, and run-state for each Routine. Soft-deleted rows are
> retained. Empty on creation; bounded by admin create actions and per-agent limits.

## Schema Changes
- [x] New table(s): `Agents_Routines` (see SQL below)
- [ ] New column(s): —
- [ ] New index(es): — (only the implicit primary-key index; due/agent indexes land in 000020/000021)
- [ ] Modified column(s): —
- [ ] Dropped object(s): —

## Safety Analysis

| Check | Status | Notes |
|-------|--------|-------|
| No ALTER COLUMN TYPE | ✅ | Only CREATE TABLE. |
| CREATE INDEX uses CONCURRENTLY | N/A | No explicit indexes in this migration. |
| DROP INDEX uses CONCURRENTLY | N/A | No DROP INDEX. |
| No FOREIGN KEY via ALTER TABLE | ✅ | No FKs. IDs are application-validated. |
| No full-table DELETE/UPDATE | ✅ | No DML. |
| morph:nontransactional where needed | N/A | Pure transactional DDL. |
| Down migration exists | ✅ | `DROP TABLE IF EXISTS Agents_Routines;` |
| Transactional/nontransactional split correct | ✅ | Single transactional statement. |

## Backwards Compatibility
- Compatible with previous ESR: Yes (plugin-owned table; no Mattermost core change).
- Can previous Mattermost version run with new schema: Yes — additive; older plugin code never references the table.
- Impact if not compatible: N/A.

## Observations
- `OwnerUserID` is present for PR2 user-owned Routines without a later rewrite.
- `Prompt` is conversation-class content; backups/retention should treat it like chat.
- Channel delivery columns exist for later; PR1 ships DM delivery first.

## Table Locks & Impact
- Tables affected: `Agents_Routines` (newly created).
- Lock types acquired: ACCESS EXCLUSIVE on the new table during CREATE TABLE.
- Impact to concurrent operations: None.

## Zero Downtime
- Possible: Yes.
- Reason: Pure additive DDL on a new object.

## Large-Dataset Testing Recommendation
- **Recommended: No**
- Reason: Empty new table; row count bounded by scheduled Routines per agent.

## Test Results

| DB | Table Size | Row Count | Duration | Instance |
|----|-----------|----------|----------|----------|
| PostgreSQL | | | | |

## SQL Queries
```sql
CREATE TABLE IF NOT EXISTS Agents_Routines (
    ID VARCHAR(26) PRIMARY KEY,
    Title VARCHAR(255) NOT NULL,
    Prompt TEXT NOT NULL,
    AgentID VARCHAR(26) NOT NULL,
    OwnerUserID VARCHAR(26) NOT NULL,
    DaysOfWeek INT NOT NULL,
    TimeOfDay VARCHAR(5) NOT NULL,
    Timezone VARCHAR(64) NOT NULL,
    IsRecurring BOOLEAN NOT NULL DEFAULT TRUE,
    Enabled BOOLEAN NOT NULL DEFAULT TRUE,
    DeliveryMode VARCHAR(32) NOT NULL,
    DeliveryUserID VARCHAR(26) NOT NULL DEFAULT '',
    DeliveryChannelID VARCHAR(26) NOT NULL DEFAULT '',
    DeliveryRootPostID VARCHAR(26) NOT NULL DEFAULT '',
    ActingUserID VARCHAR(26) NOT NULL DEFAULT '',
    SkillIDs JSONB NOT NULL DEFAULT '[]'::jsonb,
    NextRunAt BIGINT NOT NULL DEFAULT 0,
    LastRunAt BIGINT NOT NULL DEFAULT 0,
    RunCount INT NOT NULL DEFAULT 0,
    LastStatus VARCHAR(32) NOT NULL DEFAULT '',
    LastSkipReason VARCHAR(64) NOT NULL DEFAULT '',
    LastConversationID VARCHAR(26) NOT NULL DEFAULT '',
    LastPostID VARCHAR(26) NOT NULL DEFAULT '',
    CreateAt BIGINT NOT NULL,
    UpdateAt BIGINT NOT NULL,
    DeleteAt BIGINT NOT NULL DEFAULT 0
);
```
