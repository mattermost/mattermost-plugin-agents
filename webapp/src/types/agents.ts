// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {ChannelAccessLevel, UserAccessLevel} from '@/components/system_console/bot';

// Mirrors llm.MaxCustomInstructionsRunes on the backend.
export const MaxCustomInstructionsRunes = 100000;

// Mirrors llm.DefaultMaxToolTurns on the backend.
export const DefaultMaxToolTurns = 30;

// Mirrors llm.MaxAllowedMaxToolTurns on the backend.
export const MaxAllowedMaxToolTurns = 250;

// Counts Unicode code points to match Go's utf8.RuneCountInString.
export const codePointLength = (s: string): number => Array.from(s).length;

// EnabledTool matches llm.EnabledMCPTool (persisted agents and config bots).
// Inner field names stay snake_case to match the backend's json:"server_origin"
// / json:"tool_name" tags; see .planning/phase-1/PLAN.md pitfall P2.
export type EnabledTool = {
    server_origin: string; // MCP server origin URL
    tool_name: string; // tool identifier on that server
}

// Mirrors llm.MaxSkillDescriptionRunes on the backend; also caps per-agent overrides.
export const MaxSkillDescriptionRunes = 1024;

// SkillsConfig matches llm.SkillsConfig. Shared skills are opt-in per agent;
// descriptionOverrides is keyed by skill ID.
export type SkillsConfig = {
    disabled: boolean;
    allowPersonal: boolean;

    // Server sends nil Go slices and maps as JSON null.
    enabledSharedIDs: string[] | null;
    descriptionOverrides: Record<string, string> | null;
}

// normalizeSkillsConfig fills in what older servers and snapshots omit.
export function normalizeSkillsConfig(skills?: Partial<SkillsConfig> | null): SkillsConfig {
    return {
        disabled: skills?.disabled ?? false,
        allowPersonal: skills?.allowPersonal ?? false,
        enabledSharedIDs: [...(skills?.enabledSharedIDs ?? [])],
        descriptionOverrides: {...(skills?.descriptionOverrides ?? {})},
    };
}

// Mirrors config.AgentInactiveReason on the backend.
export type AgentInactiveReason = 'invalid_config' | 'service_unavailable' | 'service_not_licensed' | 'agent_limit';

// UserAgent matches the JSON serialization of *llm.BotConfig from the backend.
// The backend API (GET /agents, GET /agents/:id, POST /agents, PUT /agents/:id)
// returns this shape.
//
// NOTE on `name`: the backend emits the agent's Mattermost username under the
// JSON key "name" (llm.BotConfig.Name). The CreateAgentRequest / UpdateAgentRequest
// DTOs accept the same value under the JSON key "username" — see the asymmetry
// called out in §2.5 of .planning/phase-2/PLAN.md. UI layers typically display
// this value prefixed with "@" as the agent's username.
//
// The admin/lifecycle fields (botUserID, creatorID, adminUserIDs, createAt,
// updateAt, deleteAt) are all `omitempty` on the backend; for config-defined
// bots (returned via /agents only if/when surfaced, and for migrated legacy
// bots with CreatorID == "") they may be absent from the response.
//
// MCP tool access is controlled by two independent fields:
// - autoEnableNewMCPTools=true: agent gets every MCP tool, including ones added later.
// - autoEnableNewMCPTools=false: agent gets only the tools listed in enabledMCPTools.
// - mcpDynamicToolLoading=false: agent uses the full MCP schema list instead of JIT loading.
export type UserAgent = {
    id: string;
    name: string;
    displayName: string;
    customInstructions: string;
    serviceID: string;
    model: string;
    enableVision: boolean;
    disableTools: boolean;
    channelAccessLevel: ChannelAccessLevel;

    // Server sends nil Go slices as JSON null.
    channelIDs: string[] | null;
    userAccessLevel: UserAccessLevel;
    userIDs: string[] | null;
    teamIDs: string[] | null;
    enabledNativeTools: string[] | null;
    enabledMCPTools: EnabledTool[] | null;
    autoEnableNewMCPTools: boolean;
    mcpDynamicToolLoading?: boolean;
    useServiceAccountAuth: boolean;
    scopedChannelMode?: boolean;
    scopedExtraChannelIDs?: string[] | null;

    // Set on the agent that leads a project channel.
    projectChannelID?: string;
    reasoningEnabled: boolean;
    reasoningEffort: string;
    thinkingBudget: number;
    maxToolTurns: number;

    // Absent or null from servers that predate skills.
    skills?: SkillsConfig | null;

    /**
     * @deprecated Structured output is configured per service
     * (LLMService.structuredOutputPolicy), not per agent. The backend still
     * returns this field for older clients; the UI ignores it.
     */
    structuredOutputEnabled?: boolean;

    // Only on GET /agents; absent when the agent is running.
    inactiveReason?: AgentInactiveReason;

    // Only on GET /agents: whether the current user may edit, export and delete the agent.
    canManage?: boolean;

    // Only on GET /agents: whether the current user may set the agent up by chatting with it.
    canSetUp?: boolean;

    // When the agent finished its auto-setup conversation; absent when it never did.
    setupCompletedAt?: number;

    // Admin / lifecycle metadata (omitempty on backend).
    botUserID?: string;
    creatorID?: string;
    adminUserIDs?: string[];
    createAt?: number;
    updateAt?: number;
    deleteAt?: number;
}

