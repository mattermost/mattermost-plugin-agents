// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func setupAgentTestEnvironment(t *testing.T) *TestEnvironment {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	e := SetupTestEnvironment(t)

	// Wire up a real license checker so license checks can be mocked
	e.api.licenseChecker = enterprise.NewLicenseChecker(e.client)

	// Seed a config store with one service so service validation passes
	e.api.configStore = &mockConfigStore{
		cfg: &config.Config{
			Services: []llm.ServiceConfig{
				{ID: "svc-1", Name: "Test Service", Type: "openai", APIKey: "test-key"},
			},
		},
	}

	return e
}

// mockConfigStore is a minimal ConfigStore for agent tests.
type mockConfigStore struct {
	cfg       *config.Config
	getErr    error
	updateErr error
}

func (m *mockConfigStore) GetConfig() (*config.Config, error) {
	if m.getErr != nil {
		return nil, m.getErr
	}
	return m.cfg, nil
}

func (m *mockConfigStore) SaveConfig(cfg config.Config) error {
	return nil
}

func (m *mockConfigStore) UpdateConfig(transform func(prev *config.Config) (config.Config, error)) (config.Config, error) {
	if m.getErr != nil {
		return config.Config{}, m.getErr
	}
	if m.updateErr != nil {
		return config.Config{}, m.updateErr
	}
	next, err := transform(m.cfg)
	if err != nil {
		return config.Config{}, err
	}
	// Persist like the real store so a subsequent GetConfig observes the update.
	clone := next
	m.cfg = &clone
	return next, nil
}

func (m *mockConfigStore) UpdateConfigWithOutcome(transform func(prev *config.Config) (config.Config, error)) (store.ConfigUpdateOutcome, error) {
	cfg, err := m.UpdateConfig(transform)
	return store.ConfigUpdateOutcome{Config: cfg}, err
}

// overrideLicenseMocks replaces any GetConfig/GetLicense expectations already
// registered (e.g. by SetupTestEnvironment). Testify matches the first
// registered expectation, so simply adding new ones would not take effect.
func overrideLicenseMocks(mockAPI *plugintest.API, license *model.License) {
	filtered := make([]*mock.Call, 0, len(mockAPI.ExpectedCalls))
	for _, call := range mockAPI.ExpectedCalls {
		if call.Method != "GetLicense" && call.Method != "GetConfig" {
			filtered = append(filtered, call)
		}
	}
	mockAPI.ExpectedCalls = filtered
	mockAPI.On("GetConfig").Return(&model.Config{
		ServiceSettings: model.ServiceSettings{
			SiteURL: model.NewPointer("http://localhost"),
		},
	}).Maybe()
	mockAPI.On("GetLicense").Return(license).Maybe()
}

// mockLicensed sets up mock expectations for an Enterprise license.
func mockLicensed(mockAPI *plugintest.API) {
	overrideLicenseMocks(mockAPI, &model.License{
		Features: &model.Features{
			LDAP: model.NewPointer(true),
		},
		SkuShortName: model.LicenseShortSkuEnterprise,
	})
}

// mockUnlicensed sets up mock expectations for an unlicensed server.
func mockUnlicensed(mockAPI *plugintest.API) {
	overrideLicenseMocks(mockAPI, nil)
}

func doRequest(api *API, method, path string, body any, userID string) *httptest.ResponseRecorder {
	var reqBody io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		reqBody = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, reqBody)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Mattermost-User-Id", userID)
	recorder := httptest.NewRecorder()
	api.ServeHTTP(&plugin.Context{}, recorder, req)
	return recorder
}

// createAgentBody returns a CreateAgentRequest populated via a JSON map.
// Callers may override any field via `overrides`. By default the agent auto-enables
// every MCP tool, which matches the UI default for new agents.
func createAgentBody(overrides map[string]any) map[string]any {
	body := map[string]any{
		"displayName":           "My Agent",
		"username":              "my-agent",
		"serviceID":             "svc-1",
		"autoEnableNewMCPTools": true,
		"mcpDynamicToolLoading": true,
	}
	maps.Copy(body, overrides)
	return body
}

// updateAgentBodyFromStored builds a full-object PUT body from a stored agent,
// applying the caller's overrides. All fields the backend cares about are
// included so the request satisfies the full-replacement contract.
func updateAgentBodyFromStored(cfg *llm.BotConfig, overrides map[string]any) map[string]any {
	body := map[string]any{
		"displayName":             cfg.DisplayName,
		"username":                cfg.Name,
		"serviceID":               cfg.ServiceID,
		"customInstructions":      cfg.CustomInstructions,
		"channelAccessLevel":      int(cfg.ChannelAccessLevel),
		"channelIDs":              cfg.ChannelIDs,
		"userAccessLevel":         int(cfg.UserAccessLevel),
		"userIDs":                 cfg.UserIDs,
		"teamIDs":                 cfg.TeamIDs,
		"adminUserIDs":            cfg.AdminUserIDs,
		"enabledMCPTools":         cfg.EnabledMCPTools,
		"autoEnableNewMCPTools":   cfg.AutoEnableNewMCPTools,
		"mcpDynamicToolLoading":   cfg.MCPDynamicToolLoading,
		"useServiceAccountAuth":   cfg.UseServiceAccountAuth,
		"model":                   cfg.Model,
		"enableVision":            cfg.EnableVision,
		"disableTools":            cfg.DisableTools,
		"enabledNativeTools":      cfg.EnabledNativeTools,
		"reasoningEnabled":        cfg.ReasoningEnabled,
		"reasoningEffort":         cfg.ReasoningEffort,
		"thinkingBudget":          cfg.ThinkingBudget,
		"structuredOutputEnabled": cfg.StructuredOutputEnabled, //nolint:staticcheck // deprecated but still accepted on the wire
		"maxToolTurns":            cfg.MaxToolTurns,
		"documents":               documentRefs(cfg.Documents),
	}
	maps.Copy(body, overrides)
	return body
}

func TestCreateAgentWithPermission(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
	e.mockAPI.On("CreateBot", mock.AnythingOfType("*model.Bot")).Return(&model.Bot{
		UserId:      "bot-user-id-created",
		Username:    "my-agent",
		DisplayName: "My Agent",
		Description: "User-created AI agent",
	}, nil)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	body := createAgentBody(map[string]any{
		"reasoningEnabled":        true,
		"structuredOutputEnabled": false,
	})

	recorder := doRequest(e.api, http.MethodPost, "/agents", body, testUserID)
	resp := recorder.Result()
	require.Equal(t, http.StatusCreated, resp.StatusCode)

	var agent llm.BotConfig
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&agent))
	assert.Equal(t, "My Agent", agent.DisplayName)
	assert.Equal(t, "my-agent", agent.Name)
	assert.Equal(t, testUserID, agent.CreatorID)
	assert.NotEmpty(t, agent.ID)
	assert.True(t, agent.MCPDynamicToolLoading)
	assert.True(t, agent.ReasoningEnabled)
	assert.False(t, agent.StructuredOutputEnabled) //nolint:staticcheck // deprecated but still persisted verbatim
}

func TestCreateAgentPersistsExplicitRequestValues(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
	// Enabling service account auth is system-admin only.
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(true)
	e.mockAPI.On("CreateBot", mock.AnythingOfType("*model.Bot")).Return(&model.Bot{
		UserId:      "bot-user-id-created",
		Username:    "my-agent",
		DisplayName: "My Agent",
		Description: "User-created AI agent",
	}, nil)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	// The backend no longer injects hidden defaults; whatever the client sends is
	// what gets persisted verbatim.
	body := createAgentBody(map[string]any{
		"enableVision":            false,
		"disableTools":            true,
		"enabledNativeTools":      []string{},
		"reasoningEnabled":        false,
		"reasoningEffort":         "high",
		"structuredOutputEnabled": false,
		"useServiceAccountAuth":   true,
	})

	recorder := doRequest(e.api, http.MethodPost, "/agents", body, testUserID)
	require.Equal(t, http.StatusCreated, recorder.Result().StatusCode)

	var agent llm.BotConfig
	require.NoError(t, json.NewDecoder(recorder.Body).Decode(&agent))
	assert.False(t, agent.EnableVision)
	assert.True(t, agent.DisableTools)
	assert.False(t, agent.ReasoningEnabled)
	assert.Equal(t, "high", agent.ReasoningEffort)
	assert.False(t, agent.StructuredOutputEnabled) //nolint:staticcheck // deprecated but still persisted verbatim
	assert.Empty(t, agent.EnabledNativeTools)
	assert.True(t, agent.UseServiceAccountAuth)
	assert.True(t, e.agentStore.agents[agent.ID].UseServiceAccountAuth)
}

func TestCreateAgentMaxToolTurnsRoundTrip(t *testing.T) {
	tests := []struct {
		name             string
		requestValue     any
		expectStatus     int
		expectStoredVal  int
		expectStoredCall bool
	}{
		{
			name:             "explicit positive value persists",
			requestValue:     42,
			expectStatus:     http.StatusCreated,
			expectStoredVal:  42,
			expectStoredCall: true,
		},
		{
			name:             "zero persists as zero (effective value is the runner default)",
			requestValue:     0,
			expectStatus:     http.StatusCreated,
			expectStoredVal:  0,
			expectStoredCall: true,
		},
		{
			name:             "negative is rejected by validation",
			requestValue:     -1,
			expectStatus:     http.StatusBadRequest,
			expectStoredCall: false,
		},
		{
			name:             "above ceiling is rejected by validation",
			requestValue:     llm.MaxAllowedMaxToolTurns + 1,
			expectStatus:     http.StatusBadRequest,
			expectStoredCall: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			mockLicensed(e.mockAPI)
			e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
			if tt.expectStoredCall {
				e.mockAPI.On("CreateBot", mock.AnythingOfType("*model.Bot")).Return(&model.Bot{
					UserId:      "bot-user-id-created",
					Username:    "my-agent",
					DisplayName: "My Agent",
					Description: "User-created AI agent",
				}, nil)
			}
			e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

			body := createAgentBody(map[string]any{"maxToolTurns": tt.requestValue})

			recorder := doRequest(e.api, http.MethodPost, "/agents", body, testUserID)
			require.Equal(t, tt.expectStatus, recorder.Result().StatusCode)
			if tt.expectStatus != http.StatusCreated {
				return
			}

			var agent llm.BotConfig
			require.NoError(t, json.NewDecoder(recorder.Body).Decode(&agent))
			assert.Equal(t, tt.expectStoredVal, agent.MaxToolTurns)
		})
	}
}

func TestCreateAgentAutoEnableAllMCPTools(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
	e.mockAPI.On("CreateBot", mock.AnythingOfType("*model.Bot")).Return(&model.Bot{
		UserId:      "bot-user-id-created",
		Username:    "my-agent",
		DisplayName: "My Agent",
		Description: "User-created AI agent",
	}, nil)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	body := createAgentBody(map[string]any{"autoEnableNewMCPTools": true})
	recorder := doRequest(e.api, http.MethodPost, "/agents", body, testUserID)
	require.Equal(t, http.StatusCreated, recorder.Result().StatusCode)

	var agent llm.BotConfig
	require.NoError(t, json.NewDecoder(recorder.Body).Decode(&agent))
	assert.True(t, agent.AutoEnableNewMCPTools)
}

func TestCreateAgentMCPDynamicToolLoading(t *testing.T) {
	tests := []struct {
		name     string
		body     map[string]any
		omit     bool
		expected bool
	}{
		{
			name:     "defaults false when omitted",
			omit:     true,
			expected: false,
		},
		{
			name:     "persists explicit false",
			body:     map[string]any{"mcpDynamicToolLoading": false},
			expected: false,
		},
		{
			name:     "persists explicit true",
			body:     map[string]any{"mcpDynamicToolLoading": true},
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			mockLicensed(e.mockAPI)
			e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
			e.mockAPI.On("CreateBot", mock.AnythingOfType("*model.Bot")).Return(&model.Bot{
				UserId:      "bot-user-id-created",
				Username:    "my-agent",
				DisplayName: "My Agent",
				Description: "User-created AI agent",
			}, nil)
			e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

			body := createAgentBody(tt.body)
			if tt.omit {
				delete(body, "mcpDynamicToolLoading")
			}
			recorder := doRequest(e.api, http.MethodPost, "/agents", body, testUserID)
			require.Equal(t, http.StatusCreated, recorder.Result().StatusCode)

			var agent llm.BotConfig
			require.NoError(t, json.NewDecoder(recorder.Body).Decode(&agent))
			assert.Equal(t, tt.expected, agent.MCPDynamicToolLoading)
			assert.Equal(t, tt.expected, e.agentStore.agents[agent.ID].MCPDynamicToolLoading)
		})
	}
}

func TestCreateAgentNoMCPToolsByDefault(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
	e.mockAPI.On("CreateBot", mock.AnythingOfType("*model.Bot")).Return(&model.Bot{
		UserId:      "bot-user-id-created",
		Username:    "my-agent",
		DisplayName: "My Agent",
		Description: "User-created AI agent",
	}, nil)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	// autoEnableNewMCPTools=false + empty allowlist ⇒ no MCP tools for this agent.
	body := createAgentBody(map[string]any{
		"autoEnableNewMCPTools": false,
		"enabledMCPTools":       []any{},
	})
	recorder := doRequest(e.api, http.MethodPost, "/agents", body, testUserID)
	require.Equal(t, http.StatusCreated, recorder.Result().StatusCode)

	var agent llm.BotConfig
	require.NoError(t, json.NewDecoder(recorder.Body).Decode(&agent))
	assert.False(t, agent.AutoEnableNewMCPTools)
	assert.Empty(t, agent.EnabledMCPTools)
}

func TestCreateAgentEnabledMCPToolsAllowlist(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
	e.mockAPI.On("CreateBot", mock.AnythingOfType("*model.Bot")).Return(&model.Bot{
		UserId:      "bot-user-id-created",
		Username:    "my-agent",
		DisplayName: "My Agent",
		Description: "User-created AI agent",
	}, nil)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	body := createAgentBody(map[string]any{
		"autoEnableNewMCPTools": false,
		"enabledMCPTools": []llm.EnabledMCPTool{
			{ServerOrigin: "embedded://mattermost", ToolName: "read_post"},
		},
	})

	recorder := doRequest(e.api, http.MethodPost, "/agents", body, testUserID)
	require.Equal(t, http.StatusCreated, recorder.Result().StatusCode)

	var agent llm.BotConfig
	require.NoError(t, json.NewDecoder(recorder.Body).Decode(&agent))
	assert.False(t, agent.AutoEnableNewMCPTools)
	require.Len(t, agent.EnabledMCPTools, 1)
	assert.Equal(t, "embedded://mattermost", agent.EnabledMCPTools[0].ServerOrigin)
	assert.Equal(t, "read_post", agent.EnabledMCPTools[0].ToolName)
}

