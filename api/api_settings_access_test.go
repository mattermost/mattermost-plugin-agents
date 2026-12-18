// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/embeddings"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type settingsAccessUsers struct {
	admin        string
	readWrite    string
	agentManager string
	roleManager  string // has manage_others_agent through a role
	other        string
}

// setupSettingsAccessEnv wires a config store holding stored and in-memory
// delegation lists granting users.readWrite and users.agentManager, with users.admin the only system admin.
func setupSettingsAccessEnv(t *testing.T, stored *config.Config) (*TestEnvironment, settingsAccessUsers, *testConfigStore, *testConfigUpdater) {
	t.Helper()
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	users := settingsAccessUsers{
		admin:        model.NewId(),
		readWrite:    model.NewId(),
		agentManager: model.NewId(),
		roleManager:  model.NewId(),
		other:        model.NewId(),
	}

	e := SetupTestEnvironment(t)
	e.mockAPI.On("HasPermissionTo", users.admin, model.PermissionManageSystem).Return(true).Maybe()
	e.mockAPI.On("HasPermissionTo", users.roleManager, model.PermissionManageOthersAgent).Return(true).Maybe()
	e.mockAPI.On("HasPermissionTo", mock.Anything, mock.Anything).Return(false).Maybe()

	access := config.SettingsAccess{
		ReadWriteUserIDs:    []string{users.readWrite},
		AgentManagerUserIDs: []string{users.agentManager},
	}
	e.config.settingsAccess = access
	if stored != nil {
		stored.SettingsAccess = &access
	}

	store := &testConfigStore{cfg: stored}
	updater := &testConfigUpdater{}
	e.api.configStore = store
	e.api.configUpdater = updater
	e.api.clusterNotifier = &testClusterNotifier{}
	return e, users, store, updater
}

func TestSettingsRoutesAuthorization(t *testing.T) {
	tests := []struct {
		name    string
		method  string
		path    string
		body    any
		allowed map[string]bool // keyed by role
	}{
		{
			name:    "read the configuration",
			method:  http.MethodGet,
			path:    "/admin/config",
			allowed: map[string]bool{"admin": true, "readWrite": true},
		},
		{
			name:    "save the configuration",
			method:  http.MethodPut,
			path:    "/admin/config",
			body:    config.Config{},
			allowed: map[string]bool{"admin": true, "readWrite": true},
		},
		{
			name:    "read the MCP tools",
			method:  http.MethodGet,
			path:    "/admin/mcp/tools",
			allowed: map[string]bool{"admin": true, "readWrite": true},
		},
		{
			name:    "clear the MCP tools cache",
			method:  http.MethodPost,
			path:    "/admin/mcp/tools/cache/clear",
			allowed: map[string]bool{"admin": true, "readWrite": true},
		},
		{
			name:    "fetch models with credentials",
			method:  http.MethodPost,
			path:    "/admin/models/fetch",
			body:    map[string]any{},
			allowed: map[string]bool{"admin": true, "readWrite": true},
		},
		{
			name:    "render an access policy in the editor",
			method:  http.MethodPost,
			path:    "/access_control/cel/visual_ast",
			body:    map[string]any{"resource_type": accesscontrol.ResourceTypeService, "expression": "true"},
			allowed: map[string]bool{"admin": true, "readWrite": true},
		},
		{
			name:    "read the delegation lists",
			method:  http.MethodGet,
			path:    "/admin/settings-access",
			allowed: map[string]bool{"admin": true},
		},
		{
			name:    "save the delegation lists",
			method:  http.MethodPut,
			path:    "/admin/settings-access",
			body:    config.SettingsAccess{},
			allowed: map[string]bool{"admin": true},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, users, _, _ := setupSettingsAccessEnv(t, &config.Config{})
			defer e.Cleanup(t)

			for role, userID := range map[string]string{
				"admin":     users.admin,
				"readWrite": users.readWrite,
				"other":     users.other,
			} {
				recorder := doRequest(e.api, tt.method, tt.path, tt.body, userID)
				if tt.allowed[role] {
					assert.NotEqual(t, http.StatusForbidden, recorder.Code, "%s should reach %s %s", role, tt.method, tt.path)
				} else {
					assert.Equal(t, http.StatusForbidden, recorder.Code, "%s must not reach %s %s", role, tt.method, tt.path)
				}
			}
		})
	}
}

