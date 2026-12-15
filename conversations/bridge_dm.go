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
	"github.com/mattermost/mattermost/server/public/model"
)

// BridgeDMThreadRequest contains parameters for starting a DM conversation
// through the inter-plugin DM bridge endpoint.
type BridgeDMThreadRequest struct {
	Message string
	Title   string
	Context *llm.EmbedContext
}

// BridgeDMThreadResult is returned immediately by HandleBridgeDMThread after
// creating the root user post in the user's DM with the agent.
type BridgeDMThreadResult struct {
	ChannelID  string
	RootPostID string
}

// HandleBridgeDMThread opens the user's DM with bot, posts the initial user
// message (with optional agents_embed_context prop), and creates/streams the
// conversation asynchronously following the same pattern as HandleSearch.
//
// Because the root post is created by a plugin (Mattermost tags it with
// from_plugin=true), Turn 1 runs non-interactively — matching how tool
// approvals and regenerations for Turn 1 resolve the saved root post via
// runInitiator. Subsequent human replies in the thread run interactively.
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
	if req.Context != nil {
		questionPost.AddProp(EmbedContextProp, embedContextPropMap(req.Context))
	}

	policy, err := c.resolveTurnPolicy(ctx, turnRequest{
		bot:     bot,
		user:    user,
		channel: channel,
		trigger: questionPost,
	})
	if err != nil {
		return nil, err
	}
	// Server-started bridge posts are saved by Mattermost with from_plugin=true,
	// so Turn 1 runs non-interactively to stay consistent with approvals and
	// regenerations that reload the saved root post.
	policy.interactive = false

	if dmErr := c.mmClient.DM(user.Id, bot.GetMMBot().UserId, questionPost); dmErr != nil {
		return nil, fmt.Errorf("failed to create question post: %w", dmErr)
	}

	go func() {
		if runErr := c.runBridgeDMThread(ctx, policy, questionPost, req); runErr != nil {
			c.mmClient.LogError("Failed to stream bridge DM thread", "error", runErr, "post_id", questionPost.Id)
		}
	}()

	return &BridgeDMThreadResult{
		ChannelID:  channel.Id,
		RootPostID: questionPost.Id,
	}, nil
}

func (c *Conversations) runBridgeDMThread(
	ctx context.Context,
	policy *turnPolicy,
	questionPost *model.Post,
	req BridgeDMThreadRequest,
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

	llmContext.EmbedContext = c.extractEmbedContext(questionPost)

	var systemPrompt string
	if c.prompts != nil {
		sp, fmtErr := c.prompts.Format(prompts.PromptDirectMessageQuestionSystem, llmContext)
		if fmtErr != nil {
			return fmt.Errorf("failed to format system prompt: %w", fmtErr)
		}
		systemPrompt = sp
	}

	channelID := channel.Id
	questionPostID := questionPost.Id
	created, err := c.convService.CreateConversation(conversation.CreateConversationParams{
		UserID:       user.Id,
		SessionID:    auth.SessionIDFromContext(ctx),
		BotID:        bot.GetMMBot().UserId,
		ChannelID:    &channelID,
		RootPostID:   &questionPostID,
		Title:        req.Title,
		Operation:    llm.OperationConversation,
		SystemPrompt: systemPrompt,
		UserMessage:  questionPost.Message,
		UserPostID:   &questionPostID,
	})
	if err != nil {
		return fmt.Errorf("failed to create conversation: %w", err)
	}

	return c.streamDMConversation(ctx, policy, questionPost, responsePost, progress, llmContext, &DMConversationResult{
		ConversationID:      created.ConversationID,
		IsNew:               true,
		UserTurnID:          created.UserTurnID,
		SkipTitleGeneration: req.Title != "",
	})
}