func TestCreateAgentForbiddenWithoutManageOwnPermission(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(false)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	body := createAgentBody(map[string]any{
		"displayName": "Sysadmin Agent",
		"username":    "sysadmin-agent",
	})

	recorder := doRequest(e.api, http.MethodPost, "/agents", body, testUserID)
	require.Equal(t, http.StatusForbidden, recorder.Result().StatusCode)
}

func TestCreateAgentWithoutPermission(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(false)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	recorder := doRequest(e.api, http.MethodPost, "/agents", createAgentBody(nil), testUserID)
	require.Equal(t, http.StatusForbidden, recorder.Result().StatusCode)
}

func TestCreateAgentUsernameConflict(t *testing.T) {
	notFound := model.NewAppError("GetUser", "app.user.missing_account.const", nil, "", http.StatusNotFound)
	usernameTaken := model.NewAppError("CreateBot", "app.user.save.username_exists.app_error", nil, "", http.StatusBadRequest)
	emailTaken := model.NewAppError("CreateBot", "app.user.save.email_exists.app_error", nil, "", http.StatusBadRequest)

	tests := []struct {
		name          string
		nonAdmin      bool
		createBotErr  *model.AppError
		usernameOwner *model.User
		wantCode      agentErrorCode
	}{
		{
			name:          "deactivated bot holds the username",
			createBotErr:  usernameTaken,
			usernameOwner: &model.User{Id: "oldbotid", Username: "my-agent", IsBot: true, DeleteAt: 1},
			wantCode:      agentErrorUsernameHeldByDeactivatedBot,
		},
		{
			// Postgres reports the email violation first when the Users indexes were
			// recreated alphabetically (e.g. by pg_dump/restore).
			name:          "deactivated bot holds the username, reported as an email conflict",
			createBotErr:  emailTaken,
			usernameOwner: &model.User{Id: "oldbotid", Username: "my-agent", IsBot: true, DeleteAt: 1},
			wantCode:      agentErrorUsernameHeldByDeactivatedBot,
		},
		{
			name:          "active bot holds the username",
			createBotErr:  usernameTaken,
			usernameOwner: &model.User{Id: "botid", Username: "my-agent", IsBot: true},
			wantCode:      agentErrorUsernameTaken,
		},
		{
			name:          "deactivated person holds the username",
			createBotErr:  usernameTaken,
			usernameOwner: &model.User{Id: "personid", Username: "my-agent", DeleteAt: 1},
			wantCode:      agentErrorUsernameTaken,
		},
		{
			name:          "non-admin is not told a deactivated bot holds the username",
			nonAdmin:      true,
			createBotErr:  usernameTaken,
			usernameOwner: &model.User{Id: "oldbotid", Username: "my-agent", IsBot: true, DeleteAt: 1},
			wantCode:      agentErrorUsernameTaken,
		},
		{
			name:         "another account holds the derived email",
			createBotErr: emailTaken,
			wantCode:     agentErrorUsernameTaken,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			mockLicensed(e.mockAPI)
			e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
			e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(!tt.nonAdmin)
			e.mockAPI.On("CreateBot", mock.AnythingOfType("*model.Bot")).Return(nil, tt.createBotErr)
			if tt.usernameOwner != nil {
				e.mockAPI.On("GetUserByUsername", "my-agent").Return(tt.usernameOwner, nil).Maybe()
			} else {
				e.mockAPI.On("GetUserByUsername", "my-agent").Return(nil, notFound).Maybe()
			}

			recorder := doRequest(e.api, http.MethodPost, "/agents", createAgentBody(nil), testUserID)
			require.Equal(t, http.StatusConflict, recorder.Code)
			var resp agentErrorResponse
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &resp))
			assert.Equal(t, tt.wantCode, resp.Code)
			assert.NotEmpty(t, resp.Error)
			assert.Empty(t, e.agentStore.agents)
		})
	}
}

func TestCreateAgentRemovesBotWhenPersistFails(t *testing.T) {
	tests := []struct {
		name           string
		deleteErr      *model.AppError
		wantDeactivate bool
	}{
		{name: "bot is permanently deleted"},
		{
			name:           "bot is deactivated when it cannot be deleted",
			deleteErr:      model.NewAppError("PermanentDeleteBot", "app.bot.permanent_delete.internal_error", nil, "", http.StatusInternalServerError),
			wantDeactivate: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			mockLicensed(e.mockAPI)
			e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
			e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()
			e.mockAPI.On("CreateBot", mock.AnythingOfType("*model.Bot")).Return(&model.Bot{UserId: "newbotid", Username: "my-agent"}, nil)
			e.mockAPI.On("PermanentDeleteBot", "newbotid").Return(tt.deleteErr)
			e.mockAPI.On("UpdateBotActive", "newbotid", false).Return(&model.Bot{UserId: "newbotid"}, nil).Maybe()
			e.agentStore.createErr = errors.New("database unavailable")

			recorder := doRequest(e.api, http.MethodPost, "/agents", createAgentBody(nil), testUserID)
			require.Equal(t, http.StatusInternalServerError, recorder.Code)
			e.mockAPI.AssertCalled(t, "PermanentDeleteBot", "newbotid")
			if tt.wantDeactivate {
				e.mockAPI.AssertCalled(t, "UpdateBotActive", "newbotid", false)
			} else {
				e.mockAPI.AssertNotCalled(t, "UpdateBotActive", "newbotid", false)
			}
		})
	}
}

func TestCreateAgentFreeTierAllowsFirstAgent(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockUnlicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
	e.mockAPI.On("CreateBot", mock.AnythingOfType("*model.Bot")).Return(&model.Bot{
		UserId:      "bot-user-id-created",
		Username:    "my-agent",
		DisplayName: "My Agent",
		Description: "User-created AI agent",
	}, nil)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	recorder := doRequest(e.api, http.MethodPost, "/agents", createAgentBody(nil), testUserID)
	require.Equal(t, http.StatusCreated, recorder.Result().StatusCode)
}

func TestCreateAgentFreeTierBlocksWhenQuotaReached(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockUnlicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	// One existing agent is already at the free-tier quota.
	e.agentStore.agents["existing"] = &llm.BotConfig{
		ID: "existing", CreatorID: "someone-else", Name: "existing", DisplayName: "Existing", ServiceID: "svc-1",
	}

	recorder := doRequest(e.api, http.MethodPost, "/agents", createAgentBody(nil), testUserID)
	require.Equal(t, http.StatusForbidden, recorder.Result().StatusCode)
}

func TestListAgentsIncludesActiveCountHeaderWhenUnlicensed(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockUnlicensed(e.mockAPI)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	e.agentStore.agents["agent-1"] = &llm.BotConfig{
		ID: "agent-1", CreatorID: "other-user", Name: "private-agent", DisplayName: "Private Agent",
		ServiceID: "svc-1", UserAccessLevel: llm.UserAccessLevelNone,
	}

	recorder := doRequest(e.api, http.MethodGet, "/agents", nil, testUserID)
	resp := recorder.Result()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "1", resp.Header.Get(AgentActiveCountHeader))

	var agents []*llm.BotConfig
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&agents))
	assert.Empty(t, agents)
}

func TestListAgentsOmitsActiveCountHeaderWhenCountFails(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockUnlicensed(e.mockAPI)
	e.mockAPI.On("LogWarn", mock.Anything, mock.Anything, mock.Anything).Return().Maybe()
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	e.api.configStore = &mockConfigStore{getErr: errors.New("boom")}

	recorder := doRequest(e.api, http.MethodGet, "/agents", nil, testUserID)
	resp := recorder.Result()

	// A count failure must not fail the list request; the header is simply omitted.
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Empty(t, resp.Header.Get(AgentActiveCountHeader))
}

func TestListAgentsFiltersByAccess(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	// sanitizeAgentForUser → canManageAgent checks PermissionManageOthersAgent for each accessible agent.
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOthersAgent).Return(false).Maybe()
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false).Maybe()
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	// Seed agents: one accessible (UserAccessLevelAll, with sensitive customInstructions),
	// one blocked (UserAccessLevelNone)
	e.agentStore.agents["agent-1"] = &llm.BotConfig{
		ID: "agent-1", CreatorID: "other-user", DisplayName: "Public Agent",
		ServiceID: "svc-1", UserAccessLevel: llm.UserAccessLevelAll,
		CustomInstructions: "internal procedures",
		Skills: llm.SkillsConfig{
			EnabledSharedIDs:     []string{"skillid12345678901234567ab"},
			DescriptionOverrides: map[string]string{"skillid12345678901234567ab": "internal skill guidance"},
		},
	}
	e.agentStore.agents["agent-2"] = &llm.BotConfig{
		ID: "agent-2", CreatorID: "other-user", DisplayName: "Private Agent",
		ServiceID: "svc-1", UserAccessLevel: llm.UserAccessLevelNone,
	}

	recorder := doRequest(e.api, http.MethodGet, "/agents", nil, testUserID)
	resp := recorder.Result()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var agents []*llm.BotConfig
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&agents))
	assert.Len(t, agents, 1)
	assert.Equal(t, "Public Agent", agents[0].DisplayName)
	// Non-managers must not see customInstructions or skill description overrides.
	assert.Empty(t, agents[0].CustomInstructions)
	assert.Empty(t, agents[0].Skills.DescriptionOverrides)
	assert.Equal(t, []string{"skillid12345678901234567ab"}, agents[0].Skills.EnabledSharedIDs)
	assert.Equal(t, "internal skill guidance", e.agentStore.agents["agent-1"].Skills.DescriptionOverrides["skillid12345678901234567ab"], "redaction must not modify the stored agent")
}

func TestListAgentsReportsCanManage(t *testing.T) {
	tests := []struct {
		name           string
		creatorID      string
		adminIDs       []string
		manageOthers   bool
		manageSystem   bool
		wantCanManage  bool
		wantSeesPrompt bool
	}{
		{name: "creator", creatorID: testUserID, wantCanManage: true, wantSeesPrompt: true},
		{name: "agent admin", creatorID: "other-user", adminIDs: []string{testUserID}, wantCanManage: true, wantSeesPrompt: true},
		{name: "manage others agent", creatorID: "other-user", manageOthers: true, wantCanManage: true, wantSeesPrompt: true},
		{name: "system admin on a migrated legacy bot", creatorID: "", manageSystem: true, wantCanManage: true, wantSeesPrompt: true},
		{name: "system admin on another user's agent", creatorID: "other-user", manageSystem: true},
		{name: "plain user", creatorID: "other-user"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			mockLicensed(e.mockAPI)
			e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOthersAgent).Return(tt.manageOthers).Maybe()
			e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(tt.manageSystem).Maybe()
			e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

			e.agentStore.agents["agent-1"] = &llm.BotConfig{
				ID: "agent-1", CreatorID: tt.creatorID, AdminUserIDs: tt.adminIDs, DisplayName: "Agent",
				ServiceID: "svc-1", UserAccessLevel: llm.UserAccessLevelAll,
				CustomInstructions: "internal procedures",
			}

			recorder := doRequest(e.api, http.MethodGet, "/agents", nil, testUserID)
			require.Equal(t, http.StatusOK, recorder.Code)

			var agents []struct {
				CanManage          bool   `json:"canManage"`
				CustomInstructions string `json:"customInstructions"`
			}
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &agents))
			require.Len(t, agents, 1)
			assert.Equal(t, tt.wantCanManage, agents[0].CanManage)
			assert.Equal(t, tt.wantSeesPrompt, agents[0].CustomInstructions != "")
		})
	}
}

func TestUpdateAgentAsCreator(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	stored := &llm.BotConfig{
		ID: "agent-1", CreatorID: testUserID, BotUserID: "bot-1",
		DisplayName: "Original", Name: "original", ServiceID: "svc-1",
		UseServiceAccountAuth: true,
	}
	e.agentStore.agents["agent-1"] = stored

	body := updateAgentBodyFromStored(stored, map[string]any{
		"displayName":           "Updated",
		"useServiceAccountAuth": false,
	})

	// Mock bot patch for display name sync
	e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).Return(&model.Bot{}, nil).Maybe()

	recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)

	var agent llm.BotConfig
	require.NoError(t, json.NewDecoder(recorder.Result().Body).Decode(&agent))
	assert.Equal(t, "Updated", agent.DisplayName)
	assert.False(t, agent.UseServiceAccountAuth)
	assert.False(t, e.agentStore.agents["agent-1"].UseServiceAccountAuth)
}

func TestUpdateAgentAsAdminUser(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	stored := &llm.BotConfig{
		ID: "agent-1", CreatorID: "other-user", BotUserID: "bot-1",
		DisplayName: "Original", Name: "original", ServiceID: "svc-1",
		AdminUserIDs: []string{testUserID},
	}
	e.agentStore.agents["agent-1"] = stored

	body := updateAgentBodyFromStored(stored, map[string]any{"customInstructions": "Be brief"})

	recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)
}

func TestUpdateAgentAsNonAdmin(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOthersAgent).Return(false)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	stored := &llm.BotConfig{
		ID: "agent-1", CreatorID: "other-user", BotUserID: "bot-1",
		DisplayName: "Not Mine", Name: "not-mine", ServiceID: "svc-1",
	}
	e.agentStore.agents["agent-1"] = stored

	body := updateAgentBodyFromStored(stored, map[string]any{"displayName": "Hacked"})

	recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)
	require.Equal(t, http.StatusForbidden, recorder.Result().StatusCode)
}

