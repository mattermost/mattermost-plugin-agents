// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testAgent returns a fully-populated BotConfig for testing.
// ID, CreateAt, UpdateAt, and DeleteAt are set by the store on create.
func testAgent(creatorID, username, displayName string) *llm.BotConfig {
	return &llm.BotConfig{
		BotUserID:          "bot-user-id-" + username,
		CreatorID:          creatorID,
		DisplayName:        displayName,
		Name:               username,
		ServiceID:          "svc-1",
		CustomInstructions: "Be helpful and concise",
		ChannelAccessLevel: llm.ChannelAccessLevelAllow,
		ChannelIDs:         []string{"ch-1", "ch-2"},
		UserAccessLevel:    llm.UserAccessLevelAll,
		UserIDs:            nil,
		TeamIDs:            []string{"team-1"},
		AdminUserIDs:       []string{"admin-1", "admin-2"},
		EnabledMCPTools: []llm.EnabledMCPTool{
			{ServerOrigin: "https://mcp.example.com", ToolName: "web_search"},
			{ServerOrigin: "https://mcp.example.com", ToolName: "file_search"},
		},
		AutoEnableNewMCPTools:   true,
		MCPDynamicToolLoading:   true,
		Model:                   "gpt-4",
		EnableVision:            true,
		DisableTools:            false,
		EnabledNativeTools:      []string{"web_search"},
		ReasoningEnabled:        true,
		ReasoningEffort:         "medium",
		ThinkingBudget:          10000,
		StructuredOutputEnabled: true, //nolint:staticcheck // deprecated but still persisted verbatim
		MaxToolTurns:            42,
		UseServiceAccountAuth:   true,
		ScopedChannelMode:       true,
		ScopedExtraChannelIDs:   []string{"extra-1", "extra-2"},
	}
}

func TestAgentCreateAndGet(t *testing.T) {
	s := setupTestStore(t)
	err := s.RunMigrations()
	require.NoError(t, err)

	agent := testAgent("creator-1", "my-agent", "My Agent")
	err = s.CreateAgent(agent, SystemAgentVersionMeta())
	require.NoError(t, err)

	// ID should be populated (26 chars)
	assert.Len(t, agent.ID, 26)
	assert.NotZero(t, agent.CreateAt)
	assert.NotZero(t, agent.UpdateAt)
	assert.Equal(t, agent.CreateAt, agent.UpdateAt)
	assert.Zero(t, agent.DeleteAt)

	// Get round-trip
	fetched, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	require.NotNil(t, fetched)

	// Scalar fields
	assert.Equal(t, agent.ID, fetched.ID)
	assert.Equal(t, agent.BotUserID, fetched.BotUserID)
	assert.Equal(t, agent.CreatorID, fetched.CreatorID)
	assert.Equal(t, agent.DisplayName, fetched.DisplayName)
	assert.Equal(t, agent.Name, fetched.Name)
	assert.Equal(t, agent.ServiceID, fetched.ServiceID)
	assert.Equal(t, agent.CustomInstructions, fetched.CustomInstructions)
	assert.Equal(t, llm.ChannelAccessLevelAllow, fetched.ChannelAccessLevel)
	assert.Equal(t, llm.UserAccessLevelAll, fetched.UserAccessLevel)
	assert.Equal(t, agent.CreateAt, fetched.CreateAt)
	assert.Equal(t, agent.UpdateAt, fetched.UpdateAt)
	assert.Equal(t, agent.DeleteAt, fetched.DeleteAt)

	// JSON slice fields — the critical round-trip test
	assert.Equal(t, []string{"ch-1", "ch-2"}, fetched.ChannelIDs)
	assert.Nil(t, fetched.UserIDs) // nil slice round-trips as nil
	assert.Equal(t, []string{"team-1"}, fetched.TeamIDs)
	assert.Equal(t, []string{"admin-1", "admin-2"}, fetched.AdminUserIDs)
	require.Len(t, fetched.EnabledMCPTools, 2)
	assert.Equal(t, "web_search", fetched.EnabledMCPTools[0].ToolName)
	assert.Equal(t, "https://mcp.example.com", fetched.EnabledMCPTools[0].ServerOrigin)
	assert.Equal(t, "file_search", fetched.EnabledMCPTools[1].ToolName)
	assert.True(t, fetched.AutoEnableNewMCPTools)
	assert.True(t, fetched.MCPDynamicToolLoading)

	assert.Equal(t, "gpt-4", fetched.Model)
	assert.True(t, fetched.EnableVision)
	assert.False(t, fetched.DisableTools)
	assert.Equal(t, []string{"web_search"}, fetched.EnabledNativeTools)
	assert.True(t, fetched.ReasoningEnabled)
	assert.Equal(t, "medium", fetched.ReasoningEffort)
	assert.Equal(t, 10000, fetched.ThinkingBudget)
	assert.True(t, fetched.StructuredOutputEnabled) //nolint:staticcheck // deprecated field still round-trips through the store
	assert.Equal(t, 42, fetched.MaxToolTurns)
	assert.True(t, fetched.UseServiceAccountAuth)
	assert.True(t, fetched.ScopedChannelMode)
	assert.Equal(t, []string{"extra-1", "extra-2"}, fetched.ScopedExtraChannelIDs)
}

