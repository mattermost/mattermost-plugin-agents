// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations_test

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const weavePluginOrigin = "plugin://com.mattermost.weave"

func weaveTestTool(bareName string, onCall func(ctx context.Context)) llm.Tool {
	return llm.Tool{
		Name:         llm.NamespaceMCPToolName("weave", bareName),
		Description:  bareName,
		ServerOrigin: weavePluginOrigin,
		Schema:       llm.NewJSONSchemaFromStruct[struct{}](),
		Resolver: func(ctx context.Context, _ *llm.Context, _ llm.ToolArgumentGetter) (string, error) {
			if onCall != nil {
				onCall(ctx)
			}
			return `{"draft_id":"drf_1"}`, nil
		},
	}
}

func TestHandleBridgeDMThread_EmbedContextPromptTitleAndHeaders(t *testing.T) {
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
	}

	turn1ToolCall := dmMakeToolCallStream([]llm.ToolCall{{
		ID:        "tc_1",
		Name:      llm.NamespaceMCPToolName("weave", "weave_get_draft"),
		Arguments: json.RawMessage(`{}`),
	}})
	turn1Final := dmMakeTextStream("Loaded your draft.")

	env, bot := setupSearchTestEnv(t, tools, func(cfg *llm.BotConfig) {
		// Disable dynamic tool loading so the tool is directly callable in Turn 1 without search_tools.
		cfg.MCPDynamicToolLoading = false
	}, turn1ToolCall, turn1Final)
	env.mcpMgr.pluginServers = map[string]mcp.PluginServerConfig{
		"com.mattermost.weave": {
			PluginID: "com.mattermost.weave",
			Name:     "Weave",
			Path:     "/mcp",
			Enabled:  true,
		},
	}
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

	res, err := env.conversations.HandleBridgeDMThread(context.Background(), bot, env.user, conversations.BridgeDMThreadRequest{
		Message: "React with an emoji when a message contains a keyword.",
		Title:   "Weave: Untitled draft",
		Context: &llm.EmbedContext{
			PluginID:     "com.mattermost.weave",
			ResourceType: "automation_draft",
			ResourceID:   "drf_1",
			Label:        "Keyword reaction",
		},
	})
	require.NoError(t, err)
	require.Equal(t, env.channelID, res.ChannelID)
	require.NotEmpty(t, res.RootPostID)

	waitForStreamFinished(t, env)

	conv := searchConversation(t, env, res.RootPostID)
	assert.Equal(t, "Weave: Untitled draft", conv.Title)
	assert.Contains(t, conv.SystemPrompt, `The user started this chat from Weave while viewing automation_draft `+"`drf_1`"+` ("Keyword reaction"). Use its tools to look it up when relevant.`)
	assert.False(t, titleGenCalled.Load(), "background title generation should be skipped when initial Title is set")

	// Root user post carries the agents_embed_context prop.
	require.Len(t, env.mmClient.dmPosts, 1)
	rootPost := env.mmClient.dmPosts[0]
	assert.Equal(t, res.RootPostID, rootPost.Id)
	assert.NotNil(t, rootPost.GetProp(conversations.EmbedContextProp))

	// Turn 1 runs non-interactively (consistent with from_plugin=true on the saved root post).
	require.GreaterOrEqual(t, len(env.fakeLLM.requests), 1)
	assert.False(t, env.fakeLLM.requests[0].Context.ToolCatalog.InteractiveUserPresent)

	// Per-request headers contain only RootPostID and ResponsePostID.
	mu.Lock()
	require.Len(t, seenHeaders, 1)
	assert.Equal(t, res.RootPostID, seenHeaders[0].RootPostID)
	assert.NotEmpty(t, seenHeaders[0].ResponsePostID)
	mu.Unlock()
}

func TestHandleBridgeDMThread_GeneratesTitleWhenOmitted(t *testing.T) {
	env, bot := setupSearchTestEnv(t, nil, nil, dmMakeTextStream("Hello!"))
	env.mmClient.onCreatePost = func(p *model.Post) {
		if p.Id == "" {
			p.Id = model.NewId()
		}
	}

	titleDone := make(chan struct{}, 1)
	env.fakeLLM.onTitle = func() {
		select {
		case titleDone <- struct{}{}:
		default:
		}
	}

	res, err := env.conversations.HandleBridgeDMThread(context.Background(), bot, env.user, conversations.BridgeDMThreadRequest{
		Message: "Start a chat without an explicit title.",
	})
	require.NoError(t, err)
	require.NotEmpty(t, res.RootPostID)

	waitForStreamFinished(t, env)
	<-titleDone
}
