// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/agentsetup"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func withoutNativeTools(env *setupTestEnv) {
	env.agentStore.agents[setupAgentID].EnabledNativeTools = nil
}

func unlicensed(env *setupTestEnv) {
	overrideLicenseMocks(env.mockAPI, nil)
}

func TestUpdateMyConfig(t *testing.T) {
	newMCPTool := map[string]string{"server_origin": "https://mcp.example.com", "tool_name": "create"}
	tests := []struct {
		name        string
		prepare     func(env *setupTestEnv)
		llmCtx      func() *llm.Context
		args        map[string]any
		wantErr     string
		wantChanged []string
		checkAgent  func(t *testing.T, agent *llm.BotConfig)
	}{
		{
			name: "turns on web search", prepare: withoutNativeTools,
			args: map[string]any{"native_tools": []string{"web_search"}}, wantChanged: []string{"enabledNativeTools"},
			checkAgent: func(t *testing.T, agent *llm.BotConfig) {
				assert.Equal(t, []string{"web_search"}, agent.EnabledNativeTools)
			},
		},
		{
			name: "web search without the license", prepare: func(env *setupTestEnv) { withoutNativeTools(env); unlicensed(env) },
			args: map[string]any{"native_tools": []string{"web_search"}}, wantErr: "license",
		},
		{
			name: "keeps web search the agent already has when the license lapsed", prepare: unlicensed,
			args: map[string]any{"native_tools": []string{"web_search", "code_interpreter"}}, wantChanged: []string{"enabledNativeTools"},
		},
		{
			name: "a tool the provider does not support", args: map[string]any{"native_tools": []string{"web_search", "web_fetch"}},
			wantErr: "does not support",
		},
		{
			name: "a provider without native tools",
			prepare: func(env *setupTestEnv) {
				withoutNativeTools(env)
				env.agentStore.agents[setupAgentID].ServiceID = "svc-north"
			},
			args: map[string]any{"native_tools": []string{"web_search"}}, wantErr: "does not support",
		},
		{
			name: "an OpenAI-compatible service without the Responses API",
			prepare: func(env *setupTestEnv) {
				withoutNativeTools(env)
				env.agentStore.agents[setupAgentID].ServiceID = "svc-compat"
			},
			args: map[string]any{"native_tools": []string{"web_search"}}, wantErr: "does not support",
		},
		{
			name: "an OpenAI-compatible service with the Responses API",
			prepare: func(env *setupTestEnv) {
				withoutNativeTools(env)
				env.agentStore.agents[setupAgentID].ServiceID = "svc-compat-responses"
			},
			args: map[string]any{"native_tools": []string{"web_search"}}, wantChanged: []string{"enabledNativeTools"},
		},
		{
			name: "moving to a service that cannot run the agent's native tools",
			args: map[string]any{"service_id": "svc-north"}, wantErr: "does not support",
		},
		{
			name: "moving to a service and dropping its native tools together",
			args: map[string]any{"service_id": "svc-north", "native_tools": []string{}}, wantChanged: []string{"serviceID", "enabledNativeTools"},
			checkAgent: func(t *testing.T, agent *llm.BotConfig) {
				assert.Equal(t, "svc-north", agent.ServiceID)
				assert.Empty(t, agent.EnabledNativeTools)
			},
		},
		{
			name: "other settings of an agent on a service the license no longer covers",
			prepare: func(env *setupTestEnv) {
				withoutNativeTools(env)
				unlicensed(env)
				env.agentStore.agents[setupAgentID].ServiceID = "svc-north"
				env.agentStore.agents[setupAgentID].EnableVision = false
			},
			args: map[string]any{"vision": true}, wantChanged: []string{"enableVision"},
		},
		{
			name: "a service the license does not cover", prepare: func(env *setupTestEnv) { withoutNativeTools(env); unlicensed(env) },
			args: map[string]any{"service_id": "svc-north"}, wantErr: "not available",
		},
		{name: "an unknown service", args: map[string]any{"service_id": "missing"}, wantErr: "not available"},
		{
			name: "adds an MCP tool on an enabled server", args: map[string]any{"mcp_tools": []any{
				map[string]string{"server_origin": "https://mcp.example.com", "tool_name": "search"}, newMCPTool,
			}},
			wantChanged: []string{"enabledMCPTools"},
			checkAgent: func(t *testing.T, agent *llm.BotConfig) {
				assert.Contains(t, agent.EnabledMCPTools, llm.EnabledMCPTool{ServerOrigin: "https://mcp.example.com", ToolName: "create"})
			},
		},
		{
			name:    "an MCP tool the admin disabled",
			args:    map[string]any{"mcp_tools": []any{map[string]string{"server_origin": "https://mcp.example.com", "tool_name": "blocked"}}},
			wantErr: "not available",
		},
		{
			name:    "an MCP tool on a disabled server",
			args:    map[string]any{"mcp_tools": []any{map[string]string{"server_origin": "https://off.example.com", "tool_name": "x"}}},
			wantErr: "not available",
		},
		{
			name:    "an MCP tool on an unknown server",
			args:    map[string]any{"mcp_tools": []any{map[string]string{"server_origin": "https://evil.example.com", "tool_name": "x"}}},
			wantErr: "not available",
		},
		{
			name: "an MCP tool while MCP is off",
			prepare: func(env *setupTestEnv) {
				env.api.configStore.(*mockConfigStore).cfg.MCP.Enabled = false
			},
			args: map[string]any{"mcp_tools": []any{newMCPTool}}, wantErr: "not available",
		},
		{
			name:    "the embedded server while it is off",
			args:    map[string]any{"mcp_tools": []any{map[string]string{"server_origin": config.MCPEmbeddedServerOrigin, "tool_name": "read_channel"}}},
			wantErr: "not available",
		},
		{
			name: "every MCP tool", args: map[string]any{"all_mcp_tools": true}, wantChanged: []string{"autoEnableNewMCPTools"},
			checkAgent: func(t *testing.T, agent *llm.BotConfig) { assert.True(t, agent.AutoEnableNewMCPTools) },
		},
		{
			name: "every MCP tool while MCP is off",
			prepare: func(env *setupTestEnv) {
				env.api.configStore.(*mockConfigStore).cfg.MCP.Enabled = false
			},
			args: map[string]any{"all_mcp_tools": true}, wantErr: "MCP servers are turned off",
		},
		{
			name:    "turns tools back on",
			prepare: func(env *setupTestEnv) { env.agentStore.agents[setupAgentID].DisableTools = true },
			args:    map[string]any{"tools_enabled": true}, wantChanged: []string{"disableTools"},
			checkAgent: func(t *testing.T, agent *llm.BotConfig) { assert.False(t, agent.DisableTools) },
		},
		{
			name: "model, reasoning, vision and tool rounds",
			args: map[string]any{
				"model": " gpt-5 ", "reasoning_enabled": true, "reasoning_effort": "high", "vision": true,
				"max_tool_turns": 12, "mcp_dynamic_tool_loading": true,
			},
			wantChanged: []string{"model", "reasoningEnabled", "reasoningEffort", "enableVision", "maxToolTurns", "mcpDynamicToolLoading"},
			checkAgent: func(t *testing.T, agent *llm.BotConfig) {
				assert.Equal(t, "gpt-5", agent.Model)
				assert.Equal(t, "high", agent.ReasoningEffort)
				assert.True(t, agent.EnableVision)
			},
		},
		{
			name:    "a requester who cannot manage the agent",
			prepare: func(env *setupTestEnv) { env.agentStore.agents[setupAgentID].CreatorID = "someoneelse000000000000000" },
			args:    map[string]any{"vision": true}, wantErr: "not allowed",
		},
		{
			name: "a guest requester",
			llmCtx: func() *llm.Context {
				llmCtx := requesterDMContext(testUserID)
				llmCtx.RequestingUser.Roles = model.SystemGuestRoleId
				return llmCtx
			},
			args: map[string]any{"vision": true}, wantErr: "not allowed",
		},
		{
			name:    "a service account agent's MCP grants stay admin-only",
			prepare: func(env *setupTestEnv) { env.agentStore.agents[setupAgentID].UseServiceAccountAuth = true },
			args:    map[string]any{"all_mcp_tools": true}, wantErr: "service account",
		},
		{name: "an invalid reasoning effort", args: map[string]any{"reasoning_effort": "extreme"}, wantErr: "reasoning_effort"},
		{name: "too many tool rounds", args: map[string]any{"max_tool_turns": 10000}, wantErr: "max_tool_turns"},
		{name: "changes nothing", args: map[string]any{}, wantErr: "at least one setting"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := setupAgentSetupEnv(t, true)
			defer env.Cleanup(t)
			records := env.CaptureAuditRecords()
			notifier := &recordingAgentNotifier{}
			env.api.clusterAgentNotifier = notifier
			tool := setupTool(t, env.setup.OperationTools(context.Background(), env.bot, requesterDMContext(testUserID)), agentsetup.ToolUpdateMyConfig)
			require.False(t, tool.AutoExecute, "update_my_config never runs without the user's approval")
			if tt.prepare != nil {
				tt.prepare(env)
			}
			prepared := *cloneBotConfig(env.agentStore.agents[setupAgentID])
			llmCtx := requesterDMContext(testUserID)
			if tt.llmCtx != nil {
				llmCtx = tt.llmCtx()
			}

			result, err := callSetupTool(t, tool, llmCtx, tt.args)
			versions := env.agentStore.versions[setupAgentID]
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.Equal(t, prepared, *env.agentStore.agents[setupAgentID], "nothing is written")
				assert.Empty(t, versions)
				assert.Empty(t, notifier.published)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, result, "restore")
			if tt.checkAgent != nil {
				tt.checkAgent(t, env.agentStore.agents[setupAgentID])
			}
			assert.Equal(t, prepared.Name, env.agentStore.agents[setupAgentID].Name)
			assert.Equal(t, prepared.CreatorID, env.agentStore.agents[setupAgentID].CreatorID)
			assert.Equal(t, []string{setupAgentID}, notifier.published, "every node reloads the agent")

			require.NotEmpty(t, versions)
			latest := versions[len(versions)-1]
			assert.Equal(t, store.AgentVersionSourceSelfSetup, latest.Source)
			assert.Equal(t, testUserID, latest.CreatedBy)
			assert.ElementsMatch(t, tt.wantChanged, latest.ChangedFields)

			require.Len(t, *records, 1)
			rec := (*records)[0]
			assert.Equal(t, agentsetup.AuditEventAgentSelfSetup, rec.EventName)
			assert.Equal(t, model.AuditStatusSuccess, rec.Status)
			assert.Equal(t, agentsetup.ToolUpdateMyConfig, rec.EventData.Parameters[audit.KeyToolName])
			marshaled := marshaledRecords(t, *records)
			assert.NotContains(t, marshaled, setupInstructions)
			assert.NotContains(t, marshaled, "gpt-5", "config values never enter the record")
			assert.NotContains(t, marshaled, "SENTINEL-API-KEY")
		})
	}
}

