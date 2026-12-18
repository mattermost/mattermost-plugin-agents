// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package llmcontext

import (
	stdcontext "context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise/enterprisetest"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmtools"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/scopedsession"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

var scopedTestTeamID = model.NewId()

type scopedTestConfig struct {
	channelToolCalling bool
}

func (c *scopedTestConfig) GetServiceByID(string) (llm.ServiceConfig, bool) {
	return llm.ServiceConfig{}, false
}

func (c *scopedTestConfig) EnableChannelMentionToolCalling() bool {
	return c.channelToolCalling
}

type recordingScopedMinter struct {
	mu        sync.Mutex
	createErr error
	// rejectChannelIDs makes the server refuse a scope that lists any of them,
	// as it does for a channel that no longer exists.
	rejectChannelIDs []string
	userIDs          []string
	scopes           []model.SessionScope
	revoked          []string
}

func (m *recordingScopedMinter) CreateScopedSession(userID string, scope *model.SessionScope, expiresAt int64) (*model.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.createErr != nil {
		return nil, m.createErr
	}
	for _, id := range m.rejectChannelIDs {
		if slices.Contains(scope.Resources.ChannelIDs, id) {
			return nil, errors.New("missing channels")
		}
	}
	m.userIDs = append(m.userIDs, userID)
	m.scopes = append(m.scopes, *scope)
	return &model.Session{Id: model.NewId(), UserId: userID, Token: model.NewId(), ExpiresAt: expiresAt}, nil
}

func (m *recordingScopedMinter) RevokeSession(sessionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.revoked = append(m.revoked, sessionID)
	return nil
}

// scopedCatalogProvider mints through a real ClientManager and serves a fixed
// catalog, recording each request so tests can see which identity it used.
type scopedCatalogProvider struct {
	*mcp.ClientManager
	tools []llm.Tool
	reqs  []mcp.CatalogRequest
}

func (p *scopedCatalogProvider) GetToolsWithSelection(_ stdcontext.Context, req mcp.CatalogRequest, _ mcp.ToolSelection) ([]llm.Tool, *mcp.Errors) {
	p.reqs = append(p.reqs, req)
	return p.tools, nil
}

type scopedTestEnv struct {
	level               enterprise.Level
	noScopedSessions    bool
	channelToolCalling  bool
	requesterCannotRead bool
	// requesterCannotReadContent grants read_channel but denies
	// read_channel_content, like a delegated admin role that is not a member.
	requesterCannotReadContent bool
	liveChannel                *model.Channel
	liveChannelErr             *model.AppError
	compliance                 bool
	usersCannotJoin            bool
}

func defaultScopedTestEnv() scopedTestEnv {
	return scopedTestEnv{level: enterprise.LevelEnterprise, channelToolCalling: true}
}

func newScopedTestBuilder(t *testing.T, env scopedTestEnv, toolProvider ToolProvider, mcpProvider MCPToolProvider) (*Builder, func() []*model.AuditRecord) {
	t.Helper()

	mockAPI := &plugintest.API{}
	cfg := &model.Config{}
	if env.compliance {
		cfg.ComplianceSettings.Enable = model.NewPointer(true)
	}
	mockAPI.On("GetConfig").Return(cfg).Maybe()
	mockAPI.On("RolesGrantPermission", mock.Anything, model.PermissionJoinPublicTeams.Id).Return(!env.usersCannotJoin).Maybe()
	mockAPI.On("GetLicense").Return(enterprisetest.LicenseFor(env.level)).Maybe()
	mockAPI.On("GetTeam", mock.Anything).Return(&model.Team{Id: scopedTestTeamID, Name: "acme", DisplayName: "Acme"}, nil).Maybe()
	switch {
	case env.liveChannelErr != nil:
		mockAPI.On("GetChannel", mock.Anything).Return(nil, env.liveChannelErr).Maybe()
	case env.liveChannel != nil:
		mockAPI.On("GetChannel", mock.Anything).Return(env.liveChannel, nil).Maybe()
	default:
		mockAPI.On("GetChannel", mock.Anything).Return(&model.Channel{TeamId: scopedTestTeamID, Type: model.ChannelTypePrivate}, nil).Maybe()
	}
	mockAPI.On("HasPermissionToChannel", mock.Anything, mock.Anything, model.PermissionReadChannel).Return(!env.requesterCannotRead).Maybe()
	mockAPI.On("HasPermissionToChannel", mock.Anything, mock.Anything, model.PermissionReadChannelContent).Return(!env.requesterCannotRead && !env.requesterCannotReadContent).Maybe()
	mockAPI.On("HasPermissionToTeam", mock.Anything, mock.Anything, model.PermissionReadPublicChannel).Return(true).Maybe()
	for i := 1; i <= 10; i++ {
		args := make([]any, i)
		for j := range args {
			args[j] = mock.Anything
		}
		mockAPI.On("LogDebug", args...).Maybe().Return()
		mockAPI.On("LogInfo", args...).Maybe().Return()
		mockAPI.On("LogWarn", args...).Maybe().Return()
		mockAPI.On("LogError", args...).Maybe().Return()
	}
	var mu sync.Mutex
	var records []*model.AuditRecord
	mockAPI.On("LogAuditRec", mock.Anything).Run(func(args mock.Arguments) {
		mu.Lock()
		defer mu.Unlock()
		records = append(records, args.Get(0).(*model.AuditRecord))
	}).Maybe().Return()

	if p, ok := mcpProvider.(*scopedCatalogProvider); ok && env.noScopedSessions {
		p.SetScopedSessions(nil)
	}
	builder := NewLLMContextBuilder(pluginapi.NewClient(mockAPI, nil), toolProvider, mcpProvider, &scopedTestConfig{channelToolCalling: env.channelToolCalling})
	return builder, func() []*model.AuditRecord {
		mu.Lock()
		defer mu.Unlock()
		return append([]*model.AuditRecord(nil), records...)
	}
}

func scopedTestBotConfig() llm.BotConfig {
	return llm.BotConfig{
		ID:                    "agent-id",
		Name:                  "matty",
		ScopedChannelMode:     true,
		UseServiceAccountAuth: true,
		ScopedExtraChannelIDs: []string{model.NewId()},
		EnabledMCPTools: []llm.EnabledMCPTool{
			{ServerOrigin: mcp.EmbeddedClientKey, ToolName: "read_channel"},
			{ServerOrigin: mcp.EmbeddedClientKey, ToolName: "create_post"},
			{ServerOrigin: "https://jira.example.com", ToolName: "get_issue"},
			{ServerOrigin: "plugin://com.example.mcp", ToolName: "plugin_tool"},
		},
	}
}

func newScopedTestBot(cfg llm.BotConfig) *bots.Bot {
	return newTestBotWithMMBot(cfg, &model.Bot{UserId: model.NewId(), Username: "matty"})
}

func TestScopedChannelModeActive(t *testing.T) {
	publicChannel := &model.Channel{Id: model.NewId(), Type: model.ChannelTypeOpen}
	privateChannel := &model.Channel{Id: model.NewId(), Type: model.ChannelTypePrivate}

	tests := []struct {
		name    string
		cfg     func(*llm.BotConfig)
		env     func(*scopedTestEnv)
		channel *model.Channel
		active  bool
	}{
		{name: "every prerequisite holds in a public channel", channel: publicChannel, active: true},
		{name: "every prerequisite holds in a private channel", channel: privateChannel, active: true},
		{name: "setting off", cfg: func(c *llm.BotConfig) { c.ScopedChannelMode = false }, channel: publicChannel},
		{name: "service accounts off", cfg: func(c *llm.BotConfig) { c.UseServiceAccountAuth = false }, channel: publicChannel},
		{name: "every MCP tool enabled automatically", cfg: func(c *llm.BotConfig) { c.AutoEnableNewMCPTools = true }, channel: publicChannel},
		{name: "below Enterprise", env: func(e *scopedTestEnv) { e.level = enterprise.LevelProfessional }, channel: publicChannel},
		{name: "server cannot create scoped sessions", env: func(e *scopedTestEnv) { e.noScopedSessions = true }, channel: publicChannel},
		{name: "channel tool calling off", env: func(e *scopedTestEnv) { e.channelToolCalling = false }, channel: publicChannel},
		{name: "DM", channel: &model.Channel{Id: model.NewId(), Type: model.ChannelTypeDirect}},
		{name: "group message", channel: &model.Channel{Id: model.NewId(), Type: model.ChannelTypeGroup}},
		{name: "no channel"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := scopedTestBotConfig()
			if tt.cfg != nil {
				tt.cfg(&cfg)
			}
			env := defaultScopedTestEnv()
			if tt.env != nil {
				tt.env(&env)
			}
			builder, _ := newScopedTestBuilder(t, env, &emptyToolProvider{}, newScopedCatalogProvider(t, &recordingScopedMinter{}, nil))
			assert.Equal(t, tt.active, builder.ScopedChannelModeActive(newScopedTestBot(cfg), tt.channel))
		})
	}
}

