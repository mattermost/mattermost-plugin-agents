// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/lifecycle"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/i18n"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/llmcontext"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmtools"
	"github.com/mattermost/mattermost-plugin-agents/v2/postrun"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

const (
	ActivateAIProp   = "activate_ai"
	FromWebhookProp  = "from_webhook"
	FromBotProp      = "from_bot"
	FromPluginProp   = "from_plugin"
	FromOAuthAppProp = "from_oauth_app"
	WranglerProp     = "wrangler"
)

var (
	// ErrNoResponse is returned when no response is posted under a normal condition.
	ErrNoResponse = errors.New("no response")
)

// isAutomatedInvoker returns true when the post originates from automation (bot, webhook,
// plugin, or OAuth app). Used to disable channel tool calling for automated invokers
// since they cannot interactively approve tool calls.
func isAutomatedInvoker(post *model.Post, postingUser *model.User) bool {
	if postingUser != nil && postingUser.IsBot {
		return true
	}
	if post == nil {
		return false
	}
	automationProps := []string{FromWebhookProp, FromPluginProp, FromBotProp, FromOAuthAppProp}
	for _, prop := range automationProps {
		if post.GetProp(prop) != nil {
			return true
		}
	}
	return false
}

// isBotActivateAI is true when a bot account (or from_bot integration post) opts in with activate_ai.
func isBotActivateAI(post *model.Post, postingUser *model.User) bool {
	if post == nil || post.GetProp(ActivateAIProp) == nil {
		return false
	}
	if postingUser != nil && postingUser.IsBot {
		return true
	}
	return post.GetProp(FromBotProp) != nil
}

func (c *Conversations) userMCPPreferenceContextOptions(userID string, logMessage string) []llm.ContextOption {
	if c.contextBuilder == nil || c.mmClient == nil || userID == "" {
		return nil
	}

	prefs, err := mcp.LoadUserPreferences(c.mmClient, userID)
	if err != nil {
		c.mmClient.LogWarn(logMessage, "error", err.Error(), "userID", userID)
		return nil
	}
	if len(prefs.DisabledServers) == 0 {
		return nil
	}

	return []llm.ContextOption{
		c.contextBuilder.WithLLMContextDisabledMCPServers(prefs.DisabledServers),
	}
}

func removePreFilteredMCPServersFromVisibleStore(llmContext *llm.Context) {
	if llmContext == nil || llmContext.Tools == nil || len(llmContext.ToolCatalog.DisabledMCPServerOrigins) == 0 {
		return
	}
	llmContext.Tools.RemoveToolsByServerOrigin(llmContext.ToolCatalog.DisabledMCPServerOrigins)
}

// buildConversationContextWithTools assembles an LLM context for a bot
// interaction in a single pass. It applies user MCP preferences for
// DM/group channels, the caller's extra options, and WithLLMContextTools.
// After the build it also runs the post-build steps that all four
// conversation entry points share (filtered visible-store cleanup for
// DM/group channels).
//
// Pass prefsLogMessage == "" to skip the user MCP preferences lookup.
func (c *Conversations) buildConversationContextWithTools(
	ctx context.Context,
	bot *bots.Bot,
	user *model.User,
	channel *model.Channel,
	prefsLogMessage string,
	extraOpts ...llm.ContextOption,
) *llm.Context {
	isDMOrGroup := channel != nil && (channel.Type == model.ChannelTypeDirect || channel.Type == model.ChannelTypeGroup)

	opts := make([]llm.ContextOption, 0, len(extraOpts)+4)
	// Service account agents use one shared catalog; per-user MCP server preferences don't apply.
	if isDMOrGroup && prefsLogMessage != "" && user != nil && !c.contextBuilder.UsesServiceAccountCatalog(bot) {
		opts = append(opts, c.userMCPPreferenceContextOptions(user.Id, prefsLogMessage)...)
	}
	opts = append(opts, extraOpts...)
	opts = append(opts, c.contextBuilder.WithLLMContextTools(ctx, bot))

	llmContext := c.contextBuilder.BuildLLMContextUserRequest(bot, user, channel, opts...)

	if isDMOrGroup {
		// Pre-build filtering protects strict registries; post-build removal preserves
		// existing visible-store behavior for flag-off contexts.
		removePreFilteredMCPServersFromVisibleStore(llmContext)
	}

	return llmContext
}

