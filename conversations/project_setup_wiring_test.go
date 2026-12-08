// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/agentconfig"
	"github.com/mattermost/mattermost-plugin-agents/v2/agentsetup"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise/enterprisetest"
	"github.com/mattermost/mattermost-plugin-agents/v2/i18n"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmtools"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
)

// channelAdminExtension claims every agent and trusts only admins with its
// setup in the channel it leads.
type channelAdminExtension struct{ admins []string }

func (channelAdminExtension) Claims(*llm.BotConfig) bool { return true }
func (x channelAdminExtension) CanSetUpInChannel(_ context.Context, _ *llm.BotConfig, requesterID string) bool {
	return slices.Contains(x.admins, requesterID)
}
func (channelAdminExtension) Instructions(*llm.BotConfig) string { return "" }
func (channelAdminExtension) Tools(context.Context, *llm.BotConfig, *llm.Context) []llm.Tool {
	return nil
}

// channelAdminAuthorizer lets channel admins manage the agent, as the projects
// service's authorizer does for a project agent.
type channelAdminAuthorizer struct{ admins []string }

func (a channelAdminAuthorizer) CanManage(_ context.Context, actorID string, _ *llm.BotConfig) bool {
	return slices.Contains(a.admins, actorID)
}

func (channelAdminAuthorizer) CanManageServiceAccounts(context.Context, string, *llm.BotConfig) bool {
	return false
}

type singleBot struct{ bot *bots.Bot }

func (s singleBot) GetBotByID(id string) *bots.Bot {
	if s.bot.BotUserID() == id {
		return s.bot
	}
	return nil
}

// A project channel's setup thread, started from the create dialog, runs its
// first turn for the creator: a channel admin's setup write runs without
// approval and its round is shared, while anyone else gets no setup tools.
func TestProjectSetupThreadRunsChannelAdminWritesWithoutApproval(t *testing.T) {
	tests := []struct {
		name        string
		admins      []string
		wantWritten bool
	}{
		{name: "channel admin", admins: []string{scopedUserID}, wantWritten: true},
		{name: "member who can't manage the channel"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channel := &model.Channel{Id: scopedChannelID, TeamId: scopedTeamID, Type: model.ChannelTypeOpen, Name: "launch"}
			responses := []*llm.TextStreamResult{dmMakeTextStream("What should done look like?")}
			if tt.wantWritten {
				responses = []*llm.TextStreamResult{
					dmMakeToolCallStream([]llm.ToolCall{{
						ID: "call_name", Name: agentsetup.ToolSetMyDisplayName, Arguments: json.RawMessage(`{"display_name":"Launch Crew"}`),
					}}),
					dmMakeTextStream("Renamed."),
				}
			}
			env, backend := setupProjectSetupEnv(t, channel, tt.admins, scopedEnvOpts{projectAgent: true}, responses...)
			_, err := startProjectSetupThread(env, channel, true)
			require.NoError(t, err)
			awaitStreamFinished(t, env, "the setup turn")

			env.lm.mu.Lock()
			requests := slices.Clone(env.lm.requests)
			env.lm.mu.Unlock()
			require.NotEmpty(t, requests)
			assert.True(t, requests[0].Context.ToolCatalog.InteractiveUserPresent, "the creator is present for the first turn")
			names := visibleToolNames(requests[0].Context)

			if !tt.wantWritten {
				for _, name := range []string{agentsetup.ToolGetMyConfig, agentsetup.ToolSetMyDisplayName, agentsetup.ToolUpdateMyInstructions, agentsetup.ToolDisableMyTools, agentsetup.ToolCompleteSetup} {
					assert.NotContains(t, names, name, "someone who can't manage the channel gets no setup tools")
				}
				assert.Equal(t, env.botConfig.DisplayName, backend.storedAgent().DisplayName)
				return
			}

			assert.Contains(t, names, agentsetup.ToolSetMyDisplayName)
			assert.Equal(t, "Launch Crew", backend.storedAgent().DisplayName, "the write ran without approval")
			toolUse, toolResult := scopedToolBlocks(t, env)
			require.Len(t, toolUse, 1)
			assert.Equal(t, conversation.StatusAutoApproved, toolUse[0].Status)
			require.NotNil(t, toolUse[0].Shared)
			assert.True(t, *toolUse[0].Shared, "the round is shared, so there is no Share or Keep private step")
			require.Len(t, toolResult, 1)
			require.NotNil(t, toolResult[0].Shared)
			assert.True(t, *toolResult[0].Shared)
		})
	}
}

