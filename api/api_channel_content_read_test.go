// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/files"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/llmcontext"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost-plugin-agents/v2/public/bridgeclient"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
)

// TestRoutesRequireChannelContentPermission verifies through production route
// wiring that every channel-reading endpoint rejects a non-member delegated
// admin holding read_channel + read_public_channel without read_channel_content
// on a private channel, and allows a member holding read_channel_content.
// The full decision matrix (channel types, team read_public_channel, compliance
// mode, lookup errors) is covered in mmapi/channel_access_test.go.
func TestRoutesRequireChannelContentPermission(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	mockPrivateChannel := func(e *TestEnvironment, userID string, channel *model.Channel, readContent bool) {
		e.mockAPI.On("GetChannel", channel.Id).Return(channel, nil).Maybe()
		e.mockAPI.On("HasPermissionToChannel", userID, channel.Id, model.PermissionReadChannel).Return(true).Maybe()
		e.mockAPI.On("HasPermissionToChannel", userID, channel.Id, model.PermissionReadChannelContent).Return(readContent).Maybe()
		e.mockAPI.On("HasPermissionToTeam", userID, channel.TeamId, model.PermissionReadPublicChannel).Return(true).Maybe()
	}

	mockClientPrivateChannel := func(m *mocks.MockClient, userID string, channel *model.Channel, readContent bool) {
		m.EXPECT().GetChannel(channel.Id).Return(channel, nil).Maybe()
		m.EXPECT().HasPermissionToChannel(userID, channel.Id, model.PermissionReadChannel).Return(true).Maybe()
		m.EXPECT().HasPermissionToChannel(userID, channel.Id, model.PermissionReadChannelContent).Return(readContent).Maybe()
		m.EXPECT().HasPermissionToTeam(userID, channel.TeamId, model.PermissionReadPublicChannel).Return(true).Maybe()
	}

	routes := []struct {
		name         string
		run          func(t *testing.T, readContent bool) (status int, body string)
		wantAllowed  int
		wantDenied   int
		secretInBody string
	}{
		{
			name:         "POST /files/content",
			wantAllowed:  http.StatusOK,
			wantDenied:   http.StatusForbidden,
			secretInBody: "channel file contents",
			run: func(t *testing.T, readContent bool) (int, string) {
				e := SetupTestEnvironment(t)
				defer e.Cleanup(t)

				userID, sessionID := model.NewId(), model.NewId()
				channel := &model.Channel{Id: model.NewId(), TeamId: model.NewId(), Type: model.ChannelTypePrivate}
				fileID := model.NewId()

				m := mocks.NewMockClient(t)
				m.EXPECT().HasPermissionToFileAction(sessionID, fileID, model.AccessControlPolicyActionDownloadFileAttachment).Return(true).Maybe()
				m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
					Id: fileID, ChannelId: channel.Id, Name: "notes.txt", MimeType: "text/plain", Content: "channel file contents",
				}, nil)
				mockClientPrivateChannel(m, userID, channel, readContent)
				e.api.fileService = files.New(m)

				payload, err := json.Marshal(RawFileContentRequest{FileID: fileID})
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, "/files/content", bytes.NewReader(payload))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Mattermost-User-Id", userID)
				rec := httptest.NewRecorder()
				e.api.ServeHTTP(&plugin.Context{SessionId: sessionID}, rec, req)
				return rec.Code, rec.Body.String()
			},
		},
		{
			name:        "GET /channel/:channelid/autoreply",
			wantAllowed: http.StatusOK,
			wantDenied:  http.StatusForbidden,
			run: func(t *testing.T, readContent bool) (int, string) {
				e := SetupTestEnvironment(t)
				defer e.Cleanup(t)
				channel := &model.Channel{Id: model.NewId(), TeamId: model.NewId(), Type: model.ChannelTypePrivate}
				mockPrivateChannel(e, testUserID, channel, readContent)

				req := httptest.NewRequest(http.MethodGet, "/channel/"+channel.Id+"/autoreply", nil)
				req.Header.Set("Mattermost-User-Id", testUserID)
				rec := httptest.NewRecorder()
				e.api.ServeHTTP(&plugin.Context{}, rec, req)
				return rec.Code, rec.Body.String()
			},
		},
		{
			name:        "POST /channel/:channelid/analyze",
			wantAllowed: http.StatusBadRequest,
			wantDenied:  http.StatusForbidden,
			run: func(t *testing.T, readContent bool) (int, string) {
				e := SetupTestEnvironment(t)
				defer e.Cleanup(t)
				e.setupTestBot(llm.BotConfig{Name: "permtest", ChannelAccessLevel: llm.ChannelAccessLevelAll, UserAccessLevel: llm.UserAccessLevelAll})
				channel := &model.Channel{Id: model.NewId(), TeamId: model.NewId(), Type: model.ChannelTypePrivate}
				mockPrivateChannel(e, testUserID, channel, readContent)

				req := httptest.NewRequest(http.MethodPost, "/channel/"+channel.Id+"/analyze", nil)
				req.Header.Set("Mattermost-User-Id", testUserID)
				rec := httptest.NewRecorder()
				e.api.ServeHTTP(&plugin.Context{}, rec, req)
				return rec.Code, rec.Body.String()
			},
		},
		{
			name:        "POST /post/:postid/react",
			wantAllowed: http.StatusBadRequest,
			wantDenied:  http.StatusForbidden,
			run: func(t *testing.T, readContent bool) (int, string) {
				e := SetupTestEnvironment(t)
				defer e.Cleanup(t)
				e.setupTestBot(llm.BotConfig{Name: "permtest", ChannelAccessLevel: llm.ChannelAccessLevelAll, UserAccessLevel: llm.UserAccessLevelAll})
				channel := &model.Channel{Id: model.NewId(), TeamId: model.NewId(), Type: model.ChannelTypePrivate}
				e.mockAPI.On("GetPost", "postid").Return(&model.Post{Id: "postid", UserId: testBotUserID, ChannelId: channel.Id}, nil)
				mockPrivateChannel(e, testUserID, channel, readContent)

				req := httptest.NewRequest(http.MethodPost, "/post/postid/react", strings.NewReader("{}"))
				req.Header.Set("Mattermost-User-Id", testUserID)
				rec := httptest.NewRecorder()
				e.api.ServeHTTP(&plugin.Context{}, rec, req)
				return rec.Code, rec.Body.String()
			},
		},
		{
			name:        "POST /post/:postid/wait/cancel",
			wantAllowed: http.StatusConflict,
			wantDenied:  http.StatusForbidden,
			run: func(t *testing.T, readContent bool) (int, string) {
				e := SetupTestEnvironment(t)
				defer e.Cleanup(t)
				e.setupTestBot(llm.BotConfig{Name: "permtest", ChannelAccessLevel: llm.ChannelAccessLevelAll, UserAccessLevel: llm.UserAccessLevelAll})
				e.useConversations()
				e.api.conversationsService.SetWakeScheduler(&stubWakeScheduler{}, nil)
				e.mockAPI.On("KVGet", "wait_thread_postid_"+testBotUserID).Return(nil, nil).Maybe()
				channel := &model.Channel{Id: model.NewId(), TeamId: model.NewId(), Type: model.ChannelTypePrivate}
				e.mockAPI.On("GetPost", "postid").Return(&model.Post{Id: "postid", UserId: testBotUserID, ChannelId: channel.Id}, nil)
				mockPrivateChannel(e, testUserID, channel, readContent)

				req := httptest.NewRequest(http.MethodPost, "/post/postid/wait/cancel", nil)
				req.Header.Set("Mattermost-User-Id", testUserID)
				rec := httptest.NewRecorder()
				e.api.ServeHTTP(&plugin.Context{}, rec, req)
				return rec.Code, rec.Body.String()
			},
		},
		{
			name:        "GET /conversations/:conversationid",
			wantAllowed: http.StatusOK,
			wantDenied:  http.StatusForbidden,
			run: func(t *testing.T, readContent bool) (int, string) {
				e := SetupTestEnvironment(t)
				defer e.Cleanup(t)
				channel := &model.Channel{Id: model.NewId(), TeamId: model.NewId(), Type: model.ChannelTypePrivate}
				convID := model.NewId()
				e.conversationStore.conversations[convID] = &store.Conversation{
					ID: convID, UserID: testUserID, BotID: testBotUserID, ChannelID: &channel.Id, Operation: "conversation",
				}
				mockPrivateChannel(e, testOtherUserID, channel, readContent)

				req := httptest.NewRequest(http.MethodGet, "/conversations/"+convID, nil)
				req.Header.Set("Mattermost-User-Id", testOtherUserID)
				rec := httptest.NewRecorder()
				e.api.ServeHTTP(&plugin.Context{}, rec, req)
				return rec.Code, rec.Body.String()
			},
		},
		{
			name:        "GET /conversations/:conversationid/context",
			wantAllowed: http.StatusOK,
			wantDenied:  http.StatusForbidden,
			run: func(t *testing.T, readContent bool) (int, string) {
				e := SetupTestEnvironment(t)
				defer e.Cleanup(t)
				channel := &model.Channel{Id: model.NewId(), TeamId: model.NewId(), Type: model.ChannelTypePrivate}
				convID := model.NewId()
				e.conversationStore.conversations[convID] = &store.Conversation{
					ID: convID, UserID: testUserID, BotID: testBotUserID, ChannelID: &channel.Id, Operation: "conversation",
				}
				mockPrivateChannel(e, testOtherUserID, channel, readContent)

				req := httptest.NewRequest(http.MethodGet, "/conversations/"+convID+"/context", nil)
				req.Header.Set("Mattermost-User-Id", testOtherUserID)
				rec := httptest.NewRecorder()
				e.api.ServeHTTP(&plugin.Context{}, rec, req)
				return rec.Code, rec.Body.String()
			},
		},
		{
			name:        "POST /search/run",
			wantAllowed: http.StatusInternalServerError,
			wantDenied:  http.StatusForbidden,
			run: func(t *testing.T, readContent bool) (int, string) {
				e := SetupTestEnvironment(t)
				defer e.Cleanup(t)
				e.api.searchService = enabledSearchService(t)
				e.setupTestBot(llm.BotConfig{Name: "test-bot", DisplayName: "Test Bot"})
				channel := &model.Channel{Id: model.NewId(), TeamId: model.NewId(), Type: model.ChannelTypePrivate}
				mockPrivateChannel(e, testUserID, channel, readContent)
				e.mockAPI.On("GetUser", testUserID).Return(&model.User{Id: testUserID}, nil).Maybe()

				client := mocks.NewMockClient(t)
				client.On("GetDirectChannel", testUserID, testBotUserID).Return(searchDMChannel(), nil).Maybe()
				client.On("DM", testUserID, mock.Anything, mock.Anything).Return(errors.New("DM failed")).Maybe()
				e.useSearchConversations(client)

				payload, err := json.Marshal(SearchRequest{Query: "test query", ChannelID: channel.Id})
				require.NoError(t, err)
				resp := postSearchRun(e, payload, "test-bot")
				return resp.StatusCode, ""
			},
		},
		{
			name:        "GET /artifacts/:fileid/token",
			wantAllowed: http.StatusOK,
			wantDenied:  http.StatusNotFound,
			run: func(t *testing.T, readContent bool) (int, string) {
				e := SetupTestEnvironment(t)
				defer e.Cleanup(t)
				e.setupTestBot(llm.BotConfig{Name: "test-bot", DisplayName: "Test Bot"})
				e.config.enableHTMLArtifacts = true
				secret := []byte(strings.Repeat("k", artifactSecretSize))
				e.api.artifactSecretCache = secret

				sessionID := model.NewId()
				channel := &model.Channel{Id: model.NewId(), TeamId: model.NewId(), Type: model.ChannelTypePrivate}
				fileID, postID := model.NewId(), model.NewId()

				m := mocks.NewMockClient(t)
				m.EXPECT().HasPermissionToFileAction(sessionID, fileID, model.AccessControlPolicyActionDownloadFileAttachment).Return(true).Maybe()
				m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{Id: fileID, PostId: postID, ChannelId: channel.Id, Name: "chart.html", Extension: "html", Size: 10}, nil)
				m.EXPECT().GetPost(postID).Return(&model.Post{Id: postID, UserId: testBotUserID, ChannelId: channel.Id, FileIds: model.StringArray{fileID}}, nil)
				m.EXPECT().GetConfig().Return(&model.Config{}).Maybe()
				mockClientPrivateChannel(m, testUserID, channel, readContent)
				e.api.mmClient = m

				req := httptest.NewRequest(http.MethodGet, "/artifacts/"+fileID+"/token?n="+testArtifactNonce, nil)
				req.Header.Set("Mattermost-User-Id", testUserID)
				req.Header.Set("Sec-Fetch-Dest", "iframe")
				req.Header.Set("Sec-Fetch-Site", "same-origin")
				rec := httptest.NewRecorder()
				e.api.ServeHTTP(&plugin.Context{SessionId: sessionID}, rec, req)
				return rec.Code, rec.Body.String()
			},
		},
		{
			name:        "PUT /agents/:agentid scoped extra channel",
			wantAllowed: http.StatusOK,
			wantDenied:  http.StatusForbidden,
			run: func(t *testing.T, readContent bool) (int, string) {
				e := setupAgentTestEnvironment(t)
				defer e.Cleanup(t)
				mockLicensed(e.mockAPI)
				enableScopedSessions(t, e)
				e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageOwnAgent).Return(true).Maybe()
				e.mockAPI.On("HasPermissionTo", testUserID, model.PermissionManageSystem).Return(true).Maybe()
				e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).Return(&model.Bot{}, nil).Maybe()

				channel := &model.Channel{Id: model.NewId(), TeamId: model.NewId(), Type: model.ChannelTypePrivate}
				mockPrivateChannel(e, testUserID, channel, readContent)

				stored := llm.BotConfig{
					ID: "agent-1", CreatorID: testUserID, BotUserID: "bot-1",
					DisplayName: "Scoped", Name: "scoped", ServiceID: "svc-1",
					UserAccessLevel: llm.UserAccessLevelNone, UseServiceAccountAuth: true,
					EnabledMCPTools: []llm.EnabledMCPTool{{ServerOrigin: "https://jira.example.com", ToolName: "get_issue"}},
				}
				e.agentStore.agents["agent-1"] = &stored
				body := updateAgentBodyFromStored(&stored, map[string]any{
					"scopedChannelMode":     true,
					"scopedExtraChannelIDs": []string{channel.Id},
				})
				rec := doRequest(e.api, http.MethodPut, "/agents/agent-1", body, testUserID)
				return rec.Code, rec.Body.String()
			},
		},
		{
			name:        "POST /bridge/v1/completion/agent/:agent/nostream scoped channel",
			wantAllowed: http.StatusInternalServerError,
			wantDenied:  http.StatusForbidden,
			run: func(t *testing.T, readContent bool) (int, string) {
				e := SetupTestEnvironment(t)
				defer e.Cleanup(t)
				channel := &model.Channel{Id: model.NewId(), TeamId: model.NewId(), Type: model.ChannelTypePrivate}
				mockPrivateChannel(e, testUserID, channel, readContent)
				e.mockAPI.On("GetTeam", channel.TeamId).Return(&model.Team{Id: channel.TeamId}, nil).Maybe()
				e.mockAPI.On("KVGet", mock.Anything).Return(nil, nil).Maybe()
				e.mockAPI.On("RolesGrantPermission", mock.Anything, model.PermissionJoinPublicTeams.Id).Return(true).Maybe()

				minter := &scopedBridgeMinter{}
				manager := mcp.NewClientManager(mcp.Config{IdleTimeoutMinutes: 30}, e.client.Log, e.client, nil, nil, http.DefaultClient, nil, mcp.RemoteMCPAlwaysAllowed)
				t.Cleanup(manager.Close)
				manager.SetScopedSessions(minter)
				catalog := &scopedBridgeCatalog{ClientManager: manager}
				e.api.contextBuilder = llmcontext.NewLLMContextBuilder(e.client, &testLLMContextToolProvider{}, catalog, scopedBridgeConfig{channelToolCalling: true})

				e.setupTestBot(llm.BotConfig{
					Name: "testbot", DisplayName: "Test Bot",
					UserAccessLevel: llm.UserAccessLevelAll, ChannelAccessLevel: llm.ChannelAccessLevelAll,
					UseServiceAccountAuth: true, ScopedChannelMode: true,
					EnabledMCPTools: []llm.EnabledMCPTool{{ServerOrigin: scopedBridgeOrigin, ToolName: "get_issue"}},
				})

				payload, err := json.Marshal(bridgeclient.CompletionRequest{
					Posts:        []bridgeclient.Post{{Role: "user", Message: "Find the issue"}},
					UserID:       testUserID,
					ChannelID:    channel.Id,
					AllowedTools: []string{"jira__get_issue"},
				})
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/bridge/v1/completion/agent/%s/nostream", testBotUserID), bytes.NewReader(payload))
				req.Header.Set("Mattermost-Plugin-ID", "other-plugin")
				rec := httptest.NewRecorder()
				e.api.ServeHTTP(&plugin.Context{}, rec, req)
				return rec.Code, rec.Body.String()
			},
		},
	}

	for _, route := range routes {
		for _, readContent := range []bool{false, true} {
			mode := "delegated admin with read_channel only is denied"
			wantStatus := route.wantDenied
			if readContent {
				mode = "channel member with read_channel_content is allowed"
				wantStatus = route.wantAllowed
			}
			t.Run(route.name+"/"+mode, func(t *testing.T) {
				gotStatus, body := route.run(t, readContent)
				require.Equal(t, wantStatus, gotStatus, body)
				if !readContent && route.secretInBody != "" {
					assert.NotContains(t, body, route.secretInBody)
				}
			})
		}
	}
}