func (c *Conversations) MessageHasBeenPosted(pluginContext *plugin.Context, post *model.Post) {
	// Our own posts (response placeholders, streamed replies) never trigger a
	// response. Return before starting a span so each turn does not leave an
	// extra, unlinked trace behind for its placeholder post.
	if c.bots.IsAnyBot(post.UserId) {
		return
	}

	ctx := lifecycle.Context()
	if pluginContext != nil {
		ctx = auth.WithSessionID(ctx, pluginContext.SessionId)
	}
	ctx, span := telemetry.Tracer().Start(ctx, "message has been posted",
		trace.WithAttributes(
			telemetry.PostID.String(post.Id),
			telemetry.ChannelID.String(post.ChannelId),
			telemetry.UserID.String(post.UserId),
		),
	)
	defer span.End()

	if err := c.handleMessages(ctx, post); err != nil {
		if errors.Is(err, ErrNoResponse) {
			c.mmClient.LogDebug(err.Error())
		} else {
			c.mmClient.LogError(err.Error())
		}
	}
}

func (c *Conversations) handleMessages(ctx context.Context, post *model.Post) error {
	// Don't respond to ourselves
	if c.bots.IsAnyBot(post.UserId) {
		return fmt.Errorf("not responding to ourselves: %w", ErrNoResponse)
	}

	// Never respond to remote posts
	if post.RemoteId != nil && *post.RemoteId != "" {
		return fmt.Errorf("not responding to remote posts: %w", ErrNoResponse)
	}

	// Don't respond to system messages; their text can mention agents and trigger replies.
	if post.IsSystemMessage() {
		return fmt.Errorf("not responding to system messages: %w", ErrNoResponse)
	}

	// Wrangler posts should be ignored
	if post.GetProp(WranglerProp) != nil {
		return fmt.Errorf("not responding to wrangler posts: %w", ErrNoResponse)
	}

	// Don't respond to plugins unless they ask for it
	if post.GetProp(FromPluginProp) != nil && post.GetProp(ActivateAIProp) == nil {
		return fmt.Errorf("not responding to plugin posts: %w", ErrNoResponse)
	}

	// Don't respond to webhooks
	if post.GetProp(FromWebhookProp) != nil {
		return fmt.Errorf("not responding to webhook posts: %w", ErrNoResponse)
	}

	channel, err := c.mmClient.GetChannel(post.ChannelId)
	if err != nil {
		return fmt.Errorf("unable to get channel: %w", err)
	}

	postingUser, err := c.mmClient.GetUser(post.UserId)
	if err != nil {
		return err
	}

	// Don't respond to other bots unless they ask for it
	if (postingUser.IsBot || post.GetProp(FromBotProp) != nil) && post.GetProp(ActivateAIProp) == nil {
		return fmt.Errorf("not responding to other bots: %w", ErrNoResponse)
	}

	// Mentioning the agent a DM is with is still a DM turn; mentioning a
	// different agent there is a mention of that agent.
	dmBot := c.bots.GetBotForDMChannel(channel)
	if bot := c.bots.GetBotMentioned(post.Message); bot != nil && (dmBot == nil || bot.GetMMBot().UserId != dmBot.GetMMBot().UserId) {
		err = c.handleMentions(ctx, bot, post, postingUser, channel)
		if errors.Is(err, llmcontext.ErrScopedRequesterCannotReadTeamChannels) {
			// A loop-in is refused by its route's status; a mention has no
			// response, so only the requester is told why.
			c.sendScopedRequesterRefusal(bot, postingUser, post)
		}
		return err
	}

	if dmBot != nil {
		return c.handleDMs(ctx, dmBot, channel, postingUser, post)
	}

	// Per-channel auto-reply handles the no-mention fall-through, and the two
	// features work in tandem. When auto-reply declines for a normal reason
	// (root_posts mode skipping a thread reply, missing license, stale bot),
	// fall through to the reminder so the user still learns that @mentioning
	// the agent works — it does in every one of those cases. A real failure
	// returns without the reminder, and when the ambient classifier
	// deliberately stays silent there is no reminder about the configured
	// agent.
	if setting := c.autoReplySettingForChannel(channel); setting != nil {
		autoReplyErr := c.handleAutoReply(ctx, setting, post, postingUser, channel)
		if errors.Is(autoReplyErr, ErrNoResponse) {
			skipBotID := ""
			if errors.Is(autoReplyErr, errAmbientDeclined) {
				skipBotID = setting.BotID
			}
			c.maybeNotifyAgentMentionNeeded(ctx, post, postingUser, channel, skipBotID)
		}
		return autoReplyErr
	}

	// Reply in a thread that did not @mention an agent: when the previous post
	// was authored by an agent, nudge the user with an ephemeral reminder.
	c.maybeNotifyAgentMentionNeeded(ctx, post, postingUser, channel, "")

	return nil
}

