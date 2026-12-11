// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/agents"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/scopedsession"
	"github.com/mattermost/mattermost-plugin-agents/v2/skills"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type stubMCPAgentStore struct {
	items map[string]*llm.BotConfig
}

func (s *stubMCPAgentStore) CreateAgent(*llm.BotConfig, store.AgentVersionMeta) error { return nil }
func (s *stubMCPAgentStore) GetAgent(id string) (*llm.BotConfig, error)               { return s.items[id], nil }
func (s *stubMCPAgentStore) ListAgents() ([]*llm.BotConfig, error)                    { return nil, nil }
func (s *stubMCPAgentStore) ListAgentsByCreator(string) ([]*llm.BotConfig, error)     { return nil, nil }
func (s *stubMCPAgentStore) CountActiveAgents() (int, error)                          { return len(s.items), nil }
func (s *stubMCPAgentStore) UpdateAgent(*llm.BotConfig, store.AgentVersionMeta) error { return nil }
func (s *stubMCPAgentStore) DeleteAgent(id string) error {
	delete(s.items, id)
	return nil
}
func (s *stubMCPAgentStore) ListAgentVersions(string, int, int) (store.AgentVersionPage, error) {
	return store.AgentVersionPage{}, nil
}
func (s *stubMCPAgentStore) GetAgentVersion(string, int) (*store.AgentVersionDetail, error) {
	return nil, nil
}
func (s *stubMCPAgentStore) DeleteAgentVersions(string, []int) (int64, error) { return 0, nil }
func (s *stubMCPAgentStore) DeletePreviousAgentVersions(string) (int64, error) {
	return 0, nil
}

type stubMCPConfigStore struct {
	cfg *config.Config
}

func (s *stubMCPConfigStore) GetConfig() (*config.Config, error) { return s.cfg, nil }
func (s *stubMCPConfigStore) UpdateConfig(fn func(*config.Config) (config.Config, error)) (config.Config, error) {
	return fn(s.cfg)
}

type stubMCPSkillRepo struct {
	items map[string]skills.Skill
}

func (r *stubMCPSkillRepo) Create(sk skills.Skill) (skills.Skill, error) {
	sk.ID = model.NewId()
	sk.CreatedAt = model.GetMillis()
	sk.UpdatedAt = sk.CreatedAt
	r.items[sk.ID] = sk
	return sk, nil
}
func (r *stubMCPSkillRepo) Get(id string) (skills.Skill, error) {
	sk, ok := r.items[id]
	if !ok {
		return skills.Skill{}, skills.ErrNotFound
	}
	return sk, nil
}
func (r *stubMCPSkillRepo) Update(sk skills.Skill) (skills.Skill, error) {
	existing, ok := r.items[sk.ID]
	if !ok {
		return skills.Skill{}, skills.ErrNotFound
	}
	if sk.UpdatedAt != 0 && sk.UpdatedAt != existing.UpdatedAt {
		return skills.Skill{}, skills.ErrStaleUpdate
	}
	sk.UpdatedAt = existing.UpdatedAt + 1
	r.items[sk.ID] = sk
	return sk, nil
}
func (r *stubMCPSkillRepo) Delete(string, string) error                      { return nil }
func (r *stubMCPSkillRepo) ListForUser(string, bool) ([]skills.Skill, error) { return nil, nil }
func (r *stubMCPSkillRepo) SetPinned(string, string, bool) error             { return nil }
func (r *stubMCPSkillRepo) GetPinnedIDs(string, bool) ([]string, error)      { return nil, nil }

