// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const (
	concurrentAgentID    = "agent-1"
	concurrentSysAdminID = "sysadmin5678901234567890ab"
	staleInstructions    = "instructions from the stale request"
	concurrentWaitLimit  = 10 * time.Second
)

type gatedBody struct {
	r         io.Reader
	once      sync.Once
	firstRead chan struct{}
	release   chan struct{}
}

func newGatedBody(r io.Reader) *gatedBody {
	return &gatedBody{r: r, firstRead: make(chan struct{}), release: make(chan struct{})}
}

func (g *gatedBody) Read(p []byte) (int, error) {
	g.once.Do(func() {
		close(g.firstRead)
		<-g.release
	})
	return g.r.Read(p)
}

type gatedGetAgentStore struct {
	*mockAgentStore
	agentID string
	fired   atomic.Bool
	loaded  chan struct{}
	release chan struct{}
}

func (s *gatedGetAgentStore) GetAgent(id string) (*llm.BotConfig, error) {
	cfg, err := s.mockAgentStore.GetAgent(id)
	if id == s.agentID && s.fired.CompareAndSwap(false, true) {
		close(s.loaded)
		<-s.release
	}
	return cfg, err
}

type conflictingAgentStore struct {
	*mockAgentStore
	lookup func(inner *mockAgentStore, id string) (*llm.BotConfig, error)
	loaded bool
}

func (s *conflictingAgentStore) GetAgent(id string) (*llm.BotConfig, error) {
	if !s.loaded {
		s.loaded = true
		return s.mockAgentStore.GetAgent(id)
	}
	return s.lookup(s.mockAgentStore, id)
}

func (s *conflictingAgentStore) UpdateAgent(*llm.BotConfig, store.AgentVersionMeta) error {
	return store.ErrAgentStaleUpdate
}

func setupConcurrentAgentUpdateEnv(t *testing.T) *TestEnvironment {
	t.Helper()
	e := setupAgentTestEnvironment(t)
	mockLicensed(e.mockAPI)
	e.mockAPI.On("HasPermissionTo", concurrentSysAdminID, mock.Anything).Return(true).Maybe()
	e.mockAPI.On("HasPermissionTo", testUserID, mock.Anything).Return(false).Maybe()
	e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).Return(&model.Bot{}, nil).Maybe()

	e.agentStore.agents[concurrentAgentID] = &llm.BotConfig{
		ID:                 concurrentAgentID,
		CreatorID:          "creator45678901234567890ab",
		BotUserID:          "bot-1",
		DisplayName:        "Shared Agent",
		Name:               "shared-agent",
		ServiceID:          "svc-1",
		CustomInstructions: "original instructions",
		AdminUserIDs:       []string{testUserID},
		MaxToolTurns:       10,
		UpdateAt:           1000,
	}
	return e
}

func removeDelegatedAdmin(t *testing.T, e *TestEnvironment) {
	t.Helper()
	current, err := e.agentStore.GetAgent(concurrentAgentID)
	require.NoError(t, err)
	require.NotNil(t, current)
	body := updateAgentBodyFromStored(current, map[string]any{"adminUserIDs": []string{}})
	recorder := doRequest(e.api, http.MethodPut, "/agents/"+concurrentAgentID, body, concurrentSysAdminID)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode, recorder.Body.String())

	revoked, err := e.agentStore.GetAgent(concurrentAgentID)
	require.NoError(t, err)
	require.NotContains(t, revoked.AdminUserIDs, testUserID)
}

func serveAsync(e *TestEnvironment, req *http.Request) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, recorder, req)
		done <- recorder
	}()
	return done
}

func waitForSignal(t *testing.T, ch <-chan struct{}, done <-chan *httptest.ResponseRecorder, label string) {
	t.Helper()
	select {
	case <-ch:
	case recorder := <-done:
		require.FailNowf(t, "request finished before "+label, "status %d: %s", recorder.Result().StatusCode, recorder.Body.String())
	case <-time.After(concurrentWaitLimit):
		require.FailNow(t, "timed out waiting for "+label)
	}
}

func waitForResponse(t *testing.T, done <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	select {
	case recorder := <-done:
		return recorder
	case <-time.After(concurrentWaitLimit):
		require.FailNow(t, "request did not complete")
		return nil
	}
}