func (c *Conversations) handleMentions(ctx context.Context, bot *bots.Bot, post *model.Post, postingUser *model.User, channel *model.Channel) error {
	policy, policyErr := c.resolveTurnPolicy(ctx, turnRequest{bot: bot, user: postingUser, channel: channel, trigger: post})
	if policyErr != nil {
		if _, ok := errors.AsType[*enterprise.LicenseError](policyErr); ok {
			c.postMultiplayerChannelsUnavailable(bot, channel, post)
			return fmt.Errorf("%w: %w", policyErr, ErrNoResponse)
		}
		if errors.Is(policyErr, llmcontext.ErrScopedRequesterCannotReadTeamChannels) {
			return fmt.Errorf("%w: %w", policyErr, ErrNoResponse)
		}
		return policyErr
	}
	return c.respondToMention(ctx, policy, post)
}

// respondToMention answers post, which mentions policy's agent, in its
// thread. The policy must have been resolved for post. A channel mention's
// answer is channel-visible, so any tool_result content the requester kept
// private is redacted before it reaches the LLM: BuildChannelMentionRequest
// redacts by default and this path never opts in to AllowUnsharedToolContent.
func (c *Conversations) respondToMention(ctx context.Context, policy *turnPolicy, post *model.Post) (err error) {
	bot, postingUser, channel := policy.bot, policy.user, policy.channel
	r, err := c.startReply(ctx, bot, channel.Id, threadRootID(post), post.Id)
	if err != nil {
		return err
	}
	defer func() { c.endReply(r, err, false, postingUser.Locale) }()

	return c.answer(ctx, newTurn{
		policy:          policy,
		trigger:         post,
		reply:           r,
		prefsLogMessage: "Failed to load user tool preferences",
		conversation: func(ctx context.Context, llmContext *llm.Context) (*turnConversation, error) {
			// The system prompt can reference .Tools and .DisabledTools.
			systemPrompt, fmtErr := llmcontext.ConversationSystemPrompt(c.prompts, llmContext, time.Now())
			if fmtErr != nil {
				return nil, fmt.Errorf("failed to format system prompt: %w", fmtErr)
			}
			userPostID := post.Id
			result, convErr := c.getOrCreateConversation(conversation.GetOrCreateParams{
				UserID:       postingUser.Id,
				SessionID:    auth.SessionIDFromContext(ctx),
				BotID:        bot.GetMMBot().UserId,
				ChannelID:    channel.Id,
				RootPostID:   r.post.RootId,
				Operation:    "conversation",
				SystemPrompt: systemPrompt,
				UserMessage:  post.Message,
				UserPostID:   &userPostID,
				FileIDs:      post.FileIds,
			})
			if convErr != nil {
				return nil, fmt.Errorf("failed to get or create conversation: %w", convErr)
			}
			return &turnConversation{conv: result.Conversation, userTurnID: result.UserTurnID, isNew: result.IsNew}, nil
		},
		build: func(ctx context.Context, conv *store.Conversation, llmContext *llm.Context) (*llm.CompletionRequest, error) {
			threadData, threadErr := mmapi.GetThreadData(c.mmClient, r.post.RootId)
			if threadErr != nil {
				return nil, fmt.Errorf("failed to get thread data: %w", threadErr)
			}
			return c.convService.BuildChannelMentionRequest(conv, llmContext, threadData, conversation.BuildOptions{
				SessionID:      auth.SessionIDFromContext(ctx),
				ResponsePostID: r.post.Id,
			})
		},
	})
}