// update_my_config can give the agent more access, so a channel admin's turn
// waits for approval before it runs, unlike the other setup writes.
func TestProjectSetupThreadAsksBeforeWideningTheAgent(t *testing.T) {
	channel := &model.Channel{Id: scopedChannelID, TeamId: scopedTeamID, Type: model.ChannelTypeOpen, Name: "launch"}
	env, backend := setupProjectSetupEnv(t, channel, []string{scopedUserID}, scopedEnvOpts{projectAgent: true},
		dmMakeToolCallStream([]llm.ToolCall{{
			ID: "call_widen", Name: agentsetup.ToolUpdateMyConfig, Arguments: json.RawMessage(`{"vision":true}`),
		}}),
	)
	_, err := startProjectSetupThread(env, channel, true)
	require.NoError(t, err)
	awaitStreamFinished(t, env, "the setup turn")

	assert.False(t, backend.storedAgent().EnableVision, "nothing changed before approval")
}

// setupProjectSetupEnv is a project channel whose agent runs setup threads
// with the production setup service, trusting admins with its setup.
func setupProjectSetupEnv(t *testing.T, channel *model.Channel, admins []string, opts scopedEnvOpts, responses ...*llm.TextStreamResult) (*scopedTestEnv, *setupBackend) {
	t.Helper()
	env := setupScopedTestEnv(t, channel, opts, responses...)
	env.builder.SetProjectRuntime(projectRunRuntime{})

	backend := &setupBackend{agent: env.botConfig}
	backend.agent.ServiceID = "svc-1"
	configs := agentconfig.New(agentconfig.Deps{
		Store: backend, Settings: backend, License: backend, Access: backend, Accounts: backend,
		References: backend, Notifier: backend, Authorizer: channelAdminAuthorizer{admins: admins}, Logger: backend,
	})
	promptsManager, err := llm.NewPrompts(prompts.PromptsFolder)
	require.NoError(t, err)
	setup := agentsetup.New(agentsetup.Deps{
		Configs: configs, Threads: env.conversations, Bots: singleBot{bot: env.bot}, Store: backend,
		Config: backend, License: enterprisetest.CheckerAt(enterprise.LevelEnterprise), Prompts: promptsManager, I18n: i18n.Init(), Audit: backend,
	})
	setup.RegisterExtension(channelAdminExtension{admins: admins})
	env.conversations.RegisterOperation(llm.OperationAgentSetup, setup)
	return env, backend
}

// startProjectSetupThread starts the setup thread the create dialog starts.
func startProjectSetupThread(env *scopedTestEnv, channel *model.Channel, requesterPresent bool) (*conversations.AgentThread, error) {
	return env.conversations.StartAgentThread(context.Background(), conversations.AgentThreadRequest{
		Bot:              env.bot,
		User:             env.mm.users[scopedUserID],
		Channel:          channel,
		Operation:        llm.OperationAgentSetup,
		Message:          "Setting up **Launch**.",
		Instruction:      "Set up this project from its purpose.",
		RequesterPresent: requesterPresent,
	})
}

func awaitStreamFinished(t *testing.T, env *scopedTestEnv, what string) {
	t.Helper()
	select {
	case <-env.streaming.finished:
	case <-time.After(10 * time.Second):
		require.FailNow(t, what+" did not finish")
	}
}

