// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// concurrentTestConfigStore wraps testConfigStore with a mutex so async
// backfill goroutines and test assertions run cleanly under -race.
type concurrentTestConfigStore struct {
	mu          sync.Mutex
	inner       testConfigStore
	writeCount  int
	beforeWrite func()
}

func (s *concurrentTestConfigStore) GetConfig() (*config.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inner.cfg == nil {
		return nil, s.inner.getErr
	}
	return s.inner.cfg.Clone(), s.inner.getErr
}

func (s *concurrentTestConfigStore) SaveConfig(cfg config.Config) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writeCount++
	return s.inner.SaveConfig(cfg)
}

func (s *concurrentTestConfigStore) UpdateConfig(transform func(prev *config.Config) (config.Config, error)) (config.Config, error) {
	outcome, err := s.UpdateConfigWithOutcome(transform)
	return outcome.Config, err
}

func (s *concurrentTestConfigStore) UpdateConfigWithOutcome(transform func(prev *config.Config) (config.Config, error)) (store.ConfigUpdateOutcome, error) {
	if s.beforeWrite != nil {
		s.beforeWrite()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	outcome, err := s.inner.UpdateConfigWithOutcome(transform)
	if err == nil {
		s.writeCount++
	}
	return outcome, err
}

func (s *concurrentTestConfigStore) writes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeCount
}

type concurrentConfigUpdater struct {
	mu      sync.Mutex
	updated *config.Config
	count   int
}

func (u *concurrentConfigUpdater) Update(cfg *config.Config) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.updated = cfg.Clone()
	u.count++
}

func (u *concurrentConfigUpdater) snapshot() (*config.Config, int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.updated == nil {
		return nil, u.count
	}
	return u.updated.Clone(), u.count
}

type concurrentClusterNotifier struct {
	mu    sync.Mutex
	count int
}

func (n *concurrentClusterNotifier) PublishConfigUpdate() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.count++
	return nil
}

func (n *concurrentClusterNotifier) calls() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.count
}

func TestHandleSaveConfigBackfillsUnsetTokenLimits(t *testing.T) {
	var modelsHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			modelsHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"object": "list",
				"data": [
					{"id": "vllm-qwen", "max_model_len": 131072, "max_output_tokens": 16384}
				]
			}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	apiService, mockAPI, _ := setupAdminTestEnvironment(t)
	configStore := &concurrentTestConfigStore{}
	configUpdater := &concurrentConfigUpdater{}
	clusterNotifier := &concurrentClusterNotifier{}
	apiService.configStore = configStore
	apiService.configUpdater = configUpdater
	apiService.clusterNotifier = clusterNotifier

	backfiller := NewTokenLimitBackfiller(configStore, configUpdater, clusterNotifier, &apiService.pluginAPI.Log)
	apiService.SetTokenLimitBackfiller(backfiller)
	mockAPI.On("HasPermissionTo", "admin-id", model.PermissionManageSystem).Return(true)

	// Simulate Terraform / headless PUT /admin/config with tokenLimit & outputTokenLimit omitted (0).
	body, err := json.Marshal(config.Config{
		Services: []llm.ServiceConfig{
			{
				ID:           "svc1",
				Name:         "Local vLLM",
				Type:         llm.ServiceTypeOpenAICompatible,
				APIURL:       upstream.URL + "/v1",
				DefaultModel: "vllm-qwen",
			},
		},
	})
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPut, "/admin/config", bytes.NewReader(body))
	req.Header.Set("Mattermost-User-Id", "admin-id")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	apiService.ServeHTTP(nil, rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	backfiller.Wait()

	assert.Equal(t, int32(1), modelsHits.Load(), "backfiller must fetch /v1/models once")
	saved, err := configStore.GetConfig()
	require.NoError(t, err)
	require.Len(t, saved.Services, 1)
	assert.Equal(t, 131072, saved.Services[0].InputTokenLimit)
	assert.Equal(t, 16384, saved.Services[0].OutputTokenLimit)

	updatedCfg, updateCount := configUpdater.snapshot()
	require.NotNil(t, updatedCfg)
	assert.Equal(t, 2, updateCount, "initial save + backfill update")
	assert.Equal(t, 131072, updatedCfg.Services[0].InputTokenLimit)
	assert.Equal(t, 16384, updatedCfg.Services[0].OutputTokenLimit)
	assert.Equal(t, 2, clusterNotifier.calls(), "initial save + backfill cluster publish")
}