func TestUpdateAgentOwnedByOtherWithManageOthersPermission(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOthersAgent).Return(true)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	stored := &llm.BotConfig{
		ID: "agent-1", CreatorID: "other-user", BotUserID: "bot-1",
		DisplayName: "Theirs", Name: "theirs", ServiceID: "svc-1",
	}
	e.agentStore.agents["agent-1"] = stored

	body := updateAgentBodyFromStored(stored, map[string]any{"displayName": "Admin Renamed"})
	e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).Return(&model.Bot{}, nil).Maybe()

	recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)

	var agent llm.BotConfig
	require.NoError(t, json.NewDecoder(recorder.Result().Body).Decode(&agent))
	assert.Equal(t, "Admin Renamed", agent.DisplayName)
}

// Service account auth hands the agent the admin-provisioned MCP credentials, so
// only system admins and read/write settings delegates, who provision those
// credentials, may create/update an agent that keeps the flag on. Anyone who can
// manage the agent may turn it off (and change other fields in that same request).
func TestAgentServiceAccountAuthRequiresSettingsWriteAccess(t *testing.T) {
	tests := []struct {
		name           string
		create         bool
		systemAdmin    bool
		settingsAccess config.SettingsAccessLevel
		storedValue    bool
		requestValue   bool
		omitField      bool // send a body without the useServiceAccountAuth key
		extraOverrides map[string]any
		expectedStatus int
		expectStored   bool
	}{
		{
			name:           "non-admin cannot create with service account auth",
			create:         true,
			requestValue:   true,
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "admin can create with service account auth",
			create:         true,
			systemAdmin:    true,
			requestValue:   true,
			expectedStatus: http.StatusCreated,
			expectStored:   true,
		},
		{
			name:           "read/write settings delegate can create with service account auth",
			create:         true,
			settingsAccess: config.SettingsAccessWrite,
			requestValue:   true,
			expectedStatus: http.StatusCreated,
			expectStored:   true,
		},
		{
			name:           "non-admin cannot turn service account auth on",
			requestValue:   true,
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "read/write settings delegate can turn service account auth on",
			settingsAccess: config.SettingsAccessWrite,
			requestValue:   true,
			expectedStatus: http.StatusOK,
			expectStored:   true,
		},
		{
			name:           "read/write settings delegate can keep service account auth and change userAccessLevel",
			settingsAccess: config.SettingsAccessWrite,
			storedValue:    true,
			requestValue:   true,
			extraOverrides: map[string]any{
				"userAccessLevel": int(llm.UserAccessLevelAll),
			},
			expectedStatus: http.StatusOK,
			expectStored:   true,
		},
		{
			name:           "admin can turn service account auth on",
			systemAdmin:    true,
			requestValue:   true,
			expectedStatus: http.StatusOK,
			expectStored:   true,
		},
		{
			// Pins the JSON binding: an omitted field decodes to false and counts as
			// turning the flag off (privilege reduction), never as keeping it on.
			name:           "non-admin body omitting the field turns service account auth off",
			storedValue:    true,
			omitField:      true,
			expectedStatus: http.StatusOK,
			expectStored:   false,
		},
		{
			name:         "non-admin can keep service account auth and change customInstructions",
			storedValue:  true,
			requestValue: true,
			extraOverrides: map[string]any{
				"customInstructions": "day-to-day update",
			},
			expectedStatus: http.StatusOK,
			expectStored:   true,
		},
		{
			name:         "non-admin can keep service account auth and change displayName",
			storedValue:  true,
			requestValue: true,
			extraOverrides: map[string]any{
				"displayName": "Manager Renamed",
			},
			expectedStatus: http.StatusOK,
			expectStored:   true,
		},
		{
			name:         "non-admin can keep service account auth and change username",
			storedValue:  true,
			requestValue: true,
			extraOverrides: map[string]any{
				"username": "manager-renamed",
			},
			expectedStatus: http.StatusOK,
			expectStored:   true,
		},
		{
			name:         "non-admin can keep service account auth and change model",
			storedValue:  true,
			requestValue: true,
			extraOverrides: map[string]any{
				"model": "gpt-4.1",
			},
			expectedStatus: http.StatusOK,
			expectStored:   true,
		},
		{
			name:         "non-admin cannot keep service account auth and change userAccessLevel",
			storedValue:  true,
			requestValue: true,
			extraOverrides: map[string]any{
				"userAccessLevel": int(llm.UserAccessLevelAll),
			},
			expectedStatus: http.StatusForbidden,
			expectStored:   true,
		},
		{
			name:         "non-admin cannot keep service account auth and change enabledMCPTools",
			storedValue:  true,
			requestValue: true,
			extraOverrides: map[string]any{
				"enabledMCPTools": []llm.EnabledMCPTool{
					{ServerOrigin: "https://mcp.example.com", ToolName: "search"},
				},
			},
			expectedStatus: http.StatusForbidden,
			expectStored:   true,
		},
		{
			name:         "non-admin can keep service account auth and change serviceID",
			storedValue:  true,
			requestValue: true,
			extraOverrides: map[string]any{
				"serviceID": "svc-2",
			},
			expectedStatus: http.StatusOK,
			expectStored:   true,
		},
		{
			name:         "non-admin can keep service account auth and change disableTools",
			storedValue:  true,
			requestValue: true,
			extraOverrides: map[string]any{
				"disableTools": true,
			},
			expectedStatus: http.StatusOK,
			expectStored:   true,
		},
		{
			name:         "non-admin can keep service account auth and change mcpDynamicToolLoading",
			storedValue:  true,
			requestValue: true,
			extraOverrides: map[string]any{
				"mcpDynamicToolLoading": false,
			},
			expectedStatus: http.StatusOK,
			expectStored:   true,
		},
		{
			name:         "non-admin cannot keep service account auth and change adminUserIDs",
			storedValue:  true,
			requestValue: true,
			extraOverrides: map[string]any{
				"adminUserIDs": []string{"admin-user-2"},
			},
			expectedStatus: http.StatusForbidden,
			expectStored:   true,
		},
		{
			name:         "admin can keep service account auth enabled and change fields",
			systemAdmin:  true,
			storedValue:  true,
			requestValue: true,
			extraOverrides: map[string]any{
				"userAccessLevel":    int(llm.UserAccessLevelAll),
				"customInstructions": "admin update",
			},
			expectedStatus: http.StatusOK,
			expectStored:   true,
		},
		{
			name:         "non-admin can turn service account auth off while widening access",
			storedValue:  true,
			requestValue: false,
			extraOverrides: map[string]any{
				"userAccessLevel": int(llm.UserAccessLevelAll),
			},
			expectedStatus: http.StatusOK,
		},
		{
			name:           "non-admin can update a non-service-account agent",
			storedValue:    false,
			requestValue:   false,
			expectedStatus: http.StatusOK,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			mockLicensed(e.mockAPI)
			e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true).Maybe()
			e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(tc.systemAdmin).Maybe()
			e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()
			if tc.settingsAccess == config.SettingsAccessWrite {
				e.config.settingsAccess = config.SettingsAccess{ReadWriteUserIDs: []string{testUserID}}
			}

			// Cases that retarget serviceID need that service present in config validation.
			if sid, ok := tc.extraOverrides["serviceID"].(string); ok && sid != "" {
				store := e.api.configStore.(*mockConfigStore)
				found := false
				for _, svc := range store.cfg.Services {
					if svc.ID == sid {
						found = true
						break
					}
				}
				if !found {
					store.cfg.Services = append(store.cfg.Services, llm.ServiceConfig{
						ID: sid, Name: "Other Service", Type: "openai",
					})
				}
			}

			if tc.create {
				e.mockAPI.On("CreateBot", mock.AnythingOfType("*model.Bot")).Return(&model.Bot{
					UserId:      "bot-user-id-created",
					Username:    "my-agent",
					DisplayName: "My Agent",
				}, nil).Maybe()

				body := createAgentBody(map[string]any{"useServiceAccountAuth": tc.requestValue})
				recorder := doRequest(e.api, http.MethodPost, "/agents", body, testUserID)
				require.Equal(t, tc.expectedStatus, recorder.Result().StatusCode)

				if tc.expectedStatus != http.StatusCreated {
					assert.Contains(t, decodeAgentError(t, recorder), "system administrators")
					assert.Empty(t, e.agentStore.agents)
					return
				}

				var agent llm.BotConfig
				require.NoError(t, json.NewDecoder(recorder.Body).Decode(&agent))
				assert.Equal(t, tc.expectStored, e.agentStore.agents[agent.ID].UseServiceAccountAuth)
				return
			}

			stored := &llm.BotConfig{
				ID: "agent-1", CreatorID: testUserID, BotUserID: "bot-1",
				DisplayName: "Original", Name: "original", ServiceID: "svc-1",
				UserAccessLevel:       llm.UserAccessLevelNone,
				UseServiceAccountAuth: tc.storedValue,
			}
			e.agentStore.agents["agent-1"] = stored
			e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).Return(&model.Bot{}, nil).Maybe()
			e.mockAPI.On("GetUserByUsername", mock.Anything).Return(nil, model.NewAppError("GetUserByUsername", "app.user.missing", nil, "", http.StatusNotFound)).Maybe()

			overrides := map[string]any{
				"displayName":           "Updated",
				"useServiceAccountAuth": tc.requestValue,
			}
			maps.Copy(overrides, tc.extraOverrides)
			body := updateAgentBodyFromStored(stored, overrides)
			if tc.omitField {
				delete(body, "useServiceAccountAuth")
			}
			recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)
			require.Equal(t, tc.expectedStatus, recorder.Result().StatusCode)
			if tc.expectedStatus == http.StatusForbidden {
				assert.Contains(t, decodeAgentError(t, recorder), "system administrators")
			}
			assert.Equal(t, tc.expectStored, e.agentStore.agents["agent-1"].UseServiceAccountAuth)
			if tc.expectedStatus == http.StatusOK {
				wantDisplayName := "Updated"
				if name, ok := tc.extraOverrides["displayName"]; ok {
					wantDisplayName = name.(string)
				}
				assert.Equal(t, wantDisplayName, e.agentStore.agents["agent-1"].DisplayName)
				if level, ok := tc.extraOverrides["userAccessLevel"]; ok {
					assert.Equal(t, llm.UserAccessLevel(level.(int)), e.agentStore.agents["agent-1"].UserAccessLevel)
				}
				if instructions, ok := tc.extraOverrides["customInstructions"]; ok {
					assert.Equal(t, instructions, e.agentStore.agents["agent-1"].CustomInstructions)
				}
				if modelName, ok := tc.extraOverrides["model"]; ok {
					assert.Equal(t, modelName, e.agentStore.agents["agent-1"].Model)
				}
				if username, ok := tc.extraOverrides["username"]; ok {
					assert.Equal(t, username, e.agentStore.agents["agent-1"].Name)
				}
			}
		})
	}
}

// decodeAgentError returns the message from a JSON agent error response body.
func decodeAgentError(t *testing.T, recorder *httptest.ResponseRecorder) string {
	t.Helper()
	var payload agentErrorResponse
	require.NoError(t, json.NewDecoder(recorder.Body).Decode(&payload))
	return payload.Error
}

func TestDeleteAgentDeactivatesBot(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	// When EnsureBots succeeds, handleDeleteAgent skips explicit UpdateActive (EnsureBots reconciles).
	e.mockAPI.On("UpdateBotActive", "bot-1", false).Return(&model.Bot{}, nil).Maybe()
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	// Seed an agent owned by testUserID
	e.agentStore.agents["agent-1"] = &llm.BotConfig{
		ID: "agent-1", CreatorID: testUserID, BotUserID: "bot-1",
		DisplayName: "Doomed", Name: "doomed", ServiceID: "svc-1",
	}

	recorder := doRequest(e.api, http.MethodDelete, "/agents/agent-1", nil, testUserID)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)

	// Verify soft-deleted in store
	agent := e.agentStore.agents["agent-1"]
	assert.NotZero(t, agent.DeleteAt)
}

func TestDeleteAgentClearsSettingsThatReferencedIt(t *testing.T) {
	const doomedID = "doomedbotuserid12345678901"
	const keeperID = "keeperbotuserid12345678901"

	tests := []struct {
		name     string
		settings config.Config
		expected config.Config
	}{
		{
			name:     "deleted agent was the default and the transcript agent",
			settings: config.Config{DefaultBotUserID: doomedID, TranscriptBotUserID: doomedID},
		},
		{
			name:     "legacy names of the deleted agent are cleared",
			settings: config.Config{DefaultBotName: "doomed", TranscriptGenerator: "doomed"},
		},
		{
			name:     "settings select other agents",
			settings: config.Config{DefaultBotUserID: keeperID, TranscriptGenerator: "keeper"},
			expected: config.Config{DefaultBotUserID: keeperID, TranscriptGenerator: "keeper"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			mockLicensed(e.mockAPI)
			e.mockAPI.On("UpdateBotActive", doomedID, false).Return(&model.Bot{}, nil).Maybe()
			store := e.api.configStore.(*mockConfigStore)
			store.cfg.DefaultBotUserID = tc.settings.DefaultBotUserID
			store.cfg.TranscriptBotUserID = tc.settings.TranscriptBotUserID
			store.cfg.DefaultBotName = tc.settings.DefaultBotName
			store.cfg.TranscriptGenerator = tc.settings.TranscriptGenerator
			updater := &testConfigUpdater{}
			notifier := &testClusterNotifier{}
			e.api.configUpdater = updater
			e.api.clusterNotifier = notifier
			e.agentStore.agents["agent-1"] = &llm.BotConfig{
				ID: "agent-1", CreatorID: testUserID, BotUserID: doomedID,
				DisplayName: "Doomed", Name: "doomed", ServiceID: "svc-1",
			}

			recorder := doRequest(e.api, http.MethodDelete, "/agents/agent-1", nil, testUserID)
			require.Equal(t, http.StatusOK, recorder.Result().StatusCode)

			assert.Equal(t, tc.expected.DefaultBotUserID, store.cfg.DefaultBotUserID)
			assert.Equal(t, tc.expected.TranscriptBotUserID, store.cfg.TranscriptBotUserID)
			assert.Equal(t, tc.expected.DefaultBotName, store.cfg.DefaultBotName)
			assert.Equal(t, tc.expected.TranscriptGenerator, store.cfg.TranscriptGenerator)

			changed := !reflect.DeepEqual(tc.settings, tc.expected)
			assert.Equal(t, changed, updater.callCount > 0, "this node must load the cleared settings")
			assert.Equal(t, changed, notifier.callCount > 0, "peers must reload the cleared settings")
		})
	}
}

