// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	mmapimocks "github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// TestHandleGetConversationContext_TotalSource pins each total_source value
// (counted / estimated) to its trigger in the count-tokens fallback chain.
func TestHandleGetConversationContext_TotalSource(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	channelID := testChannelID
	textBlocks := mustMarshalBlocks(t, []conversation.ContentBlock{
		{Type: conversation.BlockTypeText, Text: "What is the weather?"},
	})

	setupConv := func(e *TestEnvironment, convID string) {
		e.conversationStore.conversations[convID] = &store.Conversation{
			ID:           convID,
			UserID:       testUserID,
			BotID:        testBotUserID,
			ChannelID:    &channelID,
			SystemPrompt: "you are a helpful assistant",
			Operation:    "conversation",
		}
		e.conversationStore.turns[convID] = []store.Turn{
			{ID: "turn-1", ConversationID: convID, Role: "user", Content: textBlocks, Sequence: 1},
		}
		e.mockAPI.On("HasPermissionToChannel", testUserID, channelID, model.PermissionReadChannelContent).Return(true)
		// buildContextForConversation looks these up to populate Tools.
		e.mockAPI.On("GetUser", testUserID).Return(&model.User{Id: testUserID}, nil).Maybe()
		e.mockAPI.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeOpen}, nil).Maybe()
		e.mockAPI.On("GetTeam", mock.AnythingOfType("string")).Return(&model.Team{}, nil).Maybe()
	}

	doGet := func(t *testing.T, e *TestEnvironment, convID string) llm.Composition {
		request := httptest.NewRequest(http.MethodGet, "/conversations/"+convID+"/context", nil)
		request.Header.Add("Mattermost-User-ID", testUserID)
		recorder := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, recorder, request)
		resp := recorder.Result()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		var c llm.Composition
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&c))
		return c
	}

	bindFakeLLM := func(t *testing.T, e *TestEnvironment, fake *FakeLLM) {
		t.Helper()
		mmBot := &model.Bot{UserId: testBotUserID, Username: "ai", DisplayName: "AI"}
		bot := bots.NewBot(llm.BotConfig{Name: "ai", DisplayName: "AI"}, llm.ServiceConfig{}, mmBot, fake)
		e.setBots(bot)
	}

	tests := []struct {
		name                string
		convID              string
		fake                *FakeLLM
		expectedTotalSource string
		// assertComposition runs the per-case checks beyond total_source.
		assertComposition func(t *testing.T, c llm.Composition)
	}{
		{
			name:                "counted when provider supports CountTokens",
			convID:              "conv-counted",
			fake:                &FakeLLM{TokenCount: 4242, TokenLimit: 200000},
			expectedTotalSource: "counted",
			assertComposition: func(t *testing.T, c llm.Composition) {
				assert.Equal(t, 4242, c.Total)
				assert.Equal(t, 200000, c.InputTokenLimit)
			},
		},
		{
			name:                "estimated when provider lacks CountTokens",
			convID:              "conv-unsupported",
			fake:                &FakeLLM{CountTokensError: llm.ErrUnsupportedTokenCount, TokenLimit: 200000},
			expectedTotalSource: "estimated",
			assertComposition: func(t *testing.T, c llm.Composition) {
				assert.Greater(t, c.Total, 0, "estimator must still produce a non-zero total")
			},
		},
		{
			// This is the path we currently swallow silently — covered here so
			// any later change that surfaces the error in the response shape
			// (or logs it loudly) has a baseline to compare against.
			name:                "estimated when CountTokens errors (e.g. provider rejected request)",
			convID:              "conv-rejected",
			fake:                &FakeLLM{CountTokensError: errors.New("bifrost count tokens error: messages must alternate roles"), TokenLimit: 200000},
			expectedTotalSource: "estimated",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := SetupTestEnvironment(t)
			defer e.Cleanup(t)
			e.mockAPI.On("LogError", mock.Anything).Maybe()

			setupConv(e, tt.convID)
			bindFakeLLM(t, e, tt.fake)

			c := doGet(t, e, tt.convID)
			assert.Equal(t, tt.expectedTotalSource, c.TotalSource,
				"total_source must reflect whether the provider's CountTokens produced the total — "+
					"otherwise the webapp surfaces the wrong trustworthiness caveat")
			if tt.assertComposition != nil {
				tt.assertComposition(t, c)
			}
		})
	}
}

