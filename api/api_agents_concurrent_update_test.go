// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"bytes"
	"encoding/json"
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

// gatedBody delivers a request body only after the test releases it, and
// reports when the server first tries to read it, so a write can land while
// the body is still in flight.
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

// gatedGetAgentStore pauses the first GetAgent of an armed agent after it has
// read the row, so a write can land between a request's load of the agent and
// its own write.
type gatedGetAgentStore struct {
	*mockAgentStore
	agentID string
	fired   atomic.Bool
	loaded  chan struct{}
	release chan struct{}
}

func (s *gatedGetAgentStore) GetAgent(id string) (*llm.BotConfig, error) {
	cfg, err := s.mockAgentStore.GetAgent(id)
	// Not sync.Once: later callers, such as the concurrent write itself, must
	// not wait for the paused call.
	if id == s.agentID && s.fired.CompareAndSwap(false, true) {
		close(s.loaded)
		<-s.release
	}
	return cfg, err
}

// setupConcurrentAgentUpdateEnv seeds an agent created by someone else with
// testUserID as its only delegated admin, and a system admin who manages all
// agents.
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
	}
	return e
}

// removeDelegatedAdmin removes testUserID from the agent's admins through the
// system admin's PUT /agents/:agentid.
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
	require.NotContains(t, revoked.AdminUserIDs, testUserID, "the system admin's removal must have been stored")
}

// serveAsync serves req on its own goroutine and delivers the recorder when
// the handler returns.
func serveAsync(e *TestEnvironment, req *http.Request) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, recorder, req)
		done <- recorder
	}()
	return done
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

func assertRejectedAsStale(t *testing.T, recorder *httptest.ResponseRecorder) {
	t.Helper()
	assert.Containsf(t, []int{http.StatusForbidden, http.StatusConflict}, recorder.Result().StatusCode,
		"a request authorized before the caller's admin access was removed must not succeed; got %d: %s",
		recorder.Result().StatusCode, recorder.Body.String())
}

func assertDelegatedAdminStaysRemoved(t *testing.T, e *TestEnvironment) {
	t.Helper()
	stored, err := e.agentStore.GetAgent(concurrentAgentID)
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.NotContains(t, stored.AdminUserIDs, testUserID, "the removed admin must not be written back")
	assert.NotEqual(t, staleInstructions, stored.CustomInstructions, "the stale request's changes must not be stored")
}

// A PUT /agents/:agentid whose body is still arriving when the caller's admin
// access is removed must not succeed or write the caller back as an admin.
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

	select {
	case <-body.firstRead:
	case recorder := <-done:
		require.FailNowf(t, "request finished without reading its body", "status %d: %s", recorder.Result().StatusCode, recorder.Body.String())
	case <-time.After(concurrentWaitLimit):
		require.FailNow(t, "request never read its body")
	}

	removeDelegatedAdmin(t, e)
	close(body.release)

	recorder := waitForResponse(t, done)
	assertRejectedAsStale(t, recorder)
	assertDelegatedAdminStaysRemoved(t, e)
}

// A POST /agents/:agentid/avatar whose image is still arriving when the
// caller's admin access is removed must not succeed or change the bot's image.
func TestUploadAgentAvatarRevokedWhileBodyInFlight(t *testing.T) {
	e := setupConcurrentAgentUpdateEnv(t)
	defer e.Cleanup(t)
	e.mockAPI.On("SetProfileImage", "bot-1", mock.AnythingOfType("[]uint8")).Return(nil).Maybe()

	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	fw, err := w.CreateFormFile("image", "avatar.png")
	require.NoError(t, err)
	_, err = fw.Write([]byte("avatar-image-bytes"))
	require.NoError(t, err)
	require.NoError(t, w.Close())

	body := newGatedBody(&buf)
	req := httptest.NewRequest(http.MethodPost, "/agents/"+concurrentAgentID+"/avatar", body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Mattermost-User-Id", testUserID)
	done := serveAsync(e, req)

	select {
	case <-body.firstRead:
	case recorder := <-done:
		require.FailNowf(t, "request finished without reading its body", "status %d: %s", recorder.Result().StatusCode, recorder.Body.String())
	case <-time.After(concurrentWaitLimit):
		require.FailNow(t, "request never read its body")
	}

	removeDelegatedAdmin(t, e)
	close(body.release)

	recorder := waitForResponse(t, done)
	assertRejectedAsStale(t, recorder)
	e.mockAPI.AssertNotCalled(t, "SetProfileImage", mock.Anything, mock.Anything)
}

// A write to the agent that was authorized against a copy loaded before the
// caller's admin access was removed must not succeed or restore the caller as
// an admin, whatever route saves it.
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
				// Version 1 is the seeded state, which lists testUserID as an
				// admin; version 2 is this edit.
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

			select {
			case <-gated.loaded:
			case recorder := <-done:
				require.FailNowf(t, "request finished without loading the agent", "status %d: %s", recorder.Result().StatusCode, recorder.Body.String())
			case <-time.After(concurrentWaitLimit):
				require.FailNow(t, "request never loaded the agent")
			}

			removeDelegatedAdmin(t, e)
			close(gated.release)

			recorder := waitForResponse(t, done)
			assertRejectedAsStale(t, recorder)
			assertDelegatedAdminStaysRemoved(t, e)
		})
	}
}

// A save that loses to a concurrent rename must leave the bot account on the
// name the winning save stored.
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

	select {
	case <-gated.loaded:
	case recorder := <-done:
		require.FailNowf(t, "request finished without loading the agent", "status %d: %s", recorder.Result().StatusCode, recorder.Body.String())
	case <-time.After(concurrentWaitLimit):
		require.FailNow(t, "request never loaded the agent")
	}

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