func TestListServicesNoSecrets(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false).Maybe()
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	recorder := doRequest(e.api, http.MethodGet, "/services", nil, testUserID)
	resp := recorder.Result()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var services []ServiceInfo
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&services))
	require.Len(t, services, 1)
	assert.Equal(t, "svc-1", services[0].ID)
	assert.Equal(t, "Test Service", services[0].Name)
	assert.Equal(t, "openai", services[0].Type)
	assert.True(t, services[0].UseResponsesAPI)

	// Verify no secret fields leak through
	raw, _ := json.Marshal(services[0])
	assert.NotContains(t, string(raw), "apiKey")
	assert.NotContains(t, string(raw), "awsSecret")
}

func TestUpdateMigratedAgentWithManageOthersPermission(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOthersAgent).Return(true)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	stored := &llm.BotConfig{
		ID: "agent-1", CreatorID: "", BotUserID: "bot-1",
		DisplayName: "Migrated", Name: "migrated", ServiceID: "svc-1",
	}
	e.agentStore.agents["agent-1"] = stored

	body := updateAgentBodyFromStored(stored, map[string]any{"displayName": "Updated Migrated"})
	e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).Return(&model.Bot{}, nil).Maybe()

	recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)

	var agent llm.BotConfig
	require.NoError(t, json.NewDecoder(recorder.Result().Body).Decode(&agent))
	assert.Equal(t, "Updated Migrated", agent.DisplayName)
}

func TestUpdateMigratedAgentForbiddenWithoutManageOthersPermission(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOthersAgent).Return(false)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	stored := &llm.BotConfig{
		ID: "agent-1", CreatorID: "", BotUserID: "bot-1",
		DisplayName: "Migrated", Name: "migrated", ServiceID: "svc-1",
	}
	e.agentStore.agents["agent-1"] = stored

	body := updateAgentBodyFromStored(stored, map[string]any{"displayName": "Hacked"})

	recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)
	require.Equal(t, http.StatusForbidden, recorder.Result().StatusCode)
}

func TestUpdateMigratedAgentWithManageSystemPermission(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOthersAgent).Return(false)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(true)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	stored := &llm.BotConfig{
		ID: "agent-1", CreatorID: "", BotUserID: "bot-1",
		DisplayName: "Migrated", Name: "migrated", ServiceID: "svc-1",
	}
	e.agentStore.agents["agent-1"] = stored

	body := updateAgentBodyFromStored(stored, map[string]any{"displayName": "Updated By System Admin"})
	e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).Return(&model.Bot{}, nil).Maybe()

	recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)
	resp := recorder.Result()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var agent llm.BotConfig
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&agent))
	assert.Equal(t, "Updated By System Admin", agent.DisplayName)
}

func TestFetchModelsForServiceMissingCredentials(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false).Maybe()
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	e.api.configStore.(*mockConfigStore).cfg.Services[0].APIKey = ""

	body := map[string]string{"serviceID": "svc-1"}
	recorder := doRequest(e.api, http.MethodPost, "/agents/models/fetch", body, testUserID)
	require.Equal(t, http.StatusBadRequest, recorder.Result().StatusCode)
}

func TestFetchModelsForServiceUnknownService(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	body := map[string]string{"serviceID": "missing-svc"}
	recorder := doRequest(e.api, http.MethodPost, "/agents/models/fetch", body, testUserID)
	require.Equal(t, http.StatusBadRequest, recorder.Result().StatusCode)
}

// TestFetchModelsForServiceVertexMissingProject validates that the model fetch
// endpoint rejects a Vertex service config without the project/region fields
// required to address GCP, even when the allowlist now includes Vertex.
func TestFetchModelsForServiceVertexMissingProject(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	e.api.configStore = &mockConfigStore{
		cfg: &config.Config{
			Services: []llm.ServiceConfig{
				{ID: "vertex-svc", Type: llm.ServiceTypeVertex},
			},
		},
	}

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false).Maybe()
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	body := map[string]string{"serviceID": "vertex-svc"}
	recorder := doRequest(e.api, http.MethodPost, "/agents/models/fetch", body, testUserID)
	require.Equal(t, http.StatusBadRequest, recorder.Result().StatusCode)
}

// TestFetchModelsForServiceGeminiMissingAPIKey validates that Gemini follows
// the standard API-key credential gate after being added to the allowlist.
func TestFetchModelsForServiceGeminiMissingAPIKey(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	e.api.configStore = &mockConfigStore{
		cfg: &config.Config{
			Services: []llm.ServiceConfig{
				{ID: "gemini-svc", Type: llm.ServiceTypeGemini},
			},
		},
	}

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false).Maybe()
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	body := map[string]string{"serviceID": "gemini-svc"}
	recorder := doRequest(e.api, http.MethodPost, "/agents/models/fetch", body, testUserID)
	require.Equal(t, http.StatusBadRequest, recorder.Result().StatusCode)
}

func TestFetchModelsForServiceNorthMissingCredentials(t *testing.T) {
	tests := []struct {
		name string
		svc  llm.ServiceConfig
	}{
		{
			name: "missing API key",
			svc:  llm.ServiceConfig{ID: "north-svc", Type: llm.ServiceTypeNorth, APIURL: "http://host"},
		},
		{
			name: "missing API URL",
			svc:  llm.ServiceConfig{ID: "north-svc", Type: llm.ServiceTypeNorth, APIKey: "key"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			e.api.configStore = &mockConfigStore{
				cfg: &config.Config{
					Services: []llm.ServiceConfig{tt.svc},
				},
			}

			mockLicensed(e.mockAPI)
			e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false).Maybe()
			e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
			e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

			body := map[string]string{"serviceID": tt.svc.ID}
			recorder := doRequest(e.api, http.MethodPost, "/agents/models/fetch", body, testUserID)
			require.Equal(t, http.StatusBadRequest, recorder.Result().StatusCode)
		})
	}
}

func TestListServicesForbiddenWithoutManageOwnPermission(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(false)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOthersAgent).Return(false)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	recorder := doRequest(e.api, http.MethodGet, "/services", nil, testUserID)
	require.Equal(t, http.StatusForbidden, recorder.Result().StatusCode)
}

func TestFetchModelsForbiddenWithoutManageOwnPermission(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(false)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOthersAgent).Return(false)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	body := map[string]string{"serviceID": "svc-1"}
	recorder := doRequest(e.api, http.MethodPost, "/agents/models/fetch", body, testUserID)
	require.Equal(t, http.StatusForbidden, recorder.Result().StatusCode)
}

func TestListServicesWithManageOthersPermission(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false).Maybe()
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(false)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOthersAgent).Return(true)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	recorder := doRequest(e.api, http.MethodGet, "/services", nil, testUserID)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)
}

func TestFetchModelsForServiceWithManageOthersPermission(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false).Maybe()
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(false)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOthersAgent).Return(true)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	e.api.configStore.(*mockConfigStore).cfg.Services[0].APIKey = ""

	body := map[string]string{"serviceID": "svc-1"}
	recorder := doRequest(e.api, http.MethodPost, "/agents/models/fetch", body, testUserID)
	require.Equal(t, http.StatusBadRequest, recorder.Result().StatusCode)
}

func TestUpdateAgentRename(t *testing.T) {
	usernameNotFound := model.NewAppError("GetUserByUsername", "app.user.missing", nil, "", http.StatusNotFound)

	tests := []struct {
		name        string
		newUsername string
		// currentBotName is the bot account's username when the request
		// arrives; empty means it still has the agent's stored name.
		currentBotName  string
		setup           func(e *TestEnvironment)
		expectedStatus  int
		expectedName    string
		expectedBotName string
	}{
		{
			name:            "renames the existing bot account in place",
			newUsername:     "new-name",
			expectedStatus:  http.StatusOK,
			expectedName:    "new-name",
			expectedBotName: "new-name",
		},
		{
			name:            "taken username is rejected without touching the bot",
			newUsername:     "taken-name",
			expectedStatus:  http.StatusConflict,
			expectedName:    "old-name",
			expectedBotName: "old-name",
		},
		{
			name:            "invalid username is rejected without touching the bot",
			newUsername:     "Not Valid",
			expectedStatus:  http.StatusBadRequest,
			expectedName:    "old-name",
			expectedBotName: "old-name",
		},
		{
			name:        "bot rename is reverted when the agent cannot be saved",
			newUsername: "new-name",
			setup: func(e *TestEnvironment) {
				e.agentStore.updateErr = errors.New("db down")
			},
			expectedStatus:  http.StatusInternalServerError,
			expectedName:    "old-name",
			expectedBotName: "old-name",
		},
		{
			name:        "rename does not depend on writing the plugin config",
			newUsername: "new-name",
			setup: func(e *TestEnvironment) {
				e.api.configStore.(*mockConfigStore).updateErr = errors.New("db down")
			},
			expectedStatus:  http.StatusOK,
			expectedName:    "new-name",
			expectedBotName: "new-name",
		},
		{
			name:            "bot already renamed by a concurrent save is not treated as taken",
			newUsername:     "new-name",
			currentBotName:  "new-name",
			expectedStatus:  http.StatusOK,
			expectedName:    "new-name",
			expectedBotName: "new-name",
		},
		{
			name:           "failed save does not revert a rename it did not make",
			newUsername:    "new-name",
			currentBotName: "new-name",
			setup: func(e *TestEnvironment) {
				e.agentStore.updateErr = errors.New("db down")
			},
			expectedStatus:  http.StatusInternalServerError,
			expectedName:    "old-name",
			expectedBotName: "new-name",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			mockLicensed(e.mockAPI)
			e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

			// The settings select the agent by its bot user ID, which a rename
			// keeps, so the rename must leave them alone. The legacy names
			// would previously have been rewritten to follow it.
			seeded := config.Config{
				DefaultBotUserID:    "bot-1",
				TranscriptBotUserID: "bot-1",
				DefaultBotName:      "old-name",
				TranscriptGenerator: "old-name",
				Services:            []llm.ServiceConfig{{ID: "svc-1", Name: "Test Service", Type: "openai"}},
			}
			stored := seeded
			configStore := &mockConfigStore{cfg: &stored}
			e.api.configStore = configStore

			agent := &llm.BotConfig{
				ID: "agent-1", CreatorID: testUserID, BotUserID: "bot-1",
				DisplayName: "Agent", Name: "old-name", ServiceID: "svc-1",
			}
			e.agentStore.agents["agent-1"] = agent

			botName := "old-name"
			if tc.currentBotName != "" {
				botName = tc.currentBotName
				e.mockAPI.On("GetUserByUsername", botName).Return(&model.User{Id: "bot-1", Username: botName}, nil).Maybe()
			}
			e.mockAPI.On("GetUserByUsername", "taken-name").Return(&model.User{Id: "other-user", Username: "taken-name"}, nil).Maybe()
			e.mockAPI.On("GetUserByUsername", mock.Anything).Return(nil, usernameNotFound).Maybe()
			e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).Run(func(args mock.Arguments) {
				if patch := args.Get(1).(*model.BotPatch); patch.Username != nil {
					botName = *patch.Username
				}
			}).Return(&model.Bot{UserId: "bot-1"}, nil).Maybe()

			if tc.setup != nil {
				tc.setup(e)
			}

			body := updateAgentBodyFromStored(agent, map[string]any{"username": tc.newUsername})
			recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)

			require.Equal(t, tc.expectedStatus, recorder.Result().StatusCode, recorder.Body.String())
			assert.Equal(t, tc.expectedName, e.agentStore.agents["agent-1"].Name)
			assert.Equal(t, "bot-1", e.agentStore.agents["agent-1"].BotUserID, "the agent must keep its bot account")
			assert.Equal(t, tc.expectedBotName, botName)
			assert.Equal(t, seeded, *configStore.cfg, "a rename must not touch the plugin config")
		})
	}
}

// TestUpdateAgentRenameBindsLegacyReferences covers settings that still select
// the agent by its legacy username: a rename releases that username, so the
// settings must move to the agent's bot user ID before the bot is renamed.
func TestUpdateAgentRenameBindsLegacyReferences(t *testing.T) {
	tests := []struct {
		name            string
		seeded          config.Config
		configErr       error
		expectedStatus  int
		expectedConfig  config.Config
		expectedBotName string
	}{
		{
			name:            "legacy names of the renamed agent become its bot user ID",
			seeded:          config.Config{DefaultBotName: "old-name", TranscriptGenerator: "Old-Name"},
			expectedStatus:  http.StatusOK,
			expectedConfig:  config.Config{DefaultBotUserID: "bot-1", TranscriptBotUserID: "bot-1"},
			expectedBotName: "new-name",
		},
		{
			name:            "legacy names of other agents are left alone",
			seeded:          config.Config{DefaultBotName: "someone-else", TranscriptBotUserID: "bot-2"},
			expectedStatus:  http.StatusOK,
			expectedConfig:  config.Config{DefaultBotName: "someone-else", TranscriptBotUserID: "bot-2"},
			expectedBotName: "new-name",
		},
		{
			name:            "a failed config write leaves the bot account and settings unchanged",
			seeded:          config.Config{DefaultBotName: "old-name"},
			configErr:       errors.New("db down"),
			expectedStatus:  http.StatusInternalServerError,
			expectedConfig:  config.Config{DefaultBotName: "old-name"},
			expectedBotName: "old-name",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			mockLicensed(e.mockAPI)
			e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()
			e.mockAPI.On("LogWarn", mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

			seeded := tc.seeded
			seeded.Services = []llm.ServiceConfig{{ID: "svc-1", Name: "Test Service", Type: "openai"}}
			stored := seeded
			configStore := &mockConfigStore{cfg: &stored, updateErr: tc.configErr}
			e.api.configStore = configStore

			agent := &llm.BotConfig{
				ID: "agent-1", CreatorID: testUserID, BotUserID: "bot-1",
				DisplayName: "Agent", Name: "old-name", ServiceID: "svc-1",
			}
			e.agentStore.agents["agent-1"] = agent

			botName := "old-name"
			e.mockAPI.On("GetUserByUsername", mock.Anything).
				Return(nil, model.NewAppError("GetUserByUsername", "app.user.missing", nil, "", http.StatusNotFound)).Maybe()
			e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).Run(func(args mock.Arguments) {
				if patch := args.Get(1).(*model.BotPatch); patch.Username != nil {
					botName = *patch.Username
				}
			}).Return(&model.Bot{UserId: "bot-1"}, nil).Maybe()

			body := updateAgentBodyFromStored(agent, map[string]any{"username": "new-name"})
			recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)

			require.Equal(t, tc.expectedStatus, recorder.Result().StatusCode, recorder.Body.String())
			assert.Equal(t, tc.expectedBotName, botName)
			expected := tc.expectedConfig
			expected.Services = seeded.Services
			assert.Equal(t, expected, *configStore.cfg)
		})
	}
}

