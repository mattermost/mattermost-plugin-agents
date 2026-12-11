// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package agents

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type memoryAgentStore struct {
	agents map[string]*llm.BotConfig
}

func (s *memoryAgentStore) CreateAgent(cfg *llm.BotConfig, _ store.AgentVersionMeta) error {
	cp := *cfg
	s.agents[cfg.ID] = &cp
	return nil
}
func (s *memoryAgentStore) GetAgent(id string) (*llm.BotConfig, error) { return s.agents[id], nil }
func (s *memoryAgentStore) ListAgents() ([]*llm.BotConfig, error) {
	out := make([]*llm.BotConfig, 0, len(s.agents))
	for _, a := range s.agents {
		out = append(out, a)
	}
	return out, nil
}
func (s *memoryAgentStore) ListAgentsByCreator(string) ([]*llm.BotConfig, error) { return nil, nil }
func (s *memoryAgentStore) CountActiveAgents() (int, error)                      { return len(s.agents), nil }
func (s *memoryAgentStore) UpdateAgent(cfg *llm.BotConfig, _ store.AgentVersionMeta) error {
	cp := *cfg
	s.agents[cfg.ID] = &cp
	return nil
}
func (s *memoryAgentStore) DeleteAgent(id string) error {
	delete(s.agents, id)
	return nil
}
func (s *memoryAgentStore) ListAgentVersions(string, int, int) (store.AgentVersionPage, error) {
	return store.AgentVersionPage{}, nil
}
func (s *memoryAgentStore) GetAgentVersion(string, int) (*store.AgentVersionDetail, error) {
	return nil, nil
}
func (s *memoryAgentStore) DeleteAgentVersions(string, []int) (int64, error) { return 0, nil }
func (s *memoryAgentStore) DeletePreviousAgentVersions(string) (int64, error) {
	return 0, nil
}

type errConfigStore struct{ err error }

func (e errConfigStore) GetConfig() (*config.Config, error) { return nil, e.err }
func (e errConfigStore) UpdateConfig(func(*config.Config) (config.Config, error)) (config.Config, error) {
	return config.Config{}, e.err
}

func TestManagerStatusUnknownDeactivateFailureAndVersionBounds(t *testing.T) {
	adminID := model.NewId()
	agentID := model.NewId()
	botUserID := model.NewId()

	mockAPI := &plugintest.API{}
	mockAPI.On("GetLicense").Return(&model.License{SkuShortName: model.LicenseShortSkuEnterpriseAdvanced}).Maybe()
	mockAPI.On("GetConfig").Return(&model.Config{}).Maybe()
	mockAPI.On("HasPermissionTo", adminID, model.PermissionManageSystem).Return(true).Maybe()
	mockAPI.On("HasPermissionTo", adminID, mock.Anything).Return(false).Maybe()
	mockAPI.On("LogWarn", mock.Anything, mock.Anything, mock.Anything).Maybe()
	mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	mockAPI.On("LogDebug", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	mockAPI.On("DeleteAccessControlPolicy", adminID, accesscontrol.ResourceTypeAgent, agentID).Return(nil).Maybe()
	mockAPI.On("UpdateBotActive", botUserID, false).Return(nil, model.NewAppError("UpdateBotActive", "err", nil, "", 500)).Once()

	pluginAPI := pluginapi.NewClient(mockAPI, nil)
	ac := accesscontrol.New(accesscontrol.NewPluginAPIClient(mockAPI), mockAPI, func() map[string]string { return nil }, &pluginAPI.Log)

	agStore := &memoryAgentStore{
		agents: map[string]*llm.BotConfig{
			agentID: {ID: agentID, BotUserID: botUserID, CreatorID: adminID, Name: "helper", DisplayName: "Helper", ServiceID: "svc1"},
		},
	}

	mgr := &Manager{
		ACL:            ACL{PluginAPI: pluginAPI, AccessChecker: ac},
		Store:          agStore,
		ConfigStore:    errConfigStore{err: errors.New("db unavailable")},
		LicenseChecker: enterprise.NewLicenseChecker(pluginAPI),
	}

	listRes, err := mgr.List(context.Background(), adminID)
	require.NoError(t, err)
	require.Len(t, listRes.Items, 1)
	assert.True(t, listRes.StatusUnknown)
	assert.True(t, listRes.Items[0].StatusUnknown)

	_, err = mgr.ListVersions(context.Background(), adminID, agentID, math.MaxInt32+1, 10)
	require.ErrorIs(t, err, ErrValidation)

	gotBotID, deactivateErr, err := mgr.Delete(context.Background(), adminID, agentID)
	require.NoError(t, err)
	assert.Equal(t, botUserID, gotBotID)
	require.Error(t, deactivateErr)
}

type okConfigStore struct{ cfg *config.Config }

func (o okConfigStore) GetConfig() (*config.Config, error) { return o.cfg, nil }
func (o okConfigStore) UpdateConfig(fn func(*config.Config) (config.Config, error)) (config.Config, error) {
	return fn(o.cfg)
}

func TestManagerFailClosedNilLicenseAndEmptyPatch(t *testing.T) {
	adminID := model.NewId()
	agentID := model.NewId()

	mockAPI := &plugintest.API{}
	mockAPI.On("HasPermissionTo", adminID, model.PermissionManageSystem).Return(true).Maybe()
	mockAPI.On("HasPermissionTo", adminID, mock.Anything).Return(false).Maybe()
	pluginAPI := pluginapi.NewClient(mockAPI, nil)

	agStore := &memoryAgentStore{
		agents: map[string]*llm.BotConfig{
			agentID: {ID: agentID, CreatorID: adminID, Name: "helper", DisplayName: "Helper", ServiceID: "svc1"},
		},
	}

	mgr := &Manager{
		ACL:   ACL{PluginAPI: pluginAPI},
		Store: agStore,
		ConfigStore: okConfigStore{cfg: &config.Config{
			Services: []llm.ServiceConfig{{ID: "svc1", Name: "OpenAI", Type: llm.ServiceTypeOpenAI, APIKey: "sk-test", DefaultModel: "gpt-4o"}},
		}},
	}

	// Nil LicenseChecker must fail closed to the 1-agent free cap.
	err := mgr.CheckCreateAllowed(adminID)
	var licErr *enterprise.LicenseError
	require.ErrorAs(t, err, &licErr)

	listRes, err := mgr.List(context.Background(), adminID)
	require.NoError(t, err)
	assert.True(t, listRes.HasActiveCap)
	assert.Equal(t, 1, listRes.ActiveCount)

	// Empty Patch must be rejected as ErrValidation.
	_, err = mgr.Patch(context.Background(), adminID, agentID, Patch{})
	require.ErrorIs(t, err, ErrValidation)
}
