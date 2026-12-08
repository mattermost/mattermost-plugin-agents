// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise/enterprisetest"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	mmapimocks "github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// testConfigStore is a simple in-memory implementation of ConfigStore for testing.
type testConfigStore struct {
	cfg        *config.Config
	getErr     error
	saveErr    error
	agentStore *mockAgentStore

	// serviceIDMigrationDone mirrors the store's migration marker driving the
	// post-migration UUID format rejection in UpdateConfig.
	serviceIDMigrationDone bool
}

func (s *testConfigStore) GetConfig() (*config.Config, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	return s.cfg, nil
}

func (s *testConfigStore) SaveConfig(cfg config.Config) error {
	if s.saveErr != nil {
		return s.saveErr
	}
	clone := cfg
	s.cfg = &clone
	return nil
}

func (s *testConfigStore) UpdateConfig(transform func(prev *config.Config) (config.Config, error)) (config.Config, error) {
	outcome, err := s.UpdateConfigWithOutcome(transform)
	return outcome.Config, err
}

func (s *testConfigStore) UpdateConfigWithOutcome(transform func(prev *config.Config) (config.Config, error)) (store.ConfigUpdateOutcome, error) {
	if s.getErr != nil {
		return store.ConfigUpdateOutcome{}, s.getErr
	}
	prev := s.cfg
	next, err := transform(prev)
	if err != nil {
		return store.ConfigUpdateOutcome{}, err
	}
	if s.serviceIDMigrationDone {
		for i := range next.Services {
			if len(next.Services[i].ID) == 36 {
				return store.ConfigUpdateOutcome{Config: next}, store.ErrLegacyUUIDServiceID
			}
		}
	}
	var remappedAgentIDs []string
	if s.agentStore != nil && prev != nil {
		if remaps := config.MCPServerURLRemapMap(config.MCPServerURLRemaps(prev.MCP.Servers, next.MCP.Servers)); len(remaps) > 0 {
			remappedAgentIDs, err = s.agentStore.RemapAgentMCPServerOrigins(remaps)
			if err != nil {
				return store.ConfigUpdateOutcome{}, err
			}
		}
	}
	if err := s.SaveConfig(next); err != nil {
		return store.ConfigUpdateOutcome{Config: next}, err
	}
	return store.ConfigUpdateOutcome{Config: next, RemappedAgentIDs: remappedAgentIDs}, nil
}

// testConfigUpdater tracks whether Update was called and with what config.
type testConfigUpdater struct {
	lastUpdate *config.Config
	callCount  int
}

func (u *testConfigUpdater) Update(cfg *config.Config) {
	u.lastUpdate = cfg
	u.callCount++
}

// testClusterNotifier tracks whether PublishConfigUpdate was called.
type testClusterNotifier struct {
	callCount int
	err       error
}

func (n *testClusterNotifier) PublishConfigUpdate() error {
	n.callCount++
	return n.err
}

func setupTestRouter(store ConfigStore, updater ConfigUpdater, notifier ClusterNotifier) *gin.Engine {
	return setupConfigTestRouter(&API{
		configStore:     store,
		configUpdater:   updater,
		clusterNotifier: notifier,
		licenseChecker:  enterprisetest.CheckerAt(enterprise.LevelEnterpriseAdvanced),
		pluginAPI:       emptyKVPluginClient(),
	})
}

// emptyKVPluginClient is a plugin API client whose KV store holds no keys, for
// config saves that look for saved MCP sign-ins to remove.
func emptyKVPluginClient() *pluginapi.Client {
	mockAPI := &plugintest.API{}
	mockAPI.On("KVList", mock.Anything, mock.Anything).Return([]string{}, nil).Maybe()
	return pluginapi.NewClient(mockAPI, nil)
}

func setupConfigTestRouter(a *API) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()

	adminRouter := router.Group("/admin")
	// These tests act as a caller the settings authorization middleware
	// admitted with full access; api_settings_access_test.go covers the levels.
	adminRouter.Use(func(c *gin.Context) {
		c.Set(settingsAccessSystemAdminKey, true)
	})
	adminRouter.GET("/config", a.handleGetConfig)
	adminRouter.PUT("/config", a.handleSaveConfig)

	return router
}

