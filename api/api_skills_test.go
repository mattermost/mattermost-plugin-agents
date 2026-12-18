// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"
	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/skills"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

var rootDSN = "postgres://mmuser:mostest@localhost:5432/postgres?sslmode=disable"

// setupPostgresTestStore creates a throwaway database on the local PostgreSQL
// (PG_ROOT_DSN overrides the root DSN), runs the plugin migrations, and drops
// the database on cleanup. The test is skipped when PostgreSQL is unavailable.
func setupPostgresTestStore(t *testing.T, dbPrefix string) (*sqlx.DB, *store.Store) {
	t.Helper()

	if dsn := os.Getenv("PG_ROOT_DSN"); dsn != "" {
		rootDSN = dsn
	}

	rootDB, err := sqlx.Connect("postgres", rootDSN)
	if err != nil {
		t.Skipf("PostgreSQL not available, skipping integration test: %v", err)
	}
	defer rootDB.Close()

	dbName := fmt.Sprintf("%s_%d", dbPrefix, model.GetMillis())
	_, err = rootDB.Exec("CREATE DATABASE " + dbName)
	require.NoError(t, err)

	testURL, err := url.Parse(rootDSN)
	require.NoError(t, err)
	testURL.Path = "/" + dbName
	db, err := sqlx.Connect("postgres", testURL.String())
	require.NoError(t, err)

	t.Cleanup(func() {
		db.Close()
		rootConn, connErr := sqlx.Connect("postgres", rootDSN)
		if connErr != nil {
			return
		}
		defer rootConn.Close()
		_, _ = rootConn.Exec("DROP DATABASE " + dbName)
	})

	s := store.New(db)
	require.NoError(t, s.RunMigrations())

	// The plugin store shares Mattermost's database; listing conversations
	// reads its Posts table.
	_, err = db.Exec(`CREATE TABLE Posts (Id VARCHAR(26) PRIMARY KEY, ChannelId VARCHAR(26), DeleteAt BIGINT NOT NULL DEFAULT 0)`)
	require.NoError(t, err)

	return db, s
}

// setupTestDBClient is setupPostgresTestStore for tests that only need a DBClient connected to the
// scratch database.
func setupTestDBClient(t *testing.T, namePrefix string) *mmapi.DBClient {
	t.Helper()

	db, _ := setupPostgresTestStore(t, namePrefix)

	return mmapi.NewTestDBClient(db)
}

func setupSkillsTestEnvironment(t *testing.T) (*TestEnvironment, *skills.Store) {
	t.Helper()

	skillsStore := skills.NewStore(setupTestDBClient(t, "skills_api_test"))

	env := SetupTestEnvironment(t)
	env.api.skillsStore = skillsStore

	return env, skillsStore
}

func createTestSkill(t *testing.T, skillsStore *skills.Store, creatorID string, shared bool) skills.Skill {
	t.Helper()
	skill, err := skillsStore.Create(skills.Skill{
		CreatorID:   creatorID,
		Name:        "Test Skill " + model.NewId()[:8],
		Description: "test",
		Template:    "hello",
		IsShared:    shared,
	})
	require.NoError(t, err)
	return skill
}

func TestRenderRequestBot(t *testing.T) {
	const namedID = "namedbotuserid123456789012"
	const otherID = "otherbotuserid123456789012"
	named := bots.NewBot(llm.BotConfig{Name: "named"}, llm.ServiceConfig{},
		&model.Bot{UserId: namedID, Username: "named"}, nil)
	other := bots.NewBot(llm.BotConfig{Name: "other"}, llm.ServiceConfig{},
		&model.Bot{UserId: otherID, Username: "other"}, nil)

	tests := []struct {
		name      string
		req       RenderRequest
		expected  *bots.Bot
		expectErr bool
	}{
		{name: "agent selected by bot user ID", req: RenderRequest{BotID: namedID}, expected: named},
		{name: "bot user ID wins over username", req: RenderRequest{BotID: namedID, BotUsername: "other"}, expected: named},
		{name: "missing bot user ID selects no agent", req: RenderRequest{BotID: "missingbotuserid1234567890", BotUsername: "other"}},
		{name: "malformed bot user ID is rejected", req: RenderRequest{BotID: "named"}, expectErr: true},
		{name: "agent selected by deprecated username", req: RenderRequest{BotUsername: "other"}, expected: other},
		{name: "released username selects no agent", req: RenderRequest{BotUsername: "released"}},
		{name: "no agent requested", req: RenderRequest{}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := SetupTestEnvironment(t)
			defer e.Cleanup(t)
			e.mockAPI.On("GetUserByUsername", "released").
				Return(nil, model.NewAppError("GetUserByUsername", "app.user.missing_account.const", nil, "", http.StatusNotFound)).Maybe()
			e.setBots(named, other)

			bot, err := e.api.renderRequestBot(tc.req)
			if tc.expectErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Same(t, tc.expected, bot)
		})
	}
}

