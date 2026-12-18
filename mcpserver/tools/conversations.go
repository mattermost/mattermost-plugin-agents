// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/format"
)

const (
	defaultConversationsLimit        = 20
	maxConversationsLimit            = 100
	maxConversationTitleRunes        = 256
	listAIConversationsDescription   = "List your active AI conversations, most recently updated first."
	getAIConversationDescription     = "Get an AI conversation's metadata and formatted turn history by ID."
	renameAIConversationDescription  = "Rename an active AI conversation you own."
	archiveAIConversationDescription = "Archive an AI conversation you own, hiding it from your list while preserving its Mattermost posts."
)

// ListAIConversationsArgs represents arguments for the list_ai_conversations tool.
type ListAIConversationsArgs struct {
	Limit  int `json:"limit,omitempty" jsonschema:"Maximum conversations to return (default 20, max 100),minimum=1,maximum=100"`
	Offset int `json:"offset,omitempty" jsonschema:"Number of conversations to skip for pagination,minimum=0"`
}

// GetAIConversationArgs represents arguments for the get_ai_conversation tool.
type GetAIConversationArgs struct {
	ConversationID string `json:"conversation_id" resolve:"conversation" jsonschema:"Conversation ID,minLength=26,maxLength=26"`
}

// RenameAIConversationArgs represents arguments for the rename_ai_conversation tool.
type RenameAIConversationArgs struct {
	ConversationID string `json:"conversation_id" resolve:"conversation" jsonschema:"Conversation ID,minLength=26,maxLength=26"`
	Title          string `json:"title" jsonschema:"New conversation title,minLength=1,maxLength=256"`
}

// ArchiveAIConversationArgs represents arguments for the archive_ai_conversation tool.
type ArchiveAIConversationArgs struct {
	ConversationID string `json:"conversation_id" resolve:"conversation" jsonschema:"Conversation ID,minLength=26,maxLength=26"`
}

