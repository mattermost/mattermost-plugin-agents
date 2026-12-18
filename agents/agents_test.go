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
	agents       map[string]*llm.BotConfig
	beforeUpdate func()
}

func (s *memoryAgentStore) CreateAgent(cfg *llm.BotConfig, _ store.AgentVersionMeta) error {
	cp := *cfg
	s.agents[cfg.ID] = &cp
	return nil
}
func (s *memoryAgentStore) GetAgent(id string) (*llm.BotConfig, error) {
	a, ok := s.agents[id]
	if !ok {
		return nil, nil
	}
	cp := *a
	return &cp, nil
}
func (s *memoryAgentStore) ListAgents() ([]*llm.BotConfig, error) {
	out := make([]*llm.BotConfig, 0, len(s.agents))
	for _, a := range s.agents {
		cp := *a
		out = append(out, &cp)
	}
	return out, nil
}
func (s *memoryAgentStore) ListAgentsByCreator(string) ([]*llm.BotConfig, error) { return nil, nil }
func (s *memoryAgentStore) CountActiveAgents() (int, error)                      { return len(s.agents), nil }
func (s *memoryAgentStore) UpdateAgent(cfg *llm.BotConfig, meta store.AgentVersionMeta) error {
	if s.beforeUpdate != nil {
		hook := s.beforeUpdate
		s.beforeUpdate = nil
		hook()
	}
	existing, ok := s.agents[cfg.ID]
	if !ok {
		return errors.New("not found")
	}
	expected := meta.ExpectedUpdateAt
	if expected == 0 {
		expected = cfg.UpdateAt
	}
	if expected != existing.UpdateAt {
		return store.ErrAgentStaleUpdate
	}
	cp := *cfg
	cp.UpdateAt = existing.UpdateAt + 1
	cfg.UpdateAt = cp.UpdateAt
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

type recordingAgentNotifier struct {
	notified []string
}

func (n *recordingAgentNotifier) PublishAgentUpdate(agentID string) error {
	n.notified = append(n.notified, agentID)
	return nil
}

func TestManagerPatchOptimisticConcurrency(t *testing.T) {
	adminID := model.NewId()
	agentID := model.NewId()
	botUserID := model.NewId()

	newDisplayName := "Helper Renamed"
	newUsername := "alpha"

	tests := []struct {
		name               string
		patch              Patch
		simulateRace       func(a *llm.BotConfig)
		wantErr            error
		wantDisplayName    string
		wantModel          string
		wantUsername       string
		wantReconcileBotTo string
		wantRefreshNotify  bool
	}{
		{
			name:              "uncontended display-name patch preserves existing model",
			patch:             Patch{DisplayName: &newDisplayName},
			wantDisplayName:   newDisplayName,
			wantModel:         "model-a",
			wantUsername:      "helper",
			wantRefreshNotify: true,
		},
		{
			name:  "contended display-name patch fails with ErrConflict and preserves concurrent model",
			patch: Patch{DisplayName: &newDisplayName},
			simulateRace: func(a *llm.BotConfig) {
				a.Model = "model-b"
				a.UpdateAt = 200
			},
			wantErr:         ErrConflict,
			wantDisplayName: "Helper",
			wantModel:       "model-b",
			wantUsername:    "helper",
		},
		{
			name:  "contended username patch reconciles bot back to committed unchanged username and refreshes",
			patch: Patch{Username: &newUsername},
			simulateRace: func(a *llm.BotConfig) {
				a.Model = "model-b"
				a.UpdateAt = 200
			},
			wantErr:            ErrConflict,
			wantDisplayName:    "Helper",
			wantModel:          "model-b",
			wantUsername:       "helper",
			wantReconcileBotTo: "helper",
			wantRefreshNotify:  true,
		},
		{
			name:  "contended username patch after concurrent rename reconciles bot to winning username and refreshes",
			patch: Patch{Username: &newUsername},
			simulateRace: func(a *llm.BotConfig) {
				a.Name = "beta"
				a.Model = "model-b"
				a.UpdateAt = 200
			},
			wantErr:            ErrConflict,
			wantDisplayName:    "Helper",
			wantModel:          "model-b",
			wantUsername:       "beta",
			wantReconcileBotTo: "beta",
			wantRefreshNotify:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI := &plugintest.API{}
			mockAPI.On("GetLicense").Return(&model.License{SkuShortName: model.LicenseShortSkuEnterpriseAdvanced}).Maybe()
			mockAPI.On("GetConfig").Return(&model.Config{}).Maybe()
			mockAPI.On("HasPermissionTo", adminID, model.PermissionManageSystem).Return(true).Maybe()
			mockAPI.On("HasPermissionTo", adminID, mock.Anything).Return(false).Maybe()
			mockAPI.On("LogWarn", mock.Anything, mock.Anything, mock.Anything).Maybe()
			mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
			mockAPI.On("LogDebug", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()

			if tc.patch.Username != nil {
				mockAPI.On("GetUserByUsername", newUsername).Return(nil, model.NewAppError("GetUserByUsername", "app.user.get_by_username.app_error", nil, "", 404)).Once()
				mockAPI.On("PatchBot", botUserID, mock.MatchedBy(func(p *model.BotPatch) bool {
					return p != nil && p.Username != nil && *p.Username == newUsername
				})).Return(&model.Bot{UserId: botUserID, Username: newUsername}, nil).Once()
			}
			if tc.wantReconcileBotTo != "" {
				target := tc.wantReconcileBotTo
				mockAPI.On("PatchBot", botUserID, mock.MatchedBy(func(p *model.BotPatch) bool {
					return p != nil && p.Username != nil && *p.Username == target
				})).Return(&model.Bot{UserId: botUserID, Username: target}, nil).Once()
			}
			if tc.patch.DisplayName != nil && tc.wantErr == nil {
				mockAPI.On("PatchBot", botUserID, mock.MatchedBy(func(p *model.BotPatch) bool {
					return p != nil && p.DisplayName != nil && *p.DisplayName == newDisplayName
				})).Return(&model.Bot{UserId: botUserID, DisplayName: newDisplayName}, nil).Once()
			}

			pluginAPI := pluginapi.NewClient(mockAPI, nil)
			ac := accesscontrol.New(accesscontrol.NewPluginAPIClient(mockAPI), mockAPI, func() map[string]string { return nil }, &pluginAPI.Log)

			agStore := &memoryAgentStore{
				agents: map[string]*llm.BotConfig{
					agentID: {
						ID:          agentID,
						BotUserID:   botUserID,
						CreatorID:   adminID,
						Name:        "helper",
						DisplayName: "Helper",
						ServiceID:   "svc1",
						Model:       "model-a",
						UpdateAt:    100,
					},
				},
			}
			if tc.simulateRace != nil {
				agStore.beforeUpdate = func() {
					tc.simulateRace(agStore.agents[agentID])
				}
			}
			notifier := &recordingAgentNotifier{}

			mgr := &Manager{
				ACL:   ACL{PluginAPI: pluginAPI, AccessChecker: ac},
				Store: agStore,
				ConfigStore: okConfigStore{cfg: &config.Config{
					Services: []llm.ServiceConfig{{ID: "svc1", Name: "OpenAI", Type: llm.ServiceTypeOpenAI, APIKey: "sk-test", DefaultModel: "gpt-4o"}},
				}},
				LicenseChecker:       enterprise.NewLicenseChecker(pluginAPI),
				ClusterAgentNotifier: notifier,
			}

			_, err := mgr.Patch(context.Background(), adminID, agentID, tc.patch)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}

			stored, getErr := agStore.GetAgent(agentID)
			require.NoError(t, getErr)
			assert.Equal(t, tc.wantDisplayName, stored.DisplayName)
			assert.Equal(t, tc.wantModel, stored.Model)
			assert.Equal(t, tc.wantUsername, stored.Name)
			if tc.wantRefreshNotify {
				assert.Equal(t, []string{agentID}, notifier.notified)
			} else {
				assert.Empty(t, notifier.notified)
			}
			mockAPI.AssertExpectations(t)
		})
	}
}