// existingThreadConversationID returns the ID of the conversation the thread
// rooted at rootID already has with bot, or "" when there is none yet.
func (c *Conversations) existingThreadConversationID(bot *bots.Bot, user *model.User, rootID string) string {
	if c.convService == nil || rootID == "" {
		return ""
	}
	conv, err := c.convService.GetConversationByThread(rootID, bot.GetMMBot().UserId, user.Id)
	if err != nil {
		c.mmClient.LogWarn("Failed to look up the thread's conversation for a scoped turn", "root_id", rootID, "error", err.Error())
		return ""
	}
	if conv == nil {
		return ""
	}
	return conv.ID
}

func (c *Conversations) handleDMs(ctx context.Context, bot *bots.Bot, channel *model.Channel, postingUser *model.User, post *model.Post) (err error) {
	policy, policyErr := c.resolveTurnPolicy(ctx, turnRequest{bot: bot, user: postingUser, channel: channel, trigger: post})
	if errors.Is(policyErr, bots.ErrUsageRestriction) {
		return policyErr
	}
	if errors.Is(policyErr, conversation.ErrRootPostDeleted) {
		return fmt.Errorf("%w: %w", policyErr, ErrNoResponse)
	}

	r, err := c.startReply(ctx, bot, channel.Id, threadRootID(post), post.Id)
	if err != nil {
		return err
	}
	explained := false
	defer func() { c.endReply(r, err, explained, postingUser.Locale) }()
	if errors.Is(policyErr, ErrAnalysisSourceUnavailable) {
		c.setPlaceholderMessage(r.post, postingUser.Locale, "agents.analysis_source_unavailable",
			"I can't continue this conversation because you no longer have access to what it is about.")
		explained = true
		return fmt.Errorf("%w: %w", policyErr, ErrNoResponse)
	}
	if policyErr != nil {
		return policyErr
	}

	var contextOpts []llm.ContextOption
	if webSearchParams := c.extractWebSearchContext(post); len(webSearchParams) > 0 {
		contextOpts = append(contextOpts, c.contextBuilder.WithLLMContextParameters(webSearchParams))
	}
	return c.answer(ctx, newTurn{
		policy:          policy,
		trigger:         post,
		reply:           r,
		prefsLogMessage: "Failed to load user tool preferences",
		contextOpts:     contextOpts,
		conversation: func(ctx context.Context, llmContext *llm.Context) (*turnConversation, error) {
			result, convErr := c.createOrGetDMConversation(auth.SessionIDFromContext(ctx), bot.GetMMBot().UserId, postingUser, channel, post, llmContext)
			if convErr != nil {
				return nil, fmt.Errorf("unable to create DM conversation: %w", convErr)
			}
			// The turn was accepted, and its conversation activated, before
			// this runs. If the owner archives it in the meantime the reply
			// still completes on the archived row; it is not restored.
			conv, getErr := c.convService.GetConversationIncludingArchived(result.ConversationID)
			if getErr != nil {
				return nil, fmt.Errorf("failed to get conversation: %w", getErr)
			}
			return &turnConversation{conv: conv, userTurnID: result.UserTurnID, isNew: result.IsNew}, nil
		},
		build: c.buildDMRequest,
	})
}

// buildDMRequest builds a DM turn's request from its conversation, whose
// turns hold every post of the DM.
func (c *Conversations) buildDMRequest(ctx context.Context, conv *store.Conversation, llmContext *llm.Context) (*llm.CompletionRequest, error) {
	return c.convService.BuildCompletionRequest(conv, llmContext, conversation.BuildOptions{
		SessionID:      auth.SessionIDFromContext(ctx),
		ResponsePostID: llmContext.ResponsePostID,
	})
}

func ensureDMWebSearchTracking(llmContext *llm.Context) {
	if llmContext == nil {
		return
	}
	if llmContext.Parameters == nil {
		llmContext.Parameters = make(map[string]any)
	}
	if _, hasCount := llmContext.Parameters[mmtools.WebSearchCountKey]; !hasCount {
		llmContext.Parameters[mmtools.WebSearchCountKey] = 0
	}
	if _, hasQueries := llmContext.Parameters[mmtools.WebSearchExecutedQueriesKey]; !hasQueries {
		llmContext.Parameters[mmtools.WebSearchExecutedQueriesKey] = []string{}
	}
}