func newScopedCatalogProvider(t *testing.T, minter scopedsession.Minter, tools []llm.Tool, missingChannelIDs ...string) *scopedCatalogProvider {
	t.Helper()
	mockAPI := &plugintest.API{}
	for _, id := range missingChannelIDs {
		mockAPI.On("GetChannel", id).Return(nil, &model.AppError{StatusCode: http.StatusNotFound}).Maybe()
	}
	for i := 1; i <= 10; i++ {
		args := make([]any, i)
		for j := range args {
			args[j] = mock.Anything
		}
		mockAPI.On("LogDebug", args...).Maybe().Return()
		mockAPI.On("LogWarn", args...).Maybe().Return()
	}
	mockAPI.On("KVGet", mock.Anything).Return(nil, nil).Maybe()
	mockAPI.On("GetChannel", mock.Anything).Return(&model.Channel{}, nil).Maybe()
	client := pluginapi.NewClient(mockAPI, nil)
	manager := mcp.NewClientManager(mcp.Config{IdleTimeoutMinutes: 30}, client.Log, client, nil, nil, http.DefaultClient, nil, mcp.RemoteMCPAlwaysAllowed)
	t.Cleanup(manager.Close)
	manager.SetScopedSessions(minter)
	return &scopedCatalogProvider{ClientManager: manager, tools: tools}
}

func scopedTestMCPCatalog() []llm.Tool {
	readTool := testMCPTool("mattermost__read_channel", mcp.EmbeddedClientKey, "read")
	readTool.ReadOnly = true
	return []llm.Tool{
		readTool,
		testMCPTool("mattermost__create_post", mcp.EmbeddedClientKey, "write"),
		testMCPTool("jira__get_issue", "https://jira.example.com", "service account Jira"),
		testMCPTool("example__plugin_tool", "plugin://com.example.mcp", "another plugin"),
	}
}

