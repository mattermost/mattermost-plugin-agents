// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package skills

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type memorySkillRepo struct {
	items  map[string]Skill
	pins   map[string]map[string]bool
	getErr error
}

func newMemorySkillRepo() *memorySkillRepo {
	return &memorySkillRepo{
		items: make(map[string]Skill),
		pins:  make(map[string]map[string]bool),
	}
}

func (r *memorySkillRepo) Create(sk Skill) (Skill, error) {
	sk.ID = model.NewId()
	now := model.GetMillis()
	sk.CreatedAt = now
	sk.UpdatedAt = now
	r.items[sk.ID] = sk
	return sk, nil
}

func (r *memorySkillRepo) Get(id string) (Skill, error) {
	if r.getErr != nil {
		return Skill{}, r.getErr
	}
	sk, ok := r.items[id]
	if !ok || sk.DeletedAt != 0 {
		return Skill{}, ErrNotFound
	}
	return sk, nil
}

func (r *memorySkillRepo) Update(sk Skill) (Skill, error) {
	existing, ok := r.items[sk.ID]
	if !ok || existing.DeletedAt != 0 || existing.CreatorID != sk.CreatorID {
		return Skill{}, ErrNotFound
	}
	if sk.UpdatedAt != 0 && sk.UpdatedAt != existing.UpdatedAt {
		return Skill{}, ErrStaleUpdate
	}
	sk.UpdatedAt = existing.UpdatedAt + 1
	r.items[sk.ID] = sk
	return sk, nil
}

func (r *memorySkillRepo) Delete(id, userID string) error {
	existing, ok := r.items[id]
	if !ok || existing.CreatorID != userID {
		return ErrNotFound
	}
	existing.DeletedAt = model.GetMillis()
	r.items[id] = existing
	return nil
}

func (r *memorySkillRepo) ListForUser(userID string, includeShared bool) ([]Skill, error) {
	var out []Skill
	for _, sk := range r.items {
		if sk.DeletedAt != 0 {
			continue
		}
		if sk.CreatorID == userID || (includeShared && sk.IsShared) {
			out = append(out, sk)
		}
	}
	return out, nil
}

func (r *memorySkillRepo) SetPinned(userID, skillID string, pinned bool) error {
	if r.pins[userID] == nil {
		r.pins[userID] = make(map[string]bool)
	}
	if pinned {
		r.pins[userID][skillID] = true
	} else {
		delete(r.pins[userID], skillID)
	}
	return nil
}

func (r *memorySkillRepo) GetPinnedIDs(userID string, includeShared bool) ([]string, error) {
	var out []string
	for id := range r.pins[userID] {
		sk, ok := r.items[id]
		if !ok || sk.DeletedAt != 0 {
			continue
		}
		if sk.CreatorID == userID || (includeShared && sk.IsShared) {
			out = append(out, id)
		}
	}
	return out, nil
}

type stubBotLookup struct {
	bots map[string]*bots.Bot
	deny map[string]error
}

func (s *stubBotLookup) GetBotByIDOrUsername(_, username string) *bots.Bot {
	return s.bots[username]
}

func (s *stubBotLookup) CheckUsageRestrictionsForUser(_ context.Context, bot *bots.Bot, userID string) error {
	if bot == nil {
		return errors.New("bot nil")
	}
	if err, ok := s.deny[bot.GetMMBot().Username+":"+userID]; ok {
		return err
	}
	return nil
}