// agentRunInfo identifies the turn an agent run answers.
type agentRunInfo struct {
	convID     string
	userTurnID string
	bot        *bots.Bot
	post       *model.Post // the user's post
	response   *model.Post // the bot's response placeholder
}

// startAgentRunSpan anchors this run's trace to the initiating user turn ID so
// cross-node resumes can reproduce the same TraceID, and links to the previous
// user turn (if any) so Tempo renders a clickable jump from this trace back to
// the prior invocation. The run is also linked to the span active in ctx (the
// message hook), and that span records the run's trace ID, so either one leads
// to the other. Progress events recorded so far move onto the run span. The
// caller must End the returned span.
func (c *Conversations) startAgentRunSpan(ctx context.Context, info agentRunInfo, progress *responseProgressReporter) (context.Context, trace.Span) {
	hookSpan := trace.SpanFromContext(ctx)
	links := []trace.Link{}
	if hookSC := hookSpan.SpanContext(); hookSC.IsValid() {
		links = append(links, trace.Link{SpanContext: hookSC})
	}
	if prev, prevErr := c.convService.GetPreviousUserTurn(info.convID, info.userTurnID); prevErr == nil && prev != nil {
		links = append(links, trace.Link{SpanContext: telemetry.SpanContextForTurn(prev.ID)})
	}

	attrs := []attribute.KeyValue{
		telemetry.ConversationID.String(info.convID),
		telemetry.UserTurnID.String(info.userTurnID),
	}
	if info.post != nil {
		attrs = append(attrs,
			telemetry.PostID.String(info.post.Id),
			telemetry.ChannelID.String(info.post.ChannelId),
			telemetry.UserID.String(info.post.UserId),
		)
	}
	if info.response != nil {
		attrs = append(attrs, telemetry.ResponsePostID.String(info.response.Id))
		rootID := info.response.RootId
		if rootID == "" {
			rootID = info.response.Id
		}
		attrs = append(attrs, telemetry.ThreadRootPostID.String(rootID))
	}
	if info.bot != nil {
		attrs = append(attrs,
			telemetry.AgentID.String(info.bot.GetMMBot().UserId),
			telemetry.AgentName.String(info.bot.GetMMBot().Username),
		)
	}

	ctx = telemetry.WithTurnID(ctx, info.userTurnID)
	ctx, span := telemetry.Tracer().Start(ctx, "agent run",
		trace.WithNewRoot(),
		trace.WithLinks(links...),
		trace.WithAttributes(attrs...),
	)
	hookSpan.SetAttributes(
		telemetry.ConversationID.String(info.convID),
		telemetry.UserTurnID.String(info.userTurnID),
		telemetry.RunTraceID.String(span.SpanContext().TraceID().String()),
	)
	if progress != nil {
		progress.AttachSpan(span)
	}
	return ctx, span
}

// cloneWithAgentMention clones post and rewrites its message to lead with the
// agent's @mention, preserving the original text. Used to synthesize a mention
// so a post can be routed through handleMentions.
func cloneWithAgentMention(post *model.Post, botUsername string) *model.Post {
	mentionPost := post.Clone()
	mentionPost.Message = "@" + botUsername
	if message := strings.TrimSpace(post.Message); message != "" {
		mentionPost.Message += " " + message
	}
	return mentionPost
}

func (c *Conversations) createResponsePlaceholder(botID string, post *model.Post, respondingToPostID string) error {
	streaming.ModifyPostForBot(botID, post, respondingToPostID)
	return c.mmClient.CreatePost(post)
}

// claimResponsePost acquires a new response post for a run and only then
// links it to its conversation (see answer).
func (c *Conversations) claimResponsePost(ctx context.Context, post *model.Post, conversationID string) (*postrun.Run, error) {
	run, err := c.postRuns().Acquire(ctx, post.Id)
	if err != nil {
		return nil, fmt.Errorf("failed to reserve response post: %w", err)
	}
	if err := c.linkResponsePost(post, conversationID); err != nil {
		run.Close()
		return nil, err
	}
	return run, nil
}

