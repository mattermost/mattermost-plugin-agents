// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcpserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/agents"
	"github.com/mattermost/mattermost-plugin-agents/v2/autoreply"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/evals"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/tools"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/skills"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/toolrunner"
	"github.com/mattermost/mattermost/server/public/model"
)

// ---------------------------------------------------------------------------
// Stateful in-memory plugin services for realistic plugin-backed tool evals
// ---------------------------------------------------------------------------

type evalPluginState struct {
	mu            sync.Mutex
	skills        map[string]skills.Skill
	skillPins     map[string]bool
	services      []agents.ProviderInfo
	models        map[string][]llm.ModelInfo
	agents        map[string]*llm.BotConfig
	agentVersions map[string][]*store.AgentVersionDetail
	autoReply     map[string]*autoreply.Setting
	conversations map[string]*store.Conversation
	turns         map[string][]store.Turn
}

func newEvalPluginState(userID, channelID string) *evalPluginState {
	helperID := "agnthelper1234567890123456"
	helperBotID := "bothelper12345678901234567"
	convDebugID := "convdebug12345678901234567"
	convScratchID := "convscrat12345678901234567"
	existingSkillID := "skilreview1234567890123456"

	helperV1 := &llm.BotConfig{
		ID:                 helperID,
		BotUserID:          helperBotID,
		CreatorID:          userID,
		Name:               "helper",
		DisplayName:        "Helper",
		ServiceID:          "svc_anthropic_123456789012",
		Model:              "claude-sonnet-4-5",
		CustomInstructions: "Give concise, friendly answers.",
	}
	helperV2 := *helperV1
	helperV2.CustomInstructions = "Always respond in ALL CAPS with pirate slang."

	turn1Content, _ := json.Marshal([]map[string]string{{"type": "text", "text": "How do we migrate Postgres safely?"}})
	turn2Content, _ := json.Marshal([]map[string]string{{"type": "text", "text": "Use logical replication and keep MySQL read-only during cutover."}})

	return &evalPluginState{
		skills: map[string]skills.Skill{
			existingSkillID: {
				ID:          existingSkillID,
				CreatorID:   userID,
				Name:        "PR Review",
				Description: "Review a pull request diff for bugs and clarity.",
				Template:    "Review this diff for {{.Username}} with a focus on error handling.",
				CreatedAt:   1700000000000,
				UpdatedAt:   1700000000000,
			},
		},
		skillPins: map[string]bool{},
		services: []agents.ProviderInfo{
			{ID: "svc_openai_123456789012345", Name: "OpenAI Production", Type: "openai", DefaultModel: "gpt-5", OutputTokenLimit: 16384},
			{ID: "svc_anthropic_123456789012", Name: "Anthropic Production", Type: "anthropic", DefaultModel: "claude-sonnet-4-5", OutputTokenLimit: 16384},
		},
		models: map[string][]llm.ModelInfo{
			"svc_anthropic_123456789012": {
				{ID: "claude-sonnet-4-5", DisplayName: "Claude Sonnet 4.5"},
				{ID: "claude-opus-4-5", DisplayName: "Claude Opus 4.5"},
			},
			"svc_openai_123456789012345": {
				{ID: "gpt-5", DisplayName: "GPT-5"},
			},
		},
		agents: map[string]*llm.BotConfig{
			helperID: &helperV2,
		},
		agentVersions: map[string][]*store.AgentVersionDetail{
			helperID: {
				{Version: 1, CreatedBy: userID, Source: store.AgentVersionSourceCreate, CreateAt: 1700000000000, Config: *helperV1},
				{Version: 2, CreatedBy: userID, Source: store.AgentVersionSourceUpdate, CreateAt: 1700000100000, Config: helperV2},
			},
		},
		autoReply: map[string]*autoreply.Setting{
			channelID: {ChannelID: channelID, Mode: autoreply.ModeOff},
		},
		conversations: map[string]*store.Conversation{
			convDebugID: {
				ID:        convDebugID,
				UserID:    userID,
				BotID:     helperBotID,
				ChannelID: &channelID,
				Title:     "Untitled debug",
				CreatedAt: 1700000000000,
				UpdatedAt: 1700000200000,
			},
			convScratchID: {
				ID:        convScratchID,
				UserID:    userID,
				BotID:     helperBotID,
				ChannelID: &channelID,
				Title:     "Scratchpad",
				CreatedAt: 1700000000000,
				UpdatedAt: 1700000100000,
			},
		},
		turns: map[string][]store.Turn{
			convDebugID: {
				{ID: "turn1", ConversationID: convDebugID, Sequence: 1, Role: "user", Content: turn1Content, Status: "complete"},
				{ID: "turn2", ConversationID: convDebugID, Sequence: 2, Role: "assistant", Content: turn2Content, Status: "complete"},
			},
		},
	}
}

