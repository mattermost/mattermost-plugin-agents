// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"context"
	"errors"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/skills"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeSkillBackend struct {
	listSkillsFn  func(ctx context.Context, userID string) ([]skills.Skill, []string, error)
	getSkillFn    func(ctx context.Context, userID, skillID string) (skills.Skill, bool, error)
	createSkillFn func(ctx context.Context, userID string, input skills.CreateInput) (skills.Skill, error)
	updateSkillFn func(ctx context.Context, userID, skillID string, patch skills.Patch) (skills.Skill, error)
	deleteSkillFn func(ctx context.Context, userID, skillID string) error
	setSkillPinFn func(ctx context.Context, userID, skillID string, pinned bool) error
	renderSkillFn func(ctx context.Context, userID, skillID, channelID, botID, botUsername string) (string, error)
}

func (f *fakeSkillBackend) List(ctx context.Context, userID string) ([]skills.Skill, []string, error) {
	if f.listSkillsFn != nil {
		return f.listSkillsFn(ctx, userID)
	}
	return nil, nil, nil
}

func (f *fakeSkillBackend) Get(ctx context.Context, userID, skillID string) (skills.Skill, bool, error) {
	if f.getSkillFn != nil {
		return f.getSkillFn(ctx, userID, skillID)
	}
	return skills.Skill{}, false, nil
}

func (f *fakeSkillBackend) Create(ctx context.Context, userID string, input skills.CreateInput) (skills.Skill, error) {
	if f.createSkillFn != nil {
		return f.createSkillFn(ctx, userID, input)
	}
	return skills.Skill{}, nil
}

func (f *fakeSkillBackend) Patch(ctx context.Context, userID, skillID string, patch skills.Patch) (skills.Skill, error) {
	if f.updateSkillFn != nil {
		return f.updateSkillFn(ctx, userID, skillID, patch)
	}
	return skills.Skill{}, nil
}

func (f *fakeSkillBackend) Delete(ctx context.Context, userID, skillID string) error {
	if f.deleteSkillFn != nil {
		return f.deleteSkillFn(ctx, userID, skillID)
	}
	return nil
}

func (f *fakeSkillBackend) SetPin(ctx context.Context, userID, skillID string, pinned bool) error {
	if f.setSkillPinFn != nil {
		return f.setSkillPinFn(ctx, userID, skillID, pinned)
	}
	return nil
}

func (f *fakeSkillBackend) Render(ctx context.Context, userID, skillID, channelID, botID, botUsername string) (string, error) {
	if f.renderSkillFn != nil {
		return f.renderSkillFn(ctx, userID, skillID, channelID, botID, botUsername)
	}
	return "", nil
}

