-- morph:nontransactional
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_agents_channelartifacts_channel
    ON Agents_ChannelArtifacts(ChannelID, CreateAt);
