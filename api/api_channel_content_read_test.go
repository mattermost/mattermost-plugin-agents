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
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
)

// channelContentReadCase describes a requester's standing on a channel. Every
// case grants read_channel, which delegated admin roles (System Manager, User
// Manager, Viewer) hold system-wide; only read_channel_content, or team
// read_public_channel on an open channel with compliance disabled, may grant
// access to channel content, matching the server's own read check.
type channelContentReadCase struct {
	name              string
	channelType       model.ChannelType
	readContent       bool
	teamReadPublic    bool
	complianceEnabled bool
	wantAllowed       bool
}

var channelContentReadCases = []channelContentReadCase{
	{
		name:        "private channel member is allowed",
		channelType: model.ChannelTypePrivate,
		readContent: true,
		wantAllowed: true,
	},
	{
		name:           "private channel non-member delegated admin role is denied",
		channelType:    model.ChannelTypePrivate,
		teamReadPublic: true,
	},
	{
		name:           "group message non-member delegated admin role is denied",
		channelType:    model.ChannelTypeGroup,
		teamReadPublic: true,
	},
	{
		name:           "public channel non-member with team read_public_channel is allowed",
		channelType:    model.ChannelTypeOpen,
		teamReadPublic: true,
		wantAllowed:    true,
	},
	{
		name:        "public channel non-member without team read_public_channel is denied",
		channelType: model.ChannelTypeOpen,
	},
	{
		name:              "public channel non-member is denied when compliance is enabled",
		channelType:       model.ChannelTypeOpen,
		teamReadPublic:    true,
		complianceEnabled: true,
	},
}

func (tc channelContentReadCase) config() *model.Config {
	cfg := &model.Config{}
	cfg.SetDefaults()
	cfg.ComplianceSettings.Enable = model.NewPointer(tc.complianceEnabled)
	return cfg
}

func (tc channelContentReadCase) channelMember(channel *model.Channel, userID string) (*model.ChannelMember, *model.AppError) {
	if tc.readContent {
		return &model.ChannelMember{ChannelId: channel.Id, UserId: userID}, nil
	}
	return nil, model.NewAppError("GetChannelMember", "app.channel.get_member.missing.app_error", nil, "", http.StatusNotFound)
}

// mockChannelContentRead answers, per tc, every plugin API lookup a channel
// content read check may reasonably make.
func (e *TestEnvironment) mockChannelContentRead(userID string, channel *model.Channel, tc channelContentReadCase) {
	e.OverrideConfig(tc.config())
	member, memberErr := tc.channelMember(channel, userID)
	e.mockAPI.On("GetChannel", channel.Id).Return(channel, nil).Maybe()
	e.mockAPI.On("HasPermissionToChannel", userID, channel.Id, model.PermissionReadChannel).Return(true).Maybe()
	e.mockAPI.On("HasPermissionToChannel", userID, channel.Id, model.PermissionReadChannelContent).Return(tc.readContent).Maybe()
	e.mockAPI.On("HasPermissionToTeam", userID, channel.TeamId, model.PermissionReadPublicChannel).Return(tc.teamReadPublic).Maybe()
	e.mockAPI.On("GetChannelMember", channel.Id, userID).Return(member, memberErr).Maybe()
}

// mockClientChannelContentRead is mockChannelContentRead for an mmapi.Client.
// HasPermissionToTeam and GetChannelMember are registered by name so the
// expectations stay valid whether or not the interface exposes them.
func mockClientChannelContentRead(m *mocks.MockClient, userID string, channel *model.Channel, tc channelContentReadCase) {
	member, memberErr := tc.channelMember(channel, userID)
	m.EXPECT().GetChannel(channel.Id).Return(channel, nil).Maybe()
	m.EXPECT().GetConfig().Return(tc.config()).Maybe()
	m.EXPECT().HasPermissionToChannel(userID, channel.Id, model.PermissionReadChannel).Return(true).Maybe()
	m.EXPECT().HasPermissionToChannel(userID, channel.Id, model.PermissionReadChannelContent).Return(tc.readContent).Maybe()
	m.On("HasPermissionToTeam", userID, channel.TeamId, model.PermissionReadPublicChannel).Return(tc.teamReadPublic).Maybe()
	if memberErr != nil {
		m.On("GetChannelMember", channel.Id, userID).Return(nil, memberErr).Maybe()
	} else {
		m.On("GetChannelMember", channel.Id, userID).Return(member, nil).Maybe()
	}
}

