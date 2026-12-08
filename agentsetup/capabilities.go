// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package agentsetup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/bifrost"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost/server/public/model"
)

// ToolUpdateMyConfig changes the agent's capabilities, model and service. It
// never runs without the user approving the exact change.
const ToolUpdateMyConfig = "update_my_config"

// knownNativeTools are the native tool ids an agent can be given.
var knownNativeTools = []string{llm.NativeToolWebSearch, llm.NativeToolWebFetch, llm.NativeToolCodeInterpreter}

var reasoningEfforts = []string{"", "minimal", "low", "medium", "high", "xhigh", "max"}

// updateMyConfigArgs are the settings update_my_config changes. Omitted
// fields keep their current value; lists replace the current list.
type updateMyConfigArgs struct {
	ToolsEnabled          *bool                 `json:"tools_enabled,omitempty" jsonschema_description:"Turn your tools on or off as a whole."`
	NativeTools           *[]string             `json:"native_tools,omitempty" jsonschema_description:"Your complete new list of built-in provider tools, from the available ones get_my_config lists. It replaces your current list."`
	MCPTools              *[]llm.EnabledMCPTool `json:"mcp_tools,omitempty" jsonschema_description:"Your complete new list of MCP tools, on the MCP servers get_my_config lists. It replaces your current list."`
	AllMCPTools           *bool                 `json:"all_mcp_tools,omitempty" jsonschema_description:"Give yourself every tool on every MCP server available to you, including tools added later."`
	MCPDynamicToolLoading *bool                 `json:"mcp_dynamic_tool_loading,omitempty" jsonschema_description:"Load MCP tools on demand by searching for them instead of sending them all on every request."`
	Vision                *bool                 `json:"vision,omitempty" jsonschema_description:"Let yourself see images people share with you."`
	ServiceID             *string               `json:"service_id,omitempty" jsonschema_description:"The AI service you run on, by an id get_my_config lists."`
	Model                 *string               `json:"model,omitempty" jsonschema_description:"The model you run on. Empty uses the service's default model."`
	ReasoningEnabled      *bool                 `json:"reasoning_enabled,omitempty" jsonschema_description:"Turn extended reasoning on or off."`
	ReasoningEffort       *string               `json:"reasoning_effort,omitempty" jsonschema_description:"Reasoning effort: minimal, low, medium, high, xhigh or max. Empty uses the model's default."`
	ThinkingBudget        *int                  `json:"thinking_budget,omitempty" jsonschema_description:"Token budget for reasoning on Gemini and Vertex AI. 0 uses the reasoning effort."`
	MaxToolTurns          *int                  `json:"max_tool_turns,omitempty" jsonschema_description:"How many rounds of tool calls you may make in one response. 0 uses the default."`
}

func (s *Service) updateMyConfigTool(agentID string) llm.Tool {
	return llm.Tool{
		Name: ToolUpdateMyConfig,
		Description: "Change your own tools, model, service or reasoning settings. The user sees exactly what you ask to change and must approve it before anything changes, " +
			"so call it once with everything they agreed to. Only offer capabilities get_my_config lists as available.",
		Schema: llm.NewJSONSchemaFromStruct[updateMyConfigArgs](),
		ValidateArguments: func(raw json.RawMessage) error {
			_, err := decodeUpdateMyConfigArgs(raw)
			return err
		},
		Resolver: func(ctx context.Context, llmCtx *llm.Context, getArgs llm.ToolArgumentGetter) (string, error) {
			var raw json.RawMessage
			if err := getArgs(&raw); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			args, err := decodeUpdateMyConfigArgs(raw)
			if err != nil {
				return "", err
			}
			actorID, err := writer(llmCtx)
			if err != nil {
				return "", err
			}
			pluginCfg, err := s.deps.Configs.PluginConfig()
			if err != nil {
				return "", toolError(err)
			}
			return s.write(ctx, writeRequest{
				toolName:  ToolUpdateMyConfig,
				actorID:   actorID,
				agentID:   agentID,
				confirmed: true,
				apply: func(cfg *llm.BotConfig) error {
					return s.applyConfigChange(pluginCfg, cfg, args)
				},
				success: "Your settings are saved. They apply to new conversations with you.",
			})
		},
	}
}

