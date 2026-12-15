// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations_test

import (
	"strings"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEmbedContext_DMRootPostValidationAndPromptRendering(t *testing.T) {
	const (
		playbooksID = "playbooks"
		disabledID  = "com.example.disabled"
		notLiveID   = "com.example.notlive"
	)

	newEnv := func(t *testing.T) *dmTestEnv {
		t.Helper()
		env, _ := setupSearchTestEnv(t, nil, nil)
		env.mcpMgr.pluginServers = map[string]mcp.PluginServerConfig{
			playbooksID: {PluginID: playbooksID, Name: "Playbooks", Path: "/mcp", Enabled: true},
			disabledID:  {PluginID: disabledID, Name: "Disabled", Path: "/mcp", Enabled: false},
			notLiveID:   {PluginID: notLiveID, Name: "NotLive", Path: "/mcp", Enabled: true},
		}
		env.mcpMgr.unregisteredPlugins = map[string]bool{
			notLiveID: true,
		}
		return env
	}

	t.Run("valid reference with label renders quoted system prompt line", func(t *testing.T) {
		env := newEnv(t)
		post := &model.Post{
			Id:        model.NewId(),
			ChannelId: env.channelID,
			UserId:    env.userID,
			Message:   "What happened in this run?",
		}
		post.AddProp(conversations.EmbedContextProp, map[string]any{
			"plugin_id":     playbooksID,
			"resource_type": "playbook_run",
			"resource_id":   "k3j9_run-1",
			"label":         "Outage \"123\"\n\r\t\x00\u2028",
		})

		res, err := env.conversations.CreateOrGetDMConversation(env.botID, env.user, env.channel, post, &llm.Context{})
		require.NoError(t, err)

		conv, err := env.convService.GetConversation(res.ConversationID)
		require.NoError(t, err)
		assert.Contains(t, conv.SystemPrompt, `The user started this chat from Playbooks while viewing playbook_run `+"`k3j9_run-1`"+` ("Outage \"123\""). Use its tools to look it up when relevant.`)
	})

	t.Run("valid reference without label omits parens and falls back to plugin_id when Name is empty", func(t *testing.T) {
		env := newEnv(t)
		env.mcpMgr.pluginServers["com.mattermost.weave"] = mcp.PluginServerConfig{
			PluginID: "com.mattermost.weave",
			Name:     "",
			Path:     "/mcp",
			Enabled:  true,
		}
		post := &model.Post{
			Id:        model.NewId(),
			ChannelId: env.channelID,
			UserId:    env.userID,
			Message:   "Inspect draft",
		}
		post.AddProp(conversations.EmbedContextProp, map[string]any{
			"plugin_id":     "com.mattermost.weave",
			"resource_type": "automation_draft",
			"resource_id":   "drf_42",
		})

		res, err := env.conversations.CreateOrGetDMConversation(env.botID, env.user, env.channel, post, &llm.Context{})
		require.NoError(t, err)

		conv, err := env.convService.GetConversation(res.ConversationID)
		require.NoError(t, err)
		assert.Contains(t, conv.SystemPrompt, `The user started this chat from com.mattermost.weave while viewing automation_draft `+"`drf_42`"+`. Use its tools to look it up when relevant.`)
	})

	t.Run("accepts label of exactly 100 runes after stripping control chars", func(t *testing.T) {
		env := newEnv(t)
		label100 := strings.Repeat("é", 100)
		post := &model.Post{
			Id:        model.NewId(),
			ChannelId: env.channelID,
			UserId:    env.userID,
			Message:   "Check run",
		}
		post.AddProp(conversations.EmbedContextProp, map[string]any{
			"plugin_id":     playbooksID,
			"resource_type": "playbook_run",
			"resource_id":   "run1",
			"label":         "\n\t" + label100 + "\r\n",
		})

		res, err := env.conversations.CreateOrGetDMConversation(env.botID, env.user, env.channel, post, &llm.Context{})
		require.NoError(t, err)
		conv, err := env.convService.GetConversation(res.ConversationID)
		require.NoError(t, err)
		assert.Contains(t, conv.SystemPrompt, "The user started this chat from Playbooks")
	})

	t.Run("ignores invalid references", func(t *testing.T) {
		cases := []struct {
			name string
			prop any
		}{
			{
				name: "unregistered plugin",
				prop: map[string]any{"plugin_id": "com.example.unknown", "resource_type": "item", "resource_id": "id1"},
			},
			{
				name: "known but not live registered plugin",
				prop: map[string]any{"plugin_id": notLiveID, "resource_type": "item", "resource_id": "id1"},
			},
			{
				name: "disabled plugin MCP server",
				prop: map[string]any{"plugin_id": disabledID, "resource_type": "item", "resource_id": "id1"},
			},
			{
				name: "invalid resource_type uppercase",
				prop: map[string]any{"plugin_id": playbooksID, "resource_type": "PlaybookRun", "resource_id": "id1"},
			},
			{
				name: "invalid resource_type starts with digit",
				prop: map[string]any{"plugin_id": playbooksID, "resource_type": "1run", "resource_id": "id1"},
			},
			{
				name: "invalid resource_type too long",
				prop: map[string]any{"plugin_id": playbooksID, "resource_type": "a" + strings.Repeat("b", 64), "resource_id": "id1"},
			},
			{
				name: "invalid resource_id with space",
				prop: map[string]any{"plugin_id": playbooksID, "resource_type": "playbook_run", "resource_id": "id 1"},
			},
			{
				name: "invalid resource_id empty",
				prop: map[string]any{"plugin_id": playbooksID, "resource_type": "playbook_run", "resource_id": ""},
			},
			{
				name: "invalid resource_id too long",
				prop: map[string]any{"plugin_id": playbooksID, "resource_type": "playbook_run", "resource_id": strings.Repeat("x", 65)},
			},
			{
				name: "label exceeds 100 runes",
				prop: map[string]any{"plugin_id": playbooksID, "resource_type": "playbook_run", "resource_id": "id1", "label": strings.Repeat("a", 101)},
			},
			{
				name: "non-string field in prop map",
				prop: map[string]any{"plugin_id": playbooksID, "resource_type": "playbook_run", "resource_id": 12345},
			},
			{
				name: "wrong prop type",
				prop: "not-a-map",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				env := newEnv(t)
				post := &model.Post{
					Id:        model.NewId(),
					ChannelId: env.channelID,
					UserId:    env.userID,
					Message:   "hello",
				}
				post.AddProp(conversations.EmbedContextProp, tc.prop)

				res, err := env.conversations.CreateOrGetDMConversation(env.botID, env.user, env.channel, post, &llm.Context{})
				require.NoError(t, err)
				conv, err := env.convService.GetConversation(res.ConversationID)
				require.NoError(t, err)
				assert.NotContains(t, conv.SystemPrompt, "The user started this chat from")
			})
		}
	})

	t.Run("ignores plugin disabled in Mattermost PluginStates", func(t *testing.T) {
		env := newEnv(t)
		env.mmClient.config = &model.Config{
			PluginSettings: model.PluginSettings{
				PluginStates: map[string]*model.PluginState{
					playbooksID: {Enable: false},
				},
			},
		}
		post := &model.Post{
			Id:        model.NewId(),
			ChannelId: env.channelID,
			UserId:    env.userID,
			Message:   "hello",
		}
		post.AddProp(conversations.EmbedContextProp, map[string]any{
			"plugin_id":     playbooksID,
			"resource_type": "playbook_run",
			"resource_id":   "run_1",
		})

		res, err := env.conversations.CreateOrGetDMConversation(env.botID, env.user, env.channel, post, &llm.Context{})
		require.NoError(t, err)
		conv, err := env.convService.GetConversation(res.ConversationID)
		require.NoError(t, err)
		assert.NotContains(t, conv.SystemPrompt, "The user started this chat from")
	})

	t.Run("ignores agents_embed_context on non-root replies and later root post edits", func(t *testing.T) {
		env := newEnv(t)
		rootPost := &model.Post{
			Id:        model.NewId(),
			ChannelId: env.channelID,
			UserId:    env.userID,
			Message:   "First message without embed context",
		}
		env.mmClient.posts = map[string]*model.Post{rootPost.Id: rootPost}
		res1, err := env.conversations.CreateOrGetDMConversation(env.botID, env.user, env.channel, rootPost, &llm.Context{})
		require.NoError(t, err)

		// Later edit to rootPost adding agents_embed_context must not alter the conversation.
		rootPost.AddProp(conversations.EmbedContextProp, map[string]any{
			"plugin_id":     playbooksID,
			"resource_type": "playbook_run",
			"resource_id":   "edited_root",
		})

		replyPost := &model.Post{
			Id:        model.NewId(),
			RootId:    rootPost.Id,
			ChannelId: env.channelID,
			UserId:    env.userID,
			Message:   "Reply trying to inject embed context",
		}
		replyPost.AddProp(conversations.EmbedContextProp, map[string]any{
			"plugin_id":     playbooksID,
			"resource_type": "playbook_run",
			"resource_id":   "injected_1",
			"label":         "Injected",
		})

		llmCtx := &llm.Context{}
		res2, err := env.conversations.CreateOrGetDMConversation(env.botID, env.user, env.channel, replyPost, llmCtx)
		require.NoError(t, err)
		assert.Equal(t, res1.ConversationID, res2.ConversationID)
		assert.Nil(t, llmCtx.EmbedContext)

		conv, err := env.convService.GetConversation(res1.ConversationID)
		require.NoError(t, err)
		assert.NotContains(t, conv.SystemPrompt, "The user started this chat from")
	})
}

