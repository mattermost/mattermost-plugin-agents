// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package channels

import (
	"cmp"
	stdcontext "context"
	"fmt"
	"slices"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/format"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/postrun"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/toolrunner"
	"github.com/mattermost/mattermost/server/public/model"
)

// RequiredMCPTools are the embedded MCP tools channel analysis binds to the
// analyzed channel.
var RequiredMCPTools = []llm.EnabledMCPTool{
	{ServerOrigin: mcp.EmbeddedClientKey, ToolName: "read_channel"},
	{ServerOrigin: mcp.EmbeddedClientKey, ToolName: "get_channel_info"},
}

// ToolBot returns the bot to load channel-analysis tools for. Channel analysis
// immediately scopes the catalog to bound read-only tools, so the MCP catalog
// is loaded even when the agent uses a narrower allowlist.
func ToolBot(bot *bots.Bot) *bots.Bot {
	cfg := bot.GetConfig()
	if cfg.AutoEnableNewMCPTools {
		return bot
	}
	cfg.AutoEnableNewMCPTools = true
	cfg.EnabledMCPTools = nil
	return bot.WithConfig(cfg)
}

// AnalysisResult is the return type for channel analysis operations.
// It contains the conversation ID (for linking to the post) and the
// final LLM stream to be consumed by the streaming layer.
type AnalysisResult struct {
	ConversationID string
	Stream         *llm.TextStreamResult
	// Done, when set, closes once the analysis' tool runner has exited.
	Done <-chan struct{}
}

type Channels struct {
	llm        llm.LanguageModel
	toolLimits toolrunner.Limits
	prompts    *llm.Prompts
	client     mmapi.Client
	convSvc    *conversation.Service
}

// New creates a channel analyzer that calls llm and runs its tool loop within
// toolLimits, the agent's.
func New(
	llm llm.LanguageModel,
	toolLimits toolrunner.Limits,
	prompts *llm.Prompts,
	client mmapi.Client,
	convSvc *conversation.Service,
) *Channels {
	return &Channels{
		llm:        llm,
		toolLimits: toolLimits,
		prompts:    prompts,
		client:     client,
		convSvc:    convSvc,
	}
}

// AnalyzeChannel uses MCP tools to analyze channel activity based on user request.
// It creates a conversation entity, runs the ToolRunner loop for tool execution,
// persists tool turns, and returns the final stream for the streaming layer.
func (c *Channels) AnalyzeChannel(
	ctx stdcontext.Context,
	context *llm.Context,
	channelID string,
	userID string,
	botID string,
	analysisData map[string]any,
) (*AnalysisResult, error) {
	// Inject analysis data into context for the prompt
	displayName := context.Channel.DisplayName
	if displayName == "" {
		switch context.Channel.Type {
		case model.ChannelTypeDirect:
			displayName = "Direct Message"
		case model.ChannelTypeGroup:
			displayName = "Group Message"
		default:
			displayName = context.Channel.Id
		}
	}

	context.Parameters = map[string]any{
		"Channel": map[string]string{
			"Id":          channelID,
			"DisplayName": displayName,
		},
		"Analysis": analysisData,
	}

	userPrompt := "Please summarize the channel activity as requested."
	operationSubType, _ := analysisData["AnalysisType"].(string)
	if operationSubType == "" {
		operationSubType = llm.TokenUsageUnknown
	}

	if err := bindChannelTools(context, channelID); err != nil {
		return nil, err
	}

	systemPrompt, err := c.prompts.Format(prompts.PromptSummarizeChannelSystem, context)
	if err != nil {
		return nil, fmt.Errorf("failed to format system prompt: %w", err)
	}

	return c.AnalyzeChannelWithRequest(ctx, context, userID, botID, systemPrompt, userPrompt, operationSubType)
}

// bindChannelTools replaces context.Tools with the channel-analysis tools bound
// to channelID so the LLM cannot point them at another channel.
func bindChannelTools(context *llm.Context, channelID string) error {
	readChannel, ok := requiredEmbeddedToolByExactOrBareName(context.Tools, "read_channel")
	if !ok {
		return fmt.Errorf("read_channel tool not available - ensure MCP embedded server is enabled and running")
	}
	getChannelInfo, ok := requiredEmbeddedToolByExactOrBareName(context.Tools, "get_channel_info")
	if !ok {
		return fmt.Errorf("get_channel_info tool not available - ensure MCP embedded server is enabled and running")
	}

	scopedTools := llm.NewToolStore()
	scopedTools.AddTools([]llm.Tool{
		readChannel.WithBoundParams(map[string]any{"channel_id": channelID}),
		getChannelInfo.WithBoundParams(map[string]any{"channel_id": channelID}),
	})
	context.Tools = scopedTools
	return nil
}