func TestMCPBackends_AuditRecordsSanitizationAndScopedRejection(t *testing.T) {
	ownerID := model.NewId()
	const sentinelTemplate = "TOP_SECRET_MCP_SKILL_TEMPLATE"
	const sentinelUpstream = "SECRET_UPSTREAM_BODY_API_KEY_12345"

	mockAPI := &plugintest.API{}
	mockAPI.On("GetLicense").Return(&model.License{SkuShortName: model.LicenseShortSkuEnterpriseAdvanced}).Maybe()
	mockAPI.On("GetConfig").Return(&model.Config{}).Maybe()
	mockAPI.On("HasPermissionTo", ownerID, model.PermissionManageSystem).Return(true).Maybe()
	mockAPI.On("HasPermissionTo", ownerID, mock.Anything).Return(false).Maybe()
	mockAPI.On("LogDebug", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()

	var auditRecs []*model.AuditRecord
	mockAPI.On("LogAuditRec", mock.Anything).Run(func(args mock.Arguments) {
		if rec, ok := args.Get(0).(*model.AuditRecord); ok {
			auditRecs = append(auditRecs, rec)
		}
	}).Maybe()

	pluginAPI := pluginapi.NewClient(mockAPI, nil)
	ac := accesscontrol.New(accesscontrol.NewPluginAPIClient(mockAPI), mockAPI, func() map[string]string { return nil }, &pluginAPI.Log)

	agentID := model.NewId()
	botUserID := model.NewId()
	mockAPI.On("DeleteAccessControlPolicy", ownerID, accesscontrol.ResourceTypeAgent, agentID).Return(nil).Maybe()
	mockAPI.On("UpdateBotActive", botUserID, false).Return(nil, model.NewAppError("UpdateBotActive", "err", nil, sentinelUpstream, 500)).Once()

	agMgr := &agents.Manager{
		ACL:   agents.ACL{PluginAPI: pluginAPI, AccessChecker: ac},
		Store: &stubMCPAgentStore{items: map[string]*llm.BotConfig{agentID: {ID: agentID, BotUserID: botUserID, CreatorID: ownerID, Name: "bot1", DisplayName: "Bot 1", ServiceID: "svc1"}}},
		ConfigStore: &stubMCPConfigStore{cfg: &config.Config{
			Services: []llm.ServiceConfig{{ID: "svc1", Name: "OpenAI", Type: llm.ServiceTypeOpenAI, APIKey: "sk-test", DefaultModel: "gpt-4o"}},
		}},
		LicenseChecker: enterprise.NewLicenseChecker(pluginAPI),
		FetchModels: func(context.Context, llm.ServiceConfig) ([]llm.ModelInfo, error) {
			return nil, errors.New("upstream 502: " + sentinelUpstream)
		},
	}
	skCat := skills.NewCatalog(&stubMCPSkillRepo{items: map[string]skills.Skill{}}, pluginAPI, nil, enterprise.NewLicenseChecker(pluginAPI))

	backends := newMCPBackends(pluginAPI, agMgr, nil, nil, skCat)

	// 1. Skill create + stale patch propagate HTTP plugin.Context metadata, emit accurate status codes, and never leak template content.
	reqCtx := auth.WithPluginContext(context.Background(), &plugin.Context{
		RequestId: "req-123",
		IPAddress: "203.0.113.42",
		UserAgent: "mcp-test-client/1.0",
		SessionId: "sess-abc",
	})
	created, err := backends.Skills.Create(reqCtx, ownerID, skills.CreateInput{
		Name:     "Standup",
		Template: sentinelTemplate,
	})
	require.NoError(t, err)

	newName := "Standup v2"
	_, err = backends.Skills.Patch(reqCtx, ownerID, created.ID, skills.Patch{Name: &newName, UpdatedAt: 1})
	require.ErrorIs(t, err, skills.ErrStaleUpdate)

	// 2. Missing agent delete audits as 404 (not 500).
	err = backends.Agents.DeleteAgent(reqCtx, ownerID, model.NewId())
	require.ErrorIs(t, err, agents.ErrNotFound)

	// 3. Agent delete surfaces bot deactivation failure with botUserID and audit marker, without leaking upstream detail.
	err = backends.Agents.DeleteAgent(reqCtx, ownerID, agentID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), botUserID)
	assert.NotContains(t, err.Error(), sentinelUpstream)

	// 4. Upstream provider 5xx errors in ListProviderModels are sanitized before returning to MCP callers.
	_, err = backends.Agents.ListProviderModels(context.Background(), ownerID, "svc1")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), sentinelUpstream)

	// 5. Scoped session contexts are rejected fail-closed at the backend layer.
	scopedCtx := scopedsession.WithBinding(context.Background(), scopedsession.NewBinding(scopedsession.NewRunScope(model.NewId(), []string{model.NewId()}, model.NewId())))
	_, _, err = backends.Skills.List(scopedCtx, ownerID)
	require.ErrorIs(t, err, errScopedBackendDenied)
	_, err = backends.Agents.ListAgents(scopedCtx, ownerID)
	require.ErrorIs(t, err, errScopedBackendDenied)

	// 6. Panicking handler inside mcpAuditor.run still emits a 500 fail audit record before re-panicking.
	aud := mcpAuditor{pluginAPI: pluginAPI}
	require.Panics(t, func() {
		_ = aud.run(reqCtx, audit.EventDeleteSkill, ownerID, func(context.Context) error {
			panic("boom")
		})
	})

	require.Len(t, auditRecs, 5)
	assert.Equal(t, audit.EventCreateSkill, auditRecs[0].EventName)
	assert.Equal(t, model.AuditStatusSuccess, auditRecs[0].Status)
	assert.Equal(t, "203.0.113.42", auditRecs[0].Actor.IpAddress)
	assert.Equal(t, "mcp-test-client/1.0", auditRecs[0].Actor.Client)
	assert.Equal(t, audit.EventUpdateSkill, auditRecs[1].EventName)
	assert.Equal(t, http.StatusConflict, auditRecs[1].Error.Code)
	assert.Equal(t, audit.EventDeleteAgent, auditRecs[2].EventName)
	assert.Equal(t, http.StatusNotFound, auditRecs[2].Error.Code)
	assert.Equal(t, audit.EventDeleteAgent, auditRecs[3].EventName)
	assert.Equal(t, model.AuditStatusFail, auditRecs[3].Status)
	assert.Equal(t, true, auditRecs[3].EventData.Parameters["bot_deactivation_failed"])
	assert.Equal(t, audit.EventDeleteSkill, auditRecs[4].EventName)
	assert.Equal(t, http.StatusInternalServerError, auditRecs[4].Error.Code)

	for _, rec := range auditRecs {
		raw, marshalErr := json.Marshal(rec)
		require.NoError(t, marshalErr)
		assert.NotContains(t, string(raw), sentinelTemplate)
		assert.NotContains(t, string(raw), sentinelUpstream)
	}
}
