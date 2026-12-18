// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"fmt"
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/format"
	"github.com/mattermost/mattermost-plugin-agents/v2/skills"
)

// ListSkillsArgs represents arguments for list_skills.
type ListSkillsArgs struct {
	Query string `json:"query,omitempty" jsonschema:"Optional case-insensitive filter matched against skill name and description"`
}

// GetSkillArgs represents arguments for get_skill.
type GetSkillArgs struct {
	SkillID string `json:"skill_id" resolve:"skill" jsonschema:"Skill ID,minLength=26,maxLength=26"`
}

// CreateSkillArgs represents arguments for create_skill.
type CreateSkillArgs struct {
	Name        string `json:"name" jsonschema:"Skill title (max 64 chars),minLength=1,maxLength=64"`
	Description string `json:"description,omitempty" jsonschema:"When this skill applies (max 1024 chars); agents use this to auto-load it,maxLength=1024"`
	Template    string `json:"template" jsonschema:"Skill instructions template (supports {{.Username}}, {{.FirstName}}, {{.LastName}}, {{.Channel}}, {{.ChannelName}}, {{.Team}}, {{.TeamName}}, {{.Time}}, {{.BotName}}),minLength=1"`
	IsShared    bool   `json:"is_shared,omitempty" jsonschema:"Share with the workspace (default false: personal; requires Enterprise)"`
}

// UpdateSkillArgs represents arguments for update_skill.
type UpdateSkillArgs struct {
	SkillID     string  `json:"skill_id" resolve:"skill" jsonschema:"Skill ID to update,minLength=26,maxLength=26"`
	Name        *string `json:"name,omitempty" jsonschema:"New skill title (max 64 chars),minLength=1,maxLength=64"`
	Description *string `json:"description,omitempty" jsonschema:"New description (max 1024 chars; empty clears it),maxLength=1024"`
	Template    *string `json:"template,omitempty" jsonschema:"New instructions template,minLength=1"`
	IsShared    *bool   `json:"is_shared,omitempty" jsonschema:"Change visibility (true=shared, false=personal)"`
	UpdatedAt   int64   `json:"updated_at,omitempty" jsonschema:"Optional revision timestamp from get_skill for optimistic concurrency"`
}

// DeleteSkillArgs represents arguments for delete_skill.
type DeleteSkillArgs struct {
	SkillID string `json:"skill_id" resolve:"skill" jsonschema:"Skill ID to delete,minLength=26,maxLength=26"`
}

// SetSkillPinArgs represents arguments for set_skill_pin.
type SetSkillPinArgs struct {
	SkillID string `json:"skill_id" resolve:"skill" jsonschema:"Skill ID to pin or unpin,minLength=26,maxLength=26"`
	Pinned  bool   `json:"pinned" jsonschema:"true to pin, false to unpin"`
}

// RenderSkillArgs represents arguments for render_skill.
type RenderSkillArgs struct {
	SkillID   string `json:"skill_id" resolve:"skill" jsonschema:"Skill ID to render,minLength=26,maxLength=26"`
	ChannelID string `json:"channel_id,omitempty" resolve:"channel" jsonschema:"Optional channel ID for channel/team template variables,maxLength=26"`
	BotID     string `json:"bot_id,omitempty" resolve:"user" jsonschema:"Optional agent bot user ID for {{.BotName}},maxLength=26"`
}

const (
	listSkillsDescription  = "List your personal and shared skills, with visibility, pin state, and descriptions."
	getSkillDescription    = "Get a skill's full details, including its instructions template and revision timestamp."
	createSkillDescription = "Create a reusable skill (personal or workspace-shared) with Go text/template instructions."
	updateSkillDescription = "Update a skill you created; omitted fields keep their current values."
	deleteSkillDescription = "Delete (soft-remove) a skill you created."
	setSkillPinDescription = "Pin or unpin a visible skill for quick access."
	renderSkillDescription = "Render a skill's template using your user profile and optional channel/agent context."
)

// getSkillTools returns the skill-management MCP tools when the in-process
// Skills backend is wired.
func (p *MattermostToolProvider) getSkillTools() []MCPTool {
	if p.pluginBackends.Skills == nil {
		return nil
	}
	return []MCPTool{
		mcpReadTool(p, "list_skills", listSkillsDescription, p.toolListSkills),
		mcpReadTool(p, "get_skill", getSkillDescription, p.toolGetSkill),
		mcpTool(p, "create_skill", createSkillDescription, p.toolCreateSkill),
		mcpTool(p, "update_skill", updateSkillDescription, p.toolUpdateSkill),
		mcpTool(p, "delete_skill", deleteSkillDescription, p.toolDeleteSkill),
		mcpTool(p, "set_skill_pin", setSkillPinDescription, p.toolSetSkillPin),
		mcpReadTool(p, "render_skill", renderSkillDescription, p.toolRenderSkill),
	}
}

func skillEntryFromModel(sk skills.Skill, pinned bool) format.SkillEntry {
	return format.SkillEntry{
		ID:          sk.ID,
		CreatorID:   sk.CreatorID,
		Name:        sk.Name,
		Description: sk.Description,
		Template:    sk.Template,
		IsShared:    sk.IsShared,
		Pinned:      pinned,
		CreatedAt:   sk.CreatedAt,
		UpdatedAt:   sk.UpdatedAt,
	}
}

