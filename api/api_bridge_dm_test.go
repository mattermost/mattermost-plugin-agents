// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/public/bridgeclient"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func setupBridgeDMTestEnv(t *testing.T) (*TestEnvironment, *mockConvServiceStore, *bots.Bot) {
	t.Helper()
	e := SetupTestEnvironment(t)
	t.Cleanup(func() { e.Cleanup(t) })

	convStore := e.useConversations()
	e.api.mmClient = mmapi.NewClient(e.client)

	bot := bots.NewBot(
		llm.BotConfig{
			ID:                    "bot1",
			Name:                  "ai",
			DisplayName:           "AI Assistant",
			AutoEnableNewMCPTools: true,
		},
		llm.ServiceConfig{ID: "svc1", DefaultModel: "gpt-4", Type: llm.ServiceTypeOpenAI},
		&model.Bot{UserId: "bot1userid1234567890123456", Username: "ai", DisplayName: "AI Assistant"},
		&FakeLLM{Response: "Assistant reply"},
	)
	e.bots.SetBotsForTesting([]*bots.Bot{bot})

	e.mockAPI.On("LogDebug", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	e.mockAPI.On("LogDebug", mock.Anything, mock.Anything, mock.Anything).Maybe()
	e.mockAPI.On("LogDebug", mock.Anything).Maybe()
	e.mockAPI.On("LogWarn", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	e.mockAPI.On("LogWarn", mock.Anything, mock.Anything, mock.Anything).Maybe()
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything).Maybe()
	e.mockAPI.On("LogError", mock.Anything).Maybe()

	return e, convStore, bot
}

