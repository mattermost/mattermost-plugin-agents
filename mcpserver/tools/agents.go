// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/agents"
	"github.com/mattermost/mattermost-plugin-agents/v2/format"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/model"
)

const (
	aiBotsAPIPath             = "/plugins/mattermost-ai/ai_bots"
	defaultAgentVersionsLimit = 50
	maxAgentVersionsLimit     = 200
	listAgentsDescription     = "List available AI agents with their IDs, bot user IDs, usernames, status, and management permissions."
	getAgentDescription       = "Get the configuration of an AI agent by ID. Manager-only fields such as custom instructions are omitted if you cannot manage the agent."
	createAgentDescription    = "Create a new AI agent backed by a configured LLM service and a new Mattermost bot account."
	updateAgentDescription    = "Update an existing AI agent by ID, modifying only the fields you supply and recording a new version."
	deleteAgentDescription    = "Delete an AI agent by ID and deactivate its Mattermost bot account."
	listAIServicesDescription = "List configured LLM services available for agents, including IDs, types, default models, and token limits (no secrets)."
	listServiceModelsDesc     = "List models supported by a configured LLM service."
	listAgentVersionsDesc     = "List version history for an AI agent you manage, newest first."
	getAgentVersionDesc       = "Inspect a specific historical version snapshot of an AI agent you manage."
	restoreAgentVersionDesc   = "Restore an AI agent to a previous version snapshot, saving the restored configuration as a new latest version."
	deleteAgentVersionsDesc   = "Permanently delete specific historical versions or all previous versions of an AI agent. The current live version is never deleted."
)

// AIBotInfo mirrors the api.AIBotInfo type for the legacy /ai_bots fallback.
type AIBotInfo struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Username    string `json:"username"`
}

// AIBotsResponse mirrors the api.AIBotsResponse type.
type AIBotsResponse struct {
	Bots []AIBotInfo `json:"bots"`
}

// ListAgentsArgs represents arguments for the list_agents tool.
type ListAgentsArgs struct{}

// GetAgentArgs represents arguments for the get_agent tool.
type GetAgentArgs struct {
	AgentID string `json:"agent_id" resolve:"agent" jsonschema:"Agent ID,minLength=26,maxLength=26"`
}

// CreateAgentArgs represents arguments for the create_agent tool.
type CreateAgentArgs struct {
	Username              string   `json:"username" jsonschema:"Bot username (lowercase letters, numbers, dots, hyphens, underscores; must start with a letter),minLength=1,maxLength=64"`
	DisplayName           string   `json:"display_name" jsonschema:"Display name for the agent,minLength=1,maxLength=128"`
	ServiceID             string   `json:"service_id" resolve:"service" jsonschema:"ID of the configured LLM service,minLength=1"`
	Model                 string   `json:"model,omitempty" jsonschema:"Optional model override; defaults to the service default"`
	CustomInstructions    string   `json:"custom_instructions,omitempty" jsonschema:"System instructions guiding the agent's behavior"`
	ChannelAccessLevel    int      `json:"channel_access_level,omitempty" jsonschema:"Channel access policy: 0=all, 1=allowlist, 2=blocklist, 3=none"`
	ChannelIDs            []string `json:"channel_ids,omitempty" resolve:"channel" jsonschema:"Channel IDs for allowlist or blocklist access"`
	UserAccessLevel       int      `json:"user_access_level,omitempty" jsonschema:"User access policy: 0=all, 1=allowlist, 2=blocklist, 3=none, 4=attribute-based"`
	UserIDs               []string `json:"user_ids,omitempty" resolve:"user" jsonschema:"User IDs for allowlist or blocklist access"`
	TeamIDs               []string `json:"team_ids,omitempty" resolve:"team" jsonschema:"Team IDs for allowlist or blocklist access"`
	AdminUserIDs          []string `json:"admin_user_ids,omitempty" resolve:"user" jsonschema:"Additional user IDs allowed to manage this agent"`
	AutoEnableNewMCPTools bool     `json:"auto_enable_new_mcp_tools,omitempty" jsonschema:"Grant access to all current and future MCP tools"`
	MCPDynamicToolLoading *bool    `json:"mcp_dynamic_tool_loading,omitempty" jsonschema:"Load MCP tools on demand via search_tools (defaults to true)"`
	EnableVision          bool     `json:"enable_vision,omitempty" jsonschema:"Allow the agent to inspect attached images"`
	DisableTools          bool     `json:"disable_tools,omitempty" jsonschema:"Disable all tool calling for this agent"`
	ReasoningEnabled      bool     `json:"reasoning_enabled,omitempty" jsonschema:"Enable model reasoning/thinking when supported"`
	ReasoningEffort       string   `json:"reasoning_effort,omitempty" jsonschema:"Reasoning effort level (e.g. low, medium, high)"`
	ThinkingBudget        int      `json:"thinking_budget,omitempty" jsonschema:"Token budget for model thinking (Gemini/Vertex)"`
	MaxToolTurns          int      `json:"max_tool_turns,omitempty" jsonschema:"Maximum tool-call rounds per turn (0 uses server default)"`
}