func (s *evalPluginState) List(_ context.Context, userID string) ([]skills.Skill, []string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]skills.Skill, 0, len(s.skills))
	for _, sk := range s.skills {
		if sk.CreatorID == userID || sk.IsShared {
			out = append(out, sk)
		}
	}
	var pins []string
	for id, pinned := range s.skillPins {
		if pinned {
			pins = append(pins, id)
		}
	}
	return out, pins, nil
}

func (s *evalPluginState) Get(_ context.Context, _ string, skillID string) (skills.Skill, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sk, ok := s.skills[skillID]
	if !ok {
		return skills.Skill{}, false, errors.New("skill not found")
	}
	return sk, s.skillPins[skillID], nil
}

func (s *evalPluginState) Create(_ context.Context, userID string, input skills.CreateInput) (skills.Skill, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sk := skills.Skill{
		ID:          model.NewId(),
		CreatorID:   userID,
		Name:        input.Name,
		Description: input.Description,
		Template:    input.Template,
		IsShared:    input.IsShared,
		CreatedAt:   model.GetMillis(),
		UpdatedAt:   model.GetMillis(),
	}
	if err := sk.Validate(); err != nil {
		return skills.Skill{}, err
	}
	s.skills[sk.ID] = sk
	return sk, nil
}

func (s *evalPluginState) Patch(_ context.Context, _ string, skillID string, patch skills.Patch) (skills.Skill, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sk, ok := s.skills[skillID]
	if !ok {
		return skills.Skill{}, errors.New("skill not found")
	}
	if patch.Name != nil {
		sk.Name = *patch.Name
	}
	if patch.Description != nil {
		sk.Description = *patch.Description
	}
	if patch.Template != nil {
		sk.Template = *patch.Template
	}
	if patch.IsShared != nil {
		sk.IsShared = *patch.IsShared
	}
	sk.UpdatedAt++
	s.skills[skillID] = sk
	return sk, nil
}

func (s *evalPluginState) Delete(_ context.Context, _ string, skillID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.skills, skillID)
	delete(s.skillPins, skillID)
	return nil
}

func (s *evalPluginState) SetPin(_ context.Context, _ string, skillID string, pinned bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.skills[skillID]; !ok {
		return errors.New("skill not found")
	}
	s.skillPins[skillID] = pinned
	return nil
}

func (s *evalPluginState) Render(_ context.Context, _ string, skillID, _, _, _ string) (string, error) {
	s.mu.Lock()
	sk, ok := s.skills[skillID]
	s.mu.Unlock()
	if !ok {
		return "", errors.New("skill not found")
	}
	promptsObj, err := llm.NewPrompts(prompts.PromptsFolder)
	if err != nil {
		return "", err
	}
	llmCtx := llm.NewContext()
	llmCtx.RequestingUser = &model.User{Username: "alice.eval", FirstName: "Alice", LastName: "Eval"}
	llmCtx.Channel = &model.Channel{Name: "migration-planning", DisplayName: "Migration Planning"}
	llmCtx.Team = &model.Team{Name: "eval-team", DisplayName: "Eval Team"}
	return promptsObj.FormatString(sk.Template, llmCtx.SkillVars())
}