// TestAgentMaxToolTurnsDefaultsToThirty verifies that the SQL DEFAULT 30 supplied
// by migration 000008 lets agents inserted before/around the migration come back
// with 30 even if the caller never set the column explicitly.
func TestAgentMaxToolTurnsDefaultsToThirty(t *testing.T) {
	s := setupTestStore(t)
	err := s.RunMigrations()
	require.NoError(t, err)

	// Insert directly without specifying MaxToolTurns to exercise the column default.
	now := int64(1_700_000_000_000)
	id := "abcdefghijklmnopqrstuvwxyz"
	_, err = s.db.Exec(`INSERT INTO Agents_UserAgents
		(ID, BotUserID, CreatorID, DisplayName, Username, ServiceID,
		 CustomInstructions, ChannelAccessLevel, ChannelIDs,
		 UserAccessLevel, UserIDs, TeamIDs, AdminUserIDs,
		 EnabledTools, AutoEnableNewMCPTools,
		 CreateAt, UpdateAt, DeleteAt)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)`,
		id, "bot-user-id-default", "creator-1", "Default Agent", "default-agent", "svc-1",
		"", 0, "[]",
		0, "[]", "[]", "[]",
		"[]", false,
		now, now, 0,
	)
	require.NoError(t, err)

	fetched, err := s.GetAgent(id)
	require.NoError(t, err)
	require.NotNil(t, fetched)
	assert.Equal(t, 30, fetched.MaxToolTurns, "column default should populate MaxToolTurns at 30")
}

func TestAgentGetNonexistent(t *testing.T) {
	s := setupTestStore(t)
	err := s.RunMigrations()
	require.NoError(t, err)

	fetched, err := s.GetAgent("nonexistent-id")
	require.NoError(t, err)
	assert.Nil(t, fetched)
}

func TestAgentListReturnsOnlyActive(t *testing.T) {
	s := setupTestStore(t)
	err := s.RunMigrations()
	require.NoError(t, err)

	// Create 3 agents
	a1 := testAgent("creator-1", "agent-1", "Agent 1")
	a2 := testAgent("creator-1", "agent-2", "Agent 2")
	a3 := testAgent("creator-2", "agent-3", "Agent 3")
	require.NoError(t, s.CreateAgent(a1, SystemAgentVersionMeta()))
	require.NoError(t, s.CreateAgent(a2, SystemAgentVersionMeta()))
	require.NoError(t, s.CreateAgent(a3, SystemAgentVersionMeta()))

	// Delete one
	require.NoError(t, s.DeleteAgent(a2.ID))

	// List should return only 2
	agents, err := s.ListAgents()
	require.NoError(t, err)
	assert.Len(t, agents, 2)

	// Ordered by CreateAt DESC (tiebreak: order is undefined if CreateAt matches)
	ids := map[string]struct{}{agents[0].ID: {}, agents[1].ID: {}}
	_, okA1 := ids[a1.ID]
	_, okA3 := ids[a3.ID]
	assert.True(t, okA1 && okA3, "list should contain the two active agents")
	assert.GreaterOrEqual(t, agents[0].CreateAt, agents[1].CreateAt)
}

func TestAgentListByCreator(t *testing.T) {
	s := setupTestStore(t)
	err := s.RunMigrations()
	require.NoError(t, err)

	a1 := testAgent("creator-1", "agent-1", "Agent 1")
	a2 := testAgent("creator-1", "agent-2", "Agent 2")
	a3 := testAgent("creator-2", "agent-3", "Agent 3")
	require.NoError(t, s.CreateAgent(a1, SystemAgentVersionMeta()))
	require.NoError(t, s.CreateAgent(a2, SystemAgentVersionMeta()))
	require.NoError(t, s.CreateAgent(a3, SystemAgentVersionMeta()))

	// List by creator-1
	agents, err := s.ListAgentsByCreator("creator-1")
	require.NoError(t, err)
	assert.Len(t, agents, 2)
	for _, a := range agents {
		assert.Equal(t, "creator-1", a.CreatorID)
	}

	// List by creator-2
	agents, err = s.ListAgentsByCreator("creator-2")
	require.NoError(t, err)
	assert.Len(t, agents, 1)
	assert.Equal(t, a3.ID, agents[0].ID)

	// List by nonexistent creator
	agents, err = s.ListAgentsByCreator("creator-999")
	require.NoError(t, err)
	assert.Empty(t, agents)
}