func TestHandleBridgeCreateDMThread(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	const (
		weavePluginID = "com.mattermost.weave"
		otherPluginID = "com.mattermost.other"
		userID        = "user1id1234567890123456789"
		dmChannelID   = "dmchanid123456789012345678"
		rootPostID    = "rootpostid1234567890123456"
	)

	t.Run("rejects missing Mattermost-Plugin-ID header", func(t *testing.T) {
		e, _, bot := setupBridgeDMTestEnv(t)
		body, _ := json.Marshal(bridgeCreateDMThreadRequest{
			UserID:  userID,
			BotID:   bot.GetMMBot().UserId,
			Message: "hello",
		})
		req := httptest.NewRequest(http.MethodPost, "/bridge/dm/threads", bytes.NewReader(body))
		resp := serveAndReturn(e, req)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	})

	t.Run("rejects mismatched context.plugin_id", func(t *testing.T) {
		e, _, bot := setupBridgeDMTestEnv(t)
		body, _ := json.Marshal(bridgeCreateDMThreadRequest{
			UserID:  userID,
			BotID:   bot.GetMMBot().UserId,
			Message: "hello",
			Context: &llm.EmbedContext{
				PluginID:     otherPluginID,
				ResourceType: "automation_draft",
				ResourceID:   "drf_123",
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/bridge/dm/threads", bytes.NewReader(body))
		req.Header.Set("Mattermost-Plugin-ID", weavePluginID)
		resp := serveAndReturn(e, req)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	})

	t.Run("rejects invalid context fields", func(t *testing.T) {
		e, _, bot := setupBridgeDMTestEnv(t)
		cases := []struct {
			name string
			ctx  *llm.EmbedContext
		}{
			{
				name: "bad resource_type",
				ctx:  &llm.EmbedContext{PluginID: weavePluginID, ResourceType: "BadType!", ResourceID: "drf_1"},
			},
			{
				name: "bad resource_id",
				ctx:  &llm.EmbedContext{PluginID: weavePluginID, ResourceType: "automation_draft", ResourceID: "bad/id"},
			},
			{
				name: "label too long",
				ctx:  &llm.EmbedContext{PluginID: weavePluginID, ResourceType: "automation_draft", ResourceID: "drf_1", Label: strings.Repeat("a", 101)},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				body, _ := json.Marshal(bridgeCreateDMThreadRequest{
					UserID:  userID,
					BotID:   bot.GetMMBot().UserId,
					Message: "hello",
					Context: tc.ctx,
				})
				req := httptest.NewRequest(http.MethodPost, "/bridge/dm/threads", bytes.NewReader(body))
				req.Header.Set("Mattermost-Plugin-ID", weavePluginID)
				resp := serveAndReturn(e, req)
				resp.Body.Close()
				assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
			})
		}
	})

	t.Run("rejects missing required fields and unknown bot", func(t *testing.T) {
		e, _, bot := setupBridgeDMTestEnv(t)

		cases := []struct {
			name string
			body string
		}{
			{name: "missing user_id", body: `{"user_id":"","bot_id":"b","message":"hi"}`},
			{name: "missing bot_id", body: `{"user_id":"u1","bot_id":"","message":"hi"}`},
			{name: "missing message", body: `{"user_id":"u1","bot_id":"` + bot.GetMMBot().UserId + `","message":"   "}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/bridge/dm/threads", bytes.NewReader([]byte(tc.body)))
				req.Header.Set("Mattermost-Plugin-ID", weavePluginID)
				resp := serveAndReturn(e, req)
				resp.Body.Close()
				assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
			})
		}

		req2 := httptest.NewRequest(http.MethodPost, "/bridge/dm/threads", bytes.NewReader([]byte(`{"user_id":"u1","bot_id":"missing","message":"hi"}`)))
		req2.Header.Set("Mattermost-Plugin-ID", weavePluginID)
		resp2 := serveAndReturn(e, req2)
		resp2.Body.Close()
		assert.Equal(t, http.StatusNotFound, resp2.StatusCode)
	})

	t.Run("returns 403 when user is restricted from using bot", func(t *testing.T) {
		e, _, _ := setupBridgeDMTestEnv(t)

		restrictedBot := bots.NewBot(
			llm.BotConfig{
				ID:              "restricted",
				Name:            "restricted",
				DisplayName:     "Restricted",
				UserAccessLevel: llm.UserAccessLevelNone,
			},
			llm.ServiceConfig{ID: "svc1", DefaultModel: "gpt-4", Type: llm.ServiceTypeOpenAI},
			&model.Bot{UserId: "restrictedbot1234567890123", Username: "restricted", DisplayName: "Restricted"},
			&FakeLLM{Response: "nope"},
		)
		e.bots.SetBotsForTesting([]*bots.Bot{restrictedBot})
		e.mockAPI.On("GetUser", userID).Return(&model.User{Id: userID, Username: "alice", Locale: "en"}, (*model.AppError)(nil))

		body, _ := json.Marshal(bridgeCreateDMThreadRequest{
			UserID:  userID,
			BotID:   restrictedBot.GetMMBot().UserId,
			Message: "hello",
		})
		req := httptest.NewRequest(http.MethodPost, "/bridge/dm/threads", bytes.NewReader(body))
		req.Header.Set("Mattermost-Plugin-ID", weavePluginID)
		resp := serveAndReturn(e, req)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	})

	t.Run("creates DM thread with context and optional title and returns 201", func(t *testing.T) {
		e, _, bot := setupBridgeDMTestEnv(t)
		records := e.CaptureAuditRecords()

		var createdRootPost *model.Post
		e.mockAPI.On("GetUser", userID).Return(&model.User{Id: userID, Username: "alice", Locale: "en"}, (*model.AppError)(nil))
		e.mockAPI.On("GetDirectChannel", userID, bot.GetMMBot().UserId).Return(&model.Channel{
			Id:   dmChannelID,
			Type: model.ChannelTypeDirect,
			Name: model.GetDMNameFromIds(userID, bot.GetMMBot().UserId),
		}, (*model.AppError)(nil))
		e.mockAPI.On("CreatePost", mock.AnythingOfType("*model.Post")).Return(func(p *model.Post) *model.Post {
			cp := p.Clone()
			if cp.Id == "" {
				if cp.RootId == "" {
					cp.Id = rootPostID
					createdRootPost = cp.Clone()
				} else {
					cp.Id = model.NewId()
				}
			}
			cp.ChannelId = dmChannelID
			return cp
		}, (*model.AppError)(nil))
		e.mockAPI.On("UpdatePost", mock.AnythingOfType("*model.Post")).Return(func(p *model.Post) *model.Post {
			return p
		}, (*model.AppError)(nil)).Maybe()
		e.mockAPI.On("PublishWebSocketEvent", mock.Anything, mock.Anything, mock.Anything).Maybe()
		e.mockAPI.On("KVGet", mock.Anything).Return(nil, (*model.AppError)(nil)).Maybe()
		e.mockAPI.On("KVDelete", mock.Anything).Return((*model.AppError)(nil)).Maybe()

		body, _ := json.Marshal(bridgeCreateDMThreadRequest{
			UserID:  userID,
			BotID:   bot.GetMMBot().UserId,
			Message: "React with an emoji when a message contains a keyword.",
			Title:   "Weave: Untitled draft",
			Context: &llm.EmbedContext{
				PluginID:     weavePluginID,
				ResourceType: "automation_draft",
				ResourceID:   "drf_123",
				Label:        "Keyword reaction",
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/bridge/dm/threads", bytes.NewReader(body))
		req.Header.Set("Mattermost-Plugin-ID", weavePluginID)
		resp := serveAndReturn(e, req)
		defer resp.Body.Close()

		require.Equal(t, http.StatusCreated, resp.StatusCode)
		var out map[string]any
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
		assert.Equal(t, dmChannelID, out["channel_id"])
		assert.Equal(t, rootPostID, out["root_post_id"])
		assert.NotContains(t, out, "conversation_id")

		require.NotNil(t, createdRootPost)
		rawProp := createdRootPost.GetProp(conversations.EmbedContextProp)
		require.NotNil(t, rawProp)
		propMap, ok := rawProp.(map[string]any)
		require.True(t, ok)
		assert.Equal(t, weavePluginID, propMap["plugin_id"])
		assert.Equal(t, "automation_draft", propMap["resource_type"])
		assert.Equal(t, "drf_123", propMap["resource_id"])
		assert.Equal(t, "Keyword reaction", propMap["label"])

		require.Len(t, *records, 1)
		assert.Equal(t, AuditEventBridgeCreateDMThread, (*records)[0].EventName)
		assert.Equal(t, weavePluginID, (*records)[0].EventData.Parameters[audit.KeyCallerPluginID])
	})

	t.Run("allows creating DM thread without context", func(t *testing.T) {
		e, _, bot := setupBridgeDMTestEnv(t)

		e.mockAPI.On("GetUser", userID).Return(&model.User{Id: userID, Username: "alice", Locale: "en"}, (*model.AppError)(nil))
		e.mockAPI.On("GetDirectChannel", userID, bot.GetMMBot().UserId).Return(&model.Channel{
			Id:   dmChannelID,
			Type: model.ChannelTypeDirect,
			Name: model.GetDMNameFromIds(userID, bot.GetMMBot().UserId),
		}, (*model.AppError)(nil))
		e.mockAPI.On("CreatePost", mock.AnythingOfType("*model.Post")).Return(func(p *model.Post) *model.Post {
			cp := p.Clone()
			if cp.Id == "" {
				cp.Id = rootPostID
			}
			cp.ChannelId = dmChannelID
			return cp
		}, (*model.AppError)(nil))
		e.mockAPI.On("UpdatePost", mock.AnythingOfType("*model.Post")).Return(func(p *model.Post) *model.Post {
			return p
		}, (*model.AppError)(nil)).Maybe()
		e.mockAPI.On("PublishWebSocketEvent", mock.Anything, mock.Anything, mock.Anything).Maybe()
		e.mockAPI.On("KVGet", mock.Anything).Return(nil, (*model.AppError)(nil)).Maybe()
		e.mockAPI.On("KVDelete", mock.Anything).Return((*model.AppError)(nil)).Maybe()

		body, _ := json.Marshal(bridgeCreateDMThreadRequest{
			UserID:  userID,
			BotID:   bot.GetMMBot().UserId,
			Message: "Start a plain DM thread.",
		})
		req := httptest.NewRequest(http.MethodPost, "/bridge/dm/threads", bytes.NewReader(body))
		req.Header.Set("Mattermost-Plugin-ID", weavePluginID)
		resp := serveAndReturn(e, req)
		defer resp.Body.Close()

		require.Equal(t, http.StatusCreated, resp.StatusCode)
	})
}

func TestSupportsPluginMCPFieldOnBotsAndBridgeAgents(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	e := SetupTestEnvironment(t)
	defer e.Cleanup(t)

	standardBot := bots.NewBot(
		llm.BotConfig{ID: "std", Name: "standard", DisplayName: "Standard"},
		llm.ServiceConfig{ID: "s1", Type: llm.ServiceTypeOpenAI},
		&model.Bot{UserId: "stdbotid123456789012345678", Username: "standard", DisplayName: "Standard"},
		nil,
	)
	saBot := bots.NewBot(
		llm.BotConfig{ID: "sa", Name: "service_acct", DisplayName: "Service Account", UseServiceAccountAuth: true},
		llm.ServiceConfig{ID: "s1", Type: llm.ServiceTypeOpenAI},
		&model.Bot{UserId: "sabotid1234567890123456789", Username: "service_acct", DisplayName: "Service Account"},
		nil,
	)
	scopedBot := bots.NewBot(
		llm.BotConfig{ID: "scoped", Name: "scoped", DisplayName: "Scoped", ScopedChannelMode: true},
		llm.ServiceConfig{ID: "s1", Type: llm.ServiceTypeOpenAI},
		&model.Bot{UserId: "scopedbot12345678901234567", Username: "scoped", DisplayName: "Scoped"},
		nil,
	)
	noToolsBot := bots.NewBot(
		llm.BotConfig{ID: "notools", Name: "no_tools", DisplayName: "No Tools", DisableTools: true},
		llm.ServiceConfig{ID: "s1", Type: llm.ServiceTypeOpenAI},
		&model.Bot{UserId: "notoolsbot1234567890123456", Username: "no_tools", DisplayName: "No Tools"},
		nil,
	)
	e.bots.SetBotsForTesting([]*bots.Bot{standardBot, saBot, scopedBot, noToolsBot})
	e.mockAPI.On("GetChannelByName", "", mock.AnythingOfType("string"), false).Return(nil, &model.AppError{})
	e.mockAPI.On("LogError", mock.Anything).Maybe()

	// Check GET /ai_bots
	req := httptest.NewRequest(http.MethodGet, "/ai_bots", nil)
	req.Header.Set("Mattermost-User-ID", "user1id1234567890123456789")
	rec := httptest.NewRecorder()
	e.api.ServeHTTP(&plugin.Context{}, rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var botsResp AIBotsResponse
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&botsResp))
	aiByName := make(map[string]AIBotInfo, len(botsResp.Bots))
	for _, b := range botsResp.Bots {
		aiByName[b.Username] = b
	}
	assert.True(t, aiByName["standard"].SupportsPluginMCP)
	assert.False(t, aiByName["service_acct"].SupportsPluginMCP)
	assert.False(t, aiByName["scoped"].SupportsPluginMCP)
	assert.False(t, aiByName["no_tools"].SupportsPluginMCP)

	// Check GET /bridge/v1/agents
	bridgeReq := httptest.NewRequest(http.MethodGet, "/bridge/v1/agents", nil)
	bridgeReq.Header.Set("Mattermost-Plugin-ID", "com.mattermost.weave")
	bridgeRec := httptest.NewRecorder()
	e.api.ServeHTTP(&plugin.Context{}, bridgeRec, bridgeReq)
	require.Equal(t, http.StatusOK, bridgeRec.Code)

	var agentsResp bridgeclient.AgentsResponse
	require.NoError(t, json.NewDecoder(bridgeRec.Body).Decode(&agentsResp))
	bridgeByName := make(map[string]bridgeclient.BridgeAgentInfo, len(agentsResp.Agents))
	for _, ag := range agentsResp.Agents {
		bridgeByName[ag.Username] = ag
	}
	assert.True(t, bridgeByName["standard"].SupportsPluginMCP)
	assert.False(t, bridgeByName["service_acct"].SupportsPluginMCP)
	assert.False(t, bridgeByName["scoped"].SupportsPluginMCP)
	assert.False(t, bridgeByName["no_tools"].SupportsPluginMCP)
}
