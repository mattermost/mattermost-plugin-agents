// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/routines"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/require"
)

var rootDSN = "postgres://mmuser:mostest@localhost:5432/postgres?sslmode=disable"

func testDB(t *testing.T) *mmapi.DBClient {
	t.Helper()

	if dsn := os.Getenv("PG_ROOT_DSN"); dsn != "" {
		rootDSN = dsn
	}

	rootDB, err := sqlx.Connect("postgres", rootDSN)
	if err != nil {
		t.Skipf("PostgreSQL not available, skipping integration test: %v", err)
	}
	defer rootDB.Close()

	dbName := fmt.Sprintf("routines_test_%d", model.GetMillis())
	_, err = rootDB.Exec("CREATE DATABASE " + dbName)
	require.NoError(t, err)

	testDSN := fmt.Sprintf("postgres://mmuser:mostest@localhost:5432/%s?sslmode=disable", dbName)
	db, err := sqlx.Connect("postgres", testDSN)
	if err != nil {
		rootConn, _ := sqlx.Connect("postgres", rootDSN)
		if rootConn != nil {
			_, _ = rootConn.Exec("DROP DATABASE " + dbName)
			rootConn.Close()
		}
		require.NoError(t, err)
	}

	t.Cleanup(func() {
		db.Close()
		rootConn, connErr := sqlx.Connect("postgres", rootDSN)
		if connErr != nil {
			t.Logf("Failed to connect for cleanup: %v", connErr)
			return
		}
		defer rootConn.Close()
		_, _ = rootConn.Exec("DROP DATABASE " + dbName)
	})

	s := store.New(db)
	require.NoError(t, s.RunMigrations())

	return mmapi.NewTestDBClient(db)
}

func TestStoreCreatePersistsSkillIDsJSONB(t *testing.T) {
	dbClient := testDB(t)
	s := routines.NewStore(dbClient)

	agentID := model.NewId()
	ownerID := model.NewId()
	created, err := s.Create(routines.Routine{
		Title:          "Morning",
		Prompt:         "Summarize",
		AgentID:        agentID,
		OwnerUserID:    ownerID,
		DaysOfWeek:     routines.Weekdays,
		TimeOfDay:      "09:00",
		Timezone:       "UTC",
		IsRecurring:    true,
		Enabled:        false,
		DeliveryMode:   routines.DeliveryModeDM,
		DeliveryUserID: ownerID,
		SkillIDs:       []string{},
	})
	require.NoError(t, err, "create must bind SkillIDs as JSON text, not bytea")
	require.NotEmpty(t, created.ID)
	require.Equal(t, []string{}, created.SkillIDs)

	got, err := s.Get(created.ID)
	require.NoError(t, err)
	require.Equal(t, "Morning", got.Title)
	require.Equal(t, []string{}, got.SkillIDs)

	skillID := model.NewId()
	updated, err := s.Update(routines.Routine{
		ID:             created.ID,
		Title:          "Evening",
		Prompt:         "Digest",
		AgentID:        agentID,
		OwnerUserID:    ownerID,
		DaysOfWeek:     routines.Weekdays,
		TimeOfDay:      "17:30",
		Timezone:       "UTC",
		IsRecurring:    true,
		Enabled:        false,
		DeliveryMode:   routines.DeliveryModeDM,
		DeliveryUserID: ownerID,
		SkillIDs:       []string{skillID},
	}, created.UpdateAt)
	require.NoError(t, err)
	require.Equal(t, []string{skillID}, updated.SkillIDs)

	run, err := s.InsertRun(routines.RoutineRun{
		RoutineID:    created.ID,
		AgentID:      agentID,
		ScheduledFor: 1000,
		Status:       routines.StatusFailed,
		SkipReason:   "",
	})
	require.NoError(t, err)
	require.NotEmpty(t, run.ID)

	list, err := s.ListRuns(created.ID, 10)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, routines.StatusFailed, list[0].Status)
}
