// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package llmcontext

import (
	stdcontext "context"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// TestScopedChannelTurnRequiresChannelContentPermission pins that a scoped
// channel turn is granted only to a requester who may read the channel's
// content: read_channel alone, which delegated admin roles hold without
// membership, must not mint a session that reads the channel through the bot.
func TestScopedChannelTurnRequiresChannelContentPermission(t *testing.T) {
	tests := []struct {
		name        string
		contentDeny bool
		wantScoped  bool
	}{
		{name: "private channel member is granted", wantScoped: true},
		{name: "private channel non-member delegated admin role is denied", contentDeny: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			minter := &recordingScopedMinter{}
			provider := newScopedCatalogProvider(t, minter, scopedTestMCPCatalog())
			env := defaultScopedTestEnv()
			env.requesterCannotReadContent = tt.contentDeny
			builder, _ := newScopedTestBuilder(t, env, &staticToolProvider{tools: []llm.Tool{testBuiltinTool("web_search")}}, provider)
			bot := newScopedTestBot(scopedTestBotConfig())
			requester := &model.User{Id: model.NewId()}
			channel := &model.Channel{Id: model.NewId(), TeamId: scopedTestTeamID, Type: model.ChannelTypePrivate}

			llmContext := builder.BuildLLMContextUserRequest(bot, requester, channel,
				builder.WithLLMContextScopedChannelTurn(llm.ScopedTurn{TriggerPostID: model.NewId()}),
				builder.WithLLMContextTools(stdcontext.Background(), bot),
			)
			defer llmContext.ReleaseScopedSession()

			if tt.wantScoped {
				assert.True(t, llmContext.ToolsScoped)
				assert.Len(t, minter.userIDs, 1)
				return
			}
			assert.False(t, llmContext.ToolsScoped, "a requester without read_channel_content must not get a scoped turn")
			assert.Empty(t, minter.userIDs, "no session may be minted for a requester without read_channel_content")
			assert.Empty(t, provider.reqs)
		})
	}
}