func assertDelegatedAdminStaysRemoved(t *testing.T, e *TestEnvironment) {
	t.Helper()
	stored, err := e.agentStore.GetAgent(concurrentAgentID)
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.NotContains(t, stored.AdminUserIDs, testUserID, "the removed admin must not be written back")
	assert.NotEqual(t, staleInstructions, stored.CustomInstructions, "the stale request's changes must not be stored")
}

// Reproduces MM-72890: a PUT /agents/:agentid whose body is held open while the
// caller is removed from adminUserIDs must be rejected with 403 and must not
// restore the caller's access.
func TestUpdateAgentRevokedWhileBodyInFlight(t *testing.T) {
	e := setupConcurrentAgentUpdateEnv(t)
	defer e.Cleanup(t)

	snapshot, err := e.agentStore.GetAgent(concurrentAgentID)
	require.NoError(t, err)
	payload, err := json.Marshal(updateAgentBodyFromStored(snapshot, map[string]any{
		"customInstructions": staleInstructions,
	}))
	require.NoError(t, err)

	body := newGatedBody(bytes.NewReader(payload))
	req := httptest.NewRequest(http.MethodPut, "/agents/"+concurrentAgentID, body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Mattermost-User-Id", testUserID)
	done := serveAsync(e, req)

	waitForSignal(t, body.firstRead, done, "body read")
	removeDelegatedAdmin(t, e)
	close(body.release)

	recorder := waitForResponse(t, done)
	assert.Equal(t, http.StatusForbidden, recorder.Result().StatusCode, recorder.Body.String())
	assertDelegatedAdminStaysRemoved(t, e)
}

// A write authorized against a copy loaded before the caller's admin access was
// removed must be rejected with 403 and must not restore the caller as an admin.
func TestAgentWriteRevokedAfterAuthorization(t *testing.T) {
	tests := []struct {
		name        string
		makeRequest func(t *testing.T, e *TestEnvironment) *http.Request
	}{
		{
			name: "update agent",
			makeRequest: func(t *testing.T, e *TestEnvironment) *http.Request {
				snapshot, err := e.agentStore.GetAgent(concurrentAgentID)
				require.NoError(t, err)
				payload, err := json.Marshal(updateAgentBodyFromStored(snapshot, map[string]any{
					"customInstructions": staleInstructions,
				}))
				require.NoError(t, err)
				req := httptest.NewRequest(http.MethodPut, "/agents/"+concurrentAgentID, bytes.NewReader(payload))
				req.Header.Set("Content-Type", "application/json")
				return req
			},
		},
		{
			name: "restore agent version",
			makeRequest: func(t *testing.T, e *TestEnvironment) *http.Request {
				snapshot, err := e.agentStore.GetAgent(concurrentAgentID)
				require.NoError(t, err)
				edit := updateAgentBodyFromStored(snapshot, map[string]any{"customInstructions": "edited instructions"})
				recorder := doRequest(e.api, http.MethodPut, "/agents/"+concurrentAgentID, edit, concurrentSysAdminID)
				require.Equal(t, http.StatusOK, recorder.Result().StatusCode, recorder.Body.String())
				version1, err := e.agentStore.GetAgentVersion(concurrentAgentID, 1)
				require.NoError(t, err)
				require.NotNil(t, version1)
				require.Contains(t, version1.Config.AdminUserIDs, testUserID)
				return httptest.NewRequest(http.MethodPost, "/agents/"+concurrentAgentID+"/versions/1/restore", nil)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupConcurrentAgentUpdateEnv(t)
			defer e.Cleanup(t)

			req := tt.makeRequest(t, e)
			req.Header.Set("Mattermost-User-Id", testUserID)

			gated := &gatedGetAgentStore{
				mockAgentStore: e.agentStore,
				agentID:        concurrentAgentID,
				loaded:         make(chan struct{}),
				release:        make(chan struct{}),
			}
			e.api.agentStore = gated
			done := serveAsync(e, req)

			waitForSignal(t, gated.loaded, done, "agent load")
			removeDelegatedAdmin(t, e)
			close(gated.release)

			recorder := waitForResponse(t, done)
			assert.Equal(t, http.StatusForbidden, recorder.Result().StatusCode, recorder.Body.String())
			assertDelegatedAdminStaysRemoved(t, e)
		})
	}
}

func TestUpdateAgentClientUpdateAt(t *testing.T) {
	tests := []struct {
		name               string
		setup              func(t *testing.T, e *TestEnvironment)
		overrides          map[string]any
		expectedStatus     int
		expectedCode       agentErrorCode
		expectInstructions string
		expectNoPatchBot   bool
	}{
		{
			name: "matching updateAt succeeds",
			overrides: map[string]any{
				"customInstructions": "updated with matching timestamp",
				"updateAt":           int64(1000),
			},
			expectedStatus:     http.StatusOK,
			expectInstructions: "updated with matching timestamp",
		},
		{
			name: "omitted updateAt succeeds for backwards compatibility",
			overrides: map[string]any{
				"customInstructions": "updated without timestamp",
			},
			expectedStatus:     http.StatusOK,
			expectInstructions: "updated without timestamp",
		},
		{
			name: "stale updateAt returns 409 agent_modified without mutating agent or bot",
			setup: func(t *testing.T, e *TestEnvironment) {
				current, err := e.agentStore.GetAgent(concurrentAgentID)
				require.NoError(t, err)
				rec := doRequest(e.api, http.MethodPut, "/agents/"+concurrentAgentID,
					updateAgentBodyFromStored(current, map[string]any{"customInstructions": "newer save"}), concurrentSysAdminID)
				require.Equal(t, http.StatusOK, rec.Result().StatusCode, rec.Body.String())
			},
			overrides: map[string]any{
				"customInstructions": staleInstructions,
				"username":           "stale-rename",
				"updateAt":           int64(1000),
			},
			expectedStatus:     http.StatusConflict,
			expectedCode:       agentErrorAgentModified,
			expectInstructions: "newer save",
			expectNoPatchBot:   true,
		},
		{
			name: "revoked caller sending stale updateAt gets 403 not 409",
			setup: func(t *testing.T, e *TestEnvironment) {
				removeDelegatedAdmin(t, e)
			},
			overrides: map[string]any{
				"customInstructions": staleInstructions,
				"updateAt":           int64(1000),
			},
			expectedStatus:     http.StatusForbidden,
			expectInstructions: "original instructions",
			expectNoPatchBot:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupConcurrentAgentUpdateEnv(t)
			defer e.Cleanup(t)

			snapshot, err := e.agentStore.GetAgent(concurrentAgentID)
			require.NoError(t, err)
			if tt.setup != nil {
				tt.setup(t, e)
			}

			body := updateAgentBodyFromStored(snapshot, tt.overrides)
			recorder := doRequest(e.api, http.MethodPut, "/agents/"+concurrentAgentID, body, testUserID)

			assert.Equal(t, tt.expectedStatus, recorder.Result().StatusCode, recorder.Body.String())
			if tt.expectedCode != "" {
				var errResp agentErrorResponse
				require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &errResp))
				assert.Equal(t, tt.expectedCode, errResp.Code)
			}
			stored, err := e.agentStore.GetAgent(concurrentAgentID)
			require.NoError(t, err)
			assert.Equal(t, tt.expectInstructions, stored.CustomInstructions)
			if tt.expectNoPatchBot {
				e.mockAPI.AssertNotCalled(t, "PatchBot", mock.Anything, mock.Anything)
			}
		})
	}
}