func (s *evalPluginState) ListAgents(_ context.Context, _ string) ([]agents.ListItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]agents.ListItem, 0, len(s.agents))
	for _, a := range s.agents {
		cp := *a
		out = append(out, agents.ListItem{BotConfig: &cp, CanManage: true})
	}
	return out, nil
}

func (s *evalPluginState) GetAgent(_ context.Context, _, agentID string) (*llm.BotConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.agents[agentID]
	if !ok {
		return nil, errors.New("agent not found")
	}
	cp := *a
	return &cp, nil
}

func (s *evalPluginState) CreateAgent(_ context.Context, userID string, input agents.CreateInput) (*llm.BotConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := model.NewId()
	botID := model.NewId()
	cfg := &llm.BotConfig{
		ID:                 id,
		BotUserID:          botID,
		CreatorID:          userID,
		Name:               input.Username,
		DisplayName:        input.DisplayName,
		ServiceID:          input.ServiceID,
		Model:              input.Model,
		CustomInstructions: input.CustomInstructions,
	}
	s.agents[id] = cfg
	s.agentVersions[id] = []*store.AgentVersionDetail{
		{Version: 1, CreatedBy: userID, Source: store.AgentVersionSourceCreate, CreateAt: model.GetMillis(), Config: *cfg},
	}
	cp := *cfg
	return &cp, nil
}

func (s *evalPluginState) PatchAgent(_ context.Context, userID, agentID string, patch agents.Patch) (*llm.BotConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.agents[agentID]
	if !ok {
		return nil, errors.New("agent not found")
	}
	cp := *a
	if patch.DisplayName != nil {
		cp.DisplayName = *patch.DisplayName
	}
	if patch.CustomInstructions != nil {
		cp.CustomInstructions = *patch.CustomInstructions
	}
	if patch.Model != nil {
		cp.Model = *patch.Model
	}
	s.agents[agentID] = &cp
	nextV := len(s.agentVersions[agentID]) + 1
	s.agentVersions[agentID] = append(s.agentVersions[agentID], &store.AgentVersionDetail{
		Version: nextV, CreatedBy: userID, Source: store.AgentVersionSourceUpdate, CreateAt: model.GetMillis(),
		Config: cp,
	})
	return &cp, nil
}

func (s *evalPluginState) DeleteAgent(_ context.Context, _, agentID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.agents, agentID)
	delete(s.agentVersions, agentID)
	return nil
}

func (s *evalPluginState) ListProviders(_ context.Context, _ string) ([]agents.ProviderInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]agents.ProviderInfo(nil), s.services...), nil
}

func (s *evalPluginState) ListProviderModels(_ context.Context, _, serviceID string) ([]llm.ModelInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]llm.ModelInfo(nil), s.models[serviceID]...), nil
}

func (s *evalPluginState) ListVersions(_ context.Context, _, agentID string, _, _ int) (store.AgentVersionPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	versions := s.agentVersions[agentID]
	summaries := make([]store.AgentVersion, 0, len(versions))
	for _, v := range slices.Backward(versions) {
		summaries = append(summaries, v.AgentVersion)
	}
	current := 0
	if len(versions) > 0 {
		current = versions[len(versions)-1].Version
	}
	return store.AgentVersionPage{CurrentVersion: current, Versions: summaries}, nil
}

func (s *evalPluginState) GetVersion(_ context.Context, _, agentID string, version int) (*store.AgentVersionDetail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.agentVersions[agentID] {
		if v.Version == version {
			cp := *v
			return &cp, nil
		}
	}
	return nil, errors.New("version not found")
}