type recordingAgentNotifier struct {
	published []string
}

func (n *recordingAgentNotifier) PublishAgentUpdate(agentID string) error {
	n.published = append(n.published, agentID)
	return nil
}

// TestUpdateAgentRenameFailureStopsRoutingReleasedName covers failed renames
// that cannot be fully undone, so the bot account keeps the new name and the
// previous username is released.
func TestUpdateAgentRenameFailureStopsRoutingReleasedName(t *testing.T) {
	tests := []struct {
		name          string
		setup         func(e *TestEnvironment)
		failBotRevert bool
		expectedName  string
	}{
		{
			name: "agent cannot be saved and the bot rename cannot be reverted",
			setup: func(e *TestEnvironment) {
				e.agentStore.updateErr = errors.New("db down")
			},
			failBotRevert: true,
			expectedName:  "old-name",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			mockLicensed(e.mockAPI)
			e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()
			e.mockAPI.On("GetUserByUsername", mock.Anything).
				Return(nil, model.NewAppError("GetUserByUsername", "app.user.missing", nil, "", http.StatusNotFound)).Maybe()
			notifier := &recordingAgentNotifier{}
			e.api.clusterAgentNotifier = notifier

			botName := "old-name"
			e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).Return(func(_ string, patch *model.BotPatch) (*model.Bot, *model.AppError) {
				if patch.Username != nil {
					if tc.failBotRevert && *patch.Username == "old-name" {
						return nil, model.NewAppError("PatchBot", "app.bot.patchbot.internal_error", nil, "", http.StatusInternalServerError)
					}
					botName = *patch.Username
				}
				return &model.Bot{UserId: "bot-1", Username: botName}, nil
			}).Maybe()

			stored := &llm.BotConfig{
				ID: "agent-1", CreatorID: testUserID, BotUserID: "bot-1",
				DisplayName: "Agent", Name: "old-name", ServiceID: "svc-1",
			}
			e.agentStore.agents["agent-1"] = stored
			e.bots.SetBotsForTesting([]*bots.Bot{
				bots.NewBot(*stored, llm.ServiceConfig{}, &model.Bot{UserId: "bot-1", Username: "old-name"}, nil),
			})
			tc.setup(e)

			body := updateAgentBodyFromStored(stored, map[string]any{"username": "new-name"})
			recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)

			require.Equal(t, http.StatusInternalServerError, recorder.Result().StatusCode, recorder.Body.String())
			require.Equal(t, tc.expectedName, e.agentStore.agents["agent-1"].Name)
			require.Equal(t, "new-name", botName, "precondition: the previous username stays released")
			assert.Nil(t, e.bots.GetBotMentioned("@old-name hi"), "the released username must not keep routing to the agent")
			assert.Equal(t, []string{"agent-1"}, notifier.published, "peers must refresh the agent too")
		})
	}
}

func TestUpdateAgentRefreshesChangedAgent(t *testing.T) {
	tests := []struct {
		name            string
		change          map[string]any
		expectName      string
		expectDisplay   string
		expectOldRoutes bool
		fullRefreshFail bool
	}{
		{
			name:          "rename",
			change:        map[string]any{"username": "new-name"},
			expectName:    "new-name",
			expectDisplay: "Agent",
		},
		{
			name:            "display name change",
			change:          map[string]any{"displayName": "Renamed"},
			expectName:      "old-name",
			expectDisplay:   "Renamed",
			expectOldRoutes: true,
		},
		{
			name:            "edit is applied when the full refresh fails",
			change:          map[string]any{"displayName": "Renamed"},
			expectName:      "old-name",
			expectDisplay:   "Renamed",
			expectOldRoutes: true,
			fullRefreshFail: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			mockLicensed(e.mockAPI)
			e.mockAPI.On("GetUserByUsername", mock.Anything).
				Return(nil, model.NewAppError("GetUserByUsername", "app.user.missing", nil, "", http.StatusNotFound)).Maybe()
			e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).
				Return(&model.Bot{UserId: "bot-1", Username: tc.expectName, DisplayName: tc.expectDisplay, OwnerId: "mattermost-ai"}, nil).Maybe()
			e.mockAPI.On("GetBot", "bot-1", true).
				Return(&model.Bot{UserId: "bot-1", Username: tc.expectName, OwnerId: "mattermost-ai"}, nil).Maybe()
			e.mockAPI.On("GetUser", "bot-1").
				Return(&model.User{Id: "bot-1", Username: tc.expectName, IsBot: true, LastPictureUpdate: 1}, nil).Maybe()
			if tc.fullRefreshFail {
				e.mockAPI.On("GetBots", mock.AnythingOfType("*model.BotGetOptions")).
					Return(nil, model.NewAppError("GetBots", "app.bot.get_bots.internal_error", nil, "", http.StatusInternalServerError)).Maybe()
			} else {
				e.mockAPI.On("GetBots", mock.AnythingOfType("*model.BotGetOptions")).
					Return([]*model.Bot{{UserId: "bot-1", Username: tc.expectName, OwnerId: "mattermost-ai"}}, nil).Maybe()
			}
			e.mockAPI.On("KVSetWithOptions", mock.AnythingOfType("string"), mock.AnythingOfType("[]uint8"), mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil).Maybe()
			e.mockAPI.On("KVDelete", mock.AnythingOfType("string")).Return(nil).Maybe()
			notifier := &recordingAgentNotifier{}
			e.api.clusterAgentNotifier = notifier

			botsCfg := &config.Container{}
			botsCfg.Update(e.api.configStore.(*mockConfigStore).cfg)
			e.bots = bots.New(e.mockAPI, e.client, enterprise.NewLicenseChecker(e.client), botsCfg, e.agentStore, newPassthroughAccessChecker(), &http.Client{}, nil)
			e.api.bots = e.bots
			e.installServiceLLM(&FakeLLM{})

			stored := &llm.BotConfig{
				ID: "agent-1", CreatorID: testUserID, BotUserID: "bot-1",
				DisplayName: "Agent", Name: "old-name", ServiceID: "svc-1",
			}
			e.agentStore.agents["agent-1"] = stored
			e.bots.SetBotsForTesting([]*bots.Bot{
				bots.NewBot(*stored, llm.ServiceConfig{}, &model.Bot{UserId: "bot-1", Username: "old-name"}, nil),
			})

			body := updateAgentBodyFromStored(stored, tc.change)
			recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)

			require.Equal(t, http.StatusOK, recorder.Result().StatusCode, recorder.Body.String())
			assert.Equal(t, []string{"agent-1"}, notifier.published, "peers must refresh the agent too")

			bot := e.bots.GetBotMentioned("@" + tc.expectName + " hi")
			require.NotNil(t, bot, "the edited agent must stay available")
			assert.Equal(t, tc.expectDisplay, bot.GetConfig().DisplayName)
			if !tc.expectOldRoutes {
				assert.Nil(t, e.bots.GetBotMentioned("@old-name hi"), "a renamed agent must not keep answering to its old name")
			}
		})
	}
}

func TestUpdateAgentInvalidServiceID(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	stored := &llm.BotConfig{
		ID: "agent-1", CreatorID: testUserID, BotUserID: "bot-1",
		DisplayName: "Agent", Name: "my-agent", ServiceID: "svc-1",
	}
	e.agentStore.agents["agent-1"] = stored

	body := updateAgentBodyFromStored(stored, map[string]any{"serviceID": "not-a-configured-service"})

	recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)
	require.Equal(t, http.StatusBadRequest, recorder.Result().StatusCode)
}

// Postgres jsonb cannot hold NUL, and version snapshots are immutable, so
// control characters in identifier lists are rejected on every save.
func TestSaveAgentRejectsControlCharactersInIdentifierLists(t *testing.T) {
	tests := []struct {
		name   string
		method string
		fields map[string]any
	}{
		{name: "create with NUL in an MCP tool name", method: http.MethodPost, fields: map[string]any{
			"enabledMCPTools": []llm.EnabledMCPTool{{ServerOrigin: "embedded://mattermost", ToolName: "read\x00post"}},
		}},
		{name: "update with NUL in an MCP server origin", method: http.MethodPut, fields: map[string]any{
			"enabledMCPTools": []llm.EnabledMCPTool{{ServerOrigin: "embedded://matter\x00most", ToolName: "read_post"}},
		}},
		{name: "update with NUL in a channel id", method: http.MethodPut, fields: map[string]any{
			"channelAccessLevel": int(llm.ChannelAccessLevelAllow), "channelIDs": []string{"channel\x00"},
		}},
		{name: "create with a newline in an admin id", method: http.MethodPost, fields: map[string]any{
			"adminUserIDs": []string{"admin\nid"},
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)
			mockLicensed(e.mockAPI)
			e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true).Maybe()
			e.mockAPI.On("HasPermissionTo", testUserID, mock.Anything).Return(false).Maybe()
			e.mockAPI.On("CreateBot", mock.AnythingOfType("*model.Bot")).Return(&model.Bot{UserId: "bot-user-id-created"}, nil).Maybe()
			e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

			stored := &llm.BotConfig{
				ID: "agent-1", CreatorID: testUserID, BotUserID: "bot-1",
				DisplayName: "Agent", Name: "my-agent", ServiceID: "svc-1",
			}
			e.agentStore.agents["agent-1"] = stored
			storedBefore := *stored

			path, body := "/agents", createAgentBody(tt.fields)
			if tt.method == http.MethodPut {
				path, body = "/agents/agent-1", updateAgentBodyFromStored(stored, tt.fields)
			}
			recorder := doRequest(e.api, tt.method, path, body, testUserID)
			require.Equal(t, http.StatusBadRequest, recorder.Result().StatusCode, recorder.Body.String())
			assert.Contains(t, recorder.Body.String(), "contains control characters")
			e.mockAPI.AssertNotCalled(t, "CreateBot", mock.Anything)
			assert.Len(t, e.agentStore.agents, 1)
			assert.Equal(t, storedBefore, *e.agentStore.agents["agent-1"])
		})
	}
}

func TestUpdateAgentFlipsAutoEnableOff(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	stored := &llm.BotConfig{
		ID:                    "agent-1",
		CreatorID:             testUserID,
		BotUserID:             "bot-1",
		DisplayName:           "Agent",
		Name:                  "my-agent",
		ServiceID:             "svc-1",
		AutoEnableNewMCPTools: true,
	}
	e.agentStore.agents["agent-1"] = stored

	body := updateAgentBodyFromStored(stored, map[string]any{
		"autoEnableNewMCPTools": false,
		"enabledMCPTools": []llm.EnabledMCPTool{
			{ServerOrigin: "embedded://mattermost", ToolName: "read_post"},
		},
	})

	recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)

	updated := e.agentStore.agents["agent-1"]
	require.NotNil(t, updated)
	assert.False(t, updated.AutoEnableNewMCPTools)
	require.Len(t, updated.EnabledMCPTools, 1)
	assert.Equal(t, "read_post", updated.EnabledMCPTools[0].ToolName)
}

func TestUpdateAgentMCPDynamicToolLoading(t *testing.T) {
	tests := []struct {
		name          string
		storedValue   bool
		body          map[string]any
		omit          bool
		expectedValue bool
	}{
		{
			name:          "persists explicit false",
			storedValue:   true,
			body:          map[string]any{"mcpDynamicToolLoading": false},
			expectedValue: false,
		},
		{
			name:          "overwrites with false when omitted from body",
			storedValue:   true,
			omit:          true,
			expectedValue: false,
		},
		{
			name:          "persists explicit true",
			storedValue:   false,
			body:          map[string]any{"mcpDynamicToolLoading": true},
			expectedValue: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			mockLicensed(e.mockAPI)
			e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

			stored := &llm.BotConfig{
				ID:                    "agent-1",
				CreatorID:             testUserID,
				BotUserID:             "bot-1",
				DisplayName:           "Agent",
				Name:                  "my-agent",
				ServiceID:             "svc-1",
				MCPDynamicToolLoading: tt.storedValue,
			}
			e.agentStore.agents["agent-1"] = stored

			body := updateAgentBodyFromStored(stored, tt.body)
			if tt.omit {
				delete(body, "mcpDynamicToolLoading")
			}

			recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)
			require.Equal(t, http.StatusOK, recorder.Result().StatusCode)

			updated := e.agentStore.agents["agent-1"]
			require.NotNil(t, updated)
			assert.Equal(t, tt.expectedValue, updated.MCPDynamicToolLoading)

			var response llm.BotConfig
			require.NoError(t, json.NewDecoder(recorder.Result().Body).Decode(&response))
			assert.Equal(t, tt.expectedValue, response.MCPDynamicToolLoading)
		})
	}
}

func TestGetAgentMCPDynamicToolLoadingRoundTrip(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOthersAgent).Return(false).Maybe()
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false).Maybe()
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	e.agentStore.agents["agent-1"] = &llm.BotConfig{
		ID:                    "agent-1",
		CreatorID:             testUserID,
		BotUserID:             "bot-1",
		DisplayName:           "Agent",
		Name:                  "my-agent",
		ServiceID:             "svc-1",
		MCPDynamicToolLoading: false,
	}

	recorder := doRequest(e.api, http.MethodGet, "/agents/agent-1", nil, testUserID)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)

	var agent llm.BotConfig
	require.NoError(t, json.NewDecoder(recorder.Result().Body).Decode(&agent))
	assert.False(t, agent.MCPDynamicToolLoading)
}

