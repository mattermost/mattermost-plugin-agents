// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	stdcontext "context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/i18n"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/llmcontext"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi/cluster"
)

const ThreadIDProp = "referenced_thread"
const AnalysisTypeProp = "prompt_type"

// AnalyzedChannelIDProp records the channel a channel analysis post analyzed
// so continuing or regenerating it can re-check access and re-bind the
// analysis tools to it.
const AnalyzedChannelIDProp = "analyzed_channel_id"

// ConfigProvider provides configuration values for conversation behavior
type ConfigProvider interface {
	EnableChannelMentionToolCalling() bool
	AllowNativeWebSearchInChannels() bool
	EnableAmbientAutoReply() bool
	MCP() mcp.Config
}

type Conversations struct {
	prompts           *llm.Prompts
	mmClient          mmapi.Client
	streamingService  streaming.Service
	contextBuilder    *llmcontext.Builder
	bots              *bots.MMBots
	db                *mmapi.DBClient
	licenseChecker    *enterprise.LicenseChecker
	i18n              *i18n.Bundle
	configProvider    ConfigProvider
	toolPolicyChecker mcp.ToolPolicyChecker
	wakeScheduler     WakeScheduler
	mutexAPI          cluster.MutexPluginAPI
	convService       *conversation.Service
	autoReplySettings AutoReplySettings
	meetingSummaries  MeetingSummaryRegenerator
	ambientLimiter    *ambientLimiter

	// rootCtx overrides lifecycle.Context() for approved tool runs. Tests only.
	rootCtx                  stdcontext.Context
	toolRunHeartbeatInterval time.Duration
	activeToolRuns           atomic.Int64

	// resumeWake runs a check-now resume. Production leaves it nil and uses
	// runWake on a goroutine (a full turn must not block the request); tests
	// set it to observe the resume deterministically.
	resumeWake func(WakeJob)
}

// New creates the conversations service. toolPolicyChecker is required: tool
// decisions consult it without a nil check.
func New(
	prompts *llm.Prompts,
	mmClient mmapi.Client,
	streamingService streaming.Service,
	contextBuilder *llmcontext.Builder,
	botsService *bots.MMBots,
	db *mmapi.DBClient,
	licenseChecker *enterprise.LicenseChecker,
	i18nBundle *i18n.Bundle,
	configProvider ConfigProvider,
	toolPolicyChecker mcp.ToolPolicyChecker,
) *Conversations {
	return &Conversations{
		prompts:           prompts,
		mmClient:          mmClient,
		streamingService:  streamingService,
		contextBuilder:    contextBuilder,
		bots:              botsService,
		db:                db,
		licenseChecker:    licenseChecker,
		i18n:              i18nBundle,
		configProvider:    configProvider,
		toolPolicyChecker: toolPolicyChecker,
		ambientLimiter:    newAmbientLimiter(),
	}
}

// SetAutoReplySettings sets the per-channel auto-reply settings lookup.
// The auto-reply feature is disabled when unset.
func (c *Conversations) SetAutoReplySettings(s AutoReplySettings) {
	c.autoReplySettings = s
}

// SetConversationService sets the conversation entity service.
func (c *Conversations) SetConversationService(svc *conversation.Service) {
	c.convService = svc
}

// DMConversationResult is the return value of createOrGetDMConversation.
type DMConversationResult struct {
	ConversationID string
	IsNew          bool
	UserTurnID     string
}

// createOrGetDMConversation creates or retrieves a conversation for a DM.
// Callers without a session fail closed on attachments.
func (c *Conversations) createOrGetDMConversation(
	sessionID string,
	botID string,
	postingUser *model.User,
	channel *model.Channel,
	post *model.Post,
	llmCtx *llm.Context,
) (*DMConversationResult, error) {
	if c.convService == nil {
		return nil, fmt.Errorf("conversation service not configured")
	}
	if llmCtx == nil {
		llmCtx = &llm.Context{}
	}
	if llmCtx.RequestingUser == nil {
		llmCtx.RequestingUser = postingUser
	}
	if llmCtx.Channel == nil {
		llmCtx.Channel = channel
	}

	systemPrompt := ""
	if c.prompts != nil {
		sp, err := llmcontext.ConversationSystemPrompt(c.prompts, llmCtx, time.Now())
		if err != nil {
			return nil, fmt.Errorf("failed to format system prompt: %w", err)
		}
		systemPrompt = sp
	}

	postID := post.Id

	if post.RootId == "" {
		channelID := channel.Id
		result, err := c.convService.CreateConversation(conversation.CreateConversationParams{
			UserID:       postingUser.Id,
			SessionID:    sessionID,
			BotID:        botID,
			ChannelID:    &channelID,
			RootPostID:   &postID,
			Operation:    "conversation",
			SystemPrompt: systemPrompt,
			UserMessage:  post.Message,
			UserPostID:   &postID,
			FileIDs:      post.FileIds,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to create conversation: %w", err)
		}
		return &DMConversationResult{ConversationID: result.ConversationID, IsNew: true, UserTurnID: result.UserTurnID}, nil
	}

	result, err := c.getOrCreateConversation(conversation.GetOrCreateParams{
		UserID:       postingUser.Id,
		SessionID:    sessionID,
		BotID:        botID,
		ChannelID:    channel.Id,
		RootPostID:   post.RootId,
		Operation:    "conversation",
		SystemPrompt: systemPrompt,
		UserMessage:  post.Message,
		UserPostID:   &postID,
		FileIDs:      post.FileIds,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to get or create conversation: %w", err)
	}
	return &DMConversationResult{ConversationID: result.Conversation.ID, IsNew: result.IsNew, UserTurnID: result.UserTurnID}, nil
}

// withProviderWebSearchLicense omits the provider-native web search tool below
// Professional so the request is sent without it. A nil checker fails closed.
func (c *Conversations) withProviderWebSearchLicense(opts []llm.LanguageModelOption) []llm.LanguageModelOption {
	if c.licenseChecker.Allows(enterprise.CapProviderWebSearch) {
		return opts
	}
	return append([]llm.LanguageModelOption{llm.WithSkipNativeWebSearch()}, opts...)
}

// channelMentionToolCallingEnabled reports whether the admin config allows
// tool calling for channel mentions.
func (c *Conversations) channelMentionToolCallingEnabled() bool {
	return c.configProvider != nil && c.configProvider.EnableChannelMentionToolCalling()
}

// ambientAutoReplyEnabled reports whether the admin config allows the
// experimental ambient auto-reply modes.
func (c *Conversations) ambientAutoReplyEnabled() bool {
	return c.configProvider != nil && c.configProvider.EnableAmbientAutoReply()
}
