// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise/enterprisetest"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/routines"
	"github.com/mattermost/mattermost-plugin-agents/v2/skills"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type routinesTestConfig struct {
	*testConfigImpl
	enableRoutines bool
}

func (c *routinesTestConfig) EnableRoutines() bool { return c.enableRoutines }

type routinesMemScheduler struct{}

func (routinesMemScheduler) ScheduleOnce(string, time.Time, any) error { return nil }
func (routinesMemScheduler) Cancel(string)                             {}

type apiRoutineTurns struct{}

func (apiRoutineTurns) StartRoutineTurn(context.Context, routines.Routine, routines.TurnMeta) (string, string, error) {
	return "convid", "", nil
}

func (apiRoutineTurns) NotifyRoutineOutcome(context.Context, routines.Routine, string, string) {}

func createTestAgent(t *testing.T, e *TestEnvironment) string {
	t.Helper()
	cfg := &llm.BotConfig{
		Name:        "routines-agent-" + model.NewId()[:8],
		DisplayName: "Routines Agent",
		BotUserID:   model.NewId(),
		CreatorID:   testUserID,
	}
	require.NoError(t, e.api.agentStore.CreateAgent(cfg, store.SystemAgentVersionMeta()))
	return cfg.ID
}

func setupRoutinesAPI(t *testing.T, enable bool) (*TestEnvironment, *routines.Service, string) {
	t.Helper()
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	e := SetupTestEnvironment(t)
	cfg := &routinesTestConfig{testConfigImpl: &testConfigImpl{}, enableRoutines: enable}
	e.api.config = cfg
	e.api.licenseChecker = enterprise.NewLicenseChecker(e.client)
	e.OverrideLicense(enterprisetest.LicenseFor(enterprise.LevelEnterprise))
	e.mockAPI.On("LogError", mock.Anything).Maybe()
	e.mockAPI.On("LogWarn", mock.Anything).Maybe()
	e.mockAPI.On("HasPermissionTo", mock.Anything, mock.Anything).Return(true).Maybe()

	agentID := createTestAgent(t, e)
	svc := routines.NewService(routines.NewMemStoreForTest(), cfg, nil, routinesMemScheduler{})
	e.api.SetRoutinesService(svc)
	return e, svc, agentID
}

func TestAbortRoutineErrorMapping(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	tests := []struct {
		name string
		err  error
		code int
	}{
		{name: "validation", err: routines.ErrValidation, code: http.StatusBadRequest},
		{name: "channel deferred", err: routines.ErrChannelDeferred, code: http.StatusBadRequest},
		{name: "forbidden", err: routines.ErrForbidden, code: http.StatusForbidden},
		{name: "disabled", err: routines.ErrDisabled, code: http.StatusForbidden},
		{name: "not found", err: routines.ErrNotFound, code: http.StatusNotFound},
		{name: "stale", err: routines.ErrStaleUpdate, code: http.StatusConflict},
		{name: "already running", err: routines.ErrAlreadyRunning, code: http.StatusConflict},
		{name: "not running", err: routines.ErrNotRunning, code: http.StatusConflict},
		{name: "limit", err: routines.ErrLimitExceeded, code: http.StatusTooManyRequests},
		{name: "other", err: assert.AnError, code: http.StatusInternalServerError},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
			abortRoutineError(c, tc.err)
			require.True(t, c.IsAborted())
			assert.Equal(t, tc.code, w.Code)
			var body routineErrorResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.NotEmpty(t, body.Error)
			if tc.code >= http.StatusInternalServerError {
				assert.Equal(t, "internal server error", body.Error)
			}
		})
	}
}

