// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package skills

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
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

	dbName := fmt.Sprintf("skills_test_%d", model.GetMillis())

	_, err = rootDB.Exec("CREATE DATABASE " + dbName)
	require.NoError(t, err, "Failed to create test database")

	testDSN := fmt.Sprintf("postgres://mmuser:mostest@localhost:5432/%s?sslmode=disable", dbName)
	db, err := sqlx.Connect("postgres", testDSN)
	if err != nil {
		rootConn, _ := sqlx.Connect("postgres", rootDSN)
		if rootConn != nil {
			_, _ = rootConn.Exec("DROP DATABASE " + dbName)
			rootConn.Close()
		}
		require.NoError(t, err, "Failed to connect to test database")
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

	// Run the real morph migrations, same as production
	s := store.New(db)
	err = s.RunMigrations()
	require.NoError(t, err, "Failed to run migrations")

	return mmapi.NewTestDBClient(db)
}

func TestCreateAndGet(t *testing.T) {
	dbClient := testDB(t)
	s := NewStore(dbClient)

	creatorID := model.NewId()
	sk := Skill{
		CreatorID:   creatorID,
		Name:        "Test Skill",
		Description: "A test skill",
		Template:    "Hello {{.BotName}}",
		IsShared:    true,
	}

	created, err := s.Create(sk)
	require.NoError(t, err)
	require.NotEmpty(t, created.ID)
	require.NotZero(t, created.CreatedAt)
	require.NotZero(t, created.UpdatedAt)
	require.Zero(t, created.DeletedAt)

	// Verify all fields survive database round-trip
	got, err := s.Get(created.ID)
	require.NoError(t, err)
	require.Equal(t, created.ID, got.ID)
	require.Equal(t, creatorID, got.CreatorID)
	require.Equal(t, "Test Skill", got.Name)
	require.Equal(t, "A test skill", got.Description)
	require.Equal(t, "Hello {{.BotName}}", got.Template)
	require.True(t, got.IsShared)
	require.Equal(t, created.CreatedAt, got.CreatedAt)
	require.Equal(t, created.UpdatedAt, got.UpdatedAt)
	require.Zero(t, got.DeletedAt)
}

func TestCreateAndGetEmptyDescription(t *testing.T) {
	dbClient := testDB(t)
	s := NewStore(dbClient)

	created, err := s.Create(Skill{
		CreatorID: model.NewId(),
		Name:      "Minimal",
		Template:  "Template",
	})
	require.NoError(t, err)

	got, err := s.Get(created.ID)
	require.NoError(t, err)
	require.Empty(t, got.Description)
}

func TestGetNonExistent(t *testing.T) {
	dbClient := testDB(t)
	s := NewStore(dbClient)

	_, err := s.Get(model.NewId())
	require.Error(t, err)
	require.Contains(t, err.Error(), "not found")
}

func TestUpdateOnlyByCreator(t *testing.T) {
	dbClient := testDB(t)
	s := NewStore(dbClient)

	creatorID := model.NewId()
	otherUserID := model.NewId()

	created, err := s.Create(Skill{
		CreatorID:   creatorID,
		Name:        "Original Name",
		Description: "Original Description",
		Template:    "Original Template",
	})
	require.NoError(t, err)

	tests := []struct {
		name      string
		userID    string
		newName   string
		expectErr bool
	}{
		{
			name:      "creator can update",
			userID:    creatorID,
			newName:   "Updated Name",
			expectErr: false,
		},
		{
			name:      "other user cannot update",
			userID:    otherUserID,
			newName:   "Hacked Name",
			expectErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			updated, err := s.Update(Skill{
				ID:        created.ID,
				CreatorID: tc.userID,
				Name:      tc.newName,
				Template:  "Updated Template",
			})
			if tc.expectErr {
				require.Error(t, err)
				require.Contains(t, err.Error(), "not found or not owned")
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.newName, updated.Name)
				require.Greater(t, updated.UpdatedAt, created.UpdatedAt)

				got, getErr := s.Get(created.ID)
				require.NoError(t, getErr)
				require.Equal(t, tc.newName, got.Name)
				require.Equal(t, updated.UpdatedAt, got.UpdatedAt)
			}
		})
	}
}

