// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/agentconfig"
	"github.com/mattermost/mattermost-plugin-agents/v2/agentsetup"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/projects"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
)

const (
	projectSysadminID    = "projectsysadmin00000000000"
	projectBotActorID    = "projectbotactor00000000000"
	projectDeactivatedID = "projectgone000000000000000"
	projectInstructions  = "SENTINEL-PROJECT-INSTRUCTIONS"
)

type projectAgentEnv struct {
	*setupTestEnv
	agent     *llm.BotConfig
	published []map[string]any
}

// setupProjectAgentEnv wires the real projects service, as the plugin does,
// in front of a project agent whose project is in state.
func setupProjectAgentEnv(t *testing.T, state string) *projectAgentEnv {
	t.Helper()
	env := setupAgentSetupEnv(t, true)
	agent := &llm.BotConfig{
		ID: setupProjectAgentID, CreatorID: setupLeadID, BotUserID: setupProjectBotID,
		Name: "project-launch", DisplayName: projectSetupTitle, ServiceID: "svc-1",
		CustomInstructions: projectInstructions,
		ProjectChannelID:   projectChannelP, UseServiceAccountAuth: true, ScopedChannelMode: true,
		EnabledMCPTools: projects.ProjectEmbeddedTools(),
	}
	env.agentStore.agents[setupProjectAgentID] = agent
	projectBot := bots.NewBot(*agent, llm.ServiceConfig{ID: "svc-1"}, &model.Bot{UserId: setupProjectBotID, Username: agent.Name, DisplayName: projectSetupTitle}, nil)
	env.setBots(env.bot, projectBot)

	pe := &projectAgentEnv{setupTestEnv: env, agent: agent}
	service := projects.New(projects.Deps{
		Store: projectStoreStub{project: &store.Project{
			ChannelID: projectChannelP, TeamID: "team", AgentID: setupProjectAgentID, AgentBotUserID: setupProjectBotID,
			State: state, LeadUserID: setupLeadID,
		}},
		Platform: projectPlatformStub{
			users: map[string]*model.User{
				setupLeadID:          {Id: setupLeadID, Roles: model.SystemUserRoleId},
				projectMemberID:      {Id: projectMemberID, Roles: model.SystemUserRoleId},
				projectAdminID:       {Id: projectAdminID, Roles: model.SystemUserRoleId},
				projectGuestID:       {Id: projectGuestID, Roles: model.SystemGuestRoleId},
				projectSysadminID:    {Id: projectSysadminID, Roles: model.SystemAdminRoleId + " " + model.SystemUserRoleId},
				projectBotActorID:    {Id: projectBotActorID, Roles: model.SystemUserRoleId, IsBot: true},
				projectDeactivatedID: {Id: projectDeactivatedID, Roles: model.SystemUserRoleId, DeleteAt: 1},
				testUserID:           {Id: testUserID, Roles: model.SystemUserRoleId},
			},
			members: []string{setupLeadID, projectMemberID, projectAdminID, projectGuestID, projectBotActorID, projectDeactivatedID, setupProjectBotID},
			// Mattermost grants system admins every channel permission; the
			// guest, bot and deactivated user hold the role but must still be
			// refused.
			admins:    []string{setupLeadID, projectAdminID, projectGuestID, projectSysadminID, projectBotActorID, projectDeactivatedID},
			published: &pe.published,
		},
		Bots:      env.bots,
		Threads:   projectThreadsStub{},
		Config:    projectsEnabled{},
		AutoReply: projectAutoReplyStub{},
	})
	configs := env.api.AgentConfigService()
	configs.SetAuthorizer(service.Authorizer(configs.Authorizer()))
	env.api.SetProjects(service)
	env.setup.RegisterExtension(service)
	return pe
}

func (e *projectAgentEnv) stored() *llm.BotConfig {
	return e.agentStore.agents[setupProjectAgentID]
}

// putBody is the body the agent editor sends: the stored agent with
// overrides.
func (e *projectAgentEnv) putBody(overrides map[string]any) map[string]any {
	stored := e.stored()
	body := updateAgentBodyFromStored(stored, map[string]any{
		"scopedChannelMode":     stored.ScopedChannelMode,
		"scopedExtraChannelIDs": stored.ScopedExtraChannelIDs,
	})
	for k, v := range overrides {
		body[k] = v
	}
	return body
}

