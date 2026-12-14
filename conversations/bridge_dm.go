// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"fmt"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
)

// BridgeDMThreadRequest contains parameters for starting a DM conversation
// through the inter-plugin DM bridge endpoint.
type BridgeDMThreadRequest struct {
	Message       string
	Title         string
	PluginContext *store.PluginConversationContext
}

// BridgeDMThreadResult is returned immediately by HandleBridgeDMThread after
// creating the root user post and persisting the conversation.
type BridgeDMThreadResult struct {
	ConversationID string
	ChannelID      string
	RootPostID     string
}

// HandleBridgeDMThread opens the user's DM with bot, posts the initial user
// message (tagged so MessageHasBeenPosted does not double-process it), persists
// the conversation with PluginContext and optional Title, and streams the
// assistant response asynchronously. ctx must outlive the HTTP request and
// carry the caller's session ID when available.
func (c *Conversations) HandleBridgeDMThread(
	ctx context.Context,
	bot *bots.Bot,
	user *model.User,
	req BridgeDMThreadRequest,
) (*BridgeDMThreadResult, error) {
	if c.convService == nil {
		return nil, fmt.Errorf("conversation service not configured")
	}

	if err := c.bots.CheckUsageRestrictionsForUser(ctx, bot, user.Id); err != nil {
		return nil, err
	}

	channel, err := c.mmClient.GetDirectChannel(user.Id, bot.GetMMBot().UserId)
	if err != nil {
		return nil, fmt.Errorf("failed to get DM channel: %w", err)
	}

	questionPost := &model.Post{
		UserId:  user.Id,
		Message: req.Message,
	}
	questionPost.AddProp(BridgeDMPostProp, true)

	policy, err := c.resolveTurnPolicy(ctx, turnRequest{
		bot:     bot,
		user:    user,
		channel: channel,
		trigger: questionPost,
	})
	if err != nil {
		return nil, err
	}

	var baseSystemPrompt string
	if c.prompts != nil {
		var baseCtx *llm.Context
		if c.contextBuilder != nil {
			baseCtx = c.contextBuilder.BuildLLMContextUserRequest(bot, user, channel)
		} else {
			baseCtx = &llm.Context{RequestingUser: user, Channel: channel}
		}
		sp, fmtErr := c.prompts.Format(prompts.PromptDirectMessageQuestionSystem, baseCtx)
		if fmtErr != nil {
			return nil, fmt.Errorf("failed to format base system prompt: %w", fmtErr)
		}
		baseSystemPrompt = sp
	}

	if dmErr := c.mmClient.DM(user.Id, bot.GetMMBot().UserId, questionPost); dmErr != nil {
		return nil, fmt.Errorf("failed to create question post: %w", dmErr)
	}

	channelID := channel.Id
	questionPostID := questionPost.Id
	created, err := c.convService.CreateConversation(conversation.CreateConversationParams{
		UserID:        user.Id,
		SessionID:     auth.SessionIDFromContext(ctx),
		BotID:         bot.GetMMBot().UserId,
		ChannelID:     &channelID,
		RootPostID:    &questionPostID,
		Title:         req.Title,
		Operation:     llm.OperationConversation,
		SystemPrompt:  baseSystemPrompt,
		PluginContext: req.PluginContext,
		UserMessage:   questionPost.Message,
		UserPostID:    &questionPostID,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create conversation: %w", err)
	}

	conv, err := c.convService.GetConversation(created.ConversationID)
	if err != nil {
		return nil, fmt.Errorf("failed to load created conversation: %w", err)
	}
	policy.conv = conv

	skipTitleGen := req.Title != ""
	go func() {
		if runErr := c.runBridgeDMThread(ctx, policy, questionPost, created, skipTitleGen); runErr != nil {
			c.mmClient.LogError("Failed to stream bridge DM thread", "error", runErr, "conversation_id", created.ConversationID, "post_id", questionPost.Id)
		}
	}()

	return &BridgeDMThreadResult{
		ConversationID: created.ConversationID,
		ChannelID:      channel.Id,
		RootPostID:     questionPost.Id,
	}, nil
}

func (c *Conversations) runBridgeDMThread(
	ctx context.Context,
	policy *turnPolicy,
	questionPost *model.Post,
	created *conversation.CreateConversationResult,
	skipTitleGen bool,
) (err error) {
	bot, user, channel := policy.bot, policy.user, policy.channel
	responsePost := &model.Post{
		ChannelId: channel.Id,
		RootId:    questionPost.Id,
	}
	if placeholderErr := c.createResponsePlaceholder(bot.GetMMBot().UserId, responsePost, questionPost.Id); placeholderErr != nil {
		return fmt.Errorf("unable to create response placeholder: %w", placeholderErr)
	}
	progress := newResponseProgressReporter(ctx, c.mmClient, responsePost)
	defer progress.Flush()
	progress.Advance(responseProgressCheckingMCP)
	defer func() {
		if err != nil {
			c.failResponsePlaceholder(responsePost, user.Locale)
		}
	}()

	llmContext, err := policy.buildContext(ctx, "Failed to load user tool preferences")
	if err != nil {
		return err
	}
	progress.Advance(responseProgressLoadingConversation)

	if c.prompts != nil {
		systemPrompt, fmtErr := c.prompts.Format(prompts.PromptDirectMessageQuestionSystem, llmContext)
		if fmtErr != nil {
			return fmt.Errorf("failed to format system prompt: %w", fmtErr)
		}
		if updateErr := c.convService.UpdateConversationSystemPrompt(created.ConversationID, systemPrompt); updateErr != nil {
			return fmt.Errorf("failed to persist system prompt: %w", updateErr)
		}
	}

	return c.streamDMConversation(ctx, policy, questionPost, responsePost, progress, llmContext, &DMConversationResult{
		ConversationID:      created.ConversationID,
		IsNew:               true,
		UserTurnID:          created.UserTurnID,
		SkipTitleGeneration: skipTitleGen,
	})
}