// CreateAgentRequest matches api.CreateAgentRequest in Go.
//
// Create is an explicit full-object request: the UI is the sole source of truth for
// create-time defaults, so clients send every field they want persisted. There are no
// hidden server-side defaults layered on top.
//
// MCP tool access is controlled by two independent fields:
//   - `autoEnableNewMCPTools: true`  = agent gets every MCP tool, including ones added later.
//   - `autoEnableNewMCPTools: false` = agent gets only the tools listed in `enabledMCPTools`.
//
// NOTE: this DTO still uses the JSON key "username" (json:"username" in
// api/api_agents.go) even though the response emits the same value as "name".
export type CreateAgentRequest = {
    displayName: string;
    username: string;
    serviceID: string;
    customInstructions?: string;
    channelAccessLevel?: number;
    channelIDs?: string[];
    userAccessLevel?: number;
    userIDs?: string[];
    teamIDs?: string[];
    adminUserIDs?: string[];
    enabledMCPTools?: EnabledTool[];
    autoEnableNewMCPTools: boolean;
    mcpDynamicToolLoading: boolean;

    // Required so payload builders can't silently drop it on full-replace PUT.
    useServiceAccountAuth: boolean;
    scopedChannelMode: boolean;
    scopedExtraChannelIDs: string[];
    model?: string;
    enableVision?: boolean;
    disableTools?: boolean;
    enabledNativeTools?: string[];
    reasoningEnabled?: boolean;
    reasoningEffort?: string;
    thinkingBudget?: number;
    maxToolTurns?: number;

    // Required so payload builders can't silently drop it on full-replace PUT.
    skills: SkillsConfig;
}

// UpdateAgentRequest matches api.UpdateAgentRequest in Go.
//
// Update is a full-object replacement, not a patch: every mutable field the caller wants
// to keep must be sent on every save. Fields omitted here are overwritten with their
// JSON zero values.
export type UpdateAgentRequest = {
    displayName: string;
    username?: string;
    serviceID: string;
    customInstructions?: string;
    channelAccessLevel?: number;
    channelIDs?: string[];
    userAccessLevel?: number;
    userIDs?: string[];
    teamIDs?: string[];
    adminUserIDs?: string[];
    enabledMCPTools?: EnabledTool[];
    autoEnableNewMCPTools: boolean;
    mcpDynamicToolLoading: boolean;
    useServiceAccountAuth: boolean;
    scopedChannelMode: boolean;
    scopedExtraChannelIDs: string[];
    model?: string;
    enableVision?: boolean;
    disableTools?: boolean;
    enabledNativeTools?: string[];
    reasoningEnabled?: boolean;
    reasoningEffort?: string;
    thinkingBudget?: number;
    maxToolTurns?: number;
    skills: SkillsConfig;
}