func TestSkillOwnership(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	e, skillsStore := setupSkillsTestEnvironment(t)
	defer e.Cleanup(t)

	e.mockAPI.On("LogError", mock.Anything).Maybe()

	t.Run("owner can update", func(t *testing.T) {
		skill := createTestSkill(t, skillsStore, testUserID, false)
		req := httptest.NewRequest(http.MethodPut, "/skills/"+skill.ID, strings.NewReader(`{"name":"Updated","description":"updated","template":"hi"}`))
		req.Header.Set("Mattermost-User-Id", testUserID)
		recorder := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, recorder, req)
		require.Equal(t, http.StatusNoContent, recorder.Code)
	})

	t.Run("conditional update", func(t *testing.T) {
		tests := []struct {
			name       string
			stale      bool
			wantStatus int
			wantName   string
		}{
			{name: "unchanged since read", wantStatus: http.StatusNoContent, wantName: "Shared"},
			{name: "changed since read", stale: true, wantStatus: http.StatusConflict, wantName: "Edited elsewhere"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				skill := createTestSkill(t, skillsStore, testUserID, false)
				read, err := skillsStore.Get(skill.ID)
				require.NoError(t, err)
				if tc.stale {
					edited := read
					edited.Name = "Edited elsewhere"
					edited.UpdatedAt = 0
					_, updateErr := skillsStore.Update(edited)
					require.NoError(t, updateErr)
				}

				body := fmt.Sprintf(`{"name":"Shared","description":"test","template":"hello","is_shared":false,"updated_at":%d}`, read.UpdatedAt)
				req := httptest.NewRequest(http.MethodPut, "/skills/"+skill.ID, strings.NewReader(body))
				req.Header.Set("Mattermost-User-Id", testUserID)
				recorder := httptest.NewRecorder()
				e.api.ServeHTTP(&plugin.Context{}, recorder, req)
				require.Equal(t, tc.wantStatus, recorder.Code)

				stored, err := skillsStore.Get(skill.ID)
				require.NoError(t, err)
				assert.Equal(t, tc.wantName, stored.Name)
			})
		}
	})

	t.Run("non-owner cannot update", func(t *testing.T) {
		skill := createTestSkill(t, skillsStore, testUserID, false)
		req := httptest.NewRequest(http.MethodPut, "/skills/"+skill.ID, strings.NewReader(`{"name":"Hacked","description":"hacked","template":"hacked"}`))
		req.Header.Set("Mattermost-User-Id", testOtherUserID)
		recorder := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, recorder, req)
		require.Equal(t, http.StatusNotFound, recorder.Code)
	})

	t.Run("update nonexistent skill", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPut, "/skills/"+model.NewId(), strings.NewReader(`{"name":"Ghost","description":"ghost","template":"ghost"}`))
		req.Header.Set("Mattermost-User-Id", testUserID)
		recorder := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, recorder, req)
		require.Equal(t, http.StatusNotFound, recorder.Code)
	})

	t.Run("owner can delete", func(t *testing.T) {
		skill := createTestSkill(t, skillsStore, testUserID, false)
		req := httptest.NewRequest(http.MethodDelete, "/skills/"+skill.ID, nil)
		req.Header.Set("Mattermost-User-Id", testUserID)
		recorder := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, recorder, req)
		require.Equal(t, http.StatusNoContent, recorder.Code)
	})

	t.Run("non-owner cannot delete", func(t *testing.T) {
		skill := createTestSkill(t, skillsStore, testUserID, false)
		req := httptest.NewRequest(http.MethodDelete, "/skills/"+skill.ID, nil)
		req.Header.Set("Mattermost-User-Id", testOtherUserID)
		recorder := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, recorder, req)
		require.Equal(t, http.StatusNotFound, recorder.Code)
	})

	t.Run("delete nonexistent skill", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodDelete, "/skills/"+model.NewId(), nil)
		req.Header.Set("Mattermost-User-Id", testUserID)
		recorder := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, recorder, req)
		require.Equal(t, http.StatusNotFound, recorder.Code)
	})
}