func (c *Conversations) failResponsePlaceholder(post *model.Post, userLocale string) {
	c.setPlaceholderMessage(post, userLocale, "agents.stream_to_post_access_llm_error",
		"Sorry! An error occurred while accessing the LLM. See server logs for details.")
}

func (c *Conversations) setPlaceholderMessage(post *model.Post, userLocale, messageID, fallback string) {
	message := fallback
	if c.i18n != nil {
		T := i18n.LocalizerFunc(c.i18n, c.fallbackLocale(userLocale))
		message = T(messageID, fallback)
	}
	post.Message = message
	if err := c.mmClient.UpdatePost(post); err != nil {
		c.mmClient.LogError("Failed to update response placeholder", "error", err)
	}
}

// responseLocale is the locale of a reply to postingUser in channel: theirs
// in their DM with the bot, the server's where others read it.
func (c *Conversations) responseLocale(postingUser *model.User, channel *model.Channel) string {
	if channel != nil && channel.Type == model.ChannelTypeDirect {
		return c.dmLocale(postingUser)
	}
	return c.fallbackLocale("")
}

// dmLocale is the locale of a reply in user's DM with the bot.
func (c *Conversations) dmLocale(user *model.User) string {
	if user == nil {
		return c.fallbackLocale("")
	}
	return c.fallbackLocale(user.Locale)
}

// postMultiplayerChannelsUnavailable replies in the thread as the agent so
// everyone in the channel sees why it did not answer. The reply uses the
// server locale because it is visible to the whole channel.
func (c *Conversations) postMultiplayerChannelsUnavailable(bot *bots.Bot, channel *model.Channel, post *model.Post) {
	if c.mmClient == nil || bot == nil || channel == nil || post == nil {
		return
	}

	fallback := "Agents can reply in channels and group messages on Mattermost Professional and above. You can still chat with me in a direct message."
	message := fallback
	if c.i18n != nil {
		T := i18n.LocalizerFunc(c.i18n, c.fallbackLocale(""))
		message = T("agents.multiplayer_channels_requires_professional", fallback)
	}

	rootID := post.RootId
	if rootID == "" {
		rootID = post.Id
	}
	reply := &model.Post{
		UserId:    bot.GetMMBot().UserId,
		ChannelId: channel.Id,
		RootId:    rootID,
		Message:   message,
	}
	if err := c.mmClient.CreatePost(reply); err != nil {
		c.mmClient.LogError("Failed to post multiplayer availability reply", "error", err.Error())
	}
}

// sendScopedRequesterRefusal tells the requester, and only them, why the
// agent did not answer their mention: in scoped channel mode it serves only
// people who can read the team's public channels.
func (c *Conversations) sendScopedRequesterRefusal(bot *bots.Bot, requester *model.User, post *model.Post) {
	c.sendRequesterNotice(bot, requester, post, "agents.scoped_requester_cannot_read_team_channels",
		"I can't answer you in this channel. Here I only work for people who can read the team's public channels.")
}

// sendRequesterNotice sends requester, and only them, the message messageID
// from bot in post's thread, in their language.
func (c *Conversations) sendRequesterNotice(bot *bots.Bot, requester *model.User, post *model.Post, messageID, fallback string) {
	if c.mmClient == nil || bot == nil || requester == nil || post == nil {
		return
	}
	message := fallback
	if c.i18n != nil {
		T := i18n.LocalizerFunc(c.i18n, c.fallbackLocale(requester.Locale))
		message = T(messageID, fallback)
	}
	reply := &model.Post{
		UserId:    bot.GetMMBot().UserId,
		ChannelId: post.ChannelId,
		RootId:    cmp.Or(post.RootId, post.Id),
		Message:   message,
	}
	c.mmClient.SendEphemeralPost(requester.Id, reply)
}

func (c *Conversations) fallbackLocale(userLocale string) string {
	if userLocale != "" {
		return userLocale
	}
	if c.mmClient != nil {
		if config := c.mmClient.GetConfig(); config != nil && config.LocalizationSettings.DefaultServerLocale != nil && *config.LocalizationSettings.DefaultServerLocale != "" {
			return *config.LocalizationSettings.DefaultServerLocale
		}
	}
	return "en"
}