func TestHandleGetConfig(t *testing.T) {
	tests := []struct {
		name           string
		storedConfig   *config.Config
		expectedStatus int
		validateBody   func(t *testing.T, body []byte)
	}{
		{
			name:           "returns empty config when store has nil",
			storedConfig:   nil,
			expectedStatus: http.StatusOK,
			validateBody: func(t *testing.T, body []byte) {
				var raw map[string]any
				err := json.Unmarshal(body, &raw)
				require.NoError(t, err)

				services, ok := raw["services"].([]any)
				require.True(t, ok, "services should marshal as an empty array")
				assert.Empty(t, services)

				bots, ok := raw["bots"].([]any)
				require.True(t, ok, "bots should marshal as an empty array")
				assert.Empty(t, bots)

				mcpConfig, ok := raw["mcp"].(map[string]any)
				require.True(t, ok, "mcp should be present in response")
				assert.Equal(t, true, mcpConfig["enabled"])
				embeddedServer, ok := mcpConfig["embeddedServer"].(map[string]any)
				require.True(t, ok, "mcp.embeddedServer should be present in response")
				assert.Equal(t, true, embeddedServer["enabled"])
				servers, ok := mcpConfig["servers"].([]any)
				require.True(t, ok, "mcp.servers should marshal as an empty array")
				assert.Empty(t, servers)

				webSearchConfig, ok := raw["webSearch"].(map[string]any)
				require.True(t, ok, "webSearch should be present in response")
				domainDenylist, ok := webSearchConfig["domainDenylist"].([]any)
				require.True(t, ok, "webSearch.domainDenylist should marshal as an empty array")
				assert.Empty(t, domainDenylist)

				var cfg config.Config
				err = json.Unmarshal(body, &cfg)
				require.NoError(t, err)
				assert.Empty(t, cfg.Services)
				assert.Empty(t, cfg.Bots)
				assert.Empty(t, cfg.DefaultBotName)
				assert.True(t, cfg.MCP.Enabled)
				assert.True(t, cfg.MCP.EmbeddedServer.Enabled)
				assert.Empty(t, cfg.MCP.EmbeddedServer.ID, "GET must not mint unpersisted IDs")
			},
		},
		{
			name: "does not mint IDs for ID-less stored rows",
			storedConfig: &config.Config{
				Services: []llm.ServiceConfig{
					{Name: "OpenAI", Type: "openai"},
				},
				MCP: config.MCPConfig{
					Servers: []config.MCPServerConfig{
						{Name: "Jira", BaseURL: "https://jira.example.com"},
					},
				},
			},
			expectedStatus: http.StatusOK,
			validateBody: func(t *testing.T, body []byte) {
				var cfg config.Config
				err := json.Unmarshal(body, &cfg)
				require.NoError(t, err)
				require.Len(t, cfg.Services, 1)
				assert.Empty(t, cfg.Services[0].ID)
				require.Len(t, cfg.MCP.Servers, 1)
				assert.Empty(t, cfg.MCP.Servers[0].ID)
				assert.Empty(t, cfg.MCP.EmbeddedServer.ID)
			},
		},
		{
			name: "returns stored config",
			storedConfig: &config.Config{
				DefaultBotName: "ai",
				Services: []llm.ServiceConfig{
					{
						ID:   "svc-1",
						Name: "OpenAI",
						Type: "openai",
					},
				},
				Bots: []llm.BotConfig{
					{
						ID:        "bot-1",
						Name:      "ai",
						ServiceID: "svc-1",
					},
				},
			},
			expectedStatus: http.StatusOK,
			validateBody: func(t *testing.T, body []byte) {
				var cfg config.Config
				err := json.Unmarshal(body, &cfg)
				require.NoError(t, err)
				assert.Equal(t, "ai", cfg.DefaultBotName)
				require.Len(t, cfg.Services, 1)
				assert.Equal(t, "svc-1", cfg.Services[0].ID)
				assert.Equal(t, "openai", cfg.Services[0].Type)
				require.Len(t, cfg.Bots, 1)
				assert.Equal(t, "bot-1", cfg.Bots[0].ID)
				assert.Equal(t, "svc-1", cfg.Bots[0].ServiceID)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &testConfigStore{cfg: tt.storedConfig}
			updater := &testConfigUpdater{}
			notifier := &testClusterNotifier{}

			router := setupTestRouter(store, updater, notifier)

			req := httptest.NewRequest(http.MethodGet, "/admin/config", nil)
			w := httptest.NewRecorder()

			router.ServeHTTP(w, req)

			assert.Equal(t, tt.expectedStatus, w.Code)
			if tt.validateBody != nil {
				tt.validateBody(t, w.Body.Bytes())
			}
		})
	}
}

