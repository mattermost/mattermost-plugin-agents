// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations_test

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const weavePluginOrigin = "plugin://com.mattermost.weave"

func weaveTestTool(bareName string, onCall func(ctx context.Context)) llm.Tool {
	return llm.Tool{
		Name:               llm.NamespaceMCPToolName("weave", bareName),
		Description:        bareName,
		ServerOrigin:       weavePluginOrigin,
		ServerInstructions: "Always inspect the draft before editing.",
		Schema:             llm.NewJSONSchemaFromStruct[struct{}](),
		Resolver: func(ctx context.Context, _ *llm.Context, _ llm.ToolArgumentGetter) (string, error) {
			if onCall != nil {
				onCall(ctx)
			}
			return `{"draft_id":"drf_1"}`, nil
		},
	}
}

func TestHandleBridgeDMThread_PersistsContextPreloadsToolsAndForwardsHeaders(t *testing.T) {
	var (
		mu          sync.Mutex
		seenHeaders []mcp.ConversationHeaders
	)
	recordHeaders := func(ctx context.Context) {
		mu.Lock()
		defer mu.Unlock()
		seenHeaders = append(seenHeaders, mcp.ConversationHeadersFromContext(ctx))
	}

	tools := []llm.Tool{
		weaveTestTool("weave_get_draft", recordHeaders),
		weaveTestTool("weave_validate_draft", recordHeaders),
	}

	turn1ToolCall := dmMakeToolCallStream([]llm.ToolCall{{
		ID:        "tc_1",
		Name:      "weave_get_draft",
		Arguments: json.RawMessage(`{}`),
	}})
	turn1Final := dmMakeTextStream("Loaded your draft.")
	turn2ToolCall := dmMakeToolCallStream([]llm.ToolCall{{
		ID:        "tc_2",
		Name:      "weave_get_draft",
		Arguments: json.RawMessage(`{}`),
	}})
	turn2Final := dmMakeTextStream("Updated on follow-up.")
	regenFinal := dmMakeTextStream("Regenerated answer.")

	env, bot := setupSearchTestEnv(t, tools, nil, turn1ToolCall, turn1Final, turn2ToolCall, turn2Final, regenFinal)
	env.policyChecker.setAutoRun(weavePluginOrigin, "weave_get_draft")
	env.mmClient.onCreatePost = func(p *model.Post) {
		if p.Id == "" {
			p.Id = model.NewId()
		}
	}

	var titleGenCalled atomic.Bool
	env.fakeLLM.onTitle = func() {
		titleGenCalled.Store(true)
	}

	pluginCtx := &store.PluginConversationContext{
		PluginID:             "com.mattermost.weave",
		ResourceType:         "automation_draft",
		ResourceID:           "drf_1",
		SystemPromptAppendix: "Focus on draft drf_1.",
		PreloadedMCPTools: []llm.EnabledMCPTool{
			{ServerOrigin: weavePluginOrigin, ToolName: "weave_get_draft"},
		},
	}

	res, err := env.conversations.HandleBridgeDMThread(context.Background(), bot, env.user, conversations.BridgeDMThreadRequest{
		Message:       "React with an emoji when a message contains a keyword.",
		Title:         "Weave: Untitled draft",
		PluginContext: pluginCtx,
	})
	require.NoError(t, err)
	require.NotEmpty(t, res.ConversationID)
	require.Equal(t, env.channelID, res.ChannelID)
	require.NotEmpty(t, res.RootPostID)

	waitForStreamFinished(t, env)

	// Conversation persists PluginContext, Title, and base SystemPrompt (without baking mutable SystemPromptAppendix).
	conv, err := env.convService.GetConversation(res.ConversationID)
	require.NoError(t, err)
	assert.Equal(t, "Weave: Untitled draft", conv.Title)
	assert.Equal(t, pluginCtx, conv.PluginContext)
	assert.NotEmpty(t, conv.SystemPrompt)
	assert.NotContains(t, conv.SystemPrompt, "Focus on draft drf_1.")

	// Title generation must have been skipped when initial title was provided.
	assert.False(t, titleGenCalled.Load(), "background title generation should be skipped when initial Title is set")

	// Root user post is tagged so MessageHasBeenPosted does not double-process it.
	require.Len(t, env.mmClient.dmPosts, 1)
	rootPost := env.mmClient.dmPosts[0]
	assert.Equal(t, res.RootPostID, rootPost.Id)
	assert.NotNil(t, rootPost.GetProp(conversations.BridgeDMPostProp))
	if env.mmClient.posts == nil {
		env.mmClient.posts = map[string]*model.Post{}
	}
	env.mmClient.posts[rootPost.Id] = rootPost
	env.fakeLLM.mu.Lock()
	callsBefore := len(env.fakeLLM.requests)
	env.fakeLLM.mu.Unlock()
	env.conversations.MessageHasBeenPosted(nil, rootPost)
	env.fakeLLM.mu.Lock()
	assert.Len(t, env.fakeLLM.requests, callsBefore, "MessageHasBeenPosted must ignore bridge DM root post")
	turn1Req := env.fakeLLM.requests[0]
	env.fakeLLM.mu.Unlock()

	// Turn 1 preloaded weave_get_draft, composed SystemPromptAppendix + MCP server instructions, and forwarded conversation headers in runToolLoop.
	require.NotEmpty(t, turn1Req.Posts)
	assert.Equal(t, llm.PostRoleSystem, turn1Req.Posts[0].Role)
	assert.Contains(t, turn1Req.Posts[0].Message, "Focus on draft drf_1.")
	assert.Contains(t, turn1Req.Posts[0].Message, "Always inspect the draft before editing.")
	require.NotNil(t, turn1Req.Context.Tools.GetTool("weave_get_draft"), "weave_get_draft should be preloaded on turn 1")
	require.Nil(t, turn1Req.Context.Tools.GetTool("weave__weave_validate_draft"), "non-preloaded tool should remain unloaded")

	mu.Lock()
	require.Len(t, seenHeaders, 1)
	assert.Equal(t, res.RootPostID, seenHeaders[0].RootPostID)
	assert.Equal(t, env.channelID, seenHeaders[0].ChannelID)
	assert.Equal(t, res.ConversationID, seenHeaders[0].ConversationID)
	assert.NotEmpty(t, seenHeaders[0].ResponsePostID)
	mu.Unlock()

	// Follow-up DM reply must re-apply PreloadedMCPTools and forward conversation headers.
	followUpPost := &model.Post{
		Id:        model.NewId(),
		UserId:    env.userID,
		ChannelId: env.channelID,
		RootId:    res.RootPostID,
		Message:   "Add a condition too.",
	}
	env.mmClient.posts[followUpPost.Id] = followUpPost
	env.conversations.MessageHasBeenPosted(nil, followUpPost)
	waitForStreamFinished(t, env)

	env.fakeLLM.mu.Lock()
	followUpReq := env.fakeLLM.requests[2]
	env.fakeLLM.mu.Unlock()
	require.NotNil(t, followUpReq.Context.Tools.GetTool("weave_get_draft"), "weave_get_draft should be preloaded on follow-up")

	mu.Lock()
	require.Len(t, seenHeaders, 2)
	assert.Equal(t, res.RootPostID, seenHeaders[1].RootPostID)
	assert.Equal(t, env.channelID, seenHeaders[1].ChannelID)
	assert.Equal(t, res.ConversationID, seenHeaders[1].ConversationID)
	assert.NotEmpty(t, seenHeaders[1].ResponsePostID)
	mu.Unlock()

	// Regeneration must also re-apply PreloadedMCPTools via conversationToolOptions.
	var responsePost *model.Post
	for _, p := range env.mmClient.updatedPosts {
		if p.UserId == env.botID && p.RootId == res.RootPostID {
			responsePost = p
		}
	}
	require.NotNil(t, responsePost)
	env.mmClient.posts[responsePost.Id] = responsePost
	require.Eventually(t, func() bool {
		turns, turnErr := env.convService.GetTurns(res.ConversationID)
		if turnErr != nil {
			return false
		}
		for _, turn := range turns {
			if turn.Status == store.TurnStatusStreaming {
				return false
			}
		}
		return true
	}, 2*time.Second, 5*time.Millisecond, "turn should finish streaming before regenerate")
	channel := &model.Channel{Id: env.channelID, Type: model.ChannelTypeDirect, Name: model.GetDMNameFromIds(env.userID, env.botID)}
	require.NoError(t, env.conversations.HandleRegenerate(context.Background(), env.userID, responsePost, channel))
	waitForStreamFinished(t, env)

	env.fakeLLM.mu.Lock()
	regenReq := env.fakeLLM.requests[4]
	env.fakeLLM.mu.Unlock()
	require.NotNil(t, regenReq.Context.Tools.GetTool("weave_get_draft"), "weave_get_draft should be preloaded on regenerate")
}