func TestScopedChannelTurnCatalog(t *testing.T) {
	requester := &model.User{Id: model.NewId(), Username: "alice"}
	channel := &model.Channel{Id: model.NewId(), TeamId: scopedTestTeamID, Type: model.ChannelTypePrivate}
	turn := llm.ScopedTurn{TriggerPostID: model.NewId(), ThreadRootID: model.NewId(), ConversationID: model.NewId()}

	minter := &recordingScopedMinter{}
	provider := newScopedCatalogProvider(t, minter, scopedTestMCPCatalog())
	builder, auditRecords := newScopedTestBuilder(t, defaultScopedTestEnv(), &staticToolProvider{tools: []llm.Tool{testBuiltinTool("web_search")}}, provider)
	cfg := scopedTestBotConfig()
	bot := newScopedTestBot(cfg)

	llmContext := builder.BuildLLMContextUserRequest(bot, requester, channel,
		builder.WithLLMContextScopedChannelTurn(turn),
		builder.WithLLMContextTools(stdcontext.Background(), bot),
	)

	require.True(t, llmContext.ToolsScoped)
	assert.ElementsMatch(t, []string{"web_search", "mattermost__read_channel", "jira__get_issue"}, toolNames(llmContext.Tools),
		"write tools and other plugins' MCP tools never enter a scoped catalog")

	require.Len(t, provider.reqs, 1)
	req := provider.reqs[0]
	require.NotNil(t, req.Scoped, "the catalog must connect through the scoped session")
	assert.True(t, req.ServiceAccount)
	assert.Equal(t, bot.BotUserID(), req.RemoteOwnerID)
	assert.Equal(t, requester.Id, req.InvokingUserID, "access policy is still evaluated for the requester")

	require.Equal(t, []string{bot.BotUserID()}, minter.userIDs, "the session belongs to the agent's bot")
	scope := minter.scopes[0]
	assert.Equal(t, append([]string{channel.Id}, cfg.ScopedExtraChannelIDs...), scope.Resources.ChannelIDs)
	assert.True(t, scope.Resources.OpenTeamPublicChannels)
	assert.Equal(t, []string{scopedTestTeamID}, scope.Resources.PublicChannelTeamIDs, "the run reads the public channels of the triggering channel's team")
	assert.Equal(t, requester.Id, scope.OnBehalfOfUserID)

	records := auditRecords()
	require.Len(t, records, 1)
	grant := records[0]
	assert.Equal(t, audit.EventAgentScopedSessionGrant, grant.EventName)
	assert.Equal(t, model.AuditStatusSuccess, grant.Status)
	assert.Equal(t, requester.Id, grant.Actor.UserId)
	params := grant.EventData.Parameters
	assert.Equal(t, bot.BotUserID(), params[audit.KeyAgentID])
	assert.Equal(t, channel.Id, params[audit.KeyChannelID])
	assert.Equal(t, turn.TriggerPostID, params[audit.KeyPostID])
	assert.Equal(t, turn.ConversationID, params[audit.KeyConversationID])
	assert.Equal(t, 1, params[audit.KeyScopeExtraChannelCount])
	encoded, err := json.Marshal(grant)
	require.NoError(t, err)
	sessionID := req.Scoped.Session().Id
	assert.NotContains(t, string(encoded), sessionID, "audit records never carry the session ID")
	assert.NotContains(t, string(encoded), req.Scoped.Session().Token)

	assert.Empty(t, minter.revoked)
	assert.False(t, llmContext.ScopedSessionReleased())
	llmContext.ReleaseScopedSession()
	llmContext.ReleaseScopedSession()
	assert.Equal(t, []string{sessionID}, minter.revoked, "releasing the turn revokes its session once")
	assert.True(t, llmContext.ScopedSessionReleased())
}

func TestScopedChannelTurnGrantCountsOnlyChannelsInScope(t *testing.T) {
	channel := &model.Channel{Id: model.NewId(), TeamId: scopedTestTeamID, Type: model.ChannelTypePrivate}
	existing, other, missing := model.NewId(), model.NewId(), model.NewId()

	tests := []struct {
		name       string
		configured []string
		want       int
	}{
		{name: "every extra channel exists", configured: []string{existing, other}, want: 2},
		{name: "one extra channel no longer exists", configured: []string{existing, missing}, want: 1},
		{name: "an extra channel repeats the triggering channel", configured: []string{channel.Id, existing}, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			minter := &recordingScopedMinter{rejectChannelIDs: []string{missing}}
			provider := newScopedCatalogProvider(t, minter, scopedTestMCPCatalog(), missing)
			builder, auditRecords := newScopedTestBuilder(t, defaultScopedTestEnv(), &emptyToolProvider{}, provider)
			cfg := scopedTestBotConfig()
			cfg.ScopedExtraChannelIDs = tt.configured
			bot := newScopedTestBot(cfg)

			llmContext := builder.BuildLLMContextUserRequest(bot, &model.User{Id: model.NewId()}, channel,
				builder.WithLLMContextScopedChannelTurn(llm.ScopedTurn{TriggerPostID: model.NewId(), ConversationID: model.NewId()}),
				builder.WithLLMContextTools(stdcontext.Background(), bot),
			)
			t.Cleanup(llmContext.ReleaseScopedSession)

			require.True(t, llmContext.ToolsScoped)
			records := auditRecords()
			require.Len(t, records, 1)
			assert.Equal(t, tt.want, records[0].EventData.Parameters[audit.KeyScopeExtraChannelCount])
		})
	}
}

