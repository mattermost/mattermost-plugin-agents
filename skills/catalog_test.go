// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package skills

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type memorySkillRepo struct {
	items map[string]Skill
	pins  map[string]map[string]bool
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
	sk, ok := r.items[id]
	if !ok || sk.DeletedAt != 0 {
		return Skill{}, errors.New("not found")
	}
	return sk, nil
}

func (r *memorySkillRepo) Update(sk Skill) (Skill, error) {
	existing, ok := r.items[sk.ID]
	if !ok || existing.DeletedAt != 0 || existing.CreatorID != sk.CreatorID {
		return Skill{}, errors.New("not found or not owned")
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
		return errors.New("not found or not owned")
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

func (r *memorySkillRepo) GetPinnedIDs(userID string) ([]string, error) {
	var out []string
	for id := range r.pins[userID] {
		out = append(out, id)
	}
	return out, nil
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
	promptsObj, err := llm.NewPrompts(prompts.PromptsFolder)
	require.NoError(t, err)

	cat := NewCatalog(newMemorySkillRepo(), promptsObj, pluginAPI, nil, enterprise.NewLicenseChecker(pluginAPI))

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
}
