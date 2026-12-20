// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise/enterprisetest"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestPreflightRoutineSkillsMissing(t *testing.T) {
	mockAPI := &plugintest.API{}
	mockAPI.On("GetLicense").Return(enterprisetest.LicenseFor(enterprise.LevelEnterprise)).Maybe()
	mockAPI.On("GetConfig").Return(&model.Config{}).Maybe()
	mockAPI.On("LogDebug", mock.Anything).Maybe()
	client := pluginapi.NewClient(mockAPI, &plugintest.Driver{})
	license := enterprise.NewLicenseChecker(client)

	c := &Conversations{
		configProvider: routineTestConfig{enabled: true},
		licenseChecker: license,
		skillTemplates: mapSkillLoader{},
	}

	result, err := c.PreflightRoutine(t.Context(), PreflightInput{
		Prompt:         "Do the thing",
		SkillIDs:       []string{"missing"},
		AgentID:        "agent1",
		DeliveryUserID: "user1",
		OwnerUserID:    "user1",
	})
	require.NoError(t, err)
	assert.False(t, result.Ready)
	require.Len(t, result.Issues, 1)
	assert.Equal(t, PreflightCodeSkillsMissing, result.Issues[0].Code)
	assert.True(t, result.Issues[0].Blocking)
}