func TestScopedChannelTurnCatalogNeedsNamedTools(t *testing.T) {
	tests := []struct {
		name     string
		enabled  []llm.EnabledMCPTool
		expected []string
	}{
		{
			name:     "named tools",
			enabled:  scopedTestBotConfig().EnabledMCPTools,
			expected: []string{"mattermost__read_channel", "jira__get_issue"},
		},
		{
			name: "wildcard entries admit nothing",
			enabled: []llm.EnabledMCPTool{
				{ServerOrigin: mcp.EmbeddedClientKey, ToolName: llm.MCPServerToolWildcard},
				{ServerOrigin: "https://jira.example.com", ToolName: llm.MCPServerToolWildcard},
			},
		},
		{
			name: "a wildcard next to a named tool admits only the named tool",
			enabled: []llm.EnabledMCPTool{
				{ServerOrigin: mcp.EmbeddedClientKey, ToolName: llm.MCPServerToolWildcard},
				{ServerOrigin: "https://jira.example.com", ToolName: "get_issue"},
			},
			expected: []string{"jira__get_issue"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := newScopedCatalogProvider(t, &recordingScopedMinter{}, scopedTestMCPCatalog())
			builder, _ := newScopedTestBuilder(t, defaultScopedTestEnv(), &emptyToolProvider{}, provider)
			cfg := scopedTestBotConfig()
			cfg.EnabledMCPTools = tt.enabled
			bot := newScopedTestBot(cfg)
			channel := &model.Channel{Id: model.NewId(), TeamId: scopedTestTeamID, Type: model.ChannelTypeOpen}

			llmContext := builder.BuildLLMContextUserRequest(bot, &model.User{Id: model.NewId()}, channel,
				builder.WithLLMContextScopedChannelTurn(llm.ScopedTurn{TriggerPostID: model.NewId(), ConversationID: model.NewId()}),
				builder.WithLLMContextTools(stdcontext.Background(), bot),
			)
			t.Cleanup(llmContext.ReleaseScopedSession)

			require.True(t, llmContext.ToolsScoped)
			assert.ElementsMatch(t, tt.expected, toolNames(llmContext.Tools))
		})
	}
}

func TestScopedChannelTurnSeesRevocation(t *testing.T) {
	minter := &recordingScopedMinter{}
	provider := newScopedCatalogProvider(t, minter, scopedTestMCPCatalog())
	builder, _ := newScopedTestBuilder(t, defaultScopedTestEnv(), &emptyToolProvider{}, provider)
	bot := newScopedTestBot(scopedTestBotConfig())

	llmContext := builder.BuildLLMContextUserRequest(bot, &model.User{Id: model.NewId()}, &model.Channel{Id: model.NewId(), TeamId: scopedTestTeamID, Type: model.ChannelTypeOpen},
		builder.WithLLMContextScopedChannelTurn(llm.ScopedTurn{TriggerPostID: model.NewId()}),
		builder.WithLLMContextTools(stdcontext.Background(), bot),
	)
	require.True(t, llmContext.ToolsScoped)
	require.False(t, llmContext.ScopedSessionReleased())

	provider.RevokeScopedSessionsWhere(func(*mcp.ScopedRun) bool { return true })
	assert.True(t, llmContext.ScopedSessionReleased(), "a run revoked because its mode lapsed counts as released")
}

func TestScopedChannelTurnGrantWaitsForConversation(t *testing.T) {
	conversationID := model.NewId()
	tests := []struct {
		name               string
		conversationID     string
		wantConversationID string
	}{
		{name: "conversation created after the context", conversationID: conversationID, wantConversationID: conversationID},
		{name: "released before a conversation exists"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			minter := &recordingScopedMinter{}
			provider := newScopedCatalogProvider(t, minter, scopedTestMCPCatalog())
			builder, auditRecords := newScopedTestBuilder(t, defaultScopedTestEnv(), &emptyToolProvider{}, provider)
			bot := newScopedTestBot(scopedTestBotConfig())

			llmContext := builder.BuildLLMContextUserRequest(bot, &model.User{Id: model.NewId()}, &model.Channel{Id: model.NewId(), TeamId: scopedTestTeamID, Type: model.ChannelTypeOpen},
				builder.WithLLMContextScopedChannelTurn(llm.ScopedTurn{TriggerPostID: model.NewId(), ConversationPending: true}),
				builder.WithLLMContextTools(stdcontext.Background(), bot),
			)
			require.True(t, llmContext.ToolsScoped)
			assert.Empty(t, auditRecords(), "the grant waits for the conversation it belongs to")

			if tt.conversationID != "" {
				llmContext.SetScopedTurnConversation(tt.conversationID)
			}
			llmContext.ReleaseScopedSession()
			llmContext.ReleaseScopedSession()

			records := auditRecords()
			require.Len(t, records, 1, "the grant is recorded exactly once")
			assert.Equal(t, audit.EventAgentScopedSessionGrant, records[0].EventName)
			assert.Equal(t, model.AuditStatusSuccess, records[0].Status)
			assert.Equal(t, tt.wantConversationID, records[0].EventData.Parameters[audit.KeyConversationID])
		})
	}
}