// decodeUpdateMyConfigArgs rejects unknown fields, values no agent could
// have, and a call that changes nothing, before the user is asked to approve.
func decodeUpdateMyConfigArgs(raw json.RawMessage) (updateMyConfigArgs, error) {
	var args updateMyConfigArgs
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return updateMyConfigArgs{}, fmt.Errorf("invalid arguments: %w", err)
	}
	if args == (updateMyConfigArgs{}) {
		return updateMyConfigArgs{}, errors.New("name at least one setting to change")
	}
	if args.NativeTools != nil {
		names, err := normalizeNames(*args.NativeTools)
		if err != nil {
			return updateMyConfigArgs{}, fmt.Errorf("native_tools: %w", err)
		}
		for _, name := range names {
			if !slices.Contains(knownNativeTools, name) {
				return updateMyConfigArgs{}, fmt.Errorf("native_tools: unknown tool %q", name)
			}
		}
		args.NativeTools = &names
	}
	if args.MCPTools != nil {
		tools, err := normalizeMCPTools(*args.MCPTools)
		if err != nil {
			return updateMyConfigArgs{}, err
		}
		args.MCPTools = &tools
	}
	if args.ServiceID != nil {
		id := strings.TrimSpace(*args.ServiceID)
		if id == "" {
			return updateMyConfigArgs{}, errors.New("service_id must not be empty")
		}
		args.ServiceID = &id
	}
	if args.Model != nil {
		modelName := strings.TrimSpace(*args.Model)
		args.Model = &modelName
	}
	if args.ReasoningEffort != nil && !slices.Contains(reasoningEfforts, *args.ReasoningEffort) {
		return updateMyConfigArgs{}, fmt.Errorf("reasoning_effort must be one of %s", strings.Join(reasoningEfforts[1:], ", "))
	}
	if args.ThinkingBudget != nil && *args.ThinkingBudget < 0 {
		return updateMyConfigArgs{}, errors.New("thinking_budget must not be negative")
	}
	if args.MaxToolTurns != nil && (*args.MaxToolTurns < 0 || *args.MaxToolTurns > llm.MaxAllowedMaxToolTurns) {
		return updateMyConfigArgs{}, fmt.Errorf("max_tool_turns must be between 0 and %d", llm.MaxAllowedMaxToolTurns)
	}
	return args, nil
}

func normalizeNames(names []string) ([]string, error) {
	out := []string{}
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, errors.New("must not contain an empty name")
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out, nil
}

func normalizeMCPTools(tools []llm.EnabledMCPTool) ([]llm.EnabledMCPTool, error) {
	out := []llm.EnabledMCPTool{}
	for _, tool := range tools {
		tool = llm.EnabledMCPTool{ServerOrigin: strings.TrimSpace(tool.ServerOrigin), ToolName: strings.TrimSpace(tool.ToolName)}
		if tool.ServerOrigin == "" || tool.ToolName == "" {
			return nil, errors.New("each mcp_tools entry needs a server_origin and a tool_name")
		}
		if !slices.Contains(out, tool) {
			out = append(out, tool)
		}
	}
	return out, nil
}

