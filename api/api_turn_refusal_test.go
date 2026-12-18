// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/llmcontext"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// TestTurnRoutesRefuseScopedRequesterWithForbidden pins that every route that
// starts or resumes a turn answers 403, as the LLM Bridge does, when an agent
// in scoped channel mode refuses a requester who cannot read the team's
// public channels, instead of failing with 500, and sends no reply as well.
func TestTurnRoutesRefuseScopedRequesterWithForbidden(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	const (
		botPostID   = "botpost45678901234567890ab"
		replyPostID = "reply345678901234567890abc"
		rootPostID  = "root12345678901234567890ab"
		convID      = "conv12345678901234567890ab"
	)
	channel := &model.Channel{Id: "chan12345678901234567890ab", TeamId: "team12345678901234567890ab", Type: model.ChannelTypeOpen}

	routes := []struct {
		name string
		path string
		body string
	}{
		{name: "regenerate", path: "/post/" + botPostID + "/regenerate"},
		{name: "tool approval", path: "/post/" + botPostID + "/tool_call", body: `{"accepted_tool_ids":["tool-use-1"]}`},
		{name: "tool result sharing", path: "/post/" + botPostID + "/tool_result", body: `{"accepted_tool_ids":["tool-use-1"]}`},
		{name: "loop-in", path: "/post/" + replyPostID + "/loop_in_agent?botUsername=scoped"},
	}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			e := SetupTestEnvironment(t)
			defer e.Cleanup(t)
			e.api.streamingService = &recordingStreamingService{}
			e.mockAPI.On("KVGet", mock.Anything).Return(nil, nil).Maybe()
			manager := mcp.NewClientManager(mcp.Config{IdleTimeoutMinutes: 30}, e.client.Log, e.client, nil, nil, http.DefaultClient, nil, mcp.RemoteMCPAlwaysAllowed)
			t.Cleanup(manager.Close)
			manager.SetScopedSessions(&scopedBridgeMinter{})
			e.api.contextBuilder = llmcontext.NewLLMContextBuilder(e.client, &testLLMContextToolProvider{}, &scopedBridgeCatalog{ClientManager: manager}, scopedBridgeConfig{channelToolCalling: true})
			convStore := e.useConversations()
			e.setupTestBot(llm.BotConfig{
				Name:                  "scoped",
				DisplayName:           "Scoped",
				UserAccessLevel:       llm.UserAccessLevelAll,
				ChannelAccessLevel:    llm.ChannelAccessLevelAll,
				UseServiceAccountAuth: true,
				ScopedChannelMode:     true,
				EnabledMCPTools:       []llm.EnabledMCPTool{{ServerOrigin: scopedBridgeOrigin, ToolName: "get_issue"}},
			})

			channelID := channel.Id
			require.NoError(t, convStore.CreateConversation(&store.Conversation{ID: convID, UserID: testUserID, BotID: testBotUserID, ChannelID: &channelID, Operation: "conversation"}))
			root := &model.Post{Id: rootPostID, UserId: testUserID, ChannelId: channel.Id, Message: "@scoped find it"}
			botPost := &model.Post{Id: botPostID, UserId: testBotUserID, ChannelId: channel.Id, RootId: rootPostID, Message: "found it", CreateAt: 2}
			botPost.AddProp(streaming.ConversationIDProp, convID)
			botPost.AddProp(streaming.RespondingToProp, rootPostID)
			reply := &model.Post{Id: replyPostID, UserId: testUserID, ChannelId: channel.Id, RootId: rootPostID, Message: "and the other one?", CreateAt: 3}
			for _, post := range []*model.Post{root, botPost, reply} {
				e.mockAPI.On("GetPost", post.Id).Return(post, nil).Maybe()
			}
			e.mockAPI.On("GetPostThread", rootPostID).Return(&model.PostList{
				Order: []string{rootPostID, botPostID, replyPostID},
				Posts: map[string]*model.Post{rootPostID: root, botPostID: botPost, replyPostID: reply},
			}, nil).Maybe()
			e.mockAPI.On("GetChannel", channel.Id).Return(channel, nil)
			e.mockAPI.On("HasPermissionToChannel", testUserID, channel.Id, model.PermissionReadChannelContent).Return(true)
			e.mockAPI.On("HasPermissionToTeam", testUserID, channel.TeamId, model.PermissionReadPublicChannel).Return(false)
			e.mockAPI.On("GetUser", testUserID).Return(&model.User{Id: testUserID, Username: "guest", Locale: "en", Roles: model.SystemGuestRoleId}, nil).Maybe()
			e.mockAPI.On("RolesGrantPermission", mock.Anything, model.PermissionJoinPublicTeams.Id).Return(true).Maybe()
			var ephemerals int
			e.mockAPI.On("SendEphemeralPost", testUserID, mock.Anything).Run(func(mock.Arguments) { ephemerals++ }).Return(&model.Post{}).Maybe()

			var body io.Reader
			if route.body != "" {
				body = strings.NewReader(route.body)
			}
			request := httptest.NewRequest(http.MethodPost, route.path, body)
			request.Header.Add("Mattermost-User-Id", testUserID)
			recorder := httptest.NewRecorder()
			e.api.ServeHTTP(&plugin.Context{}, recorder, request)

			require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
			assert.Zero(t, ephemerals, "the 403 is the refusal; no reply is sent as well")
		})
	}
}