func TestSkillRenderVisibility(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	e, skillsStore := setupSkillsTestEnvironment(t)
	defer e.Cleanup(t)

	e.mockAPI.On("LogError", mock.Anything).Maybe()

	// Set up prompts for render to work: needs a.prompts to be non-nil
	prompts, err := llm.NewPrompts(fstest.MapFS{
		"empty.tmpl": &fstest.MapFile{Data: []byte("")},
	})
	require.NoError(t, err)
	e.api.prompts = prompts

	t.Run("owner can render own private skill", func(t *testing.T) {
		skill := createTestSkill(t, skillsStore, testUserID, false)
		e.mockAPI.On("GetUser", testUserID).Return(&model.User{
			Id:       testUserID,
			Username: "testuser",
		}, nil).Maybe()

		req := httptest.NewRequest(http.MethodPost, "/skills/"+skill.ID+"/render", strings.NewReader(`{}`))
		req.Header.Set("Mattermost-User-Id", testUserID)
		recorder := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, recorder, req)
		require.Equal(t, http.StatusOK, recorder.Code)

		var resp map[string]string
		require.NoError(t, json.NewDecoder(recorder.Body).Decode(&resp))
		_, ok := resp["rendered"]
		require.True(t, ok, "response should contain 'rendered' key")
	})

	t.Run("any user can render shared skill", func(t *testing.T) {
		skill := createTestSkill(t, skillsStore, testUserID, true)
		e.mockAPI.On("GetUser", testOtherUserID).Return(&model.User{
			Id:       testOtherUserID,
			Username: "otheruser",
		}, nil).Maybe()

		req := httptest.NewRequest(http.MethodPost, "/skills/"+skill.ID+"/render", strings.NewReader(`{}`))
		req.Header.Set("Mattermost-User-Id", testOtherUserID)
		recorder := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, recorder, req)
		require.Equal(t, http.StatusOK, recorder.Code)

		var resp map[string]string
		require.NoError(t, json.NewDecoder(recorder.Body).Decode(&resp))
		_, ok := resp["rendered"]
		require.True(t, ok, "response should contain 'rendered' key")
	})

	t.Run("non-owner cannot render private skill", func(t *testing.T) {
		skill := createTestSkill(t, skillsStore, testUserID, false)
		req := httptest.NewRequest(http.MethodPost, "/skills/"+skill.ID+"/render", strings.NewReader(`{}`))
		req.Header.Set("Mattermost-User-Id", testOtherUserID)
		recorder := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, recorder, req)
		require.Equal(t, http.StatusNotFound, recorder.Code)
	})

	t.Run("render nonexistent skill", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/skills/"+model.NewId()+"/render", strings.NewReader(`{}`))
		req.Header.Set("Mattermost-User-Id", testUserID)
		recorder := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, recorder, req)
		require.Equal(t, http.StatusNotFound, recorder.Code)
	})

	t.Run("render with channel requires read_channel_content", func(t *testing.T) {
		skill := createTestSkill(t, skillsStore, testUserID, false)
		e.mockAPI.On("GetUser", testUserID).Return(&model.User{Id: testUserID, Username: "testuser"}, nil).Maybe()

		tests := []struct {
			name        string
			readContent bool
			wantStatus  int
		}{
			{name: "delegated admin with read_channel only is denied", readContent: false, wantStatus: http.StatusForbidden},
			{name: "channel member with read_channel_content is allowed", readContent: true, wantStatus: http.StatusOK},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				ch := &model.Channel{Id: model.NewId(), TeamId: model.NewId(), Type: model.ChannelTypePrivate}
				e.mockAPI.On("GetChannel", ch.Id).Return(ch, nil)
				e.mockAPI.On("HasPermissionToChannel", testUserID, ch.Id, model.PermissionReadChannel).Return(true).Maybe()
				e.mockAPI.On("HasPermissionToChannel", testUserID, ch.Id, model.PermissionReadChannelContent).Return(tc.readContent)
				e.mockAPI.On("GetTeam", ch.TeamId).Return(&model.Team{Id: ch.TeamId, Name: "team"}, nil).Maybe()

				req := httptest.NewRequest(http.MethodPost, "/skills/"+skill.ID+"/render", strings.NewReader(`{"channel_id":"`+ch.Id+`"}`))
				req.Header.Set("Mattermost-User-Id", testUserID)
				recorder := httptest.NewRecorder()
				e.api.ServeHTTP(&plugin.Context{}, recorder, req)
				require.Equal(t, tc.wantStatus, recorder.Code)
			})
		}
	})
}