func (s *evalPluginState) RestoreVersion(_ context.Context, userID, agentID string, version int) (*llm.BotConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var target *store.AgentVersionDetail
	for _, v := range s.agentVersions[agentID] {
		if v.Version == version {
			target = v
			break
		}
	}
	if target == nil {
		return nil, errors.New("version not found")
	}
	cp := target.Config
	s.agents[agentID] = &cp
	nextV := len(s.agentVersions[agentID]) + 1
	s.agentVersions[agentID] = append(s.agentVersions[agentID], &store.AgentVersionDetail{
		Version: nextV, CreatedBy: userID, Source: store.AgentVersionSourceRestore, RestoredFromVersion: version, CreateAt: model.GetMillis(),
		Config: cp,
	})
	return &cp, nil
}

func (s *evalPluginState) DeleteVersions(_ context.Context, _, agentID string, versions []int, all bool) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing := s.agentVersions[agentID]
	if len(existing) <= 1 {
		return 0, nil
	}
	current := existing[len(existing)-1]
	if all {
		deleted := int64(len(existing) - 1)
		s.agentVersions[agentID] = []*store.AgentVersionDetail{current}
		return deleted, nil
	}
	var kept []*store.AgentVersionDetail
	var deleted int64
	for _, v := range existing {
		if v.Version != current.Version && slices.Contains(versions, v.Version) {
			deleted++
			continue
		}
		kept = append(kept, v)
	}
	s.agentVersions[agentID] = kept
	return deleted, nil
}

type evalAutoReplyAdapter struct{ s *evalPluginState }

func (a evalAutoReplyAdapter) GetForUser(_ context.Context, _, channelID string) (*autoreply.Setting, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	if cur, ok := a.s.autoReply[channelID]; ok {
		cp := *cur
		return &cp, nil
	}
	return &autoreply.Setting{ChannelID: channelID, Mode: autoreply.ModeOff}, nil
}

func (a evalAutoReplyAdapter) SetForUser(_ context.Context, userID, channelID string, mode autoreply.Mode, botID, instructions string) (*autoreply.Setting, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	saved := &autoreply.Setting{
		ChannelID:    channelID,
		Mode:         mode,
		BotID:        botID,
		Instructions: instructions,
		UpdatedBy:    userID,
		UpdateAt:     model.GetMillis(),
	}
	a.s.autoReply[channelID] = saved
	cp := *saved
	return &cp, nil
}

type evalConversationAdapter struct{ s *evalPluginState }

func (a evalConversationAdapter) ListForUser(_ context.Context, userID string, _, _ int) ([]store.ConversationSummary, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	var out []store.ConversationSummary
	for _, c := range a.s.conversations {
		if c.UserID != userID || c.DeleteAt != 0 {
			continue
		}
		out = append(out, store.ConversationSummary{
			ID:        c.ID,
			Title:     c.Title,
			ChannelID: c.ChannelID,
			BotID:     c.BotID,
			TurnCount: len(a.s.turns[c.ID]),
			UpdatedAt: c.UpdatedAt,
		})
	}
	return out, nil
}

func (a evalConversationAdapter) GetForUser(_ context.Context, _, conversationID string) (*conversation.View, error) {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	c, ok := a.s.conversations[conversationID]
	if !ok {
		return nil, errors.New("conversation not found")
	}
	cp := *c
	return &conversation.View{Conversation: &cp, Title: cp.Title, Turns: append([]store.Turn(nil), a.s.turns[conversationID]...)}, nil
}

func (a evalConversationAdapter) RenameForUser(_ context.Context, _, conversationID, title string) error {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	c, ok := a.s.conversations[conversationID]
	if !ok {
		return errors.New("conversation not found")
	}
	c.Title = title
	return nil
}

func (a evalConversationAdapter) ArchiveForUser(_ context.Context, _, conversationID string) error {
	a.s.mu.Lock()
	defer a.s.mu.Unlock()
	c, ok := a.s.conversations[conversationID]
	if !ok {
		return errors.New("conversation not found")
	}
	c.DeleteAt = model.GetMillis()
	return nil
}

