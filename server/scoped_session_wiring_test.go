// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/files"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/llmcontext"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/tools"
	mmapimocks "github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost-plugin-agents/v2/scopedsession"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type wiringMinter struct {
	mu      sync.Mutex
	session *model.Session
	revoked []string
}

func (m *wiringMinter) CreateScopedSession(userID string, _ *model.SessionScope, expiresAt int64) (*model.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.session = &model.Session{Id: model.NewId(), UserId: userID, Token: model.NewId(), ExpiresAt: expiresAt}
	return m.session, nil
}

func (m *wiringMinter) RevokeSession(sessionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.revoked = append(m.revoked, sessionID)
	return nil
}

// heldFileReads lets a test hold a read_file call at the file service, after
// the embedded server has authenticated it, and observe what the real
// service then returns.
type heldFileReads struct {
	inner   *files.Service
	hold    chan struct{}
	entered chan struct{}
	results chan error
}

func (h *heldFileReads) GetContent(ctx context.Context, userID, fileID string, offset, limit int) (files.Content, error) {
	if h.hold != nil {
		h.entered <- struct{}{}
		<-h.hold
	}
	content, err := h.inner.GetContent(ctx, userID, fileID, offset, limit)
	h.results <- err
	return content, err
}

// TestScopedRunReadsThroughEmbeddedServer runs a scoped run's read_file call
// through the production embedded MCP server: the file service must check the
// run's scope instead of the bot's memberships, and refuse a read still in
// flight when the run ends.
func TestScopedRunReadsThroughEmbeddedServer(t *testing.T) {
	botID, requesterID := model.NewId(), model.NewId()
	trigger := &model.Channel{Id: model.NewId(), TeamId: model.NewId(), Type: model.ChannelTypePrivate}
	outside := &model.Channel{Id: model.NewId(), TeamId: model.NewId(), Type: model.ChannelTypeOpen}
	closedTeam := &model.Team{Id: outside.TeamId}
	triggerTeam := &model.Team{Id: trigger.TeamId}
	inScopeFile := &model.FileInfo{Id: model.NewId(), ChannelId: trigger.Id, Name: "notes.txt", Content: "evidence"}
	outsideFile := &model.FileInfo{Id: model.NewId(), ChannelId: outside.Id, Name: "secret.txt", Content: "secret"}

	mmServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v4/users/me" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		assert.NoError(t, json.NewEncoder(w).Encode(&model.User{Id: botID, Username: "scoped-bot"}))
	}))
	t.Cleanup(mmServer.Close)

	minter := &wiringMinter{}
	api := &plugintest.API{}
	for i := 1; i <= 12; i++ {
		args := make([]any, i)
		for j := range args {
			args[j] = mock.Anything
		}
		api.On("LogDebug", args...).Return().Maybe()
		api.On("LogInfo", args...).Return().Maybe()
		api.On("LogWarn", args...).Return().Maybe()
		api.On("LogError", args...).Return().Maybe()
	}
	api.On("GetConfig").Return(&model.Config{ServiceSettings: model.ServiceSettings{
		SiteURL:       model.NewPointer(mmServer.URL),
		ListenAddress: model.NewPointer(strings.TrimPrefix(mmServer.URL, "http://")),
	}}).Maybe()
	api.On("KVGet", mock.Anything).Return(nil, nil).Maybe()
	api.On("GetSession", mock.Anything).Return(func(id string) (*model.Session, *model.AppError) {
		minter.mu.Lock()
		defer minter.mu.Unlock()
		if minter.session != nil && minter.session.Id == id {
			return minter.session, nil
		}
		return nil, model.NewAppError("GetSession", "not_found", nil, "", http.StatusNotFound)
	}).Maybe()
	pluginAPI := pluginapi.NewClient(api, nil)

	mm := mmapimocks.NewMockClient(t)
	mm.EXPECT().HasPermissionToFileAction(mock.Anything, mock.Anything, model.AccessControlPolicyActionDownloadFileAttachment).Return(true).Maybe()
	mm.EXPECT().GetFileInfo(inScopeFile.Id).Return(inScopeFile, nil).Maybe()
	mm.EXPECT().GetFileInfo(outsideFile.Id).Return(outsideFile, nil).Maybe()
	mm.EXPECT().GetChannel(trigger.Id).Return(trigger, nil).Maybe()
	mm.EXPECT().GetChannel(outside.Id).Return(outside, nil).Maybe()
	mm.EXPECT().GetTeam(trigger.TeamId).Return(triggerTeam, nil).Maybe()
	mm.EXPECT().GetTeam(outside.TeamId).Return(closedTeam, nil).Maybe()
	mm.EXPECT().GetConfig().Return(&model.Config{ComplianceSettings: model.ComplianceSettings{Enable: model.NewPointer(false)}}).Maybe()
	// The bot is in neither channel: only the scope can make a file readable.
	mm.EXPECT().HasPermissionToChannel(botID, mock.Anything, model.PermissionReadChannelContent).Return(false).Maybe()
	mm.EXPECT().RolesGrantPermission([]string{model.SystemUserRoleId}, model.PermissionJoinPublicTeams.Id).Return(true).Maybe()

	reads := &heldFileReads{inner: files.New(mm), entered: make(chan struct{}, 1), results: make(chan error, 4)}
	embedded, err := NewEmbeddedMCPServer(pluginAPI, pluginAPI.Log, nil, reads, func() bool { return false }, tools.PluginBackends{})
	require.NoError(t, err)

	manager := mcp.NewClientManager(mcp.Config{
		IdleTimeoutMinutes: 30,
		EmbeddedServer: mcp.EmbeddedServerConfig{
			Enabled:     true,
			ToolConfigs: []mcp.ToolConfig{{Name: "read_file", Policy: mcp.ToolPolicyAsk, Enabled: true}},
		},
	}, pluginAPI.Log, pluginAPI, nil, embedded, http.DefaultClient, nil, mcp.RemoteMCPAlwaysAllowed)
	t.Cleanup(manager.Close)
	manager.SetScopedSessions(minter)

	run, err := manager.MintScopedSession(t.Context(), mcp.ScopedSessionRequest{BotUserID: botID, RequesterID: requesterID, ChannelID: trigger.Id, TeamID: trigger.TeamId})
	require.NoError(t, err)
	access := manager.GetCatalogAccess(t.Context(), mcp.ScopedCatalogRequest(run, requesterID))
	require.Nil(t, access.Errors)
	tools := access.Tools
	var readFile llm.Tool
	for _, tool := range tools {
		if tool.Name == "mattermost__read_file" {
			readFile = tool
		}
	}
	require.NotNil(t, readFile.Resolver, "the scoped catalog must include read_file")

	read := func(fileID string) (string, error) {
		return readFile.Resolver(t.Context(), &llm.Context{BotUserID: botID}, func(args any) error {
			raw, marshalErr := json.Marshal(map[string]any{"file_id": fileID})
			if marshalErr != nil {
				return marshalErr
			}
			return json.Unmarshal(raw, args)
		})
	}

	result, err := read(inScopeFile.Id)
	require.NoError(t, err)
	assert.Contains(t, result, "evidence", "the triggering channel is readable through the scope, without membership")
	require.NoError(t, <-reads.results)

	result, err = read(outsideFile.Id)
	require.NoError(t, err)
	assert.Contains(t, result, "do not have permission")
	require.ErrorIs(t, <-reads.results, files.ErrForbidden)

	reads.hold = make(chan struct{})
	go func() { _, _ = read(inScopeFile.Id) }()
	select {
	case <-reads.entered:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "read_file never reached the file service")
	}
	// Close waits for in-flight tool calls, so release the held read once the
	// run has ended.
	closeErr := make(chan error, 1)
	go func() { closeErr <- run.Close() }()
	require.Eventually(t, run.Closed, 10*time.Second, time.Millisecond)
	close(reads.hold)
	select {
	case err := <-reads.results:
		require.ErrorIs(t, err, scopedsession.ErrRunEnded, "a read in flight when the run ends is refused")
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the held read never finished")
	}
	require.NoError(t, <-closeErr)
	assert.Equal(t, []string{run.Session().Id}, minter.revoked)
}