func TestSkillPinValidationAndCompatibility(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	t.Run("missing both skill_id and prompt_id returns 400", func(t *testing.T) {
		e := SetupTestEnvironment(t)
		defer e.Cleanup(t)
		e.mockAPI.On("LogError", mock.Anything).Maybe()

		for _, path := range []string{"/skills/pins", "/custom-prompts/pins"} {
			req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(`{"pinned":true}`))
			req.Header.Set("Mattermost-User-Id", testUserID)
			recorder := httptest.NewRecorder()
			e.api.ServeHTTP(&plugin.Context{}, recorder, req)
			require.Equal(t, http.StatusBadRequest, recorder.Code, path)
		}
	})

	t.Run("legacy /custom-prompts routes and prompt_id payload remain supported", func(t *testing.T) {
		e, skillsStore := setupSkillsTestEnvironment(t)
		defer e.Cleanup(t)
		e.mockAPI.On("LogError", mock.Anything).Maybe()

		// Create via legacy /custom-prompts route
		createReq := httptest.NewRequest(http.MethodPost, "/custom-prompts", strings.NewReader(`{"name":"Legacy","description":"d","template":"hi"}`))
		createReq.Header.Set("Mattermost-User-Id", testUserID)
		createRec := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, createRec, createReq)
		require.Equal(t, http.StatusCreated, createRec.Code)

		var created skills.Skill
		require.NoError(t, json.Unmarshal(createRec.Body.Bytes(), &created))
		require.NotEmpty(t, created.ID)

		// Pin using legacy prompt_id field on /custom-prompts/pins
		pinReq := httptest.NewRequest(http.MethodPut, "/custom-prompts/pins", strings.NewReader(fmt.Sprintf(`{"prompt_id":%q,"pinned":true}`, created.ID)))
		pinReq.Header.Set("Mattermost-User-Id", testUserID)
		pinRec := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, pinRec, pinReq)
		require.Equal(t, http.StatusOK, pinRec.Code)

		// Verify pin visible via canonical /skills/pins
		getPinsReq := httptest.NewRequest(http.MethodGet, "/skills/pins", nil)
		getPinsReq.Header.Set("Mattermost-User-Id", testUserID)
		getPinsRec := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, getPinsRec, getPinsReq)
		require.Equal(t, http.StatusOK, getPinsRec.Code)
		var pins []string
		require.NoError(t, json.Unmarshal(getPinsRec.Body.Bytes(), &pins))
		assert.Contains(t, pins, created.ID)

		// Unpin using canonical skill_id on /skills/pins
		unpinReq := httptest.NewRequest(http.MethodPut, "/skills/pins", strings.NewReader(fmt.Sprintf(`{"skill_id":%q,"pinned":false}`, created.ID)))
		unpinReq.Header.Set("Mattermost-User-Id", testUserID)
		unpinRec := httptest.NewRecorder()
		e.api.ServeHTTP(&plugin.Context{}, unpinRec, unpinReq)
		require.Equal(t, http.StatusOK, unpinRec.Code)

		pinsAfter, err := skillsStore.GetPinnedIDs(testUserID, true)
		require.NoError(t, err)
		assert.NotContains(t, pinsAfter, created.ID)
	})
}

