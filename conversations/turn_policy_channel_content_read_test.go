// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/model"
)

// TestAnalysisFollowUpRequiresChannelContentPermission pins that re-checking
// an analysis source requires read_channel_content on its private channel:
// read_channel alone, which delegated admin roles hold without membership,
// must not replay the analyzed content.
func TestAnalysisFollowUpRequiresChannelContentPermission(t *testing.T) {
	tests := []struct {
		name            string
		source          analysisSource
		contentDenied   bool
		regenerate      bool
		wantAnswered    bool
		wantPlaceholder string
		wantErr         error
	}{
		{name: "thread follow-up by a channel member", source: analyzedThread, wantAnswered: true},
		{name: "channel follow-up by a channel member", source: analyzedChannel, wantAnswered: true},
		{name: "thread follow-up by a non-member delegated admin role is denied", source: analyzedThread, contentDenied: true, wantPlaceholder: analysisSourceDeniedEN},
		{name: "channel follow-up by a non-member delegated admin role is denied", source: analyzedChannel, contentDenied: true, wantPlaceholder: analysisSourceDeniedEN},
		{name: "thread regenerate by a non-member delegated admin role is denied", source: analyzedThread, contentDenied: true, regenerate: true, wantErr: conversations.ErrAnalysisSourceUnavailable},
		{name: "channel regenerate by a non-member delegated admin role is denied", source: analyzedChannel, contentDenied: true, regenerate: true, wantErr: conversations.ErrAnalysisSourceUnavailable},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := setupPolicyEnv(t, []llm.BotConfig{policyBotConfig(), autoReplySecondBotConfig()}, dmMakeTextStream("follow-up answer"))
			if env.mmClient.channels == nil {
				env.mmClient.channels = map[string]*model.Channel{}
			}
			env.mmClient.channels[policySecretChannel] = &model.Channel{Id: policySecretChannel, TeamId: model.NewId(), Type: model.ChannelTypePrivate}
			env.mmClient.posts[policyThreadPostID] = &model.Post{Id: policyThreadPostID, ChannelId: policySecretChannel, UserId: autoReplyOtherUserID, Message: "secret plans"}
			if tc.contentDenied {
				env.mmClient.contentUnreadableChannels = map[string]bool{policySecretChannel: true}
			}
			analysisPost := env.seedAnalysis(t, tc.source, true)

			if tc.regenerate {
				err := env.conversations.HandleRegenerate(context.Background(), autoReplyUserID, analysisPost, env.dm)
				require.ErrorIs(t, err, tc.wantErr)
				assert.Empty(t, env.llmRequests(), "the analyzed content must not be replayed to the LLM")
				return
			}

			reply := &model.Post{Id: model.NewId(), UserId: autoReplyUserID, ChannelId: env.dm.Id, RootId: analysisPost.Id, Message: "what should we do next?"}
			env.setThread(analysisPost.Id, analysisPost, reply)
			env.conversations.MessageHasBeenPosted(nil, reply)

			if tc.wantAnswered {
				env.waitForStream(t)
				assert.Len(t, env.llmRequests(), 1)
				return
			}
			assert.Empty(t, env.llmRequests(), "the analyzed content must not be replayed to the LLM")
			require.NotEmpty(t, env.mmClient.updatedPosts, "the placeholder must explain why there is no answer")
			assert.Equal(t, tc.wantPlaceholder, env.mmClient.updatedPosts[len(env.mmClient.updatedPosts)-1].Message)
		})
	}
}