func TestDeleteOnlyByCreator(t *testing.T) {
	dbClient := testDB(t)
	s := NewStore(dbClient)

	creatorID := model.NewId()
	otherUserID := model.NewId()

	created, err := s.Create(Skill{
		CreatorID: creatorID,
		Name:      "To Be Deleted",
		Template:  "Template",
	})
	require.NoError(t, err)

	tests := []struct {
		name      string
		userID    string
		expectErr bool
	}{
		{
			name:      "other user cannot delete",
			userID:    otherUserID,
			expectErr: true,
		},
		{
			name:      "creator can delete",
			userID:    creatorID,
			expectErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := s.Delete(created.ID, tc.userID)
			if tc.expectErr {
				require.Error(t, err)
				require.Contains(t, err.Error(), "not found or not owned")
			} else {
				require.NoError(t, err)

				// Verify it's no longer retrievable
				_, getErr := s.Get(created.ID)
				require.Error(t, getErr)
				require.Contains(t, getErr.Error(), "not found")
			}
		})
	}
}

func TestListForUser(t *testing.T) {
	dbClient := testDB(t)
	s := NewStore(dbClient)

	userA := model.NewId()
	userB := model.NewId()

	// Create user A's private skill
	_, err := s.Create(Skill{
		CreatorID: userA,
		Name:      "A Private",
		Template:  "Template A",
		IsShared:  false,
	})
	require.NoError(t, err)

	// Create user A's shared skill
	_, err = s.Create(Skill{
		CreatorID: userA,
		Name:      "A Shared",
		Template:  "Template A Shared",
		IsShared:  true,
	})
	require.NoError(t, err)

	// Create user B's private skill
	_, err = s.Create(Skill{
		CreatorID: userB,
		Name:      "B Private",
		Template:  "Template B",
		IsShared:  false,
	})
	require.NoError(t, err)

	// Create user B's shared skill
	_, err = s.Create(Skill{
		CreatorID: userB,
		Name:      "B Shared",
		Template:  "Template B Shared",
		IsShared:  true,
	})
	require.NoError(t, err)

	tests := []struct {
		name          string
		userID        string
		includeShared bool
		expectedNames []string
	}{
		{
			name:          "user A sees own and shared",
			userID:        userA,
			includeShared: true,
			// Ordered by Name: "A Private", "A Shared", "B Shared"
			expectedNames: []string{"A Private", "A Shared", "B Shared"},
		},
		{
			name:          "user B sees own and shared",
			userID:        userB,
			includeShared: true,
			// Ordered by Name: "A Shared", "B Private", "B Shared"
			expectedNames: []string{"A Shared", "B Private", "B Shared"},
		},
		{
			name:          "user A without shared sees only own skills",
			userID:        userA,
			includeShared: false,
			expectedNames: []string{"A Private", "A Shared"},
		},
		{
			name:          "user B without shared sees only own skills",
			userID:        userB,
			includeShared: false,
			expectedNames: []string{"B Private", "B Shared"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			list, listErr := s.ListForUser(tc.userID, tc.includeShared)
			require.NoError(t, listErr)
			require.Len(t, list, len(tc.expectedNames))

			for i, name := range tc.expectedNames {
				require.Equal(t, name, list[i].Name)
			}
		})
	}
}

func TestListForUserExcludesSoftDeleted(t *testing.T) {
	dbClient := testDB(t)
	s := NewStore(dbClient)

	userID := model.NewId()

	created, err := s.Create(Skill{
		CreatorID: userID,
		Name:      "Will Delete",
		Template:  "Template",
	})
	require.NoError(t, err)

	_, err = s.Create(Skill{
		CreatorID: userID,
		Name:      "Will Keep",
		Template:  "Template",
	})
	require.NoError(t, err)

	err = s.Delete(created.ID, userID)
	require.NoError(t, err)

	list, err := s.ListForUser(userID, true)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, "Will Keep", list[0].Name)
}