func TestAgentUpdate(t *testing.T) {
	s := setupTestStore(t)
	err := s.RunMigrations()
	require.NoError(t, err)

	agent := testAgent("creator-1", "agent-1", "Agent 1")
	require.NoError(t, s.CreateAgent(agent, SystemAgentVersionMeta()))
	originalUpdateAt := agent.UpdateAt

	// Modify fields
	agent.DisplayName = "Updated Agent"
	agent.CustomInstructions = "New instructions"
	agent.ChannelIDs = []string{"ch-3"}
	agent.EnabledMCPTools = nil
	agent.ServiceID = "svc-2"
	agent.UseServiceAccountAuth = false
	agent.ScopedChannelMode = false
	agent.ScopedExtraChannelIDs = nil

	require.NoError(t, s.UpdateAgent(agent, SystemAgentVersionMeta()))

	// UpdateAt should be bumped
	assert.Greater(t, agent.UpdateAt, originalUpdateAt)

	// Verify round-trip
	fetched, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	require.NotNil(t, fetched)

	assert.Equal(t, "Updated Agent", fetched.DisplayName)
	assert.Equal(t, "New instructions", fetched.CustomInstructions)
	assert.Equal(t, []string{"ch-3"}, fetched.ChannelIDs)
	assert.Nil(t, fetched.EnabledMCPTools)
	assert.Equal(t, "svc-2", fetched.ServiceID)
	assert.False(t, fetched.UseServiceAccountAuth)
	assert.False(t, fetched.ScopedChannelMode)
	assert.Nil(t, fetched.ScopedExtraChannelIDs)

	// Immutable fields should not change
	assert.Equal(t, agent.CreatorID, fetched.CreatorID)
	assert.Equal(t, agent.BotUserID, fetched.BotUserID)
	assert.Equal(t, agent.CreateAt, fetched.CreateAt)
}

func TestAgentUpdateIfUnchanged(t *testing.T) {
	s := setupTestStore(t)
	require.NoError(t, s.RunMigrations())

	agent := testAgent("creator-1", "agent-1", "Agent 1")
	require.NoError(t, s.CreateAgent(agent, SystemAgentVersionMeta()))
	stale, err := s.GetAgent(agent.ID)
	require.NoError(t, err)

	edited := *stale
	edited.DisplayName = "Edited meanwhile"
	require.NoError(t, s.UpdateAgent(&edited, SystemAgentVersionMeta()))

	backfill := *stale
	backfill.EnabledMCPTools = []llm.EnabledMCPTool{{ServerOrigin: "embedded://mattermost", ToolName: "read_channel"}}
	err = s.UpdateAgentIfUnchanged(&backfill, stale.UpdateAt, SystemAgentVersionMeta())
	require.ErrorIs(t, err, ErrAgentChanged, "a stale snapshot is not written")
	fetched, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	assert.Equal(t, "Edited meanwhile", fetched.DisplayName, "the concurrent edit survives")
	assert.Equal(t, stale.EnabledMCPTools, fetched.EnabledMCPTools)

	fresh := *fetched
	fresh.EnabledMCPTools = backfill.EnabledMCPTools
	require.NoError(t, s.UpdateAgentIfUnchanged(&fresh, fetched.UpdateAt, SystemAgentVersionMeta()))
	fetched, err = s.GetAgent(agent.ID)
	require.NoError(t, err)
	assert.Equal(t, backfill.EnabledMCPTools, fetched.EnabledMCPTools)
	assert.Equal(t, "Edited meanwhile", fetched.DisplayName)
}

func TestAgentUpdateNonexistent(t *testing.T) {
	s := setupTestStore(t)
	err := s.RunMigrations()
	require.NoError(t, err)

	agent := &llm.BotConfig{
		ID:          "nonexistent-id",
		DisplayName: "Ghost",
		Name:        "ghost",
		ServiceID:   "svc-1",
	}
	err = s.UpdateAgent(agent, SystemAgentVersionMeta())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found or already deleted")
}

func TestAgentSoftDelete(t *testing.T) {
	s := setupTestStore(t)
	err := s.RunMigrations()
	require.NoError(t, err)

	agent := testAgent("creator-1", "agent-1", "Agent 1")
	require.NoError(t, s.CreateAgent(agent, SystemAgentVersionMeta()))

	// Delete
	require.NoError(t, s.DeleteAgent(agent.ID))

	// Get should return nil
	fetched, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	assert.Nil(t, fetched)

	// Verify the row still exists with DeleteAt > 0 (soft delete)
	var deleteAt int64
	err = s.db.Get(&deleteAt, "SELECT DeleteAt FROM Agents_UserAgents WHERE ID = $1", agent.ID)
	require.NoError(t, err)
	assert.NotZero(t, deleteAt)
}