func TestProjectAgentConfigRoutesAuthorization(t *testing.T) {
	tests := []struct {
		name       string
		actor      string
		state      string
		wantManage bool
	}{
		{name: "channel admin", actor: projectAdminID, state: store.ProjectStateActive, wantManage: true},
		{name: "project lead who is a channel admin", actor: setupLeadID, state: store.ProjectStateActive, wantManage: true},
		{name: "system admin", actor: projectSysadminID, state: store.ProjectStateActive, wantManage: true},
		{name: "member who isn't a channel admin", actor: projectMemberID, state: store.ProjectStateActive},
		{name: "guest with the channel admin role", actor: projectGuestID, state: store.ProjectStateActive},
		{name: "bot with the channel admin role", actor: projectBotActorID, state: store.ProjectStateActive},
		{name: "deactivated channel admin", actor: projectDeactivatedID, state: store.ProjectStateActive},
		{name: "non-member", actor: testUserID, state: store.ProjectStateActive},
		{name: "channel admin after the project ended", actor: projectAdminID, state: store.ProjectStateEnded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := setupProjectAgentEnv(t, tt.state)
			defer env.Cleanup(t)

			get := doRequest(env.api, http.MethodGet, "/agents/"+setupProjectAgentID, nil, tt.actor)
			versions := doRequest(env.api, http.MethodGet, "/agents/"+setupProjectAgentID+"/versions", nil, tt.actor)
			services := doRequest(env.api, http.MethodGet, "/services?agent_id="+setupProjectAgentID, nil, tt.actor)
			put := doRequest(env.api, http.MethodPut, "/agents/"+setupProjectAgentID, env.putBody(map[string]any{"customInstructions": "Track the launch gates."}), tt.actor)

			if !tt.wantManage {
				assert.Equal(t, http.StatusNotFound, get.Result().StatusCode, "a project agent stays hidden from people who don't manage it")
				assert.NotContains(t, get.Body.String(), projectInstructions)
				assert.Equal(t, http.StatusForbidden, versions.Result().StatusCode)
				assert.Equal(t, http.StatusForbidden, services.Result().StatusCode)
				assert.Equal(t, http.StatusForbidden, put.Result().StatusCode)
				assert.Equal(t, projectInstructions, env.stored().CustomInstructions)
				return
			}
			require.Equal(t, http.StatusOK, get.Result().StatusCode, get.Body.String())
			assert.Contains(t, get.Body.String(), projectInstructions)
			assert.Equal(t, http.StatusOK, versions.Result().StatusCode, versions.Body.String())
			assert.Equal(t, http.StatusOK, services.Result().StatusCode, services.Body.String())
			require.Equal(t, http.StatusOK, put.Result().StatusCode, put.Body.String())
			assert.Equal(t, "Track the launch gates.", env.stored().CustomInstructions)

			restore := doRequest(env.api, http.MethodPost, "/agents/"+setupProjectAgentID+"/versions/1/restore", nil, tt.actor)
			require.Equal(t, http.StatusOK, restore.Result().StatusCode, restore.Body.String())
			assert.Equal(t, projectInstructions, env.stored().CustomInstructions)
		})
	}
}

func TestProjectAgentListStaysHidden(t *testing.T) {
	env := setupProjectAgentEnv(t, store.ProjectStateActive)
	defer env.Cleanup(t)

	for _, actor := range []string{projectAdminID, projectSysadminID, testUserID} {
		recorder := doRequest(env.api, http.MethodGet, "/agents", nil, actor)
		require.Equal(t, http.StatusOK, recorder.Result().StatusCode)
		assert.NotContains(t, recorder.Body.String(), setupProjectAgentID, "the general list never shows project agents")
	}
}