// TestHandleGetConversationContext pins the auth + response contract for the
// per-thread composition endpoint. It must mirror handleGetConversation's
// auth (channel-member or DM owner), and the body must carry a Composition
// the webapp can render directly.
func TestHandleGetConversationContext(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	channelID := testChannelID

	textBlocks := mustMarshalBlocks(t, []conversation.ContentBlock{
		{Type: conversation.BlockTypeText, Text: "What is the weather?"},
	})
	assistantBlocks := mustMarshalBlocks(t, []conversation.ContentBlock{
		{Type: conversation.BlockTypeText, Text: "Let me check."},
	})

	tests := []struct {
		name           string
		userID         string
		conversationID string
		setup          func(e *TestEnvironment)
		expectedStatus int
		validate       func(t *testing.T, resp *http.Response)
	}{
		{
			name:           "owner in DM sees composition",
			userID:         testUserID,
			conversationID: "conv-dm",
			setup: func(e *TestEnvironment) {
				dmChannelID := "dmchan123456789012345678"
				e.conversationStore.conversations["conv-dm"] = &store.Conversation{
					ID:           "conv-dm",
					UserID:       testUserID,
					BotID:        testBotUserID,
					ChannelID:    &dmChannelID,
					SystemPrompt: "you are a helpful assistant",
					Operation:    "conversation",
				}
				e.conversationStore.turns["conv-dm"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-dm", Role: "user", Content: textBlocks, Sequence: 1},
					{ID: "turn-2", ConversationID: "conv-dm", Role: "assistant", Content: assistantBlocks, Sequence: 2},
				}
				e.mockAPI.On("HasPermissionToChannel", testUserID, dmChannelID, model.PermissionReadChannelContent).Return(true)
			},
			expectedStatus: http.StatusOK,
			validate: func(t *testing.T, resp *http.Response) {
				var c llm.Composition
				err := json.NewDecoder(resp.Body).Decode(&c)
				require.NoError(t, err)
				require.NotEmpty(t, c.Components, "expected at least one composition row")

				bySource := map[llm.CompositionSource]bool{}
				for _, comp := range c.Components {
					bySource[comp.Source] = true
				}
				assert.True(t, bySource[llm.SourceSystem], "system prompt must appear in the breakdown")
				assert.True(t, bySource[llm.SourceHistory], "user/assistant text must appear in the breakdown")

				assert.NotEmpty(t, c.TotalSource, "TotalSource must be set so callers know how trustworthy Total is")
			},
		},
		{
			name:           "non-channel-member gets 403",
			userID:         testOtherUserID,
			conversationID: "conv-chan-blocked",
			setup: func(e *TestEnvironment) {
				e.conversationStore.conversations["conv-chan-blocked"] = &store.Conversation{
					ID:        "conv-chan-blocked",
					UserID:    testUserID,
					BotID:     testBotUserID,
					ChannelID: &channelID,
					Operation: "conversation",
				}
				e.mockAPI.On("HasPermissionToChannel", testOtherUserID, channelID, model.PermissionReadChannelContent).Return(false)
				e.mockAPI.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypePrivate}, nil)
			},
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "threadless conversation rejected for non-owner",
			userID:         testOtherUserID,
			conversationID: "conv-threadless-blocked",
			setup: func(e *TestEnvironment) {
				e.conversationStore.conversations["conv-threadless-blocked"] = &store.Conversation{
					ID:        "conv-threadless-blocked",
					UserID:    testUserID,
					BotID:     testBotUserID,
					ChannelID: nil,
					Operation: "conversation",
				}
			},
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "threadless owner sees composition",
			userID:         testUserID,
			conversationID: "conv-threadless-ok",
			setup: func(e *TestEnvironment) {
				e.conversationStore.conversations["conv-threadless-ok"] = &store.Conversation{
					ID:           "conv-threadless-ok",
					UserID:       testUserID,
					BotID:        testBotUserID,
					ChannelID:    nil,
					SystemPrompt: "background agent prompt",
					Operation:    "conversation",
				}
				e.conversationStore.turns["conv-threadless-ok"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-threadless-ok", Role: "user", Content: textBlocks, Sequence: 1},
				}
			},
			expectedStatus: http.StatusOK,
			validate: func(t *testing.T, resp *http.Response) {
				var c llm.Composition
				err := json.NewDecoder(resp.Body).Decode(&c)
				require.NoError(t, err)
				assert.NotEmpty(t, c.Components)
			},
		},
		{
			name:           "owner sees composition of an archived conversation",
			userID:         testUserID,
			conversationID: "conv-archived-ok",
			setup: func(e *TestEnvironment) {
				e.conversationStore.conversations["conv-archived-ok"] = &store.Conversation{
					ID:        "conv-archived-ok",
					UserID:    testUserID,
					BotID:     testBotUserID,
					ChannelID: &channelID,
					Operation: "conversation",
					DeleteAt:  1700000000000,
				}
				e.conversationStore.turns["conv-archived-ok"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-archived-ok", Role: "user", Content: textBlocks, Sequence: 1},
				}
				e.mockAPI.On("HasPermissionToChannel", testUserID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			expectedStatus: http.StatusOK,
			validate: func(t *testing.T, resp *http.Response) {
				var c llm.Composition
				require.NoError(t, json.NewDecoder(resp.Body).Decode(&c))
				assert.NotEmpty(t, c.Components)
			},
		},
		{
			name:           "archived conversation rejected for non-channel-member",
			userID:         testOtherUserID,
			conversationID: "conv-archived-blocked",
			setup: func(e *TestEnvironment) {
				e.conversationStore.conversations["conv-archived-blocked"] = &store.Conversation{
					ID:        "conv-archived-blocked",
					UserID:    testUserID,
					BotID:     testBotUserID,
					ChannelID: &channelID,
					Operation: "conversation",
					DeleteAt:  1700000000000,
				}
				e.mockAPI.On("HasPermissionToChannel", testOtherUserID, channelID, model.PermissionReadChannelContent).Return(false)
				e.mockAPI.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypePrivate}, nil)
			},
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "archived threadless conversation rejected for non-owner",
			userID:         testOtherUserID,
			conversationID: "conv-archived-threadless",
			setup: func(e *TestEnvironment) {
				e.conversationStore.conversations["conv-archived-threadless"] = &store.Conversation{
					ID:        "conv-archived-threadless",
					UserID:    testUserID,
					BotID:     testBotUserID,
					Operation: "conversation",
					DeleteAt:  1700000000000,
				}
			},
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "owner cannot read the context of a conversation whose root post was deleted",
			userID:         testUserID,
			conversationID: "conv-deleted-root",
			setup: func(e *TestEnvironment) {
				rootPostID := "rootdeleted123456789012345"
				e.conversationStore.conversations["conv-deleted-root"] = &store.Conversation{
					ID:         "conv-deleted-root",
					UserID:     testUserID,
					BotID:      testBotUserID,
					ChannelID:  &channelID,
					RootPostID: &rootPostID,
					DeleteAt:   0,
				}
				e.conversationStore.turns["conv-deleted-root"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-deleted-root", Role: "user", Content: textBlocks, Sequence: 1},
				}
				e.mockAPI.On("HasPermissionToChannel", mock.Anything, channelID, model.PermissionReadChannelContent).Return(true).Maybe()
				e.mockRootPost(rootPostID, rootPostDeleted)
			},
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "channel member cannot read the context of an archived conversation whose root post was deleted",
			userID:         testOtherUserID,
			conversationID: "conv-deleted-root",
			setup: func(e *TestEnvironment) {
				rootPostID := "rootdeleted123456789012345"
				e.conversationStore.conversations["conv-deleted-root"] = &store.Conversation{
					ID:         "conv-deleted-root",
					UserID:     testUserID,
					BotID:      testBotUserID,
					ChannelID:  &channelID,
					RootPostID: &rootPostID,
					DeleteAt:   1700000000000,
				}
				e.conversationStore.turns["conv-deleted-root"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-deleted-root", Role: "user", Content: textBlocks, Sequence: 1},
				}
				e.mockAPI.On("HasPermissionToChannel", mock.Anything, channelID, model.PermissionReadChannelContent).Return(true).Maybe()
				e.mockRootPost(rootPostID, rootPostDeleted)
			},
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "root post lookup failure is a 500 for the context route",
			userID:         testUserID,
			conversationID: "conv-deleted-root",
			setup: func(e *TestEnvironment) {
				rootPostID := "rootdeleted123456789012345"
				e.conversationStore.conversations["conv-deleted-root"] = &store.Conversation{
					ID:         "conv-deleted-root",
					UserID:     testUserID,
					BotID:      testBotUserID,
					ChannelID:  &channelID,
					RootPostID: &rootPostID,
					DeleteAt:   0,
				}
				e.conversationStore.turns["conv-deleted-root"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-deleted-root", Role: "user", Content: textBlocks, Sequence: 1},
				}
				e.mockAPI.On("HasPermissionToChannel", mock.Anything, channelID, model.PermissionReadChannelContent).Return(true).Maybe()
				e.mockRootPost(rootPostID, rootPostLookupFails)
			},
			expectedStatus: http.StatusInternalServerError,
		},
		{
			name:           "nonexistent conversation returns 404",
			userID:         testUserID,
			conversationID: "no-such-conv",
			setup:          func(e *TestEnvironment) {},
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "unauthenticated request returns 401",
			userID:         "",
			conversationID: "conv-x",
			setup:          func(e *TestEnvironment) {},
			expectedStatus: http.StatusUnauthorized,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := SetupTestEnvironment(t)
			defer e.Cleanup(t)

			tt.setup(e)
			e.mockAPI.On("LogError", mock.Anything).Maybe()
			// buildContextForConversation looks these up to populate Tools.
			e.mockAPI.On("GetUser", mock.AnythingOfType("string")).Return(&model.User{Id: tt.userID}, nil).Maybe()
			e.mockAPI.On("GetChannel", mock.AnythingOfType("string")).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeOpen}, nil).Maybe()
			e.mockAPI.On("GetTeam", mock.AnythingOfType("string")).Return(&model.Team{}, nil).Maybe()

			request := httptest.NewRequest(http.MethodGet, "/conversations/"+tt.conversationID+"/context", nil)
			if tt.userID != "" {
				request.Header.Add("Mattermost-User-ID", tt.userID)
			}
			recorder := httptest.NewRecorder()
			e.api.ServeHTTP(&plugin.Context{}, recorder, request)
			resp := recorder.Result()
			require.Equal(t, tt.expectedStatus, resp.StatusCode)

			if tt.validate != nil {
				tt.validate(t, resp)
			}
		})
	}
}

