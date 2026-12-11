// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations_test

import (
	"context"
	"sync"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// toolRunIdentity is the part of a tool's llm.Context that plugin MCP calls
// forward as the agent identity.
type toolRunIdentity struct {
	tool           string
	botUserID      string
	conversationID string
	responsePostID string
}

// TestTurnEntryPointToolsSeeAgentIdentity pins that every entry point that
// runs tools hands them the acting bot, the conversation, and the response
// post the run streams into, which plugin MCP servers receive as the agent
// identity headers.
func TestTurnEntryPointToolsSeeAgentIdentity(t *testing.T) {
	for _, entry := range turnEntryPoints {
		t.Run(entry.name, func(t *testing.T) {
			env := setupInvariantEnv(t, policyBotConfig(),
				dmMakeToolCallStream([]llm.ToolCall{policyWeatherCall}),
				dmMakeTextStream("It's sunny"),
			)
			env.checker.setPolicy(policyToolOrigin, policyToolName, mcp.ToolPolicyAutoRunEverywhere)

			var mu sync.Mutex
			var seen []toolRunIdentity
			for i := range env.mcpMgr.tools {
				tool := &env.mcpMgr.tools[i]
				name, resolve := tool.Name, tool.Resolver
				tool.Resolver = func(ctx context.Context, llmContext *llm.Context, args llm.ToolArgumentGetter) (string, error) {
					mu.Lock()
					seen = append(seen, toolRunIdentity{
						tool:           name,
						botUserID:      llmContext.BotUserID,
						conversationID: llmContext.ConversationID,
						responsePostID: llmContext.ResponsePostID,
					})
					mu.Unlock()
					return resolve(ctx, llmContext, args)
				}
			}

			require.NoError(t, entry.seed(t, env)())
			if !entry.noAnswer {
				env.waitForStream(t)
			}

			mu.Lock()
			defer mu.Unlock()
			require.NotEmpty(t, seen, "the entry point must run a tool")
			for _, got := range seen {
				assert.Equal(t, autoReplyBotUserID, got.botUserID, got.tool)
				require.NotEmpty(t, got.conversationID, got.tool)
				conv, err := env.convStore.GetConversation(got.conversationID)
				require.NoError(t, err, got.tool)
				assert.Equal(t, autoReplyBotUserID, conv.BotID, got.tool)
				assert.True(t, responsePostBelongsTo(env, got.responsePostID, got.conversationID),
					"%s: response post %q must be the run's post in conversation %s", got.tool, got.responsePostID, got.conversationID)
			}
		})
	}
}

// responsePostBelongsTo reports whether postID is a post linked to
// conversationID, either seeded or claimed for the run.
func responsePostBelongsTo(env *policyEnv, postID, conversationID string) bool {
	if postID == "" {
		return false
	}
	candidates := append([]*model.Post(nil), env.mmClient.updatedPosts...)
	if seeded, ok := env.mmClient.posts[postID]; ok {
		candidates = append(candidates, seeded)
	}
	for _, post := range candidates {
		if post.Id != postID {
			continue
		}
		if id, _ := post.GetProp(streaming.ConversationIDProp).(string); id == conversationID {
			return true
		}
	}
	return false
}