func TestScopedChannelTurnFallsBackOnlyWithApproval(t *testing.T) {
	publicChannel := &model.Channel{Id: model.NewId(), TeamId: scopedTestTeamID, Type: model.ChannelTypeOpen}
	dm := &model.Channel{Id: model.NewId(), Type: model.ChannelTypeDirect}

	tests := []struct {
		name       string
		channel    *model.Channel
		scopedTurn bool
		env        func(*scopedTestEnv)
	}{
		{name: "entry point without a scoped turn", channel: publicChannel},
		{name: "DM", channel: dm, scopedTurn: true},
		{name: "server cannot create scoped sessions", channel: publicChannel, scopedTurn: true, env: func(e *scopedTestEnv) { e.noScopedSessions = true }},
		{name: "channel tool calling off", channel: publicChannel, scopedTurn: true, env: func(e *scopedTestEnv) { e.channelToolCalling = false }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			minter := &recordingScopedMinter{}
			provider := newScopedCatalogProvider(t, minter, scopedTestMCPCatalog())
			env := defaultScopedTestEnv()
			if tt.env != nil {
				tt.env(&env)
			}
			builder, auditRecords := newScopedTestBuilder(t, env, &emptyToolProvider{}, provider)
			bot := newScopedTestBot(scopedTestBotConfig())

			opts := []llm.ContextOption{}
			if tt.scopedTurn {
				opts = append(opts, builder.WithLLMContextScopedChannelTurn(llm.ScopedTurn{TriggerPostID: model.NewId()}))
			}
			opts = append(opts, builder.WithLLMContextTools(stdcontext.Background(), bot))
			llmContext := builder.BuildLLMContextUserRequest(bot, &model.User{Id: model.NewId()}, tt.channel, opts...)

			assert.False(t, llmContext.ToolsScoped, "an unscoped catalog must keep asking for approval")
			assert.Empty(t, minter.userIDs)
			assert.Empty(t, auditRecords())
			require.Len(t, provider.reqs, 1)
			assert.Nil(t, provider.reqs[0].Scoped)
		})
	}
}

func TestScopedChannelTurnMintFailureHasNoMCPTools(t *testing.T) {
	tests := []struct {
		name      string
		createErr error
		env       func(*scopedTestEnv)
	}{
		{name: "server refuses the session", createErr: errors.New("server unavailable")},
		{name: "requester cannot read the channel", env: func(e *scopedTestEnv) { e.requesterCannotRead = true }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			minter := &recordingScopedMinter{createErr: tt.createErr}
			provider := newScopedCatalogProvider(t, minter, scopedTestMCPCatalog())
			env := defaultScopedTestEnv()
			if tt.env != nil {
				tt.env(&env)
			}
			builder, auditRecords := newScopedTestBuilder(t, env, &staticToolProvider{tools: []llm.Tool{testBuiltinTool("web_search")}}, provider)
			bot := newScopedTestBot(scopedTestBotConfig())
			requester := &model.User{Id: model.NewId()}

			llmContext := builder.BuildLLMContextUserRequest(bot, requester, &model.Channel{Id: model.NewId(), TeamId: scopedTestTeamID, Type: model.ChannelTypePrivate},
				builder.WithLLMContextScopedChannelTurn(llm.ScopedTurn{TriggerPostID: model.NewId()}),
				builder.WithLLMContextTools(stdcontext.Background(), bot),
			)

			assert.False(t, llmContext.ToolsScoped)
			assert.Equal(t, []string{"web_search"}, toolNames(llmContext.Tools))
			assert.Empty(t, provider.reqs, "a failed mint must never fall back to the requester's credentials")
			assert.Empty(t, minter.userIDs)

			records := auditRecords()
			require.Len(t, records, 1)
			assert.Equal(t, audit.EventAgentScopedSessionGrant, records[0].EventName)
			assert.Equal(t, model.AuditStatusFail, records[0].Status)
			assert.Equal(t, requester.Id, records[0].Actor.UserId)
		})
	}
}

type panickingCatalogProvider struct {
	*mcp.ClientManager
}

func (p *panickingCatalogProvider) GetToolsWithSelection(stdcontext.Context, mcp.CatalogRequest, mcp.ToolSelection) ([]llm.Tool, *mcp.Errors) {
	panic("catalog failed")
}

func TestScopedChannelTurnPanicRevokesSession(t *testing.T) {
	minter := &recordingScopedMinter{}
	provider := &panickingCatalogProvider{ClientManager: newScopedCatalogProvider(t, minter, nil).ClientManager}
	builder, _ := newScopedTestBuilder(t, defaultScopedTestEnv(), &emptyToolProvider{}, provider)
	bot := newScopedTestBot(scopedTestBotConfig())

	require.PanicsWithValue(t, "catalog failed", func() {
		builder.BuildLLMContextUserRequest(bot, &model.User{Id: model.NewId()}, &model.Channel{Id: model.NewId(), TeamId: scopedTestTeamID, Type: model.ChannelTypeOpen},
			builder.WithLLMContextScopedChannelTurn(llm.ScopedTurn{TriggerPostID: model.NewId()}),
			builder.WithLLMContextTools(stdcontext.Background(), bot),
		)
	})
	require.Len(t, minter.userIDs, 1)
	assert.Len(t, minter.revoked, 1, "a panic while building the catalog still revokes the session")
}

type silentLogger struct{}

func (silentLogger) Debug(string, ...any) {}
func (silentLogger) Info(string, ...any)  {}
func (silentLogger) Warn(string, ...any)  {}
func (silentLogger) Error(string, ...any) {}