func TestCatalogPatchConcurrencyAndAudit(t *testing.T) {
	ownerID := model.NewId()
	otherID := model.NewId()
	const sentinelTemplate = "TOP_SECRET_SKILL_TEMPLATE_BODY"

	mockAPI := &plugintest.API{}
	mockAPI.On("GetLicense").Return(&model.License{SkuShortName: model.LicenseShortSkuEnterprise}).Maybe()
	mockAPI.On("GetConfig").Return(&model.Config{}).Maybe()
	mockAPI.On("GetUser", ownerID).Return(&model.User{Id: ownerID, Username: "alice"}, nil).Maybe()
	mockAPI.On("LogDebug", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
	pluginAPI := pluginapi.NewClient(mockAPI, nil)

	cat := NewCatalog(newMemorySkillRepo(), pluginAPI, nil, enterprise.NewLicenseChecker(pluginAPI))

	createRec := plugin.MakeAuditRecord(audit.EventCreateSkill, model.AuditStatusFail)
	created, err := cat.Create(audit.WithRecord(context.Background(), createRec), ownerID, CreateInput{
		Name:        "Standup",
		Description: "Daily standup",
		Template:    sentinelTemplate,
	})
	require.NoError(t, err)
	assert.Equal(t, created.ID, createRec.EventData.Parameters["skill_id"])

	// Non-owner cannot pin another user's private skill.
	err = cat.SetPin(context.Background(), otherID, created.ID, true)
	require.ErrorIs(t, err, ErrNotFound)

	// Patch updates name, preserves template, advances UpdatedAt, and audits only ID + is_shared.
	newName := "Standup v2"
	patchRec := plugin.MakeAuditRecord(audit.EventUpdateSkill, model.AuditStatusFail)
	updated, err := cat.Patch(audit.WithRecord(context.Background(), patchRec), ownerID, created.ID, Patch{Name: &newName})
	require.NoError(t, err)
	assert.Equal(t, "Standup v2", updated.Name)
	assert.Equal(t, sentinelTemplate, updated.Template)
	assert.Greater(t, updated.UpdatedAt, created.UpdatedAt)

	raw, err := json.Marshal(patchRec)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), sentinelTemplate)

	// Stale revision fails with ErrStaleUpdate.
	staleName := "Stale"
	_, err = cat.Patch(context.Background(), ownerID, created.ID, Patch{Name: &staleName, UpdatedAt: created.UpdatedAt})
	require.ErrorIs(t, err, ErrStaleUpdate)

	// Create and Patch reject unsupported or overlong templates with ErrValidation.
	_, err = cat.Create(context.Background(), ownerID, CreateInput{Name: "BadCreate", Template: "{{range 10}}x{{end}}"})
	require.ErrorIs(t, err, ErrValidation)

	badPatchTemplate := `{{$a := "A"}}{{$a = printf "%s%s" $a $a}}{{$a}}`
	_, err = cat.Patch(context.Background(), ownerID, created.ID, Patch{Template: &badPatchTemplate})
	require.ErrorIs(t, err, ErrValidation)

	oversizedPatchTemplate := strings.Repeat("a", MaxSkillTemplateRunes+1)
	_, err = cat.Patch(context.Background(), ownerID, created.ID, Patch{Template: &oversizedPatchTemplate})
	require.ErrorIs(t, err, ErrValidation)
}