// TestHandleGetConversationContextPassesSessionToFilePolicy proves stored
// file blocks are assembled with the caller's session. Omitting SessionID
// from AssembleRequest fail-closes WithFilePolicy and silently drops
// attachments from the composition the webapp renders.
func TestHandleGetConversationContextPassesSessionToFilePolicy(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	const fileBody = "SECRET_FILE_BODY"
	fileID := model.NewId()
	sessionID := model.NewId()
	channelID := testChannelID
	fileChannelID := model.NewId()

	fileBlocks := mustMarshalBlocks(t, []conversation.ContentBlock{
		{Type: conversation.BlockTypeText, Text: "see attached"},
		{Type: conversation.BlockTypeFile, FileID: fileID, Filename: "notes.txt", MimeType: "text/plain"},
	})

	tests := []struct {
		name                string
		allowed             bool
		fileChannelReadable bool
		wantFileBody        bool
		wantAdminRead       bool
	}{
		{
			name:                "allowed session inlines stored file content",
			allowed:             true,
			fileChannelReadable: true,
			wantFileBody:        true,
			wantAdminRead:       true,
		},
		{
			name:                "denied session omits stored file content",
			allowed:             false,
			fileChannelReadable: true,
			wantFileBody:        false,
			wantAdminRead:       false,
		},
		{
			name:                "owner without read access to the file's channel omits stored file content",
			allowed:             true,
			fileChannelReadable: false,
			wantFileBody:        false,
			wantAdminRead:       true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := SetupTestEnvironment(t)
			defer e.Cleanup(t)

			e.conversationStore.conversations["conv-files"] = &store.Conversation{
				ID:           "conv-files",
				UserID:       testUserID,
				BotID:        testBotUserID,
				ChannelID:    &channelID,
				SystemPrompt: "you are a helpful assistant",
				Operation:    "conversation",
			}
			e.conversationStore.turns["conv-files"] = []store.Turn{
				{ID: "turn-1", ConversationID: "conv-files", Role: "user", Content: fileBlocks, Sequence: 1},
			}
			e.mockAPI.On("HasPermissionToChannel", testUserID, channelID, model.PermissionReadChannelContent).Return(true)
			e.mockAPI.On("GetUser", testUserID).Return(&model.User{Id: testUserID}, nil).Maybe()
			e.mockAPI.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeOpen}, nil).Maybe()
			e.mockAPI.On("GetTeam", mock.AnythingOfType("string")).Return(&model.Team{}, nil).Maybe()
			e.mockAPI.On("LogError", mock.Anything).Maybe()

			fake := &FakeLLM{TokenCount: 100, TokenLimit: 200000}
			mmBot := &model.Bot{UserId: testBotUserID, Username: "ai", DisplayName: "AI"}
			bot := bots.NewBot(llm.BotConfig{Name: "ai", DisplayName: "AI"}, llm.ServiceConfig{}, mmBot, fake)
			e.setBots(bot)

			mmClient := mmapimocks.NewMockClient(t)
			mmClient.On(
				"HasPermissionToFileAction",
				sessionID,
				fileID,
				model.AccessControlPolicyActionDownloadFileAttachment,
			).Return(tt.allowed)
			adminReadCalled := false
			mmClient.EXPECT().GetFileInfo(fileID).
				Run(func(string) { adminReadCalled = true }).
				Return(&model.FileInfo{
					Id: fileID, ChannelId: fileChannelID, Name: "notes.txt", MimeType: "text/plain", Size: int64(len(fileBody)), Content: fileBody,
				}, nil).
				Maybe()
			mmClient.On("HasPermissionToChannel", testUserID, fileChannelID, model.PermissionReadChannelContent).Return(tt.fileChannelReadable).Maybe()
			mmClient.On("GetChannel", fileChannelID).Return(&model.Channel{Id: fileChannelID, Type: model.ChannelTypePrivate}, nil).Maybe()
			mmClient.On("LogError", mock.Anything, mock.Anything).Maybe()
			e.api.mmClient = mmClient

			request := httptest.NewRequest(http.MethodGet, "/conversations/conv-files/context", nil)
			request.Header.Add("Mattermost-User-ID", testUserID)
			recorder := httptest.NewRecorder()
			e.api.ServeHTTP(&plugin.Context{SessionId: sessionID}, recorder, request)
			require.Equal(t, http.StatusOK, recorder.Result().StatusCode)

			assembled := fake.LastRequest()
			var combined strings.Builder
			for _, post := range assembled.Posts {
				combined.WriteString(post.Message)
			}
			if tt.wantFileBody {
				require.Contains(t, combined.String(), fileBody)
			} else {
				require.NotContains(t, combined.String(), fileBody)
			}
			require.Equal(t, tt.wantAdminRead, adminReadCalled)
		})
	}
}