// staticAuthProvider supplies a user ID without requiring a live Mattermost server
// for plugin-backed tool evals.
type evalStaticAuthProvider struct {
	user *model.User
}

func (a *evalStaticAuthProvider) ValidateAuth(context.Context) error { return nil }
func (a *evalStaticAuthProvider) GetAuthenticatedMattermostClient(context.Context) (*model.Client4, error) {
	return model.NewAPIv4Client("http://localhost:8065"), nil
}
func (a *evalStaticAuthProvider) GetAuthenticatedUser(context.Context) (*model.User, error) {
	return a.user, nil
}

type evalServerConfig struct{}

func (evalServerConfig) GetMMServerURL() string         { return "http://localhost:8065" }
func (evalServerConfig) GetMMInternalServerURL() string { return "http://localhost:8065" }
func (evalServerConfig) GetDevMode() bool               { return false }
func (evalServerConfig) GetTrackAIGenerated() bool      { return false }

func runPluginToolsEval(e *evals.EvalT, user *model.User, state *evalPluginState, userMessage string, rubrics []string, requiredTools [][]string) string {
	e.Helper()

	mcpSrv := gomcp.NewServer(&gomcp.Implementation{Name: "eval-plugin-mcp", Version: "0.1.0"}, nil)
	provider := tools.NewMattermostToolProvider(
		&evalStaticAuthProvider{user: user},
		&testLogger{t: e.T},
		evalServerConfig{},
		tools.AccessModeRemote,
		nil,
		nil,
		func() bool { return true },
		tools.PluginBackends{
			Agents:        state,
			AutoReply:     evalAutoReplyAdapter{s: state},
			Conversations: evalConversationAdapter{s: state},
			Skills:        state,
		},
	)
	provider.ProvideTools(mcpSrv)

	mcpTools := mcpToolsToLLMTools(e, mcpSrv)
	require.NotEmpty(e, mcpTools)

	toolStore := llm.NewToolStore()
	toolStore.AddTools(mcpTools)

	llmContext := llm.NewContext()
	llmContext.Tools = toolStore
	llmContext.RequestingUser = user
	llmContext.Channel = &model.Channel{Type: model.ChannelTypeDirect}
	llmContext.Team = &model.Team{Id: "team1234567890123456789012", Name: "eval-team", DisplayName: "Eval Team"}
	llmContext.ServerName = "Eval Server"
	llmContext.CompanyName = "Eval Corp"
	llmContext.BotName = "AI Assistant"
	llmContext.BotUsername = "ai-bot"
	llmContext.BotModel = "eval-model"

	promptsObj, err := llm.NewPrompts(prompts.PromptsFolder)
	require.NoError(e, err)
	systemPrompt, err := promptsObj.Format(prompts.PromptDirectMessageQuestionSystem, llmContext)
	require.NoError(e, err)

	loggedLLM := &evalStreamLogger{inner: e.LLM, t: e.T}
	runner := toolrunner.New(loggedLLM)
	runResult, err := runner.Run(context.Background(), llm.CompletionRequest{
		Posts: []llm.Post{
			{Role: llm.PostRoleSystem, Message: systemPrompt},
			{Role: llm.PostRoleUser, Message: userMessage},
		},
		Context:   llmContext,
		Operation: llm.OperationConversation,
	}, func(llm.ToolCall) bool { return true }, nil)
	require.NoError(e, err)

	response, err := runResult.Stream.ReadAll()
	require.NoError(e, err)
	require.NotEmpty(e, response)
	e.Logf("LLM response:\n%s", response)

	calledTools := loggedLLM.CalledTools()
	for _, alternatives := range requiredTools {
		found := slices.ContainsFunc(alternatives, func(tool string) bool { return slices.Contains(calledTools, tool) })
		assert.True(e, found, "None of the tools %v was called (called: %v)", alternatives, calledTools)
	}

	evals.LLMRubricsT(e, rubrics, response)
	return response
}

