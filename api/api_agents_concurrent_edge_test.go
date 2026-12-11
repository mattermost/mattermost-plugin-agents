// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise/enterprisetest"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// setupAgentManagementEdgeEnv seeds an agent with a valid ID (access policies
// need one), created by someone else, with testUserID as its only delegated
// admin, on a server licensed for attribute-based access.
func setupAgentManagementEdgeEnv(t *testing.T) (*TestEnvironment, string) {
	t.Helper()
	e := setupAgentTestEnvironment(t)
	mockLicensed(e.mockAPI)
	e.OverrideLicense(enterprisetest.LicenseFor(enterprise.LevelEnterpriseAdvanced))
	e.api.accessChecker = accesscontrol.New(accesscontrol.PassthroughClient{}, e.mockAPI, accesscontrol.NoMCPServerIDs, nil)
	e.mockAPI.On("HasPermissionTo", concurrentSysAdminID, mock.Anything).Return(true).Maybe()
	e.mockAPI.On("HasPermissionTo", testUserID, mock.Anything).Return(false).Maybe()

	agentID := model.NewId()
	e.agentStore.agents[agentID] = &llm.BotConfig{
		ID:                 agentID,
		CreatorID:          "creator45678901234567890ab",
		BotUserID:          "bot-1",
		DisplayName:        "Shared Agent",
		Name:               "shared-agent",
		ServiceID:          "svc-1",
		CustomInstructions: "original instructions",
		AdminUserIDs:       []string{testUserID},
		MaxToolTurns:       10,
	}
	return e, agentID
}

// putAgentAsSysAdmin saves the stored agent with overrides through the system
// admin's PUT /agents/:agentid.
func putAgentAsSysAdmin(t *testing.T, e *TestEnvironment, agentID string, overrides map[string]any) {
	t.Helper()
	current, err := e.agentStore.GetAgent(agentID)
	require.NoError(t, err)
	require.NotNil(t, current)
	recorder := doRequest(e.api, http.MethodPut, "/agents/"+agentID, updateAgentBodyFromStored(current, overrides), concurrentSysAdminID)
	require.Equal(t, http.StatusOK, recorder.Result().StatusCode, recorder.Body.String())
}

// A request that manages an agent and whose body is still arriving when the
// caller's admin access is removed must not take effect.
func TestAgentManagementRevokedWhileBodyInFlight(t *testing.T) {
	tests := []struct {
		name    string
		method  string
		path    func(agentID string) string
		payload any
		// prepare runs before the request starts.
		prepare func(t *testing.T, e *TestEnvironment, agentID string)
		// snapshot captures the state the request must leave untouched, after
		// the removal and before the request is allowed to finish.
		snapshot func(t *testing.T, e *TestEnvironment, agentID string) any
		// assertUnchanged compares the state after the request with snapshot.
		assertUnchanged func(t *testing.T, e *TestEnvironment, agentID string, before any)
	}{
		{
			name:   "save agent access policy",
			method: http.MethodPut,
			path:   func(agentID string) string { return "/agents/" + agentID + "/access_policy" },
			payload: map[string]any{
				"rules": []map[string]any{{"actions": []string{"use"}, "expression": `user.attributes.department == "eng"`}},
			},
			prepare: func(t *testing.T, e *TestEnvironment, agentID string) {
				e.mockAPI.On("SaveAccessControlPolicy", mock.Anything, mock.AnythingOfType("*model.AccessControlPolicy")).
					Return(&model.AccessControlPolicy{ID: agentID}, nil).Maybe()
			},
			snapshot: func(*testing.T, *TestEnvironment, string) any { return nil },
			assertUnchanged: func(t *testing.T, e *TestEnvironment, _ string, _ any) {
				e.mockAPI.AssertNotCalled(t, "SaveAccessControlPolicy", mock.Anything, mock.Anything)
			},
		},
		{
			name:    "delete agent version history",
			method:  http.MethodDelete,
			path:    func(agentID string) string { return "/agents/" + agentID + "/versions" },
			payload: map[string]any{"all": true},
			prepare: func(t *testing.T, e *TestEnvironment, agentID string) {
				putAgentAsSysAdmin(t, e, agentID, map[string]any{"customInstructions": "edited instructions"})
			},
			snapshot: func(t *testing.T, e *TestEnvironment, agentID string) any {
				page, err := e.agentStore.ListAgentVersions(agentID, 0, maxAgentVersionPageSize)
				require.NoError(t, err)
				require.Greater(t, len(page.Versions), 1, "there must be earlier versions to delete")
				return len(page.Versions)
			},
			assertUnchanged: func(t *testing.T, e *TestEnvironment, agentID string, before any) {
				page, err := e.agentStore.ListAgentVersions(agentID, 0, maxAgentVersionPageSize)
				require.NoError(t, err)
				assert.Len(t, page.Versions, before.(int), "the agent's earlier versions must not be deleted")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, agentID := setupAgentManagementEdgeEnv(t)
			defer e.Cleanup(t)
			tt.prepare(t, e, agentID)

			payload, err := json.Marshal(tt.payload)
			require.NoError(t, err)
			body := newGatedBody(bytes.NewReader(payload))
			req := httptest.NewRequest(tt.method, tt.path(agentID), body)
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

			putAgentAsSysAdmin(t, e, agentID, map[string]any{"adminUserIDs": []string{}})
			before := tt.snapshot(t, e, agentID)
			close(body.release)

			recorder := waitForResponse(t, done)
			assertRejectedAsStale(t, recorder)
			tt.assertUnchanged(t, e, agentID, before)
		})
	}
}

// conflictingAgentStore loses every write to a concurrent save and answers the
// lookups that follow with lookup.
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
	return store.ErrAgentConflict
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
				assert.Contains(t, recorder.Body.String(), "agent_modified")
			}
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