// The context estimate must count the same tools the conversation's real turn
// gets: a DM-only server's tools in the requester's DM with the agent, and
// none elsewhere.
func TestHandleGetConversationContextCountsDMOnlyToolsOnlyInDM(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard
	const salesforceOrigin = "https://salesforce.example.com"

	tests := []struct {
		name           string
		channel        *model.Channel
		wantSalesforce bool
	}{
		{
			name:           "the requester's DM with the agent counts the DM-only tool",
			channel:        &model.Channel{Id: testChannelID, Type: model.ChannelTypeDirect, Name: model.GetDMNameFromIds(testUserID, testBotUserID)},
			wantSalesforce: true,
		},
		{
			name:    "a channel does not",
			channel: &model.Channel{Id: testChannelID, Type: model.ChannelTypeOpen},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := SetupTestEnvironment(t)
			defer e.Cleanup(t)
			e.mockAPI.On("LogError", mock.Anything).Maybe()

			provider := e.setupBridgeMCPProvider([]llm.Tool{
				bridgeMCPTool("salesforce", "query_accounts", salesforceOrigin),
				bridgeMCPTool("mattermost", "search_posts", embeddedOrigin),
			})
			provider.dmOnlyOrigins = map[string]bool{salesforceOrigin: true}

			fake := &FakeLLM{TokenCount: 100, TokenLimit: 200000}
			mmBot := &model.Bot{UserId: testBotUserID, Username: "ai", DisplayName: "AI"}
			e.setBots(bots.NewBot(llm.BotConfig{Name: "ai", DisplayName: "AI", AutoEnableNewMCPTools: true}, llm.ServiceConfig{}, mmBot, fake))

			channelID := testChannelID
			e.conversationStore.conversations["conv-dm-only"] = &store.Conversation{
				ID: "conv-dm-only", UserID: testUserID, BotID: testBotUserID, ChannelID: &channelID, Operation: "conversation",
			}
			e.conversationStore.turns["conv-dm-only"] = []store.Turn{{
				ID: "turn-1", ConversationID: "conv-dm-only", Role: "user", Sequence: 1,
				Content: mustMarshalBlocks(t, []conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: "biggest accounts?"}}),
			}}
			e.mockAPI.On("HasPermissionToChannel", testUserID, channelID, model.PermissionReadChannelContent).Return(true)
			e.mockAPI.On("GetUser", testUserID).Return(&model.User{Id: testUserID}, nil).Maybe()
			e.mockAPI.On("GetChannel", channelID).Return(tt.channel, nil).Maybe()
			e.mockAPI.On("GetTeam", mock.AnythingOfType("string")).Return(&model.Team{}, nil).Maybe()

			request := httptest.NewRequest(http.MethodGet, "/conversations/conv-dm-only/context", nil)
			request.Header.Add("Mattermost-User-ID", testUserID)
			recorder := httptest.NewRecorder()
			e.api.ServeHTTP(&plugin.Context{}, recorder, request)
			require.Equal(t, http.StatusOK, recorder.Result().StatusCode)

			counted := fake.LastRequest()
			require.NotNil(t, counted.Context)
			require.NotNil(t, counted.Context.Tools.GetTool("mattermost__search_posts"), "other servers are counted everywhere")
			if tt.wantSalesforce {
				require.NotNil(t, counted.Context.Tools.GetTool("salesforce__query_accounts"))
			} else {
				require.Nil(t, counted.Context.Tools.GetTool("salesforce__query_accounts"))
			}
		})
	}
}

