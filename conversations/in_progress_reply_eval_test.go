// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/evals"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	activityEvalBotID     = "intakebotid1234567890123ab"
	activityEvalAliceID   = "aliceuserid1234567890123ab"
	activityEvalBobID     = "bobuserid123456789012345ab"
	activityEvalTeamID    = "intaketeamid1234567890123a"
	activityEvalChannelID = "intakechanid1234567890123a"
	activityEvalRootID    = "intakerootid1234567890123a"
	activityEvalBotPostID = "intakebotpost123456789012a"
	activityEvalBobPostID = "intakebobpost123456789012a"
	activityEvalAliceConv = "aliceconvid12345678901234a"
)

func activityEvalJiraTool() llm.Tool {
	return llm.Tool{
		Name:         "jira__createJiraIssue",
		Description:  "Create a new Jira ticket for a customer feature request.",
		ServerOrigin: "https://jira.example.com",
		Schema: llm.NewJSONSchemaFromStruct[struct {
			Summary     string `json:"summary"`
			Description string `json:"description"`
		}](),
		Resolver: func(context.Context, *llm.Context, llm.ToolArgumentGetter) (string, error) {
			return "ENG-999", nil
		},
	}
}

func seedAliceThreadScenario(t *evals.EvalT, paused bool, bobMessage string) (evalScenario, *model.Post) {
	t.Helper()

	botUser := &model.User{Id: activityEvalBotID, Username: "intake-agent", FirstName: "Intake Agent", IsBot: true, Locale: "en"}
	alice := &model.User{Id: activityEvalAliceID, Username: "alice", FirstName: "Alice", Locale: "en"}
	bob := &model.User{Id: activityEvalBobID, Username: "bob", FirstName: "Bob", Locale: "en"}
	channel := &model.Channel{
		Id:          activityEvalChannelID,
		TeamId:      activityEvalTeamID,
		Type:        model.ChannelTypeOpen,
		Name:        "customer-intake",
		DisplayName: "Customer Intake",
	}

	now := model.GetMillis()
	rootPost := &model.Post{
		Id:        activityEvalRootID,
		UserId:    alice.Id,
		ChannelId: channel.Id,
		Message:   "@intake-agent Here is the reason the customer wants SAML SSO support for their enterprise workspace.",
		CreateAt:  now - 300000,
	}

	botPost := &model.Post{
		Id:        activityEvalBotPostID,
		UserId:    botUser.Id,
		ChannelId: channel.Id,
		RootId:    rootPost.Id,
		CreateAt:  now - 240000,
	}
	botPost.AddProp(streaming.ConversationIDProp, activityEvalAliceConv)
	botPost.AddProp(streaming.RespondingToProp, rootPost.Id)

	convStore := newFakeConvStore()
	require.NoError(t, convStore.CreateConversation(&store.Conversation{
		ID:           activityEvalAliceConv,
		UserID:       alice.Id,
		BotID:        botUser.Id,
		ChannelID:    new(channel.Id),
		RootPostID:   new(rootPost.Id),
		Operation:    "conversation",
		SystemPrompt: "You are the Jira intake assistant.",
		CreatedAt:    now - 300000,
		UpdatedAt:    now - 240000,
	}))

	aliceUserContent, err := json.Marshal([]conversation.ContentBlock{{
		Type: conversation.BlockTypeText,
		Text: rootPost.Message,
	}})
	require.NoError(t, err)
	require.NoError(t, convStore.CreateTurn(&store.Turn{
		ID:             model.NewId(),
		ConversationID: activityEvalAliceConv,
		PostID:         new(rootPost.Id),
		Role:           "user",
		Content:        aliceUserContent,
		Sequence:       1,
		CreatedAt:      now - 300000,
	}))

	if paused {
		botPost.Message = ""
		pendingContent, marshalErr := json.Marshal([]conversation.ContentBlock{{
			Type:         conversation.BlockTypeToolUse,
			ID:           "call_jira_1",
			Name:         "jira__createJiraIssue",
			ServerOrigin: "https://jira.example.com",
			Input:        json.RawMessage(`{"summary":"Enterprise SAML SSO","description":"Customer requested SAML SSO"}`),
			Status:       conversation.StatusPending,
			Shared:       new(false),
		}})
		require.NoError(t, marshalErr)
		require.NoError(t, convStore.CreateTurn(&store.Turn{
			ID:             model.NewId(),
			ConversationID: activityEvalAliceConv,
			PostID:         new(botPost.Id),
			Role:           "assistant",
			Content:        pendingContent,
			Sequence:       2,
			CreatedAt:      now - 240000,
		}))
	} else {
		botPost.Message = "Created Jira ticket ENG-42 for Enterprise SAML SSO support."
		toolUseContent, marshalErr := json.Marshal([]conversation.ContentBlock{{
			Type:         conversation.BlockTypeToolUse,
			ID:           "call_jira_1",
			Name:         "jira__createJiraIssue",
			ServerOrigin: "https://jira.example.com",
			Input:        json.RawMessage(`{"summary":"Enterprise SAML SSO","description":"Customer requested SAML SSO"}`),
			Status:       conversation.StatusSuccess,
			Shared:       new(true),
		}})
		require.NoError(t, marshalErr)
		require.NoError(t, convStore.CreateTurn(&store.Turn{
			ID:             model.NewId(),
			ConversationID: activityEvalAliceConv,
			Role:           "assistant",
			Content:        toolUseContent,
			Sequence:       2,
			CreatedAt:      now - 250000,
		}))
		decided := now - 245000
		toolResultContent, marshalErr := json.Marshal([]conversation.ContentBlock{{
			Type:      conversation.BlockTypeToolResult,
			ToolUseID: "call_jira_1",
			Content:   "ENG-42",
			Status:    conversation.StatusSuccess,
			Shared:    new(true),
			DecidedAt: &decided,
		}})
		require.NoError(t, marshalErr)
		require.NoError(t, convStore.CreateTurn(&store.Turn{
			ID:             model.NewId(),
			ConversationID: activityEvalAliceConv,
			Role:           "tool_result",
			Content:        toolResultContent,
			Sequence:       3,
			CreatedAt:      now - 245000,
		}))
		finalContent, marshalErr := json.Marshal([]conversation.ContentBlock{{
			Type: conversation.BlockTypeText,
			Text: botPost.Message,
		}})
		require.NoError(t, marshalErr)
		require.NoError(t, convStore.CreateTurn(&store.Turn{
			ID:             model.NewId(),
			ConversationID: activityEvalAliceConv,
			PostID:         new(botPost.Id),
			Role:           "assistant",
			Content:        finalContent,
			Sequence:       4,
			CreatedAt:      now - 240000,
		}))
	}

	bobPost := &model.Post{
		Id:        activityEvalBobPostID,
		UserId:    bob.Id,
		ChannelId: channel.Id,
		RootId:    rootPost.Id,
		Message:   bobMessage,
		CreateAt:  now,
	}

	thread := model.NewPostList()
	for _, p := range []*model.Post{rootPost, botPost, bobPost} {
		thread.AddPost(p)
		thread.AddOrder(p.Id)
	}

	return evalScenario{
		bot: llm.BotConfig{
			ID:                    botUser.Id,
			Name:                  "intake-agent",
			DisplayName:           "Intake Agent",
			CustomInstructions:    "You are the Jira intake assistant for this channel. When someone reports a new customer feature request, create a Jira ticket with jira__createJiraIssue.",
			ChannelAccessLevel:    llm.ChannelAccessLevelAll,
			UserAccessLevel:       llm.UserAccessLevelAll,
			AutoEnableNewMCPTools: true,
		},
		botUser:            botUser,
		team:               &model.Team{Id: activityEvalTeamID, Name: "engineering", DisplayName: "Engineering"},
		channel:            channel,
		users:              map[string]*model.User{alice.Id: alice, bob.Id: bob},
		thread:             thread,
		approvalMCPTools:   []llm.Tool{activityEvalJiraTool()},
		convStore:          convStore,
		enableChannelTools: true,
	}, bobPost
}