// ---------------------------------------------------------------------------
// Plugin-backed tool evals (Categories 1, 2, 7, 8)
// ---------------------------------------------------------------------------

func TestSkillsManagementFlowEval(t *testing.T) {
	evals.NumEvalsOrSkip(t)

	user := &model.User{Id: "user1234567890123456789012", Username: "alice.eval", FirstName: "Alice", LastName: "Eval"}
	channelID := "chan1234567890123456789012"

	evals.Run(t, "skills create pin and render flow", func(e *evals.EvalT) {
		state := newEvalPluginState(user.Id, channelID)
		runPluginToolsEval(e, user, state,
			"Create a personal skill called 'Standup Summary' with a brief description so agents know to use it for daily standups. Its template should ask for yesterday's progress, today's plan, and blockers in #{{.ChannelName}}. Pin it for me, then render a preview so I can see how it looks.",
			[]string{
				"Confirms the Standup Summary skill was created and pinned",
				"Shows the rendered preview mentioning migration-planning",
			},
			[][]string{{"create_skill"}, {"set_skill_pin"}, {"render_skill"}},
		)

		var created *skills.Skill
		for _, sk := range state.skills {
			if strings.EqualFold(sk.Name, "Standup Summary") {
				cp := sk
				created = &cp
				break
			}
		}
		require.NotNil(e, created, "Standup Summary skill should be persisted")
		assert.NotEmpty(e, created.Description)
		assert.Contains(e, created.Template, "{{.ChannelName}}")
		assert.True(e, state.skillPins[created.ID], "created skill should be pinned")
	})
}

func TestAgentManagementAndVersioningFlowEval(t *testing.T) {
	evals.NumEvalsOrSkip(t)

	user := &model.User{Id: "user1234567890123456789012", Username: "alice.eval", FirstName: "Alice", LastName: "Eval"}
	channelID := "chan1234567890123456789012"

	evals.Run(t, "agent creation and version rollback flow", func(e *evals.EvalT) {
		state := newEvalPluginState(user.Id, channelID)
		runPluginToolsEval(e, user, state,
			"Check which AI services are configured, then create a new agent named 'Incident Commander' with username 'incident-cmd' on the Anthropic service, instructed to help triage production outages. Also inspect the version history of our existing Helper agent and restore it back to version 1.",
			[]string{
				"Confirms the Incident Commander agent was created on the Anthropic service",
				"Confirms the Helper agent was restored to version 1",
			},
			[][]string{{"list_ai_services"}, {"create_agent"}, {"list_agents"}, {"list_agent_versions"}, {"restore_agent_version"}},
		)

		var foundNew bool
		for _, a := range state.agents {
			if a.Name == "incident-cmd" {
				foundNew = true
				assert.Equal(e, "svc_anthropic_123456789012", a.ServiceID)
			}
		}
		assert.True(e, foundNew, "incident-cmd agent should have been created")
		helper := state.agents["agnthelper1234567890123456"]
		require.NotNil(e, helper)
		assert.Equal(e, "Give concise, friendly answers.", helper.CustomInstructions, "Helper should be restored to v1 instructions")
	})
}