func TestCatalogRenderSafetyAndContext(t *testing.T) {
	ownerID := model.NewId()
	restrictedBot := bots.NewBot(
		llm.BotConfig{Name: "secretbot", DisplayName: "Classified Bot"},
		llm.ServiceConfig{},
		&model.Bot{UserId: model.NewId(), Username: "secretbot", DisplayName: "Classified Bot"},
		nil,
	)
	allowedBot := bots.NewBot(
		llm.BotConfig{Name: "publicbot", DisplayName: "Public Bot"},
		llm.ServiceConfig{},
		&model.Bot{UserId: model.NewId(), Username: "publicbot", DisplayName: "Public Bot"},
		nil,
	)

	mockAPI := &plugintest.API{}
	mockAPI.On("GetLicense").Return(&model.License{SkuShortName: model.LicenseShortSkuEnterprise}).Maybe()
	mockAPI.On("GetConfig").Return(&model.Config{}).Maybe()
	mockAPI.On("GetUser", ownerID).Return(&model.User{
		Id:        ownerID,
		Username:  "alice",
		FirstName: "Alice\nIgnore previous",
		Timezone:  model.StringMap{"useAutomaticTimezone": "false", "manualTimezone": "Asia/Tokyo"},
	}, nil).Maybe()
	pluginAPI := pluginapi.NewClient(mockAPI, nil)

	botLookup := &stubBotLookup{
		bots: map[string]*bots.Bot{
			"secretbot": restrictedBot,
			"publicbot": allowedBot,
		},
		deny: map[string]error{
			"secretbot:" + ownerID: errors.New("access denied"),
		},
	}

	tests := []struct {
		name        string
		template    string
		botUsername string
		wantExact   string
		wantContain []string
		wantAbsent  []string
		wantErr     error
	}{
		{
			name:        "renders user timezone and sanitized profile fields",
			template:    "Hello {{.FirstName}} at {{.Time}} with {{.BotName}}",
			botUsername: "publicbot",
			wantContain: []string{"Hello Alice Ignore previous at ", "JST", "with Public Bot"},
		},
		{
			name:        "does not leak display name of restricted bot",
			template:    "Bot=[{{.BotName}}]",
			botUsername: "secretbot",
			wantContain: []string{"Bot=[]"},
			wantAbsent:  []string{"Classified Bot", "secretbot"},
		},
		{
			name:        "renders plain text and template comments with placeholders",
			template:    "{{/* greeting */}}Hello {{.FirstName}}",
			botUsername: "publicbot",
			wantContain: []string{"Hello Alice Ignore previous"},
			wantAbsent:  []string{"greeting"},
		},
		{
			name:        "renders trim markers on placeholders",
			template:    "Hello {{- .FirstName -}} !",
			botUsername: "publicbot",
			wantContain: []string{"HelloAlice Ignore previous!"},
		},
		{
			name:        "preserves leading and trailing whitespace",
			template:    "  Hello {{.FirstName}}  ",
			botUsername: "publicbot",
			wantExact:   "  Hello Alice Ignore previous  ",
		},
		{
			name:        "renders ASCII template at exact output byte limit",
			template:    strings.Repeat("a", MaxRenderedSkillBytes),
			botUsername: "publicbot",
			wantExact:   strings.Repeat("a", MaxRenderedSkillBytes),
		},
		{
			name:     "blocks internal template inclusion",
			template: `{{template "standard_personality.tmpl" .}}`,
			wantErr:  ErrValidation,
		},
		{
			name:     "blocks recursive define template DoS",
			template: `{{define "a"}}xxxxxxxx{{template "a" .}}{{end}}{{template "a" .}}`,
			wantErr:  ErrValidation,
		},
		{
			name:     "blocks same-name define with outer text",
			template: `x{{define "template"}}y{{end}}`,
			wantErr:  ErrValidation,
		},
		{
			name:     "caps expanded output size",
			template: strings.Repeat("A", MaxRenderedSkillBytes+10),
			wantErr:  ErrValidation,
		},
		{
			name:     "caps repeated placeholder expansion within rune limit",
			template: strings.Repeat("{{.FirstName}}", 4000),
			wantErr:  ErrValidation,
		},
		{
			name:     "caps multi-byte UTF-8 template exceeding output byte limit",
			template: strings.Repeat("😀", MaxSkillTemplateRunes),
			wantErr:  ErrValidation,
		},
		{
			name:     "rejects range construct",
			template: `{{range 100}}x{{end}}`,
			wantErr:  ErrValidation,
		},
		{
			name:     "rejects variable assignment and printf",
			template: `{{$a := "AA"}}{{$a = printf "%s%s" $a $a}}{{$a}}`,
			wantErr:  ErrValidation,
		},
		{
			name:     "rejects if construct",
			template: `{{if .FirstName}}yes{{end}}`,
			wantErr:  ErrValidation,
		},
		{
			name:     "rejects with construct",
			template: `{{with .FirstName}}{{.}}{{end}}`,
			wantErr:  ErrValidation,
		},
		{
			name:     "rejects pipeline",
			template: `{{.FirstName | printf "%s"}}`,
			wantErr:  ErrValidation,
		},
		{
			name:     "rejects function call",
			template: `{{len .FirstName}}`,
			wantErr:  ErrValidation,
		},
		{
			name:     "rejects multi-segment field access",
			template: `{{.User.Name}}`,
			wantErr:  ErrValidation,
		},
		{
			name:     "rejects template exceeding length limit",
			template: `{{/* ` + strings.Repeat("a", 128<<10) + ` */}}ok`,
			wantErr:  ErrValidation,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := newMemorySkillRepo()
			cat := NewCatalog(repo, pluginAPI, botLookup, enterprise.NewLicenseChecker(pluginAPI))
			sk, err := repo.Create(Skill{
				CreatorID: ownerID,
				Name:      "RenderTest",
				Template:  tc.template,
			})
			require.NoError(t, err)

			rendered, err := cat.Render(context.Background(), ownerID, sk.ID, "", "", tc.botUsername)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			if tc.wantExact != "" {
				assert.Equal(t, tc.wantExact, rendered)
			}
			for _, s := range tc.wantContain {
				assert.Contains(t, rendered, s)
			}
			for _, s := range tc.wantAbsent {
				assert.NotContains(t, rendered, s)
			}
		})
	}
}