func TestPinUnpin(t *testing.T) {
	dbClient := testDB(t)
	s := NewStore(dbClient)

	userID := model.NewId()

	s1, err := s.Create(Skill{
		CreatorID: userID,
		Name:      "Skill 1",
		Template:  "Template 1",
	})
	require.NoError(t, err)

	s2, err := s.Create(Skill{
		CreatorID: userID,
		Name:      "Skill 2",
		Template:  "Template 2",
	})
	require.NoError(t, err)

	// Pin both
	err = s.SetPinned(userID, s1.ID, true)
	require.NoError(t, err)

	err = s.SetPinned(userID, s2.ID, true)
	require.NoError(t, err)

	// Verify pinned IDs
	pinnedIDs, err := s.GetPinnedIDs(userID, true)
	require.NoError(t, err)
	require.Len(t, pinnedIDs, 2)
	require.ElementsMatch(t, []string{s1.ID, s2.ID}, pinnedIDs)

	// Unpin one
	err = s.SetPinned(userID, s1.ID, false)
	require.NoError(t, err)

	pinnedIDs, err = s.GetPinnedIDs(userID, true)
	require.NoError(t, err)
	require.Len(t, pinnedIDs, 1)
	require.Equal(t, s2.ID, pinnedIDs[0])

	// Pin the same one again (idempotent)
	err = s.SetPinned(userID, s2.ID, true)
	require.NoError(t, err)

	pinnedIDs, err = s.GetPinnedIDs(userID, true)
	require.NoError(t, err)
	require.Len(t, pinnedIDs, 1)
}

func TestUpdateNonExistent(t *testing.T) {
	dbClient := testDB(t)
	s := NewStore(dbClient)

	_, err := s.Update(Skill{
		ID:        model.NewId(),
		CreatorID: model.NewId(),
		Name:      "Ghost",
		Template:  "Template",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "not found or not owned")
}

func TestDeleteAlreadyDeleted(t *testing.T) {
	dbClient := testDB(t)
	s := NewStore(dbClient)

	userID := model.NewId()
	created, err := s.Create(Skill{
		CreatorID: userID,
		Name:      "Double Delete",
		Template:  "Template",
	})
	require.NoError(t, err)

	err = s.Delete(created.ID, userID)
	require.NoError(t, err)

	// Second delete should fail — row has DeletedAt != 0
	err = s.Delete(created.ID, userID)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not found or not owned")
}

func TestListForUserEmpty(t *testing.T) {
	dbClient := testDB(t)
	s := NewStore(dbClient)

	list, err := s.ListForUser(model.NewId(), true)
	require.NoError(t, err)
	require.NotNil(t, list)
	require.Empty(t, list)
}

func TestGetPinnedIDsExcludesDeletedSkills(t *testing.T) {
	dbClient := testDB(t)
	s := NewStore(dbClient)

	userID := model.NewId()
	created, err := s.Create(Skill{
		CreatorID: userID,
		Name:      "Will Delete",
		Template:  "Template",
	})
	require.NoError(t, err)

	err = s.SetPinned(userID, created.ID, true)
	require.NoError(t, err)

	err = s.Delete(created.ID, userID)
	require.NoError(t, err)

	// GetPinnedIDs filters out soft-deleted skills
	pinnedIDs, err := s.GetPinnedIDs(userID, true)
	require.NoError(t, err)
	require.Empty(t, pinnedIDs, "GetPinnedIDs should exclude deleted skills")
}

func TestGetPinnedIDsRespectsIncludeShared(t *testing.T) {
	dbClient := testDB(t)
	s := NewStore(dbClient)

	userA := model.NewId()
	userB := model.NewId()

	ownSkill, err := s.Create(Skill{
		CreatorID: userA,
		Name:      "Own Skill",
		Template:  "Template",
	})
	require.NoError(t, err)

	sharedByB, err := s.Create(Skill{
		CreatorID: userB,
		Name:      "Shared By B",
		Template:  "Template",
		IsShared:  true,
	})
	require.NoError(t, err)

	require.NoError(t, s.SetPinned(userA, ownSkill.ID, true))
	require.NoError(t, s.SetPinned(userA, sharedByB.ID, true))

	withShared, err := s.GetPinnedIDs(userA, true)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{ownSkill.ID, sharedByB.ID}, withShared)

	withoutShared, err := s.GetPinnedIDs(userA, false)
	require.NoError(t, err)
	require.Equal(t, []string{ownSkill.ID}, withoutShared)
}

