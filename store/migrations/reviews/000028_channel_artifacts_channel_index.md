# Schema Migration Review: 000028 — Channel index on Agents_ChannelArtifacts

> **Context:** Channel artifacts are listed per channel, and the per-channel cap counts them by channel.

## Schema Changes
- [ ] New table(s): —
- [ ] New column(s): —
- [x] New index(es): `idx_agents_channelartifacts_channel`
- [ ] Modified column(s): —
- [ ] Dropped object(s): —

## Safety Analysis

| Check | Status | Notes |
|-------|--------|-------|
| No ALTER COLUMN TYPE | ✅ | — |
| CREATE INDEX uses CONCURRENTLY | ✅ | `CREATE INDEX CONCURRENTLY IF NOT EXISTS`. |
| DROP INDEX uses CONCURRENTLY | ✅ | Down migration. |
| No FOREIGN KEY via ALTER TABLE | ✅ | — |
| No full-table DELETE/UPDATE | ✅ | — |
| morph:nontransactional where needed | ✅ | Line 1 of both files. |
| Down migration exists | ✅ | — |
| Transactional/nontransactional split correct | ✅ | Only the concurrent index. |

## Postgres-Specific Notes
- Servers that ran an earlier build of 000021, which created this index inline, already have it; `IF NOT EXISTS` makes this migration a no-op there.
- A failed concurrent build leaves an `INVALID` index that `IF NOT EXISTS` skips on retry. Recovery: check `pg_index.indisvalid` for `idx_agents_channelartifacts_channel`, `DROP INDEX CONCURRENTLY` it, and rerun the migration.

## Backwards Compatibility
- Compatible with previous ESR: Yes. Older plugin code ignores `Agents_ChannelArtifacts`.

## Table Locks & Impact
- Tables affected: `Agents_ChannelArtifacts`.
- Lock types acquired: SHARE UPDATE EXCLUSIVE (concurrent build); reads and writes continue.

## Zero Downtime
- Possible: Yes.

## Large-Dataset Testing Recommendation
- **Recommended: No**
- Reason: `Agents_ChannelArtifacts` is bounded by the per-channel artifact cap.

## Test Results

| DB | Table Size | Row Count | Duration | Instance |
|----|-----------|-----------|----------|----------|
| PostgreSQL | | | | |

## SQL Queries
See `000028_channel_artifacts_channel_index.up.sql`.