func TestRoutinesAPIGates(t *testing.T) {
	t.Run("service unavailable", func(t *testing.T) {
		e := SetupTestEnvironment(t)
		defer e.Cleanup(t)
		e.api.config = &routinesTestConfig{testConfigImpl: &testConfigImpl{}, enableRoutines: true}
		e.api.licenseChecker = enterprise.NewLicenseChecker(e.client)
		e.OverrideLicense(enterprisetest.LicenseFor(enterprise.LevelEnterprise))
		e.mockAPI.On("LogError", mock.Anything).Maybe()

		req := httptest.NewRequest(http.MethodGet, "/agents/"+model.NewId()+"/routines", nil)
		req.Header.Set("Mattermost-User-Id", testUserID)
		rec := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, rec, req)
		assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	})

	t.Run("feature disabled", func(t *testing.T) {
		e, _, agentID := setupRoutinesAPI(t, false)
		defer e.Cleanup(t)

		req := httptest.NewRequest(http.MethodGet, "/agents/"+agentID+"/routines", nil)
		req.Header.Set("Mattermost-User-Id", testUserID)
		rec := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, rec, req)
		assert.Equal(t, http.StatusForbidden, rec.Code)
	})

	t.Run("wrong agent returns not found on get", func(t *testing.T) {
		e, svc, agentID := setupRoutinesAPI(t, true)
		defer e.Cleanup(t)

		created, err := svc.Create(t.Context(), routines.CreateInput{
			Title: "t", Prompt: "p", AgentID: agentID, OwnerUserID: testUserID,
			DaysOfWeek: routines.EveryDay, TimeOfDay: "15:00", Timezone: "UTC",
			IsRecurring: true, Enabled: false, DeliveryMode: routines.DeliveryModeDM,
			DeliveryUserID: testUserID, SkillIDs: []string{},
		})
		require.NoError(t, err)

		otherAgent := createTestAgent(t, e)
		req := httptest.NewRequest(http.MethodGet, "/agents/"+otherAgent+"/routines/"+created.ID, nil)
		req.Header.Set("Mattermost-User-Id", testUserID)
		rec := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, rec, req)
		assert.Equal(t, http.StatusNotFound, rec.Code)
	})

	t.Run("create list get update delete enabled", func(t *testing.T) {
		e, _, agentID := setupRoutinesAPI(t, true)
		defer e.Cleanup(t)

		body := map[string]any{
			"title": "Morning", "prompt": "Summarize", "days_of_week": routines.Weekdays,
			"time_of_day": "09:00", "timezone": "UTC", "is_recurring": true, "enabled": true,
			"delivery_mode": "dm", "delivery_user_id": testUserID, "skill_ids": []string{},
		}
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/agents/"+agentID+"/routines", bytes.NewReader(raw))
		req.Header.Set("Mattermost-User-Id", testUserID)
		rec := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, rec, req)
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

		var created routines.Routine
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
		require.NotEmpty(t, created.ID)

		req = httptest.NewRequest(http.MethodGet, "/agents/"+agentID+"/routines", nil)
		req.Header.Set("Mattermost-User-Id", testUserID)
		rec = httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, rec, req)
		require.Equal(t, http.StatusOK, rec.Code)

		req = httptest.NewRequest(http.MethodGet, "/agents/"+agentID+"/routines/"+created.ID, nil)
		req.Header.Set("Mattermost-User-Id", testUserID)
		rec = httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, rec, req)
		require.Equal(t, http.StatusOK, rec.Code)

		req = httptest.NewRequest(http.MethodGet, "/agents/"+agentID+"/routines/"+created.ID+"/runs", nil)
		req.Header.Set("Mattermost-User-Id", testUserID)
		rec = httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var runs []routines.RoutineRun
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &runs))
		assert.Empty(t, runs)

		body["title"] = "Evening"
		body["updated_at"] = created.UpdateAt
		raw, err = json.Marshal(body)
		require.NoError(t, err)
		req = httptest.NewRequest(http.MethodPut, "/agents/"+agentID+"/routines/"+created.ID, bytes.NewReader(raw))
		req.Header.Set("Mattermost-User-Id", testUserID)
		rec = httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		// Stale update → 409 (still sending the original updated_at)
		raw, err = json.Marshal(body)
		require.NoError(t, err)
		req = httptest.NewRequest(http.MethodPut, "/agents/"+agentID+"/routines/"+created.ID, bytes.NewReader(raw))
		req.Header.Set("Mattermost-User-Id", testUserID)
		rec = httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, rec, req)
		assert.Equal(t, http.StatusConflict, rec.Code)

		req = httptest.NewRequest(http.MethodPut, "/agents/"+agentID+"/routines/"+created.ID+"/enabled", strings.NewReader(`{"enabled":false}`))
		req.Header.Set("Mattermost-User-Id", testUserID)
		rec = httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, rec, req)
		require.Equal(t, http.StatusOK, rec.Code)

		req = httptest.NewRequest(http.MethodDelete, "/agents/"+agentID+"/routines/"+created.ID, nil)
		req.Header.Set("Mattermost-User-Id", testUserID)
		rec = httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, rec, req)
		assert.Equal(t, http.StatusNoContent, rec.Code)
	})

	t.Run("run now fires enabled routine", func(t *testing.T) {
		e, _, agentID := setupRoutinesAPI(t, true)
		defer e.Cleanup(t)

		store := routines.NewMemStoreForTest()
		cfg := &routinesTestConfig{testConfigImpl: &testConfigImpl{}, enableRoutines: true}
		svc := routines.NewService(store, cfg, nil, routinesMemScheduler{})
		w := routines.NewWorker(store, svc, cfg, nil, &apiRoutineTurns{}, nil)
		svc.SetImmediateRunner(w)
		e.api.SetRoutinesService(svc)
		e.api.config = cfg

		created, err := svc.Create(t.Context(), routines.CreateInput{
			Title: "t", Prompt: "p", AgentID: agentID, OwnerUserID: testUserID,
			DaysOfWeek: routines.EveryDay, TimeOfDay: "15:00", Timezone: "UTC",
			IsRecurring: true, Enabled: true, DeliveryMode: routines.DeliveryModeDM,
			DeliveryUserID: testUserID, SkillIDs: []string{},
		})
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodPost, "/agents/"+agentID+"/routines/"+created.ID+"/run", nil)
		req.Header.Set("Mattermost-User-Id", testUserID)
		rec := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		var claimed routines.Routine
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &claimed))
		assert.Equal(t, routines.StatusRunning, claimed.LastStatus)

		require.Eventually(t, func() bool {
			got, getErr := store.Get(created.ID)
			return getErr == nil && got.LastStatus == routines.StatusSuccess
		}, time.Second, 10*time.Millisecond)

		runs, listErr := store.ListRuns(created.ID, 10)
		require.NoError(t, listErr)
		require.Len(t, runs, 1)
		assert.Equal(t, routines.StatusSuccess, runs[0].Status)
	})

	t.Run("update validates skills against routine owner", func(t *testing.T) {
		e, svc, agentID := setupRoutinesAPI(t, true)
		defer e.Cleanup(t)

		skillsStore := skills.NewStore(setupTestDBClient(t, "routines_skills_owner"))
		e.api.skillsStore = skillsStore
		managerOnly := createTestSkill(t, skillsStore, testUserID, false)

		created, err := svc.Create(t.Context(), routines.CreateInput{
			Title: "t", Prompt: "p", AgentID: agentID, OwnerUserID: testOtherUserID,
			DaysOfWeek: routines.EveryDay, TimeOfDay: "15:00", Timezone: "UTC",
			IsRecurring: true, Enabled: false, DeliveryMode: routines.DeliveryModeDM,
			DeliveryUserID: testOtherUserID, SkillIDs: []string{},
		})
		require.NoError(t, err)

		body := map[string]any{
			"title": "t", "prompt": "p", "days_of_week": routines.EveryDay,
			"time_of_day": "15:00", "timezone": "UTC", "is_recurring": true, "enabled": false,
			"delivery_mode": "dm", "delivery_user_id": testOtherUserID,
			"skill_ids":  []string{managerOnly.ID},
			"updated_at": created.UpdateAt,
		}
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPut, "/agents/"+agentID+"/routines/"+created.ID, bytes.NewReader(raw))
		req.Header.Set("Mattermost-User-Id", testUserID)
		rec := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, rec, req)
		assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	})

	t.Run("get run returns conversation log for manager", func(t *testing.T) {
		e, _, agentID := setupRoutinesAPI(t, true)
		defer e.Cleanup(t)

		mem := routines.NewMemStoreForTest()
		cfg := &routinesTestConfig{testConfigImpl: &testConfigImpl{}, enableRoutines: true}
		svc := routines.NewService(mem, cfg, nil, routinesMemScheduler{})
		e.api.SetRoutinesService(svc)
		e.api.config = cfg

		agent, err := e.api.agentStore.GetAgent(agentID)
		require.NoError(t, err)
		require.NotEmpty(t, agent.BotUserID)

		created, err := svc.Create(t.Context(), routines.CreateInput{
			Title: "t", Prompt: "p", AgentID: agentID, OwnerUserID: testUserID,
			DaysOfWeek: routines.EveryDay, TimeOfDay: "15:00", Timezone: "UTC",
			IsRecurring: true, Enabled: false, DeliveryMode: routines.DeliveryModeDM,
			DeliveryUserID: testOtherUserID, SkillIDs: []string{},
		})
		require.NoError(t, err)

		convID := model.NewId()
		e.conversationStore.conversations[convID] = &store.Conversation{
			ID:        convID,
			UserID:    testOtherUserID,
			BotID:     agent.BotUserID,
			Operation: llm.OperationRoutine,
		}
		e.conversationStore.turns[convID] = []store.Turn{{
			ID:             model.NewId(),
			ConversationID: convID,
			Role:           "assistant",
			Content:        json.RawMessage(`[{"type":"text","text":"routine reply"}]`),
			Sequence:       1,
			Status:         store.TurnStatusComplete,
		}}

		run, err := mem.InsertRun(routines.RoutineRun{
			RoutineID:      created.ID,
			AgentID:        agentID,
			ScheduledFor:   1000,
			StartedAt:      1000,
			FinishedAt:     2000,
			Status:         routines.StatusSuccess,
			ConversationID: convID,
		})
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodGet, "/agents/"+agentID+"/routines/"+created.ID+"/runs/"+run.ID, nil)
		req.Header.Set("Mattermost-User-Id", testUserID)
		rec := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		var resp routineRunLogResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		assert.Equal(t, run.ID, resp.Run.ID)
		assert.Equal(t, routines.StatusSuccess, resp.Run.Status)
		require.NotNil(t, resp.Conversation)
		assert.Equal(t, convID, resp.Conversation.ID)
		require.Len(t, resp.Conversation.Turns, 1)
		assert.Equal(t, "assistant", resp.Conversation.Turns[0].Role)
	})

	t.Run("get run without conversation returns null conversation", func(t *testing.T) {
		e, _, agentID := setupRoutinesAPI(t, true)
		defer e.Cleanup(t)

		mem := routines.NewMemStoreForTest()
		cfg := &routinesTestConfig{testConfigImpl: &testConfigImpl{}, enableRoutines: true}
		svc := routines.NewService(mem, cfg, nil, routinesMemScheduler{})
		e.api.SetRoutinesService(svc)
		e.api.config = cfg

		created, err := svc.Create(t.Context(), routines.CreateInput{
			Title: "t", Prompt: "p", AgentID: agentID, OwnerUserID: testUserID,
			DaysOfWeek: routines.EveryDay, TimeOfDay: "15:00", Timezone: "UTC",
			IsRecurring: true, Enabled: false, DeliveryMode: routines.DeliveryModeDM,
			DeliveryUserID: testUserID, SkillIDs: []string{},
		})
		require.NoError(t, err)

		run, err := mem.InsertRun(routines.RoutineRun{
			RoutineID:    created.ID,
			AgentID:      agentID,
			ScheduledFor: 1000,
			StartedAt:    1000,
			FinishedAt:   2000,
			Status:       routines.StatusSkipped,
			SkipReason:   routines.SkipReasonAgentUnavailable,
		})
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodGet, "/agents/"+agentID+"/routines/"+created.ID+"/runs/"+run.ID, nil)
		req.Header.Set("Mattermost-User-Id", testUserID)
		rec := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		var resp routineRunLogResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		assert.Equal(t, run.ID, resp.Run.ID)
		assert.Nil(t, resp.Conversation)
	})
}