func TestUpdateAgentConflictReportsCurrentState(t *testing.T) {
	tests := []struct {
		name           string
		lookup         func(inner *mockAgentStore, id string) (*llm.BotConfig, error)
		expectedStatus int
	}{
		{
			name: "agent changed by someone else",
			lookup: func(inner *mockAgentStore, id string) (*llm.BotConfig, error) {
				return inner.GetAgent(id)
			},
			expectedStatus: http.StatusConflict,
		},
		{
			name: "agent deleted in the meantime",
			lookup: func(*mockAgentStore, string) (*llm.BotConfig, error) {
				return nil, nil
			},
			expectedStatus: http.StatusNotFound,
		},
		{
			name: "agent cannot be read back",
			lookup: func(*mockAgentStore, string) (*llm.BotConfig, error) {
				return nil, errors.New("db down")
			},
			expectedStatus: http.StatusInternalServerError,
		},
		{
			name: "caller no longer manages the agent",
			lookup: func(inner *mockAgentStore, id string) (*llm.BotConfig, error) {
				cfg, err := inner.GetAgent(id)
				if cfg != nil {
					cfg.AdminUserIDs = nil
				}
				return cfg, err
			},
			expectedStatus: http.StatusForbidden,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupConcurrentAgentUpdateEnv(t)
			defer e.Cleanup(t)
			e.api.agentStore = &conflictingAgentStore{mockAgentStore: e.agentStore, lookup: tt.lookup}

			snapshot, err := e.agentStore.GetAgent(concurrentAgentID)
			require.NoError(t, err)
			body := updateAgentBodyFromStored(snapshot, map[string]any{"customInstructions": staleInstructions})
			recorder := doRequest(e.api, http.MethodPut, "/agents/"+concurrentAgentID, body, testUserID)

			assert.Equal(t, tt.expectedStatus, recorder.Result().StatusCode, recorder.Body.String())
			if tt.expectedStatus == http.StatusConflict {
				var errResp agentErrorResponse
				require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &errResp))
				assert.Equal(t, agentErrorAgentModified, errResp.Code)
			}
		})
	}
}