func requiredEmbeddedToolByExactOrBareName(store *llm.ToolStore, name string) (llm.Tool, bool) {
	lookup, ok := store.LookupTool(name, mcp.EmbeddedClientKey)
	if !ok {
		return llm.Tool{}, false
	}

	tool := lookup.Tool
	// Channel analysis exposes bound embedded tools under their bare names.
	tool.Name = name
	return tool, true
}

// AnalyzeChannelWithRequest creates a conversation and runs the ToolRunner with
// pre-formatted prompts. This is the core of AnalyzeChannel, split out for
// testability without needing real prompt formatting infrastructure.
// The context must have Tools set to a ToolStore containing the tools to use.
func (c *Channels) AnalyzeChannelWithRequest(
	ctx stdcontext.Context,
	context *llm.Context,
	userID string,
	botID string,
	systemPrompt string,
	userPrompt string,
	operationSubType string,
) (*AnalysisResult, error) {
	// Create conversation entity.
	// Channel analysis is delivered via DM to the requester, so the
	// conversation is owner-only: ChannelID is deliberately not set, making
	// GET /conversations/{id} fall into the threadless (owner-only) branch.
	convResult, err := c.convSvc.CreateConversation(conversation.CreateConversationParams{
		UserID:       userID,
		BotID:        botID,
		Operation:    llm.OperationChannelSummary,
		SystemPrompt: systemPrompt,
		UserMessage:  userPrompt,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create conversation: %w", err)
	}

	// Build CompletionRequest from the conversation turns.
	conv, err := c.convSvc.GetConversation(convResult.ConversationID)
	if err != nil {
		return nil, fmt.Errorf("failed to get conversation: %w", err)
	}

	completionRequest, err := c.convSvc.BuildCompletionRequest(conv, context)
	if err != nil {
		return nil, fmt.Errorf("failed to build completion request: %w", err)
	}
	completionRequest.OperationSubType = operationSubType

	stream, done, err := c.RunAnalysis(ctx, *completionRequest, convResult.ConversationID, "")
	if err != nil {
		return nil, err
	}

	return &AnalysisResult{
		ConversationID: convResult.ConversationID,
		Stream:         stream,
		Done:           done,
	}, nil
}

// BuildRegenerateRequest builds the request that re-runs a channel analysis
// inside its existing conversation from its stored system prompt and user
// turn, with the tools re-bound to channelID. The context must carry the
// unscoped tool store. The conversation is left unchanged; the caller scrubs
// the prior response turns anchored to postID before RunAnalysis.
func (c *Channels) BuildRegenerateRequest(
	context *llm.Context,
	conv *store.Conversation,
	channelID string,
	postID string,
	sessionID string,
) (*llm.CompletionRequest, error) {
	if err := bindChannelTools(context, channelID); err != nil {
		return nil, err
	}
	return c.convSvc.BuildRegenerateRequest(conv, context, postID, conversation.BuildOptions{SessionID: sessionID})
}

// RunAnalysis runs a channel analysis request in conversationID through the
// ToolRunner loop, always approving the bound tools and persisting its tool
// turns, anchored to runPostID, unless the run lost its post. The returned
// channel closes once the tool runner has exited.
func (c *Channels) RunAnalysis(ctx stdcontext.Context, request llm.CompletionRequest, conversationID, runPostID string) (*llm.TextStreamResult, <-chan struct{}, error) {
	runner := toolrunner.New(c.llm, c.toolLimits)
	runResult, err := runner.Run(
		ctx,
		request,
		func(_ llm.ToolCall) bool { return true },
		func(turns []toolrunner.ToolTurn) {
			// The loop saves its rounds when it ends, which a tool that
			// ignores cancellation can delay past the run's loss of its post.
			if postrun.LostPost(ctx) {
				c.client.LogWarn("Run lost its post; its tool rounds were not saved", "conversation_id", conversationID)
				return
			}
			if writeErr := c.convSvc.WriteToolTurns(conversationID, turns, true, runPostID); writeErr != nil {
				c.client.LogError("Failed to write tool turns", "error", writeErr, "conversation_id", conversationID)
			}
		},
		llm.WithReasoningDisabled(),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("tool runner failed: %w", err)
	}
	return runResult.Stream, runResult.Done, nil
}

// IntervalMaxAge bounds how far back an interval summary reads: an older
// start is moved up to this age.
const IntervalMaxAge = 14 * 24 * time.Hour

// IntervalMaxPosts caps the posts an interval summary sends to the model.
// The most recent posts are kept.
const IntervalMaxPosts = 500

// intervalPageSize is how many posts an interval summary reads at a time,
// and intervalMaxPages how many reads it makes at most, so a channel flooded
// with posts it skips (like join/leave messages) ends the read.
const (
	intervalPageSize = 200
	intervalMaxPages = 10
)

// Interval summarizes the channel's posts created since startTime, at most
// IntervalMaxAge back and at most IntervalMaxPosts of them, in a new
// conversation. No tools are used.
func (c *Channels) Interval(
	ctx stdcontext.Context,
	context *llm.Context,
	channelID string,
	userID string,
	botID string,
	startTime int64,
	promptName string,
) (*AnalysisResult, error) {
	startTime = max(startTime, time.Now().Add(-IntervalMaxAge).UnixMilli())
	posts, err := c.intervalPosts(channelID, startTime)
	if err != nil {
		return nil, err
	}

	threadData, err := mmapi.GetMetadataForPosts(c.client, posts)
	if err != nil {
		return nil, err
	}

	formattedThread := format.ThreadData(threadData)

	context.Parameters = map[string]any{
		"Thread": formattedThread,
	}
	systemPrompt, err := c.prompts.Format(promptName, context)
	if err != nil {
		return nil, err
	}

	userPrompt, err := c.prompts.Format(prompts.PromptThreadUser, context)
	if err != nil {
		return nil, err
	}

	return c.IntervalWithRequest(ctx, context, userID, botID, systemPrompt, userPrompt, promptName)
}

// intervalPosts returns, oldest first, the posts of channelID an interval
// summary reads: the IntervalMaxPosts most recent ones created since
// startTime, without deleted posts or system posts (like join/leave
// messages). It reads the channel newest first, since a post edited after
// startTime was not necessarily created after it.
func (c *Channels) intervalPosts(channelID string, startTime int64) (*model.PostList, error) {
	var kept []*model.Post
	seen := make(map[string]bool)
read:
	for page := range intervalMaxPages {
		list, err := c.client.GetPostsForChannel(channelID, page, intervalPageSize)
		if err != nil {
			return nil, err
		}
		posts := list.ToSlice()
		slices.SortFunc(posts, func(a, b *model.Post) int { return cmp.Compare(b.CreateAt, a.CreateAt) })
		for _, post := range posts {
			if post.CreateAt < startTime {
				break read
			}
			// A post created while the channel is read can shift a page.
			if seen[post.Id] || post.DeleteAt != 0 || post.Type != "" {
				continue
			}
			seen[post.Id] = true
			kept = append(kept, post)
			if len(kept) == IntervalMaxPosts {
				break read
			}
		}
		if len(posts) < intervalPageSize {
			break
		}
	}

	slices.Reverse(kept)
	result := model.NewPostList()
	for _, post := range kept {
		result.AddPost(post)
		result.AddOrder(post.Id)
	}
	return result, nil
}

// IntervalWithRequest creates a conversation and runs the LLM with pre-formatted
// prompts. This is the core of Interval, split out for testability without
// needing real post-fetching infrastructure.
func (c *Channels) IntervalWithRequest(
	ctx stdcontext.Context,
	context *llm.Context,
	userID string,
	botID string,
	systemPrompt string,
	userPrompt string,
	promptName string,
) (*AnalysisResult, error) {
	// Create conversation entity. Owner-only (see AnalyzeChannelWithRequest).
	convResult, err := c.convSvc.CreateConversation(conversation.CreateConversationParams{
		UserID:       userID,
		BotID:        botID,
		Operation:    llm.OperationChannelInterval,
		SystemPrompt: systemPrompt,
		UserMessage:  userPrompt,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create conversation: %w", err)
	}

	// Build CompletionRequest from conversation turns.
	conv, err := c.convSvc.GetConversation(convResult.ConversationID)
	if err != nil {
		return nil, fmt.Errorf("failed to get conversation: %w", err)
	}

	completionRequest, err := c.convSvc.BuildCompletionRequest(conv, context)
	if err != nil {
		return nil, fmt.Errorf("failed to build completion request: %w", err)
	}
	completionRequest.OperationSubType = promptName

	resultStream, err := c.llm.ChatCompletion(ctx, *completionRequest, llm.WithToolsDisabled())
	if err != nil {
		return nil, err
	}

	return &AnalysisResult{
		ConversationID: convResult.ConversationID,
		Stream:         resultStream,
	}, nil
}
