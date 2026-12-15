// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An update built from a copy of the agent read before a later write landed
// must be rejected rather than overwrite the newer row with stale values.
func TestAgentUpdateRejectsStaleSnapshot(t *testing.T) {
	s := setupTestStore(t)
	require.NoError(t, s.RunMigrations())

	agent := testAgent("creator-1", "stale-agent", "Stale Agent")
	agent.AdminUserIDs = []string{"delegate-1"}
	require.NoError(t, s.CreateAgent(agent, SystemAgentVersionMeta()))

	stale, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	require.NotNil(t, stale)

	revoked, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	require.NotNil(t, revoked)
	revoked.AdminUserIDs = nil
	require.NoError(t, s.UpdateAgent(revoked, AgentVersionMeta{ActorID: "sysadmin-1", Source: AgentVersionSourceUpdate}))
	require.Greater(t, revoked.UpdateAt, stale.UpdateAt)

	pageBefore, err := s.ListAgentVersions(agent.ID, 0, 50)
	require.NoError(t, err)

	stale.CustomInstructions = "written from a stale copy"
	err = s.UpdateAgent(stale, AgentVersionMeta{ActorID: "delegate-1", Source: AgentVersionSourceUpdate})
	assert.ErrorIs(t, err, ErrAgentStaleUpdate, "an update based on a superseded UpdateAt must be rejected")

	fetched, err := s.GetAgent(agent.ID)
	require.NoError(t, err)
	require.NotNil(t, fetched)
	assert.NotContains(t, fetched.AdminUserIDs, "delegate-1", "a stale write must not restore a removed admin")
	assert.Empty(t, fetched.AdminUserIDs)
	assert.Equal(t, revoked.CustomInstructions, fetched.CustomInstructions)
	assert.Equal(t, revoked.UpdateAt, fetched.UpdateAt)

	pageAfter, err := s.ListAgentVersions(agent.ID, 0, 50)
	require.NoError(t, err)
	assert.Equal(t, pageBefore.CurrentVersion, pageAfter.CurrentVersion, "a rejected stale write records no version")
}