func TestRawFileContentRouteRequiresChannelContentPermission(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	const fileText = "channel file contents"
	userID := model.NewId()
	sessionID := model.NewId()
	teamID := model.NewId()

	for _, tc := range channelContentReadCases {
		t.Run(tc.name, func(t *testing.T) {
			e := SetupTestEnvironment(t)
			defer e.Cleanup(t)

			channel := &model.Channel{Id: model.NewId(), TeamId: teamID, Type: tc.channelType}
			fileID := model.NewId()

			m := mocks.NewMockClient(t)
			m.EXPECT().HasPermissionToFileAction(sessionID, fileID, model.AccessControlPolicyActionDownloadFileAttachment).Return(true).Maybe()
			m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
				Id: fileID, ChannelId: channel.Id, Name: "notes.txt", MimeType: "text/plain", Content: fileText,
			}, nil)
			mockClientChannelContentRead(m, userID, channel, tc)
			e.api.fileService = files.New(m)

			body, err := json.Marshal(RawFileContentRequest{FileID: fileID})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/files/content", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Mattermost-User-Id", userID)
			rec := httptest.NewRecorder()

			e.api.ServeHTTP(&plugin.Context{SessionId: sessionID}, rec, req)

			if tc.wantAllowed {
				require.Equal(t, http.StatusOK, rec.Code)
				var resp RawFileContentResponse
				require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
				assert.Equal(t, fileText, resp.Text)
				return
			}
			require.Equal(t, http.StatusForbidden, rec.Code)
			assert.NotContains(t, rec.Body.String(), fileText)
		})
	}
}

// channelContentReadRoute is a route guarded by a channel-read middleware.
// allowedStatus is what the route answers once authorization passes; the
// request is shaped so the handler stops right after the middleware.
type channelContentReadRoute struct {
	name          string
	method        string
	path          string
	body          string
	allowedStatus int
}

func TestChannelRoutesRequireChannelContentPermission(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	teamID := model.NewId()
	routes := []channelContentReadRoute{
		{
			// channelReadAuthorizationRequired
			name:          "auto-reply setting",
			method:        http.MethodGet,
			path:          "/channel/%s/autoreply",
			allowedStatus: http.StatusOK,
		},
		{
			// channelAuthorizationRequired; an empty body fails binding.
			name:          "channel analysis",
			method:        http.MethodPost,
			path:          "/channel/%s/analyze",
			allowedStatus: http.StatusBadRequest,
		},
	}

	for _, route := range routes {
		for _, tc := range channelContentReadCases {
			t.Run(route.name+"/"+tc.name, func(t *testing.T) {
				e := SetupTestEnvironment(t)
				defer e.Cleanup(t)
				e.setupTestBot(llm.BotConfig{
					Name:               "permtest",
					ChannelAccessLevel: llm.ChannelAccessLevelAll,
					UserAccessLevel:    llm.UserAccessLevelAll,
				})
				e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything).Maybe()

				channel := &model.Channel{Id: model.NewId(), TeamId: teamID, Type: tc.channelType}
				e.mockChannelContentRead(testUserID, channel, tc)

				req := httptest.NewRequest(route.method, fmt.Sprintf(route.path, channel.Id), strings.NewReader(route.body))
				req.Header.Set("Mattermost-User-Id", testUserID)
				rec := httptest.NewRecorder()

				e.api.ServeHTTP(&plugin.Context{}, rec, req)

				if tc.wantAllowed {
					require.Equal(t, route.allowedStatus, rec.Code)
					return
				}
				require.Equal(t, http.StatusForbidden, rec.Code)
			})
		}
	}
}

func TestPostRoutesRequireChannelContentPermission(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	const postID = "postid"
	teamID := model.NewId()
	routes := []channelContentReadRoute{
		{
			// postAuthorizationRequired; a non-empty body is rejected.
			name:          "react",
			method:        http.MethodPost,
			path:          "/post/%s/react",
			body:          "{}",
			allowedStatus: http.StatusBadRequest,
		},
		{
			// agentPostAuthorizationRequired; no wait is pending.
			name:          "wait cancel",
			method:        http.MethodPost,
			path:          "/post/%s/wait/cancel",
			allowedStatus: http.StatusConflict,
		},
	}

	for _, route := range routes {
		for _, tc := range channelContentReadCases {
			t.Run(route.name+"/"+tc.name, func(t *testing.T) {
				e := SetupTestEnvironment(t)
				defer e.Cleanup(t)
				e.setupTestBot(llm.BotConfig{
					Name:               "permtest",
					ChannelAccessLevel: llm.ChannelAccessLevelAll,
					UserAccessLevel:    llm.UserAccessLevelAll,
				})
				e.useConversations()
				e.api.conversationsService.SetWakeScheduler(&stubWakeScheduler{}, nil)
				e.mockAPI.On("KVGet", "wait_thread_"+postID+"_"+testBotUserID).Return(nil, nil).Maybe()
				e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything).Maybe()

				channel := &model.Channel{Id: model.NewId(), TeamId: teamID, Type: tc.channelType}
				e.mockAPI.On("GetPost", postID).Return(&model.Post{Id: postID, UserId: testBotUserID, ChannelId: channel.Id}, nil)
				e.mockChannelContentRead(testUserID, channel, tc)

				req := httptest.NewRequest(route.method, fmt.Sprintf(route.path, postID), strings.NewReader(route.body))
				req.Header.Set("Mattermost-User-Id", testUserID)
				rec := httptest.NewRecorder()

				e.api.ServeHTTP(&plugin.Context{}, rec, req)

				if tc.wantAllowed {
					require.Equal(t, route.allowedStatus, rec.Code)
					return
				}
				require.Equal(t, http.StatusForbidden, rec.Code)
			})
		}
	}
}

