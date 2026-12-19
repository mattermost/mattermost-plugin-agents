-- morph:nontransactional
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agents_routines_agent
    ON Agents_Routines (AgentID)
    WHERE DeleteAt = 0;