func TestAuditSkills(t *testing.T) {
	// Distinctive user content planted in requests and stored skills to
	// prove it never reaches the audit record.
	const (
		plantedTemplate = "PLANTED-TEMPLATE-CONTENT-xyzzy"
		plantedTitle    = "PLANTED-TITLE-CONTENT-xyzzy"
	)

	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	e, skillsStore := setupSkillsTestEnvironment(t)
	defer e.Cleanup(t)

	e.mockAPI.On("LogError", mock.Anything).Maybe()

	// Stored skills carry the planted content too, so ownership checks that
	// fetch the skill cannot leak it into the record either.
	createPlantedSkill := func(t *testing.T, creatorID string) skills.Skill {
		t.Helper()
		skill, err := skillsStore.Create(skills.Skill{
			CreatorID:   creatorID,
			Name:        plantedTitle,
			Description: "test",
			Template:    plantedTemplate,
			IsShared:    false,
		})
		require.NoError(t, err)
		return skill
	}

	tests := []struct {
		name           string
		event          string
		buildRequest   func(t *testing.T) (req *http.Request, skillID string)
		expectedStatus int
		validateRecord func(t *testing.T, rec *model.AuditRecord, skillID string, responseBody []byte)
	}{
		{
			name:  "create success records skill id and sharing flag",
			event: AuditEventCreateSkill,
			buildRequest: func(t *testing.T) (*http.Request, string) {
				body := `{"name":"` + plantedTitle + `","description":"d","template":"` + plantedTemplate + `","is_shared":true}`
				req := httptest.NewRequest(http.MethodPost, "/skills", strings.NewReader(body))
				req.Header.Set("Mattermost-User-Id", testUserID)
				return req, ""
			},
			expectedStatus: http.StatusCreated,
			validateRecord: func(t *testing.T, rec *model.AuditRecord, _ string, responseBody []byte) {
				assert.Equal(t, model.AuditStatusSuccess, rec.Status)
				assert.Equal(t, testUserID, rec.Actor.UserId)
				assert.Equal(t, true, rec.EventData.Parameters["is_shared"])

				// The recorded ID must be the created skill's actual ID, not
				// just any non-empty string.
				var created skills.Skill
				require.NoError(t, json.Unmarshal(responseBody, &created))
				require.NotEmpty(t, created.ID)
				assert.Equal(t, created.ID, rec.EventData.Parameters["skill_id"])
			},
		},
		{
			name:  "create failing validation records a 400 fail without a skill id",
			event: AuditEventCreateSkill,
			buildRequest: func(t *testing.T) (*http.Request, string) {
				// An over-length name fails Validate while the request still
				// carries both planted content fields.
				overlongName := plantedTitle + strings.Repeat("x", skills.MaxSkillNameLength)
				body := `{"name":"` + overlongName + `","description":"d","template":"` + plantedTemplate + `"}`
				req := httptest.NewRequest(http.MethodPost, "/skills", strings.NewReader(body))
				req.Header.Set("Mattermost-User-Id", testUserID)
				return req, ""
			},
			expectedStatus: http.StatusBadRequest,
			validateRecord: func(t *testing.T, rec *model.AuditRecord, _ string, _ []byte) {
				assert.Equal(t, model.AuditStatusFail, rec.Status)
				assert.Equal(t, http.StatusBadRequest, rec.Error.Code)
				assert.NotContains(t, rec.EventData.Parameters, "skill_id",
					"a create that never happened must not claim a skill id")
			},
		},
		{
			name:  "update success records skill id and sharing flag",
			event: AuditEventUpdateSkill,
			buildRequest: func(t *testing.T) (*http.Request, string) {
				skill := createPlantedSkill(t, testUserID)
				body := `{"name":"Updated","description":"updated","template":"` + plantedTemplate + `","is_shared":true}`
				req := httptest.NewRequest(http.MethodPut, "/skills/"+skill.ID, strings.NewReader(body))
				req.Header.Set("Mattermost-User-Id", testUserID)
				return req, skill.ID
			},
			expectedStatus: http.StatusNoContent,
			validateRecord: func(t *testing.T, rec *model.AuditRecord, skillID string, _ []byte) {
				assert.Equal(t, model.AuditStatusSuccess, rec.Status)
				assert.Equal(t, testUserID, rec.Actor.UserId)
				assert.Equal(t, skillID, rec.EventData.Parameters["skill_id"])
				assert.Equal(t, true, rec.EventData.Parameters["is_shared"])
			},
		},
		{
			name:  "update by non-owner records a 404 fail with the skill id",
			event: AuditEventUpdateSkill,
			buildRequest: func(t *testing.T) (*http.Request, string) {
				skill := createPlantedSkill(t, testUserID)
				body := `{"name":"Hacked","description":"hacked","template":"` + plantedTemplate + `"}`
				req := httptest.NewRequest(http.MethodPut, "/skills/"+skill.ID, strings.NewReader(body))
				req.Header.Set("Mattermost-User-Id", testOtherUserID)
				return req, skill.ID
			},
			expectedStatus: http.StatusNotFound,
			validateRecord: func(t *testing.T, rec *model.AuditRecord, skillID string, _ []byte) {
				assert.Equal(t, model.AuditStatusFail, rec.Status)
				assert.Equal(t, testOtherUserID, rec.Actor.UserId)
				assert.Equal(t, http.StatusNotFound, rec.Error.Code)
				assert.Equal(t, skillID, rec.EventData.Parameters["skill_id"])
			},
		},
		{
			name:  "delete success records the skill id",
			event: AuditEventDeleteSkill,
			buildRequest: func(t *testing.T) (*http.Request, string) {
				skill := createPlantedSkill(t, testUserID)
				req := httptest.NewRequest(http.MethodDelete, "/skills/"+skill.ID, nil)
				req.Header.Set("Mattermost-User-Id", testUserID)
				return req, skill.ID
			},
			expectedStatus: http.StatusNoContent,
			validateRecord: func(t *testing.T, rec *model.AuditRecord, skillID string, _ []byte) {
				assert.Equal(t, model.AuditStatusSuccess, rec.Status)
				assert.Equal(t, testUserID, rec.Actor.UserId)
				assert.Equal(t, skillID, rec.EventData.Parameters["skill_id"])
			},
		},
		{
			name:  "delete by non-owner records a 404 fail with the skill id",
			event: AuditEventDeleteSkill,
			buildRequest: func(t *testing.T) (*http.Request, string) {
				skill := createPlantedSkill(t, testUserID)
				req := httptest.NewRequest(http.MethodDelete, "/skills/"+skill.ID, nil)
				req.Header.Set("Mattermost-User-Id", testOtherUserID)
				return req, skill.ID
			},
			expectedStatus: http.StatusNotFound,
			validateRecord: func(t *testing.T, rec *model.AuditRecord, skillID string, _ []byte) {
				assert.Equal(t, model.AuditStatusFail, rec.Status)
				assert.Equal(t, testOtherUserID, rec.Actor.UserId)
				assert.Equal(t, http.StatusNotFound, rec.Error.Code)
				assert.Equal(t, skillID, rec.EventData.Parameters["skill_id"])
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			records := e.CaptureAuditRecords()

			req, skillID := tt.buildRequest(t)
			recorder := httptest.NewRecorder()
			e.api.ServeHTTP(&plugin.Context{SessionId: "sessionid", IPAddress: "127.0.0.1"}, recorder, req)

			require.Equal(t, tt.expectedStatus, recorder.Result().StatusCode)
			require.Len(t, *records, 1, "exactly one audit record must be emitted")
			rec := (*records)[0]
			assert.Equal(t, tt.event, rec.EventName)
			assert.Equal(t, "sessionid", rec.Actor.SessionId)
			tt.validateRecord(t, rec, skillID, recorder.Body.Bytes())

			raw, err := json.Marshal(rec)
			require.NoError(t, err)
			assert.NotContains(t, string(raw), plantedTemplate, "audit record must never carry the skill template")
			assert.NotContains(t, string(raw), plantedTitle, "audit record must never carry the skill title")
		})
	}
}