// UpdateAgentArgs represents partial-update arguments for the update_agent tool.
type UpdateAgentArgs struct {
	AgentID               string    `json:"agent_id" resolve:"agent" jsonschema:"Agent ID,minLength=26,maxLength=26"`
	Username              *string   `json:"username,omitempty" jsonschema:"New bot username"`
	DisplayName           *string   `json:"display_name,omitempty" jsonschema:"New display name"`
	ServiceID             *string   `json:"service_id,omitempty" resolve:"service" jsonschema:"New LLM service ID"`
	Model                 *string   `json:"model,omitempty" jsonschema:"New model override (empty string clears override)"`
	CustomInstructions    *string   `json:"custom_instructions,omitempty" jsonschema:"New custom instructions"`
	ChannelAccessLevel    *int      `json:"channel_access_level,omitempty" jsonschema:"Channel access policy: 0=all, 1=allowlist, 2=blocklist, 3=none"`
	ChannelIDs            *[]string `json:"channel_ids,omitempty" resolve:"channel" jsonschema:"Replacement channel IDs for allowlist or blocklist"`
	UserAccessLevel       *int      `json:"user_access_level,omitempty" jsonschema:"User access policy: 0=all, 1=allowlist, 2=blocklist, 3=none, 4=attribute-based"`
	UserIDs               *[]string `json:"user_ids,omitempty" resolve:"user" jsonschema:"Replacement user IDs for allowlist or blocklist"`
	TeamIDs               *[]string `json:"team_ids,omitempty" resolve:"team" jsonschema:"Replacement team IDs for allowlist or blocklist"`
	AdminUserIDs          *[]string `json:"admin_user_ids,omitempty" resolve:"user" jsonschema:"Replacement agent manager user IDs"`
	AutoEnableNewMCPTools *bool     `json:"auto_enable_new_mcp_tools,omitempty" jsonschema:"Grant access to all current and future MCP tools"`
	MCPDynamicToolLoading *bool     `json:"mcp_dynamic_tool_loading,omitempty" jsonschema:"Load MCP tools on demand via search_tools"`
	EnableVision          *bool     `json:"enable_vision,omitempty" jsonschema:"Allow the agent to inspect attached images"`
	DisableTools          *bool     `json:"disable_tools,omitempty" jsonschema:"Disable all tool calling for this agent"`
	ReasoningEnabled      *bool     `json:"reasoning_enabled,omitempty" jsonschema:"Enable model reasoning/thinking when supported"`
	ReasoningEffort       *string   `json:"reasoning_effort,omitempty" jsonschema:"Reasoning effort level (e.g. low, medium, high)"`
	ThinkingBudget        *int      `json:"thinking_budget,omitempty" jsonschema:"Token budget for model thinking (Gemini/Vertex)"`
	MaxToolTurns          *int      `json:"max_tool_turns,omitempty" jsonschema:"Maximum tool-call rounds per turn (0 uses server default)"`
}

// DeleteAgentArgs represents arguments for the delete_agent tool.
type DeleteAgentArgs struct {
	AgentID string `json:"agent_id" resolve:"agent" jsonschema:"Agent ID,minLength=26,maxLength=26"`
}