// applyConfigChange applies args to cfg, refusing anything the server's
// configuration, license, or the agent's provider does not allow. agentconfig
// then re-checks the actor, the field policy, and the license.
func (s *Service) applyConfigChange(pluginCfg *config.Config, cfg *llm.BotConfig, args updateMyConfigArgs) error {
	stored := *cfg
	if args.ToolsEnabled != nil {
		cfg.DisableTools = !*args.ToolsEnabled
	}
	if args.NativeTools != nil {
		cfg.EnabledNativeTools = *args.NativeTools
	}
	if args.MCPTools != nil {
		cfg.EnabledMCPTools = *args.MCPTools
	}
	if args.AllMCPTools != nil {
		cfg.AutoEnableNewMCPTools = *args.AllMCPTools
	}
	if args.MCPDynamicToolLoading != nil {
		cfg.MCPDynamicToolLoading = *args.MCPDynamicToolLoading
	}
	if args.Vision != nil {
		cfg.EnableVision = *args.Vision
	}
	if args.ServiceID != nil {
		cfg.ServiceID = *args.ServiceID
	}
	if args.Model != nil {
		cfg.Model = *args.Model
	}
	if args.ReasoningEnabled != nil {
		cfg.ReasoningEnabled = *args.ReasoningEnabled
	}
	if args.ReasoningEffort != nil {
		cfg.ReasoningEffort = *args.ReasoningEffort
	}
	if args.ThinkingBudget != nil {
		cfg.ThinkingBudget = *args.ThinkingBudget
	}
	if args.MaxToolTurns != nil {
		cfg.MaxToolTurns = *args.MaxToolTurns
	}

	service, err := s.licensedService(pluginCfg, cfg.ServiceID)
	if err != nil {
		return err
	}
	available := bifrost.AvailableNativeTools(service)
	for _, name := range cfg.EnabledNativeTools {
		if slices.Contains(stored.EnabledNativeTools, name) && cfg.ServiceID == stored.ServiceID {
			continue
		}
		if reason := s.nativeToolUnavailable(name, available); reason != "" {
			return fmt.Errorf("%s: %s", name, reason)
		}
	}
	if cfg.AutoEnableNewMCPTools && !stored.AutoEnableNewMCPTools && !pluginCfg.MCP.Enabled {
		return errMCPDisabled
	}
	for _, tool := range cfg.EnabledMCPTools {
		if slices.Contains(stored.EnabledMCPTools, tool) {
			continue
		}
		if !mcpToolAvailable(pluginCfg.MCP, tool) {
			return fmt.Errorf("the MCP tool %s on %s is not available on this server", tool.ToolName, tool.ServerOrigin)
		}
	}
	return nil
}

var errMCPDisabled = errors.New("MCP servers are turned off on this server")

// licensedService returns the service id names, failing unless the server's
// license lets agents run on it.
func (s *Service) licensedService(pluginCfg *config.Config, serviceID string) (llm.ServiceConfig, error) {
	for _, service := range config.LicensedServices(pluginCfg, s.deps.License.Level()) {
		if service.ID == serviceID {
			return service, nil
		}
	}
	return llm.ServiceConfig{}, fmt.Errorf("the service %q is not available on this server", serviceID)
}

// nativeToolUnavailable says why name cannot be enabled, or returns "" when it
// can.
func (s *Service) nativeToolUnavailable(name string, available []string) string {
	if !slices.Contains(available, name) {
		return "your AI service does not support this tool"
	}
	if name == llm.NativeToolWebSearch && !s.deps.License.Allows(enterprise.CapProviderWebSearch) {
		return "this server's license does not include provider web search"
	}
	return ""
}

// mcpToolAvailable reports whether the admin lets agents use tool: MCP is on,
// its server is configured and enabled, and the admin has not disabled it.
func mcpToolAvailable(cfg config.MCPConfig, tool llm.EnabledMCPTool) bool {
	if !cfg.Enabled {
		return false
	}
	if tool.ServerOrigin == config.MCPEmbeddedServerOrigin && !cfg.EmbeddedServer.Enabled {
		return false
	}
	_, enabled := mcp.LookupToolPolicy(cfg, tool.ServerOrigin, tool.ToolName)
	return enabled
}

// mcpServer is an MCP server get_my_config lists.
type mcpServer struct {
	Name         string `json:"name"`
	ServerOrigin string `json:"server_origin"`
}