// newWebSearchToolProvider is the production built-in tool provider with web
// search turned on plugin-wide.
func newWebSearchToolProvider(t *testing.T) *mmtools.MMToolProvider {
	t.Helper()
	webSearch := mmtools.NewWebSearchService(func() *config.Config {
		return &config.Config{WebSearch: config.WebSearchConfig{
			Enabled:  true,
			Provider: "searxng",
			SearXNG:  config.WebSearchSearXNGConfig{BaseURL: "https://searx.example.com"},
		}}
	}, silentLogger{}, http.DefaultClient, enterprisetest.CheckerAt(enterprise.LevelEnterprise))
	return mmtools.NewMMToolProvider(mocks.NewMockClient(t), webSearch, nil)
}

func TestScopedChannelTurnWebSearchNeedsNamedTools(t *testing.T) {
	webTools := []string{"WebSearch", "WebSearchFetchSource"}
	named := func(names ...string) []llm.EnabledMCPTool {
		enabled := scopedTestBotConfig().EnabledMCPTools
		for _, name := range names {
			enabled = append(enabled, llm.EnabledMCPTool{ServerOrigin: llm.BuiltinToolsOrigin, ToolName: name})
		}
		return enabled
	}

	tests := []struct {
		name       string
		enabled    []llm.EnabledMCPTool
		scopedTurn bool
		channel    *model.Channel
		expected   []string
	}{
		{name: "not named", enabled: named(), scopedTurn: true},
		{name: "search named", enabled: named("WebSearch"), scopedTurn: true, expected: []string{"WebSearch"}},
		{name: "fetch named", enabled: named("WebSearchFetchSource"), scopedTurn: true, expected: []string{"WebSearchFetchSource"}},
		{name: "both named", enabled: named(webTools...), scopedTurn: true, expected: webTools},
		{
			name: "wildcard opts in nothing",
			enabled: append(named(), llm.EnabledMCPTool{ServerOrigin: llm.BuiltinToolsOrigin, ToolName: llm.MCPServerToolWildcard},
				llm.EnabledMCPTool{ServerOrigin: "", ToolName: "WebSearch"}),
			scopedTurn: true,
		},
		{name: "unscoped channel turn keeps the plugin-wide setting", enabled: named(), expected: webTools},
		{
			name:       "DM keeps the plugin-wide setting",
			enabled:    named(),
			scopedTurn: true,
			channel:    &model.Channel{Id: model.NewId(), Type: model.ChannelTypeDirect},
			expected:   webTools,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			toolProvider := newWebSearchToolProvider(t)
			provider := newScopedCatalogProvider(t, &recordingScopedMinter{}, scopedTestMCPCatalog())
			builder, _ := newScopedTestBuilder(t, defaultScopedTestEnv(), toolProvider, provider)
			cfg := scopedTestBotConfig()
			cfg.EnabledMCPTools = tt.enabled
			bot := newScopedTestBot(cfg)
			channel := tt.channel
			if channel == nil {
				channel = &model.Channel{Id: model.NewId(), TeamId: scopedTestTeamID, Type: model.ChannelTypeOpen}
			}

			opts := []llm.ContextOption{}
			if tt.scopedTurn {
				opts = append(opts, builder.WithLLMContextScopedChannelTurn(llm.ScopedTurn{TriggerPostID: model.NewId(), ConversationID: model.NewId()}))
			}
			opts = append(opts, builder.WithLLMContextTools(stdcontext.Background(), bot))
			llmContext := builder.BuildLLMContextUserRequest(bot, &model.User{Id: model.NewId()}, channel, opts...)
			t.Cleanup(llmContext.ReleaseScopedSession)

			var got []string
			for _, name := range toolNames(llmContext.Tools) {
				if slices.Contains(webTools, name) {
					got = append(got, name)
				}
			}
			assert.ElementsMatch(t, tt.expected, got)
		})
	}
}

func TestScopedChannelTurnWithoutSessionStillNeedsNamedWebSearch(t *testing.T) {
	toolProvider := newWebSearchToolProvider(t)
	provider := newScopedCatalogProvider(t, &recordingScopedMinter{createErr: errors.New("mint failed")}, scopedTestMCPCatalog())
	builder, _ := newScopedTestBuilder(t, defaultScopedTestEnv(), toolProvider, provider)
	bot := newScopedTestBot(scopedTestBotConfig())

	llmContext := builder.BuildLLMContextUserRequest(bot, &model.User{Id: model.NewId()}, &model.Channel{Id: model.NewId(), TeamId: scopedTestTeamID, Type: model.ChannelTypeOpen},
		builder.WithLLMContextScopedChannelTurn(llm.ScopedTurn{TriggerPostID: model.NewId()}),
		builder.WithLLMContextTools(stdcontext.Background(), bot),
	)

	assert.NotContains(t, toolNames(llmContext.Tools), "WebSearch")
	assert.NotContains(t, toolNames(llmContext.Tools), "WebSearchFetchSource")
}