func TestHandleBridgeDMThread_ToolApprovalForwardsHeadersAndPreloadsTools(t *testing.T) {
	var (
		mu          sync.Mutex
		seenHeaders []mcp.ConversationHeaders
	)
	tools := []llm.Tool{
		weaveTestTool("weave_get_draft", func(ctx context.Context) {
			mu.Lock()
			defer mu.Unlock()
			seenHeaders = append(seenHeaders, mcp.ConversationHeadersFromContext(ctx))
		}),
	}

	// Tool is NOT auto-run, so turn 1 pauses for user approval.
	turn1ToolCall := dmMakeToolCallStream([]llm.ToolCall{{
		ID:        "tc_approve",
		Name:      "weave_get_draft",
		Arguments: json.RawMessage(`{}`),
	}})
	afterApproval := dmMakeTextStream("Approved and done.")

	env, bot := setupSearchTestEnv(t, tools, nil, turn1ToolCall, afterApproval)
	env.mmClient.onCreatePost = func(p *model.Post) {
		if p.Id == "" {
			p.Id = model.NewId()
		}
	}

	res, err := env.conversations.HandleBridgeDMThread(context.Background(), bot, env.user, conversations.BridgeDMThreadRequest{
		Message: "Inspect my draft.",
		Title:   "Weave: Draft",
		PluginContext: &store.PluginConversationContext{
			PluginID: "com.mattermost.weave",
			PreloadedMCPTools: []llm.EnabledMCPTool{
				{ServerOrigin: weavePluginOrigin, ToolName: "weave_get_draft"},
			},
		},
	})
	require.NoError(t, err)
	waitForStreamFinished(t, env)

	var responsePost *model.Post
	for _, p := range env.mmClient.updatedPosts {
		if p.UserId == env.botID && p.RootId == res.RootPostID {
			responsePost = p
		}
	}
	require.NotNil(t, responsePost)
	if env.mmClient.posts == nil {
		env.mmClient.posts = map[string]*model.Post{}
	}
	env.mmClient.posts[res.RootPostID] = env.mmClient.dmPosts[0]
	env.mmClient.posts[responsePost.Id] = responsePost

	// Persist the pending tool_use turn anchored to responsePost (which the real streaming service writes).
	pendingContent, err := json.Marshal([]conversation.ContentBlock{{
		Type:         conversation.BlockTypeToolUse,
		ID:           "tc_approve",
		Name:         "weave_get_draft",
		Input:        json.RawMessage(`{}`),
		Status:       conversation.StatusPending,
		ServerOrigin: weavePluginOrigin,
	}})
	require.NoError(t, err)
	respPostID := responsePost.Id
	require.NoError(t, env.convService.CreateTurnAutoSequence(&store.Turn{
		ID:             model.NewId(),
		ConversationID: res.ConversationID,
		PostID:         &respPostID,
		Role:           "assistant",
		Content:        pendingContent,
		Status:         store.TurnStatusComplete,
		CreatedAt:      model.GetMillis(),
	}))

	channel := &model.Channel{Id: env.channelID, Type: model.ChannelTypeDirect, Name: model.GetDMNameFromIds(env.userID, env.botID)}
	require.NoError(t, env.conversations.HandleToolCall(context.Background(), env.userID, responsePost, channel, []string{"tc_approve"}, nil))
	waitForStreamFinished(t, env)

	mu.Lock()
	require.Len(t, seenHeaders, 1)
	assert.Equal(t, res.RootPostID, seenHeaders[0].RootPostID)
	assert.Equal(t, env.channelID, seenHeaders[0].ChannelID)
	assert.Equal(t, res.ConversationID, seenHeaders[0].ConversationID)
	assert.Equal(t, responsePost.Id, seenHeaders[0].ResponsePostID)
	mu.Unlock()
}