// apiBlockingTurns holds the fire open until it is canceled.
type apiBlockingTurns struct {
	started chan struct{}
}

func (b *apiBlockingTurns) StartRoutineTurn(ctx context.Context, _ routines.Routine, _ routines.TurnMeta) (string, string, error) {
	b.started <- struct{}{}
	<-ctx.Done()
	return "", "", ctx.Err()
}

func (*apiBlockingTurns) NotifyRoutineOutcome(context.Context, routines.Routine, string, string) {}

func TestRoutinesAPICancelRun(t *testing.T) {
	tests := []struct {
		name       string
		startFire  bool
		otherAgent bool
		missing    bool
		wantStatus int
	}{
		{name: "cancels the running fire", startFire: true, wantStatus: http.StatusOK},
		{name: "idle routine is a conflict", wantStatus: http.StatusConflict},
		{name: "foreign agent is not found", startFire: true, otherAgent: true, wantStatus: http.StatusNotFound},
		{name: "missing routine is not found", missing: true, wantStatus: http.StatusNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e, _, agentID := setupRoutinesAPI(t, true)
			defer e.Cleanup(t)

			mem := routines.NewMemStoreForTest()
			cfg := &routinesTestConfig{testConfigImpl: &testConfigImpl{}, enableRoutines: true}
			svc := routines.NewService(mem, cfg, nil, routinesMemScheduler{})
			turns := &apiBlockingTurns{started: make(chan struct{}, 1)}
			w := routines.NewWorker(mem, svc, cfg, nil, turns, nil)
			svc.SetImmediateRunner(w)
			svc.SetRunCanceler(w)
			e.api.SetRoutinesService(svc)
			e.api.config = cfg

			created, err := svc.Create(t.Context(), routines.CreateInput{
				Title: "t", Prompt: "p", AgentID: agentID, OwnerUserID: testUserID,
				DaysOfWeek: routines.EveryDay, TimeOfDay: "15:00", Timezone: "UTC",
				IsRecurring: true, Enabled: true, DeliveryMode: routines.DeliveryModeDM,
				DeliveryUserID: testUserID, SkillIDs: []string{},
			})
			require.NoError(t, err)

			if tc.startFire {
				req := httptest.NewRequest(http.MethodPost, "/agents/"+agentID+"/routines/"+created.ID+"/run", nil)
				req.Header.Set("Mattermost-User-Id", testUserID)
				rec := httptest.NewRecorder()
				e.api.ServeHTTP(&plugin.Context{}, rec, req)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				<-turns.started
			}

			pathAgent, pathRoutine := agentID, created.ID
			if tc.otherAgent {
				pathAgent = createTestAgent(t, e)
			}
			if tc.missing {
				pathRoutine = model.NewId()
			}
			records := e.CaptureAuditRecords()
			req := httptest.NewRequest(http.MethodPost, "/agents/"+pathAgent+"/routines/"+pathRoutine+"/cancel", nil)
			req.Header.Set("Mattermost-User-Id", testUserID)
			rec := httptest.NewRecorder()
			e.api.ServeHTTP(&plugin.Context{}, rec, req)
			require.Equal(t, tc.wantStatus, rec.Code, rec.Body.String())

			require.Len(t, *records, 1)
			assert.Equal(t, AuditEventCancelRoutineRun, (*records)[0].EventName)
			assert.Equal(t, audit.TruncateID(pathRoutine), (*records)[0].EventData.Parameters[audit.KeyRoutineID])

			if tc.wantStatus != http.StatusOK {
				got, getErr := mem.Get(created.ID)
				require.NoError(t, getErr)
				if tc.startFire {
					assert.Equal(t, routines.StatusRunning, got.LastStatus, "rejected cancel leaves the fire running")
					_, cancelErr := svc.CancelRun(t.Context(), agentID, created.ID)
					require.NoError(t, cancelErr)
				}
				return
			}

			var canceled routines.Routine
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &canceled))
			assert.Equal(t, routines.StatusFailed, canceled.LastStatus)
			assert.Equal(t, routines.SkipReasonCanceled, canceled.LastSkipReason)

			req = httptest.NewRequest(http.MethodGet, "/agents/"+agentID+"/routines/"+created.ID+"/runs", nil)
			req.Header.Set("Mattermost-User-Id", testUserID)
			rec = httptest.NewRecorder()
			e.api.ServeHTTP(&plugin.Context{}, rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			var runs []routines.RoutineRun
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &runs))
			require.Len(t, runs, 1)
			assert.Equal(t, routines.StatusFailed, runs[0].Status)
			assert.Equal(t, routines.SkipReasonCanceled, runs[0].SkipReason)

			assert.Never(t, func() bool {
				got, listErr := mem.ListRuns(created.ID, 10)
				return listErr != nil || len(got) != 1
			}, 100*time.Millisecond, 10*time.Millisecond, "the canceled fire must not record a second run")
		})
	}
}