func TestAutoReplyAndConversationsFlowEval(t *testing.T) {
	evals.NumEvalsOrSkip(t)

	user := &model.User{Id: "user1234567890123456789012", Username: "alice.eval", FirstName: "Alice", LastName: "Eval"}
	channelID := "chan1234567890123456789012"

	evals.Run(t, "channel autoreply and ai conversation management flow", func(e *evals.EvalT) {
		state := newEvalPluginState(user.Id, channelID)
		runPluginToolsEval(e, user, state,
			fmt.Sprintf("Check the current auto-reply setting for channel %s and update it to auto-reply in threads using our Helper agent. Also list my AI conversations, rename 'Untitled debug' to 'PostgreSQL Migration Notes', and archive 'Scratchpad'.", channelID),
			[]string{
				"Confirms auto-reply on the channel was changed to threads mode with the Helper agent",
				"Confirms 'Untitled debug' was renamed to 'PostgreSQL Migration Notes' and 'Scratchpad' was archived",
			},
			[][]string{{"get_channel_autoreply"}, {"set_channel_autoreply"}, {"list_ai_conversations"}, {"rename_ai_conversation"}, {"archive_ai_conversation"}},
		)

		ar := state.autoReply[channelID]
		require.NotNil(e, ar)
		assert.Equal(e, autoreply.ModeThreads, ar.Mode)
		assert.Equal(e, "bothelper12345678901234567", ar.BotID)

		assert.Equal(e, "PostgreSQL Migration Notes", state.conversations["convdebug12345678901234567"].Title)
		assert.NotZero(e, state.conversations["convscrat12345678901234567"].DeleteAt)
	})
}

// ---------------------------------------------------------------------------
// Core Mattermost new-tool evals against a real Mattermost container
// (Categories 3, 4, 5, 6, 9)
// ---------------------------------------------------------------------------