// TestSkillTemplateAndBodyLimits checks template syntax validation, request
// body size limits, and render error status codes on skill endpoints.
func TestSkillTemplateAndBodyLimits(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	e, skillsStore := setupSkillsTestEnvironment(t)
	defer e.Cleanup(t)

	e.mockAPI.On("LogError", mock.Anything).Maybe()
	e.mockAPI.On("GetUser", testUserID).Return(&model.User{
		Id:        testUserID,
		Username:  "testuser",
		FirstName: "Alice Engineering Team",
	}, nil).Maybe()
	adminUserID := model.NewId()
	e.mockAPI.On("GetUser", testOtherUserID).Return(&model.User{
		Id:       testOtherUserID,
		Username: "guestuser",
		Roles:    model.SystemGuestRoleId,
	}, nil).Maybe()
	e.mockAPI.On("GetUser", adminUserID).Return(&model.User{
		Id:       adminUserID,
		Username: "sysadmin",
		Roles:    model.SystemAdminRoleId,
	}, nil).Maybe()

	oversizedBody := `{"name":"Large","description":"d","template":"` + strings.Repeat("a", 2<<20+1024) + `"}`
	oversizedCommentTemplate := `{{/* ` + strings.Repeat("a", 128<<10) + ` */}}ok`
	baseBody := `{"name":"Boundary","description":"d","template":"hello"}`
	exactMaxBody := strings.Repeat(" ", skillMaxRequestBodyBytes-len(baseBody)) + baseBody
	overMaxBodyByOne := " " + exactMaxBody

	tests := []struct {
		name           string
		method         string
		pathPrefix     string
		actorID        string
		storedOwnerID  string
		storedShared   bool
		storedDeleted  bool
		storedTemplate string
		targetID       string
		body           string
		renderAction   bool
		wantStatus     int
		wantRendered   string
	}{
		{
			name:       "unauthenticated create returns 401",
			method:     http.MethodPost,
			pathPrefix: "/skills",
			actorID:    "",
			body:       baseBody,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "create accepts placeholders and comment",
			method:     http.MethodPost,
			pathPrefix: "/skills",
			actorID:    testUserID,
			body:       `{"name":"Greeting","description":"d","template":"{{/* note */}}Hello {{.Username}}"}`,
			wantStatus: http.StatusCreated,
		},
		{
			name:       "create accepts exact max request body size",
			method:     http.MethodPost,
			pathPrefix: "/skills",
			actorID:    testUserID,
			body:       exactMaxBody,
			wantStatus: http.StatusCreated,
		},
		{
			name:       "create rejects request body one byte over limit",
			method:     http.MethodPost,
			pathPrefix: "/skills",
			actorID:    testUserID,
			body:       overMaxBodyByOne,
			wantStatus: http.StatusRequestEntityTooLarge,
		},
		{
			name:           "update accepts placeholders",
			method:         http.MethodPut,
			pathPrefix:     "/skills",
			actorID:        testUserID,
			storedTemplate: "hello",
			body:           `{"name":"Greeting","description":"d","template":"Hello {{.Username}}"}`,
			wantStatus:     http.StatusNoContent,
		},
		{
			name:           "update accepts exact max request body size",
			method:         http.MethodPut,
			pathPrefix:     "/skills",
			actorID:        testUserID,
			storedTemplate: "hello",
			body:           exactMaxBody,
			wantStatus:     http.StatusNoContent,
		},
		{
			name:           "update rejects request body one byte over limit",
			method:         http.MethodPut,
			pathPrefix:     "/skills",
			actorID:        testUserID,
			storedTemplate: "hello",
			body:           overMaxBodyByOne,
			wantStatus:     http.StatusRequestEntityTooLarge,
		},
		{
			name:           "update returns 413 for oversized body from non-owner",
			method:         http.MethodPut,
			pathPrefix:     "/skills",
			actorID:        testOtherUserID,
			storedOwnerID:  testUserID,
			storedTemplate: "hello",
			body:           overMaxBodyByOne,
			wantStatus:     http.StatusRequestEntityTooLarge,
		},
		{
			name:       "update returns 413 for oversized body for nonexistent id",
			method:     http.MethodPut,
			pathPrefix: "/skills",
			actorID:    testOtherUserID,
			targetID:   model.NewId(),
			body:       overMaxBodyByOne,
			wantStatus: http.StatusRequestEntityTooLarge,
		},
		{
			name:           "render expands placeholders and comments",
			method:         http.MethodPost,
			pathPrefix:     "/skills",
			actorID:        testUserID,
			storedTemplate: "{{/* note */}}Hello {{.Username}}",
			body:           `{}`,
			renderAction:   true,
			wantStatus:     http.StatusOK,
			wantRendered:   "Hello testuser",
		},
		{
			name:       "create rejects range template on /skills",
			method:     http.MethodPost,
			pathPrefix: "/skills",
			actorID:    testUserID,
			body:       `{"name":"Loop","description":"d","template":"{{range 100}}x{{end}}"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "create rejects range template from guest user",
			method:     http.MethodPost,
			pathPrefix: "/skills",
			actorID:    testOtherUserID,
			body:       `{"name":"Loop","description":"d","template":"{{range 100}}x{{end}}"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "create rejects range template from system admin",
			method:     http.MethodPost,
			pathPrefix: "/skills",
			actorID:    adminUserID,
			body:       `{"name":"Loop","description":"d","template":"{{range 100}}x{{end}}"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "create rejects oversized body from system admin",
			method:     http.MethodPost,
			pathPrefix: "/skills",
			actorID:    adminUserID,
			body:       overMaxBodyByOne,
			wantStatus: http.StatusRequestEntityTooLarge,
		},
		{
			name:       "create rejects variable assignment and printf template on /custom-prompts",
			method:     http.MethodPost,
			pathPrefix: "/custom-prompts",
			actorID:    testUserID,
			body:       `{"name":"VarAssign","description":"d","template":"{{$a := \"A\"}}{{$a = printf \"%s%s\" $a $a}}{{$a}}"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:           "update rejects range template on /skills",
			method:         http.MethodPut,
			pathPrefix:     "/skills",
			actorID:        testUserID,
			storedTemplate: "hello",
			body:           `{"name":"Loop","description":"d","template":"{{range 100}}x{{end}}"}`,
			wantStatus:     http.StatusBadRequest,
		},
		{
			name:           "update rejects if template on /custom-prompts",
			method:         http.MethodPut,
			pathPrefix:     "/custom-prompts",
			actorID:        testUserID,
			storedTemplate: "hello",
			body:           `{"name":"Branch","description":"d","template":"{{if .Username}}hi{{end}}"}`,
			wantStatus:     http.StatusBadRequest,
		},
		{
			name:           "render returns 400 for stored range template on /skills",
			method:         http.MethodPost,
			pathPrefix:     "/skills",
			actorID:        testUserID,
			storedTemplate: `{{range 100}}x{{end}}`,
			body:           `{}`,
			renderAction:   true,
			wantStatus:     http.StatusBadRequest,
		},
		{
			name:           "render returns 400 for stored shared invalid template accessed by another user",
			method:         http.MethodPost,
			pathPrefix:     "/skills",
			actorID:        testOtherUserID,
			storedOwnerID:  testUserID,
			storedShared:   true,
			storedTemplate: `{{range 100}}x{{end}}`,
			body:           `{}`,
			renderAction:   true,
			wantStatus:     http.StatusBadRequest,
		},
		{
			name:           "render returns 404 for soft-deleted skill",
			method:         http.MethodPost,
			pathPrefix:     "/skills",
			actorID:        testUserID,
			storedDeleted:  true,
			storedTemplate: `Hello {{.Username}}`,
			body:           `{}`,
			renderAction:   true,
			wantStatus:     http.StatusNotFound,
		},
		{
			name:           "render returns 400 for repeated placeholder expansion exceeding cap",
			method:         http.MethodPost,
			pathPrefix:     "/skills",
			actorID:        testUserID,
			storedTemplate: strings.Repeat("{{.FirstName}}", 4000),
			body:           `{}`,
			renderAction:   true,
			wantStatus:     http.StatusBadRequest,
		},
		{
			name:           "render returns 400 for stored variable assignment and printf template on /custom-prompts",
			method:         http.MethodPost,
			pathPrefix:     "/custom-prompts",
			actorID:        testUserID,
			storedTemplate: `{{$a := "AA"}}{{$a = printf "%s%s" $a $a}}{{$a}}`,
			body:           `{}`,
			renderAction:   true,
			wantStatus:     http.StatusBadRequest,
		},
		{
			name:           "render returns 400 for stored oversized template on /skills",
			method:         http.MethodPost,
			pathPrefix:     "/skills",
			actorID:        testUserID,
			storedTemplate: oversizedCommentTemplate,
			body:           `{}`,
			renderAction:   true,
			wantStatus:     http.StatusBadRequest,
		},
		{
			name:       "create returns 413 for oversized body on /custom-prompts",
			method:     http.MethodPost,
			pathPrefix: "/custom-prompts",
			actorID:    testUserID,
			body:       oversizedBody,
			wantStatus: http.StatusRequestEntityTooLarge,
		},
		{
			name:           "update returns 413 for oversized body on /custom-prompts",
			method:         http.MethodPut,
			pathPrefix:     "/custom-prompts",
			actorID:        testUserID,
			storedTemplate: "hello",
			body:           oversizedBody,
			wantStatus:     http.StatusRequestEntityTooLarge,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := tc.pathPrefix
			if tc.targetID != "" {
				path = tc.pathPrefix + "/" + tc.targetID
			} else if tc.storedTemplate != "" {
				ownerID := tc.storedOwnerID
				if ownerID == "" {
					ownerID = testUserID
				}
				stored, err := skillsStore.Create(skills.Skill{
					CreatorID:   ownerID,
					Name:        "Stored " + model.NewId()[:8],
					Description: "test",
					Template:    tc.storedTemplate,
					IsShared:    tc.storedShared,
				})
				require.NoError(t, err)
				if tc.storedDeleted {
					require.NoError(t, skillsStore.Delete(stored.ID, ownerID))
				}
				path = tc.pathPrefix + "/" + stored.ID
				if tc.renderAction {
					path += "/render"
				}
			}

			req := httptest.NewRequest(tc.method, path, strings.NewReader(tc.body))
			if tc.actorID != "" {
				req.Header.Set("Mattermost-User-Id", tc.actorID)
			}
			recorder := httptest.NewRecorder()
			e.api.ServeHTTP(&plugin.Context{}, recorder, req)

			require.Equal(t, tc.wantStatus, recorder.Code)
			if tc.wantRendered != "" {
				var resp map[string]string
				require.NoError(t, json.NewDecoder(recorder.Body).Decode(&resp))
				assert.Equal(t, tc.wantRendered, resp["rendered"])
			}
		})
	}
}