func TestTokenLimitBackfillerBehavior(t *testing.T) {
	intPtr := func(v int) *int { return &v }

	tests := []struct {
		name            string
		initial         llm.ServiceConfig
		concurrentEdit  func(cfg *config.Config)
		fetched         []llm.ModelInfo
		fetchErr        error
		wantUpdated     bool
		wantInput       int
		wantOutput      int
		wantFetchCalled bool
	}{
		{
			name: "preserves explicit non-zero input and backfills only unset output",
			initial: llm.ServiceConfig{
				ID:               "svc1",
				Type:             llm.ServiceTypeAnthropic,
				APIKey:           "sk-test",
				DefaultModel:     "claude-sonnet-4-6",
				InputTokenLimit:  50000,
				OutputTokenLimit: 0,
			},
			fetched: []llm.ModelInfo{
				{ID: "claude-sonnet-4-6", InputTokenLimit: intPtr(200000), OutputTokenLimit: intPtr(128000)},
			},
			wantUpdated:     true,
			wantInput:       50000,
			wantOutput:      128000,
			wantFetchCalled: true,
		},
		{
			name: "skips fetch when both limits are already configured",
			initial: llm.ServiceConfig{
				ID:               "svc1",
				Type:             llm.ServiceTypeAnthropic,
				APIKey:           "sk-test",
				DefaultModel:     "claude-sonnet-4-6",
				InputTokenLimit:  200000,
				OutputTokenLimit: 64000,
			},
			wantUpdated:     false,
			wantInput:       200000,
			wantOutput:      64000,
			wantFetchCalled: false,
		},
		{
			name: "aborts write if defaultModel changed concurrently during fetch",
			initial: llm.ServiceConfig{
				ID:           "svc1",
				Type:         llm.ServiceTypeAnthropic,
				APIKey:       "sk-test",
				DefaultModel: "claude-sonnet-4-6",
			},
			concurrentEdit: func(cfg *config.Config) {
				cfg.Services[0].DefaultModel = "claude-opus-4-7"
			},
			fetched: []llm.ModelInfo{
				{ID: "claude-sonnet-4-6", InputTokenLimit: intPtr(200000), OutputTokenLimit: intPtr(64000)},
			},
			wantUpdated:     false,
			wantInput:       0,
			wantOutput:      0,
			wantFetchCalled: true,
		},
		{
			name: "aborts write if apiURL changed concurrently during fetch with same ID and model",
			initial: llm.ServiceConfig{
				ID:           "svc1",
				Type:         llm.ServiceTypeOpenAICompatible,
				APIURL:       "http://old-vllm:8000/v1",
				DefaultModel: "shared-model",
			},
			concurrentEdit: func(cfg *config.Config) {
				cfg.Services[0].APIURL = "http://new-vllm:8000/v1"
			},
			fetched: []llm.ModelInfo{
				{ID: "shared-model", InputTokenLimit: intPtr(16384), OutputTokenLimit: intPtr(2048)},
			},
			wantUpdated:     false,
			wantInput:       0,
			wantOutput:      0,
			wantFetchCalled: true,
		},
		{
			name: "aborts write if service type changed concurrently during fetch with same ID and model",
			initial: llm.ServiceConfig{
				ID:           "svc1",
				Type:         llm.ServiceTypeOpenAICompatible,
				APIURL:       "http://proxy:8000/v1",
				APIKey:       "sk-test",
				DefaultModel: "shared-model",
			},
			concurrentEdit: func(cfg *config.Config) {
				cfg.Services[0].Type = llm.ServiceTypeAnthropic
			},
			fetched: []llm.ModelInfo{
				{ID: "shared-model", InputTokenLimit: intPtr(16384), OutputTokenLimit: intPtr(2048)},
			},
			wantUpdated:     false,
			wantInput:       0,
			wantOutput:      0,
			wantFetchCalled: true,
		},
		{
			name: "aborts write if credentials changed concurrently during fetch with same ID and model",
			initial: llm.ServiceConfig{
				ID:           "svc1",
				Type:         llm.ServiceTypeAnthropic,
				APIKey:       "sk-old",
				DefaultModel: "claude-sonnet-4-6",
			},
			concurrentEdit: func(cfg *config.Config) {
				cfg.Services[0].APIKey = "sk-new"
			},
			fetched: []llm.ModelInfo{
				{ID: "claude-sonnet-4-6", InputTokenLimit: intPtr(200000), OutputTokenLimit: intPtr(64000)},
			},
			wantUpdated:     false,
			wantInput:       0,
			wantOutput:      0,
			wantFetchCalled: true,
		},
		{
			name: "writes nothing when provider fetch fails",
			initial: llm.ServiceConfig{
				ID:           "svc1",
				Type:         llm.ServiceTypeAnthropic,
				APIKey:       "sk-test",
				DefaultModel: "claude-sonnet-4-6",
			},
			fetchErr:        errors.New("provider down"),
			wantUpdated:     false,
			wantInput:       0,
			wantOutput:      0,
			wantFetchCalled: true,
		},
		{
			name: "writes nothing when provider reports no limits for model",
			initial: llm.ServiceConfig{
				ID:           "svc1",
				Type:         llm.ServiceTypeOpenAICompatible,
				APIURL:       "http://localhost:8000/v1",
				DefaultModel: "plain-model",
			},
			fetched: []llm.ModelInfo{
				{ID: "plain-model"},
			},
			wantUpdated:     false,
			wantInput:       0,
			wantOutput:      0,
			wantFetchCalled: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfgStore := &concurrentTestConfigStore{
				inner: testConfigStore{
					cfg: &config.Config{Services: []llm.ServiceConfig{tt.initial}},
				},
			}
			updater := &concurrentConfigUpdater{}
			notifier := &concurrentClusterNotifier{}
			backfiller := NewTokenLimitBackfiller(cfgStore, updater, notifier, nil)

			var fetchCalled bool
			backfiller.SetFetcherForTest(func(_ context.Context, _ llm.ServiceConfig) ([]llm.ModelInfo, error) {
				fetchCalled = true
				if tt.concurrentEdit != nil {
					cfgStore.mu.Lock()
					tt.concurrentEdit(cfgStore.inner.cfg)
					cfgStore.mu.Unlock()
				}
				return tt.fetched, tt.fetchErr
			})

			updated := backfiller.Backfill(context.Background(), []llm.ServiceConfig{tt.initial})
			assert.Equal(t, tt.wantFetchCalled, fetchCalled)
			assert.Equal(t, tt.wantUpdated, updated)

			got, err := cfgStore.GetConfig()
			require.NoError(t, err)
			assert.Equal(t, tt.wantInput, got.Services[0].InputTokenLimit)
			assert.Equal(t, tt.wantOutput, got.Services[0].OutputTokenLimit)
			if tt.wantUpdated {
				assert.Equal(t, 1, cfgStore.writes())
				assert.Equal(t, 1, notifier.calls())
			} else {
				assert.Equal(t, 0, cfgStore.writes())
				assert.Equal(t, 0, notifier.calls())
			}
		})
	}
}