func TestGetConversationRequiresChannelContentPermission(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	teamID := model.NewId()

	for _, tc := range channelContentReadCases {
		t.Run(tc.name, func(t *testing.T) {
			e := SetupTestEnvironment(t)
			defer e.Cleanup(t)

			channel := &model.Channel{Id: model.NewId(), TeamId: teamID, Type: tc.channelType}
			convID := model.NewId()
			e.conversationStore.conversations[convID] = &store.Conversation{
				ID:        convID,
				UserID:    testUserID,
				BotID:     testBotUserID,
				ChannelID: &channel.Id,
				Operation: "conversation",
			}
			e.mockChannelContentRead(testOtherUserID, channel, tc)

			req := httptest.NewRequest(http.MethodGet, "/conversations/"+convID, nil)
			req.Header.Set("Mattermost-User-Id", testOtherUserID)
			rec := httptest.NewRecorder()

			e.api.ServeHTTP(&plugin.Context{}, rec, req)

			if tc.wantAllowed {
				require.Equal(t, http.StatusOK, rec.Code)
				return
			}
			require.Equal(t, http.StatusForbidden, rec.Code)
		})
	}
}

func TestRunSearchRequiresChannelContentPermission(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	teamID := model.NewId()

	for _, tc := range channelContentReadCases {
		t.Run(tc.name, func(t *testing.T) {
			e := SetupTestEnvironment(t)
			defer e.Cleanup(t)
			e.api.searchService = enabledSearchService(t)
			e.setupTestBot(llm.BotConfig{Name: "test-bot", DisplayName: "Test Bot"})

			channel := &model.Channel{Id: model.NewId(), TeamId: teamID, Type: tc.channelType}
			e.mockChannelContentRead(testUserID, channel, tc)
			e.mockAPI.On("GetUser", testUserID).Return(&model.User{Id: testUserID}, nil).Maybe()

			// Once authorized, the question post fails to send, so the
			// request stops before any search runs.
			client := mocks.NewMockClient(t)
			client.On("GetDirectChannel", testUserID, testBotUserID).Return(searchDMChannel(), nil).Maybe()
			client.On("DM", testUserID, mock.Anything, mock.Anything).Return(errors.New("DM failed")).Maybe()
			e.useSearchConversations(client)

			body, err := json.Marshal(SearchRequest{Query: "test query", ChannelID: channel.Id})
			require.NoError(t, err)
			status := postSearchRun(e, body, "test-bot").StatusCode

			if tc.wantAllowed {
				require.Equal(t, http.StatusInternalServerError, status)
				return
			}
			require.Equal(t, http.StatusForbidden, status)
		})
	}
}

func TestArtifactTokenRequiresChannelContentPermission(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	sessionID := model.NewId()
	teamID := model.NewId()
	secret := []byte(strings.Repeat("k", artifactSecretSize))

	for _, tc := range channelContentReadCases {
		t.Run(tc.name, func(t *testing.T) {
			e := SetupTestEnvironment(t)
			defer e.Cleanup(t)
			e.setupTestBot(llm.BotConfig{Name: "test-bot", DisplayName: "Test Bot"})
			e.config.enableHTMLArtifacts = true
			e.api.artifactSecretCache = secret

			channel := &model.Channel{Id: model.NewId(), TeamId: teamID, Type: tc.channelType}
			fileID := model.NewId()
			postID := model.NewId()
			wantToken := artifactBridgeToken(secret, testUserID, fileID, testArtifactNonce)

			m := mocks.NewMockClient(t)
			m.EXPECT().HasPermissionToFileAction(sessionID, fileID, model.AccessControlPolicyActionDownloadFileAttachment).Return(true).Maybe()
			m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{Id: fileID, PostId: postID, ChannelId: channel.Id, Name: "chart.html", Extension: "html", Size: 10}, nil)
			m.EXPECT().GetPost(postID).Return(&model.Post{Id: postID, UserId: testBotUserID, ChannelId: channel.Id, FileIds: model.StringArray{fileID}}, nil)
			mockClientChannelContentRead(m, testUserID, channel, tc)
			e.api.mmClient = m

			req := httptest.NewRequest(http.MethodGet, "/artifacts/"+fileID+"/token?n="+testArtifactNonce, nil)
			req.Header.Set("Mattermost-User-Id", testUserID)
			req.Header.Set("Sec-Fetch-Dest", "iframe")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			rec := httptest.NewRecorder()

			e.api.ServeHTTP(&plugin.Context{SessionId: sessionID}, rec, req)

			if tc.wantAllowed {
				require.Equal(t, http.StatusOK, rec.Code)
				assert.Contains(t, rec.Body.String(), wantToken)
				return
			}
			require.Equal(t, http.StatusNotFound, rec.Code)
			assert.NotContains(t, rec.Body.String(), wantToken)
		})
	}
}
