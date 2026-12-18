// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestHandleGetConversation(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	channelID := testChannelID

	// Build shared content blocks used across tests
	toolUseInput := json.RawMessage(`{"city":"NYC"}`)
	unsharedToolBlocks := mustMarshalBlocks(t, []conversation.ContentBlock{
		{Type: conversation.BlockTypeText, Text: "Let me check the weather."},
		{Type: conversation.BlockTypeToolUse, ID: "tc_01", Name: "get_weather", Input: toolUseInput, Status: conversation.StatusPending, Shared: new(false)},
	})
	unsharedToolResultBlocks := mustMarshalBlocks(t, []conversation.ContentBlock{
		{Type: conversation.BlockTypeToolResult, ToolUseID: "tc_01", Content: "72F, sunny", Status: conversation.StatusSuccess, Shared: new(false)},
	})
	sharedToolBlocks := mustMarshalBlocks(t, []conversation.ContentBlock{
		{Type: conversation.BlockTypeText, Text: "Let me check the weather."},
		{Type: conversation.BlockTypeToolUse, ID: "tc_02", Name: "get_weather", Input: toolUseInput, Status: conversation.StatusSuccess, Shared: new(true)},
	})
	sharedToolResultBlocks := mustMarshalBlocks(t, []conversation.ContentBlock{
		{Type: conversation.BlockTypeToolResult, ToolUseID: "tc_02", Content: "72F, sunny", Status: conversation.StatusSuccess, Shared: new(true)},
	})
	textOnlyBlocks := mustMarshalBlocks(t, []conversation.ContentBlock{
		{Type: conversation.BlockTypeText, Text: "What is the weather in NYC?"},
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
			name:           "interrupted channel response keeps the share decision of results that already ran",
			userID:         testUserID,
			conversationID: "conv-interrupted",
			setup: func(e *TestEnvironment) {
				e.conversationStore.conversations["conv-interrupted"] = &store.Conversation{
					ID:        "conv-interrupted",
					UserID:    testUserID,
					BotID:     testBotUserID,
					ChannelID: &channelID,
					Operation: "conversation",
				}
				postID := "post01234567890123456789"
				e.conversationStore.turns["conv-interrupted"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-interrupted", Role: "user", Content: textOnlyBlocks, Sequence: 1},
					{ID: "turn-2", ConversationID: "conv-interrupted", Role: "assistant", Content: mustMarshalBlocks(t, []conversation.ContentBlock{
						{Type: conversation.BlockTypeToolUse, ID: "tc_ran", Name: "get_weather", Input: toolUseInput, Status: conversation.StatusSuccess, Shared: new(false)},
					}), Sequence: 2},
					{ID: "turn-3", ConversationID: "conv-interrupted", Role: "tool_result", Content: mustMarshalBlocks(t, []conversation.ContentBlock{
						{Type: conversation.BlockTypeToolResult, ToolUseID: "tc_ran", Content: "72F", Status: conversation.StatusSuccess, Shared: new(false)},
					}), Sequence: 3},
					{ID: "turn-4", ConversationID: "conv-interrupted", PostID: &postID, Role: "assistant", Status: store.TurnStatusInterrupted, Content: mustMarshalBlocks(t, []conversation.ContentBlock{
						{Type: conversation.BlockTypeToolUse, ID: "tc_lost", Name: "get_weather", Input: toolUseInput, Status: conversation.StatusInterrupted, Shared: new(false)},
					}), Sequence: 4},
				}
				e.mockAPI.On("GetPost", postID).Return(&model.Post{Id: postID, UserId: testBotUserID, ChannelId: channelID, Message: ""}, nil).Maybe()
				e.mockAPI.On("HasPermissionToChannel", testUserID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			expectedStatus: http.StatusOK,
			validate: func(t *testing.T, resp *http.Response) {
				var response ConversationResponse
				require.NoError(t, json.NewDecoder(resp.Body).Decode(&response))
				require.Len(t, response.Turns, 4)
				assert.Equal(t, conversation.ApprovalStageResult, response.Turns[3].ApprovalState)
			},
		},
		{
			name:           "owner in DM gets full unredacted content",
			userID:         testUserID,
			conversationID: "conv-dm-owner",
			setup: func(e *TestEnvironment) {
				dmChannelID := "dmchan123456789012345678"
				e.conversationStore.conversations["conv-dm-owner"] = &store.Conversation{
					ID:        "conv-dm-owner",
					UserID:    testUserID,
					BotID:     testBotUserID,
					ChannelID: &dmChannelID,
					Title:     "Weather Chat",
					Operation: "conversation",
				}
				postID := "post01234567890123456789"
				e.conversationStore.turns["conv-dm-owner"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-dm-owner", Role: "user", Content: textOnlyBlocks, Sequence: 1},
					{ID: "turn-2", ConversationID: "conv-dm-owner", PostID: &postID, Role: "assistant", Content: unsharedToolBlocks, TokensIn: 100, TokensOut: 50, Sequence: 2},
					{ID: "turn-3", ConversationID: "conv-dm-owner", Role: "tool_result", Content: unsharedToolResultBlocks, Sequence: 3},
				}
				e.mockAPI.On("GetPost", postID).Return(&model.Post{Id: postID, UserId: testBotUserID, ChannelId: dmChannelID, Message: "Let me check the weather."}, nil).Maybe()
				e.mockAPI.On("HasPermissionToChannel", testUserID, dmChannelID, model.PermissionReadChannelContent).Return(true)
			},
			expectedStatus: http.StatusOK,
			validate: func(t *testing.T, resp *http.Response) {
				var response ConversationResponse
				err := json.NewDecoder(resp.Body).Decode(&response)
				require.NoError(t, err)
				require.Len(t, response.Turns, 3)

				// Owner should see full tool_use input
				var assistantBlocks []conversation.ContentBlock
				err = json.Unmarshal(response.Turns[1].Content, &assistantBlocks)
				require.NoError(t, err)
				require.Len(t, assistantBlocks, 2)
				assert.NotNil(t, assistantBlocks[1].Input, "owner should see tool_use input")
				assert.JSONEq(t, `{"city":"NYC"}`, string(assistantBlocks[1].Input))

				// Owner should see full tool_result content
				var resultBlocks []conversation.ContentBlock
				err = json.Unmarshal(response.Turns[2].Content, &resultBlocks)
				require.NoError(t, err)
				require.Len(t, resultBlocks, 1)
				assert.Equal(t, "72F, sunny", resultBlocks[0].Content, "owner should see tool_result content")
			},
		},
		{
			name:           "owner in channel gets full unredacted content",
			userID:         testUserID,
			conversationID: "conv-chan-owner",
			setup: func(e *TestEnvironment) {
				e.conversationStore.conversations["conv-chan-owner"] = &store.Conversation{
					ID:        "conv-chan-owner",
					UserID:    testUserID,
					BotID:     testBotUserID,
					ChannelID: &channelID,
					Title:     "Channel Weather Chat",
					Operation: "conversation",
				}
				e.conversationStore.turns["conv-chan-owner"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-chan-owner", Role: "user", Content: textOnlyBlocks, Sequence: 1},
					{ID: "turn-2", ConversationID: "conv-chan-owner", Role: "assistant", Content: unsharedToolBlocks, Sequence: 2},
				}
				e.mockAPI.On("HasPermissionToChannel", testUserID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			expectedStatus: http.StatusOK,
			validate: func(t *testing.T, resp *http.Response) {
				var response ConversationResponse
				err := json.NewDecoder(resp.Body).Decode(&response)
				require.NoError(t, err)
				require.Len(t, response.Turns, 2)

				var assistantBlocks []conversation.ContentBlock
				err = json.Unmarshal(response.Turns[1].Content, &assistantBlocks)
				require.NoError(t, err)
				assert.NotNil(t, assistantBlocks[1].Input, "owner should see tool_use input in channel")
			},
		},
		{
			name:           "non-owner in channel gets filtered content",
			userID:         testOtherUserID,
			conversationID: "conv-chan-nonowner",
			setup: func(e *TestEnvironment) {
				e.conversationStore.conversations["conv-chan-nonowner"] = &store.Conversation{
					ID:        "conv-chan-nonowner",
					UserID:    testUserID,
					BotID:     testBotUserID,
					ChannelID: &channelID,
					Title:     "Channel Weather Chat",
					Operation: "conversation",
				}
				e.conversationStore.turns["conv-chan-nonowner"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-chan-nonowner", Role: "user", Content: textOnlyBlocks, Sequence: 1},
					{ID: "turn-2", ConversationID: "conv-chan-nonowner", Role: "assistant", Content: unsharedToolBlocks, Sequence: 2},
					{ID: "turn-3", ConversationID: "conv-chan-nonowner", Role: "tool_result", Content: unsharedToolResultBlocks, Sequence: 3},
				}
				e.mockAPI.On("HasPermissionToChannel", testOtherUserID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			expectedStatus: http.StatusOK,
			validate: func(t *testing.T, resp *http.Response) {
				var response ConversationResponse
				err := json.NewDecoder(resp.Body).Decode(&response)
				require.NoError(t, err)
				require.Len(t, response.Turns, 3)

				// Text block should be untouched
				var userBlocks []conversation.ContentBlock
				err = json.Unmarshal(response.Turns[0].Content, &userBlocks)
				require.NoError(t, err)
				assert.Equal(t, "What is the weather in NYC?", userBlocks[0].Text)

				// Non-owner should not see tool_use input
				var assistantBlocks []conversation.ContentBlock
				err = json.Unmarshal(response.Turns[1].Content, &assistantBlocks)
				require.NoError(t, err)
				require.Len(t, assistantBlocks, 2)
				assert.Equal(t, "Let me check the weather.", assistantBlocks[0].Text, "text block should be untouched")
				assert.Nil(t, assistantBlocks[1].Input, "non-owner should not see tool_use input")

				// Non-owner should not see tool_result content
				var resultBlocks []conversation.ContentBlock
				err = json.Unmarshal(response.Turns[2].Content, &resultBlocks)
				require.NoError(t, err)
				require.Len(t, resultBlocks, 1)
				assert.Empty(t, resultBlocks[0].Content, "non-owner should not see tool_result content")
			},
		},
		{
			name:           "non-owner sees shared tool blocks in full",
			userID:         testOtherUserID,
			conversationID: "conv-chan-shared",
			setup: func(e *TestEnvironment) {
				e.conversationStore.conversations["conv-chan-shared"] = &store.Conversation{
					ID:        "conv-chan-shared",
					UserID:    testUserID,
					BotID:     testBotUserID,
					ChannelID: &channelID,
					Title:     "Shared Tools",
					Operation: "conversation",
				}
				e.conversationStore.turns["conv-chan-shared"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-chan-shared", Role: "assistant", Content: sharedToolBlocks, Sequence: 1},
					{ID: "turn-2", ConversationID: "conv-chan-shared", Role: "tool_result", Content: sharedToolResultBlocks, Sequence: 2},
				}
				e.mockAPI.On("HasPermissionToChannel", testOtherUserID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			expectedStatus: http.StatusOK,
			validate: func(t *testing.T, resp *http.Response) {
				var response ConversationResponse
				err := json.NewDecoder(resp.Body).Decode(&response)
				require.NoError(t, err)
				require.Len(t, response.Turns, 2)

				// Shared tool_use input should be visible
				var assistantBlocks []conversation.ContentBlock
				err = json.Unmarshal(response.Turns[0].Content, &assistantBlocks)
				require.NoError(t, err)
				assert.NotNil(t, assistantBlocks[1].Input, "shared tool_use input should be visible to non-owner")
				assert.JSONEq(t, `{"city":"NYC"}`, string(assistantBlocks[1].Input))

				// Shared tool_result content should be visible
				var resultBlocks []conversation.ContentBlock
				err = json.Unmarshal(response.Turns[1].Content, &resultBlocks)
				require.NoError(t, err)
				assert.Equal(t, "72F, sunny", resultBlocks[0].Content, "shared tool_result content should be visible to non-owner")
			},
		},
		{
			name:           "non-channel-member gets 403",
			userID:         testOtherUserID,
			conversationID: "conv-chan-noaccess",
			setup: func(e *TestEnvironment) {
				e.conversationStore.conversations["conv-chan-noaccess"] = &store.Conversation{
					ID:        "conv-chan-noaccess",
					UserID:    testUserID,
					BotID:     testBotUserID,
					ChannelID: &channelID,
					Title:     "No Access",
					Operation: "conversation",
				}
				e.mockAPI.On("HasPermissionToChannel", testOtherUserID, channelID, model.PermissionReadChannelContent).Return(false)
				e.mockAPI.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypePrivate}, nil)
			},
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "owner reads an archived conversation whose posts are still visible",
			userID:         testUserID,
			conversationID: "conv-archived-owner",
			setup: func(e *TestEnvironment) {
				dmChannelID := "dmchan123456789012345678"
				e.conversationStore.conversations["conv-archived-owner"] = &store.Conversation{
					ID:        "conv-archived-owner",
					UserID:    testUserID,
					BotID:     testBotUserID,
					ChannelID: &dmChannelID,
					Operation: "conversation",
					DeleteAt:  1700000000000,
				}
				e.conversationStore.turns["conv-archived-owner"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-archived-owner", Role: "assistant", Content: unsharedToolBlocks, Sequence: 1},
				}
				e.mockAPI.On("HasPermissionToChannel", testUserID, dmChannelID, model.PermissionReadChannelContent).Return(true)
			},
			expectedStatus: http.StatusOK,
			validate: func(t *testing.T, resp *http.Response) {
				var response ConversationResponse
				require.NoError(t, json.NewDecoder(resp.Body).Decode(&response))
				require.Len(t, response.Turns, 1)
				var blocks []conversation.ContentBlock
				require.NoError(t, json.Unmarshal(response.Turns[0].Content, &blocks))
				require.Len(t, blocks, 2)
				assert.JSONEq(t, `{"city":"NYC"}`, string(blocks[1].Input), "owner keeps tool activity on an archived conversation")
			},
		},
		{
			name:           "archived conversation still hides unshared tool content from channel members",
			userID:         testOtherUserID,
			conversationID: "conv-archived-member",
			setup: func(e *TestEnvironment) {
				e.conversationStore.conversations["conv-archived-member"] = &store.Conversation{
					ID:        "conv-archived-member",
					UserID:    testUserID,
					BotID:     testBotUserID,
					ChannelID: &channelID,
					Operation: "conversation",
					DeleteAt:  1700000000000,
				}
				e.conversationStore.turns["conv-archived-member"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-archived-member", Role: "assistant", Content: unsharedToolBlocks, Sequence: 1},
				}
				e.mockAPI.On("HasPermissionToChannel", testOtherUserID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			expectedStatus: http.StatusOK,
			validate: func(t *testing.T, resp *http.Response) {
				var response ConversationResponse
				require.NoError(t, json.NewDecoder(resp.Body).Decode(&response))
				require.Len(t, response.Turns, 1)
				var blocks []conversation.ContentBlock
				require.NoError(t, json.Unmarshal(response.Turns[0].Content, &blocks))
				require.Len(t, blocks, 2)
				assert.Nil(t, blocks[1].Input, "non-owner must not see tool_use input")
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
			name:           "owner cannot read a conversation whose root post was deleted",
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
					{ID: "turn-1", ConversationID: "conv-deleted-root", Role: "user", Content: textOnlyBlocks, Sequence: 1},
				}
				e.mockAPI.On("HasPermissionToChannel", mock.Anything, channelID, model.PermissionReadChannelContent).Return(true).Maybe()
				e.mockRootPost(rootPostID, rootPostDeleted)
			},
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "channel member cannot read a conversation whose root post was deleted",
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
					DeleteAt:   0,
				}
				e.conversationStore.turns["conv-deleted-root"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-deleted-root", Role: "user", Content: textOnlyBlocks, Sequence: 1},
				}
				e.mockAPI.On("HasPermissionToChannel", mock.Anything, channelID, model.PermissionReadChannelContent).Return(true).Maybe()
				e.mockRootPost(rootPostID, rootPostDeleted)
			},
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "channel member cannot read an archived conversation whose root post was deleted",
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
					{ID: "turn-1", ConversationID: "conv-deleted-root", Role: "user", Content: textOnlyBlocks, Sequence: 1},
				}
				e.mockAPI.On("HasPermissionToChannel", mock.Anything, channelID, model.PermissionReadChannelContent).Return(true).Maybe()
				e.mockRootPost(rootPostID, rootPostDeleted)
			},
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "owner cannot read an archived conversation whose root post is soft-deleted",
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
					DeleteAt:   1700000000000,
				}
				e.conversationStore.turns["conv-deleted-root"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-deleted-root", Role: "user", Content: textOnlyBlocks, Sequence: 1},
				}
				e.mockAPI.On("HasPermissionToChannel", mock.Anything, channelID, model.PermissionReadChannelContent).Return(true).Maybe()
				e.mockRootPost(rootPostID, rootPostSoftDeleted)
			},
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "root post lookup failure is a 500, never a read",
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
					{ID: "turn-1", ConversationID: "conv-deleted-root", Role: "user", Content: textOnlyBlocks, Sequence: 1},
				}
				e.mockAPI.On("HasPermissionToChannel", mock.Anything, channelID, model.PermissionReadChannelContent).Return(true).Maybe()
				e.mockRootPost(rootPostID, rootPostLookupFails)
			},
			expectedStatus: http.StatusInternalServerError,
		},
		{
			name:           "nonexistent conversation returns 404",
			userID:         testUserID,
			conversationID: "nonexistent",
			setup:          func(e *TestEnvironment) {},
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "unauthenticated request returns 401",
			userID:         "",
			conversationID: "conv-unauth",
			setup:          func(e *TestEnvironment) {},
			expectedStatus: http.StatusUnauthorized,
		},
		{
			name:           "threadless conversation accessible only by owner",
			userID:         testUserID,
			conversationID: "conv-threadless-owner",
			setup: func(e *TestEnvironment) {
				e.conversationStore.conversations["conv-threadless-owner"] = &store.Conversation{
					ID:        "conv-threadless-owner",
					UserID:    testUserID,
					BotID:     testBotUserID,
					ChannelID: nil,
					Title:     "Background Agent",
					Operation: "conversation",
				}
				e.conversationStore.turns["conv-threadless-owner"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-threadless-owner", Role: "user", Content: textOnlyBlocks, Sequence: 1},
				}
			},
			expectedStatus: http.StatusOK,
			validate: func(t *testing.T, resp *http.Response) {
				var response ConversationResponse
				err := json.NewDecoder(resp.Body).Decode(&response)
				require.NoError(t, err)
				assert.Equal(t, "conv-threadless-owner", response.ID)
				require.Len(t, response.Turns, 1)
			},
		},
		{
			name:           "threadless conversation rejected for non-owner",
			userID:         testOtherUserID,
			conversationID: "conv-threadless-reject",
			setup: func(e *TestEnvironment) {
				e.conversationStore.conversations["conv-threadless-reject"] = &store.Conversation{
					ID:        "conv-threadless-reject",
					UserID:    testUserID,
					BotID:     testBotUserID,
					ChannelID: nil,
					Title:     "Background Agent",
					Operation: "conversation",
				}
			},
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "conversation with no turns returns empty turns array",
			userID:         testUserID,
			conversationID: "conv-no-turns",
			setup: func(e *TestEnvironment) {
				e.conversationStore.conversations["conv-no-turns"] = &store.Conversation{
					ID:        "conv-no-turns",
					UserID:    testUserID,
					BotID:     testBotUserID,
					ChannelID: &channelID,
					Title:     "Empty",
					Operation: "conversation",
				}
				e.mockAPI.On("HasPermissionToChannel", testUserID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			expectedStatus: http.StatusOK,
			validate: func(t *testing.T, resp *http.Response) {
				var response ConversationResponse
				err := json.NewDecoder(resp.Body).Decode(&response)
				require.NoError(t, err)
				require.NotNil(t, response.Turns, "turns should not be null")
				assert.Empty(t, response.Turns, "turns should be empty array")
			},
		},
		{
			name:           "response JSON shape matches spec",
			userID:         testUserID,
			conversationID: "conv-json-shape",
			setup: func(e *TestEnvironment) {
				rootPostID := "root12345678901234567890"
				postID := "post12345678901234567890"
				e.conversationStore.conversations["conv-json-shape"] = &store.Conversation{
					ID:         "conv-json-shape",
					UserID:     testUserID,
					BotID:      testBotUserID,
					ChannelID:  &channelID,
					RootPostID: &rootPostID,
					Title:      "Shape Test",
					Operation:  "conversation",
				}
				e.conversationStore.turns["conv-json-shape"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-json-shape", Role: "user", Content: textOnlyBlocks, Sequence: 1},
					{ID: "turn-2", ConversationID: "conv-json-shape", PostID: &postID, Role: "assistant", Content: textOnlyBlocks, TokensIn: 1500, TokensOut: 200, Sequence: 2},
				}
				e.mockAPI.On("GetPost", postID).Return(&model.Post{Id: postID, UserId: testBotUserID, ChannelId: channelID, Message: "What is the weather in NYC?"}, nil).Maybe()
				e.mockAPI.On("HasPermissionToChannel", testUserID, channelID, model.PermissionReadChannelContent).Return(true)
				e.mockRootPost(rootPostID, rootPostLive)
			},
			expectedStatus: http.StatusOK,
			validate: func(t *testing.T, resp *http.Response) {
				// Decode into raw map to verify exact JSON field names
				var raw map[string]json.RawMessage
				err := json.NewDecoder(resp.Body).Decode(&raw)
				require.NoError(t, err)

				// Conversation-level fields
				for _, key := range []string{"id", "user_id", "bot_id", "channel_id", "root_post_id", "title", "operation", "turns"} {
					_, ok := raw[key]
					assert.True(t, ok, "response should contain field %q", key)
				}

				// Parse turns
				var turns []map[string]json.RawMessage
				err = json.Unmarshal(raw["turns"], &turns)
				require.NoError(t, err)
				require.Len(t, turns, 2)

				// Turn-level fields
				for _, key := range []string{"id", "post_id", "role", "content", "tokens_in", "tokens_out", "sequence"} {
					_, ok := turns[1][key]
					assert.True(t, ok, "turn should contain field %q", key)
				}

				// Verify specific values through typed decode
				var response ConversationResponse
				bodyBytes, _ := json.Marshal(raw)
				err = json.Unmarshal(bodyBytes, &response)
				require.NoError(t, err)
				assert.Equal(t, "conv-json-shape", response.ID)
				assert.Equal(t, testUserID, response.UserID)
				assert.Equal(t, testBotUserID, response.BotID)
				require.NotNil(t, response.ChannelID)
				assert.Equal(t, channelID, *response.ChannelID)
				require.NotNil(t, response.RootPostID)
				assert.Equal(t, "root12345678901234567890", *response.RootPostID)
				assert.Equal(t, "Shape Test", response.Title)
				assert.Equal(t, "conversation", response.Operation)
				assert.Equal(t, int64(1500), response.Turns[1].TokensIn)
				assert.Equal(t, int64(200), response.Turns[1].TokensOut)
				assert.Equal(t, 2, response.Turns[1].Sequence)
			},
		},
		{
			name:           "tool rounds written during a stream expose their run post",
			userID:         testUserID,
			conversationID: "conv-run-post",
			setup: func(e *TestEnvironment) {
				postID := "streampost123456789012345"
				e.conversationStore.conversations["conv-run-post"] = &store.Conversation{
					ID:        "conv-run-post",
					UserID:    testUserID,
					BotID:     testBotUserID,
					ChannelID: &channelID,
					Operation: "conversation",
				}
				e.conversationStore.turns["conv-run-post"] = []store.Turn{
					{ID: "turn-1", ConversationID: "conv-run-post", Role: "user", Content: textOnlyBlocks, Sequence: 1},
					{ID: "turn-2", ConversationID: "conv-run-post", PostID: &postID, Role: "assistant", Content: textOnlyBlocks, Status: store.TurnStatusStreaming, Sequence: 2},
					{ID: "turn-3", ConversationID: "conv-run-post", RunPostID: &postID, Role: "assistant", Content: textOnlyBlocks, Sequence: 3},
				}
				e.mockAPI.On("GetPost", postID).Return(&model.Post{Id: postID, UserId: testBotUserID, ChannelId: channelID, Message: ""}, nil).Maybe()
				e.mockAPI.On("HasPermissionToChannel", testUserID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			expectedStatus: http.StatusOK,
			validate: func(t *testing.T, resp *http.Response) {
				var response ConversationResponse
				require.NoError(t, json.NewDecoder(resp.Body).Decode(&response))
				require.Len(t, response.Turns, 3)
				assert.Nil(t, response.Turns[1].RunPostID)
				require.NotNil(t, response.Turns[2].RunPostID)
				assert.Equal(t, "streampost123456789012345", *response.Turns[2].RunPostID)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := SetupTestEnvironment(t)
			defer e.Cleanup(t)

			tt.setup(e)
			e.mockAPI.On("LogError", mock.Anything).Maybe()

			request := httptest.NewRequest(http.MethodGet, "/conversations/"+tt.conversationID, nil)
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

// mustMarshalBlocks marshals content blocks to JSON and fails the test on error.
func mustMarshalBlocks(t *testing.T, blocks []conversation.ContentBlock) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(blocks)
	require.NoError(t, err)
	return data
}

func TestGetConversationShareReviewReachesOnlyRequester(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	const privateName = "Sales Leadership"
	channelID := testChannelID
	runPostID := "post01234567890123456789"
	assistantBlocks := mustMarshalBlocks(t, []conversation.ContentBlock{
		{Type: conversation.BlockTypeToolUse, ID: "tc_01", Name: "mattermost__read_channel", Input: json.RawMessage(`{}`), Status: conversation.StatusAutoApproved, Shared: new(false)},
	})
	resultBlocks := mustMarshalBlocks(t, []conversation.ContentBlock{{
		Type: conversation.BlockTypeToolResult, ToolUseID: "tc_01", Content: "quarterly numbers", Status: conversation.StatusSuccess, Shared: new(false),
		AudienceReview: true,
		SourceChannels: []llm.SourceChannel{{ID: "salesch1234567890123456789", Name: "sales-leadership", DisplayName: privateName}},
	}})

	tests := []struct {
		name       string
		userID     string
		wantReview bool
	}{
		{name: "requester", userID: testUserID, wantReview: true},
		{name: "another channel member", userID: testOtherUserID, wantReview: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := SetupTestEnvironment(t)
			defer e.Cleanup(t)
			e.conversationStore.conversations["conv-review"] = &store.Conversation{
				ID: "conv-review", UserID: testUserID, BotID: testBotUserID, ChannelID: &channelID, Operation: "conversation",
			}
			e.conversationStore.turns["conv-review"] = []store.Turn{
				{ID: "turn-1", ConversationID: "conv-review", Role: "user", Content: mustMarshalBlocks(t, []conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: "summarize"}}), Sequence: 1},
				{ID: "turn-2", ConversationID: "conv-review", Role: "assistant", Content: assistantBlocks, Sequence: 2, RunPostID: &runPostID},
				{ID: "turn-3", ConversationID: "conv-review", Role: "tool_result", Content: resultBlocks, Sequence: 3, RunPostID: &runPostID},
			}
			e.mockAPI.On("GetPost", runPostID).Return(&model.Post{Id: runPostID, UserId: testBotUserID, ChannelId: channelID}, nil).Maybe()
			e.mockAPI.On("HasPermissionToChannel", tt.userID, channelID, model.PermissionReadChannelContent).Return(true)
			e.mockAPI.On("LogError", mock.Anything).Maybe()

			body := string(getConversationBody(t, e, "conv-review", tt.userID))
			assert.Equal(t, tt.wantReview, strings.Contains(body, privateName))
			assert.Equal(t, tt.wantReview, strings.Contains(body, "audience_review"))
		})
	}
}

// Text stored in the seeded turns and carried by the posts they are anchored
// to. The stored values are what the assertions look for in the response body.
const (
	storedUserTurnText      = "stored original text"
	storedAssistantTurnText = "assistant reply text"
	currentUserPostMessage  = "current text"
	flaggedPostMessage      = "message carried by the post flagged deleted"
	edgePostMessage         = "help me"
	edgeMentionedAgent      = "@agent "
	textlessTurnPostMessage = "the message the post now carries"
)

// IDs of the posts the seeded turns are anchored to, and of the files the edge
// conversation's turn carries.
const (
	anchoredUserPostID      = "userpost1234567890123456a"
	anchoredAssistantPostID = "botpost01234567890123456a"
	edgeAnchorPostID        = "edgepost1234567890123456a"
	edgeAnchorFileID        = "edgefile1234567890123456a"
	edgeAnchorImageID       = "edgeimg01234567890123456a"
	edgeConversationID      = "conv-edge"
)

// seedAnchoredConversation stores a channel-bound conversation owned by
// testUserID with a user turn and an assistant turn, both anchored to posts.
func seedAnchoredConversation(t *testing.T, e *TestEnvironment, conversationID string) {
	t.Helper()

	channelID := testChannelID
	userPostID := anchoredUserPostID
	assistantPostID := anchoredAssistantPostID

	e.conversationStore.conversations[conversationID] = &store.Conversation{
		ID:        conversationID,
		UserID:    testUserID,
		BotID:     testBotUserID,
		ChannelID: &channelID,
		Title:     "Anchored Conversation",
		Operation: "conversation",
	}
	e.conversationStore.turns[conversationID] = []store.Turn{
		{
			ID:             "turn-user-1",
			ConversationID: conversationID,
			PostID:         &userPostID,
			Role:           "user",
			Content: mustMarshalBlocks(t, []conversation.ContentBlock{
				{Type: conversation.BlockTypeText, Text: storedUserTurnText},
			}),
			Sequence: 1,
		},
		{
			ID:             "turn-assistant-1",
			ConversationID: conversationID,
			PostID:         &assistantPostID,
			Role:           "assistant",
			Content: mustMarshalBlocks(t, []conversation.ContentBlock{
				{Type: conversation.BlockTypeText, Text: storedAssistantTurnText},
			}),
			Sequence: 2,
		},
	}
}

// seedUnanchoredConversation stores a channel-bound conversation owned by
// testUserID whose turns carry no post anchor.
func seedUnanchoredConversation(t *testing.T, e *TestEnvironment, conversationID string) {
	t.Helper()

	channelID := testChannelID

	e.conversationStore.conversations[conversationID] = &store.Conversation{
		ID:        conversationID,
		UserID:    testUserID,
		BotID:     testBotUserID,
		ChannelID: &channelID,
		Title:     "Unanchored Conversation",
		Operation: "conversation",
	}
	e.conversationStore.turns[conversationID] = []store.Turn{
		{
			ID:             "turn-user-1",
			ConversationID: conversationID,
			Role:           "user",
			Content: mustMarshalBlocks(t, []conversation.ContentBlock{
				{Type: conversation.BlockTypeText, Text: storedUserTurnText},
			}),
			Sequence: 1,
		},
		{
			ID:             "turn-assistant-1",
			ConversationID: conversationID,
			Role:           "assistant",
			Content: mustMarshalBlocks(t, []conversation.ContentBlock{
				{Type: conversation.BlockTypeText, Text: storedAssistantTurnText},
			}),
			Sequence: 2,
		},
	}
}

// armAnchoredConversation arms the post lookups and the channel permission the
// conversation seeded by seedAnchoredConversation needs. A nil userPost reports
// the post the user turn is anchored to as not found; the post the assistant
// turn is anchored to always carries the message that turn was stored with.
func armAnchoredConversation(e *TestEnvironment, requesterID string, userPost *model.Post) {
	if userPost == nil {
		e.mockAPI.On("GetPost", anchoredUserPostID).Return(nil, &model.AppError{
			Id:         "app.post.get.app_error",
			StatusCode: http.StatusNotFound,
		}).Maybe()
	} else {
		e.mockAPI.On("GetPost", anchoredUserPostID).Return(userPost, nil).Maybe()
	}
	e.mockAPI.On("GetPost", anchoredAssistantPostID).Return(&model.Post{
		Id:        anchoredAssistantPostID,
		UserId:    testBotUserID,
		ChannelId: testChannelID,
		Message:   storedAssistantTurnText,
	}, nil).Maybe()
	allowAnyPostLookup(e.mockAPI)
	e.mockAPI.On("HasPermissionToChannel", requesterID, testChannelID, model.PermissionReadChannelContent).Return(true)
}

// setupEdgeTurn stores a channel-bound conversation owned by testUserID whose
// single user turn holds blocks and is anchored to edgeAnchorPostID, and arms
// the lookup of that post. A nil anchored post is reported as not found.
func setupEdgeTurn(t *testing.T, e *TestEnvironment, blocks []conversation.ContentBlock, anchored *model.Post) {
	t.Helper()

	channelID := testChannelID
	postID := edgeAnchorPostID

	e.conversationStore.conversations[edgeConversationID] = &store.Conversation{
		ID:        edgeConversationID,
		UserID:    testUserID,
		BotID:     testBotUserID,
		ChannelID: &channelID,
		Title:     "Edge Conversation",
		Operation: "conversation",
	}
	e.conversationStore.turns[edgeConversationID] = []store.Turn{{
		ID:             "turn-edge-1",
		ConversationID: edgeConversationID,
		PostID:         &postID,
		Role:           "user",
		Content:        mustMarshalBlocks(t, blocks),
		Sequence:       1,
	}}

	if anchored == nil {
		e.mockAPI.On("GetPost", edgeAnchorPostID).Return(nil, &model.AppError{
			Id:         "app.post.get.app_error",
			StatusCode: http.StatusNotFound,
		}).Maybe()
	} else {
		e.mockAPI.On("GetPost", edgeAnchorPostID).Return(anchored, nil).Maybe()
	}
	allowAnyPostLookup(e.mockAPI)
	e.mockAPI.On("HasPermissionToChannel", testOtherUserID, channelID, model.PermissionReadChannelContent).Return(true)
}

// edgeAnchorPost builds the post the edge conversation's turn is anchored to,
// carrying message and living in the conversation's channel.
func edgeAnchorPost(message string) *model.Post {
	return &model.Post{
		Id:        edgeAnchorPostID,
		UserId:    testUserID,
		ChannelId: testChannelID,
		Message:   message,
	}
}

// allowAnyPostLookup registers a fallback post lookup reporting the post as
// not found. Testify matches the earliest registered expectation, so this only
// applies to IDs a test did not register explicitly.
func allowAnyPostLookup(mockAPI *plugintest.API) {
	mockAPI.On("GetPost", mock.Anything).Return(nil, &model.AppError{
		Id:         "app.post.get.app_error",
		StatusCode: http.StatusNotFound,
	}).Maybe()
}

// turnByRole returns the first turn with the given role. The test fails if
// that role is absent, so an empty-text assertion cannot pass on a dropped turn.
func turnByRole(t *testing.T, body []byte, role string) TurnResponse {
	t.Helper()

	var response ConversationResponse
	require.NoError(t, json.Unmarshal(body, &response))
	for _, turn := range response.Turns {
		if turn.Role == role {
			return turn
		}
	}
	require.FailNowf(t, "missing turn", "response has no %q turn", role)
	return TurnResponse{}
}

// textOfTurn returns the concatenated text of every text block on the turn.
func textOfTurn(t *testing.T, turn TurnResponse) string {
	t.Helper()

	var blocks []conversation.ContentBlock
	require.NoError(t, json.Unmarshal(turn.Content, &blocks))
	return conversation.TextContent(blocks)
}

// turnTextByRole decodes the response and returns the concatenated text of
// every text block on the first turn with the given role.
func turnTextByRole(t *testing.T, body []byte, role string) string {
	t.Helper()
	return textOfTurn(t, turnByRole(t, body, role))
}

// turnBlocks decodes the content blocks of the single turn in the response.
func turnBlocks(t *testing.T, body []byte) []conversation.ContentBlock {
	t.Helper()

	var response ConversationResponse
	require.NoError(t, json.Unmarshal(body, &response))
	require.Len(t, response.Turns, 1)

	var blocks []conversation.ContentBlock
	require.NoError(t, json.Unmarshal(response.Turns[0].Content, &blocks))
	return blocks
}

// blocksOfType returns the blocks with the given type.
func blocksOfType(blocks []conversation.ContentBlock, blockType string) []conversation.ContentBlock {
	var result []conversation.ContentBlock
	for _, block := range blocks {
		if block.Type == blockType {
			result = append(result, block)
		}
	}
	return result
}

// getConversationBody issues GET /conversations/{path} as userID and returns
// the body of the response.
func getConversationBody(t *testing.T, e *TestEnvironment, path, userID string) []byte {
	t.Helper()

	request := httptest.NewRequest(http.MethodGet, "/conversations/"+path, nil)
	request.Header.Add("Mattermost-User-ID", userID)
	recorder := httptest.NewRecorder()
	e.api.ServeHTTP(&plugin.Context{}, recorder, request)

	resp := recorder.Result()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return body
}

// TestGetConversationTurnTextReflectsAnchoredPost covers the text a turn is
// served with: for a request from someone other than the conversation owner,
// the text of a turn anchored to a post is the message that post currently
// carries in the conversation's channel.
func TestGetConversationTurnTextReflectsAnchoredPost(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	// rereadAnchorPost is the post the re-read case returns from its lookup;
	// its second request runs after the message has been changed.
	rereadAnchorPost := edgeAnchorPost(edgePostMessage)

	tests := []struct {
		name           string
		userID         string
		conversationID string
		// requestPath, when set, replaces the conversation ID in the request
		// path with an alternate spelling of the same ID.
		requestPath string
		setup       func(t *testing.T, e *TestEnvironment)
		validate    func(t *testing.T, body []byte)
		// secondRequest, when set, re-arms the anchored post lookup and the
		// case issues the same request again, validated by validateSecond.
		secondRequest  func(e *TestEnvironment)
		validateSecond func(t *testing.T, body []byte)
	}{
		{
			name:           "anchored post message differs from stored user turn text",
			userID:         testOtherUserID,
			conversationID: "conv-anchor-changed",
			setup: func(t *testing.T, e *TestEnvironment) {
				seedAnchoredConversation(t, e, "conv-anchor-changed")
				armAnchoredConversation(e, testOtherUserID, &model.Post{
					Id:        anchoredUserPostID,
					UserId:    testUserID,
					ChannelId: testChannelID,
					Message:   currentUserPostMessage,
				})
			},
			validate: func(t *testing.T, body []byte) {
				assert.NotContains(t, string(body), storedUserTurnText,
					"user turn text must match the current content of the post it is anchored to")
				assert.Equal(t, currentUserPostMessage, turnTextByRole(t, body, "user"))
			},
		},
		{
			name:           "anchored post lookup reports not found",
			userID:         testOtherUserID,
			conversationID: "conv-anchor-missing",
			setup: func(t *testing.T, e *TestEnvironment) {
				seedAnchoredConversation(t, e, "conv-anchor-missing")
				armAnchoredConversation(e, testOtherUserID, nil)
			},
			validate: func(t *testing.T, body []byte) {
				assert.NotContains(t, string(body), storedUserTurnText,
					"user turn text requires a retrievable anchored post")
				assert.Empty(t, textOfTurn(t, turnByRole(t, body, "user")))
			},
		},
		{
			name:           "anchored post is flagged deleted",
			userID:         testOtherUserID,
			conversationID: "conv-anchor-deleted",
			setup: func(t *testing.T, e *TestEnvironment) {
				seedAnchoredConversation(t, e, "conv-anchor-deleted")
				armAnchoredConversation(e, testOtherUserID, &model.Post{
					Id:        anchoredUserPostID,
					UserId:    testUserID,
					ChannelId: testChannelID,
					Message:   flaggedPostMessage,
					DeleteAt:  model.GetMillis(),
				})
			},
			validate: func(t *testing.T, body []byte) {
				assert.NotContains(t, string(body), storedUserTurnText,
					"user turn text requires a live anchored post")
				assert.NotContains(t, string(body), flaggedPostMessage,
					"a post flagged deleted supplies no text to the response")
				assert.Empty(t, textOfTurn(t, turnByRole(t, body, "user")))
			},
		},
		{
			name:           "anchored post message equals stored user turn text",
			userID:         testOtherUserID,
			conversationID: "conv-anchor-match",
			setup: func(t *testing.T, e *TestEnvironment) {
				seedAnchoredConversation(t, e, "conv-anchor-match")
				armAnchoredConversation(e, testOtherUserID, &model.Post{
					Id:        anchoredUserPostID,
					UserId:    testUserID,
					ChannelId: testChannelID,
					Message:   storedUserTurnText,
				})
			},
			validate: func(t *testing.T, body []byte) {
				assert.Contains(t, string(body), storedUserTurnText,
					"user turn text is returned when it matches the anchored post")
				assert.Equal(t, storedUserTurnText, turnTextByRole(t, body, "user"))
				assert.Equal(t, storedAssistantTurnText, turnTextByRole(t, body, "assistant"),
					"assistant turn text is returned alongside the user turn")
			},
		},
		{
			name:           "owner request succeeds when anchored post message differs",
			userID:         testUserID,
			conversationID: "conv-anchor-owner",
			setup: func(t *testing.T, e *TestEnvironment) {
				seedAnchoredConversation(t, e, "conv-anchor-owner")
				armAnchoredConversation(e, testUserID, &model.Post{
					Id:        anchoredUserPostID,
					UserId:    testUserID,
					ChannelId: testChannelID,
					Message:   currentUserPostMessage,
				})
			},
			validate: func(t *testing.T, body []byte) {
				var response ConversationResponse
				require.NoError(t, json.Unmarshal(body, &response))
				assert.Equal(t, "conv-anchor-owner", response.ID)
				assert.Len(t, response.Turns, 2)
				assert.Equal(t, currentUserPostMessage, turnTextByRole(t, body, "user"))
				assert.NotContains(t, string(body), storedUserTurnText)
			},
		},
		{
			name:           "turns without a post anchor are returned as stored",
			userID:         testOtherUserID,
			conversationID: "conv-no-anchor",
			setup: func(t *testing.T, e *TestEnvironment) {
				seedUnanchoredConversation(t, e, "conv-no-anchor")
				allowAnyPostLookup(e.mockAPI)
				e.mockAPI.On("HasPermissionToChannel", testOtherUserID, testChannelID, model.PermissionReadChannelContent).Return(true)
			},
			validate: func(t *testing.T, body []byte) {
				assert.Equal(t, storedUserTurnText, turnTextByRole(t, body, "user"))
				assert.Equal(t, storedAssistantTurnText, turnTextByRole(t, body, "assistant"))
			},
		},
		{
			name:           "stored text carries the agent mention the plugin prepends",
			userID:         testOtherUserID,
			conversationID: edgeConversationID,
			setup: func(t *testing.T, e *TestEnvironment) {
				setupEdgeTurn(t, e, []conversation.ContentBlock{
					{Type: conversation.BlockTypeText, Text: edgeMentionedAgent + edgePostMessage},
				}, edgeAnchorPost(edgePostMessage))
			},
			validate: func(t *testing.T, body []byte) {
				assert.Equal(t, edgePostMessage, conversation.TextContent(turnBlocks(t, body)),
					"the text served for the turn is the message a channel member can read on the post itself")
			},
		},
		{
			name:           "attachments outlive the text of a turn whose post changed",
			userID:         testOtherUserID,
			conversationID: edgeConversationID,
			setup: func(t *testing.T, e *TestEnvironment) {
				setupEdgeTurn(t, e, []conversation.ContentBlock{
					{Type: conversation.BlockTypeText, Text: "stale question"},
					{Type: conversation.BlockTypeImage, FileID: edgeAnchorImageID, Filename: "shot.png", MimeType: "image/png"},
					{Type: conversation.BlockTypeFile, FileID: edgeAnchorFileID, Filename: "notes.txt", MimeType: "text/plain"},
					{Type: conversation.BlockTypeToolUse, ID: "tc1", Name: "search", Shared: new(true), Input: json.RawMessage(`{"q":"x"}`)},
				}, edgeAnchorPost(edgePostMessage))
			},
			validate: func(t *testing.T, body []byte) {
				blocks := turnBlocks(t, body)
				assert.NotContains(t, conversation.TextContent(blocks), "stale question")

				images := blocksOfType(blocks, conversation.BlockTypeImage)
				require.Len(t, images, 1)
				assert.Equal(t, edgeAnchorImageID, images[0].FileID)
				assert.Equal(t, "shot.png", images[0].Filename)

				files := blocksOfType(blocks, conversation.BlockTypeFile)
				require.Len(t, files, 1)
				assert.Equal(t, edgeAnchorFileID, files[0].FileID)

				toolUses := blocksOfType(blocks, conversation.BlockTypeToolUse)
				require.Len(t, toolUses, 1)
				assert.Equal(t, "search", toolUses[0].Name)
				assert.JSONEq(t, `{"q":"x"}`, string(toolUses[0].Input))
			},
		},
		{
			name:           "citations on text split across blocks that together match the post",
			userID:         testOtherUserID,
			conversationID: edgeConversationID,
			setup: func(t *testing.T, e *TestEnvironment) {
				setupEdgeTurn(t, e, []conversation.ContentBlock{
					{
						Type: conversation.BlockTypeText,
						Text: "help ",
						Citations: []conversation.Citation{
							{Type: "url_citation", URL: "https://example.com", Title: "Example", StartIndex: 0, EndIndex: 4},
						},
					},
					{Type: conversation.BlockTypeText, Text: "me"},
				}, edgeAnchorPost(edgePostMessage))
			},
			validate: func(t *testing.T, body []byte) {
				blocks := turnBlocks(t, body)
				assert.Equal(t, edgePostMessage, conversation.TextContent(blocks))

				texts := blocksOfType(blocks, conversation.BlockTypeText)
				require.Len(t, texts, 2,
					"a turn whose text is the message of its post is served with the blocks it was stored with")
				assert.Equal(t, "help ", texts[0].Text)
				assert.Equal(t, "me", texts[1].Text)

				require.Len(t, texts[0].Citations, 1,
					"citations stay with the text they index into")
				assert.Equal(t, "https://example.com", texts[0].Citations[0].URL)
			},
		},
		{
			name:           "text split across blocks that together differ from the post",
			userID:         testOtherUserID,
			conversationID: edgeConversationID,
			setup: func(t *testing.T, e *TestEnvironment) {
				setupEdgeTurn(t, e, []conversation.ContentBlock{
					{Type: conversation.BlockTypeText, Text: "help "},
					{Type: conversation.BlockTypeText, Text: "me with the secret plan"},
				}, edgeAnchorPost(edgePostMessage))
			},
			validate: func(t *testing.T, body []byte) {
				assert.NotContains(t, conversation.TextContent(turnBlocks(t, body)), "secret plan",
					"no text block survives when the concatenated text differs from the post")
			},
		},
		{
			name:           "stored text ending in the post message",
			userID:         testOtherUserID,
			conversationID: edgeConversationID,
			setup: func(t *testing.T, e *TestEnvironment) {
				setupEdgeTurn(t, e, []conversation.ContentBlock{
					{Type: conversation.BlockTypeText, Text: "reveal the pricing change and help me"},
				}, edgeAnchorPost(edgePostMessage))
			},
			validate: func(t *testing.T, body []byte) {
				assert.NotContains(t, conversation.TextContent(turnBlocks(t, body)), "pricing change",
					"only text equal to the whole post message is served")
			},
		},
		{
			name:           "stored text starting with the post message",
			userID:         testOtherUserID,
			conversationID: edgeConversationID,
			setup: func(t *testing.T, e *TestEnvironment) {
				setupEdgeTurn(t, e, []conversation.ContentBlock{
					{Type: conversation.BlockTypeText, Text: edgePostMessage + " with the pricing change"},
				}, edgeAnchorPost(edgePostMessage))
			},
			validate: func(t *testing.T, body []byte) {
				assert.NotContains(t, conversation.TextContent(turnBlocks(t, body)), "pricing change",
					"only text equal to the whole post message is served")
			},
		},
		{
			name:           "citations go with the text they index into",
			userID:         testOtherUserID,
			conversationID: edgeConversationID,
			setup: func(t *testing.T, e *TestEnvironment) {
				setupEdgeTurn(t, e, []conversation.ContentBlock{
					{
						Type: conversation.BlockTypeText,
						Text: "stale question",
						Citations: []conversation.Citation{
							{Type: "url_citation", URL: "https://example.com", Title: "Example", StartIndex: 0, EndIndex: 5},
						},
					},
				}, edgeAnchorPost(edgePostMessage))
			},
			validate: func(t *testing.T, body []byte) {
				for _, block := range turnBlocks(t, body) {
					assert.Empty(t, block.Citations,
						"citations index into text that is no longer served")
				}
			},
		},
		{
			name:           "empty stored text alongside an empty post message",
			userID:         testOtherUserID,
			conversationID: edgeConversationID,
			setup: func(t *testing.T, e *TestEnvironment) {
				setupEdgeTurn(t, e, []conversation.ContentBlock{
					{Type: conversation.BlockTypeToolUse, ID: "tc1", Name: "search", Shared: new(true)},
				}, edgeAnchorPost(""))
			},
			validate: func(t *testing.T, body []byte) {
				blocks := turnBlocks(t, body)
				assert.Empty(t, conversation.TextContent(blocks))
				require.Len(t, blocksOfType(blocks, conversation.BlockTypeToolUse), 1)
			},
		},
		{
			name:           "anchor post living outside the conversation channel",
			userID:         testOtherUserID,
			conversationID: edgeConversationID,
			setup: func(t *testing.T, e *TestEnvironment) {
				setupEdgeTurn(t, e, []conversation.ContentBlock{
					{Type: conversation.BlockTypeText, Text: "shared question"},
				}, &model.Post{
					Id:        edgeAnchorPostID,
					UserId:    testUserID,
					ChannelId: "otherchan123456789012345a",
					Message:   "confidential note from another channel",
				})
			},
			validate: func(t *testing.T, body []byte) {
				text := conversation.TextContent(turnBlocks(t, body))
				assert.Empty(t, text, "a post outside the conversation channel clears turn text instead of serving stored or cross-channel text")
				assert.NotContains(t, string(body), "confidential note",
					"a post outside the conversation channel never supplies text to the response")
				assert.NotContains(t, string(body), "shared question",
					"a post outside the conversation channel must not fall back to stored text")
			},
		},
		{
			name:           "conversation id spelled percent-encoded in the path",
			userID:         testOtherUserID,
			conversationID: edgeConversationID,
			requestPath:    "conv%2Dedge",
			setup: func(t *testing.T, e *TestEnvironment) {
				setupEdgeTurn(t, e, []conversation.ContentBlock{
					{Type: conversation.BlockTypeText, Text: "stale question"},
				}, edgeAnchorPost(edgePostMessage))
			},
			validate: func(t *testing.T, body []byte) {
				assert.NotContains(t, conversation.TextContent(turnBlocks(t, body)), "stale question")
			},
		},
		{
			name:           "stored text holding a bidi control character equal to the post",
			userID:         testOtherUserID,
			conversationID: edgeConversationID,
			setup: func(t *testing.T, e *TestEnvironment) {
				setupEdgeTurn(t, e, []conversation.ContentBlock{
					{Type: conversation.BlockTypeText, Text: "help\u202eme"},
				}, edgeAnchorPost("help\u202eme"))
			},
			validate: func(t *testing.T, body []byte) {
				assert.Equal(t, "help\u202eme", conversation.TextContent(turnBlocks(t, body)),
					"the text served is the text compared against the post")
			},
		},
		{
			name:           "a later request resolves the anchored post again",
			userID:         testOtherUserID,
			conversationID: edgeConversationID,
			setup: func(t *testing.T, e *TestEnvironment) {
				rereadAnchorPost.Message = edgePostMessage
				setupEdgeTurn(t, e, []conversation.ContentBlock{
					{Type: conversation.BlockTypeText, Text: edgePostMessage},
				}, rereadAnchorPost)
			},
			validate: func(t *testing.T, body []byte) {
				require.Equal(t, edgePostMessage, conversation.TextContent(turnBlocks(t, body)))
			},
			secondRequest: func(e *TestEnvironment) {
				rereadAnchorPost.Message = "a different question"
			},
			validateSecond: func(t *testing.T, body []byte) {
				assert.Equal(t, "a different question", conversation.TextContent(turnBlocks(t, body)),
					"a later request resolves the anchored post again rather than reusing the earlier read")
			},
		},
		{
			name:           "anchored turn holding no text is not given the post message",
			userID:         testOtherUserID,
			conversationID: edgeConversationID,
			setup: func(t *testing.T, e *TestEnvironment) {
				setupEdgeTurn(t, e, []conversation.ContentBlock{
					{Type: conversation.BlockTypeToolUse, ID: "tc1", Name: "search", Shared: new(true)},
				}, edgeAnchorPost(textlessTurnPostMessage))
			},
			validate: func(t *testing.T, body []byte) {
				blocks := turnBlocks(t, body)
				assert.Empty(t, blocksOfType(blocks, conversation.BlockTypeText),
					"a turn stored without a text block is served without one")
				assert.NotContains(t, string(body), textlessTurnPostMessage)
				require.Len(t, blocksOfType(blocks, conversation.BlockTypeToolUse), 1,
					"the blocks the turn does hold are carried over")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := SetupTestEnvironment(t)
			defer e.Cleanup(t)

			tt.setup(t, e)

			path := tt.conversationID
			if tt.requestPath != "" {
				path = tt.requestPath
			}

			tt.validate(t, getConversationBody(t, e, path, tt.userID))

			if tt.secondRequest != nil {
				tt.secondRequest(e)
				tt.validateSecond(t, getConversationBody(t, e, path, tt.userID))
			}
		})
	}
}

func TestTurnsToResponseIncludesStatus(t *testing.T) {
	postID := "post-id"
	turns := []store.Turn{
		{ID: "streaming-turn", PostID: &postID, Role: "assistant", Content: json.RawMessage(`[]`), Status: store.TurnStatusStreaming},
		{ID: "complete-turn", Role: "assistant", Content: json.RawMessage(`[]`), Status: store.TurnStatusComplete},
	}

	resp, _, err := turnsToResponse(turns, false, "", nil)
	require.NoError(t, err)
	require.Len(t, resp, 2)
	require.Equal(t, store.TurnStatusStreaming, resp[0].Status)
	require.Equal(t, store.TurnStatusComplete, resp[1].Status)
}

const (
	secretEditedAway   = "MARKER-ALPHA pasted secret"
	secretDeletedReply = "MARKER-BETA pasted secret"
	secretToken        = "MARKER-GAMMA"
	editedReplacement  = "edited text without the secret"
	threadRootMessage  = "root question"
	secretReplyPostID  = "replypost123456789012345a"
)

// anchoredThread seeds a channel conversation owned by testUserID with one
// user turn per entry of posts, anchored to that post, and arms the post
// lookup so each post returns as given.
func anchoredThread(t *testing.T, e *TestEnvironment, conversationID, title string, stored map[string]string, posts []*model.Post) {
	t.Helper()

	channelID := testChannelID
	e.conversationStore.conversations[conversationID] = &store.Conversation{
		ID:        conversationID,
		UserID:    testUserID,
		BotID:     testBotUserID,
		ChannelID: &channelID,
		Title:     title,
		Operation: "conversation",
	}

	var turns []store.Turn
	for i, post := range posts {
		postID := post.Id
		turns = append(turns, store.Turn{
			ID:             fmt.Sprintf("turn-%d", i),
			ConversationID: conversationID,
			PostID:         &postID,
			Role:           "user",
			Content: mustMarshalBlocks(t, []conversation.ContentBlock{
				{Type: conversation.BlockTypeText, Text: stored[post.Id]},
			}),
			Sequence: i + 1,
		})
		e.mockAPI.On("GetPost", post.Id).Return(post, nil).Maybe()
	}
	e.conversationStore.turns[conversationID] = turns
	allowAnyPostLookup(e.mockAPI)
}

func getConversationResponse(t *testing.T, e *TestEnvironment, conversationID, userID string) (int, []byte) {
	t.Helper()

	request := httptest.NewRequest(http.MethodGet, "/conversations/"+conversationID, nil)
	request.Header.Add("Mattermost-User-ID", userID)
	recorder := httptest.NewRecorder()
	e.api.ServeHTTP(&plugin.Context{}, recorder, request)

	resp := recorder.Result()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode, body
}

func TestGetConversationDoesNotServeTextRemovedFromPosts(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	livePost := func(id, rootID, message string) *model.Post {
		return &model.Post{Id: id, UserId: testUserID, ChannelId: testChannelID, RootId: rootID, Message: message}
	}
	deletedPost := func(id, rootID, message string) *model.Post {
		post := livePost(id, rootID, message)
		post.DeleteAt = model.GetMillis()
		return post
	}

	tests := []struct {
		name           string
		conversationID string
		userID         string
		// member is false for a user without read access to the channel.
		member bool
		// agent is the username of the agent the conversation belongs to. It is
		// left empty when no agent is registered for the conversation.
		agent  string
		setup  func(t *testing.T, e *TestEnvironment)
		status int
		// absent are strings that must not appear anywhere in the response body.
		absent []string
		// texts are the expected turn texts, in order, when the request succeeds.
		texts []string
		// wantTitle is the conversation title expected when the request succeeds.
		wantTitle string
	}{
		{
			name:           "text edited out of the root post is absent from the whole body",
			conversationID: "conv-edited",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				anchoredThread(t, e, "conv-edited", "Question about "+secretEditedAway, map[string]string{anchoredUserPostID: secretEditedAway},
					[]*model.Post{livePost(anchoredUserPostID, "", editedReplacement)})
				rootID := anchoredUserPostID
				e.conversationStore.conversations["conv-edited"].RootPostID = &rootID
			},
			status:    http.StatusOK,
			absent:    []string{secretEditedAway},
			texts:     []string{editedReplacement},
			wantTitle: "",
		},
		{
			name:           "deleted mid-thread reply is absent while the root stays readable",
			conversationID: "conv-reply-deleted",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				anchoredThread(t, e, "conv-reply-deleted", "Thread title", map[string]string{
					anchoredUserPostID: threadRootMessage,
					secretReplyPostID:  secretDeletedReply,
				}, []*model.Post{
					livePost(anchoredUserPostID, "", threadRootMessage),
					deletedPost(secretReplyPostID, anchoredUserPostID, secretDeletedReply),
				})
				rootID := anchoredUserPostID
				e.conversationStore.conversations["conv-reply-deleted"].RootPostID = &rootID
			},
			status:    http.StatusOK,
			absent:    []string{secretDeletedReply},
			texts:     []string{threadRootMessage, ""},
			wantTitle: "Thread title",
		},
		{
			name:           "reply that no longer exists is absent from the whole body",
			conversationID: "conv-reply-gone",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				anchoredThread(t, e, "conv-reply-gone", "Thread title", map[string]string{
					anchoredUserPostID: threadRootMessage,
					secretReplyPostID:  secretDeletedReply,
				}, []*model.Post{livePost(anchoredUserPostID, "", threadRootMessage)})
				postID := secretReplyPostID
				e.conversationStore.turns["conv-reply-gone"] = append(e.conversationStore.turns["conv-reply-gone"], store.Turn{
					ID: "turn-gone", ConversationID: "conv-reply-gone", PostID: &postID, Role: "user", Sequence: 2,
					Content: mustMarshalBlocks(t, []conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: secretDeletedReply}}),
				})
			},
			status:    http.StatusOK,
			absent:    []string{secretDeletedReply},
			texts:     []string{threadRootMessage, ""},
			wantTitle: "Thread title",
		},
		{
			name:           "auto-reply thread keeps the post text, not a blank turn",
			conversationID: "conv-auto-reply",
			agent:          "agent",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				anchoredThread(t, e, "conv-auto-reply", "Auto reply title", map[string]string{anchoredUserPostID: "@agent " + threadRootMessage},
					[]*model.Post{livePost(anchoredUserPostID, "", threadRootMessage)})
			},
			status:    http.StatusOK,
			texts:     []string{threadRootMessage},
			wantTitle: "Auto reply title",
		},
		{
			name:           "loop-in thread keeps the post text, not a blank turn",
			conversationID: "conv-loop-in",
			agent:          "other-agent",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				anchoredThread(t, e, "conv-loop-in", "Loop in title", map[string]string{anchoredUserPostID: "@other-agent " + threadRootMessage},
					[]*model.Post{livePost(anchoredUserPostID, "", threadRootMessage)})
			},
			status:    http.StatusOK,
			texts:     []string{threadRootMessage},
			wantTitle: "Loop in title",
		},
		{
			conversationID: "conv-opening-deleted",
			name:           "title written from a deleted opening post is blanked from the whole body",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				anchoredThread(t, e, "conv-opening-deleted", "Question about "+secretEditedAway, map[string]string{
					anchoredUserPostID: secretEditedAway,
					secretReplyPostID:  threadRootMessage,
				}, []*model.Post{
					deletedPost(anchoredUserPostID, "", secretEditedAway),
					livePost(secretReplyPostID, anchoredUserPostID, threadRootMessage),
				})
			},
			status:    http.StatusOK,
			absent:    []string{secretEditedAway},
			texts:     []string{"", threadRootMessage},
			wantTitle: "",
		},
		{
			conversationID: "conv-opening-missing",
			name:           "title written from a missing opening post is blanked from the whole body",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				anchoredThread(t, e, "conv-opening-missing", "Question about "+secretEditedAway, nil, nil)
				postID := anchoredUserPostID
				e.conversationStore.turns["conv-opening-missing"] = []store.Turn{{
					ID: "turn-missing", ConversationID: "conv-opening-missing", PostID: &postID, Role: "user", Sequence: 1,
					Content: mustMarshalBlocks(t, []conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: secretEditedAway}}),
				}}
			},
			status:    http.StatusOK,
			absent:    []string{secretEditedAway},
			texts:     []string{""},
			wantTitle: "",
		},
		{
			conversationID: "conv-lookup-fails",
			name:           "failed post lookup fails the request instead of serving a blanked turn",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				e.mockAPI.On("GetPost", anchoredUserPostID).Return(nil, &model.AppError{
					Id:         "app.post.get.app_error",
					StatusCode: http.StatusInternalServerError,
				}).Maybe()
				anchoredThread(t, e, "conv-lookup-fails", "Lookup", nil, nil)
				postID := anchoredUserPostID
				e.conversationStore.turns["conv-lookup-fails"] = []store.Turn{{
					ID: "turn-lookup", ConversationID: "conv-lookup-fails", PostID: &postID, Role: "user", Sequence: 1,
					Content: mustMarshalBlocks(t, []conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: threadRootMessage}}),
				}}
			},
			status: http.StatusInternalServerError,
			absent: []string{threadRootMessage},
		},
		{
			conversationID: "conv-annotated",
			name:           "web search results of a replaced answer are absent from the whole body",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				e.mockAPI.On("GetPost", anchoredAssistantPostID).Return(&model.Post{
					Id: anchoredAssistantPostID, UserId: testBotUserID, ChannelId: testChannelID, Message: editedReplacement,
				}, nil).Maybe()
				anchoredThread(t, e, "conv-annotated", "Annotated", nil, nil)
				postID := anchoredAssistantPostID
				e.conversationStore.turns["conv-annotated"] = []store.Turn{{
					ID: "turn-annotated", ConversationID: "conv-annotated", PostID: &postID, Role: "assistant", Sequence: 1,
					Content: mustMarshalBlocks(t, []conversation.ContentBlock{
						{Type: conversation.BlockTypeText, Text: secretEditedAway},
						{Type: conversation.BlockTypeAnnotations, WebSearchContext: &conversation.WebSearchContext{
							Results: json.RawMessage(`[{"cited_text":"` + secretDeletedReply + `"}]`),
							Count:   1,
						}},
					}),
				}}
			},
			status:    http.StatusOK,
			absent:    []string{secretEditedAway, secretDeletedReply},
			texts:     []string{editedReplacement},
			wantTitle: "",
		},
		{
			conversationID: "conv-padded-auto-reply",
			agent:          "agent",
			name:           "auto-reply thread whose post has surrounding whitespace keeps its title",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				anchoredThread(t, e, "conv-padded-auto-reply", "Padded title", map[string]string{anchoredUserPostID: "@agent " + threadRootMessage},
					[]*model.Post{livePost(anchoredUserPostID, "", "  "+threadRootMessage+"\n")})
			},
			status:    http.StatusOK,
			texts:     []string{"  " + threadRootMessage + "\n"},
			wantTitle: "Padded title",
		},
		{
			conversationID: "conv-bare-mention",
			agent:          "agent",
			name:           "auto-reply thread whose post has no text keeps its title",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				anchoredThread(t, e, "conv-bare-mention", "File only title", map[string]string{anchoredUserPostID: "@agent"},
					[]*model.Post{livePost(anchoredUserPostID, "", "")})
			},
			status:    http.StatusOK,
			texts:     []string{""},
			wantTitle: "File only title",
		},
		{
			conversationID: "conv-bare-mention-deleted",
			agent:          "agent",
			name:           "title of a deleted post stored as a bare mention is blanked",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				anchoredThread(t, e, "conv-bare-mention-deleted", "Question about "+secretEditedAway, map[string]string{anchoredUserPostID: "@agent"},
					[]*model.Post{deletedPost(anchoredUserPostID, "", "")})
			},
			status:    http.StatusOK,
			absent:    []string{secretEditedAway},
			texts:     []string{""},
			wantTitle: "",
		},
		{
			conversationID: "conv-server-tool",
			name:           "search activity of a replaced answer is absent from the whole body",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				e.mockAPI.On("GetPost", anchoredAssistantPostID).Return(&model.Post{
					Id: anchoredAssistantPostID, UserId: testBotUserID, ChannelId: testChannelID, Message: editedReplacement,
				}, nil).Maybe()
				anchoredThread(t, e, "conv-server-tool", "Search", nil, nil)
				postID := anchoredAssistantPostID
				e.conversationStore.turns["conv-server-tool"] = []store.Turn{{
					ID: "turn-server-tool", ConversationID: "conv-server-tool", PostID: &postID, Role: "assistant", Sequence: 1,
					Content: mustMarshalBlocks(t, []conversation.ContentBlock{
						{Type: conversation.BlockTypeText, Text: secretEditedAway},
						{Type: conversation.BlockTypeServerToolUse, ServerTool: &llm.ServerToolUse{ID: "srv1", Tool: "web_search", Status: "completed", Query: secretDeletedReply}},
					}),
				}}
			},
			status:    http.StatusOK,
			absent:    []string{secretEditedAway, secretDeletedReply},
			texts:     []string{editedReplacement},
			wantTitle: "",
		},
		{
			conversationID: "conv-thinking-and-unknown",
			name:           "reasoning and blocks of an unknown type are absent from a replaced answer",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				e.mockAPI.On("GetPost", anchoredAssistantPostID).Return(&model.Post{
					Id: anchoredAssistantPostID, UserId: testBotUserID, ChannelId: testChannelID, Message: editedReplacement,
				}, nil).Maybe()
				anchoredThread(t, e, "conv-thinking-and-unknown", "Reasoning", nil, nil)
				postID := anchoredAssistantPostID
				e.conversationStore.turns["conv-thinking-and-unknown"] = []store.Turn{{
					ID: "turn-thinking", ConversationID: "conv-thinking-and-unknown", PostID: &postID, Role: "assistant", Sequence: 1,
					Content: mustMarshalBlocks(t, []conversation.ContentBlock{
						{Type: conversation.BlockTypeText, Text: secretEditedAway},
						{Type: conversation.BlockTypeThinking, Text: secretDeletedReply, Signature: "sig-" + secretToken},
						{Type: "future_block_type", Text: "FUTURE-" + secretToken},
					}),
				}}
			},
			status:    http.StatusOK,
			absent:    []string{secretEditedAway, secretDeletedReply, secretToken},
			texts:     []string{editedReplacement},
			wantTitle: "",
		},
		{
			conversationID: "conv-newline-mention",
			name:           "mention followed by a newline is not the plugin's prefix, so the title is blanked",
			userID:         testOtherUserID,
			member:         true,
			agent:          "agent",
			setup: func(t *testing.T, e *TestEnvironment) {
				anchoredThread(t, e, "conv-newline-mention", "Question about "+secretToken, map[string]string{anchoredUserPostID: "@agent\n" + secretToken},
					[]*model.Post{livePost(anchoredUserPostID, "", "")})
			},
			status:    http.StatusOK,
			absent:    []string{secretToken},
			texts:     []string{""},
			wantTitle: "",
		},
		{
			conversationID: "conv-other-mention",
			name:           "a user's own mention of someone else is not the plugin's prefix, so the title is blanked",
			userID:         testOtherUserID,
			member:         true,
			agent:          "agent",
			setup: func(t *testing.T, e *TestEnvironment) {
				anchoredThread(t, e, "conv-other-mention", "Question about "+secretToken, map[string]string{anchoredUserPostID: "@alice hello"},
					[]*model.Post{livePost(anchoredUserPostID, "", "hello")})
			},
			status:    http.StatusOK,
			absent:    []string{secretToken},
			texts:     []string{"hello"},
			wantTitle: "",
		},
		{
			conversationID: "conv-unknown-agent",
			name:           "title is blanked when the conversation's agent cannot be found",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				anchoredThread(t, e, "conv-unknown-agent", "Auto reply title", map[string]string{anchoredUserPostID: "@agent " + threadRootMessage},
					[]*model.Post{livePost(anchoredUserPostID, "", threadRootMessage)})
			},
			status:    http.StatusOK,
			texts:     []string{threadRootMessage},
			wantTitle: "",
		},
		{
			name:           "non-member gets 403 and no turn text",
			conversationID: "conv-nonmember",
			userID:         testOtherUserID,
			member:         false,
			setup: func(t *testing.T, e *TestEnvironment) {
				anchoredThread(t, e, "conv-nonmember", "Question about "+secretEditedAway, map[string]string{anchoredUserPostID: secretEditedAway},
					[]*model.Post{livePost(anchoredUserPostID, "", editedReplacement)})
			},
			status: http.StatusForbidden,
			absent: []string{secretEditedAway, editedReplacement},
		},
		{
			name:           "owner also gets the live edited text and empty text for a deleted post",
			conversationID: "conv-owner",
			userID:         testUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				anchoredThread(t, e, "conv-owner", "Question about "+secretEditedAway, map[string]string{
					anchoredUserPostID: secretEditedAway,
					secretReplyPostID:  secretDeletedReply,
				}, []*model.Post{
					livePost(anchoredUserPostID, "", editedReplacement),
					deletedPost(secretReplyPostID, anchoredUserPostID, secretDeletedReply),
				})
			},
			status:    http.StatusOK,
			absent:    []string{secretEditedAway, secretDeletedReply},
			texts:     []string{editedReplacement, ""},
			wantTitle: "",
		},
		{
			name:           "deleted post drops file and image attachments from the response",
			conversationID: "conv-deleted-files",
			userID:         testUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				e.mockAPI.On("GetPost", anchoredUserPostID).Return(deletedPost(anchoredUserPostID, "", secretEditedAway), nil).Maybe()
				anchoredThread(t, e, "conv-deleted-files", "Files", nil, nil)
				postID := anchoredUserPostID
				e.conversationStore.turns["conv-deleted-files"] = []store.Turn{{
					ID: "turn-files", ConversationID: "conv-deleted-files", PostID: &postID, Role: "user", Sequence: 1,
					Content: mustMarshalBlocks(t, []conversation.ContentBlock{
						{Type: conversation.BlockTypeText, Text: secretEditedAway},
						{Type: conversation.BlockTypeFile, FileID: edgeAnchorFileID, Filename: "secret-" + secretToken + ".txt", MimeType: "text/plain"},
						{Type: conversation.BlockTypeImage, FileID: edgeAnchorImageID, Filename: "shot-" + secretToken + ".png", MimeType: "image/png"},
					}),
				}}
			},
			status:    http.StatusOK,
			absent:    []string{secretEditedAway, secretToken, edgeAnchorFileID, edgeAnchorImageID},
			texts:     []string{""},
			wantTitle: "",
		},
		{
			name:           "streaming turn keeps checkpointed partial text while its post is live",
			conversationID: "conv-streaming-live",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				e.mockAPI.On("GetPost", anchoredAssistantPostID).Return(&model.Post{
					Id: anchoredAssistantPostID, UserId: testBotUserID, ChannelId: testChannelID, Message: "",
				}, nil).Maybe()
				anchoredThread(t, e, "conv-streaming-live", "Streaming", nil, nil)
				postID := anchoredAssistantPostID
				e.conversationStore.turns["conv-streaming-live"] = []store.Turn{{
					ID: "turn-streaming", ConversationID: "conv-streaming-live", PostID: &postID, Role: "assistant", Status: store.TurnStatusStreaming, Sequence: 1,
					Content: mustMarshalBlocks(t, []conversation.ContentBlock{
						{Type: conversation.BlockTypeText, Text: "partial streamed reply"},
					}),
				}}
			},
			status:    http.StatusOK,
			texts:     []string{"partial streamed reply"},
			wantTitle: "Streaming",
		},
		{
			name:           "streaming turn whose post was deleted is cleared",
			conversationID: "conv-streaming-deleted",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				e.mockAPI.On("GetPost", anchoredAssistantPostID).Return(deletedPost(anchoredAssistantPostID, "", ""), nil).Maybe()
				anchoredThread(t, e, "conv-streaming-deleted", "Streaming", nil, nil)
				postID := anchoredAssistantPostID
				e.conversationStore.turns["conv-streaming-deleted"] = []store.Turn{{
					ID: "turn-streaming", ConversationID: "conv-streaming-deleted", PostID: &postID, Role: "assistant", Status: store.TurnStatusStreaming, Sequence: 1,
					Content: mustMarshalBlocks(t, []conversation.ContentBlock{
						{Type: conversation.BlockTypeText, Text: secretEditedAway},
					}),
				}}
			},
			status:    http.StatusOK,
			absent:    []string{secretEditedAway},
			texts:     []string{""},
			wantTitle: "",
		},
		{
			name:           "deleted textless assistant turn drops thinking, annotations, and server-tool blocks",
			conversationID: "conv-deleted-textless",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				e.mockAPI.On("GetPost", anchoredAssistantPostID).Return(deletedPost(anchoredAssistantPostID, "", ""), nil).Maybe()
				anchoredThread(t, e, "conv-deleted-textless", "Tool only", nil, nil)
				postID := anchoredAssistantPostID
				e.conversationStore.turns["conv-deleted-textless"] = []store.Turn{{
					ID: "turn-textless", ConversationID: "conv-deleted-textless", PostID: &postID, Role: "assistant", Sequence: 1,
					Content: mustMarshalBlocks(t, []conversation.ContentBlock{
						{Type: conversation.BlockTypeThinking, Text: secretEditedAway, Signature: "sig-" + secretToken},
						{Type: conversation.BlockTypeServerToolUse, ServerTool: &llm.ServerToolUse{ID: "srv1", Tool: "web_search", Status: "completed", Query: secretDeletedReply}},
						{Type: conversation.BlockTypeToolUse, ID: "tc1", Name: "lookup", Shared: new(true)},
					}),
				}}
			},
			status:    http.StatusOK,
			absent:    []string{secretEditedAway, secretDeletedReply, secretToken},
			texts:     []string{""},
			wantTitle: "",
		},
		{
			name:           "deleted bot post strips preamble and thinking from RunPostID tool-round turns",
			conversationID: "conv-deleted-run-rounds",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				e.mockAPI.On("GetPost", anchoredUserPostID).Return(livePost(anchoredUserPostID, "", threadRootMessage), nil).Maybe()
				e.mockAPI.On("GetPost", anchoredAssistantPostID).Return(deletedPost(anchoredAssistantPostID, anchoredUserPostID, secretDeletedReply), nil).Maybe()
				anchoredThread(t, e, "conv-deleted-run-rounds", "Thread title", nil, nil)
				userPostID := anchoredUserPostID
				botPostID := anchoredAssistantPostID
				e.conversationStore.turns["conv-deleted-run-rounds"] = []store.Turn{
					{
						ID: "turn-u", ConversationID: "conv-deleted-run-rounds", PostID: &userPostID, Role: "user", Sequence: 1,
						Content: mustMarshalBlocks(t, []conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: threadRootMessage}}),
					},
					{
						ID: "turn-round", ConversationID: "conv-deleted-run-rounds", RunPostID: &botPostID, Role: "assistant", Sequence: 2,
						Content: mustMarshalBlocks(t, []conversation.ContentBlock{
							{Type: conversation.BlockTypeThinking, Text: secretToken},
							{Type: conversation.BlockTypeText, Text: secretEditedAway},
							{Type: conversation.BlockTypeToolUse, ID: "tc1", Name: "lookup", Shared: new(true)},
						}),
					},
					{
						ID: "turn-anchor", ConversationID: "conv-deleted-run-rounds", PostID: &botPostID, Role: "assistant", Sequence: 3,
						Content: mustMarshalBlocks(t, []conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: secretDeletedReply}}),
					},
				}
			},
			status:    http.StatusOK,
			absent:    []string{secretEditedAway, secretDeletedReply, secretToken},
			texts:     []string{threadRootMessage, "", ""},
			wantTitle: "Thread title",
		},
		{
			name:           "live unedited empty assistant post keeps stored answer",
			conversationID: "conv-unedited-empty-bot",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				e.mockAPI.On("GetPost", anchoredAssistantPostID).Return(&model.Post{
					Id: anchoredAssistantPostID, UserId: testBotUserID, ChannelId: testChannelID, Message: "", EditAt: 0,
				}, nil).Maybe()
				anchoredThread(t, e, "conv-unedited-empty-bot", "Answer", nil, nil)
				postID := anchoredAssistantPostID
				e.conversationStore.turns["conv-unedited-empty-bot"] = []store.Turn{{
					ID: "turn-bot", ConversationID: "conv-unedited-empty-bot", PostID: &postID, Role: "assistant", Sequence: 1,
					Content: mustMarshalBlocks(t, []conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: storedAssistantTurnText}}),
				}}
			},
			status:    http.StatusOK,
			texts:     []string{storedAssistantTurnText},
			wantTitle: "Answer",
		},
		{
			name:           "assistant post edited to empty clears stored text",
			conversationID: "conv-edited-empty-bot",
			userID:         testOtherUserID,
			member:         true,
			setup: func(t *testing.T, e *TestEnvironment) {
				e.mockAPI.On("GetPost", anchoredAssistantPostID).Return(&model.Post{
					Id: anchoredAssistantPostID, UserId: testBotUserID, ChannelId: testChannelID, Message: "", EditAt: 250,
				}, nil).Maybe()
				anchoredThread(t, e, "conv-edited-empty-bot", "Answer about "+secretEditedAway, nil, nil)
				postID := anchoredAssistantPostID
				e.conversationStore.turns["conv-edited-empty-bot"] = []store.Turn{{
					ID: "turn-bot", ConversationID: "conv-edited-empty-bot", PostID: &postID, Role: "assistant", Sequence: 1,
					Content: mustMarshalBlocks(t, []conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: secretEditedAway}}),
				}}
			},
			status:    http.StatusOK,
			absent:    []string{secretEditedAway},
			texts:     []string{""},
			wantTitle: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := SetupTestEnvironment(t)
			defer e.Cleanup(t)

			if tt.agent != "" {
				e.setupTestBot(llm.BotConfig{Name: tt.agent, DisplayName: tt.agent})
			}
			tt.setup(t, e)
			e.mockAPI.On("HasPermissionToChannel", tt.userID, testChannelID, model.PermissionReadChannelContent).Return(tt.member)
			e.mockAPI.On("GetChannel", testChannelID).Return(&model.Channel{Id: testChannelID, Type: model.ChannelTypePrivate}, nil).Maybe()

			status, body := getConversationResponse(t, e, tt.conversationID, tt.userID)
			require.Equal(t, tt.status, status)
			for _, absent := range tt.absent {
				assert.NotContains(t, string(body), absent)
			}
			if tt.status != http.StatusOK {
				return
			}

			var response ConversationResponse
			require.NoError(t, json.Unmarshal(body, &response))
			require.Len(t, response.Turns, len(tt.texts))
			for i, want := range tt.texts {
				assert.Equal(t, want, textOfTurn(t, response.Turns[i]))
			}
			assert.Equal(t, tt.wantTitle, response.Title)
		})
	}
}