func TestHandleGetConfigDoesNotMutateStoredServices(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stored := &config.Config{
		Services: []llm.ServiceConfig{
			{ID: "svc-1", Type: llm.ServiceTypeOpenAI, UseResponsesAPI: false},
		},
	}
	store := &testConfigStore{cfg: stored}
	router := setupTestRouter(store, &testConfigUpdater{}, &testClusterNotifier{})

	req := httptest.NewRequest(http.MethodGet, "/admin/config", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.False(t, store.cfg.Services[0].UseResponsesAPI, "GET must not mutate stored config backing array")

	var out config.Config
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	require.Len(t, out.Services, 1)
	assert.True(t, out.Services[0].UseResponsesAPI)
}

func TestHandleSaveConfig(t *testing.T) {
	tests := []struct {
		name                  string
		storedCfg             *config.Config
		requestBody           any
		clusterErr            error
		expectedStatus        int
		expectedErrorCode     agentErrorCode
		validateStore         func(t *testing.T, store *testConfigStore)
		validateUpdater       func(t *testing.T, updater *testConfigUpdater)
		validateClusterNotify func(t *testing.T, notifier *testClusterNotifier)
	}{
		{
			name: "returns error when cluster notify fails after successful save",
			storedCfg: &config.Config{
				Services: []llm.ServiceConfig{
					{ID: "svc-1", Name: "OpenAI", Type: "openai"},
				},
			},
			requestBody: config.Config{
				DefaultBotName: "ai",
				Services: []llm.ServiceConfig{
					{ID: "svc-1", Name: "OpenAI", Type: "openai"},
				},
				Bots: []llm.BotConfig{
					{ID: "bot-1", Name: "ai", ServiceID: "svc-1"},
				},
			},
			clusterErr:     errors.New("cluster publish failed"),
			expectedStatus: http.StatusInternalServerError,
			validateStore: func(t *testing.T, store *testConfigStore) {
				require.NotNil(t, store.cfg)
				assert.Equal(t, "ai", store.cfg.DefaultBotName)
				assert.True(t, store.cfg.MCP.Enabled)
				assert.True(t, store.cfg.MCP.EmbeddedServer.Enabled)
			},
			validateUpdater: func(t *testing.T, updater *testConfigUpdater) {
				assert.Equal(t, 1, updater.callCount)
			},
			validateClusterNotify: func(t *testing.T, notifier *testClusterNotifier) {
				assert.Equal(t, 1, notifier.callCount)
			},
		},
		{
			name: "saves valid config",
			storedCfg: &config.Config{
				Services: []llm.ServiceConfig{
					{ID: "svc-1", Name: "OpenAI", Type: "openai"},
				},
			},
			requestBody: config.Config{
				DefaultBotName: "ai",
				Services: []llm.ServiceConfig{
					{
						ID:   "svc-1",
						Name: "OpenAI",
						Type: "openai",
					},
				},
				Bots: []llm.BotConfig{
					{
						ID:        "bot-1",
						Name:      "ai",
						ServiceID: "svc-1",
					},
				},
			},
			expectedStatus: http.StatusOK,
			validateStore: func(t *testing.T, store *testConfigStore) {
				require.NotNil(t, store.cfg)
				assert.Equal(t, "ai", store.cfg.DefaultBotName)
				require.Len(t, store.cfg.Services, 1)
				assert.Equal(t, "svc-1", store.cfg.Services[0].ID)
				assert.True(t, store.cfg.Services[0].UseResponsesAPI)
				require.Len(t, store.cfg.Bots, 1)
				assert.Equal(t, "bot-1", store.cfg.Bots[0].ID)
				assert.True(t, store.cfg.MCP.Enabled)
				assert.True(t, store.cfg.MCP.EmbeddedServer.Enabled)
			},
			validateUpdater: func(t *testing.T, updater *testConfigUpdater) {
				assert.Equal(t, 1, updater.callCount)
				require.NotNil(t, updater.lastUpdate)
				assert.Equal(t, "ai", updater.lastUpdate.DefaultBotName)
				assert.True(t, updater.lastUpdate.Services[0].UseResponsesAPI)
			},
			validateClusterNotify: func(t *testing.T, notifier *testClusterNotifier) {
				assert.Equal(t, 1, notifier.callCount)
			},
		},
		{
			name:           "saves the number of agent versions to keep",
			requestBody:    config.Config{AgentVersionsToKeep: 25},
			expectedStatus: http.StatusOK,
			validateStore: func(t *testing.T, store *testConfigStore) {
				require.NotNil(t, store.cfg)
				assert.Equal(t, 25, store.cfg.AgentVersionsToKeep)
			},
			validateUpdater: func(t *testing.T, updater *testConfigUpdater) {
				require.NotNil(t, updater.lastUpdate)
				assert.Equal(t, 25, updater.lastUpdate.AgentVersionsToKeep)
			},
			validateClusterNotify: func(t *testing.T, notifier *testClusterNotifier) {
				assert.Equal(t, 1, notifier.callCount)
			},
		},
		{
			name:           "rejects a negative number of agent versions to keep",
			storedCfg:      &config.Config{AgentVersionsToKeep: 10},
			requestBody:    config.Config{AgentVersionsToKeep: -1},
			expectedStatus: http.StatusBadRequest,
			validateStore: func(t *testing.T, store *testConfigStore) {
				assert.Equal(t, 10, store.cfg.AgentVersionsToKeep)
			},
			validateUpdater: func(t *testing.T, updater *testConfigUpdater) {
				assert.Equal(t, 0, updater.callCount)
			},
			validateClusterNotify: func(t *testing.T, notifier *testClusterNotifier) {
				assert.Equal(t, 0, notifier.callCount)
			},
		},
		{
			name:           "saves empty config",
			requestBody:    config.Config{},
			expectedStatus: http.StatusOK,
			validateStore: func(t *testing.T, store *testConfigStore) {
				require.NotNil(t, store.cfg)
				assert.Empty(t, store.cfg.DefaultBotName)
				assert.Empty(t, store.cfg.Services)
				assert.Empty(t, store.cfg.Bots)
				assert.True(t, store.cfg.MCP.Enabled)
				assert.True(t, store.cfg.MCP.EmbeddedServer.Enabled)
			},
			validateUpdater: func(t *testing.T, updater *testConfigUpdater) {
				assert.Equal(t, 1, updater.callCount)
			},
			validateClusterNotify: func(t *testing.T, notifier *testClusterNotifier) {
				assert.Equal(t, 1, notifier.callCount)
			},
		},
		{
			name: "saves an explicit structured output policy",
			requestBody: config.Config{
				Services: []llm.ServiceConfig{
					{
						ID:                     "svc-1",
						Name:                   "OpenAI",
						Type:                   "openai",
						StructuredOutputPolicy: llm.StructuredOutputPolicyNative,
					},
				},
			},
			expectedStatus: http.StatusOK,
			validateStore: func(t *testing.T, store *testConfigStore) {
				require.NotNil(t, store.cfg)
				require.Len(t, store.cfg.Services, 1)
				assert.Equal(t, llm.StructuredOutputPolicyNative, store.cfg.Services[0].StructuredOutputPolicy)
			},
		},
		{
			name: "rejects an unrecognized structured output policy",
			requestBody: config.Config{
				Services: []llm.ServiceConfig{
					{
						ID:                     "svc-1",
						Name:                   "OpenAI",
						Type:                   "openai",
						StructuredOutputPolicy: llm.StructuredOutputPolicy("sometimes"),
					},
				},
			},
			expectedStatus: http.StatusBadRequest,
			validateStore: func(t *testing.T, store *testConfigStore) {
				assert.Nil(t, store.cfg, "an unusable policy must not be persisted")
			},
			validateUpdater: func(t *testing.T, updater *testConfigUpdater) {
				assert.Equal(t, 0, updater.callCount, "the in-memory config must not be updated")
			},
			validateClusterNotify: func(t *testing.T, notifier *testClusterNotifier) {
				assert.Equal(t, 0, notifier.callCount)
			},
		},
		{
			name: "saves a valid link domain allowlist as entered",
			requestBody: config.Config{
				AllowUnsafeLinks:   true,
				AllowedLinkDomains: "Example.com, *.mattermost.com",
			},
			expectedStatus: http.StatusOK,
			validateStore: func(t *testing.T, store *testConfigStore) {
				require.NotNil(t, store.cfg)
				assert.Equal(t, "Example.com, *.mattermost.com", store.cfg.AllowedLinkDomains)
			},
		},
		{
			// An invalid entry matches nothing, so persisting it would quietly
			// block links the admin meant to allow.
			name: "rejects a link domain allowlist with invalid entries",
			requestBody: config.Config{
				AllowUnsafeLinks:   true,
				AllowedLinkDomains: "example.com, not a host",
			},
			expectedStatus:    http.StatusBadRequest,
			expectedErrorCode: configErrorInvalidLinkDomains,
			validateStore: func(t *testing.T, store *testConfigStore) {
				assert.Nil(t, store.cfg)
			},
			validateUpdater: func(t *testing.T, updater *testConfigUpdater) {
				assert.Equal(t, 0, updater.callCount)
			},
			validateClusterNotify: func(t *testing.T, notifier *testClusterNotifier) {
				assert.Equal(t, 0, notifier.callCount)
			},
		},
		{
			// The System Console hides the field while links are disabled, so
			// a stale invalid value there must not block saving the toggle off.
			name: "saves with an invalid link domain allowlist while links are disabled",
			requestBody: config.Config{
				AllowUnsafeLinks:   false,
				AllowedLinkDomains: "example.com, not a host",
			},
			expectedStatus: http.StatusOK,
			validateStore: func(t *testing.T, store *testConfigStore) {
				require.NotNil(t, store.cfg)
				assert.False(t, store.cfg.AllowUnsafeLinks)
			},
		},
		{
			name: "saves dictation on an openai service separate from the agents' service",
			requestBody: config.Config{
				Services: []llm.ServiceConfig{
					{ID: "svc-anthropic", Name: "Claude", Type: llm.ServiceTypeAnthropic},
					{ID: "svc-openai", Name: "OpenAI", Type: llm.ServiceTypeOpenAI, APIKey: "sk-openai"},
				},
				Bots:      []llm.BotConfig{{ID: "bot-1", Name: "ai", ServiceID: "svc-anthropic"}},
				Dictation: config.DictationConfig{Enabled: true, ServiceID: "svc-openai", Model: "gpt-live-transcribe"},
			},
			expectedStatus: http.StatusOK,
			validateStore: func(t *testing.T, store *testConfigStore) {
				require.NotNil(t, store.cfg)
				assert.Equal(t, config.DictationConfig{Enabled: true, ServiceID: "svc-openai", Model: "gpt-live-transcribe"}, store.cfg.Dictation)
			},
		},
		{
			name: "rejects dictation on a service of the wrong type",
			requestBody: config.Config{
				Services:  []llm.ServiceConfig{{ID: "svc-anthropic", Name: "Claude", Type: llm.ServiceTypeAnthropic}},
				Dictation: config.DictationConfig{Enabled: true, ServiceID: "svc-anthropic", Model: "gpt-live-transcribe"},
			},
			expectedStatus:    http.StatusBadRequest,
			expectedErrorCode: configErrorInvalidDictation,
			validateStore: func(t *testing.T, store *testConfigStore) {
				assert.Nil(t, store.cfg)
			},
			validateUpdater: func(t *testing.T, updater *testConfigUpdater) {
				assert.Equal(t, 0, updater.callCount)
			},
		},
		{
			name: "rejects dictation on a missing service",
			requestBody: config.Config{
				Services:  []llm.ServiceConfig{{ID: "svc-openai", Name: "OpenAI", Type: llm.ServiceTypeOpenAI}},
				Dictation: config.DictationConfig{Enabled: true, ServiceID: "svc-gone", Model: "gpt-live-transcribe"},
			},
			expectedStatus:    http.StatusBadRequest,
			expectedErrorCode: configErrorInvalidDictation,
			validateStore: func(t *testing.T, store *testConfigStore) {
				assert.Nil(t, store.cfg)
			},
		},
		{
			name: "rejects dictation on a service without an API key",
			requestBody: config.Config{
				Services:  []llm.ServiceConfig{{ID: "svc-openai", Name: "OpenAI", Type: llm.ServiceTypeOpenAI}},
				Dictation: config.DictationConfig{Enabled: true, ServiceID: "svc-openai", Model: "gpt-live-transcribe"},
			},
			expectedStatus:    http.StatusBadRequest,
			expectedErrorCode: configErrorInvalidDictation,
			validateStore: func(t *testing.T, store *testConfigStore) {
				assert.Nil(t, store.cfg)
			},
		},
		{
			name: "rejects dictation on a service whose API URL carries credentials",
			requestBody: config.Config{
				Services: []llm.ServiceConfig{{
					ID: "svc-openai", Name: "OpenAI", Type: llm.ServiceTypeOpenAI, APIKey: "sk-openai",
					APIURL: "https://user:secret@proxy.example.com",
				}},
				Dictation: config.DictationConfig{Enabled: true, ServiceID: "svc-openai", Model: "gpt-live-transcribe"},
			},
			expectedStatus:    http.StatusBadRequest,
			expectedErrorCode: configErrorInvalidDictation,
			validateStore: func(t *testing.T, store *testConfigStore) {
				assert.Nil(t, store.cfg)
			},
		},
		{
			name: "rejects dictation without a model",
			requestBody: config.Config{
				Services:  []llm.ServiceConfig{{ID: "svc-openai", Name: "OpenAI", Type: llm.ServiceTypeOpenAI, APIKey: "sk-openai"}},
				Dictation: config.DictationConfig{Enabled: true, ServiceID: "svc-openai"},
			},
			expectedStatus:    http.StatusBadRequest,
			expectedErrorCode: configErrorInvalidDictation,
			validateStore: func(t *testing.T, store *testConfigStore) {
				assert.Nil(t, store.cfg)
			},
		},
		{
			name:           "rejects invalid JSON",
			requestBody:    "not-json",
			expectedStatus: http.StatusBadRequest,
			validateStore: func(t *testing.T, store *testConfigStore) {
				assert.Nil(t, store.cfg, "store should not be modified on bad request")
			},
			validateUpdater: func(t *testing.T, updater *testConfigUpdater) {
				assert.Equal(t, 0, updater.callCount, "updater should not be called on bad request")
			},
			validateClusterNotify: func(t *testing.T, notifier *testClusterNotifier) {
				assert.Equal(t, 0, notifier.callCount, "cluster notify should not be called on bad request")
			},
		},
		{
			// Server names key the per-user client map, the shared tools cache,
			// and stored OAuth grants, so a duplicate silently shadows a server.
			name: "rejects duplicate MCP server names",
			requestBody: config.Config{
				MCP: mcp.Config{
					Servers: []mcp.ServerConfig{
						{Name: "Jira", BaseURL: "https://a.example.com/mcp", Enabled: true},
						{Name: "Jira", BaseURL: "https://b.example.com/mcp", Enabled: true},
					},
				},
			},
			expectedStatus: http.StatusBadRequest,
			validateStore: func(t *testing.T, store *testConfigStore) {
				assert.Nil(t, store.cfg, "duplicate MCP servers must be rejected before persistence")
			},
			validateUpdater: func(t *testing.T, updater *testConfigUpdater) {
				assert.Equal(t, 0, updater.callCount)
			},
			validateClusterNotify: func(t *testing.T, notifier *testClusterNotifier) {
				assert.Equal(t, 0, notifier.callCount)
			},
		},
		{
			name: "rejects canonically equivalent MCP server URLs",
			requestBody: config.Config{
				MCP: mcp.Config{
					Servers: []mcp.ServerConfig{
						{Name: "Alpha", BaseURL: "https://MCP.Example.com:443/mcp/", Enabled: true},
						{Name: "Beta", BaseURL: "https://mcp.example.com/mcp", Enabled: true},
					},
				},
			},
			expectedStatus: http.StatusBadRequest,
			validateStore: func(t *testing.T, store *testConfigStore) {
				assert.Nil(t, store.cfg)
			},
			validateUpdater: func(t *testing.T, updater *testConfigUpdater) {
				assert.Equal(t, 0, updater.callCount)
			},
			validateClusterNotify: func(t *testing.T, notifier *testClusterNotifier) {
				assert.Equal(t, 0, notifier.callCount)
			},
		},
		{
			name: "accepts distinct MCP servers on the same host",
			requestBody: config.Config{
				MCP: mcp.Config{
					Servers: []mcp.ServerConfig{
						{Name: "Alpha", BaseURL: "https://mcp.example.com/alpha", Enabled: true},
						{Name: "Beta", BaseURL: "https://mcp.example.com/beta?tenant=b", Enabled: true},
					},
				},
			},
			expectedStatus: http.StatusOK,
			validateStore: func(t *testing.T, store *testConfigStore) {
				require.NotNil(t, store.cfg)
				assert.Len(t, store.cfg.MCP.Servers, 2)
			},
			validateUpdater: func(t *testing.T, updater *testConfigUpdater) {
				assert.Equal(t, 1, updater.callCount)
			},
			validateClusterNotify: func(t *testing.T, notifier *testClusterNotifier) {
				assert.Equal(t, 1, notifier.callCount)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &testConfigStore{cfg: tt.storedCfg}
			updater := &testConfigUpdater{}
			notifier := &testClusterNotifier{err: tt.clusterErr}

			router := setupTestRouter(store, updater, notifier)

			var body []byte
			var err error
			switch v := tt.requestBody.(type) {
			case string:
				body = []byte(v)
			default:
				body, err = json.Marshal(v)
				require.NoError(t, err)
			}

			req := httptest.NewRequest(http.MethodPut, "/admin/config", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()

			router.ServeHTTP(w, req)

			assert.Equal(t, tt.expectedStatus, w.Code)
			if tt.expectedErrorCode != "" {
				var resp agentErrorResponse
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
				assert.Equal(t, tt.expectedErrorCode, resp.Code)
			}
			if tt.validateStore != nil {
				tt.validateStore(t, store)
			}
			if tt.validateUpdater != nil {
				tt.validateUpdater(t, updater)
			}
			if tt.validateClusterNotify != nil {
				tt.validateClusterNotify(t, notifier)
			}
		})
	}
}

// TestHandleSaveConfigNotifiesClients verifies that open clients are told to
// refetch agents after a save, since agent and search availability (and the
// webapp's search registration) come from config.
func TestHandleSaveConfigNotifiesClients(t *testing.T) {
	tests := []struct {
		name        string
		requestBody string
		wantStatus  int
		wantEvents  []string
	}{
		{
			name:        "successful save publishes bots_invalidate",
			requestBody: `{"defaultBotName":"ai","services":[{"id":"svc-1","name":"OpenAI","type":"openai"}],"bots":[{"id":"bot-1","name":"ai","serviceID":"svc-1"}]}`,
			wantStatus:  http.StatusOK,
			wantEvents:  []string{WebsocketEventBotsInvalidate},
		},
		{
			name:        "rejected save publishes nothing",
			requestBody: `{not json`,
			wantStatus:  http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var events []string
			mmClient := mmapimocks.NewMockClient(t)
			mmClient.On("PublishWebSocketEvent", mock.AnythingOfType("string"), mock.AnythingOfType("map[string]interface {}"), mock.AnythingOfType("*model.WebsocketBroadcast")).
				Run(func(args mock.Arguments) {
					events = append(events, args.String(0))
				}).Return().Maybe()

			gin.SetMode(gin.TestMode)
			router := gin.New()
			a := &API{
				configStore:     &testConfigStore{},
				configUpdater:   &testConfigUpdater{},
				clusterNotifier: &testClusterNotifier{},
				licenseChecker:  enterprisetest.CheckerAt(enterprise.LevelEnterpriseAdvanced),
				mmClient:        mmClient,
			}
			router.PUT("/admin/config", a.handleSaveConfig)

			req := httptest.NewRequest(http.MethodPut, "/admin/config", bytes.NewReader([]byte(tt.requestBody)))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			assert.Equal(t, tt.wantStatus, w.Code)
			assert.Equal(t, tt.wantEvents, events)
		})
	}
}

// TestHandleSaveConfigReturnsNormalizedConfig verifies the PUT response body
// carries the normalized saved config, so the webapp can adopt server-minted
// service and MCP server IDs immediately instead of waiting for a reload.
func TestHandleSaveConfigReturnsNormalizedConfig(t *testing.T) {
	store := &testConfigStore{}
	router := setupTestRouter(store, &testConfigUpdater{}, &testClusterNotifier{})

	payload := config.Config{
		Services: []llm.ServiceConfig{{Name: "OpenAI", Type: "openai"}},
		MCP: config.MCPConfig{
			Servers: []config.MCPServerConfig{{Name: "Jira", BaseURL: "https://jira.example.com"}},
		},
	}
	body, err := json.Marshal(payload)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPut, "/admin/config", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var resp config.Config
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))

	require.Len(t, resp.Services, 1)
	assert.True(t, model.IsValidId(resp.Services[0].ID), "response must carry the server-minted service ID")
	assert.Equal(t, store.cfg.Services[0].ID, resp.Services[0].ID, "response ID must match the persisted one")

	require.Len(t, resp.MCP.Servers, 1)
	assert.True(t, model.IsValidId(resp.MCP.Servers[0].ID), "response must carry the server-minted MCP server ID")
	assert.Equal(t, store.cfg.MCP.Servers[0].ID, resp.MCP.Servers[0].ID, "response ID must match the persisted one")

	assert.True(t, resp.Services[0].UseResponsesAPI, "response must reflect normalization")
}