// ListAIServicesArgs represents arguments for the list_ai_services tool.
type ListAIServicesArgs struct{}

// ListServiceModelsArgs represents arguments for the list_service_models tool.
type ListServiceModelsArgs struct {
	ServiceID string `json:"service_id" resolve:"service" jsonschema:"LLM service ID,minLength=1"`
}

// ListAgentVersionsArgs represents arguments for the list_agent_versions tool.
type ListAgentVersionsArgs struct {
	AgentID string `json:"agent_id" resolve:"agent" jsonschema:"Agent ID,minLength=26,maxLength=26"`
	Before  int    `json:"before,omitempty" jsonschema:"Return versions strictly older than this version number,minimum=1"`
	Limit   int    `json:"limit,omitempty" jsonschema:"Maximum versions to return (default 50, max 200),minimum=1,maximum=200"`
}

// GetAgentVersionArgs represents arguments for the get_agent_version tool.
type GetAgentVersionArgs struct {
	AgentID string `json:"agent_id" resolve:"agent" jsonschema:"Agent ID,minLength=26,maxLength=26"`
	Version int    `json:"version" jsonschema:"Positive version number to inspect,minimum=1"`
}

// RestoreAgentVersionArgs represents arguments for the restore_agent_version tool.
type RestoreAgentVersionArgs struct {
	AgentID string `json:"agent_id" resolve:"agent" jsonschema:"Agent ID,minLength=26,maxLength=26"`
	Version int    `json:"version" jsonschema:"Positive version number to restore,minimum=1"`
}

// DeleteAgentVersionsArgs represents arguments for the delete_agent_versions tool.
type DeleteAgentVersionsArgs struct {
	AgentID  string `json:"agent_id" resolve:"agent" jsonschema:"Agent ID,minLength=26,maxLength=26"`
	Versions []int  `json:"versions,omitempty" jsonschema:"Specific historical version numbers to delete (mutually exclusive with all)"`
	All      bool   `json:"all,omitempty" jsonschema:"Delete every version except the current one (mutually exclusive with versions)"`
}

// getAgentTools returns agent management, provider discovery, and versioning tools.
// When the in-process Agents backend is not wired (e.g. standalone dev binary),
// only the legacy list_agents tool is registered.
func (p *MattermostToolProvider) getAgentTools() []MCPTool {
	if p.pluginBackends.Agents == nil {
		return []MCPTool{
			mcpReadTool(p, "list_agents", listAgentsDescription, p.toolListAgents),
		}
	}
	return []MCPTool{
		mcpReadTool(p, "list_agents", listAgentsDescription, p.toolListAgents),
		mcpReadTool(p, "get_agent", getAgentDescription, p.toolGetAgent),
		mcpTool(p, "create_agent", createAgentDescription, p.toolCreateAgent),
		mcpTool(p, "update_agent", updateAgentDescription, p.toolUpdateAgent),
		mcpTool(p, "delete_agent", deleteAgentDescription, p.toolDeleteAgent),
		mcpReadTool(p, "list_ai_services", listAIServicesDescription, p.toolListAIServices),
		mcpReadTool(p, "list_service_models", listServiceModelsDesc, p.toolListServiceModels),
		mcpReadTool(p, "list_agent_versions", listAgentVersionsDesc, p.toolListAgentVersions),
		mcpReadTool(p, "get_agent_version", getAgentVersionDesc, p.toolGetAgentVersion),
		mcpTool(p, "restore_agent_version", restoreAgentVersionDesc, p.toolRestoreAgentVersion),
		mcpTool(p, "delete_agent_versions", deleteAgentVersionsDesc, p.toolDeleteAgentVersions),
	}
}