func TestGetMySettingsAccess(t *testing.T) {
	e, users, _, _ := setupSettingsAccessEnv(t, &config.Config{})
	defer e.Cleanup(t)

	tests := []struct {
		name         string
		userID       string
		level        string
		manageOthers bool
	}{
		{name: "system admin", userID: users.admin, level: "write"},
		{name: "read/write delegate", userID: users.readWrite, level: "write"},
		{name: "agent manager from the list", userID: users.agentManager, level: "none", manageOthers: true},
		{name: "agent manager from a role", userID: users.roleManager, level: "none", manageOthers: true},
		{name: "anyone else", userID: users.other, level: "none"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := doRequest(e.api, http.MethodGet, "/settings/access", nil, tt.userID)
			require.Equal(t, http.StatusOK, recorder.Code)
			var got struct {
				Level              string `json:"level"`
				ManageOthersAgents bool   `json:"manageOthersAgents"`
			}
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &got))
			assert.Equal(t, tt.level, got.Level)
			assert.Equal(t, tt.manageOthers, got.ManageOthersAgents)
		})
	}
}

func configWithEverySecret() *config.Config {
	return &config.Config{
		Services: []llm.ServiceConfig{{
			ID:                    "service1",
			Name:                  "Primary",
			Type:                  llm.ServiceTypeAnthropic,
			APIKey:                "sentinel-service-api-key",
			AWSAccessKeyID:        "sentinel-aws-access-key-id",
			AWSSecretAccessKey:    "sentinel-aws-secret",
			VertexAuthCredentials: "sentinel-vertex-credentials",
			APIURL:                "https://proxyuser:sentinel-service-url-password@llm.example.com/sentinel-service-path-token/v1?api-key=sentinel-service-url-key",
		}},
		MCP: config.MCPConfig{
			Servers: []config.MCPServerConfig{{
				ID:                    "server1",
				Name:                  "Tracker",
				BaseURL:               "https://mcp.example.com/sentinel-mcp-path-token/sse?token=sentinel-mcp-url-token",
				Headers:               map[string]string{"X-Api-Key": "sentinel-mcp-header"},
				ServiceAccountHeaders: map[string]string{"Authorization": "sentinel-mcp-service-account"},
				ClientID:              "client-id",
				ClientSecret:          "sentinel-mcp-client-secret",
			}},
		},
		WebSearch: config.WebSearchConfig{
			SearXNG: config.WebSearchSearXNGConfig{BaseURL: "https://searx:sentinel-searxng-password@searx.example.com"},
			Brave:   config.WebSearchBraveConfig{APIKey: "sentinel-brave-key", APIURL: "https://brave.example.com/sentinel-brave-path-token/search"},
		},
		EmbeddingSearchConfig: embeddings.EmbeddingSearchConfig{
			EmbeddingProvider: embeddings.UpstreamConfig{
				Type:       "openai",
				Parameters: json.RawMessage(`{"apiKey":"sentinel-embedding-key","embeddingModel":"text-embedding-3-small","apiURL":"https://embed.example.com/sentinel-embedding-path-token/v1?key=sentinel-embedding-url-key","fallbacks":[{"apiKey":"sentinel-embedding-nested-key"}]}`),
			},
		},
		OpenTelemetryHeaders:  "Authorization=sentinel-otlp-header",
		OpenTelemetryEndpoint: "https://otlp:sentinel-otlp-url-password@collector.example.com:4317/sentinel-otlp-path-token",
	}
}

// maskedCredentials lists the credentials the admin config mask replaces.
// Credentials inside URLs, the AWS access key ID and nested embedding
// parameters are not part of the mask.
var maskedCredentials = []string{
	"sentinel-service-api-key",
	"sentinel-aws-secret",
	"sentinel-vertex-credentials",
	"sentinel-mcp-header",
	"sentinel-mcp-service-account",
	"sentinel-mcp-client-secret",
	"sentinel-brave-key",
	"sentinel-embedding-key",
	"sentinel-otlp-header",
}

func TestGetConfigMasksCredentials(t *testing.T) {
	tests := []struct {
		name string
		role string
	}{
		{name: "system admin", role: "admin"},
		{name: "read/write delegate", role: "readWrite"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, users, _, _ := setupSettingsAccessEnv(t, configWithEverySecret())
			defer e.Cleanup(t)
			userID := map[string]string{"admin": users.admin, "readWrite": users.readWrite}[tt.role]

			recorder := doRequest(e.api, http.MethodGet, "/admin/config", nil, userID)
			require.Equal(t, http.StatusOK, recorder.Code)
			body := recorder.Body.String()

			// Stored credentials never come back; the admin console sends the
			// mask back unchanged for the ones it does not edit.
			for _, secret := range maskedCredentials {
				assert.NotContains(t, body, secret)
			}
			assert.Contains(t, body, config.SecretPlaceholder)

			// The rest of the configuration is still there, and
			// nobody gets the delegation lists from this route.
			assert.Contains(t, body, "Primary")
			assert.Contains(t, body, "text-embedding-3-small")
			assert.Contains(t, body, "X-Api-Key")
			assert.Contains(t, body, "llm.example.com")
			assert.NotContains(t, body, "settingsAccess")
		})
	}
}

