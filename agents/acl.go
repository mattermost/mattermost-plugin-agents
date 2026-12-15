// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

// Package agents owns AI agent CRUD, version history, LLM service discovery,
// and agent access-control rules shared by REST handlers and in-process MCP.
package agents

import (
	"cmp"
	"context"
	"reflect"
	"slices"

	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

// ACL evaluates agent management, service-account, and usage permissions.
// It is the single source of truth shared across REST handlers and MCP tools.
type ACL struct {
	PluginAPI      *pluginapi.Client
	SettingsAccess func() config.SettingsAccess
	AccessChecker  *accesscontrol.Checker
}

func (a ACL) settingsAccessConfig() config.SettingsAccess {
	if a.SettingsAccess == nil {
		return config.SettingsAccess{}
	}
	return a.SettingsAccess()
}

// IsSystemAdmin reports whether userID holds PermissionManageSystem.
func (a ACL) IsSystemAdmin(userID string) bool {
	return a.PluginAPI != nil && userID != "" && a.PluginAPI.User.HasPermissionTo(userID, model.PermissionManageSystem)
}

// ResolveSettingsAccess returns userID's settings access level and whether it
// comes from being a system admin rather than from delegation lists.
func (a ACL) ResolveSettingsAccess(userID string) (config.SettingsAccessLevel, bool) {
	if userID == "" {
		return config.SettingsAccessNone, false
	}
	if a.IsSystemAdmin(userID) {
		return config.SettingsAccessWrite, true
	}
	return a.settingsAccessConfig().LevelFor(userID), false
}

// SettingsAccessLevel returns how much of the plugin configuration userID may reach.
func (a ACL) SettingsAccessLevel(userID string) config.SettingsAccessLevel {
	level, _ := a.ResolveSettingsAccess(userID)
	return level
}

// CanManageOthers reports whether userID may edit and delete any agent.
func (a ACL) CanManageOthers(userID string) bool {
	if userID == "" || a.PluginAPI == nil {
		return false
	}
	if a.PluginAPI.User.HasPermissionTo(userID, model.PermissionManageOthersAgent) {
		return true
	}
	return a.settingsAccessConfig().ManagesAllAgents(userID)
}

// CanManage reports whether userID may update or delete cfg.
func (a ACL) CanManage(cfg *llm.BotConfig, userID string) bool {
	if cfg == nil {
		return false
	}
	if cfg.IsAdmin(userID) {
		return true
	}
	if a.CanManageOthers(userID) {
		return true
	}
	if cfg.CreatorID == "" && a.IsSystemAdmin(userID) {
		return true
	}
	return false
}

// CanManageServiceAccounts reports whether userID may toggle service account
// auth or change access/MCP grants while it is enabled.
func (a ACL) CanManageServiceAccounts(userID string) bool {
	return a.SettingsAccessLevel(userID) == config.SettingsAccessWrite
}

// CanCreate reports whether userID may create new agents.
func (a ACL) CanCreate(userID string) bool {
	if a.PluginAPI == nil || userID == "" {
		return false
	}
	return a.PluginAPI.User.HasPermissionTo(userID, model.PermissionManageOwnAgent) ||
		a.PluginAPI.User.HasPermissionTo(userID, model.PermissionManageSystem)
}

// CanConfigureServices reports whether userID may list services or fetch models.
func (a ACL) CanConfigureServices(userID string) bool {
	if a.PluginAPI == nil || userID == "" {
		return false
	}
	if a.PluginAPI.User.HasPermissionTo(userID, model.PermissionManageOwnAgent) {
		return true
	}
	if a.CanManageOthers(userID) {
		return true
	}
	return a.PluginAPI.User.HasPermissionTo(userID, model.PermissionManageSystem)
}

// CanBypassServicePolicies reports whether userID bypasses service ABAC policies.
func (a ACL) CanBypassServicePolicies(userID string) bool {
	return a.IsSystemAdmin(userID)
}

// CanAccess reports whether userID may see cfg on list/get.
func (a ACL) CanAccess(ctx context.Context, cfg *llm.BotConfig, userID string) bool {
	if cfg == nil || a.PluginAPI == nil {
		return false
	}

	agentOK := false
	if cfg.IsAdmin(userID) {
		agentOK = true
	} else {
		legacy := func() error { return bots.UsageRestrictionsForUserConfig(a.PluginAPI, *cfg, userID) }
		agentOK = a.AccessChecker != nil && a.AccessChecker.CanUseAgent(ctx, userID, cfg, legacy) == nil
	}
	if !agentOK {
		return false
	}
	if a.CanBypassServicePolicies(userID) {
		return true
	}
	return a.AccessChecker != nil && a.AccessChecker.CanUseService(ctx, userID, cfg.ServiceID) == nil
}

// SanitizeForUser redacts manager-only fields when userID cannot manage cfg.
func (a ACL) SanitizeForUser(cfg *llm.BotConfig, userID string) *llm.BotConfig {
	if cfg == nil {
		return nil
	}
	return RedactUnmanageable(cfg, a.CanManage(cfg, userID))
}

// RedactUnmanageable drops fields only an agent's managers may read.
func RedactUnmanageable(cfg *llm.BotConfig, canManage bool) *llm.BotConfig {
	if canManage {
		return cfg
	}
	redacted := *cfg
	redacted.CustomInstructions = ""
	redacted.ScopedExtraChannelIDs = []string{}
	redacted.Skills.DescriptionOverrides = nil
	return &redacted
}

// ServiceAccountPolicyWriteNeedsAdmin reports whether mutating cfg's access
// policy requires CanManageServiceAccounts.
func ServiceAccountPolicyWriteNeedsAdmin(cfg *llm.BotConfig) bool {
	return cfg != nil && cfg.UseServiceAccountAuth
}

// ServiceAccountChangeNeedsAdmin reports whether moving stored to proposed
// requires CanManageServiceAccounts.
func ServiceAccountChangeNeedsAdmin(stored, proposed llm.BotConfig) bool {
	if !proposed.UseServiceAccountAuth {
		return false
	}
	if !stored.UseServiceAccountAuth {
		return true
	}
	clearManagerEditableFields(&stored)
	clearManagerEditableFields(&proposed)
	return !reflect.DeepEqual(stored, proposed)
}

func clearManagerEditableFields(cfg *llm.BotConfig) {
	cfg.Name = ""
	cfg.DisplayName = ""
	cfg.CustomInstructions = ""
	cfg.Model = ""
	cfg.ServiceID = ""
	cfg.EnableVision = false
	cfg.DisableTools = false
	cfg.EnabledNativeTools = nil
	cfg.MCPDynamicToolLoading = false
	cfg.ReasoningEnabled = false
	cfg.ReasoningEffort = ""
	cfg.ThinkingBudget = 0
	cfg.StructuredOutputEnabled = false //nolint:staticcheck // deprecated field is still persisted, so it must be normalized too
	cfg.MaxToolTurns = 0
	cfg.UseServiceAccountAuth = false
	cfg.Skills = llm.SkillsConfig{}

	cfg.ChannelIDs = sortedOrNil(cfg.ChannelIDs)
	cfg.UserIDs = sortedOrNil(cfg.UserIDs)
	cfg.TeamIDs = sortedOrNil(cfg.TeamIDs)
	cfg.AdminUserIDs = sortedOrNil(cfg.AdminUserIDs)
	cfg.EnabledMCPTools = sortedToolsOrNil(cfg.EnabledMCPTools)
	cfg.ScopedExtraChannelIDs = sortedOrNil(cfg.ScopedExtraChannelIDs)
}

func sortedOrNil(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	out := slices.Clone(s)
	slices.Sort(out)
	return out
}

func sortedToolsOrNil(s []llm.EnabledMCPTool) []llm.EnabledMCPTool {
	if len(s) == 0 {
		return nil
	}
	out := slices.Clone(s)
	slices.SortFunc(out, func(a, b llm.EnabledMCPTool) int {
		if c := cmp.Compare(a.ServerOrigin, b.ServerOrigin); c != 0 {
			return c
		}
		return cmp.Compare(a.ToolName, b.ToolName)
	})
	return out
}