func TestProjectAgentInvariants(t *testing.T) {
	tests := []struct {
		name      string
		overrides map[string]any
	}{
		{name: "turning scoped channel mode off", overrides: map[string]any{"scopedChannelMode": false}},
		{name: "turning the service account off", overrides: map[string]any{"useServiceAccountAuth": false}},
		{name: "renaming the bot", overrides: map[string]any{"username": "launch-renamed"}},
		{name: "adding a scoped extra channel", overrides: map[string]any{"scopedExtraChannelIDs": []string{"otherchannel00000000000000"}}},
		{name: "using every new MCP tool", overrides: map[string]any{"autoEnableNewMCPTools": true}},
	}
	for _, tt := range tests {
		t.Run("PUT "+tt.name, func(t *testing.T) {
			for _, actor := range []string{projectAdminID, projectSysadminID} {
				env := setupProjectAgentEnv(t, store.ProjectStateActive)
				before := *env.stored()

				recorder := doRequest(env.api, http.MethodPut, "/agents/"+setupProjectAgentID, env.putBody(tt.overrides), actor)
				assert.Contains(t, []int{http.StatusForbidden, http.StatusBadRequest}, recorder.Result().StatusCode, recorder.Body.String())
				assert.Equal(t, before, *env.stored(), "a refused write changes nothing")
				env.Cleanup(t)
			}
		})
	}

	t.Run("restoring a version that breaks the invariants", func(t *testing.T) {
		env := setupProjectAgentEnv(t, store.ProjectStateActive)
		defer env.Cleanup(t)
		unscoped := *env.stored()
		unscoped.ScopedChannelMode = false
		env.agentStore.versions[setupProjectAgentID] = []store.AgentVersionDetail{
			{Version: 1, Source: store.AgentVersionSourceInitial, ChangedFields: []string{}, Config: mockVersionSnapshot(&unscoped)},
			{Version: 2, Source: store.AgentVersionSourceUpdate, ChangedFields: []string{}, Config: mockVersionSnapshot(env.stored())},
		}

		recorder := doRequest(env.api, http.MethodPost, "/agents/"+setupProjectAgentID+"/versions/1/restore", nil, projectAdminID)
		assert.Equal(t, http.StatusForbidden, recorder.Result().StatusCode, recorder.Body.String())
		assert.True(t, env.stored().ScopedChannelMode)
	})

	t.Run("deleting while the project is active", func(t *testing.T) {
		for _, actor := range []string{projectAdminID, projectSysadminID, setupLeadID} {
			env := setupProjectAgentEnv(t, store.ProjectStateActive)
			recorder := doRequest(env.api, http.MethodDelete, "/agents/"+setupProjectAgentID, nil, actor)
			assert.Equal(t, http.StatusBadRequest, recorder.Result().StatusCode)
			assert.Contains(t, recorder.Body.String(), "end the project instead")
			assert.Zero(t, env.stored().DeleteAt)
			env.Cleanup(t)
		}
	})

	t.Run("changing the avatar", func(t *testing.T) {
		env := setupProjectAgentEnv(t, store.ProjectStateActive)
		defer env.Cleanup(t)
		recorder := doRequest(env.api, http.MethodPost, "/agents/"+setupProjectAgentID+"/avatar", nil, projectAdminID)
		assert.Equal(t, http.StatusBadRequest, recorder.Result().StatusCode)
	})

	t.Run("self setup can't break them", func(t *testing.T) {
		env := setupProjectAgentEnv(t, store.ProjectStateActive)
		defer env.Cleanup(t)
		before := *env.stored()
		for _, change := range []func(*llm.BotConfig){
			func(cfg *llm.BotConfig) { cfg.ScopedChannelMode = false },
			func(cfg *llm.BotConfig) { cfg.ProjectChannelID = "otherchannel00000000000000" },
			func(cfg *llm.BotConfig) { cfg.AutoEnableNewMCPTools = true },
		} {
			_, err := env.api.AgentConfigService().Update(context.Background(), agentconfig.UpdateRequest{
				ActorID:            projectAdminID,
				AgentID:            setupProjectAgentID,
				Apply:              func(cfg *llm.BotConfig) error { change(cfg); return nil },
				Meta:               store.AgentVersionMeta{ActorID: projectAdminID, Source: store.AgentVersionSourceSelfSetup},
				SelfSetupConfirmed: true,
			})
			require.ErrorIs(t, err, projects.ErrProjectAgentInvariant)
			assert.Equal(t, agentconfig.KindForbidden, agentconfig.KindOf(err))
		}
		assert.Equal(t, before, *env.stored())
	})
}