// getConversationTools returns AI conversation history management tools when
// the in-process Conversations service is wired.
func (p *MattermostToolProvider) getConversationTools() []MCPTool {
	if p.pluginBackends.Conversations == nil {
		return nil
	}
	return []MCPTool{
		mcpReadTool(p, "list_ai_conversations", listAIConversationsDescription, p.toolListAIConversations),
		mcpReadTool(p, "get_ai_conversation", getAIConversationDescription, p.toolGetAIConversation),
		mcpTool(p, "rename_ai_conversation", renameAIConversationDescription, p.toolRenameAIConversation),
		mcpTool(p, "archive_ai_conversation", archiveAIConversationDescription, p.toolArchiveAIConversation),
	}
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (p *MattermostToolProvider) toolListAIConversations(mcpContext *MCPToolContext, args ListAIConversationsArgs) (string, error) {
	if args.Offset < 0 {
		return "", fmt.Errorf("offset must be greater than or equal to 0")
	}
	limit := args.Limit
	if limit <= 0 {
		limit = defaultConversationsLimit
	} else if limit > maxConversationsLimit {
		limit = maxConversationsLimit
	}
	if p.pluginBackends.Conversations == nil {
		return "", fmt.Errorf("conversation history service is not available")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}
	summaries, err := p.pluginBackends.Conversations.ListForUser(mcpContext.Ctx, userID, limit, args.Offset)
	if err != nil {
		return "", fmt.Errorf("failed to list AI conversations: %w", err)
	}
	entries := make([]format.ConversationSummaryEntry, len(summaries))
	for i, s := range summaries {
		entries[i] = format.ConversationSummaryEntry{
			ID:         s.ID,
			Title:      s.Title,
			BotID:      s.BotID,
			ChannelID:  derefString(s.ChannelID),
			RootPostID: derefString(s.RootPostID),
			TurnCount:  s.TurnCount,
			UpdatedAt:  s.UpdatedAt,
		}
	}
	return format.ConversationSummaryList(entries), nil
}

func (p *MattermostToolProvider) toolGetAIConversation(mcpContext *MCPToolContext, args GetAIConversationArgs) (string, error) {
	if err := requireID("conversation_id", args.ConversationID); err != nil {
		return "", err
	}
	if p.pluginBackends.Conversations == nil {
		return "", fmt.Errorf("conversation history service is not available")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}
	detail, err := p.pluginBackends.Conversations.GetForUser(mcpContext.Ctx, userID, args.ConversationID)
	if err != nil {
		return "", fmt.Errorf("failed to get AI conversation: %w", err)
	}
	if detail == nil || detail.Conversation == nil {
		return "", fmt.Errorf("conversation not found")
	}

	isNonRequester := detail.Conversation.UserID == "" || detail.Conversation.UserID != userID
	turnEntries := make([]format.ConversationTurnEntry, len(detail.Turns))
	for i, t := range detail.Turns {
		blocks, parseErr := conversation.UnmarshalBlocks(t.Content)
		if parseErr != nil {
			lines := []string{"[Turn content could not be parsed]"}
			if !isNonRequester {
				lines = []string{string(t.Content)}
			}
			turnEntries[i] = format.ConversationTurnEntry{
				Sequence:  t.Sequence,
				Role:      t.Role,
				Status:    t.Status,
				PostID:    derefString(t.PostID),
				TokensIn:  t.TokensIn,
				TokensOut: t.TokensOut,
				Lines:     lines,
			}
			continue
		}
		if isNonRequester {
			blocks = conversation.FilterForNonRequester(blocks)
		}
		turnEntries[i] = format.ConversationTurnEntry{
			Sequence:  t.Sequence,
			Role:      t.Role,
			Status:    t.Status,
			PostID:    derefString(t.PostID),
			TokensIn:  t.TokensIn,
			TokensOut: t.TokensOut,
			Lines:     formatTurnBlocks(blocks, isNonRequester),
		}
	}

	conv := detail.Conversation
	return format.ConversationDetail(format.ConversationDetailEntry{
		ID:         conv.ID,
		Title:      detail.Title,
		UserID:     conv.UserID,
		BotID:      conv.BotID,
		ChannelID:  derefString(conv.ChannelID),
		RootPostID: derefString(conv.RootPostID),
		Operation:  conv.Operation,
		Archived:   conv.DeleteAt > 0,
		CreatedAt:  conv.CreatedAt,
		UpdatedAt:  conv.UpdatedAt,
		Turns:      turnEntries,
	}), nil
}

func formatTurnBlocks(blocks []conversation.ContentBlock, isNonRequester bool) []string {
	var lines []string
	for _, b := range blocks {
		switch b.Type {
		case conversation.BlockTypeText:
			if b.Text != "" {
				lines = append(lines, b.Text)
			}
		case conversation.BlockTypeThinking:
			if !isNonRequester && b.Text != "" {
				lines = append(lines, "[Reasoning]: "+b.Text)
			}
		case conversation.BlockTypeToolUse:
			header := fmt.Sprintf("[Tool call: %s", b.Name)
			if b.Status != "" {
				header += " (" + b.Status + ")"
			}
			header += "]"
			if len(b.Input) > 0 && string(b.Input) != "null" {
				header += " " + string(b.Input)
			}
			lines = append(lines, header)
		case conversation.BlockTypeToolResult:
			status := b.Status
			if status == "" {
				status = "result"
			}
			if b.Content != "" {
				lines = append(lines, fmt.Sprintf("[Tool result (%s)]: %s", status, b.Content))
			} else {
				lines = append(lines, fmt.Sprintf("[Tool result (%s): private]", status))
			}
		case conversation.BlockTypeFile:
			lines = append(lines, fmt.Sprintf("[File: %s (ID: %s)]", b.Filename, b.FileID))
		case conversation.BlockTypeImage:
			lines = append(lines, fmt.Sprintf("[Image: %s (ID: %s)]", b.Filename, b.FileID))
		case conversation.BlockTypeServerToolUse:
			if b.ServerTool != nil {
				lines = append(lines, fmt.Sprintf("[Server tool: %s]", b.ServerTool.Tool))
			}
		}
	}
	return lines
}

func (p *MattermostToolProvider) toolRenameAIConversation(mcpContext *MCPToolContext, args RenameAIConversationArgs) (string, error) {
	if err := requireID("conversation_id", args.ConversationID); err != nil {
		return "", err
	}
	title := strings.TrimSpace(args.Title)
	if title == "" {
		return "", fmt.Errorf("title must not be empty")
	}
	if !utf8.ValidString(title) || utf8.RuneCountInString(title) > maxConversationTitleRunes {
		return "", fmt.Errorf("title must be valid text of at most %d characters", maxConversationTitleRunes)
	}
	if p.pluginBackends.Conversations == nil {
		return "", fmt.Errorf("conversation history service is not available")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}
	if err := p.pluginBackends.Conversations.RenameForUser(mcpContext.Ctx, userID, args.ConversationID, title); err != nil {
		return "", fmt.Errorf("failed to rename AI conversation: %w", err)
	}
	return fmt.Sprintf("Renamed conversation %s to %q.", args.ConversationID, title), nil
}

func (p *MattermostToolProvider) toolArchiveAIConversation(mcpContext *MCPToolContext, args ArchiveAIConversationArgs) (string, error) {
	if err := requireID("conversation_id", args.ConversationID); err != nil {
		return "", err
	}
	if p.pluginBackends.Conversations == nil {
		return "", fmt.Errorf("conversation history service is not available")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}
	if err := p.pluginBackends.Conversations.ArchiveForUser(mcpContext.Ctx, userID, args.ConversationID); err != nil {
		return "", fmt.Errorf("failed to archive AI conversation: %w", err)
	}
	return fmt.Sprintf("Archived conversation %s.", args.ConversationID), nil
}