func TestListAgentsMCPDynamicToolLoadingRoundTrip(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOthersAgent).Return(false).Maybe()
	e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false).Maybe()
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	e.agentStore.agents["agent-1"] = &llm.BotConfig{
		ID:                    "agent-1",
		CreatorID:             "other-user",
		DisplayName:           "Dynamic On",
		ServiceID:             "svc-1",
		UserAccessLevel:       llm.UserAccessLevelAll,
		MCPDynamicToolLoading: true,
	}
	e.agentStore.agents["agent-2"] = &llm.BotConfig{
		ID:                    "agent-2",
		CreatorID:             "other-user",
		DisplayName:           "Dynamic Off",
		ServiceID:             "svc-1",
		UserAccessLevel:       llm.UserAccessLevelAll,
		MCPDynamicToolLoading: false,
	}

	recorder := doRequest(e.api, http.MethodGet, "/agents", nil, testUserID)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)

	var agents []*llm.BotConfig
	require.NoError(t, json.NewDecoder(recorder.Result().Body).Decode(&agents))
	require.Len(t, agents, 2)

	byID := map[string]*llm.BotConfig{}
	for _, agent := range agents {
		byID[agent.ID] = agent
	}
	assert.True(t, byID["agent-1"].MCPDynamicToolLoading)
	assert.False(t, byID["agent-2"].MCPDynamicToolLoading)
}

func TestUpdateAgentEmptyAllowlistAllowsNone(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	stored := &llm.BotConfig{
		ID:          "agent-1",
		CreatorID:   testUserID,
		BotUserID:   "bot-1",
		DisplayName: "Agent",
		Name:        "my-agent",
		ServiceID:   "svc-1",
		EnabledMCPTools: []llm.EnabledMCPTool{
			{ServerOrigin: "embedded://mattermost", ToolName: "read_post"},
		},
	}
	e.agentStore.agents["agent-1"] = stored

	body := updateAgentBodyFromStored(stored, map[string]any{
		"autoEnableNewMCPTools": false,
		"enabledMCPTools":       []llm.EnabledMCPTool{},
	})

	recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)

	updated := e.agentStore.agents["agent-1"]
	require.NotNil(t, updated)
	assert.False(t, updated.AutoEnableNewMCPTools)
	assert.Empty(t, updated.EnabledMCPTools)
}

func TestUpdateAgentFullReplacementOverwritesMutableFields(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)

	mockLicensed(e.mockAPI)
	e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).Return(&model.Bot{}, nil).Maybe()
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	// Seed an agent that has several fields populated. The caller will send a
	// request that explicitly zeros many of them; the contract is full-object
	// replacement, so those zero values must persist.
	e.agentStore.agents["agent-1"] = &llm.BotConfig{
		ID:                      "agent-1",
		CreatorID:               testUserID,
		BotUserID:               "bot-1",
		DisplayName:             "Original",
		Name:                    "my-agent",
		ServiceID:               "svc-1",
		CustomInstructions:      "keep me",
		EnabledNativeTools:      []string{"web_search"},
		ReasoningEnabled:        true,
		ReasoningEffort:         "high",
		ThinkingBudget:          4096,
		StructuredOutputEnabled: true, //nolint:staticcheck // deprecated but still persisted verbatim
	}

	body := map[string]any{
		"displayName":             "Replaced",
		"username":                "my-agent",
		"serviceID":               "svc-1",
		"customInstructions":      "",
		"channelAccessLevel":      0,
		"channelIDs":              []string{},
		"userAccessLevel":         0,
		"userIDs":                 []string{},
		"teamIDs":                 []string{},
		"adminUserIDs":            []string{},
		"enabledMCPTools":         []llm.EnabledMCPTool{},
		"autoEnableNewMCPTools":   false,
		"model":                   "",
		"enableVision":            false,
		"disableTools":            false,
		"enabledNativeTools":      []string{},
		"reasoningEnabled":        false,
		"reasoningEffort":         "",
		"thinkingBudget":          0,
		"structuredOutputEnabled": false,
	}

	recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)

	updated := e.agentStore.agents["agent-1"]
	require.NotNil(t, updated)
	assert.Equal(t, "Replaced", updated.DisplayName)
	assert.Empty(t, updated.CustomInstructions)
	assert.Empty(t, updated.EnabledNativeTools)
	assert.False(t, updated.ReasoningEnabled)
	assert.Empty(t, updated.ReasoningEffort)
	assert.Zero(t, updated.ThinkingBudget)
	assert.False(t, updated.StructuredOutputEnabled) //nolint:staticcheck // deprecated but still persisted verbatim
}

// TestAgentSaveErrorsAreActionable confirms every failure path on the agent
// save endpoints writes a JSON {"error": ...} body. The webapp surfaces this
// message verbatim to the user, so an empty body or status-only response
// leaks the misleading generic "Failed to save agent. Please try again." hint.
func TestAgentSaveErrorsAreActionable(t *testing.T) {
	tests := []struct {
		name           string
		setup          func(t *testing.T, e *TestEnvironment) (method, path string, body any)
		expectedStatus int
		errorContains  string
	}{
		{
			name: "create rejects oversized custom instructions",
			setup: func(_ *testing.T, e *TestEnvironment) (string, string, any) {
				mockLicensed(e.mockAPI)
				e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true).Maybe()
				e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

				oversized := make([]byte, llm.MaxCustomInstructionsRunes+1)
				for i := range oversized {
					oversized[i] = 'a'
				}
				body := createAgentBody(map[string]any{
					"customInstructions": string(oversized),
				})
				return http.MethodPost, "/agents", body
			},
			expectedStatus: http.StatusBadRequest,
			errorContains:  "customInstructions exceeds maximum length",
		},
		{
			name: "create rejects invalid username",
			setup: func(_ *testing.T, e *TestEnvironment) (string, string, any) {
				mockLicensed(e.mockAPI)
				e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true).Maybe()
				e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

				body := createAgentBody(map[string]any{"username": "1nvalid"})
				return http.MethodPost, "/agents", body
			},
			expectedStatus: http.StatusBadRequest,
			errorContains:  "invalid username",
		},
		{
			name: "create rejects unknown service id",
			setup: func(_ *testing.T, e *TestEnvironment) (string, string, any) {
				mockLicensed(e.mockAPI)
				e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true).Maybe()
				e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

				body := createAgentBody(map[string]any{"serviceID": "missing-service"})
				return http.MethodPost, "/agents", body
			},
			expectedStatus: http.StatusBadRequest,
			errorContains:  "missing-service",
		},
		{
			name: "create returns reason when user lacks permission",
			setup: func(_ *testing.T, e *TestEnvironment) (string, string, any) {
				mockLicensed(e.mockAPI)
				e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(false)
				e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false)
				e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

				return http.MethodPost, "/agents", createAgentBody(nil)
			},
			expectedStatus: http.StatusForbidden,
			errorContains:  "does not have permission",
		},
		{
			name: "update rejects oversized custom instructions",
			setup: func(_ *testing.T, e *TestEnvironment) (string, string, any) {
				mockLicensed(e.mockAPI)
				e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

				stored := &llm.BotConfig{
					ID: "agent-1", CreatorID: testUserID, BotUserID: "bot-1",
					DisplayName: "Agent", Name: "my-agent", ServiceID: "svc-1",
				}
				e.agentStore.agents["agent-1"] = stored

				oversized := make([]byte, llm.MaxCustomInstructionsRunes+1)
				for i := range oversized {
					oversized[i] = 'a'
				}
				body := updateAgentBodyFromStored(stored, map[string]any{
					"customInstructions": string(oversized),
				})
				return http.MethodPut, "/agents/agent-1", body
			},
			expectedStatus: http.StatusBadRequest,
			errorContains:  "customInstructions exceeds maximum length",
		},
		{
			name: "update rejects rename to a taken username",
			setup: func(_ *testing.T, e *TestEnvironment) (string, string, any) {
				mockLicensed(e.mockAPI)
				e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()
				e.mockAPI.On("GetUserByUsername", "different-user").Return(&model.User{Id: "someone", Username: "different-user"}, nil)

				stored := &llm.BotConfig{
					ID: "agent-1", CreatorID: testUserID, BotUserID: "bot-1",
					DisplayName: "Agent", Name: "original-user", ServiceID: "svc-1",
				}
				e.agentStore.agents["agent-1"] = stored

				body := updateAgentBodyFromStored(stored, map[string]any{"username": "different-user"})
				return http.MethodPut, "/agents/agent-1", body
			},
			expectedStatus: http.StatusConflict,
			errorContains:  "already taken",
		},
		{
			name: "create sanitizes internal server error responses",
			setup: func(_ *testing.T, e *TestEnvironment) (string, string, any) {
				mockLicensed(e.mockAPI)
				e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true).Maybe()
				e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

				e.api.configStore = &mockConfigStore{getErr: errors.New("database connection secret-detail")}
				return http.MethodPost, "/agents", createAgentBody(nil)
			},
			expectedStatus: http.StatusInternalServerError,
			errorContains:  "internal server error",
		},
		{
			name: "update returns reason when caller cannot manage agent",
			setup: func(_ *testing.T, e *TestEnvironment) (string, string, any) {
				mockLicensed(e.mockAPI)
				e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOthersAgent).Return(false)
				e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

				stored := &llm.BotConfig{
					ID: "agent-1", CreatorID: "someone-else", BotUserID: "bot-1",
					DisplayName: "Agent", Name: "their-agent", ServiceID: "svc-1",
				}
				e.agentStore.agents["agent-1"] = stored

				body := updateAgentBodyFromStored(stored, map[string]any{"displayName": "Hijack"})
				return http.MethodPut, "/agents/agent-1", body
			},
			expectedStatus: http.StatusForbidden,
			errorContains:  "not authorized",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			method, path, body := tc.setup(t, e)
			recorder := doRequest(e.api, method, path, body, testUserID)
			resp := recorder.Result()

			require.Equal(t, tc.expectedStatus, resp.StatusCode)
			require.Equal(t, "application/json; charset=utf-8", resp.Header.Get("Content-Type"),
				"agent endpoints must return a JSON error body so the UI can show an actionable message")

			var payload agentErrorResponse
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&payload),
				"error response body must be valid JSON")
			require.NotEmpty(t, payload.Error, "error message must not be empty")
			assert.Contains(t, payload.Error, tc.errorContains,
				"error message must surface the actionable cause")
		})
	}
}

func TestCreateAgentRequestJSONRoundTrip(t *testing.T) {
	req := CreateAgentRequest{
		DisplayName:           "My Agent",
		ServiceID:             "svc-1",
		CustomInstructions:    "Be brief",
		ChannelAccessLevel:    int(llm.ChannelAccessLevelAllow),
		ChannelIDs:            []string{"c1", "c2"},
		UserAccessLevel:       int(llm.UserAccessLevelBlock),
		UserIDs:               []string{"u1"},
		TeamIDs:               []string{"t1"},
		AdminUserIDs:          []string{"admin-1"},
		EnabledMCPTools:       []llm.EnabledMCPTool{{ServerOrigin: "https://x", ToolName: "t"}},
		MCPDynamicToolLoading: false,
		Model:                 "gpt-4",
		EnableVision:          true,
		ReasoningEffort:       "high",
		ThinkingBudget:        4096,
		Username:              "my-agent",
	}
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	s := string(raw)

	// Verify camelCase only — no snake_case escapees.
	assert.Contains(t, s, `"displayName"`)
	assert.Contains(t, s, `"serviceID"`)
	assert.Contains(t, s, `"channelAccessLevel"`)
	assert.Contains(t, s, `"adminUserIDs"`)
	assert.Contains(t, s, `"enabledMCPTools"`)
	assert.Contains(t, s, `"mcpDynamicToolLoading":false`)
	assert.Contains(t, s, `"reasoningEffort"`)
	assert.NotContains(t, s, `"display_name"`)
	assert.NotContains(t, s, `"service_id"`)
	assert.NotContains(t, s, `"admin_user_ids"`)
	assert.NotContains(t, s, `"enabled_tools"`)

	var decoded CreateAgentRequest
	require.NoError(t, json.Unmarshal(raw, &decoded))
	assert.Equal(t, req.DisplayName, decoded.DisplayName)
	assert.Equal(t, req.ServiceID, decoded.ServiceID)
	assert.Equal(t, req.AdminUserIDs, decoded.AdminUserIDs)
	assert.Equal(t, req.EnabledMCPTools, decoded.EnabledMCPTools)
	assert.False(t, decoded.MCPDynamicToolLoading)
	assert.True(t, decoded.EnableVision)
}

func TestBotConfigJSONRoundTrip(t *testing.T) {
	cfg := llm.BotConfig{
		ID:           "agent-1",
		Name:         "my-agent",
		DisplayName:  "My Agent",
		ServiceID:    "svc-1",
		BotUserID:    "bot-user-id",
		CreatorID:    "creator-1",
		AdminUserIDs: []string{"admin-1"},
		CreateAt:     100,
		UpdateAt:     200,
	}
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	s := string(raw)

	assert.Contains(t, s, `"botUserID":"bot-user-id"`)
	assert.Contains(t, s, `"creatorID":"creator-1"`)
	assert.Contains(t, s, `"adminUserIDs":["admin-1"]`)
	assert.Contains(t, s, `"createAt":100`)
	assert.Contains(t, s, `"updateAt":200`)
	assert.Contains(t, s, `"enabledMCPTools":null`)
	assert.Contains(t, s, `"mcpDynamicToolLoading":false`)
	assert.NotContains(t, s, `"deleteAt"`) // omitempty

	// Round-trip
	var decoded llm.BotConfig
	require.NoError(t, json.Unmarshal(raw, &decoded))
	assert.Equal(t, cfg.ID, decoded.ID)
	assert.Equal(t, cfg.BotUserID, decoded.BotUserID)
	assert.Equal(t, cfg.CreatorID, decoded.CreatorID)
	assert.Equal(t, cfg.AdminUserIDs, decoded.AdminUserIDs)
	assert.False(t, decoded.MCPDynamicToolLoading)
	assert.Nil(t, decoded.EnabledMCPTools)
}