// TestTokenLimitBackfillerDoesNotRevertConcurrentAdminSave pins that if an
// admin save commits and applies a newer runtime config after Backfill's DB
// commit but before Backfill updates config.Container, the delayed apply does
// not revert the runtime container to the older snapshot.
func TestTokenLimitBackfillerDoesNotRevertConcurrentAdminSave(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	initial := llm.ServiceConfig{
		ID:           "svc1",
		Name:         "Anthropic",
		Type:         llm.ServiceTypeAnthropic,
		APIKey:       "sk-test",
		DefaultModel: "claude-sonnet-4-6",
	}

	container := &config.Container{}
	container.Update(&config.Config{
		DefaultBotName: "old-default",
		Services:       []llm.ServiceConfig{initial},
	})

	cfgStore := &concurrentTestConfigStore{
		inner: testConfigStore{
			cfg: &config.Config{
				DefaultBotName: "old-default",
				Services:       []llm.ServiceConfig{initial},
			},
		},
	}

	// Simulate an admin save landing immediately after Backfill commits its
	// DB write and before Backfill invokes applyRuntimeConfig.
	afterCommitStore := &afterCommitConfigStore{
		ConfigStore: cfgStore,
		onCommit: func() {
			newer := config.Config{
				DefaultBotName: "newer-admin-save",
				Services: []llm.ServiceConfig{
					{
						ID:               "svc1",
						Name:             "Anthropic",
						Type:             llm.ServiceTypeAnthropic,
						APIKey:           "sk-test",
						DefaultModel:     "claude-opus-4-7",
						InputTokenLimit:  200000,
						OutputTokenLimit: 128000,
					},
				},
			}
			_ = cfgStore.SaveConfig(newer)
			container.Update(&newer)
		},
	}

	notifier := &concurrentClusterNotifier{}
	backfiller := NewTokenLimitBackfiller(afterCommitStore, container, notifier, nil)
	backfiller.SetFetcherForTest(func(_ context.Context, _ llm.ServiceConfig) ([]llm.ModelInfo, error) {
		return []llm.ModelInfo{
			{ID: "claude-sonnet-4-6", InputTokenLimit: intPtr(200000), OutputTokenLimit: intPtr(64000)},
		}, nil
	})

	require.True(t, backfiller.Backfill(context.Background(), []llm.ServiceConfig{initial}))

	assert.Equal(t, "newer-admin-save", container.GetDefaultBotName(), "delayed backfill must not revert a newer admin save in memory")
	services := container.GetServices()
	require.Len(t, services, 1)
	assert.Equal(t, "claude-opus-4-7", services[0].DefaultModel)
	assert.Equal(t, 128000, services[0].OutputTokenLimit)
}

type afterCommitConfigStore struct {
	ConfigStore
	onCommit func()
}

func (s *afterCommitConfigStore) UpdateConfigWithOutcome(transform func(prev *config.Config) (config.Config, error)) (store.ConfigUpdateOutcome, error) {
	outcome, err := s.ConfigStore.UpdateConfigWithOutcome(transform)
	if err == nil && s.onCommit != nil {
		s.onCommit()
	}
	return outcome, err
}
