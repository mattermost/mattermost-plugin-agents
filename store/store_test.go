// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package store

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

var testConnStr string

func TestMain(m *testing.M) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)

	container, err := tcpostgres.Run(ctx,
		"postgres:16-alpine",
		tcpostgres.WithDatabase("testdb"),
		tcpostgres.WithUsername("testuser"),
		tcpostgres.WithPassword("testpass"),
		tcpostgres.BasicWaitStrategies(),
	)
	cancel()
	if err != nil {
		fmt.Printf("Failed to start postgres container: %v\n", err)
		os.Exit(1)
	}

	testConnStr, err = container.ConnectionString(context.Background(), "sslmode=disable")
	if err != nil {
		fmt.Printf("Failed to get connection string: %v\n", err)
		os.Exit(1)
	}

	code := m.Run()

	if err := testcontainers.TerminateContainer(container); err != nil {
		fmt.Printf("Failed to terminate container: %v\n", err)
	}

	os.Exit(code)
}

// setupTestStore creates a Store connected to the test container with a fresh schema.
// Each test gets an isolated schema that is dropped on cleanup.
// The search_path is set via the connection string so that all pooled connections
// (including those used by concurrent goroutines) use the correct schema.
func setupTestStore(t *testing.T) *Store {
	t.Helper()

	// Use a temporary connection to create the schema.
	setupDB, err := sqlx.Connect("postgres", testConnStr)
	require.NoError(t, err)

	schemaName := fmt.Sprintf("test_%d", time.Now().UnixNano())
	_, err = setupDB.Exec(fmt.Sprintf("CREATE SCHEMA %s", schemaName))
	require.NoError(t, err)
	setupDB.Close()

	// Reconnect with search_path in the connection string so every pooled
	// connection inherits it — required for concurrent test goroutines.
	connStr := testConnStr + "&search_path=" + schemaName
	db, err := sqlx.Connect("postgres", connStr)
	require.NoError(t, err)

	t.Cleanup(func() {
		_, _ = db.Exec(fmt.Sprintf("DROP SCHEMA %s CASCADE", schemaName))
		db.Close()
	})

	// The plugin store shares Mattermost's database; queries that check a
	// conversation's root post read its Posts table.
	_, err = db.Exec(`CREATE TABLE Posts (Id VARCHAR(26) PRIMARY KEY, ChannelId VARCHAR(26), DeleteAt BIGINT NOT NULL DEFAULT 0)`)
	require.NoError(t, err)

	return New(db)
}

// insertPost adds a Mattermost post row with the given DeleteAt.
func insertPost(t *testing.T, s *Store, id string, deleteAt int64) {
	t.Helper()
	_, err := s.db.Exec(`INSERT INTO Posts (Id, DeleteAt) VALUES ($1, $2)`, id, deleteAt)
	require.NoError(t, err)
}