func TestSkillTools(t *testing.T) {
	const (
		userID    = "user1234567890123456789012"
		skillID   = "skil1234567890123456789012"
		channelID = "chan1234567890123456789012"
		botID     = "bot12345678901234567890123"
	)

	newCtx := func() *MCPToolContext {
		return &MCPToolContext{
			Ctx:        context.Background(),
			AccessMode: AccessModeRemote,
			UserID:     userID,
		}
	}

	t.Run("list_skills filters by query and marks pinned", func(t *testing.T) {
		svc := &fakeSkillBackend{
			listSkillsFn: func(_ context.Context, uid string) ([]skills.Skill, []string, error) {
				assert.Equal(t, userID, uid)
				return []skills.Skill{
					{ID: skillID, CreatorID: userID, Name: "Incident Triage", Description: "Triage outages", Template: "Triage {{.ChannelName}}"},
					{ID: "skil9999999999999999999999", CreatorID: "other", Name: "PR Review", Description: "Code checklist", IsShared: true},
				}, []string{skillID}, nil
			},
		}
		p := &MattermostToolProvider{logger: &testLogger{t: t}, accessMode: AccessModeRemote, pluginBackends: PluginBackends{Skills: svc}}

		out, err := p.toolListSkills(newCtx(), ListSkillsArgs{Query: "incident"})
		require.NoError(t, err)
		assert.Contains(t, out, "Incident Triage")
		assert.Contains(t, out, "Pinned: true")
		assert.NotContains(t, out, "PR Review")
	})

	t.Run("get_skill returns full template and validates ID", func(t *testing.T) {
		svc := &fakeSkillBackend{
			getSkillFn: func(_ context.Context, uid, sid string) (skills.Skill, bool, error) {
				assert.Equal(t, userID, uid)
				assert.Equal(t, skillID, sid)
				return skills.Skill{
					ID:          skillID,
					CreatorID:   userID,
					Name:        "Triage",
					Description: "Help triage",
					Template:    "Check #{{.ChannelName}}",
					UpdatedAt:   1700000000000,
				}, true, nil
			},
		}
		p := &MattermostToolProvider{logger: &testLogger{t: t}, accessMode: AccessModeRemote, pluginBackends: PluginBackends{Skills: svc}}

		_, err := p.toolGetSkill(newCtx(), GetSkillArgs{SkillID: "bad"})
		require.Error(t, err)

		out, err := p.toolGetSkill(newCtx(), GetSkillArgs{SkillID: skillID})
		require.NoError(t, err)
		assert.Contains(t, out, "Check #{{.ChannelName}}")
		assert.Contains(t, out, "Pinned: true")
	})

	t.Run("create_skill validation and delegation", func(t *testing.T) {
		tests := []struct {
			name    string
			args    CreateSkillArgs
			wantErr bool
		}{
			{name: "empty name fails", args: CreateSkillArgs{Name: "", Template: "body"}, wantErr: true},
			{name: "empty template fails", args: CreateSkillArgs{Name: "Title", Template: ""}, wantErr: true},
			{
				name: "valid shared skill succeeds",
				args: CreateSkillArgs{Name: "Release Notes", Description: "Draft release notes", Template: "Draft notes for {{.Channel}}", IsShared: true},
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				var captured skills.CreateInput
				svc := &fakeSkillBackend{
					createSkillFn: func(_ context.Context, _ string, input skills.CreateInput) (skills.Skill, error) {
						captured = input
						return skills.Skill{ID: skillID, CreatorID: userID, Name: input.Name, Description: input.Description, Template: input.Template, IsShared: input.IsShared}, nil
					},
				}
				p := &MattermostToolProvider{logger: &testLogger{t: t}, accessMode: AccessModeRemote, pluginBackends: PluginBackends{Skills: svc}}

				out, err := p.toolCreateSkill(newCtx(), tt.args)
				if tt.wantErr {
					require.Error(t, err)
					return
				}
				require.NoError(t, err)
				assert.Equal(t, tt.args.IsShared, captured.IsShared)
				assert.Contains(t, out, skillID)
				assert.Contains(t, out, tt.args.Name)
			})
		}
	})

	t.Run("update_skill requires at least one field and forwards partial patch", func(t *testing.T) {
		var capturedPatch skills.Patch
		svc := &fakeSkillBackend{
			updateSkillFn: func(_ context.Context, _, sid string, patch skills.Patch) (skills.Skill, error) {
				assert.Equal(t, skillID, sid)
				capturedPatch = patch
				return skills.Skill{ID: sid, Name: "Updated Title"}, nil
			},
		}
		p := &MattermostToolProvider{logger: &testLogger{t: t}, accessMode: AccessModeRemote, pluginBackends: PluginBackends{Skills: svc}}

		_, err := p.toolUpdateSkill(newCtx(), UpdateSkillArgs{SkillID: skillID})
		require.Error(t, err)

		newName := "Updated Title"
		out, err := p.toolUpdateSkill(newCtx(), UpdateSkillArgs{SkillID: skillID, Name: &newName, UpdatedAt: 12345})
		require.NoError(t, err)
		require.NotNil(t, capturedPatch.Name)
		assert.Equal(t, "Updated Title", *capturedPatch.Name)
		assert.Equal(t, int64(12345), capturedPatch.UpdatedAt)
		assert.Contains(t, out, "Updated skill")
	})

	t.Run("delete_skill, set_skill_pin, and render_skill", func(t *testing.T) {
		svc := &fakeSkillBackend{
			deleteSkillFn: func(_ context.Context, _, sid string) error {
				assert.Equal(t, skillID, sid)
				return nil
			},
			setSkillPinFn: func(_ context.Context, _, sid string, pinned bool) error {
				assert.Equal(t, skillID, sid)
				assert.True(t, pinned)
				return nil
			},
			renderSkillFn: func(_ context.Context, _, sid, chID, bID, _ string) (string, error) {
				assert.Equal(t, skillID, sid)
				assert.Equal(t, channelID, chID)
				assert.Equal(t, botID, bID)
				return "Rendered output for #eng", nil
			},
		}
		p := &MattermostToolProvider{logger: &testLogger{t: t}, accessMode: AccessModeRemote, pluginBackends: PluginBackends{Skills: svc}}

		delOut, err := p.toolDeleteSkill(newCtx(), DeleteSkillArgs{SkillID: skillID})
		require.NoError(t, err)
		assert.Contains(t, delOut, "Deleted skill")

		pinOut, err := p.toolSetSkillPin(newCtx(), SetSkillPinArgs{SkillID: skillID, Pinned: true})
		require.NoError(t, err)
		assert.Contains(t, pinOut, "Pinned skill")

		renderOut, err := p.toolRenderSkill(newCtx(), RenderSkillArgs{SkillID: skillID, ChannelID: channelID, BotID: botID})
		require.NoError(t, err)
		assert.Equal(t, "Rendered output for #eng", renderOut)
	})

	t.Run("nil Skills service returns error", func(t *testing.T) {
		p := &MattermostToolProvider{logger: &testLogger{t: t}, accessMode: AccessModeRemote}
		_, err := p.toolListSkills(newCtx(), ListSkillsArgs{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not available")
		_, err = p.toolDeleteSkill(newCtx(), DeleteSkillArgs{SkillID: skillID})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not available")
	})

	t.Run("service error is propagated", func(t *testing.T) {
		svc := &fakeSkillBackend{
			deleteSkillFn: func(context.Context, string, string) error {
				return errors.New("not owned")
			},
		}
		p := &MattermostToolProvider{logger: &testLogger{t: t}, accessMode: AccessModeRemote, pluginBackends: PluginBackends{Skills: svc}}
		_, err := p.toolDeleteSkill(newCtx(), DeleteSkillArgs{SkillID: skillID})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not owned")
	})
}