// availableMCPServers lists the enabled servers actorID may see. Like
// GET /mcp/tools, it leaves out servers an access policy denies, except to
// system admins, who author those policies. A server without a policy ID is
// not policy-addressable and stays visible.
func (s *Service) availableMCPServers(ctx context.Context, actorID string, cfg config.MCPConfig) []mcpServer {
	servers := []mcpServer{}
	if !cfg.Enabled {
		return servers
	}
	seesAll := s.seesEveryPolicyTarget(actorID)
	visible := func(serverID string) bool {
		return seesAll || serverID == "" || s.deps.Access.CanUseMCPServer(ctx, actorID, serverID) == nil
	}
	if cfg.EmbeddedServer.Enabled && visible(cfg.EmbeddedServer.ID) {
		servers = append(servers, mcpServer{Name: mcp.EmbeddedServerName, ServerOrigin: config.MCPEmbeddedServerOrigin})
	}
	for _, server := range cfg.Servers {
		if server.Enabled && server.BaseURL != "" && visible(server.ID) {
			servers = append(servers, mcpServer{Name: server.Name, ServerOrigin: server.BaseURL})
		}
	}
	for _, server := range cfg.PluginServers {
		if server.Enabled && server.PluginID != "" && visible(server.ID) {
			servers = append(servers, mcpServer{Name: server.Name, ServerOrigin: config.PluginServerOrigin(server.PluginID)})
		}
	}
	return servers
}

func (s *Service) seesEveryPolicyTarget(actorID string) bool {
	return s.deps.Users.HasPermissionTo(actorID, model.PermissionManageSystem)
}

// nativeToolState is a native tool get_my_config lists.
type nativeToolState struct {
	Name              string `json:"name"`
	Enabled           bool   `json:"enabled"`
	Available         bool   `json:"available"`
	UnavailableReason string `json:"unavailable_reason,omitempty"`
}

type serviceInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// capabilities are the parts of get_my_config that describe what the agent
// could be given.
type capabilities struct {
	NativeTools                []nativeToolState `json:"native_tools_available"`
	WebSearchAvailable         bool              `json:"web_search_available"`
	WebSearchUnavailableReason string            `json:"web_search_unavailable_reason,omitempty"`
	MCPServers                 []mcpServer       `json:"mcp_servers_available"`
	Services                   []serviceInfo     `json:"services_available"`
}

func (s *Service) capabilities(ctx context.Context, actorID string, pluginCfg *config.Config, agent *llm.BotConfig) capabilities {
	out := capabilities{
		NativeTools: []nativeToolState{},
		MCPServers:  s.availableMCPServers(ctx, actorID, pluginCfg.MCP),
		Services:    []serviceInfo{},
	}
	seesAll := s.seesEveryPolicyTarget(actorID)
	for _, service := range config.LicensedServices(pluginCfg, s.deps.License.Level()) {
		if !seesAll && s.deps.Access.CanUseService(ctx, actorID, service.ID) != nil {
			continue
		}
		out.Services = append(out.Services, serviceInfo{ID: service.ID, Name: service.Name, Type: service.Type})
	}
	service, err := s.licensedService(pluginCfg, agent.ServiceID)
	var available []string
	if err == nil {
		available = bifrost.AvailableNativeTools(service)
	}
	for _, name := range knownNativeTools {
		state := nativeToolState{Name: name, Enabled: slices.Contains(agent.EnabledNativeTools, name)}
		state.UnavailableReason = s.nativeToolUnavailable(name, available)
		if err != nil {
			state.UnavailableReason = "your AI service is not available on this server"
		}
		state.Available = state.UnavailableReason == ""
		if name == llm.NativeToolWebSearch {
			out.WebSearchAvailable = state.Available
			out.WebSearchUnavailableReason = state.UnavailableReason
		}
		out.NativeTools = append(out.NativeTools, state)
	}
	return out
}
