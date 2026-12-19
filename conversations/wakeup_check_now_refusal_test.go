// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations_test

import (
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// TestCheckNowRefusalTellsTheRequester pins that a check-now click whose
// resume the turn policy refuses tells the requester why, and only them, in
// the wait's thread: the click consumed the wait, so it would otherwise end
// with no answer. A scheduled wake that is refused tells no one.
func TestCheckNowRefusalTellsTheRequester(t *testing.T) {
	refusals := []struct {
		name string
		cfg  func() llm.BotConfig
		// refuse makes the turn policy refuse the requester once the wait is
		// pending.
		refuse      func(t *testing.T, env *policyEnv)
		wantMessage string
	}{
		{
			name: "the agent blocks the requester",
			cfg: func() llm.BotConfig {
				cfg := policyBotConfig()
				cfg.UserAccessLevel = llm.UserAccessLevelBlock
				cfg.UserIDs = []string{autoReplyUserID}
				return cfg
			},
			wantMessage: "I can't continue this conversation because you can no longer use this agent.",
		},
		{
			name: "the requester can no longer read the channel",
			cfg:  policyBotConfig,
			refuse: func(_ *testing.T, env *policyEnv) {
				env.mmClient.contentUnreadableChannels = map[string]bool{env.channel.Id: true}
			},
			wantMessage: "Sorry, you no longer have access to the original thread.",
		},
		{
			name: "channel turns are no longer licensed",
			cfg:  policyBotConfig,
			refuse: func(_ *testing.T, env *policyEnv) {
				env.overrideLicense(nil)
			},
			wantMessage: "Agents can reply in channels and group messages on Mattermost Professional and above. You can still chat with me in a direct message.",
		},
		{
			name: "a scoped agent refuses the requester",
			cfg:  scopedPolicyBotConfig,
			refuse: func(t *testing.T, env *policyEnv) {
				env.mockAPI.On("HasPermissionToTeam", autoReplyUserID, mock.Anything, model.PermissionReadPublicChannel).Return(false)
				env.enableScopedSessions(t)
			},
			wantMessage: "I can't answer you in this channel. Here I only work for people who can read the team's public channels.",
		},
	}
	for _, refusal := range refusals {
		for _, checkNow := range []bool{true, false} {
			name := refusal.name + "/scheduled wake"
			if checkNow {
				name = refusal.name + "/check-now"
			}
			t.Run(name, func(t *testing.T) {
				env := setupInvariantEnv(t, refusal.cfg(), dmMakeTextStream("answer"))
				botPost := env.seedRun(t, env.channel, nil, humanPost("what is the weather"), earlierAnswer(), nil)
				scheduler := &capturingWakeScheduler{}
				env.conversations.SetWakeScheduler(scheduler, nil)
				require.NoError(t, env.conversations.ScheduleWake(botPost.Id, autoReplyUserID, time.Minute))
				require.Len(t, scheduler.jobs, 1)
				var resumeErr error
				env.conversations.ResumeWakesInline(&resumeErr)
				if refusal.refuse != nil {
					refusal.refuse(t, env)
				}

				if checkNow {
					require.NoError(t, env.conversations.HandleWaitCheckNow(t.Context(), autoReplyUserID, botPost))
				} else {
					resumeErr = env.conversations.ResumeConversation(t.Context(), scheduler.jobs[0])
				}

				require.NoError(t, resumeErr, "a refusal drops the wake")
				assert.Empty(t, env.llmRequests(), "the refused turn makes no model call")
				assert.Empty(t, env.mmClient.createdPosts, "the channel sees no reply")
				if !checkNow {
					assert.Empty(t, env.mmClient.ephemeralPosts, "nobody is waiting on a scheduled wake")
					return
				}
				require.Len(t, env.mmClient.ephemeralPosts, 1, "the requester learns why the agent did not resume")
				assert.Equal(t, []string{autoReplyUserID}, env.mmClient.ephemeralPostUserIDs, "only the requester sees the refusal")
				notice := env.mmClient.ephemeralPosts[0]
				assert.Equal(t, autoReplyBotUserID, notice.UserId)
				assert.Equal(t, botPost.ChannelId, notice.ChannelId)
				assert.Equal(t, botPost.RootId, notice.RootId, "the refusal answers in the wait's thread")
				assert.Equal(t, refusal.wantMessage, notice.Message)
			})
		}
	}
}
