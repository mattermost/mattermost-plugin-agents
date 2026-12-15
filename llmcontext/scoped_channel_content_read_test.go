// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package llmcontext

import (
	stdcontext "context"
	"net/http"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// TestScopedChannelTurnRequiresChannelContentPermission pins that a scoped
// channel turn is granted only to a requester who may read the channel's
// content: read_channel alone, which delegated admin roles hold without
// membership, must not mint a session that reads the channel through the bot,
// and non-member public-channel fallback revalidates live channel state at mint
// time rather than trusting a stale open-channel snapshot.
func TestScopedChannelTurnRequiresChannelContentPermission(t *testing.T) {
	tests := []struct {
		name        string
		channelType model.ChannelType
		contentDeny bool
		liveType    model.ChannelType
		liveErr     *model.AppError
		wantScoped  bool
	}{
		{name: "private channel member is granted", channelType: model.ChannelTypePrivate, wantScoped: true},
		{name: "private channel non-member delegated admin role is denied", channelType: model.ChannelTypePrivate, contentDeny: true, liveType: model.ChannelTypePrivate},
		{name: "public channel non-member when server confirms open is granted", channelType: model.ChannelTypeOpen, contentDeny: true, liveType: model.ChannelTypeOpen, wantScoped: true},
		{name: "stale open channel converted to private on server is denied", channelType: model.ChannelTypeOpen, contentDeny: true, liveType: model.ChannelTypePrivate},
		{name: "channel lookup error fails closed", channelType: model.ChannelTypeOpen, contentDeny: true, liveErr: model.NewAppError("GetChannel", "db_err", nil, "", http.StatusInternalServerError)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			minter := &recordingScopedMinter{}
			provider := newScopedCatalogProvider(t, minter, scopedTestMCPCatalog())
			channelID := model.NewId()
			env := defaultScopedTestEnv()
			env.requesterCannotReadContent = tt.contentDeny
			if tt.liveType != "" {
				env.liveChannel = &model.Channel{Id: channelID, TeamId: scopedTestTeamID, Type: tt.liveType}
			}
			env.liveChannelErr = tt.liveErr
			builder, _ := newScopedTestBuilder(t, env, &staticToolProvider{tools: []llm.Tool{testBuiltinTool("web_search")}}, provider)
			bot := newScopedTestBot(scopedTestBotConfig())
			requester := &model.User{Id: model.NewId()}
			channel := &model.Channel{Id: channelID, TeamId: scopedTestTeamID, Type: tt.channelType}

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