func TestSkillValidate(t *testing.T) {
	tests := []struct {
		name        string
		description string
		template    string
		emptyTmpl   bool
		wantErr     bool
	}{
		{name: "empty description", description: ""},
		{name: "description at the limit", description: strings.Repeat("a", llm.MaxSkillDescriptionRunes)},
		{name: "description over the limit", description: strings.Repeat("a", llm.MaxSkillDescriptionRunes+1), wantErr: true},
		{name: "empty template", emptyTmpl: true, wantErr: true},
		{name: "whitespace template", template: "   "},
		{name: "plain text template", template: "Summarize the conversation in bullets."},
		{name: "placeholder template", template: "Hello {{.FirstName}} in {{.ChannelName}}"},
		{name: "trim marker template", template: "Hello {{- .Username -}}"},
		{name: "comment and placeholder template", template: "{{/* greeting */}}Hello {{.Username}}"},
		{name: "template at exact rune limit", template: strings.Repeat("a", MaxSkillTemplateRunes)},
		{name: "multi-byte template at exact rune limit", template: strings.Repeat("😀", MaxSkillTemplateRunes)},
		{name: "template one rune over limit", template: strings.Repeat("a", MaxSkillTemplateRunes+1), wantErr: true},
		{name: "multi-byte template over rune limit", template: strings.Repeat("😀", MaxSkillTemplateRunes+1), wantErr: true},
		{name: "invalid UTF-8 bytes over rune limit", template: strings.Repeat("\xff", MaxSkillTemplateRunes+1), wantErr: true},
		{name: "dot action", template: "{{.}}", wantErr: true},
		{name: "literal action", template: `{{""}}`, wantErr: true},
		{name: "field call with arguments", template: `{{.Username "arg"}}`, wantErr: true},
		{name: "parenthesized field action", template: `{{(.Username)}}`, wantErr: true},
		{name: "root variable reference", template: `{{$}}`, wantErr: true},
		{name: "range template", template: "{{range 10}}x{{end}}", wantErr: true},
		{name: "variable assignment and printf template", template: `{{$a := "A"}}{{$a = printf "%s%s" $a $a}}{{$a}}`, wantErr: true},
		{name: "if template", template: "{{if .Username}}hi{{end}}", wantErr: true},
		{name: "with template", template: "{{with .Username}}{{.}}{{end}}", wantErr: true},
		{name: "pipeline template", template: `{{.Username | printf "%s"}}`, wantErr: true},
		{name: "function call template", template: "{{len .Username}}", wantErr: true},
		{name: "multi-segment field template", template: "{{.User.Name}}", wantErr: true},
		{name: "define template", template: `{{define "x"}}a{{end}}`, wantErr: true},
		{name: "same-name define template", template: `x{{define "template"}}a{{end}}`, wantErr: true},
		{name: "template call", template: `{{template "x" .}}`, wantErr: true},
		{name: "block template", template: `{{block "x" .}}a{{end}}`, wantErr: true},
		{name: "malformed template syntax", template: "{{.Username", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tmpl := tc.template
			if tmpl == "" && !tc.emptyTmpl {
				tmpl = "x"
			}
			sk := Skill{Name: "Skill", Description: tc.description, Template: tmpl}
			err := sk.Validate()
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}