func (p *MattermostToolProvider) toolListSkills(mcpContext *MCPToolContext, args ListSkillsArgs) (string, error) {
	if p.pluginBackends.Skills == nil {
		return "", fmt.Errorf("skills management is not available on this server")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	list, pins, err := p.pluginBackends.Skills.List(mcpContext.Ctx, userID)
	if err != nil {
		return "", fmt.Errorf("failed to list skills: %w", err)
	}

	pinnedSet := make(map[string]bool, len(pins))
	for _, id := range pins {
		pinnedSet[id] = true
	}

	query := strings.ToLower(strings.TrimSpace(args.Query))
	entries := make([]format.SkillEntry, 0, len(list))
	for _, sk := range list {
		if query != "" && !strings.Contains(strings.ToLower(sk.Name), query) && !strings.Contains(strings.ToLower(sk.Description), query) {
			continue
		}
		entries = append(entries, skillEntryFromModel(sk, pinnedSet[sk.ID]))
	}
	return format.SkillList(entries, userID), nil
}

func (p *MattermostToolProvider) toolGetSkill(mcpContext *MCPToolContext, args GetSkillArgs) (string, error) {
	if err := requireID("skill_id", args.SkillID); err != nil {
		return "", err
	}
	if p.pluginBackends.Skills == nil {
		return "", fmt.Errorf("skills management is not available on this server")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	sk, pinned, err := p.pluginBackends.Skills.Get(mcpContext.Ctx, userID, args.SkillID)
	if err != nil {
		return "", fmt.Errorf("failed to get skill: %w", err)
	}
	return format.SkillDetail(skillEntryFromModel(sk, pinned)), nil
}

func (p *MattermostToolProvider) toolCreateSkill(mcpContext *MCPToolContext, args CreateSkillArgs) (string, error) {
	if strings.TrimSpace(args.Name) == "" {
		return "", fmt.Errorf("name is required")
	}
	if strings.TrimSpace(args.Template) == "" {
		return "", fmt.Errorf("template is required")
	}
	if p.pluginBackends.Skills == nil {
		return "", fmt.Errorf("skills management is not available on this server")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	created, err := p.pluginBackends.Skills.Create(mcpContext.Ctx, userID, skills.CreateInput(args))
	if err != nil {
		return "", fmt.Errorf("failed to create skill: %w", err)
	}
	return fmt.Sprintf("Created skill %q (ID: %s).\n\n%s", created.Name, created.ID, format.SkillDetail(skillEntryFromModel(created, false))), nil
}

func (p *MattermostToolProvider) toolUpdateSkill(mcpContext *MCPToolContext, args UpdateSkillArgs) (string, error) {
	if err := requireID("skill_id", args.SkillID); err != nil {
		return "", err
	}
	if args.Name == nil && args.Description == nil && args.Template == nil && args.IsShared == nil {
		return "", fmt.Errorf("provide at least one of name, description, template, or is_shared to update")
	}
	if p.pluginBackends.Skills == nil {
		return "", fmt.Errorf("skills management is not available on this server")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	updated, err := p.pluginBackends.Skills.Patch(mcpContext.Ctx, userID, args.SkillID, skills.Patch{
		Name:        args.Name,
		Description: args.Description,
		Template:    args.Template,
		IsShared:    args.IsShared,
		UpdatedAt:   args.UpdatedAt,
	})
	if err != nil {
		return "", fmt.Errorf("failed to update skill: %w", err)
	}
	return fmt.Sprintf("Updated skill %q (ID: %s).", updated.Name, updated.ID), nil
}

func (p *MattermostToolProvider) toolDeleteSkill(mcpContext *MCPToolContext, args DeleteSkillArgs) (string, error) {
	if err := requireID("skill_id", args.SkillID); err != nil {
		return "", err
	}
	if p.pluginBackends.Skills == nil {
		return "", fmt.Errorf("skills management is not available on this server")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	if err := p.pluginBackends.Skills.Delete(mcpContext.Ctx, userID, args.SkillID); err != nil {
		return "", fmt.Errorf("failed to delete skill: %w", err)
	}
	return fmt.Sprintf("Deleted skill %s.", args.SkillID), nil
}

func (p *MattermostToolProvider) toolSetSkillPin(mcpContext *MCPToolContext, args SetSkillPinArgs) (string, error) {
	if err := requireID("skill_id", args.SkillID); err != nil {
		return "", err
	}
	if p.pluginBackends.Skills == nil {
		return "", fmt.Errorf("skills management is not available on this server")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	if err := p.pluginBackends.Skills.SetPin(mcpContext.Ctx, userID, args.SkillID, args.Pinned); err != nil {
		return "", fmt.Errorf("failed to update skill pin: %w", err)
	}
	if args.Pinned {
		return fmt.Sprintf("Pinned skill %s.", args.SkillID), nil
	}
	return fmt.Sprintf("Unpinned skill %s.", args.SkillID), nil
}

func (p *MattermostToolProvider) toolRenderSkill(mcpContext *MCPToolContext, args RenderSkillArgs) (string, error) {
	if err := requireID("skill_id", args.SkillID); err != nil {
		return "", err
	}
	if err := optionalID("channel_id", args.ChannelID); err != nil {
		return "", err
	}
	if err := optionalID("bot_id", args.BotID); err != nil {
		return "", err
	}
	if p.pluginBackends.Skills == nil {
		return "", fmt.Errorf("skills management is not available on this server")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	rendered, err := p.pluginBackends.Skills.Render(mcpContext.Ctx, userID, args.SkillID, args.ChannelID, args.BotID, "")
	if err != nil {
		return "", fmt.Errorf("failed to render skill: %w", err)
	}
	return rendered, nil
}