func TestScopedRunLapsed(t *testing.T) {
	kept, removed := model.NewId(), model.NewId()
	tests := []struct {
		name   string
		cfg    func(*llm.BotConfig)
		noBot  bool
		lapsed bool
	}{
		{name: "unchanged agent"},
		{name: "extra channel added", cfg: func(c *llm.BotConfig) { c.ScopedExtraChannelIDs = []string{kept, removed, model.NewId()} }},
		{name: "extra channel removed", cfg: func(c *llm.BotConfig) { c.ScopedExtraChannelIDs = []string{kept} }, lapsed: true},
		{name: "scoped mode turned off", cfg: func(c *llm.BotConfig) { c.ScopedChannelMode = false }, lapsed: true},
		{name: "tool added", cfg: func(c *llm.BotConfig) {
			c.EnabledMCPTools = append(c.EnabledMCPTools, llm.EnabledMCPTool{ServerOrigin: mcp.EmbeddedClientKey, ToolName: "search_posts"})
		}},
		{name: "named tool removed", cfg: func(c *llm.BotConfig) { c.EnabledMCPTools = c.EnabledMCPTools[1:] }, lapsed: true},
		{name: "named web search removed", cfg: func(c *llm.BotConfig) {
			c.EnabledMCPTools = slices.DeleteFunc(slices.Clone(c.EnabledMCPTools), func(t llm.EnabledMCPTool) bool {
				return t.ServerOrigin == llm.BuiltinToolsOrigin
			})
		}, lapsed: true},
		{name: "origin formatting changed", cfg: func(c *llm.BotConfig) {
			c.EnabledMCPTools = slices.Clone(c.EnabledMCPTools)
			c.EnabledMCPTools[2].ServerOrigin += "/"
		}},
		{name: "bot gone", noBot: true, lapsed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := newScopedCatalogProvider(t, &recordingScopedMinter{}, nil)
			builder, _ := newScopedTestBuilder(t, defaultScopedTestEnv(), &emptyToolProvider{}, provider)
			cfg := scopedTestBotConfig()
			cfg.ScopedExtraChannelIDs = []string{kept, removed}
			cfg.EnabledMCPTools = append(cfg.EnabledMCPTools, llm.EnabledMCPTool{ServerOrigin: llm.BuiltinToolsOrigin, ToolName: "WebSearch"})
			bot := newScopedTestBot(cfg)
			run, err := provider.MintScopedSession(stdcontext.Background(), mcp.ScopedSessionRequest{
				BotUserID:       bot.BotUserID(),
				RequesterID:     model.NewId(),
				ChannelID:       model.NewId(),
				TeamID:          scopedTestTeamID,
				ExtraChannelIDs: cfg.ScopedExtraChannelIDs,
				EnabledTools:    cfg.EnabledMCPTools,
			})
			require.NoError(t, err)

			if tt.cfg != nil {
				tt.cfg(&cfg)
			}
			current := newTestBotWithMMBot(cfg, &model.Bot{UserId: bot.BotUserID(), Username: "matty"})
			if tt.noBot {
				current = nil
			}
			assert.Equal(t, tt.lapsed, builder.ScopedRunLapsed(current, run))
		})
	}
}

func TestScopedCatalogPreviewMirrorsWebSearchOptIn(t *testing.T) {
	tests := []struct {
		name     string
		named    []string
		expected []string
	}{
		{name: "not named"},
		{name: "named", named: []string{"WebSearch"}, expected: []string{"WebSearch"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			minter := &recordingScopedMinter{}
			provider := newScopedCatalogProvider(t, minter, scopedTestMCPCatalog())
			builder, _ := newScopedTestBuilder(t, defaultScopedTestEnv(), newWebSearchToolProvider(t), provider)
			cfg := scopedTestBotConfig()
			for _, name := range tt.named {
				cfg.EnabledMCPTools = append(cfg.EnabledMCPTools, llm.EnabledMCPTool{ServerOrigin: llm.BuiltinToolsOrigin, ToolName: name})
			}
			bot := newScopedTestBot(cfg)
			channel := &model.Channel{Id: model.NewId(), TeamId: scopedTestTeamID, Type: model.ChannelTypeOpen}

			llmContext := builder.BuildLLMContextUserRequest(bot, &model.User{Id: model.NewId()}, channel,
				builder.WithLLMContextScopedCatalogPreview(),
				builder.WithLLMContextTools(stdcontext.Background(), bot),
			)

			var got []string
			for _, name := range toolNames(llmContext.Tools) {
				if name == "WebSearch" || name == "WebSearchFetchSource" {
					got = append(got, name)
				}
			}
			assert.ElementsMatch(t, tt.expected, got)
			assert.Empty(t, minter.userIDs, "a preview never mints a session")
		})
	}
}

// A scoped turn's system prompt gives the model the IDs it cannot look up and
// says what it can reach; an unscoped channel turn does not.
func TestScopedChannelTurnPromptNamesTheScope(t *testing.T) {
	promptsEngine, err := llm.NewPrompts(prompts.PromptsFolder)
	require.NoError(t, err)
	channel := &model.Channel{Id: model.NewId(), TeamId: scopedTestTeamID, Name: "incidents", DisplayName: "Incidents", Type: model.ChannelTypePrivate}

	tests := []struct {
		name       string
		scopedTurn bool
		contains   []string
		excludes   []string
	}{
		{
			name:       "scoped turn",
			scopedTurn: true,
			contains: []string{
				"Its channel ID is '" + channel.Id + "'",
				"Its team ID is '" + scopedTestTeamID + "'",
				"read-only access to this channel",
				"not accessible in this agent's scope",
			},
			excludes: []string{"should use tools to look them up"},
		},
		{
			name:     "unscoped channel turn",
			excludes: []string{"Its channel ID is", "read-only access to this channel"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := newScopedCatalogProvider(t, &recordingScopedMinter{}, scopedTestMCPCatalog())
			builder, _ := newScopedTestBuilder(t, defaultScopedTestEnv(), &emptyToolProvider{}, provider)
			bot := newScopedTestBot(scopedTestBotConfig())
			opts := []llm.ContextOption{builder.WithLLMContextTools(stdcontext.Background(), bot)}
			if tt.scopedTurn {
				opts = append([]llm.ContextOption{builder.WithLLMContextScopedChannelTurn(llm.ScopedTurn{TriggerPostID: model.NewId()})}, opts...)
			}
			llmContext := builder.BuildLLMContextUserRequest(bot, &model.User{Id: model.NewId(), Username: "alice"}, channel, opts...)
			t.Cleanup(llmContext.ReleaseScopedSession)
			require.Equal(t, tt.scopedTurn, llmContext.ToolsScoped)

			prompt, err := promptsEngine.Format(prompts.PromptStandardPersonalityWithoutLocale, llmContext)
			require.NoError(t, err)
			for _, want := range tt.contains {
				assert.Contains(t, prompt, want)
			}
			for _, unwanted := range tt.excludes {
				assert.NotContains(t, prompt, unwanted)
			}
		})
	}
}

