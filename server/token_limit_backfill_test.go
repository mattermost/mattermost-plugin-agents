// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"context"
	"sync"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/api"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type stubActivationConfigStore struct {
	mu  sync.Mutex
	cfg *config.Config
}

func (s *stubActivationConfigStore) GetConfig() (*config.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg == nil {
		return nil, nil
	}
	return s.cfg.Clone(), nil
}

func (s *stubActivationConfigStore) SaveConfig(cfg config.Config) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg.Clone()
	return nil
}

func (s *stubActivationConfigStore) UpdateConfig(transform func(prev *config.Config) (config.Config, error)) (config.Config, error) {
	outcome, err := s.UpdateConfigWithOutcome(transform)
	return outcome.Config, err
}

func (s *stubActivationConfigStore) UpdateConfigWithOutcome(transform func(prev *config.Config) (config.Config, error)) (store.ConfigUpdateOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next, err := transform(s.cfg)
	if err != nil {
		return store.ConfigUpdateOutcome{}, err
	}
	s.cfg = next.Clone()
	return store.ConfigUpdateOutcome{Config: next}, nil
}

// TestBackfillServiceTokenLimitsFollowerReloadsLeaderWrite pins that an HA
// follower node whose in-memory config still has 0 limits converges to the
// limits the leader already wrote to the DB under the cluster lock, even if
// the leader's cluster event was missed during OnActivate.
func TestBackfillServiceTokenLimitsFollowerReloadsLeaderWrite(t *testing.T) {
	mockAPI := &plugintest.API{}
	mockAPI.On("KVSetWithOptions", mock.AnythingOfType("string"), mock.AnythingOfType("[]uint8"), mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil).Maybe()
	mockAPI.On("KVDelete", mock.AnythingOfType("string")).Return(nil).Maybe()
	mockAPI.On("LogDebug", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()
	mockAPI.On("LogWarn", mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	p := &Plugin{}
	p.SetAPI(mockAPI)
	p.pluginAPI = pluginapi.NewClient(mockAPI, nil)

	// Follower loaded the pre-backfill config (0 limits) at boot.
	p.configuration.Update(&config.Config{
		Services: []llm.ServiceConfig{
			{
				ID:           "svc1",
				Name:         "Anthropic",
				Type:         llm.ServiceTypeAnthropic,
				APIKey:       "sk-test",
				DefaultModel: "claude-sonnet-4-6",
			},
		},
	})

	var listenerCalls int
	p.configuration.RegisterUpdateListener(func() {
		listenerCalls++
	})

	// By the time the follower acquires the cluster mutex, the DB already holds
	// the leader's backfilled limits.
	cfgStore := &stubActivationConfigStore{
		cfg: &config.Config{
			Services: []llm.ServiceConfig{
				{
					ID:               "svc1",
					Name:             "Anthropic",
					Type:             llm.ServiceTypeAnthropic,
					APIKey:           "sk-test",
					DefaultModel:     "claude-sonnet-4-6",
					InputTokenLimit:  200000,
					OutputTokenLimit: 128000,
				},
			},
		},
	}

	backfiller := api.NewTokenLimitBackfiller(cfgStore, &p.configuration, p, &p.pluginAPI.Log)
	var fetchCalls int
	backfiller.SetFetcherForTest(func(_ context.Context, _ llm.ServiceConfig) ([]llm.ModelInfo, error) {
		fetchCalls++
		return nil, nil
	})

	p.backfillServiceTokenLimits(backfiller, cfgStore)

	assert.Equal(t, 0, fetchCalls, "follower must not re-fetch once DB limits are already populated")
	assert.Equal(t, 1, listenerCalls, "follower must update its in-memory config and notify listeners")
	services := p.configuration.GetServices()
	require.Len(t, services, 1)
	assert.Equal(t, 200000, services[0].InputTokenLimit)
	assert.Equal(t, 128000, services[0].OutputTokenLimit)
}