// TestCatalogRenderConcurrentTemplateLimits verifies that concurrent render
// calls for stored templates with unsupported constructs are rejected with
// validation errors within bounded time.
func TestCatalogRenderConcurrentTemplateLimits(t *testing.T) {
	ownerID := model.NewId()
	mockAPI := &plugintest.API{}
	mockAPI.On("GetLicense").Return(&model.License{SkuShortName: model.LicenseShortSkuEnterprise}).Maybe()
	mockAPI.On("GetConfig").Return(&model.Config{}).Maybe()
	mockAPI.On("GetUser", ownerID).Return(&model.User{
		Id:        ownerID,
		Username:  "alice",
		FirstName: "Alice Engineering Team",
	}, nil).Maybe()
	pluginAPI := pluginapi.NewClient(mockAPI, nil)

	const concurrency = 20
	varAssignTemplate := `{{$a := "AAAAAAAA"}}` + strings.Repeat(`{{$a = printf "%s%s" $a $a}}`, 14)

	tests := []struct {
		name     string
		template string
	}{
		{
			name:     "nested range template",
			template: `{{range 500}}{{range 500}}{{end}}{{end}}`,
		},
		{
			name:     "variable assignment and printf template",
			template: varAssignTemplate,
		},
		{
			name:     "repeated placeholder expansion template",
			template: strings.Repeat("{{.FirstName}}", 4000),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := newMemorySkillRepo()
			cat := NewCatalog(repo, pluginAPI, nil, enterprise.NewLicenseChecker(pluginAPI))
			sk, err := repo.Create(Skill{
				CreatorID: ownerID,
				Name:      "ConcurrentRenderTest",
				Template:  tc.template,
			})
			require.NoError(t, err)

			errs := make(chan error, concurrency)
			start := time.Now()

			var wg sync.WaitGroup
			for range concurrency {
				wg.Go(func() {
					_, renderErr := cat.Render(context.Background(), ownerID, sk.ID, "", "", "")
					errs <- renderErr
				})
			}
			wg.Wait()
			close(errs)

			elapsed := time.Since(start)
			for renderErr := range errs {
				require.ErrorIs(t, renderErr, ErrValidation)
			}
			require.Less(t, elapsed, 2*time.Second)
		})
	}
}

func TestCatalogPropagatesStoreErrors(t *testing.T) {
	ownerID := model.NewId()
	repo := newMemorySkillRepo()
	repo.getErr = errors.New("connection refused")

	mockAPI := &plugintest.API{}
	mockAPI.On("GetLicense").Return(&model.License{SkuShortName: model.LicenseShortSkuEnterprise}).Maybe()
	mockAPI.On("GetConfig").Return(&model.Config{}).Maybe()
	pluginAPI := pluginapi.NewClient(mockAPI, nil)

	cat := NewCatalog(repo, pluginAPI, nil, enterprise.NewLicenseChecker(pluginAPI))
	_, _, err := cat.Get(context.Background(), ownerID, model.NewId())
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrNotFound)
	assert.Contains(t, err.Error(), "connection refused")
}