// The grant record states the public-channel grants the server really applies:
// compliance mode turns both off, and users who cannot join teams turn off the
// open-team grant only.
func TestScopedSessionGrantAuditMatchesTheEffectiveGrant(t *testing.T) {
	tests := []struct {
		name         string
		env          func(*scopedTestEnv)
		wantOpenTeam bool
		wantTrigger  bool
	}{
		{name: "defaults", env: func(*scopedTestEnv) {}, wantOpenTeam: true, wantTrigger: true},
		{name: "compliance mode", env: func(e *scopedTestEnv) { e.compliance = true }},
		{name: "users cannot join teams", env: func(e *scopedTestEnv) { e.usersCannotJoin = true }, wantTrigger: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := defaultScopedTestEnv()
			tt.env(&env)
			requester := &model.User{Id: model.NewId(), Username: "alice"}
			channel := &model.Channel{Id: model.NewId(), TeamId: scopedTestTeamID, Type: model.ChannelTypePrivate}
			provider := newScopedCatalogProvider(t, &recordingScopedMinter{}, scopedTestMCPCatalog())
			builder, auditRecords := newScopedTestBuilder(t, env, &staticToolProvider{}, provider)
			bot := newScopedTestBot(scopedTestBotConfig())

			llmContext := builder.BuildLLMContextUserRequest(bot, requester, channel,
				builder.WithLLMContextScopedChannelTurn(llm.ScopedTurn{TriggerPostID: model.NewId(), ConversationID: model.NewId()}),
				builder.WithLLMContextTools(stdcontext.Background(), bot),
			)
			require.True(t, llmContext.ToolsScoped)

			records := auditRecords()
			require.Len(t, records, 1)
			params := records[0].EventData.Parameters
			assert.Equal(t, tt.wantOpenTeam, params[audit.KeyScopeOpenTeamPublicChannels])
			assert.Equal(t, tt.wantTrigger, params[audit.KeyScopeTriggeringTeamPublicChannels])
		})
	}
}

// TestCatalogOptionsApplyInAnyOrder pins that the catalog is built once from
// every option, so the scoped preview and an MCP tool filter hold together
// whatever order a caller passes them in.
func TestCatalogOptionsApplyInAnyOrder(t *testing.T) {
	withoutSearch := func(tool llm.Tool) bool { return tool.Name != "mattermost__search_posts" }

	tests := []struct {
		name  string
		order func(b *Builder, bot *bots.Bot) []llm.ContextOption
	}{
		{
			name: "tools last",
			order: func(b *Builder, bot *bots.Bot) []llm.ContextOption {
				return []llm.ContextOption{b.WithLLMContextScopedCatalogPreview(), b.WithLLMContextMCPToolFilter(withoutSearch), b.WithLLMContextTools(stdcontext.Background(), bot)}
			},
		},
		{
			name: "tools first",
			order: func(b *Builder, bot *bots.Bot) []llm.ContextOption {
				return []llm.ContextOption{b.WithLLMContextTools(stdcontext.Background(), bot), b.WithLLMContextScopedCatalogPreview(), b.WithLLMContextMCPToolFilter(withoutSearch)}
			},
		},
		{
			name: "filter before preview",
			order: func(b *Builder, bot *bots.Bot) []llm.ContextOption {
				return []llm.ContextOption{b.WithLLMContextMCPToolFilter(withoutSearch), b.WithLLMContextTools(stdcontext.Background(), bot), b.WithLLMContextScopedCatalogPreview()}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			searchTool := testMCPTool("mattermost__search_posts", mcp.EmbeddedClientKey, "search")
			searchTool.ReadOnly = true
			provider := newScopedCatalogProvider(t, &recordingScopedMinter{}, append(scopedTestMCPCatalog(), searchTool))
			builder, _ := newScopedTestBuilder(t, defaultScopedTestEnv(), &emptyToolProvider{}, provider)
			cfg := scopedTestBotConfig()
			cfg.EnabledMCPTools = append(cfg.EnabledMCPTools, llm.EnabledMCPTool{ServerOrigin: mcp.EmbeddedClientKey, ToolName: "search_posts"})
			bot := newScopedTestBot(cfg)
			channel := &model.Channel{Id: model.NewId(), TeamId: scopedTestTeamID, Type: model.ChannelTypeOpen}

			llmContext := builder.BuildLLMContextUserRequest(bot, &model.User{Id: model.NewId()}, channel, tt.order(builder, bot)...)

			// The preview drops the embedded write tool and the plugin tool;
			// the filter drops search_posts.
			assert.ElementsMatch(t, []string{"mattermost__read_channel", "jira__get_issue"}, toolNames(llmContext.Tools))
		})
	}
}