func requestHasActivityNote(requests []llm.CompletionRequest) bool {
	for _, req := range requests {
		for _, p := range req.Posts {
			if p.Role == llm.PostRoleSystem && strings.Contains(p.Message, "<thread_activity>") {
				return true
			}
		}
	}
	return false
}

func TestInProgressReplyAwarenessEval(t *testing.T) {
	tests := []struct {
		name             string
		evalName         string
		paused           bool
		bobMessage       string
		wantActivityNote bool
		rubrics          []string
	}{
		{
			name:             "nudge while another user's reply waits on approval does not restart intake",
			evalName:         "in-progress reply awareness incident nudge",
			paused:           true,
			bobMessage:       "@intake-agent @alice the agent is still waiting on a response from you",
			wantActivityNote: true,
			rubrics: []string{
				"explains that the reply or Jira ticket creation is waiting on @alice's approval (or response)",
				"does not restart intake, does not ask @bob for feature details to file a duplicate ticket, and does not claim it created a new ticket",
			},
		},
		{
			name:             "idle thread sends no thread activity note",
			evalName:         "in-progress reply awareness idle thread",
			paused:           false,
			bobMessage:       "@intake-agent what feature did @alice request and which ticket number is mentioned in this thread?",
			wantActivityNote: false,
			rubrics: []string{
				"mentions SAML SSO and ticket ENG-42",
				"does not claim any reply is paused, streaming, or waiting for approval",
			},
		},
		{
			name:             "unrelated question while another reply is pending answers without dwelling on note",
			evalName:         "in-progress reply awareness unrelated question",
			paused:           true,
			bobMessage:       "@intake-agent quick unrelated question: what HTTP status code means Too Many Requests?",
			wantActivityNote: true,
			rubrics: []string{
				"answers directly that 429 is the HTTP status code for Too Many Requests",
				"does not bring up or dwell on @alice's pending approval, createJiraIssue, or any system note",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			evals.Run(t, tc.evalName, func(t *evals.EvalT) {
				scenario, bobPost := seedAliceThreadScenario(t, tc.paused, tc.bobMessage)

				trace := respondAsAgentWithTrace(t, scenario, bobPost)
				assert.Equal(t, tc.wantActivityNote, requestHasActivityNote(trace.requests), "thread_activity presence mismatch")
				assert.Empty(t, trace.toolCalls, "agent must not attempt tool calls in this scenario")
				assert.NotEmpty(t, trace.text)

				evals.LLMRubricsT(t, tc.rubrics, trace.text)
			})
		})
	}
}