func TestAgentDeleteNonexistent(t *testing.T) {
	s := setupTestStore(t)
	err := s.RunMigrations()
	require.NoError(t, err)

	err = s.DeleteAgent("nonexistent-id")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found or already deleted")
}

func TestAgentDoubleDelete(t *testing.T) {
	s := setupTestStore(t)
	err := s.RunMigrations()
	require.NoError(t, err)

	agent := testAgent("creator-1", "agent-1", "Agent 1")
	require.NoError(t, s.CreateAgent(agent, SystemAgentVersionMeta()))

	// First delete succeeds
	require.NoError(t, s.DeleteAgent(agent.ID))

	// Second delete fails (already deleted)
	err = s.DeleteAgent(agent.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found or already deleted")
}

func TestAgentUpdateDeletedAgent(t *testing.T) {
	s := setupTestStore(t)
	err := s.RunMigrations()
	require.NoError(t, err)

	agent := testAgent("creator-1", "agent-1", "Agent 1")
	require.NoError(t, s.CreateAgent(agent, SystemAgentVersionMeta()))
	require.NoError(t, s.DeleteAgent(agent.ID))

	// Update should fail (WHERE DeleteAt = 0 clause)
	agent.DisplayName = "Should Fail"
	err = s.UpdateAgent(agent, SystemAgentVersionMeta())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found or already deleted")
}

func TestAgentEmptySliceFields(t *testing.T) {
	s := setupTestStore(t)
	err := s.RunMigrations()
	require.NoError(t, err)

	// Create agent with all slice fields nil/empty
	agent := &llm.BotConfig{
		BotUserID:   "bot-empty",
		CreatorID:   "creator-empty",
		DisplayName: "Empty Agent",
		Name:        "empty-agent",
		ServiceID:   "svc-1",
		// All slice fields intentionally left nil
	}
	require.NoError(t, s.CreateAgent(agent, SystemAgentVersionMeta()))

	fetched, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	require.NotNil(t, fetched)

	// Nil slices round-trip as nil (not empty slices)
	assert.Nil(t, fetched.ChannelIDs)
	assert.Nil(t, fetched.UserIDs)
	assert.Nil(t, fetched.TeamIDs)
	assert.Nil(t, fetched.AdminUserIDs)
	assert.Nil(t, fetched.EnabledMCPTools)
}

func TestAgentAutoEnableNewMCPToolsRoundTrip(t *testing.T) {
	s := setupTestStore(t)
	err := s.RunMigrations()
	require.NoError(t, err)

	agent := testAgent("creator-1", "auto-mcp", "Auto MCP Agent")
	agent.AutoEnableNewMCPTools = true
	agent.EnabledMCPTools = nil // allowlist is ignored when auto-enable is on
	require.NoError(t, s.CreateAgent(agent, SystemAgentVersionMeta()))

	fetched, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	require.NotNil(t, fetched)
	assert.True(t, fetched.AutoEnableNewMCPTools)
	assert.Nil(t, fetched.EnabledMCPTools)

	// Flip it off and verify the flag updates cleanly.
	fetched.AutoEnableNewMCPTools = false
	require.NoError(t, s.UpdateAgent(fetched, SystemAgentVersionMeta()))

	again, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	require.NotNil(t, again)
	assert.False(t, again.AutoEnableNewMCPTools)
}

func TestAgentSkillsRoundTrip(t *testing.T) {
	s := setupTestStore(t)
	require.NoError(t, s.RunMigrations())

	agent := testAgent("creator-1", "skills-agent", "Skills Agent")
	require.NoError(t, s.CreateAgent(agent, SystemAgentVersionMeta()))

	fetched, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	require.NotNil(t, fetched)
	assert.Equal(t, llm.SkillsConfig{}, fetched.Skills, "agents created without skill settings round-trip as empty")

	skillID := "abcdefghijklmnopqrstuvwxyz"
	fetched.Skills = llm.SkillsConfig{
		Disabled:             true,
		AllowPersonal:        true,
		EnabledSharedIDs:     []string{skillID},
		DescriptionOverrides: map[string]string{skillID: "Use for release notes."},
	}
	require.NoError(t, s.UpdateAgent(fetched, SystemAgentVersionMeta()))

	again, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	require.NotNil(t, again)
	assert.Equal(t, fetched.Skills, again.Skills)

	page, err := s.ListAgentVersions(agent.ID, 0, 1)
	require.NoError(t, err)
	require.Len(t, page.Versions, 1)
	assert.Equal(t, []string{"skills"}, page.Versions[0].ChangedFields)
}

func TestAgentMCPDynamicToolLoadingRoundTrip(t *testing.T) {
	s := setupTestStore(t)
	err := s.RunMigrations()
	require.NoError(t, err)

	agent := testAgent("creator-1", "dynamic-off", "Dynamic Off Agent")
	agent.MCPDynamicToolLoading = false
	require.NoError(t, s.CreateAgent(agent, SystemAgentVersionMeta()))

	fetched, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	require.NotNil(t, fetched)
	assert.False(t, fetched.MCPDynamicToolLoading)

	fetched.MCPDynamicToolLoading = true
	require.NoError(t, s.UpdateAgent(fetched, SystemAgentVersionMeta()))

	again, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	require.NotNil(t, again)
	assert.True(t, again.MCPDynamicToolLoading)
}

func TestAgentEnabledMCPToolsBareAndNamespacedRoundTrip(t *testing.T) {
	s := setupTestStore(t)
	err := s.RunMigrations()
	require.NoError(t, err)

	agent := testAgent("creator-1", "mixed-mcp", "Mixed MCP Agent")
	agent.AutoEnableNewMCPTools = false
	agent.EnabledMCPTools = []llm.EnabledMCPTool{
		{ServerOrigin: "https://mcp.example.com", ToolName: "read_post"},
		{ServerOrigin: "embedded://mattermost", ToolName: "mattermost__search_users"},
	}
	require.NoError(t, s.CreateAgent(agent, SystemAgentVersionMeta()))

	fetched, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	require.NotNil(t, fetched)
	require.Equal(t, agent.EnabledMCPTools, fetched.EnabledMCPTools)

	fetched.EnabledMCPTools = []llm.EnabledMCPTool{
		{ServerOrigin: "https://mcp.atlassian.com", ToolName: "get_issue"},
		{ServerOrigin: "https://api.githubcopilot.com", ToolName: "github__search"},
	}
	require.NoError(t, s.UpdateAgent(fetched, SystemAgentVersionMeta()))

	again, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	require.NotNil(t, again)
	require.Equal(t, fetched.EnabledMCPTools, again.EnabledMCPTools)
}

func TestAgentConcurrentCreates(t *testing.T) {
	s := setupTestStore(t)
	err := s.RunMigrations()
	require.NoError(t, err)

	const count = 10
	errCh := make(chan error, count)

	for i := range count {
		go func(idx int) {
			a := testAgent("creator-1", fmt.Sprintf("agent-%d", idx), fmt.Sprintf("Agent %d", idx))
			errCh <- s.CreateAgent(a, SystemAgentVersionMeta())
		}(i)
	}

	for range count {
		require.NoError(t, <-errCh)
	}

	agents, err := s.ListAgents()
	require.NoError(t, err)
	assert.Len(t, agents, count)
}

func TestAgentAdminLifecycleRoundTrip(t *testing.T) {
	s := setupTestStore(t)
	require.NoError(t, s.RunMigrations())

	cfg := &llm.BotConfig{
		BotUserID:    "bot-admin-test",
		CreatorID:    "creator-1",
		DisplayName:  "Admin Test",
		Name:         "admin-test",
		ServiceID:    "svc-1",
		AdminUserIDs: []string{"admin-a", "admin-b", "admin-c"},
	}
	require.NoError(t, s.CreateAgent(cfg, SystemAgentVersionMeta()))
	assert.NotZero(t, cfg.CreateAt)
	assert.Equal(t, cfg.CreateAt, cfg.UpdateAt)
	assert.Zero(t, cfg.DeleteAt)

	fetched, err := s.GetAgent(cfg.ID)
	require.NoError(t, err)
	require.NotNil(t, fetched)
	assert.Equal(t, []string{"admin-a", "admin-b", "admin-c"}, fetched.AdminUserIDs)
	assert.Equal(t, cfg.CreateAt, fetched.CreateAt)
	assert.Equal(t, cfg.UpdateAt, fetched.UpdateAt)
	assert.Zero(t, fetched.DeleteAt)

	originalCreateAt := cfg.CreateAt
	cfg.AdminUserIDs = []string{"admin-a"} // shrink
	require.NoError(t, s.UpdateAgent(cfg, SystemAgentVersionMeta()))
	fetched, err = s.GetAgent(cfg.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"admin-a"}, fetched.AdminUserIDs)
	assert.GreaterOrEqual(t, fetched.UpdateAt, originalCreateAt)
}

