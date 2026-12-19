-- morph:nontransactional
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agents_routine_runs_routine
    ON Agents_RoutineRuns (RoutineID, StartedAt DESC);