func TestRunMigrations(t *testing.T) {
	tests := []struct {
		name     string
		validate func(t *testing.T, s *Store)
	}{
		{
			name: "fresh install creates all tables",
			validate: func(t *testing.T, s *Store) {
				// Check Agents_System table exists
				var exists bool
				err := s.db.Get(&exists, `
					SELECT EXISTS (
						SELECT 1 FROM information_schema.tables
						WHERE table_name = 'agents_system'
						AND table_schema = current_schema()
					)`)
				require.NoError(t, err)
				assert.True(t, exists, "Agents_System table should exist")

				// Check LLM_PostMeta table does NOT exist (dropped by migration 7)
				err = s.db.Get(&exists, `
					SELECT EXISTS (
						SELECT 1 FROM information_schema.tables
						WHERE table_name = 'llm_postmeta'
						AND table_schema = current_schema()
					)`)
				require.NoError(t, err)
				assert.False(t, exists, "LLM_PostMeta table should not exist after migration")

				// Check Agents_ConfigHistory table exists
				err = s.db.Get(&exists, `
					SELECT EXISTS (
						SELECT 1 FROM information_schema.tables
						WHERE table_name = 'agents_confighistory'
						AND table_schema = current_schema()
					)`)
				require.NoError(t, err)
				assert.True(t, exists, "Agents_ConfigHistory table should exist")

				// Check LLM_Conversations table exists
				err = s.db.Get(&exists, `
					SELECT EXISTS (
						SELECT 1 FROM information_schema.tables
						WHERE table_name = 'llm_conversations'
						AND table_schema = current_schema()
					)`)
				require.NoError(t, err)
				assert.True(t, exists, "LLM_Conversations table should exist")

				// Check LLM_Turns table exists
				err = s.db.Get(&exists, `
					SELECT EXISTS (
						SELECT 1 FROM information_schema.tables
						WHERE table_name = 'llm_turns'
						AND table_schema = current_schema()
					)`)
				require.NoError(t, err)
				assert.True(t, exists, "LLM_Turns table should exist")

				// Check Agents_UserAgents table exists
				err = s.db.Get(&exists, `
					SELECT EXISTS (
						SELECT 1 FROM information_schema.tables
						WHERE table_name = 'agents_useragents'
						AND table_schema = current_schema()
					)`)
				require.NoError(t, err)
				assert.True(t, exists, "Agents_UserAgents table should exist")

				// Check Agents_ChannelAutoReply table exists
				err = s.db.Get(&exists, `
					SELECT EXISTS (
						SELECT 1 FROM information_schema.tables
						WHERE table_name = 'agents_channelautoreply'
						AND table_schema = current_schema()
					)`)
				require.NoError(t, err)
				assert.True(t, exists, "Agents_ChannelAutoReply table should exist")

				// Check Agents_AgentVersions table exists
				err = s.db.Get(&exists, `
					SELECT EXISTS (
						SELECT 1 FROM information_schema.tables
						WHERE table_name = 'agents_agentversions'
						AND table_schema = current_schema()
					)`)
				require.NoError(t, err)
				assert.True(t, exists, "Agents_AgentVersions table should exist")

				// Check Agents_DB_Migrations tracking table exists
				err = s.db.Get(&exists, `
					SELECT EXISTS (
						SELECT 1 FROM information_schema.tables
						WHERE table_name = 'agents_db_migrations'
						AND table_schema = current_schema()
					)`)
				require.NoError(t, err)
				assert.True(t, exists, "Agents_DB_Migrations tracking table should exist")
			},
		},
		{
			name: "idempotent re-run succeeds",
			validate: func(t *testing.T, s *Store) {
				// Run migrations a second time — should not error
				err := s.RunMigrations()
				require.NoError(t, err)
			},
		},
		{
			name: "migration tracking records correct count",
			validate: func(t *testing.T, s *Store) {
				var count int
				err := s.db.Get(&count, `
					SELECT COUNT(*) FROM Agents_DB_Migrations`)
				require.NoError(t, err)
				assert.Equal(t, 26, count, "Should have 26 migration records")
			},
		},
		{
			name: "conversation thread lookup index covers archived rows",
			validate: func(t *testing.T, s *Store) {
				var def string
				err := s.db.Get(&def, `
					SELECT pg_get_indexdef(i.indexrelid)
					FROM pg_index i
					JOIN pg_class c ON c.oid = i.indexrelid
					WHERE c.relname = 'idx_llm_conversations_thread_bot_user_all'
					AND i.indisvalid`)
				require.NoError(t, err, "a valid idx_llm_conversations_thread_bot_user_all should exist")
				assert.Contains(t, strings.ToLower(def), "(rootpostid, botid, userid)")
				assert.NotContains(t, strings.ToLower(def), "where", "the index must not be partial on DeleteAt")
			},
		},
		{
			name: "user agent dynamic loading column defaults true",
			validate: func(t *testing.T, s *Store) {
				_, err := s.db.Exec(`
					INSERT INTO Agents_UserAgents (
						ID, BotUserID, CreatorID, DisplayName, Username, ServiceID,
						CreateAt, UpdateAt, DeleteAt
					) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
					"agent-default-dynamic-01",
					"bot-default-dynamic-001",
					"creator-1",
					"Default Dynamic",
					"default-dynamic",
					"svc-1",
					int64(1),
					int64(1),
					int64(0),
				)
				require.NoError(t, err)

				agent, err := s.GetAgent("agent-default-dynamic-01")
				require.NoError(t, err)
				require.NotNil(t, agent)
				assert.True(t, agent.MCPDynamicToolLoading)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := setupTestStore(t)

			// Run migrations first
			err := s.RunMigrations()
			require.NoError(t, err)

			tt.validate(t, s)
		})
	}
}

func TestSystemKeyValue(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(t *testing.T, s *Store)
		validate func(t *testing.T, s *Store)
	}{
		{
			name:  "get nonexistent key returns empty string",
			setup: func(t *testing.T, s *Store) {},
			validate: func(t *testing.T, s *Store) {
				val, err := s.GetSystemValue("nonexistent")
				require.NoError(t, err)
				assert.Empty(t, val)
			},
		},
		{
			name: "set and get round-trip",
			setup: func(t *testing.T, s *Store) {
				err := s.SetSystemValue("test_key", "test_value")
				require.NoError(t, err)
			},
			validate: func(t *testing.T, s *Store) {
				val, err := s.GetSystemValue("test_key")
				require.NoError(t, err)
				assert.Equal(t, "test_value", val)
			},
		},
		{
			name: "overwrite existing key",
			setup: func(t *testing.T, s *Store) {
				err := s.SetSystemValue("overwrite_key", "original")
				require.NoError(t, err)
				err = s.SetSystemValue("overwrite_key", "updated")
				require.NoError(t, err)
			},
			validate: func(t *testing.T, s *Store) {
				val, err := s.GetSystemValue("overwrite_key")
				require.NoError(t, err)
				assert.Equal(t, "updated", val)
			},
		},
		{
			name: "multiple keys are independent",
			setup: func(t *testing.T, s *Store) {
				err := s.SetSystemValue("key_a", "value_a")
				require.NoError(t, err)
				err = s.SetSystemValue("key_b", "value_b")
				require.NoError(t, err)
			},
			validate: func(t *testing.T, s *Store) {
				valA, err := s.GetSystemValue("key_a")
				require.NoError(t, err)
				assert.Equal(t, "value_a", valA)

				valB, err := s.GetSystemValue("key_b")
				require.NoError(t, err)
				assert.Equal(t, "value_b", valB)
			},
		},
		{
			name: "empty value is valid",
			setup: func(t *testing.T, s *Store) {
				err := s.SetSystemValue("empty_key", "")
				require.NoError(t, err)
			},
			validate: func(t *testing.T, s *Store) {
				val, err := s.GetSystemValue("empty_key")
				require.NoError(t, err)
				assert.Empty(t, val)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := setupTestStore(t)

			// Run migrations to create the tables
			err := s.RunMigrations()
			require.NoError(t, err)

			tt.setup(t, s)
			tt.validate(t, s)
		})
	}
}

func TestMigrationVersionsAreUnique(t *testing.T) {
	entries, err := assets.ReadDir("migrations")
	require.NoError(t, err)

	seen := make(map[string]string)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		version, _, ok := strings.Cut(name, "_")
		require.True(t, ok, "unexpected migration filename %s", name)
		if other, exists := seen[version]; exists {
			t.Errorf("duplicate migration version %s: %s and %s", version, other, name)
		}
		seen[version] = name
	}
}

// Earlier builds of the project channels branch shipped some migrations under
// other numbers. Morph matches applied migrations by name, so a database
// migrated by such a build upgrades without running anything twice.
func TestRunMigrationsAfterEarlierNumbering(t *testing.T) {
	s := setupTestStore(t)
	require.NoError(t, s.RunMigrations())

	earlier := map[string]int{
		"user_agent_setup_completed_at":     22,
		"create_channel_artifacts":          19,
		"channel_artifacts_last_version":    20,
		"channel_artifacts_format":          21,
		"create_projects":                   23,
		"user_agents_project_channel_index": 24,
		"projects_next_checkin_index":       25,
		"project_threads_channel_index":     26,
	}
	for name := range earlier {
		result, err := s.db.Exec(`UPDATE Agents_DB_Migrations SET Version = -Version WHERE Name = $1`, name)
		require.NoError(t, err)
		rows, err := result.RowsAffected()
		require.NoError(t, err)
		require.Equal(t, int64(1), rows, "migration %s is recorded once", name)
	}
	for name, version := range earlier {
		_, err := s.db.Exec(`UPDATE Agents_DB_Migrations SET Version = $1 WHERE Name = $2`, version, name)
		require.NoError(t, err)
	}

	require.NoError(t, s.RunMigrations())

	var count int
	require.NoError(t, s.db.Get(&count, `SELECT COUNT(*) FROM Agents_DB_Migrations`))
	assert.Equal(t, 26, count, "no migration runs again under its new number")
}