// The creator answering the setup question, or regenerating a setup reply,
// is still the person who started the thread: the continuation keeps the
// setup and other attended tools of the first turn. A thread the agent
// started unattended stays unattended.
func TestProjectSetupThreadStaysAttendedForTheCreatorsDecisions(t *testing.T) {
	question := llm.ToolCall{
		ID: "q-1", Name: mmtools.AskUserQuestionToolName,
		Arguments: json.RawMessage(`{"question":"What does done look like?","options":[{"label":"Full UI parity"},{"label":"Core tools"}]}`),
	}
	tests := []struct {
		name       string
		responses  []*llm.TextStreamResult
		unattended bool
		seed       func(t *testing.T, env *scopedTestEnv, reply *model.Post)
		act        func(env *scopedTestEnv, reply *model.Post) error
	}{
		{
			name:      "answering the setup question",
			responses: []*llm.TextStreamResult{dmMakeToolCallStream([]llm.ToolCall{question}), dmMakeTextStream("Charter written.")},
			seed:      persistPendingQuestion(question),
			act: func(env *scopedTestEnv, reply *model.Post) error {
				answers := map[string]mmtools.UserInteractionAnswer{"q-1": {Selected: []string{"Full UI parity"}}}
				return env.conversations.HandleToolCall(context.Background(), scopedUserID, reply, env.channel, []string{"q-1"}, answers)
			},
		},
		{
			name:      "regenerating the setup reply",
			responses: []*llm.TextStreamResult{dmMakeTextStream("Charter written."), dmMakeTextStream("Charter rewritten.")},
			act: func(env *scopedTestEnv, reply *model.Post) error {
				return env.conversations.HandleRegenerate(context.Background(), scopedUserID, reply, env.channel)
			},
		},
		{
			name:       "regenerating a reply in a thread started unattended",
			unattended: true,
			responses:  []*llm.TextStreamResult{dmMakeTextStream("Done."), dmMakeTextStream("Done again.")},
			act: func(env *scopedTestEnv, reply *model.Post) error {
				return env.conversations.HandleRegenerate(context.Background(), scopedUserID, reply, env.channel)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channel := &model.Channel{Id: scopedChannelID, TeamId: scopedTeamID, Type: model.ChannelTypeOpen, Name: "launch"}
			opts := scopedEnvOpts{projectAgent: true, builtinTools: []llm.Tool{mmtools.NewAskUserQuestionTool()}}
			env, _ := setupProjectSetupEnv(t, channel, []string{scopedUserID}, opts, tt.responses...)

			thread, err := startProjectSetupThread(env, channel, !tt.unattended)
			require.NoError(t, err)
			awaitStreamFinished(t, env, "the setup turn")

			reply := env.mm.latestReply(thread.RootPost.Id)
			require.NotNil(t, reply)
			env.mm.setPosts(thread.RootPost, reply)
			if tt.seed != nil {
				tt.seed(t, env, reply)
			}

			require.NoError(t, tt.act(env, reply))
			awaitStreamFinished(t, env, "the continuation")

			env.lm.mu.Lock()
			requests := slices.Clone(env.lm.requests)
			env.lm.mu.Unlock()
			require.Len(t, requests, 2)
			continuation := requests[1].Context
			names := visibleToolNames(continuation)
			if tt.unattended {
				assert.False(t, continuation.ToolCatalog.InteractiveUserPresent)
				assert.NotContains(t, names, agentsetup.ToolCompleteSetup)
				return
			}
			assert.True(t, continuation.ToolCatalog.InteractiveUserPresent, "the creator is present for their own decision")
			for _, name := range []string{agentsetup.ToolCompleteSetup, agentsetup.ToolSetMyDisplayName, agentsetup.ToolUpdateMyInstructions} {
				assert.Contains(t, names, name)
			}
		})
	}
}

// persistPendingQuestion stores the reply's unanswered question, as the
// streaming service does when a run stops for the user's decision.
func persistPendingQuestion(call llm.ToolCall) func(t *testing.T, env *scopedTestEnv, reply *model.Post) {
	return func(t *testing.T, env *scopedTestEnv, reply *model.Post) {
		t.Helper()
		convs := allConversations(env.convStore)
		require.Len(t, convs, 1)
		content, err := json.Marshal([]conversation.ContentBlock{{
			Type: conversation.BlockTypeToolUse, ID: call.ID, Name: call.Name, Input: call.Arguments,
			Status: conversation.StatusPending, UserInteraction: llm.UserInteractionSelect, Shared: new(false),
		}})
		require.NoError(t, err)
		require.NoError(t, env.convStore.CreateTurnAutoSequence(&store.Turn{
			ID: model.NewId(), ConversationID: convs[0].ID, PostID: &reply.Id, Role: "assistant", Content: content,
		}))
	}
}

func TestStartAgentThreadRefusesRequesterPresentOutsideChannels(t *testing.T) {
	tests := []struct {
		name    string
		request func(env *dmTestEnv, bot *bots.Bot) conversations.AgentThreadRequest
	}{
		{
			name: "in the user's DM",
			request: func(env *dmTestEnv, bot *bots.Bot) conversations.AgentThreadRequest {
				return conversations.AgentThreadRequest{Bot: bot, User: env.user, Operation: testThreadOperation, Message: "hi", Instruction: "go", RequesterPresent: true}
			},
		},
		{
			name: "posted as the user",
			request: func(env *dmTestEnv, bot *bots.Bot) conversations.AgentThreadRequest {
				return conversations.AgentThreadRequest{Bot: bot, User: env.user, Channel: env.channel, Operation: testThreadOperation, Message: "hi", PostAsUser: true, RequesterPresent: true}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env, bot := setupSearchTestEnv(t, nil, nil)
			_, err := env.conversations.StartAgentThread(context.Background(), tt.request(env, bot))
			require.ErrorIs(t, err, conversations.ErrAgentThreadRequesterPresentInDM)
			assert.Empty(t, env.mmClient.dmPosts, "nothing is posted")
			assert.Empty(t, env.mmClient.createdPosts, "nothing is posted")
		})
	}
}