func TestDirectMessagePromptTemplate_EmbedContext(t *testing.T) {
	p, err := llm.NewPrompts(prompts.PromptsFolder)
	require.NoError(t, err)

	withLabel, err := p.Format(prompts.PromptDirectMessageQuestionSystem, &llm.Context{
		EmbedContext: &llm.EmbedContext{
			PluginID:     "playbooks",
			PluginName:   "Playbooks",
			ResourceType: "playbook_run",
			ResourceID:   "run_99",
			Label:        "Incident 99",
		},
	})
	require.NoError(t, err)
	assert.Contains(t, withLabel, `The user started this chat from Playbooks while viewing playbook_run `+"`run_99`"+` ("Incident 99"). Use its tools to look it up when relevant.`)

	withoutLabel, err := p.Format(prompts.PromptDirectMessageQuestionSystem, &llm.Context{
		EmbedContext: &llm.EmbedContext{
			PluginID:     "playbooks",
			PluginName:   "Playbooks",
			ResourceType: "playbook_run",
			ResourceID:   "run_99",
		},
	})
	require.NoError(t, err)
	assert.Contains(t, withoutLabel, `The user started this chat from Playbooks while viewing playbook_run `+"`run_99`"+`. Use its tools to look it up when relevant.`)
	assert.NotContains(t, withoutLabel, `("")`)

	withoutEmbed, err := p.Format(prompts.PromptDirectMessageQuestionSystem, &llm.Context{})
	require.NoError(t, err)
	assert.NotContains(t, withoutEmbed, "The user started this chat from")
}