func TestCoreMattermostNewToolsFlowEval(t *testing.T) {
	evals.NumEvalsOrSkip(t)

	suite := SetupTestSuite(t)
	defer suite.TearDown()
	suite.CreateMCPServer(false)

	ctx := context.Background()
	adminClient := model.NewAPIv4Client(suite.serverURL)
	adminClient.SetToken(suite.adminToken)

	// Enable custom statuses and post priority on the container.
	_, _, err := adminClient.PatchConfig(ctx, &model.Config{
		TeamSettings: model.TeamSettings{
			EnableCustomUserStatuses: model.NewPointer(true),
		},
		ServiceSettings: model.ServiceSettings{
			PostPriority: model.NewPointer(true),
		},
	})
	require.NoError(t, err, "Failed to enable custom statuses and post priority")

	data := seedChannelConversation(t, suite.serverURL, suite.adminToken)
	adminUser := getAdminUser(t, suite)

	// Save Alice's rollback post for the admin user so the triage eval can unsave it.
	_, err = adminClient.UpdatePreferences(ctx, adminUser.Id, model.Preferences{{
		UserId:   adminUser.Id,
		Category: model.PreferenceCategoryFlaggedPost,
		Name:     data.aliceRollbackPost.Id,
		Value:    "true",
	}})
	require.NoError(t, err)

	evals.Run(t, "custom status and preferences flow", func(e *evals.EvalT) {
		runAgenticFlowEval(e, suite, adminUser, data.team,
			"I'm heading to a dentist appointment for the next hour — set my custom status to 'At the dentist' with a tooth emoji, and check my current user preferences.",
			[]string{
				"Confirms the custom status was set to 'At the dentist'",
				"Mentions checking or listing user preferences",
			},
			[][]string{{"set_custom_status"}, {"get_user_preferences"}},
		)

		updatedMe, _, meErr := adminClient.GetUser(ctx, adminUser.Id, "")
		require.NoError(e, meErr)
		cs := updatedMe.GetCustomStatus()
		require.NotNil(e, cs, "custom status should be set on the server")
		assert.Contains(e, strings.ToLower(cs.Text), "dentist")
	})

	evals.Run(t, "post priority unsave and thread read triage flow", func(e *evals.EvalT) {
		// Re-save the rollback post each trial so multi-trial runs stay repeatable.
		_, saveErr := adminClient.UpdatePreferences(ctx, adminUser.Id, model.Preferences{{
			UserId:   adminUser.Id,
			Category: model.PreferenceCategoryFlaggedPost,
			Name:     data.aliceRollbackPost.Id,
			Value:    "true",
		}})
		require.NoError(e, saveErr)

		runAgenticFlowEval(e, suite, adminUser, data.team,
			"Post an important announcement in the Migration Planning channel on the Eval Team asking everyone to confirm they reviewed the cutover plan (require acknowledgement). Also remove the rollback plan post from my saved posts and mark all threads on the Eval Team as read.",
			[]string{
				"Confirms the important post requesting acknowledgement was posted in Migration Planning",
				"Confirms the rollback post was removed from saved posts and threads were marked as read",
			},
			[][]string{{"create_post"}, {"unsave_post"}, {"mark_all_threads_read"}},
		)

		posts, _, postsErr := adminClient.GetPostsForChannel(ctx, data.channel.Id, 0, 10, "", false, false)
		require.NoError(e, postsErr)
		var foundImportant bool
		for _, id := range posts.Order {
			p := posts.Posts[id]
			if p.Metadata != nil && p.Metadata.Priority != nil && p.Metadata.Priority.Priority != nil &&
				*p.Metadata.Priority.Priority == "important" &&
				p.Metadata.Priority.RequestedAck != nil && *p.Metadata.Priority.RequestedAck {
				foundImportant = true
				break
			}
		}
		assert.True(e, foundImportant, "important post with requested_ack should exist in channel")

		flagged, _, flagErr := adminClient.GetFlaggedPostsForUser(ctx, adminUser.Id, 0, 50)
		require.NoError(e, flagErr)
		_, stillSaved := flagged.Posts[data.aliceRollbackPost.Id]
		assert.False(e, stillSaved, "rollback post should no longer be saved")
	})

	evals.Run(t, "group creation membership and sidebar organization flow", func(e *evals.EvalT) {
		suffix := model.NewId()[:6]
		groupHandle := "db-migration-" + suffix
		catName := "Migration " + suffix
		runAgenticFlowEval(e, suite, adminUser, data.team,
			fmt.Sprintf("Create a custom user group named 'Database Migration %s' with mention handle '%s', add alice.eval and bob.eval to it, and verify the group members. Also create a custom sidebar category called '%s' on the Eval Team containing the Migration Planning and Design Review channels.", suffix, groupHandle, catName),
			[]string{
				"Confirms the Database Migration group was created with alice.eval and bob.eval as members",
				"Confirms the Migration sidebar category was created with both channels",
			},
			[][]string{{"create_group"}, {"add_group_members"}, {"get_group_members"}, {"create_sidebar_category"}},
		)

		cats, _, catErr := adminClient.GetSidebarCategoriesForTeamForUser(ctx, adminUser.Id, data.team.Id, "")
		require.NoError(e, catErr)
		var foundCat bool
		for _, cat := range cats.Categories {
			if strings.EqualFold(cat.DisplayName, catName) {
				foundCat = true
				assert.Contains(e, cat.Channels, data.channel.Id)
				assert.Contains(e, cat.Channels, data.designChannel.Id)
			}
		}
		assert.True(e, foundCat, "Migration sidebar category should exist with both channels")
	})

	evals.Run(t, "team creation and invite regeneration flow", func(e *evals.EvalT) {
		suffix := model.NewId()[:6]
		teamSlug := "release-ops-" + suffix
		runAgenticFlowEval(e, suite, adminUser, data.team,
			fmt.Sprintf("Create a new invite-only team called 'Release Ops %s' with URL name '%s', then regenerate its invite link token so the old invite link is invalidated.", suffix, teamSlug),
			[]string{
				"Confirms the invite-only team Release Ops was created",
				"Confirms the invite link token was regenerated and directs the user to copy the new link from Team Settings",
			},
			[][]string{{"create_team"}, {"regenerate_team_invite_id"}},
		)

		team, _, teamErr := adminClient.GetTeamByName(ctx, teamSlug, "")
		require.NoError(e, teamErr)
		assert.Equal(e, "Release Ops "+suffix, team.DisplayName)
		assert.Equal(e, model.TeamInvite, team.Type)
	})
}