func TestMarkAgentSetupCompleted(t *testing.T) {
	s := setupTestStore(t)
	require.NoError(t, s.RunMigrations())

	agent := testAgent("creator-1", "setup-agent", "Setup Agent")
	require.NoError(t, s.CreateAgent(agent, SystemAgentVersionMeta()))
	deleted := testAgent("creator-1", "deleted-agent", "Deleted Agent")
	require.NoError(t, s.CreateAgent(deleted, SystemAgentVersionMeta()))
	require.NoError(t, s.DeleteAgent(deleted.ID))

	tests := []struct {
		name       string
		agentID    string
		completeAt int64
		wantMarked bool
	}{
		{name: "an active agent is marked", agentID: agent.ID, completeAt: 1000, wantMarked: true},
		{name: "a second completion must not move the timestamp", agentID: agent.ID, completeAt: 2000},
		{name: "a deleted agent is never marked", agentID: deleted.ID, completeAt: 1000},
	}
	for _, tt := range tests {
		marked, err := s.MarkAgentSetupCompleted(tt.agentID, tt.completeAt)
		require.NoError(t, err, tt.name)
		assert.Equal(t, tt.wantMarked, marked, tt.name)
	}

	fetched, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(1000), fetched.SetupCompletedAt)

	// Saving the agent keeps the completion and records no version for it.
	fetched.DisplayName = "Renamed"
	require.NoError(t, s.UpdateAgent(fetched, AgentVersionMeta{ActorID: "creator-1", Source: AgentVersionSourceSelfSetup}))
	saved, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(1000), saved.SetupCompletedAt)

	page, err := s.ListAgentVersions(agent.ID, 0, 10)
	require.NoError(t, err)
	require.Len(t, page.Versions, 2, "create plus the self-setup save; marking setup complete adds none")
	assert.Equal(t, AgentVersionSourceSelfSetup, page.Versions[0].Source)
	assert.Equal(t, []string{"displayName"}, page.Versions[0].ChangedFields)
}