func TestSaveConfigKeepsDelegationLists(t *testing.T) {
	e, users, store, _ := setupSettingsAccessEnv(t, &config.Config{})
	defer e.Cleanup(t)

	// A read/write delegate tries to promote someone through the config save.
	body := map[string]any{
		"services": []any{},
		"bots":     []any{},
		"settingsAccess": map[string]any{
			"readWriteUserIDs":    []string{users.readWrite, users.other},
			"agentManagerUserIDs": []string{users.readWrite},
		},
	}
	recorder := doRequest(e.api, http.MethodPut, "/admin/config", body, users.readWrite)
	require.Equal(t, http.StatusOK, recorder.Code)

	require.NotNil(t, store.cfg.SettingsAccess)
	assert.Equal(t, []string{users.readWrite}, store.cfg.SettingsAccess.ReadWriteUserIDs)
	assert.Equal(t, []string{users.agentManager}, store.cfg.SettingsAccess.AgentManagerUserIDs)
	assert.NotContains(t, recorder.Body.String(), "settingsAccess")
}

// Legacy file bots are live agents, but the configuration no longer manages
// them: a save that adds or changes one would create an agent that skips the
// agent API's checks. Only an unchanged round-trip, or no bots at all, saves.
func TestSaveConfigRejectsLegacyBotChanges(t *testing.T) {
	// AdminUserIDs is omitted from JSON when empty, so its empty list comes
	// back as nil on a round trip.
	stored := []llm.BotConfig{{ID: "legacy1", Name: "legacy", ServiceID: "service1", AdminUserIDs: []string{}, ChannelIDs: []string{}}}
	planted := []llm.BotConfig{
		{ID: "legacy1", Name: "legacy", ServiceID: "service1", UseServiceAccountAuth: true},
		{ID: "planted", Name: "planted", ServiceID: "service1", UseServiceAccountAuth: true},
	}
	emptyListsAsNull := []llm.BotConfig{{ID: "legacy1", Name: "legacy", ServiceID: "service1"}}

	tests := []struct {
		name       string
		role       string
		bots       []llm.BotConfig
		wantStatus int
	}{
		{name: "a system admin cannot add or change them", role: "admin", bots: planted, wantStatus: http.StatusBadRequest},
		{name: "a read/write delegate cannot add or change them", role: "readWrite", bots: planted, wantStatus: http.StatusBadRequest},
		{name: "an unchanged round-trip saves", role: "admin", bots: stored, wantStatus: http.StatusOK},
		{name: "empty lists sent as null save", role: "admin", bots: emptyListsAsNull, wantStatus: http.StatusOK},
		{name: "omitting them keeps them", role: "readWrite", wantStatus: http.StatusOK},
		{name: "an empty list keeps them", role: "admin", bots: []llm.BotConfig{}, wantStatus: http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, users, store, _ := setupSettingsAccessEnv(t, &config.Config{
				Services: []llm.ServiceConfig{{ID: "service1", Name: "Primary", Type: llm.ServiceTypeOpenAICompatible}},
				Bots:     stored,
			})
			defer e.Cleanup(t)
			userID := map[string]string{"admin": users.admin, "readWrite": users.readWrite}[tt.role]

			body := map[string]any{"services": store.cfg.Services}
			if tt.bots != nil {
				body["bots"] = tt.bots
			}
			recorder := doRequest(e.api, http.MethodPut, "/admin/config", body, userID)
			require.Equal(t, tt.wantStatus, recorder.Code)

			require.Len(t, store.cfg.Bots, len(stored))
			for i, bot := range stored {
				assert.Equal(t, bot.ID, store.cfg.Bots[i].ID)
				assert.Equal(t, bot.UseServiceAccountAuth, store.cfg.Bots[i].UseServiceAccountAuth)
			}
		})
	}
}