// A non-project agent can't be made a project agent through any write.
func TestAgentCantBecomeAProjectAgent(t *testing.T) {
	env := setupProjectAgentEnv(t, store.ProjectStateActive)
	defer env.Cleanup(t)
	_, err := env.api.AgentConfigService().Update(context.Background(), agentconfig.UpdateRequest{
		ActorID: testUserID,
		AgentID: setupAgentID,
		Apply:   func(cfg *llm.BotConfig) error { cfg.ProjectChannelID = projectChannelP; return nil },
		Meta:    store.AgentVersionMeta{ActorID: testUserID, Source: store.AgentVersionSourceUpdate},
	})
	require.ErrorIs(t, err, projects.ErrProjectAgentInvariant)
	assert.False(t, env.agentStore.agents[setupAgentID].IsProjectAgent())
}

func TestProjectResponseCanManageAgent(t *testing.T) {
	tests := []struct {
		name  string
		actor string
		want  bool
	}{
		{name: "channel admin", actor: projectAdminID, want: true},
		{name: "system admin", actor: projectSysadminID, want: true},
		{name: "member", actor: projectMemberID},
		{name: "guest", actor: projectGuestID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := setupProjectAgentEnv(t, store.ProjectStateActive)
			defer env.Cleanup(t)

			recorder := doRequest(env.api, http.MethodGet, "/projects/"+projectChannelP, nil, tt.actor)
			require.Equal(t, http.StatusOK, recorder.Result().StatusCode, recorder.Body.String())
			var got map[string]any
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &got))
			assert.Equal(t, tt.want, got["can_manage_agent"], "the response always says whether the viewer may configure the agent")
		})
	}
}

// Finishing setup, or any other change to the agent, sends the project to
// its channel so the pane shows it at once; broadcasts carry nothing about
// one viewer.
func TestProjectAgentChangeIsBroadcast(t *testing.T) {
	env := setupProjectAgentEnv(t, store.ProjectStateActive)
	defer env.Cleanup(t)

	llmCtx := &llm.Context{
		RequestingUser: &model.User{Id: projectAdminID},
		Channel:        &model.Channel{Id: projectChannelP, Type: model.ChannelTypeOpen, Name: "launch"},
	}
	llmCtx.ToolCatalog.InteractiveUserPresent = true
	tools := env.setup.OperationTools(context.Background(), env.bots.GetBotByID(setupProjectBotID), llmCtx)
	_, err := callSetupTool(t, setupTool(t, tools, agentsetup.ToolCompleteSetup), llmCtx, map[string]any{})
	require.NoError(t, err)

	require.NotEmpty(t, env.published)
	last := env.published[len(env.published)-1]
	assert.Equal(t, true, last["setup_completed"])
	assert.NotContains(t, last, "can_manage_agent")
}

func TestProjectAgentAuditRecordsCarryNoContent(t *testing.T) {
	env := setupProjectAgentEnv(t, store.ProjectStateActive)
	defer env.Cleanup(t)
	records := env.CaptureAuditRecords()

	const planted = "SENTINEL-PLANTED-INSTRUCTIONS"
	ok := doRequest(env.api, http.MethodPut, "/agents/"+setupProjectAgentID, env.putBody(map[string]any{"customInstructions": planted}), projectAdminID)
	require.Equal(t, http.StatusOK, ok.Result().StatusCode, ok.Body.String())
	refused := doRequest(env.api, http.MethodPut, "/agents/"+setupProjectAgentID, env.putBody(map[string]any{"customInstructions": planted, "scopedChannelMode": false}), projectAdminID)
	require.Equal(t, http.StatusForbidden, refused.Result().StatusCode)
	denied := doRequest(env.api, http.MethodPut, "/agents/"+setupProjectAgentID, env.putBody(map[string]any{"customInstructions": planted}), projectMemberID)
	require.Equal(t, http.StatusForbidden, denied.Result().StatusCode)

	require.Len(t, *records, 3)
	for i, rec := range *records {
		assert.Equal(t, AuditEventUpdateAgent, rec.EventName)
		assert.Equal(t, setupProjectAgentID, rec.EventData.Parameters["agents.agent.id"])
		raw, err := json.Marshal(rec)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), planted, "record %d must not carry instructions", i)
		assert.NotContains(t, string(raw), projectInstructions, "record %d must not carry instructions", i)
	}
	assert.Equal(t, model.AuditStatusSuccess, (*records)[0].Status)
	assert.Equal(t, model.AuditStatusFail, (*records)[1].Status)
	assert.Equal(t, model.AuditStatusFail, (*records)[2].Status)
}