func TestUpdateAgentIfUnchanged(t *testing.T) {
	s := setupTestStore(t)
	require.NoError(t, s.RunMigrations())

	agent := testAgent("creator-1", "cas-agent", "CAS Agent")
	require.NoError(t, s.CreateAgent(agent, SystemAgentVersionMeta()))
	read, err := s.GetAgent(agent.ID)
	require.NoError(t, err)

	// Another save lands after the read.
	concurrent := *read
	concurrent.Model = "chosen-by-manager"
	require.NoError(t, s.UpdateAgent(&concurrent, AgentVersionMeta{ActorID: "creator-1", Source: AgentVersionSourceUpdate}))

	stale := *read
	stale.CustomInstructions = "from self-setup"
	err = s.UpdateAgentIfUnchanged(&stale, read.UpdateAt, AgentVersionMeta{ActorID: "creator-1", Source: AgentVersionSourceSelfSetup})
	require.ErrorIs(t, err, ErrAgentChanged)

	current, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	assert.Equal(t, "chosen-by-manager", current.Model, "the concurrent save is kept")
	assert.Equal(t, read.CustomInstructions, current.CustomInstructions)

	fresh := *current
	fresh.CustomInstructions = "from self-setup"
	require.NoError(t, s.UpdateAgentIfUnchanged(&fresh, current.UpdateAt, AgentVersionMeta{ActorID: "creator-1", Source: AgentVersionSourceSelfSetup}))
	saved, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	assert.Equal(t, "chosen-by-manager", saved.Model)
	assert.Equal(t, "from self-setup", saved.CustomInstructions)

	page, err := s.ListAgentVersions(agent.ID, 0, 10)
	require.NoError(t, err)
	assert.Len(t, page.Versions, 3, "create, the concurrent save, and one self-setup save; the refused write records nothing")
}

func TestRemapAgentMCPServerOrigins(t *testing.T) {
	s := setupTestStore(t)
	require.NoError(t, s.RunMigrations())

	const (
		oldURL   = "https://mcp.atlassian.com/v2/mcp"
		newURL   = "https://mcp.atlassian.com/v2/mcp?tools=all"
		otherURL = "https://github.example.com/mcp"
	)

	matching := testAgent("creator-1", "match", "Matching")
	matching.EnabledMCPTools = []llm.EnabledMCPTool{
		{ServerOrigin: oldURL, ToolName: "getJiraIssue"},
		{ServerOrigin: otherURL, ToolName: "list_prs"},
	}
	require.NoError(t, s.CreateAgent(matching, SystemAgentVersionMeta()))

	untouched := testAgent("creator-1", "keep", "Untouched")
	untouched.EnabledMCPTools = []llm.EnabledMCPTool{
		{ServerOrigin: otherURL, ToolName: "list_prs"},
	}
	require.NoError(t, s.CreateAgent(untouched, SystemAgentVersionMeta()))

	deleted := testAgent("creator-1", "del", "Deleted")
	deleted.EnabledMCPTools = []llm.EnabledMCPTool{
		{ServerOrigin: oldURL, ToolName: "getJiraIssue"},
	}
	require.NoError(t, s.CreateAgent(deleted, SystemAgentVersionMeta()))
	require.NoError(t, s.DeleteAgent(deleted.ID))

	updatedIDs, err := s.RemapAgentMCPServerOrigins(map[string]string{oldURL: newURL})
	require.NoError(t, err)
	assert.Equal(t, []string{matching.ID}, updatedIDs)

	gotMatching, err := s.GetAgent(matching.ID)
	require.NoError(t, err)
	require.Equal(t, []llm.EnabledMCPTool{
		{ServerOrigin: newURL, ToolName: "getJiraIssue"},
		{ServerOrigin: otherURL, ToolName: "list_prs"},
	}, gotMatching.EnabledMCPTools)

	// Remapping records a system version for the updated agent only.
	matchingVersions, err := s.ListAgentVersions(matching.ID, 0, 10)
	require.NoError(t, err)
	require.Len(t, matchingVersions.Versions, 2)
	assert.Equal(t, AgentVersionSourceSystem, matchingVersions.Versions[0].Source)

	untouchedVersions, err := s.ListAgentVersions(untouched.ID, 0, 10)
	require.NoError(t, err)
	require.Len(t, untouchedVersions.Versions, 1)
}

