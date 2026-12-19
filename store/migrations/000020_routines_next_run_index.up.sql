-- morph:nontransactional
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agents_routines_next_run
    ON Agents_Routines (NextRunAt)
    WHERE Enabled = TRUE AND DeleteAt = 0;