func TestUpdateAgentRenameConflictKeepsConcurrentName(t *testing.T) {
	e := setupAgentTestEnvironment(t)
	defer e.Cleanup(t)
	mockLicensed(e.mockAPI)
	e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()
	e.mockAPI.On("GetUserByUsername", mock.Anything).
		Return(nil, model.NewAppError("GetUserByUsername", "app.user.missing", nil, "", http.StatusNotFound)).Maybe()

	var mu sync.Mutex
	botName := "old-name"
	currentBot := func() *model.Bot {
		mu.Lock()
		defer mu.Unlock()
		return &model.Bot{UserId: "bot-1", Username: botName, OwnerId: "mattermost-ai"}
	}
	e.mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).Return(func(_ string, patch *model.BotPatch) (*model.Bot, *model.AppError) {
		mu.Lock()
		if patch.Username != nil {
			botName = *patch.Username
		}
		mu.Unlock()
		return currentBot(), nil
	}).Maybe()
	e.mockAPI.On("GetBot", "bot-1", true).Return(func(string, bool) (*model.Bot, *model.AppError) {
		return currentBot(), nil
	}).Maybe()
	e.mockAPI.On("GetBots", mock.AnythingOfType("*model.BotGetOptions")).Return(func(*model.BotGetOptions) ([]*model.Bot, *model.AppError) {
		return []*model.Bot{currentBot()}, nil
	}).Maybe()
	e.mockAPI.On("GetUser", "bot-1").Return(func(string) (*model.User, *model.AppError) {
		return &model.User{Id: "bot-1", Username: currentBot().Username, IsBot: true, LastPictureUpdate: 1}, nil
	}).Maybe()
	e.mockAPI.On("KVSetWithOptions", mock.AnythingOfType("string"), mock.AnythingOfType("[]uint8"), mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil).Maybe()
	e.mockAPI.On("KVDelete", mock.AnythingOfType("string")).Return(nil).Maybe()

	botsCfg := &config.Container{}
	botsCfg.Update(e.api.configStore.(*mockConfigStore).cfg)
	e.bots = bots.New(e.mockAPI, e.client, enterprise.NewLicenseChecker(e.client), botsCfg, e.agentStore, newPassthroughAccessChecker(), &http.Client{}, nil)
	e.api.bots = e.bots
	e.installServiceLLM(&FakeLLM{})

	stored := &llm.BotConfig{
		ID: concurrentAgentID, CreatorID: testUserID, BotUserID: "bot-1",
		DisplayName: "Agent", Name: "old-name", ServiceID: "svc-1",
	}
	e.agentStore.agents[concurrentAgentID] = stored
	e.bots.SetBotsForTesting([]*bots.Bot{
		bots.NewBot(*stored, llm.ServiceConfig{}, currentBot(), nil),
	})

	gated := &gatedGetAgentStore{
		mockAgentStore: e.agentStore,
		agentID:        concurrentAgentID,
		loaded:         make(chan struct{}),
		release:        make(chan struct{}),
	}
	e.api.agentStore = gated

	payload, err := json.Marshal(updateAgentBodyFromStored(stored, map[string]any{"username": "name-a"}))
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPut, "/agents/"+concurrentAgentID, bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Mattermost-User-Id", testUserID)
	done := serveAsync(e, req)

	waitForSignal(t, gated.loaded, done, "agent load")

	current, err := e.agentStore.GetAgent(concurrentAgentID)
	require.NoError(t, err)
	other := doRequest(e.api, http.MethodPut, "/agents/"+concurrentAgentID, updateAgentBodyFromStored(current, map[string]any{"username": "name-b"}), testUserID)
	require.Equal(t, http.StatusOK, other.Result().StatusCode, other.Body.String())
	close(gated.release)

	recorder := waitForResponse(t, done)
	assert.Equal(t, http.StatusConflict, recorder.Result().StatusCode, recorder.Body.String())

	final, err := e.agentStore.GetAgent(concurrentAgentID)
	require.NoError(t, err)
	assert.Equal(t, "name-b", final.Name)
	assert.Equal(t, "name-b", currentBot().Username, "the bot account must follow the stored agent")
	assert.NotNil(t, e.bots.GetBotMentioned("@name-b hi"), "the stored name must keep routing to the agent")
	assert.Nil(t, e.bots.GetBotMentioned("@name-a hi"), "the lost save's name must not route to the agent")
}