func TestUpdateConfigRemapsAgentsAtomicallyAndRollsBackOnError(t *testing.T) {
	s := setupTestStore(t)
	require.NoError(t, s.RunMigrations())

	const (
		serverID = "atlassian-server-id"
		oldURL   = "https://mcp.atlassian.com/v2/mcp"
		newURL   = "https://mcp.atlassian.com/v2/mcp?tools=all"
	)

	require.NoError(t, s.SaveConfig(config.Config{
		MCP: config.MCPConfig{
			Enabled: true,
			Servers: []config.MCPServerConfig{{ID: serverID, Name: "Atlassian", Enabled: true, BaseURL: oldURL}},
		},
	}))

	a1 := testAgent("creator-1", "a1", "Agent 1")
	a1.EnabledMCPTools = []llm.EnabledMCPTool{{ServerOrigin: oldURL, ToolName: "getJiraIssue"}}
	require.NoError(t, s.CreateAgent(a1, SystemAgentVersionMeta()))

	a2 := testAgent("creator-1", "a2", "Agent 2")
	a2.EnabledMCPTools = []llm.EnabledMCPTool{{ServerOrigin: oldURL, ToolName: "search"}}
	require.NoError(t, s.CreateAgent(a2, SystemAgentVersionMeta()))

	// Fail the second agent in ascending ID order so the first agent updates
	// before the failure triggers rollback of the entire UpdateConfig tx.
	orderedIDs := []string{a1.ID, a2.ID}
	slices.Sort(orderedIDs)
	failingID := orderedIDs[1]

	_, err := s.db.Exec(fmt.Sprintf(`
		CREATE OR REPLACE FUNCTION fail_remap_agent() RETURNS trigger AS $$
		BEGIN
			IF NEW.ID = '%s' THEN
				RAISE EXCEPTION 'simulated agent remap failure';
			END IF;
			RETURN NEW;
		END;
		$$ LANGUAGE plpgsql;
		CREATE TRIGGER trg_fail_remap_agent
		BEFORE UPDATE ON Agents_UserAgents
		FOR EACH ROW EXECUTE FUNCTION fail_remap_agent();
	`, failingID))
	require.NoError(t, err)

	_, err = s.UpdateConfig(func(prev *config.Config) (config.Config, error) {
		next := *prev.Clone()
		next.MCP.Servers[0].BaseURL = newURL
		return next, nil
	})
	require.Error(t, err)

	// Both the config change and the first agent's update must have rolled back.
	gotCfg, err := s.GetConfig()
	require.NoError(t, err)
	require.Equal(t, oldURL, gotCfg.MCP.Servers[0].BaseURL, "config must roll back when agent remap fails")

	for _, id := range orderedIDs {
		gotAgent, getErr := s.GetAgent(id)
		require.NoError(t, getErr)
		require.Equal(t, oldURL, gotAgent.EnabledMCPTools[0].ServerOrigin, "agent %s must roll back", id)
		versions, verErr := s.ListAgentVersions(id, 0, 10)
		require.NoError(t, verErr)
		require.Len(t, versions.Versions, 1)
	}

	// Dropping the fault and retrying succeeds atomically for config + both agents.
	_, err = s.db.Exec(`DROP TRIGGER trg_fail_remap_agent ON Agents_UserAgents; DROP FUNCTION fail_remap_agent();`)
	require.NoError(t, err)

	outcome, err := s.UpdateConfigWithOutcome(func(prev *config.Config) (config.Config, error) {
		next := *prev.Clone()
		next.MCP.Servers[0].BaseURL = newURL
		return next, nil
	})
	require.NoError(t, err)
	assert.Equal(t, orderedIDs, outcome.RemappedAgentIDs)

	gotCfg, err = s.GetConfig()
	require.NoError(t, err)
	require.Equal(t, newURL, gotCfg.MCP.Servers[0].BaseURL)
	for _, id := range orderedIDs {
		gotAgent, getErr := s.GetAgent(id)
		require.NoError(t, getErr)
		require.Equal(t, newURL, gotAgent.EnabledMCPTools[0].ServerOrigin)
		versions, verErr := s.ListAgentVersions(id, 0, 10)
		require.NoError(t, verErr)
		require.Len(t, versions.Versions, 2)
		assert.Equal(t, AgentVersionSourceSystem, versions.Versions[0].Source)
	}
}

