# Semantic search, embeddings and indexing

Owners: @crspeller
Why it matters: search results feed answers and tools with post content. The
vector index must apply the same channel and team access as Mattermost, and a
bad index job can rebuild or drop large tables.
Reference: `docs/embedding_search.md`, `docs/summaries_and_search.md`.

## High

- `search-access-filter-weakened`: changes the channel, team, deleted-post or
  ABAC filtering of search queries so results can include posts the requester
  cannot read.
- `index-data-destroyed`: drops, truncates or rebuilds the vector index or its
  tables without an explicit admin action, or changes retention so posts are
  deleted that should be kept.
- `search-content-logged`: logs or traces post content, query text or
  credentials in search or index jobs.

## Medium

- `index-job-change`: changes indexing, rebuild, retention or exclusive-job
  coordination across HA nodes.
- `vector-schema-change`: changes vector dimensions, index definitions or the
  embedding model identity check.
- `embedding-provider-change`: changes embedding provider wiring or
  configuration in a way that can break indexing or mismatch stored vectors.

## Low

- `ranking-and-chunking`: changes scoring, hybrid ranking, result limits or
  chunking parameters without changing access filters or vector schema.
- `refactor-same-results`: moves or renames code with the same queries and
  results.
- `diagnostics-only`: logging and metrics for index jobs, with no post
  content, credentials or query text in them.

## Focus hints

Anchor on the SQL filter, job step or schema change. In `check`, name the
requester and content to test (a private channel the user left, a deleted post,
a team with an access policy) and the table size the job must handle.
