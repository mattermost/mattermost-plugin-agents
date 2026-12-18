// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// TestFollowUpTurnSystemPromptFollowsCurrentTools pins that a later turn in
// an existing conversation tells the model about the tools it has now, not
// the ones it had when the conversation was created: here an admin turns
// channel tool calling off between two mentions in one thread.
func TestFollowUpTurnSystemPromptFollowsCurrentTools(t *testing.T) {
	const (
		createFileGuidance = "should use the CreateFile tool"
		outsideDMSection   = "can only be used in a Direct Message (DM) or via the Agents tab"
	)
	resolver := func(context.Context, *llm.Context, llm.ToolArgumentGetter) (string, error) { return "", nil }
	builtInTools := []llm.Tool{
		{Name: "CreateFile", Description: "Create a file", AutoExecute: true, Resolver: resolver},
	}
	// Enough tools that listing them in map order would differ between turns.
	for i := range 15 {
		name := fmt.Sprintf("Tool%02d", i)
		builtInTools = append(builtInTools, llm.Tool{Name: name, Description: "Tool " + name, AutoExecute: true, Resolver: resolver})
	}
	mention := "@" + autoReplyBotUsername + " help me"

	tests := []struct {
		name          string
		firstEnabled  bool
		secondEnabled bool
		// userTimezone, when set, is the requesting user's stored time zone.
		userTimezone model.StringMap
		// turnGap is how long the follow-up waits after the first turn ends.
		turnGap    time.Duration
		samePrompt bool
		// utcStartTime expects the prompt to date the conversation by its
		// start time in UTC.
		utcStartTime bool
		contains     []string
		notContains  []string
	}{
		{
			name:         "tool calling turned off",
			firstEnabled: true,
			contains:     []string{outsideDMSection},
			notContains:  []string{createFileGuidance},
		},
		{
			name:          "tool calling turned on",
			secondEnabled: true,
			contains:      []string{createFileGuidance},
			notContains:   []string{outsideDMSection},
		},
		{
			// Provider prompt caching needs the prompt to stay the same.
			name:          "nothing changed",
			firstEnabled:  true,
			secondEnabled: true,
			samePrompt:    true,
			contains:      []string{createFileGuidance},
		},
		{
			// Every tool is listed as available only in a DM, in the same
			// order on both turns.
			name:       "nothing changed with tool calling off",
			samePrompt: true,
			contains:   []string{outsideDMSection},
		},
		{
			// A zone that can't be loaded must not date the prompt by the
			// current time, which changes every second.
			name:          "requester's time zone can't be loaded",
			firstEnabled:  true,
			secondEnabled: true,
			userTimezone:  model.StringMap{"useAutomaticTimezone": "false", "manualTimezone": "Not/AZone"},
			turnGap:       1100 * time.Millisecond,
			samePrompt:    true,
			utcStartTime:  true,
			contains:      []string{createFileGuidance},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := setupAutoReplyTestEnvWithTools(t,
				[]llm.BotConfig{autoReplyBotConfig()},
				builtInTools,
				&testToolCallingConfig{enableChannelMentionToolCalling: tt.firstEnabled},
				dmMakeTextStream("first"),
				dmMakeTextStream("second"),
			)
			if tt.userTimezone != nil {
				env.mmClient.users[autoReplyUserID].Timezone = tt.userTimezone
			}
			env.conversations.MessageHasBeenPosted(nil, env.rootPost(autoReplyUserID, mention))
			require.Len(t, env.fakeLLM.requests, 1)
			// The first run ends, releasing its reservation, before the
			// follow-up arrives.
			require.Eventually(t, func() bool {
				env.mmClient.kvMu.Lock()
				defer env.mmClient.kvMu.Unlock()
				for key := range env.mmClient.kv {
					if strings.HasPrefix(key, "post_run_reservation_") {
						return false
					}
				}
				return true
			}, 5*time.Second, 10*time.Millisecond)
			time.Sleep(tt.turnGap)

			env.config.enableChannelMentionToolCalling = tt.secondEnabled
			env.conversations.MessageHasBeenPosted(nil, env.threadReply(autoReplyUserID, mention, true))
			require.Eventually(t, func() bool {
				env.fakeLLM.mu.Lock()
				defer env.fakeLLM.mu.Unlock()
				return len(env.fakeLLM.requests) == 2
			}, 5*time.Second, 10*time.Millisecond, "the follow-up mention must reach the model")
			convs := allConversations(env.convStore)
			require.Len(t, convs, 1, "both mentions continue one conversation")

			systemPost := env.fakeLLM.requests[1].Posts[0]
			require.Equal(t, llm.PostRoleSystem, systemPost.Role)
			for _, expected := range tt.contains {
				assert.Contains(t, systemPost.Message, expected)
			}
			for _, unexpected := range tt.notContains {
				assert.NotContains(t, systemPost.Message, unexpected)
			}
			if tt.samePrompt {
				assert.Equal(t, env.fakeLLM.requests[0].Posts[0].Message, systemPost.Message)
			}
			if tt.utcStartTime {
				startedAt := time.UnixMilli(convs[0].CreatedAt).UTC().Format(time.RFC1123)
				assert.Contains(t, systemPost.Message, "Current date and time in the user's location: "+startedAt)
			}
		})
	}
}