func TestUpdateAgentRenameUsernameConflictCodes(t *testing.T) {
	tests := []struct {
		name     string
		callerID string
		holder   *model.User
		wantCode agentErrorCode
	}{
		{
			name:     "active user returns username_taken",
			callerID: concurrentSysAdminID,
			holder:   &model.User{Id: "other-user", Username: "taken-name"},
			wantCode: agentErrorUsernameTaken,
		},
		{
			name:     "deactivated bot tells sysadmin username_held_by_deactivated_bot",
			callerID: concurrentSysAdminID,
			holder:   &model.User{Id: "other-bot", Username: "taken-name", IsBot: true, DeleteAt: 12345},
			wantCode: agentErrorUsernameHeldByDeactivatedBot,
		},
		{
			name:     "deactivated bot tells non-sysadmin username_taken",
			callerID: testUserID,
			holder:   &model.User{Id: "other-bot", Username: "taken-name", IsBot: true, DeleteAt: 12345},
			wantCode: agentErrorUsernameTaken,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupConcurrentAgentUpdateEnv(t)
			defer e.Cleanup(t)
			e.mockAPI.On("GetUserByUsername", "taken-name").Return(tt.holder, nil)

			snapshot, err := e.agentStore.GetAgent(concurrentAgentID)
			require.NoError(t, err)
			body := updateAgentBodyFromStored(snapshot, map[string]any{"username": "taken-name"})
			recorder := doRequest(e.api, http.MethodPut, "/agents/"+concurrentAgentID, body, tt.callerID)

			require.Equal(t, http.StatusConflict, recorder.Result().StatusCode, recorder.Body.String())
			var errResp agentErrorResponse
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &errResp))
			assert.Equal(t, tt.wantCode, errResp.Code)
		})
	}
}

func TestUploadAgentAvatarRejectsOversizedBody(t *testing.T) {
	tests := []struct {
		name      string
		imageSize int
	}{
		{name: "image over the image limit", imageSize: 10<<20 + 1},
		{name: "body over the request limit", imageSize: maxAvatarRequestBodyBytes + 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupConcurrentAgentUpdateEnv(t)
			defer e.Cleanup(t)
			e.mockAPI.On("SetProfileImage", "bot-1", mock.AnythingOfType("[]uint8")).Return(nil).Maybe()

			var buf bytes.Buffer
			w := multipart.NewWriter(&buf)
			fw, err := w.CreateFormFile("image", "avatar.png")
			require.NoError(t, err)
			_, err = fw.Write(make([]byte, tt.imageSize))
			require.NoError(t, err)
			require.NoError(t, w.Close())

			req := httptest.NewRequest(http.MethodPost, "/agents/"+concurrentAgentID+"/avatar", &buf)
			req.Header.Set("Content-Type", w.FormDataContentType())
			req.Header.Set("Mattermost-User-Id", testUserID)
			recorder := waitForResponse(t, serveAsync(e, req))

			assert.Equal(t, http.StatusRequestEntityTooLarge, recorder.Result().StatusCode, recorder.Body.String())
			e.mockAPI.AssertNotCalled(t, "SetProfileImage", mock.Anything, mock.Anything)
		})
	}
}