// ServiceInfo matches api.ServiceInfo in Go (safe subset, no secrets).
export type ServiceInfo = {
    id: string;
    name: string;
    type: string;
    defaultModel: string;
    outputTokenLimit: number;
    useResponsesAPI: boolean;
}

// Mirrors the Source column of the agent versions table on the backend.
export type AgentVersionSource = 'initial' | 'create' | 'update' | 'restore' | 'system' | 'self_setup';

// AgentVersionSummary is one entry of GET /agents/:id/versions (newest first).
// changedFields holds BotConfig JSON keys (e.g. "customInstructions"); names only.
export type AgentVersionSummary = {
    version: number;
    createdBy: string; // user ID, '' for system writes
    createAt: number;
    source: AgentVersionSource;
    restoredFromVersion: number;
    changedFields: string[] | null;
}

// AgentVersionList is one page of GET /agents/:id/versions. currentVersion is
// the agent's latest version on every page.
export type AgentVersionList = {
    currentVersion: number;
    versions: AgentVersionSummary[];
    hasMore: boolean;
}

// AgentVersionDetail is GET /agents/:id/versions/:version. config is the stored
// llm.BotConfig snapshot, so any field may be missing in older snapshots.
export type AgentVersionDetail = AgentVersionSummary & {
    config: Partial<UserAgent>;
}

export const AgentExportKind = 'mattermost-agent';
export const AgentExportSchemaVersion = 1;

// MCP tool reference inside an export document. Imports match it to a server
// on this instance by serverOrigin.
export type AgentExportMCPTool = {
    serverOrigin: string;
    toolName: string;
}

// The `agent` section of an export document: only configuration that means
// the same thing on every server.
export type AgentExportAgent = {
    name: string;
    displayName: string;
    customInstructions: string;
    disableTools: boolean;
    maxToolTurns: number;
    mcpDynamicToolLoading: boolean;
    autoEnableNewMCPTools: boolean;
    mcpTools: AgentExportMCPTool[];

    // Skill IDs only resolve on the exporting server; elsewhere they match no skill.
    skills: SkillsConfig;
}

export type AgentExportDocument = {
    kind: typeof AgentExportKind;
    schemaVersion: typeof AgentExportSchemaVersion;
    exportedAt: number;
    agentVersion: number;
    agent: AgentExportAgent;
}

export type ScopedChannelModeBlocker = 'service_account_off' | 'all_tools_enabled' | 'license' | 'channel_tool_calling_off' | 'server_unsupported';

export type ScopedTeamClosedReason = 'archived' | 'invite_only' | 'group_constrained' | 'domain_restricted' | 'policy_enforced' | 'other';

export type ScopedOpenTeamGrantOff = 'compliance_mode' | 'users_cannot_join_teams' | 'unknown';

export type ScopedAccessTeam = {
    id: string;
    displayName: string;
}

export type ScopedExtraChannelStatus = 'readable' | 'missing' | 'archived' | 'restricted' | 'unsupported_type';

export type ScopedToolRemoval = 'not_named' | 'plugin_server' | 'write_tool' | 'needs_wider_access' | 'no_service_account' | 'unavailable' | 'not_opted_in' | 'builtin';

// What an agent's scoped channel runs can access, as the server computes it.
export type ScopedAccessReport = {
    configured: boolean;
    active: boolean;
    blockers: ScopedChannelModeBlocker[];
    channels: {
        triggeringTeamPublicChannels: boolean;
        openTeams: {
            enabled: boolean;
            disabledReason?: ScopedOpenTeamGrantOff;
            openCount: number;
            closedCount: number;
            open: ScopedAccessTeam[];
            closed: Array<ScopedAccessTeam & {reasons: ScopedTeamClosedReason[]}>;
        };
        extraChannels: Array<{
            id: string;
            displayName?: string;
            teamName?: string;
            type?: string;
            status: ScopedExtraChannelStatus;
        }>;
    };
    tools: Array<{
        serverOrigin: string;
        serverName?: string;
        serverKind: 'remote' | 'embedded' | 'plugin' | 'builtin';
        name: string;
        offered: boolean;
        reason?: ScopedToolRemoval;
    }>;
}