func botConfigToFormatEntry(cfg *llm.BotConfig) format.AgentDetailEntry {
	if cfg == nil {
		return format.AgentDetailEntry{}
	}
	return format.AgentDetailEntry{
		ID:                    cfg.ID,
		BotUserID:             cfg.BotUserID,
		CreatorID:             cfg.CreatorID,
		DisplayName:           cfg.DisplayName,
		Username:              cfg.Name,
		ServiceID:             cfg.ServiceID,
		Model:                 cfg.Model,
		CustomInstructions:    cfg.CustomInstructions,
		ChannelAccessLevel:    int(cfg.ChannelAccessLevel),
		ChannelIDs:            cfg.ChannelIDs,
		UserAccessLevel:       int(cfg.UserAccessLevel),
		UserIDs:               cfg.UserIDs,
		TeamIDs:               cfg.TeamIDs,
		AdminUserIDs:          cfg.AdminUserIDs,
		AutoEnableNewMCPTools: cfg.AutoEnableNewMCPTools,
		MCPDynamicToolLoading: cfg.MCPDynamicToolLoading,
		UseServiceAccountAuth: cfg.UseServiceAccountAuth,
		ScopedChannelMode:     cfg.ScopedChannelMode,
		ScopedExtraChannelIDs: cfg.ScopedExtraChannelIDs,
		EnableVision:          cfg.EnableVision,
		DisableTools:          cfg.DisableTools,
		ReasoningEnabled:      cfg.ReasoningEnabled,
		ReasoningEffort:       cfg.ReasoningEffort,
		ThinkingBudget:        cfg.ThinkingBudget,
		MaxToolTurns:          cfg.MaxToolTurns,
		CreateAt:              cfg.CreateAt,
		UpdateAt:              cfg.UpdateAt,
	}
}

// toolListAgents fetches available agents via PluginBackends.Agents when wired,
// falling back to the legacy /ai_bots endpoint otherwise.
func (p *MattermostToolProvider) toolListAgents(mcpContext *MCPToolContext, _ ListAgentsArgs) (string, error) {
	if p.pluginBackends.Agents != nil {
		userID, err := p.resolveUserID(mcpContext)
		if err != nil {
			return "", err
		}
		items, err := p.pluginBackends.Agents.ListAgents(mcpContext.Ctx, userID)
		if err != nil {
			return "", fmt.Errorf("failed to list agents: %w", err)
		}
		if len(items) == 0 {
			return "No agents are currently configured.", nil
		}
		entries := make([]format.AgentListEntry, 0, len(items))
		for _, item := range items {
			if item.BotConfig == nil {
				continue
			}
			entries = append(entries, format.AgentListEntry{
				ID:             item.ID,
				BotUserID:      item.BotUserID,
				DisplayName:    item.DisplayName,
				Username:       item.Name,
				InactiveReason: string(item.InactiveReason),
				StatusUnknown:  item.StatusUnknown,
				CanManage:      item.CanManage,
			})
		}
		return format.DetailedAgentList(entries, mcpContext.BotUserID), nil
	}

	bots, err := p.fetchAIBots(mcpContext.Client)
	if err != nil {
		return "", fmt.Errorf("failed to fetch agents: %w", err)
	}

	if len(bots) == 0 {
		return "No agents are currently configured.", nil
	}

	infos := make([]format.AgentInfo, len(bots))
	for i := range bots {
		infos[i] = format.AgentInfo{
			ID:          bots[i].ID,
			DisplayName: bots[i].DisplayName,
			Username:    bots[i].Username,
		}
	}
	return format.AgentList(infos, mcpContext.BotUserID), nil
}

func (p *MattermostToolProvider) toolGetAgent(mcpContext *MCPToolContext, args GetAgentArgs) (string, error) {
	if err := requireID("agent_id", args.AgentID); err != nil {
		return "", err
	}
	if p.pluginBackends.Agents == nil {
		return "", fmt.Errorf("agent management is not available")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}
	cfg, err := p.pluginBackends.Agents.GetAgent(mcpContext.Ctx, userID, args.AgentID)
	if err != nil {
		return "", fmt.Errorf("failed to get agent: %w", err)
	}
	return format.AgentDetail(botConfigToFormatEntry(cfg)), nil
}