// TestScopedSessionSupportProbedAtActivation runs the activation probe into
// the client manager and context builder production uses: only a server that
// refuses the probe as a bad request gets a minter, so scoped runs fail closed
// on a server without CreateScopedSession or when the probe errs.
func TestScopedSessionSupportProbedAtActivation(t *testing.T) {
	tests := []struct {
		name        string
		probeResult *model.AppError
		supported   bool
	}{
		{name: "server refuses the probe as invalid", probeResult: model.NewAppError("CreateScopedSession", "app.session.create_scoped.scope_missing.app_error", nil, "", http.StatusBadRequest), supported: true},
		{name: "server has no CreateScopedSession"},
		{name: "probe fails on the server", probeResult: model.NewAppError("CreateScopedSession", "app.internal", nil, "", http.StatusInternalServerError)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			botID := model.NewId()
			api := &plugintest.API{}
			api.On("LogInfo", mock.Anything).Return().Maybe()
			api.On("LogWarn", mock.Anything, mock.Anything, mock.Anything).Return().Maybe()
			api.On("LogDebug", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()
			api.On("KVGet", mock.Anything).Return(nil, nil).Maybe()
			// A server without the method answers like this: the plugin RPC
			// client logs the failed call and returns zero values.
			api.On("CreateScopedSession", (*model.CreateScopedSessionRequest)(nil)).Return(nil, tt.probeResult).Once()
			api.On("CreateScopedSession", mock.MatchedBy(func(req *model.CreateScopedSessionRequest) bool {
				return req != nil && req.UserID == botID
			})).Return(&model.Session{Id: model.NewId(), UserId: botID}, nil).Maybe()
			api.On("RevokeSession", mock.Anything).Return(nil).Maybe()
			pluginAPI := pluginapi.NewClient(api, nil)

			manager := mcp.NewClientManager(mcp.Config{IdleTimeoutMinutes: 30}, pluginAPI.Log, pluginAPI, nil, nil, http.DefaultClient, nil, mcp.RemoteMCPAlwaysAllowed)
			t.Cleanup(manager.Close)
			manager.SetScopedSessions(newScopedSessionMinter(api, &pluginAPI.Log))
			builder := llmcontext.NewLLMContextBuilder(pluginAPI, nil, manager, nil)

			assert.Equal(t, tt.supported, builder.ServerSupportsScopedSessions())
			run, err := manager.MintScopedSession(t.Context(), mcp.ScopedSessionRequest{BotUserID: botID, RequesterID: model.NewId(), ChannelID: model.NewId(), TeamID: model.NewId()})
			if tt.supported {
				require.NoError(t, err)
				require.NoError(t, run.Close())
			} else {
				require.ErrorIs(t, err, mcp.ErrScopedSessionsUnavailable)
				api.AssertNotCalled(t, "CreateScopedSession", mock.MatchedBy(func(req *model.CreateScopedSessionRequest) bool {
					return req != nil && req.UserID == botID
				}))
			}
			api.AssertExpectations(t)
		})
	}
}