func TestSaveAndGetConfigRoundTrip(t *testing.T) {
	store := &testConfigStore{}
	updater := &testConfigUpdater{}
	notifier := &testClusterNotifier{}
	router := setupTestRouter(store, updater, notifier)

	// Step 1: GET returns empty config
	req := httptest.NewRequest(http.MethodGet, "/admin/config", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)

	var emptyCfg config.Config
	err := json.Unmarshal(w.Body.Bytes(), &emptyCfg)
	require.NoError(t, err)
	assert.Empty(t, emptyCfg.Services)

	// Step 2: PUT a config. The new service arrives ID-less (the backend
	// mints the stable ID).
	saveCfg := config.Config{
		DefaultBotName: "ai",
		Services: []llm.ServiceConfig{
			{Name: "OpenAI", Type: "openai", APIKey: "sk-test"},
		},
		Bots: []llm.BotConfig{
			{ID: "bot-1", Name: "ai", ServiceID: "svc-1"},
		},
		MCP: config.MCPConfig{
			Servers: []config.MCPServerConfig{
				{
					Name:                  "Jira",
					Enabled:               true,
					BaseURL:               "https://jira.example.com",
					Headers:               map[string]string{"X-Trace": "on"},
					ServiceAccountHeaders: map[string]string{"Authorization": "Bearer service-pat"},
				},
			},
		},
	}
	body, err := json.Marshal(saveCfg)
	require.NoError(t, err)

	req = httptest.NewRequest(http.MethodPut, "/admin/config", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)

	// Step 3: GET returns the saved config
	req = httptest.NewRequest(http.MethodGet, "/admin/config", nil)
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)

	var loadedCfg config.Config
	err = json.Unmarshal(w.Body.Bytes(), &loadedCfg)
	require.NoError(t, err)
	assert.Equal(t, "ai", loadedCfg.DefaultBotName)
	require.Len(t, loadedCfg.Services, 1)
	assert.Equal(t, config.SecretPlaceholder, loadedCfg.Services[0].APIKey, "the read response carries the placeholder, not the stored credential")
	assert.Equal(t, "sk-test", store.cfg.Services[0].APIKey, "the credential stays in the store")
	assert.True(t, loadedCfg.Services[0].UseResponsesAPI)
	require.Len(t, loadedCfg.Bots, 1)
	assert.Equal(t, "bot-1", loadedCfg.Bots[0].ID)
	assert.True(t, loadedCfg.MCP.Enabled)
	assert.True(t, loadedCfg.MCP.EmbeddedServer.Enabled)
	require.Len(t, loadedCfg.MCP.Servers, 1)
	assert.Equal(t, map[string]string{"X-Trace": config.SecretPlaceholder}, loadedCfg.MCP.Servers[0].Headers)
	assert.Equal(t, map[string]string{"Authorization": config.SecretPlaceholder}, loadedCfg.MCP.Servers[0].ServiceAccountHeaders)
	assert.Equal(t, map[string]string{"X-Trace": "on"}, store.cfg.MCP.Servers[0].Headers)
	assert.Equal(t, map[string]string{"Authorization": "Bearer service-pat"}, store.cfg.MCP.Servers[0].ServiceAccountHeaders)

	// Step 4: Verify side effects
	assert.Equal(t, 1, updater.callCount)
	assert.Equal(t, 1, notifier.callCount)
}