func TestBotConfigJSONPreservesEmptyEnabledMCPTools(t *testing.T) {
	cfg := llm.BotConfig{
		ID:              "agent-1",
		Name:            "my-agent",
		DisplayName:     "My Agent",
		ServiceID:       "svc-1",
		EnabledMCPTools: []llm.EnabledMCPTool{},
	}

	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"enabledMCPTools":[]`)

	var decoded llm.BotConfig
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.NotNil(t, decoded.EnabledMCPTools)
	assert.Empty(t, decoded.EnabledMCPTools)
}

func TestBotConfigIsCreatorIsAdmin(t *testing.T) {
	cfg := llm.BotConfig{
		CreatorID:    "creator-1",
		AdminUserIDs: []string{"admin-1", "admin-2"},
	}
	assert.True(t, cfg.IsCreator("creator-1"))
	assert.False(t, cfg.IsCreator("admin-1"))
	assert.False(t, cfg.IsCreator(""))
	assert.False(t, cfg.IsCreator("other"))

	assert.True(t, cfg.IsAdmin("creator-1"))
	assert.True(t, cfg.IsAdmin("admin-1"))
	assert.True(t, cfg.IsAdmin("admin-2"))
	assert.False(t, cfg.IsAdmin("other"))
	assert.False(t, cfg.IsAdmin(""))

	// Migrated legacy bot: CreatorID == ""
	migrated := llm.BotConfig{CreatorID: "", AdminUserIDs: []string{"admin-1"}}
	assert.False(t, migrated.IsCreator(""))
	assert.False(t, migrated.IsCreator("anyone"))
	assert.True(t, migrated.IsAdmin("admin-1"))
	assert.False(t, migrated.IsAdmin(""))
}

func TestCanUserAccessAgentCreatorAdminBypass(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)
	mockLicensed(e.mockAPI)

	creatorID := model.NewId()
	adminID := model.NewId()
	randomID := model.NewId()

	e.mockAPI.On("HasPermissionTo", mock.Anything, model.PermissionManageOthersAgent).Return(false).Maybe()
	e.mockAPI.On("HasPermissionTo", mock.Anything, model.PermissionManageSystem).Return(false).Maybe()
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	// Agent that normally blocks every user, but grants access to creator + admin.
	// ServiceID is non-policy-addressable ("svc-1"), so CanUseService fails open.
	e.agentStore.agents["agent-1"] = &llm.BotConfig{
		ID:              "agent-1",
		CreatorID:       creatorID,
		AdminUserIDs:    []string{adminID},
		ServiceID:       "svc-1",
		UserAccessLevel: llm.UserAccessLevelNone,
	}

	// Creator can see it via GET /agents.
	recorder := doRequest(e.api, http.MethodGet, "/agents", nil, creatorID)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)
	var agents []*llm.BotConfig
	require.NoError(t, json.NewDecoder(recorder.Result().Body).Decode(&agents))
	require.Len(t, agents, 1)

	// Admin can see it.
	recorder = doRequest(e.api, http.MethodGet, "/agents", nil, adminID)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)
	require.NoError(t, json.NewDecoder(recorder.Result().Body).Decode(&agents))
	require.Len(t, agents, 1)

	// Random user cannot — UserAccessLevelNone blocks them.
	recorder = doRequest(e.api, http.MethodGet, "/agents", nil, randomID)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)
	require.NoError(t, json.NewDecoder(recorder.Result().Body).Decode(&agents))
	require.Empty(t, agents)
}

// TestAgentConfigChangedJSONKeys pins llm.BotConfig's JSON-tag behavior
// through the shared audit.ChangedJSONKeys helper (generic cases live in
// audit/diff_test.go).
func TestAgentConfigChangedJSONKeys(t *testing.T) {
	tests := []struct {
		name     string
		prev     *llm.BotConfig
		next     *llm.BotConfig
		expected []string
	}{
		{
			name:     "identical configs report nothing",
			prev:     &llm.BotConfig{ID: "agent-1", Name: "a", DisplayName: "A", ServiceID: "svc-1"},
			next:     &llm.BotConfig{ID: "agent-1", Name: "a", DisplayName: "A", ServiceID: "svc-1"},
			expected: []string{},
		},
		{
			name: "only differing fields are reported, sorted",
			prev: &llm.BotConfig{ID: "agent-1", Name: "a", DisplayName: "A", ServiceID: "svc-1"},
			next: &llm.BotConfig{
				ID: "agent-1", Name: "a", DisplayName: "B", ServiceID: "svc-1",
				CustomInstructions: "new prompt", Model: "gpt-5",
			},
			expected: []string{"customInstructions", "displayName", "model"},
		},
		{
			name: "clearing an omitempty field is still reported",
			prev: &llm.BotConfig{
				ID: "agent-1", Name: "a", DisplayName: "A", ServiceID: "svc-1",
				AdminUserIDs: []string{"admin-1"},
			},
			next:     &llm.BotConfig{ID: "agent-1", Name: "a", DisplayName: "A", ServiceID: "svc-1"},
			expected: []string{"adminUserIDs"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, audit.ChangedJSONKeys(tt.prev, tt.next))
		})
	}
}

func TestAuditCreateAgent(t *testing.T) {
	const plantedInstructions = "planted-custom-instructions-that-must-never-leak"

	tests := []struct {
		name           string
		setup          func(e *TestEnvironment)
		body           map[string]any
		expectedStatus int
		validateRecord func(t *testing.T, e *TestEnvironment, rec *model.AuditRecord)
	}{
		{
			name: "success records identifiers but never custom instructions",
			setup: func(e *TestEnvironment) {
				mockLicensed(e.mockAPI)
				e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
				e.mockAPI.On("CreateBot", mock.AnythingOfType("*model.Bot")).Return(&model.Bot{
					UserId:      "bot-user-id-created",
					Username:    "my-agent",
					DisplayName: "My Agent",
					Description: "User-created AI agent",
				}, nil)
			},
			body:           createAgentBody(map[string]any{"customInstructions": plantedInstructions}),
			expectedStatus: http.StatusCreated,
			validateRecord: func(t *testing.T, e *TestEnvironment, rec *model.AuditRecord) {
				assert.Equal(t, model.AuditStatusSuccess, rec.Status)
				assert.Equal(t, "my-agent", rec.EventData.Parameters[audit.KeyAgentName])
				assert.Equal(t, "svc-1", rec.EventData.Parameters["service_id"])
				assert.Equal(t, "bot-user-id-created", rec.EventData.Parameters["bot_user_id"])

				// The recorded agent ID must identify the persisted agent.
				agentID, ok := rec.EventData.Parameters[audit.KeyAgentID].(string)
				require.True(t, ok, "agent ID parameter must be present")
				require.NotEmpty(t, agentID)
				assert.Contains(t, e.agentStore.agents, agentID)

				raw, err := json.Marshal(rec)
				require.NoError(t, err)
				assert.NotContains(t, string(raw), plantedInstructions,
					"audit record must never carry custom instructions")
			},
		},
		{
			name: "invalid username records a 400 fail carrying the attempted identifiers",
			setup: func(e *TestEnvironment) {
				mockLicensed(e.mockAPI)
				e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
			},
			body:           createAgentBody(map[string]any{"username": "Not A Valid Username!"}),
			expectedStatus: http.StatusBadRequest,
			validateRecord: func(t *testing.T, _ *TestEnvironment, rec *model.AuditRecord) {
				assert.Equal(t, model.AuditStatusFail, rec.Status)
				assert.Equal(t, http.StatusBadRequest, rec.Error.Code)
				// The failed write attempt is the forensically interesting
				// record: it must identify what was attempted.
				assert.Equal(t, "Not A Valid Username!", rec.EventData.Parameters[audit.KeyAgentName])
				assert.Equal(t, "svc-1", rec.EventData.Parameters["service_id"])
			},
		},
		{
			name: "permission denial records a 403 fail without request details",
			setup: func(e *TestEnvironment) {
				mockLicensed(e.mockAPI)
				e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(false)
				e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(false)
			},
			body:           createAgentBody(nil),
			expectedStatus: http.StatusForbidden,
			validateRecord: func(t *testing.T, _ *TestEnvironment, rec *model.AuditRecord) {
				assert.Equal(t, model.AuditStatusFail, rec.Status)
				assert.Equal(t, http.StatusForbidden, rec.Error.Code)
				// The deny happens before the body is bound, so no request
				// details are available to record.
				assert.NotContains(t, rec.EventData.Parameters, audit.KeyAgentName)
				assert.NotContains(t, rec.EventData.Parameters, "service_id")
			},
		},
		{
			name: "free-tier quota denial records a 403 fail without request details",
			setup: func(e *TestEnvironment) {
				mockUnlicensed(e.mockAPI)
				e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true)
				e.agentStore.agents["existing"] = &llm.BotConfig{
					ID: "existing", CreatorID: "someone-else", Name: "existing", DisplayName: "Existing", ServiceID: "svc-1",
				}
			},
			body:           createAgentBody(nil),
			expectedStatus: http.StatusForbidden,
			validateRecord: func(t *testing.T, _ *TestEnvironment, rec *model.AuditRecord) {
				assert.Equal(t, model.AuditStatusFail, rec.Status)
				assert.Equal(t, http.StatusForbidden, rec.Error.Code)
				assert.NotContains(t, rec.EventData.Parameters, audit.KeyAgentName)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			tt.setup(e)
			records := e.CaptureAuditRecords()

			recorder := doRequest(e.api, http.MethodPost, "/agents", tt.body, testUserID)
			require.Equal(t, tt.expectedStatus, recorder.Result().StatusCode)

			require.Len(t, *records, 1, "exactly one audit record must be emitted")
			rec := (*records)[0]
			assert.Equal(t, AuditEventCreateAgent, rec.EventName)
			assert.Equal(t, testUserID, rec.Actor.UserId)
			tt.validateRecord(t, e, rec)
		})
	}
}

func TestAuditUpdateAgent(t *testing.T) {
	const plantedInstructions = "planted-updated-instructions-that-must-never-leak"

	storedAgent := func() *llm.BotConfig {
		return &llm.BotConfig{
			ID: "agent-1", CreatorID: testUserID, BotUserID: "bot-1",
			DisplayName: "Original", Name: "my-agent", ServiceID: "svc-1",
		}
	}

	tests := []struct {
		name           string
		setup          func(e *TestEnvironment) (body map[string]any)
		expectedStatus int
		validateRecord func(t *testing.T, rec *model.AuditRecord)
	}{
		{
			name: "success records exactly the changed field names, never values",
			setup: func(e *TestEnvironment) map[string]any {
				mockLicensed(e.mockAPI)
				stored := storedAgent()
				e.agentStore.agents["agent-1"] = stored
				e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).Return(&model.Bot{}, nil).Maybe()
				return updateAgentBodyFromStored(stored, map[string]any{
					"displayName":        "Renamed",
					"customInstructions": plantedInstructions,
				})
			},
			expectedStatus: http.StatusOK,
			validateRecord: func(t *testing.T, rec *model.AuditRecord) {
				assert.Equal(t, model.AuditStatusSuccess, rec.Status)
				assert.Equal(t, "agent-1", rec.EventData.Parameters[audit.KeyAgentID])
				assert.Equal(t, "my-agent", rec.EventData.Parameters[audit.KeyAgentName])
				assert.Equal(t, []string{"customInstructions", "displayName"},
					rec.EventData.Parameters["changed_fields"])

				raw, err := json.Marshal(rec)
				require.NoError(t, err)
				assert.NotContains(t, string(raw), plantedInstructions,
					"audit record must never carry custom instructions")
			},
		},
		{
			name: "slice-field change appears in changed_fields",
			setup: func(e *TestEnvironment) map[string]any {
				mockLicensed(e.mockAPI)
				stored := storedAgent()
				stored.ChannelAccessLevel = llm.ChannelAccessLevelAllow
				stored.ChannelIDs = []string{"chan-original-1234567890ab"}
				e.agentStore.agents["agent-1"] = stored
				e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).Return(&model.Bot{}, nil).Maybe()
				// Pins the shallow-copy invariant behind the diff: a
				// slice-typed field replaced by the update request must be
				// reported, which breaks if the apply ever mutates the
				// stored slice in place instead of replacing it.
				return updateAgentBodyFromStored(stored, map[string]any{
					"channelIDs": []string{"chan-changed-1234567890ab"},
				})
			},
			expectedStatus: http.StatusOK,
			validateRecord: func(t *testing.T, rec *model.AuditRecord) {
				assert.Equal(t, model.AuditStatusSuccess, rec.Status)
				assert.Equal(t, []string{"channelIDs"}, rec.EventData.Parameters["changed_fields"])
			},
		},
		{
			name: "rename records the previous and new agent names",
			setup: func(e *TestEnvironment) map[string]any {
				mockLicensed(e.mockAPI)
				stored := storedAgent()
				e.agentStore.agents["agent-1"] = stored
				e.mockAPI.On("GetUserByUsername", "renamed-agent").Return(nil, model.NewAppError("GetUserByUsername", "app.user.missing", nil, "", http.StatusNotFound))
				e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).Return(&model.Bot{}, nil)
				return updateAgentBodyFromStored(stored, map[string]any{
					"username":           "renamed-agent",
					"customInstructions": plantedInstructions,
				})
			},
			expectedStatus: http.StatusOK,
			validateRecord: func(t *testing.T, rec *model.AuditRecord) {
				assert.Equal(t, model.AuditStatusSuccess, rec.Status)
				assert.Equal(t, "my-agent", rec.EventData.Parameters[audit.KeyAgentName])
				assert.Equal(t, "renamed-agent", rec.EventData.Parameters["new_agent_name"])
				assert.Equal(t, []string{"customInstructions", "name"}, rec.EventData.Parameters["changed_fields"])

				raw, err := json.Marshal(rec)
				require.NoError(t, err)
				assert.NotContains(t, string(raw), plantedInstructions,
					"audit record must never carry custom instructions")
			},
		},
		{
			name: "nonexistent agent records a 404 fail carrying the agent ID",
			setup: func(e *TestEnvironment) map[string]any {
				mockLicensed(e.mockAPI)
				return updateAgentBodyFromStored(storedAgent(), nil)
			},
			expectedStatus: http.StatusNotFound,
			validateRecord: func(t *testing.T, rec *model.AuditRecord) {
				assert.Equal(t, model.AuditStatusFail, rec.Status)
				assert.Equal(t, http.StatusNotFound, rec.Error.Code)
				assert.Equal(t, "agent-1", rec.EventData.Parameters[audit.KeyAgentID])
				assert.NotContains(t, rec.EventData.Parameters, audit.KeyAgentName)
				assert.NotContains(t, rec.EventData.Parameters, "changed_fields")
			},
		},
		{
			name: "non-owner records a 403 fail carrying the agent identifiers",
			setup: func(e *TestEnvironment) map[string]any {
				mockLicensed(e.mockAPI)
				e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOthersAgent).Return(false)
				stored := storedAgent()
				stored.CreatorID = "someone-else"
				e.agentStore.agents["agent-1"] = stored
				return updateAgentBodyFromStored(stored, map[string]any{"displayName": "Hijack"})
			},
			expectedStatus: http.StatusForbidden,
			validateRecord: func(t *testing.T, rec *model.AuditRecord) {
				assert.Equal(t, model.AuditStatusFail, rec.Status)
				assert.Equal(t, http.StatusForbidden, rec.Error.Code)
				assert.Equal(t, "agent-1", rec.EventData.Parameters[audit.KeyAgentID])
				assert.Equal(t, "my-agent", rec.EventData.Parameters[audit.KeyAgentName])
				assert.NotContains(t, rec.EventData.Parameters, "changed_fields")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			body := tt.setup(e)
			records := e.CaptureAuditRecords()

			recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)
			require.Equal(t, tt.expectedStatus, recorder.Result().StatusCode)

			require.Len(t, *records, 1, "exactly one audit record must be emitted")
			rec := (*records)[0]
			assert.Equal(t, AuditEventUpdateAgent, rec.EventName)
			assert.Equal(t, testUserID, rec.Actor.UserId)
			tt.validateRecord(t, rec)
		})
	}
}

func TestAuditDeleteAgent(t *testing.T) {
	tests := []struct {
		name           string
		setup          func(e *TestEnvironment)
		expectedStatus int
		validateRecord func(t *testing.T, rec *model.AuditRecord)
	}{
		{
			name: "success records the agent identifiers and bot user ID",
			setup: func(e *TestEnvironment) {
				mockLicensed(e.mockAPI)
				e.agentStore.agents["agent-1"] = &llm.BotConfig{
					ID: "agent-1", CreatorID: testUserID, BotUserID: "bot-1",
					DisplayName: "Doomed", Name: "doomed", ServiceID: "svc-1",
				}
				e.mockAPI.On("UpdateBotActive", "bot-1", false).Return(&model.Bot{}, nil).Maybe()
			},
			expectedStatus: http.StatusOK,
			validateRecord: func(t *testing.T, rec *model.AuditRecord) {
				assert.Equal(t, model.AuditStatusSuccess, rec.Status)
				assert.Equal(t, "agent-1", rec.EventData.Parameters[audit.KeyAgentID])
				assert.Equal(t, "doomed", rec.EventData.Parameters[audit.KeyAgentName])
				assert.Equal(t, "bot-1", rec.EventData.Parameters["bot_user_id"])
			},
		},
		{
			name: "nonexistent agent records a 404 fail carrying the agent ID",
			setup: func(e *TestEnvironment) {
				mockLicensed(e.mockAPI)
			},
			expectedStatus: http.StatusNotFound,
			validateRecord: func(t *testing.T, rec *model.AuditRecord) {
				assert.Equal(t, model.AuditStatusFail, rec.Status)
				assert.Equal(t, http.StatusNotFound, rec.Error.Code)
				assert.Equal(t, "agent-1", rec.EventData.Parameters[audit.KeyAgentID])
				assert.NotContains(t, rec.EventData.Parameters, audit.KeyAgentName)
				assert.NotContains(t, rec.EventData.Parameters, "bot_user_id")
			},
		},
		{
			name: "non-owner records a 403 fail identifying the targeted agent",
			setup: func(e *TestEnvironment) {
				mockLicensed(e.mockAPI)
				e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOthersAgent).Return(false)
				e.agentStore.agents["agent-1"] = &llm.BotConfig{
					ID: "agent-1", CreatorID: "someone-else", BotUserID: "bot-1",
					DisplayName: "Protected", Name: "protected", ServiceID: "svc-1",
				}
			},
			expectedStatus: http.StatusForbidden,
			validateRecord: func(t *testing.T, rec *model.AuditRecord) {
				assert.Equal(t, model.AuditStatusFail, rec.Status)
				assert.Equal(t, http.StatusForbidden, rec.Error.Code)
				// An attempted unauthorized deletion must identify its target.
				assert.Equal(t, "agent-1", rec.EventData.Parameters[audit.KeyAgentID])
				assert.Equal(t, "protected", rec.EventData.Parameters[audit.KeyAgentName])
				assert.Equal(t, "bot-1", rec.EventData.Parameters["bot_user_id"])
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			tt.setup(e)
			records := e.CaptureAuditRecords()

			recorder := doRequest(e.api, http.MethodDelete, "/agents/agent-1", nil, testUserID)
			require.Equal(t, tt.expectedStatus, recorder.Result().StatusCode)

			require.Len(t, *records, 1, "exactly one audit record must be emitted")
			rec := (*records)[0]
			assert.Equal(t, AuditEventDeleteAgent, rec.EventName)
			assert.Equal(t, testUserID, rec.Actor.UserId)
			tt.validateRecord(t, rec)
		})
	}
}

func TestAuditUploadAgentAvatar(t *testing.T) {
	const plantedImageBytes = "planted-avatar-image-bytes-that-must-never-leak"

	seedAgent := func(e *TestEnvironment) {
		e.agentStore.agents["agent-1"] = &llm.BotConfig{
			ID: "agent-1", CreatorID: testUserID, BotUserID: "bot-1",
			DisplayName: "Agent", Name: "my-agent", ServiceID: "svc-1",
		}
	}

	multipartImageBody := func(t *testing.T) (io.Reader, string) {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		fw, err := w.CreateFormFile("image", "avatar.png")
		require.NoError(t, err)
		_, err = fw.Write([]byte(plantedImageBytes))
		require.NoError(t, err)
		require.NoError(t, w.Close())
		return &buf, w.FormDataContentType()
	}

	tests := []struct {
		name           string
		setup          func(e *TestEnvironment)
		makeBody       func(t *testing.T) (io.Reader, string)
		expectedStatus int
		validateRecord func(t *testing.T, rec *model.AuditRecord)
	}{
		{
			name: "success records the agent identifiers and nothing about the image",
			setup: func(e *TestEnvironment) {
				mockLicensed(e.mockAPI)
				seedAgent(e)
				e.mockAPI.On("SetProfileImage", "bot-1", mock.AnythingOfType("[]uint8")).Return(nil)
			},
			makeBody:       multipartImageBody,
			expectedStatus: http.StatusOK,
			validateRecord: func(t *testing.T, rec *model.AuditRecord) {
				assert.Equal(t, model.AuditStatusSuccess, rec.Status)
				assert.Equal(t, "agent-1", rec.EventData.Parameters[audit.KeyAgentID])
				assert.Equal(t, "my-agent", rec.EventData.Parameters[audit.KeyAgentName])

				raw, err := json.Marshal(rec)
				require.NoError(t, err)
				assert.NotContains(t, string(raw), plantedImageBytes,
					"audit record must never carry image content")
			},
		},
		{
			name: "missing image records a 400 fail carrying the agent identifiers",
			setup: func(e *TestEnvironment) {
				mockLicensed(e.mockAPI)
				seedAgent(e)
			},
			makeBody:       nil,
			expectedStatus: http.StatusBadRequest,
			validateRecord: func(t *testing.T, rec *model.AuditRecord) {
				assert.Equal(t, model.AuditStatusFail, rec.Status)
				assert.Equal(t, http.StatusBadRequest, rec.Error.Code)
				assert.Equal(t, "agent-1", rec.EventData.Parameters[audit.KeyAgentID])
				assert.Equal(t, "my-agent", rec.EventData.Parameters[audit.KeyAgentName])
			},
		},
		{
			name: "malformed multipart cannot inject raw header text into the record",
			setup: func(e *TestEnvironment) {
				mockLicensed(e.mockAPI)
				seedAgent(e)
			},
			// Go's multipart parser wraps offending input into its error
			// text (e.g. "malformed MIME header line: <raw line>"). That
			// error reaches gin's error list; the record must never carry
			// it — fail records are content-free by construction.
			makeBody: func(t *testing.T) (io.Reader, string) {
				body := "--BOUNDARY\r\n" +
					"PLANTED-INJECTED-HEADER-LINE-not-a-mime-header\r\n" +
					"\r\npayload\r\n" +
					"--BOUNDARY--\r\n"
				return strings.NewReader(body), "multipart/form-data; boundary=BOUNDARY"
			},
			expectedStatus: http.StatusBadRequest,
			validateRecord: func(t *testing.T, rec *model.AuditRecord) {
				assert.Equal(t, model.AuditStatusFail, rec.Status)
				assert.Equal(t, http.StatusBadRequest, rec.Error.Code)
				assert.Empty(t, rec.Error.Description,
					"free-form handler error text must never enter audit records")

				raw, err := json.Marshal(rec)
				require.NoError(t, err)
				assert.NotContains(t, string(raw), "PLANTED-INJECTED-HEADER-LINE",
					"multipart parse errors quoting request bytes must not reach the record")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupAgentTestEnvironment(t)
			defer e.Cleanup(t)

			tt.setup(e)
			records := e.CaptureAuditRecords()

			var body io.Reader
			var contentType string
			if tt.makeBody != nil {
				body, contentType = tt.makeBody(t)
			}
			req := httptest.NewRequest(http.MethodPost, "/agents/agent-1/avatar", body)
			if contentType != "" {
				req.Header.Set("Content-Type", contentType)
			}
			req.Header.Set("Mattermost-User-Id", testUserID)
			recorder := httptest.NewRecorder()
			e.api.ServeHTTP(&plugin.Context{}, recorder, req)
			require.Equal(t, tt.expectedStatus, recorder.Result().StatusCode)

			require.Len(t, *records, 1, "exactly one audit record must be emitted")
			rec := (*records)[0]
			assert.Equal(t, AuditEventUpdateAgentAvatar, rec.EventName)
			assert.Equal(t, testUserID, rec.Actor.UserId)
			tt.validateRecord(t, rec)
		})
	}
}

// The agent managers list in the System Console grants individual users what
// the manage_others_agent permission does: every agent's editor, including
// migrated legacy bots, and the services the editor offers. Settings access
// alone grants none of it.
func TestAgentManagersListGrantsManageOthersAgent(t *testing.T) {
	type user int
	const (
		listedManager user = iota
		settingsWriteDelegate
		plainUser
	)
	accessFor := map[user]config.SettingsAccess{
		listedManager:         {AgentManagerUserIDs: []string{testUserID}},
		settingsWriteDelegate: {ReadWriteUserIDs: []string{testUserID}},
		plainUser:             {},
	}

	type action struct {
		name      string
		creatorID string
		do        func(t *testing.T, e *TestEnvironment) int
		allowed   int
	}
	editAgent := func(t *testing.T, e *TestEnvironment) int {
		body := updateAgentBodyFromStored(e.agentStore.agents["agent-1"], map[string]any{"displayName": "Renamed by a manager"})
		recorder := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)
		if recorder.Code == http.StatusOK {
			assert.Equal(t, "Renamed by a manager", e.agentStore.agents["agent-1"].DisplayName)
		}
		return recorder.Code
	}
	actions := []action{
		{name: "edits another user's agent", creatorID: "other-user", do: editAgent, allowed: http.StatusOK},
		{name: "edits a migrated legacy bot", creatorID: "", do: editAgent, allowed: http.StatusOK},
		{name: "deletes another user's agent", creatorID: "other-user", allowed: http.StatusOK, do: func(t *testing.T, e *TestEnvironment) int {
			recorder := doRequest(e.api, http.MethodDelete, "/agents/agent-1", nil, testUserID)
			if recorder.Code == http.StatusOK {
				assert.NotZero(t, e.agentStore.agents["agent-1"].DeleteAt)
			}
			return recorder.Code
		}},
		{name: "lists services for the agent editor", creatorID: "other-user", allowed: http.StatusOK, do: func(t *testing.T, e *TestEnvironment) int {
			return doRequest(e.api, http.MethodGet, "/services", nil, testUserID).Code
		}},
		{name: "sees another user's agent as manageable", creatorID: "other-user", allowed: http.StatusOK, do: func(t *testing.T, e *TestEnvironment) int {
			recorder := doRequest(e.api, http.MethodGet, "/agents", nil, testUserID)
			require.Equal(t, http.StatusOK, recorder.Code)
			var agents []struct {
				CanManage          bool   `json:"canManage"`
				CustomInstructions string `json:"customInstructions"`
			}
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &agents))
			require.Len(t, agents, 1)
			assert.Equal(t, agents[0].CanManage, agents[0].CustomInstructions != "", "managers, and only managers, read the instructions")
			if agents[0].CanManage {
				return http.StatusOK
			}
			return http.StatusForbidden
		}},
	}

	for _, act := range actions {
		for _, who := range []user{listedManager, settingsWriteDelegate, plainUser} {
			name := map[user]string{listedManager: "agent manager", settingsWriteDelegate: "read/write settings delegate", plainUser: "plain user"}[who]
			t.Run(name+" "+act.name, func(t *testing.T) {
				e := setupAgentTestEnvironment(t)
				defer e.Cleanup(t)

				mockLicensed(e.mockAPI)
				e.mockAPI.On("HasPermissionTo", testUserID, mock.Anything).Return(false).Maybe()
				e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()
				e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).Return(&model.Bot{}, nil).Maybe()
				e.mockAPI.On("UpdateBotActive", "bot-1", false).Return(&model.Bot{}, nil).Maybe()
				e.config.settingsAccess = accessFor[who]

				e.agentStore.agents["agent-1"] = &llm.BotConfig{
					ID: "agent-1", CreatorID: act.creatorID, BotUserID: "bot-1",
					DisplayName: "Theirs", Name: "theirs", ServiceID: "svc-1",
					UserAccessLevel: llm.UserAccessLevelAll, CustomInstructions: "internal procedures",
				}

				status := act.do(t, e)
				if who == listedManager {
					assert.Equal(t, act.allowed, status)
				} else {
					assert.Equal(t, http.StatusForbidden, status)
					assert.Zero(t, e.agentStore.agents["agent-1"].DeleteAt)
					assert.Equal(t, "Theirs", e.agentStore.agents["agent-1"].DisplayName)
				}
			})
		}
	}
}