func TestUpdateMyConfigRefusesIdentityAndAccessFields(t *testing.T) {
	tests := []struct {
		name string
		args string
	}{
		{name: "the username", args: `{"username":"renamed"}`},
		{name: "the creator", args: `{"creator_id":"attacker"}`},
		{name: "the agent's managers", args: `{"admin_user_ids":["attacker"]}`},
		{name: "who can use the agent", args: `{"vision":true,"user_access_level":0}`},
		{name: "service account auth", args: `{"use_service_account_auth":true}`},
		{name: "deleting the agent", args: `{"delete":true}`},
	}
	env := setupAgentSetupEnv(t, true)
	defer env.Cleanup(t)
	tool := setupTool(t, env.setup.OperationTools(context.Background(), env.bot, requesterDMContext(testUserID)), agentsetup.ToolUpdateMyConfig)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Error(t, tool.ValidateArguments(json.RawMessage(tt.args)), "refused before the user is asked")
			_, err := tool.Resolver(context.Background(), requesterDMContext(testUserID), func(dst any) error {
				return json.Unmarshal([]byte(tt.args), dst)
			})
			require.Error(t, err)
			assert.Empty(t, env.agentStore.versions[setupAgentID])
		})
	}
}

func TestGetMyConfigReportsAvailableCapabilities(t *testing.T) {
	tests := []struct {
		name              string
		prepare           func(env *setupTestEnv)
		wantWebSearch     bool
		wantReason        string
		wantServices      []string
		wantMCPServerURLs []string
	}{
		{
			name: "licensed OpenAI agent", wantWebSearch: true,
			wantServices:      []string{"svc-1", "svc-north", "svc-compat", "svc-compat-responses"},
			wantMCPServerURLs: []string{"https://mcp.example.com"},
		},
		{
			name: "unlicensed server", prepare: unlicensed, wantReason: "license",
			wantServices:      []string{"svc-1"},
			wantMCPServerURLs: []string{"https://mcp.example.com"},
		},
		{
			name:    "a provider without native tools",
			prepare: func(env *setupTestEnv) { env.agentStore.agents[setupAgentID].ServiceID = "svc-north" }, wantReason: "does not support",
			wantServices:      []string{"svc-1", "svc-north", "svc-compat", "svc-compat-responses"},
			wantMCPServerURLs: []string{"https://mcp.example.com"},
		},
		{
			name: "MCP turned off",
			prepare: func(env *setupTestEnv) {
				env.api.configStore.(*mockConfigStore).cfg.MCP.Enabled = false
			},
			wantWebSearch:     true,
			wantServices:      []string{"svc-1", "svc-north", "svc-compat", "svc-compat-responses"},
			wantMCPServerURLs: []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := setupAgentSetupEnv(t, true)
			defer env.Cleanup(t)
			if tt.prepare != nil {
				tt.prepare(env)
			}
			tools := env.setup.OperationTools(context.Background(), env.bot, requesterDMContext(testUserID))
			result, err := callSetupTool(t, setupTool(t, tools, agentsetup.ToolGetMyConfig), requesterDMContext(testUserID), map[string]any{})
			require.NoError(t, err)
			assert.NotContains(t, result, "SENTINEL-API-KEY", "service credentials never reach the model")

			var cfg struct {
				WebSearchAvailable bool   `json:"web_search_available"`
				WebSearchReason    string `json:"web_search_unavailable_reason"`
				NativeTools        []struct {
					Name      string `json:"name"`
					Enabled   bool   `json:"enabled"`
					Available bool   `json:"available"`
				} `json:"native_tools_available"`
				Services []struct {
					ID string `json:"id"`
				} `json:"services_available"`
				MCPServers []struct {
					ServerOrigin string `json:"server_origin"`
				} `json:"mcp_servers_available"`
				NeedsConfirmation []string `json:"fields_needing_confirmation"`
				Changeable        []string `json:"changeable_fields"`
			}
			require.NoError(t, json.Unmarshal([]byte(result), &cfg))
			assert.Equal(t, tt.wantWebSearch, cfg.WebSearchAvailable)
			if tt.wantReason != "" {
				assert.Contains(t, cfg.WebSearchReason, tt.wantReason)
			}
			require.Len(t, cfg.NativeTools, 3)
			assert.Equal(t, "web_search", cfg.NativeTools[0].Name)
			assert.True(t, cfg.NativeTools[0].Enabled)
			assert.Equal(t, tt.wantWebSearch, cfg.NativeTools[0].Available)
			services := []string{}
			for _, service := range cfg.Services {
				services = append(services, service.ID)
			}
			assert.Equal(t, tt.wantServices, services)
			origins := []string{}
			for _, server := range cfg.MCPServers {
				origins = append(origins, server.ServerOrigin)
			}
			assert.Equal(t, tt.wantMCPServerURLs, origins)
			assert.Contains(t, cfg.NeedsConfirmation, "enabledNativeTools")
			assert.NotContains(t, cfg.NeedsConfirmation, "customInstructions", "instructions change without a confirmation card")
			assert.Contains(t, cfg.Changeable, "customInstructions")
		})
	}
}