func TestHandleBridgeDMThread_UpdatedPluginContextAppendixPropagatesToFollowUp(t *testing.T) {
	tools := []llm.Tool{
		weaveTestTool("weave_get_draft", nil),
	}
	turn1Final := dmMakeTextStream("Initial answer.")
	turn2Final := dmMakeTextStream("Follow-up answer.")

	env, bot := setupSearchTestEnv(t, tools, nil, turn1Final, turn2Final)
	env.mmClient.onCreatePost = func(p *model.Post) {
		if p.Id == "" {
			p.Id = model.NewId()
		}
	}

	res, err := env.conversations.HandleBridgeDMThread(context.Background(), bot, env.user, conversations.BridgeDMThreadRequest{
		Message: "Help me edit my draft.",
		Title:   "Weave: Draft",
		PluginContext: &store.PluginConversationContext{
			PluginID:             "com.mattermost.weave",
			ResourceType:         "automation_draft",
			ResourceID:           "drf_1",
			SystemPromptAppendix: "Initial appendix for draft drf_1.",
			PreloadedMCPTools: []llm.EnabledMCPTool{
				{ServerOrigin: weavePluginOrigin, ToolName: "weave_get_draft"},
			},
		},
	})
	require.NoError(t, err)
	waitForStreamFinished(t, env)

	env.fakeLLM.mu.Lock()
	require.Len(t, env.fakeLLM.requests, 1)
	turn1System := env.fakeLLM.requests[0].Posts[0].Message
	env.fakeLLM.mu.Unlock()
	assert.Contains(t, turn1System, "Initial appendix for draft drf_1.")

	// Simulate PATCH /bridge/dm/threads/:rootPostId/context updating SystemPromptAppendix before turn 2.
	require.NoError(t, env.convService.UpdateConversationPluginContext(res.ConversationID, &store.PluginConversationContext{
		PluginID:             "com.mattermost.weave",
		ResourceType:         "automation_draft",
		ResourceID:           "drf_2",
		SystemPromptAppendix: "Updated appendix for draft drf_2.",
		PreloadedMCPTools: []llm.EnabledMCPTool{
			{ServerOrigin: weavePluginOrigin, ToolName: "weave_get_draft"},
		},
	}))

	if env.mmClient.posts == nil {
		env.mmClient.posts = map[string]*model.Post{}
	}
	env.mmClient.posts[res.RootPostID] = env.mmClient.dmPosts[0]
	followUpPost := &model.Post{
		Id:        model.NewId(),
		UserId:    env.userID,
		ChannelId: env.channelID,
		RootId:    res.RootPostID,
		Message:   "Now update the trigger.",
	}
	env.mmClient.posts[followUpPost.Id] = followUpPost
	env.conversations.MessageHasBeenPosted(nil, followUpPost)
	waitForStreamFinished(t, env)

	env.fakeLLM.mu.Lock()
	require.Len(t, env.fakeLLM.requests, 2)
	followUpSystem := env.fakeLLM.requests[1].Posts[0].Message
	env.fakeLLM.mu.Unlock()
	assert.Contains(t, followUpSystem, "Updated appendix for draft drf_2.")
	assert.NotContains(t, followUpSystem, "Initial appendix for draft drf_1.")
}

func TestHandleBridgeDMThread_EmptyTitleTriggersBackgroundTitleGeneration(t *testing.T) {
	turn1Final := dmMakeTextStream("Hello from bridge.")

	env, bot := setupSearchTestEnv(t, nil, nil, turn1Final)
	env.mmClient.onCreatePost = func(p *model.Post) {
		if p.Id == "" {
			p.Id = model.NewId()
		}
	}

	var titleGenCalled atomic.Bool
	env.fakeLLM.onTitle = func() {
		titleGenCalled.Store(true)
	}

	res, err := env.conversations.HandleBridgeDMThread(context.Background(), bot, env.user, conversations.BridgeDMThreadRequest{
		Message: "Draft an automation for daily standup reminders.",
		Title:   "",
		PluginContext: &store.PluginConversationContext{
			PluginID: "com.mattermost.weave",
		},
	})
	require.NoError(t, err)
	require.NotEmpty(t, res.ConversationID)
	waitForStreamFinished(t, env)

	assert.Eventually(t, titleGenCalled.Load, 2*time.Second, 10*time.Millisecond,
		"background title generation should run when initial Title is empty")
}