// TestHandleGetConversationContextCountsTheCurrentSystemPrompt pins that the
// composition endpoint counts the system prompt a turn sends now, rendered
// from the current context, not the copy stored when the conversation was
// created.
func TestHandleGetConversationContextCountsTheCurrentSystemPrompt(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard
	const storedPrompt = "prompt stored when the conversation was created"

	e := SetupTestEnvironment(t)
	defer e.Cleanup(t)
	e.mockAPI.On("LogError", mock.Anything).Maybe()
	e.setupBridgeMCPProvider(nil)

	fake := &FakeLLM{TokenCount: 100, TokenLimit: 200000}
	mmBot := &model.Bot{UserId: testBotUserID, Username: "ai", DisplayName: "Renamed Agent"}
	e.setBots(bots.NewBot(llm.BotConfig{Name: "ai", DisplayName: "Renamed Agent"}, llm.ServiceConfig{}, mmBot, fake))

	channelID := testChannelID
	e.conversationStore.conversations["conv-prompt"] = &store.Conversation{
		ID: "conv-prompt", UserID: testUserID, BotID: testBotUserID, ChannelID: &channelID,
		Operation: llm.OperationConversation, SystemPrompt: storedPrompt,
	}
	e.conversationStore.turns["conv-prompt"] = []store.Turn{{
		ID: "turn-1", ConversationID: "conv-prompt", Role: "user", Sequence: 1,
		Content: mustMarshalBlocks(t, []conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: "hello"}}),
	}}
	e.mockAPI.On("HasPermissionToChannel", testUserID, channelID, model.PermissionReadChannelContent).Return(true)
	e.mockAPI.On("GetUser", testUserID).Return(&model.User{Id: testUserID}, nil).Maybe()
	e.mockAPI.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeOpen}, nil).Maybe()
	e.mockAPI.On("GetTeam", mock.AnythingOfType("string")).Return(&model.Team{}, nil).Maybe()

	request := httptest.NewRequest(http.MethodGet, "/conversations/conv-prompt/context", nil)
	request.Header.Add("Mattermost-User-ID", testUserID)
	recorder := httptest.NewRecorder()
	e.api.ServeHTTP(&plugin.Context{}, recorder, request)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)

	counted := fake.LastRequest()
	require.NotEmpty(t, counted.Posts)
	systemPost := counted.Posts[0]
	require.Equal(t, llm.PostRoleSystem, systemPost.Role)
	assert.NotEqual(t, storedPrompt, systemPost.Message)
	assert.Contains(t, systemPost.Message, "Renamed Agent")
}