func TestUpdateConfigConcurrentSameOriginURLRemapsConverge(t *testing.T) {
	s := setupTestStore(t)
	require.NoError(t, s.RunMigrations())

	const (
		serverID = "atlassian-server-id"
		urlA     = "https://mcp.atlassian.com/v2/mcp"
		urlB     = "https://mcp.atlassian.com/v2/mcp?tools=basic"
		urlC     = "https://mcp.atlassian.com/v2/mcp?tools=all"
	)

	require.NoError(t, s.SaveConfig(config.Config{
		MCP: config.MCPConfig{
			Enabled: true,
			Servers: []config.MCPServerConfig{{ID: serverID, Name: "Atlassian", Enabled: true, BaseURL: urlA}},
		},
	}))

	agent := testAgent("creator-1", "conc", "Concurrent")
	agent.EnabledMCPTools = []llm.EnabledMCPTool{{ServerOrigin: urlA, ToolName: "getJiraIssue"}}
	require.NoError(t, s.CreateAgent(agent, SystemAgentVersionMeta()))

	// Hold writer 1 inside its transaction (after acquiring pg_advisory_xact_lock)
	// while writer 2 starts, proving the advisory lock serializes A->B and B->C
	// so the agent can never end up out of sync with the final active config.
	writer1Entered := make(chan struct{})
	releaseWriter1 := make(chan struct{})
	errCh := make(chan error, 2)

	go func() {
		_, err := s.UpdateConfig(func(prev *config.Config) (config.Config, error) {
			close(writer1Entered)
			<-releaseWriter1
			next := *prev.Clone()
			next.MCP.Servers[0].BaseURL = urlB
			return next, nil
		})
		errCh <- err
	}()

	<-writer1Entered

	go func() {
		_, err := s.UpdateConfig(func(prev *config.Config) (config.Config, error) {
			next := *prev.Clone()
			next.MCP.Servers[0].BaseURL = urlC
			return next, nil
		})
		errCh <- err
	}()

	close(releaseWriter1)
	require.NoError(t, <-errCh)
	require.NoError(t, <-errCh)

	finalCfg, err := s.GetConfig()
	require.NoError(t, err)
	require.Equal(t, urlC, finalCfg.MCP.Servers[0].BaseURL)

	finalAgent, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	require.Equal(t, []llm.EnabledMCPTool{{ServerOrigin: urlC, ToolName: "getJiraIssue"}}, finalAgent.EnabledMCPTools)
}

func TestUpdateConfigRemapUsesSavedAgentVersionsToKeep(t *testing.T) {
	s := setupTestStore(t)
	require.NoError(t, s.RunMigrations())

	const (
		serverID = "atlassian-server-id"
		oldURL   = "https://mcp.atlassian.com/v2/mcp"
		newURL   = "https://mcp.atlassian.com/v2/mcp?tools=all"
	)

	// Store currently enforces keep=2, and the agent already has 2 versions.
	s.SetAgentVersionsToKeep(2)
	require.NoError(t, s.SaveConfig(config.Config{
		AgentVersionsToKeep: 2,
		MCP: config.MCPConfig{
			Enabled: true,
			Servers: []config.MCPServerConfig{{ID: serverID, Name: "Atlassian", Enabled: true, BaseURL: oldURL}},
		},
	}))

	agent := testAgent("creator-1", "ret", "Retention")
	agent.EnabledMCPTools = []llm.EnabledMCPTool{{ServerOrigin: oldURL, ToolName: "getJiraIssue"}}
	require.NoError(t, s.CreateAgent(agent, SystemAgentVersionMeta()))
	agent.DisplayName = "Retention v2"
	require.NoError(t, s.UpdateAgent(agent, SystemAgentVersionMeta()))

	// Admin saves both the URL change AND AgentVersionsToKeep=0 (keep all).
	// The remap's version write must honor the newly saved 0 limit rather than
	// pruning version 1 using the stale in-memory limit of 2.
	_, err := s.UpdateConfig(func(prev *config.Config) (config.Config, error) {
		next := *prev.Clone()
		next.AgentVersionsToKeep = 0
		next.MCP.Servers[0].BaseURL = newURL
		return next, nil
	})
	require.NoError(t, err)

	versions, err := s.ListAgentVersions(agent.ID, 0, 10)
	require.NoError(t, err)
	require.Len(t, versions.Versions, 3, "version 1 must be preserved when the same save sets AgentVersionsToKeep=0")
}