func (p *MattermostToolProvider) toolCreateAgent(mcpContext *MCPToolContext, args CreateAgentArgs) (string, error) {
	if strings.TrimSpace(args.Username) == "" {
		return "", fmt.Errorf("username is required")
	}
	if strings.TrimSpace(args.DisplayName) == "" {
		return "", fmt.Errorf("display_name is required")
	}
	if strings.TrimSpace(args.ServiceID) == "" {
		return "", fmt.Errorf("service_id is required")
	}
	if err := optionalIDs("channel_ids", args.ChannelIDs); err != nil {
		return "", err
	}
	if err := optionalIDs("user_ids", args.UserIDs); err != nil {
		return "", err
	}
	if err := optionalIDs("team_ids", args.TeamIDs); err != nil {
		return "", err
	}
	if err := optionalIDs("admin_user_ids", args.AdminUserIDs); err != nil {
		return "", err
	}
	if p.pluginBackends.Agents == nil {
		return "", fmt.Errorf("agent management is not available")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	dynamicLoading := true
	if args.MCPDynamicToolLoading != nil {
		dynamicLoading = *args.MCPDynamicToolLoading
	}
	created, err := p.pluginBackends.Agents.CreateAgent(mcpContext.Ctx, userID, agents.CreateInput{
		Username:              args.Username,
		DisplayName:           args.DisplayName,
		ServiceID:             args.ServiceID,
		Model:                 args.Model,
		CustomInstructions:    args.CustomInstructions,
		ChannelAccessLevel:    args.ChannelAccessLevel,
		ChannelIDs:            args.ChannelIDs,
		UserAccessLevel:       args.UserAccessLevel,
		UserIDs:               args.UserIDs,
		TeamIDs:               args.TeamIDs,
		AdminUserIDs:          args.AdminUserIDs,
		AutoEnableNewMCPTools: args.AutoEnableNewMCPTools,
		MCPDynamicToolLoading: dynamicLoading,
		EnableVision:          args.EnableVision,
		DisableTools:          args.DisableTools,
		ReasoningEnabled:      args.ReasoningEnabled,
		ReasoningEffort:       args.ReasoningEffort,
		ThinkingBudget:        args.ThinkingBudget,
		MaxToolTurns:          args.MaxToolTurns,
	})
	if err != nil {
		return "", fmt.Errorf("failed to create agent: %w", err)
	}
	return "Created agent successfully.\n\n" + format.AgentDetail(botConfigToFormatEntry(created)), nil
}

func (p *MattermostToolProvider) toolUpdateAgent(mcpContext *MCPToolContext, args UpdateAgentArgs) (string, error) {
	if err := requireID("agent_id", args.AgentID); err != nil {
		return "", err
	}
	if args.ChannelIDs != nil {
		if err := optionalIDs("channel_ids", *args.ChannelIDs); err != nil {
			return "", err
		}
	}
	if args.UserIDs != nil {
		if err := optionalIDs("user_ids", *args.UserIDs); err != nil {
			return "", err
		}
	}
	if args.TeamIDs != nil {
		if err := optionalIDs("team_ids", *args.TeamIDs); err != nil {
			return "", err
		}
	}
	if args.AdminUserIDs != nil {
		if err := optionalIDs("admin_user_ids", *args.AdminUserIDs); err != nil {
			return "", err
		}
	}
	if p.pluginBackends.Agents == nil {
		return "", fmt.Errorf("agent management is not available")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	updated, err := p.pluginBackends.Agents.PatchAgent(mcpContext.Ctx, userID, args.AgentID, agents.Patch{
		Username:              args.Username,
		DisplayName:           args.DisplayName,
		ServiceID:             args.ServiceID,
		Model:                 args.Model,
		CustomInstructions:    args.CustomInstructions,
		ChannelAccessLevel:    args.ChannelAccessLevel,
		ChannelIDs:            args.ChannelIDs,
		UserAccessLevel:       args.UserAccessLevel,
		UserIDs:               args.UserIDs,
		TeamIDs:               args.TeamIDs,
		AdminUserIDs:          args.AdminUserIDs,
		AutoEnableNewMCPTools: args.AutoEnableNewMCPTools,
		MCPDynamicToolLoading: args.MCPDynamicToolLoading,
		EnableVision:          args.EnableVision,
		DisableTools:          args.DisableTools,
		ReasoningEnabled:      args.ReasoningEnabled,
		ReasoningEffort:       args.ReasoningEffort,
		ThinkingBudget:        args.ThinkingBudget,
		MaxToolTurns:          args.MaxToolTurns,
	})
	if err != nil {
		return "", fmt.Errorf("failed to update agent: %w", err)
	}
	return "Updated agent successfully.\n\n" + format.AgentDetail(botConfigToFormatEntry(updated)), nil
}

func (p *MattermostToolProvider) toolDeleteAgent(mcpContext *MCPToolContext, args DeleteAgentArgs) (string, error) {
	if err := requireID("agent_id", args.AgentID); err != nil {
		return "", err
	}
	if p.pluginBackends.Agents == nil {
		return "", fmt.Errorf("agent management service is not available")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}
	if err := p.pluginBackends.Agents.DeleteAgent(mcpContext.Ctx, userID, args.AgentID); err != nil {
		return "", fmt.Errorf("failed to delete agent: %w", err)
	}
	return fmt.Sprintf("Deleted agent %s and deactivated its bot account.", args.AgentID), nil
}

func (p *MattermostToolProvider) toolListAIServices(mcpContext *MCPToolContext, _ ListAIServicesArgs) (string, error) {
	if p.pluginBackends.Agents == nil {
		return "", fmt.Errorf("agent management service is not available")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}
	services, err := p.pluginBackends.Agents.ListProviders(mcpContext.Ctx, userID)
	if err != nil {
		return "", fmt.Errorf("failed to list AI services: %w", err)
	}
	entries := make([]format.ServiceEntry, len(services))
	for i, s := range services {
		entries[i] = format.ServiceEntry{
			ID:               s.ID,
			Name:             s.Name,
			Type:             s.Type,
			DefaultModel:     s.DefaultModel,
			OutputTokenLimit: s.OutputTokenLimit,
			UseResponsesAPI:  s.UseResponsesAPI,
		}
	}
	return format.ServiceList(entries), nil
}

func (p *MattermostToolProvider) toolListServiceModels(mcpContext *MCPToolContext, args ListServiceModelsArgs) (string, error) {
	if strings.TrimSpace(args.ServiceID) == "" {
		return "", fmt.Errorf("service_id is required")
	}
	if p.pluginBackends.Agents == nil {
		return "", fmt.Errorf("agent management service is not available")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}
	models, err := p.pluginBackends.Agents.ListProviderModels(mcpContext.Ctx, userID, args.ServiceID)
	if err != nil {
		return "", fmt.Errorf("failed to list service models: %w", err)
	}
	entries := make([]format.ModelEntry, len(models))
	for i, m := range models {
		entries[i] = format.ModelEntry{
			ID:               m.ID,
			DisplayName:      m.DisplayName,
			InputTokenLimit:  m.InputTokenLimit,
			OutputTokenLimit: m.OutputTokenLimit,
			ContextLength:    m.ContextLength,
		}
	}
	return format.ModelList(args.ServiceID, entries), nil
}

func (p *MattermostToolProvider) toolListAgentVersions(mcpContext *MCPToolContext, args ListAgentVersionsArgs) (string, error) {
	if err := requireID("agent_id", args.AgentID); err != nil {
		return "", err
	}
	if args.Before < 0 || args.Before > 2147483647 {
		return "", fmt.Errorf("before must be between 0 and 2147483647")
	}
	limit := args.Limit
	if limit <= 0 {
		limit = defaultAgentVersionsLimit
	} else if limit > maxAgentVersionsLimit {
		limit = maxAgentVersionsLimit
	}
	if p.pluginBackends.Agents == nil {
		return "", fmt.Errorf("agent management service is not available")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}
	page, err := p.pluginBackends.Agents.ListVersions(mcpContext.Ctx, userID, args.AgentID, args.Before, limit)
	if err != nil {
		return "", fmt.Errorf("failed to list agent versions: %w", err)
	}
	entries := make([]format.AgentVersionEntry, len(page.Versions))
	for i, v := range page.Versions {
		entries[i] = format.AgentVersionEntry{
			Version:             v.Version,
			CreatedBy:           v.CreatedBy,
			CreateAt:            v.CreateAt,
			Source:              string(v.Source),
			RestoredFromVersion: v.RestoredFromVersion,
			ChangedFields:       v.ChangedFields,
		}
	}
	return format.AgentVersionList(args.AgentID, page.CurrentVersion, entries, page.HasMore), nil
}

func (p *MattermostToolProvider) toolGetAgentVersion(mcpContext *MCPToolContext, args GetAgentVersionArgs) (string, error) {
	if err := requireID("agent_id", args.AgentID); err != nil {
		return "", err
	}
	if args.Version < 1 {
		return "", fmt.Errorf("version must be a positive integer")
	}
	if p.pluginBackends.Agents == nil {
		return "", fmt.Errorf("agent management service is not available")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}
	detail, err := p.pluginBackends.Agents.GetVersion(mcpContext.Ctx, userID, args.AgentID, args.Version)
	if err != nil {
		return "", fmt.Errorf("failed to get agent version: %w", err)
	}
	return format.AgentVersionDetail(format.AgentVersionDetailEntry{
		AgentID:             args.AgentID,
		Version:             detail.Version,
		CreatedBy:           detail.CreatedBy,
		CreateAt:            detail.CreateAt,
		Source:              string(detail.Source),
		RestoredFromVersion: detail.RestoredFromVersion,
		ChangedFields:       detail.ChangedFields,
		Config:              botConfigToFormatEntry(&detail.Config),
	}), nil
}

func (p *MattermostToolProvider) toolRestoreAgentVersion(mcpContext *MCPToolContext, args RestoreAgentVersionArgs) (string, error) {
	if err := requireID("agent_id", args.AgentID); err != nil {
		return "", err
	}
	if args.Version < 1 {
		return "", fmt.Errorf("version must be a positive integer")
	}
	if p.pluginBackends.Agents == nil {
		return "", fmt.Errorf("agent management service is not available")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}
	restored, err := p.pluginBackends.Agents.RestoreVersion(mcpContext.Ctx, userID, args.AgentID, args.Version)
	if err != nil {
		return "", fmt.Errorf("failed to restore agent version: %w", err)
	}
	return fmt.Sprintf("Restored agent %s from version v%d.\n\n%s", args.AgentID, args.Version, format.AgentDetail(botConfigToFormatEntry(restored))), nil
}

func (p *MattermostToolProvider) toolDeleteAgentVersions(mcpContext *MCPToolContext, args DeleteAgentVersionsArgs) (string, error) {
	if err := requireID("agent_id", args.AgentID); err != nil {
		return "", err
	}
	if args.All && len(args.Versions) > 0 {
		return "", fmt.Errorf("specify either versions or all, not both")
	}
	if !args.All && len(args.Versions) == 0 {
		return "", fmt.Errorf("specify at least one version to delete, or set all to true")
	}
	for _, v := range args.Versions {
		if v < 1 {
			return "", fmt.Errorf("invalid version %d: must be a positive integer", v)
		}
	}
	if p.pluginBackends.Agents == nil {
		return "", fmt.Errorf("agent management service is not available")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}
	deleted, err := p.pluginBackends.Agents.DeleteVersions(mcpContext.Ctx, userID, args.AgentID, args.Versions, args.All)
	if err != nil {
		return "", fmt.Errorf("failed to delete agent versions: %w", err)
	}
	return fmt.Sprintf("Deleted %d historical version(s) of agent %s.", deleted, args.AgentID), nil
}

// fetchAIBots calls the plugin's /ai_bots endpoint using the authenticated Client4.
// The Mattermost server authenticates the Bearer token and sets Mattermost-User-Id,
// which satisfies the plugin's MattermostAuthorizationRequired middleware.
func (p *MattermostToolProvider) fetchAIBots(client *model.Client4) ([]AIBotInfo, error) {
	url := p.mmServerURL + aiBotsAPIPath

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set(model.HeaderAuth, model.HeaderBearer+" "+client.AuthToken)

	resp, err := client.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to reach AI plugin: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("AI plugin returned status %d", resp.StatusCode)
	}

	var botsResp AIBotsResponse
	if err := json.NewDecoder(resp.Body).Decode(&botsResp); err != nil {
		return nil, fmt.Errorf("failed to decode bots response: %w", err)
	}

	return botsResp.Bots, nil
}