func TestAdminConfigRoundTripsMCPRetrievalOverride(t *testing.T) {
	store := &testConfigStore{}
	updater := &testConfigUpdater{}
	notifier := &testClusterNotifier{}
	router := setupTestRouter(store, updater, notifier)

	saveCfg := config.Config{
		MCP: config.MCPConfig{
			Servers: []config.MCPServerConfig{
				{
					Name:    "Jira",
					Enabled: true,
					BaseURL: "https://jira.example.com",
					ToolConfigs: []config.MCPToolConfig{
						{
							Name:                         "get_issue",
							Policy:                       config.MCPToolPolicyAsk,
							Enabled:                      true,
							RetrievalDescriptionOverride: "Find Jira issues by incident context",
						},
					},
				},
			},
			EmbeddedServer: config.MCPEmbeddedServerConfig{
				ToolConfigs: []config.MCPToolConfig{
					{
						Name:                         "search_users",
						Policy:                       config.MCPToolPolicyAutoRunInDM,
						Enabled:                      true,
						RetrievalDescriptionOverride: "Find Mattermost people",
					},
				},
			},
		},
	}
	body, err := json.Marshal(saveCfg)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPut, "/admin/config", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	req = httptest.NewRequest(http.MethodGet, "/admin/config", nil)
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var loadedCfg config.Config
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &loadedCfg))
	require.Len(t, loadedCfg.MCP.Servers, 1)
	require.Len(t, loadedCfg.MCP.Servers[0].ToolConfigs, 1)
	require.Equal(t, "Find Jira issues by incident context", loadedCfg.MCP.Servers[0].ToolConfigs[0].RetrievalDescriptionOverride)
	require.Len(t, loadedCfg.MCP.EmbeddedServer.ToolConfigs, 1)
	require.Equal(t, "Find Mattermost people", loadedCfg.MCP.EmbeddedServer.ToolConfigs[0].RetrievalDescriptionOverride)
	require.Equal(t, 1, updater.callCount)
	require.Equal(t, 1, notifier.callCount)
}