func TestHandleGetConversationContextReconcilesAnchoredPosts(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	e := SetupTestEnvironment(t)
	defer e.Cleanup(t)
	e.api.mmClient = mmapi.NewClient(e.client)
	e.mockAPI.On("LogError", mock.Anything).Maybe()

	fake := &FakeLLM{TokenCount: 100, TokenLimit: 200000}
	mmBot := &model.Bot{UserId: testBotUserID, Username: "ai", DisplayName: "AI"}
	e.setBots(bots.NewBot(llm.BotConfig{Name: "ai", DisplayName: "AI"}, llm.ServiceConfig{}, mmBot, fake))

	channelID := testChannelID
	u1PostID := anchoredUserPostID
	b1PostID := anchoredAssistantPostID
	e.conversationStore.conversations["conv-context-reconcile"] = &store.Conversation{
		ID:           "conv-context-reconcile",
		UserID:       testUserID,
		BotID:        testBotUserID,
		ChannelID:    &channelID,
		SystemPrompt: "Be helpful.",
		Operation:    "conversation",
	}
	e.conversationStore.turns["conv-context-reconcile"] = []store.Turn{
		{
			ID:             "turn-1",
			ConversationID: "conv-context-reconcile",
			PostID:         &u1PostID,
			Role:           "user",
			Sequence:       1,
			Content:        mustMarshalBlocks(t, []conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: "SECRET_OLD_USER_TEXT"}}),
		},
		{
			ID:             "turn-2",
			ConversationID: "conv-context-reconcile",
			PostID:         &b1PostID,
			Role:           "assistant",
			Sequence:       2,
			Content:        mustMarshalBlocks(t, []conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: "SECRET_DELETED_ASSISTANT_TEXT"}}),
		},
	}

	e.mockAPI.On("HasPermissionToChannel", testUserID, channelID, model.PermissionReadChannelContent).Return(true)
	e.mockAPI.On("GetPost", u1PostID).Return(&model.Post{Id: u1PostID, UserId: testUserID, ChannelId: channelID, Message: "edited user message", EditAt: 100}, nil).Maybe()
	e.mockAPI.On("GetPost", b1PostID).Return(&model.Post{Id: b1PostID, UserId: testBotUserID, ChannelId: channelID, Message: "SECRET_DELETED_ASSISTANT_TEXT", DeleteAt: 200}, nil).Maybe()
	e.mockAPI.On("GetUser", testUserID).Return(&model.User{Id: testUserID}, nil).Maybe()
	e.mockAPI.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypeOpen}, nil).Maybe()
	e.mockAPI.On("GetTeam", mock.AnythingOfType("string")).Return(&model.Team{}, nil).Maybe()

	request := httptest.NewRequest(http.MethodGet, "/conversations/conv-context-reconcile/context", nil)
	request.Header.Add("Mattermost-User-ID", testUserID)
	recorder := httptest.NewRecorder()
	e.api.ServeHTTP(&plugin.Context{}, recorder, request)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)

	counted := fake.LastRequest()
	require.Len(t, counted.Posts, 3)
	assert.Equal(t, "edited user message", counted.Posts[1].Message)
	assert.Equal(t, conversation.DeletedPostPlaceholder, counted.Posts[2].Message)
}