func TestPutSettingsAccess(t *testing.T) {
	newReadWrite := model.NewId()
	newAgentManager := model.NewId()

	tests := []struct {
		name           string
		body           any
		expectedStatus int
		expected       *config.SettingsAccess
	}{
		{
			name: "replaces every list",
			body: config.SettingsAccess{
				ReadWriteUserIDs:    []string{newReadWrite},
				AgentManagerUserIDs: []string{newAgentManager, newReadWrite},
			},
			expectedStatus: http.StatusOK,
			expected: &config.SettingsAccess{
				ReadWriteUserIDs:    []string{newReadWrite},
				AgentManagerUserIDs: []string{newAgentManager, newReadWrite},
			},
		},
		{
			name:           "clears every list",
			body:           map[string]any{},
			expectedStatus: http.StatusOK,
			expected:       &config.SettingsAccess{ReadWriteUserIDs: []string{}, AgentManagerUserIDs: []string{}},
		},
		{
			name:           "rejects something that is not a user ID",
			body:           config.SettingsAccess{ReadWriteUserIDs: []string{"alice"}},
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "rejects an agent manager that is not a user ID",
			body:           config.SettingsAccess{AgentManagerUserIDs: []string{"alice"}},
			expectedStatus: http.StatusBadRequest,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stored := &config.Config{DefaultBotUserID: "keepme"}
			e, users, store, updater := setupSettingsAccessEnv(t, stored)
			defer e.Cleanup(t)
			before := *store.cfg.SettingsAccess

			recorder := doRequest(e.api, http.MethodPut, "/admin/settings-access", tt.body, users.admin)
			require.Equal(t, tt.expectedStatus, recorder.Code)

			if tt.expected == nil {
				assert.Equal(t, before, *store.cfg.SettingsAccess)
				assert.Zero(t, updater.callCount)
				return
			}
			assert.Equal(t, *tt.expected, *store.cfg.SettingsAccess)
			assert.Equal(t, "keepme", store.cfg.DefaultBotUserID, "the rest of the configuration is untouched")
			assert.Equal(t, 1, updater.callCount, "this node's in-memory configuration is updated")

			var got config.SettingsAccess
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &got))
			assert.Equal(t, *tt.expected, got)

			recorder = doRequest(e.api, http.MethodGet, "/admin/settings-access", nil, users.admin)
			require.Equal(t, http.StatusOK, recorder.Code)
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &got))
			assert.Equal(t, *tt.expected, got)
		})
	}
}

func TestGetSettingsAccessEncodesEmptyLists(t *testing.T) {
	e, users, store, _ := setupSettingsAccessEnv(t, &config.Config{})
	defer e.Cleanup(t)
	store.cfg.SettingsAccess = nil

	recorder := doRequest(e.api, http.MethodGet, "/admin/settings-access", nil, users.admin)
	require.Equal(t, http.StatusOK, recorder.Code)
	assert.JSONEq(t, `{"readWriteUserIDs":[],"agentManagerUserIDs":[]}`, recorder.Body.String())
}

func TestPutSettingsAccessAuditRecord(t *testing.T) {
	e, users, _, _ := setupSettingsAccessEnv(t, &config.Config{})
	defer e.Cleanup(t)
	records := e.CaptureAuditRecords()

	granted := model.NewId()
	manager := model.NewId()
	recorder := doRequest(e.api, http.MethodPut, "/admin/settings-access", config.SettingsAccess{ReadWriteUserIDs: []string{granted}, AgentManagerUserIDs: []string{manager}}, users.admin)
	require.Equal(t, http.StatusOK, recorder.Code)

	require.Len(t, *records, 1)
	rec := (*records)[0]
	assert.Equal(t, AuditEventSaveSettingsAccess, rec.EventName)
	assert.Equal(t, model.AuditStatusSuccess, rec.Status)
	assert.Equal(t, users.admin, rec.Actor.UserId)
	assert.Equal(t, []string{granted}, rec.EventData.Parameters["read_write_user_ids"])
	assert.Equal(t, []string{manager}, rec.EventData.Parameters["agent_manager_user_ids"])
}

func TestCELTestForServicePoliciesFollowsSettingsAccess(t *testing.T) {
	tests := []struct {
		name    string
		role    string
		allowed bool
	}{
		{name: "read/write delegate may test", role: "readWrite", allowed: true},
		{name: "anyone else may not", role: "other", allowed: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, users, _, _ := setupSettingsAccessEnv(t, &config.Config{})
			defer e.Cleanup(t)
			e.api.accessChecker = accesscontrol.New(accesscontrol.PassthroughClient{}, e.mockAPI, accesscontrol.NoMCPServerIDs, nil)
			userID := map[string]string{"readWrite": users.readWrite, "other": users.other}[tt.role]

			if tt.allowed {
				// Delegates must match the expression themselves, as other
				// non-admin policy authors do.
				e.mockAPI.On("GetUser", userID).Return(&model.User{Id: userID, Username: "delegate"}, nil).Maybe()
				e.mockAPI.On("QueryUsersForAccessControlExpression", userID, accesscontrol.ResourceTypeService, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return(&model.AccessControlPolicyTestResponse{Users: []*model.User{{Id: userID}}, Total: 1}, nil).Maybe()
			}

			body := map[string]any{
				"resource_type": accesscontrol.ResourceTypeService,
				"expression":    `user.attributes.team == "eng"`,
			}
			recorder := doRequest(e.api, http.MethodPost, "/access_control/cel/test", body, userID)
			if tt.allowed {
				assert.Equal(t, http.StatusOK, recorder.Code)
			} else {
				assert.Equal(t, http.StatusForbidden, recorder.Code)
			}
		})
	}
}
