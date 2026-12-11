// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeConversationBackend struct {
	listFn    func(ctx context.Context, userID string, limit, offset int) ([]store.ConversationSummary, error)
	getFn     func(ctx context.Context, userID, conversationID string) (*conversation.View, error)
	renameFn  func(ctx context.Context, userID, conversationID, title string) error
	archiveFn func(ctx context.Context, userID, conversationID string) error
}

func (f *fakeConversationBackend) ListForUser(ctx context.Context, userID string, limit, offset int) ([]store.ConversationSummary, error) {
	return f.listFn(ctx, userID, limit, offset)
}

func (f *fakeConversationBackend) GetForUser(ctx context.Context, userID, conversationID string) (*conversation.View, error) {
	return f.getFn(ctx, userID, conversationID)
}

func (f *fakeConversationBackend) RenameForUser(ctx context.Context, userID, conversationID, title string) error {
	return f.renameFn(ctx, userID, conversationID, title)
}

func (f *fakeConversationBackend) ArchiveForUser(ctx context.Context, userID, conversationID string) error {
	return f.archiveFn(ctx, userID, conversationID)
}

func TestConversationTools(t *testing.T) {
	convID := model.NewId()
	botID := model.NewId()
	ownerID := model.NewId()
	otherUserID := model.NewId()
	chanID := model.NewId()

	t.Run("list_ai_conversations defaults and clamps limit", func(t *testing.T) {
		tests := []struct {
			name      string
			args      ListAIConversationsArgs
			wantLimit int
			wantErr   string
		}{
			{name: "default limit 20", args: ListAIConversationsArgs{}, wantLimit: 20},
			{name: "caps limit at 100", args: ListAIConversationsArgs{Limit: 500, Offset: 10}, wantLimit: 100},
			{name: "rejects negative offset", args: ListAIConversationsArgs{Offset: -1}, wantErr: "offset"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				p := newTestProvider(t, "http://example.test")
				p.pluginBackends.Conversations = &fakeConversationBackend{
					listFn: func(_ context.Context, userID string, limit, offset int) ([]store.ConversationSummary, error) {
						assert.Equal(t, ownerID, userID)
						assert.Equal(t, tt.wantLimit, limit)
						assert.Equal(t, tt.args.Offset, offset)
						return []store.ConversationSummary{
							{ID: convID, UserID: ownerID, BotID: botID, Title: "Architecture review", TurnCount: 3},
						}, nil
					},
				}
				out, err := p.toolListAIConversations(&MCPToolContext{Ctx: context.Background(), UserID: ownerID}, tt.args)
				if tt.wantErr != "" {
					require.Error(t, err)
					assert.Contains(t, err.Error(), tt.wantErr)
					return
				}
				require.NoError(t, err)
				assert.Contains(t, out, "Architecture review")
				assert.Contains(t, out, convID)
			})
		}
	})

	t.Run("get_ai_conversation strips reasoning and private tools for non-requester", func(t *testing.T) {
		sharedFalse := false
		assistantBlocks, err := json.Marshal([]conversation.ContentBlock{
			{Type: conversation.BlockTypeThinking, Text: "private chain of thought"},
			{Type: conversation.BlockTypeText, Text: "Public answer"},
			{Type: conversation.BlockTypeToolUse, Name: "read_file", Status: "success", Input: json.RawMessage(`{"secret":"token"}`), Shared: &sharedFalse},
			{Type: conversation.BlockTypeToolResult, Status: "success", Content: "secret file contents", Shared: &sharedFalse},
		})
		require.NoError(t, err)

		detail := &conversation.View{
			Conversation: &store.Conversation{
				ID:        convID,
				UserID:    ownerID,
				BotID:     botID,
				ChannelID: &chanID,
				Title:     "Channel Q&A",
			},
			Turns: []store.Turn{
				{Sequence: 1, Role: "assistant", Status: store.TurnStatusComplete, Content: assistantBlocks},
			},
		}

		p := newTestProvider(t, "http://example.test")
		p.pluginBackends.Conversations = &fakeConversationBackend{
			getFn: func(_ context.Context, _, gotID string) (*conversation.View, error) {
				assert.Equal(t, convID, gotID)
				return detail, nil
			},
		}

		ownerOut, err := p.toolGetAIConversation(&MCPToolContext{Ctx: context.Background(), UserID: ownerID}, GetAIConversationArgs{ConversationID: convID})
		require.NoError(t, err)
		assert.Contains(t, ownerOut, "private chain of thought")
		assert.Contains(t, ownerOut, "secret file contents")
		assert.Contains(t, ownerOut, "Public answer")

		otherOut, err := p.toolGetAIConversation(&MCPToolContext{Ctx: context.Background(), UserID: otherUserID}, GetAIConversationArgs{ConversationID: convID})
		require.NoError(t, err)
		assert.Contains(t, otherOut, "Public answer")
		assert.NotContains(t, otherOut, "private chain of thought")
		assert.NotContains(t, otherOut, "secret file contents")
		assert.NotContains(t, otherOut, `{"secret":"token"}`)
	})

	t.Run("rename_ai_conversation", func(t *testing.T) {
		tests := []struct {
			name    string
			args    RenameAIConversationArgs
			wantErr string
		}{
			{name: "invalid id", args: RenameAIConversationArgs{ConversationID: "bad", Title: "New"}, wantErr: "conversation_id"},
			{name: "blank title", args: RenameAIConversationArgs{ConversationID: convID, Title: "   "}, wantErr: "must not be empty"},
			{name: "too long title", args: RenameAIConversationArgs{ConversationID: convID, Title: strings.Repeat("a", 257)}, wantErr: "at most 256"},
			{name: "valid rename", args: RenameAIConversationArgs{ConversationID: convID, Title: "  Sprint Retro  "}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				p := newTestProvider(t, "http://example.test")
				p.pluginBackends.Conversations = &fakeConversationBackend{
					renameFn: func(_ context.Context, gotUser, gotID, gotTitle string) error {
						assert.Equal(t, ownerID, gotUser)
						assert.Equal(t, convID, gotID)
						assert.Equal(t, "Sprint Retro", gotTitle)
						return nil
					},
				}
				out, err := p.toolRenameAIConversation(&MCPToolContext{Ctx: context.Background(), UserID: ownerID}, tt.args)
				if tt.wantErr != "" {
					require.Error(t, err)
					assert.Contains(t, err.Error(), tt.wantErr)
					return
				}
				require.NoError(t, err)
				assert.Contains(t, out, "Sprint Retro")
			})
		}
	})

	t.Run("archive_ai_conversation", func(t *testing.T) {
		p := newTestProvider(t, "http://example.test")
		p.pluginBackends.Conversations = &fakeConversationBackend{
			archiveFn: func(_ context.Context, gotUser, gotID string) error {
				assert.Equal(t, ownerID, gotUser)
				assert.Equal(t, convID, gotID)
				return nil
			},
		}
		out, err := p.toolArchiveAIConversation(&MCPToolContext{Ctx: context.Background(), UserID: ownerID}, ArchiveAIConversationArgs{ConversationID: convID})
		require.NoError(t, err)
		assert.Contains(t, out, convID)
	})

	t.Run("get_ai_conversation redacts unparseable turn content for non-requesters", func(t *testing.T) {
		otherID := model.NewId()
		rawSecret := json.RawMessage(`{"malformed": "SECRET_THINKING_DATA"`)
		tests := []struct {
			name        string
			convUserID  string
			callerID    string
			wantVisible bool
		}{
			{name: "owner sees raw content", convUserID: ownerID, callerID: ownerID, wantVisible: true},
			{name: "other user gets placeholder", convUserID: ownerID, callerID: otherID, wantVisible: false},
			{name: "empty owner ID fails closed", convUserID: "", callerID: ownerID, wantVisible: false},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				p := newTestProvider(t, "http://example.test")
				p.pluginBackends.Conversations = &fakeConversationBackend{
					getFn: func(context.Context, string, string) (*conversation.View, error) {
						return &conversation.View{
							Conversation: &store.Conversation{ID: convID, UserID: tt.convUserID, BotID: botID},
							Turns:        []store.Turn{{Sequence: 1, Role: "assistant", Content: rawSecret}},
						}, nil
					},
				}
				out, err := p.toolGetAIConversation(&MCPToolContext{Ctx: context.Background(), UserID: tt.callerID}, GetAIConversationArgs{ConversationID: convID})
				require.NoError(t, err)
				if tt.wantVisible {
					assert.Contains(t, out, "SECRET_THINKING_DATA")
				} else {
					assert.NotContains(t, out, "SECRET_THINKING_DATA")
					assert.Contains(t, out, "[Turn content could not be parsed]")
				}
			})
		}
	})
}