func TestGetConversationOwnerKeepsUnsharedToolsWhenAnchoredPostChanges(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	e := SetupTestEnvironment(t)
	defer e.Cleanup(t)

	channelID := testChannelID
	postID := anchoredAssistantPostID
	e.conversationStore.conversations["conv-owner-tools"] = &store.Conversation{
		ID:        "conv-owner-tools",
		UserID:    testUserID,
		BotID:     testBotUserID,
		ChannelID: &channelID,
		Title:     "Tools",
		Operation: "conversation",
	}
	e.conversationStore.turns["conv-owner-tools"] = []store.Turn{
		{
			ID:             "turn-1",
			ConversationID: "conv-owner-tools",
			PostID:         &postID,
			Role:           "assistant",
			Sequence:       1,
			Content: mustMarshalBlocks(t, []conversation.ContentBlock{
				{Type: conversation.BlockTypeThinking, Text: secretDeletedReply},
				{Type: conversation.BlockTypeText, Text: secretEditedAway},
				{Type: conversation.BlockTypeToolUse, ID: "tc1", Name: "lookup", Input: json.RawMessage(`{"secret":"private-arg"}`), Shared: new(false)},
				{Type: conversation.BlockTypeToolResult, ToolUseID: "tc1", Content: "private-result", Shared: new(false)},
			}),
		},
	}
	e.mockAPI.On("GetPost", postID).Return(&model.Post{
		Id:        postID,
		UserId:    testBotUserID,
		ChannelId: channelID,
		Message:   editedReplacement,
	}, nil).Maybe()
	e.mockAPI.On("HasPermissionToChannel", testUserID, channelID, model.PermissionReadChannelContent).Return(true)

	status, body := getConversationResponse(t, e, "conv-owner-tools", testUserID)
	require.Equal(t, http.StatusOK, status)
	assert.NotContains(t, string(body), secretEditedAway)
	assert.NotContains(t, string(body), secretDeletedReply)

	blocks := turnBlocks(t, body)
	assert.Equal(t, editedReplacement, conversation.TextContent(blocks))
	toolUses := blocksOfType(blocks, conversation.BlockTypeToolUse)
	require.Len(t, toolUses, 1)
	assert.JSONEq(t, `{"secret":"private-arg"}`, string(toolUses[0].Input))
	toolResults := blocksOfType(blocks, conversation.BlockTypeToolResult)
	require.Len(t, toolResults, 1)
	assert.Equal(t, "private-result", toolResults[0].Content)
}