func TestAdminConfigMCPAuthorizationParams(t *testing.T) {
	testCases := []struct {
		name       string
		params     map[string]string
		wantStatus int
	}{
		{
			name:       "valid parameters are persisted in clear text",
			params:     map[string]string{"access_type": "offline", "prompt": "consent"},
			wantStatus: http.StatusOK,
		},
		{
			name:       "reserved parameter is rejected without overwriting stored config",
			params:     map[string]string{"state": "fixed"},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "padded value is rejected without overwriting stored config",
			params:     map[string]string{"access_type": " offline "},
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			initial := &config.Config{
				MCP: config.MCPConfig{
					Enabled: true,
					Servers: []config.MCPServerConfig{
						{
							ID:                  "srv-1",
							Name:                "YouTrack",
							Enabled:             true,
							BaseURL:             "https://youtrack.example.com/mcp",
							AuthorizationParams: map[string]string{"access_type": "offline"},
						},
					},
				},
			}
			store := &testConfigStore{cfg: initial}
			updater := &testConfigUpdater{}
			notifier := &testClusterNotifier{}
			router := setupTestRouter(store, updater, notifier)

			saveCfg := *initial.Clone()
			saveCfg.MCP.Servers[0].AuthorizationParams = tc.params
			body, err := json.Marshal(saveCfg)
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodPut, "/admin/config", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, tc.wantStatus, w.Code)

			if tc.wantStatus != http.StatusOK {
				require.Equal(t, map[string]string{"access_type": "offline"}, store.cfg.MCP.Servers[0].AuthorizationParams)
				require.Equal(t, 0, updater.callCount)
				return
			}

			var loadedCfg config.Config
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &loadedCfg))
			require.Len(t, loadedCfg.MCP.Servers, 1)
			require.Equal(t, tc.params, loadedCfg.MCP.Servers[0].AuthorizationParams)
			require.Equal(t, 1, updater.callCount)
		})
	}
}
