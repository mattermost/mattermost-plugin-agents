// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"github.com/mattermost/mattermost-plugin-agents/v2/config"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// ToolPolicyChecker looks up the per-tool policy for a given MCP server/tool.
type ToolPolicyChecker interface {
	GetToolPolicy(serverBaseURL string, toolName string) (policy string, enabled bool)
}

// ToolPolicyFunc is a function adapter that implements ToolPolicyChecker.
type ToolPolicyFunc func(serverBaseURL string, toolName string) (string, bool)

// GetToolPolicy implements ToolPolicyChecker.
func (f ToolPolicyFunc) GetToolPolicy(serverBaseURL string, toolName string) (string, bool) {
	return f(serverBaseURL, toolName)
}

// NewConfigToolPolicyChecker resolves effective policies against the current
// config and license on every call. Callers pass the bare tool name (runtime
// server namespace removed); it must not be stripped again, because MCP tool
// names may themselves contain the separator (pluginmcp prefixes every plugin
// tool with "{pluginID}__").
func NewConfigToolPolicyChecker(getConfig func() Config, policiesLicensed func() bool) ToolPolicyChecker {
	return ToolPolicyFunc(func(serverBaseURL string, toolName string) (string, bool) {
		return PolicyResolver{Config: getConfig(), PoliciesLicensed: policiesLicensed()}.Effective(serverBaseURL, toolName)
	})
}

// PolicyResolver answers every tool-policy question from one configuration
// and license state. Runtime approval, the admin tool review, and the user's
// tool list all resolve through it, so a new default source is added once.
type PolicyResolver struct {
	Config Config
	// PoliciesLicensed is whether tool-approval policies are licensed. When
	// they are not, no tool auto-runs more widely than its product default.
	PoliciesLicensed bool
}

// Default is the policy of a tool with no stored policy. plugin is the
// registration of a plugin origin, whose declared defaults apply; it is nil
// for every other origin.
func (r PolicyResolver) Default(origin, toolName string, plugin *PluginServerConfig) string {
	switch {
	case plugin != nil && r.PoliciesLicensed:
		return pluginDefaultToolPolicy(r.declaredDefaults(plugin), toolName)
	case plugin != nil:
		return ToolPolicyAsk
	case r.PoliciesLicensed:
		return DefaultToolPolicy(origin, toolName)
	default:
		return unlicensedDefaultToolPolicy(origin, toolName)
	}
}

// Suggested is the policy the System Console pre-selects when an admin
// reviews a tool: the default, raised to auto_run_in_dm for a remote tool the
// server annotates as read-only. The annotation is only a suggestion and
// takes effect once an admin saves it. The embedded server keeps its curated
// defaults, plugin servers use their declared defaults, and nothing is raised
// when tool-approval policies are not licensed.
func (r PolicyResolver) Suggested(origin, toolName string, readOnlyHint bool, plugin *PluginServerConfig) string {
	_, isPlugin := config.PluginIDFromOrigin(origin)
	if plugin != nil || !r.PoliciesLicensed || !readOnlyHint || origin == EmbeddedClientKey || isPlugin {
		return r.Default(origin, toolName, plugin)
	}
	for _, seed := range SeedVettedToolConfigs(origin) {
		if seed.Name == toolName {
			return seed.Policy
		}
	}
	return ToolPolicyAutoRunInDM
}

// declaredDefaults returns the registration whose declared default policies
// apply to plugin's tools: the configuration's row for the plugin, which
// registration keeps current and every node reads, so runtime approval and
// the tool views agree; plugin itself only before its row exists.
func (r PolicyResolver) declaredDefaults(plugin *PluginServerConfig) *PluginServerConfig {
	for i := range r.Config.PluginServers {
		if r.Config.PluginServers[i].PluginID == plugin.PluginID {
			return &r.Config.PluginServers[i]
		}
	}
	return plugin
}

// Effective is the policy and enabled state a tool runs with. Unknown or
// disabled origins never auto-execute. Enabled comes from the stored config at
// every license level, so a disabled tool stays disabled.
func (r PolicyResolver) Effective(origin, toolName string) (string, bool) {
	policy, enabled := lookupToolPolicy(r.Config, origin, toolName)
	return r.clamp(policy, unlicensedDefaultToolPolicy(origin, toolName)), enabled
}

// EffectiveForServer is Effective for a tool of sc, whose ToolConfigs hold
// the stored policies, with plugin's declared defaults for a plugin server.
// Views that list servers from the live registry resolve through it.
func (r PolicyResolver) EffectiveForServer(sc *ServerConfig, plugin *PluginServerConfig, toolName string) (string, bool) {
	lookupName := ToolPolicyLookupName(sc, toolName)
	defaultName := lookupName
	if plugin != nil {
		defaultName = llm.BareMCPToolName(toolName)
	}
	defaultPolicy := r.Default(sc.BaseURL, defaultName, plugin)
	policy, enabled := sc.GetToolPolicyOrDefault(lookupName, defaultPolicy)
	return r.clamp(policy, defaultPolicy), enabled
}

// clamp limits policy to the product default when tool-approval policies are
// not licensed: a stored policy applies only where it auto-runs no more
// widely than the default, so an admin's narrower choice (such as ask)
// always holds.
func (r PolicyResolver) clamp(policy, productDefault string) string {
	if r.PoliciesLicensed || config.ToolPolicyReach(policy) < config.ToolPolicyReach(productDefault) {
		return policy
	}
	return productDefault
}

// PluginToolEnabled reports whether toolName of plugin server ps is enabled:
// the server is enabled and the admin has not turned the tool off.
func PluginToolEnabled(ps PluginServerConfig, toolName string) bool {
	_, enabled := (&ServerConfig{Enabled: ps.Enabled, ToolConfigs: ps.ToolConfigs}).GetToolPolicy(toolName)
	return enabled
}

// ToolPolicyLookupName returns the configured name to use for a runtime tool name.
// Runtime MCP tools may be namespaced while persisted policy config is usually
// stored by the server's bare tool name. An exact configured name still wins.
func ToolPolicyLookupName(sc *ServerConfig, toolName string) string {
	if sc == nil || toolName == "" || llm.IsBareMCPToolName(toolName) {
		return toolName
	}
	for _, toolConfig := range sc.ToolConfigs {
		if toolConfig.Name == toolName {
			return toolName
		}
	}
	return llm.BareMCPToolName(toolName)
}

// DefaultToolPolicy returns the policy for a tool that has no stored policy:
// the server's vetted seed policy when it has one, and ask otherwise.
// Plugin-declared defaults are resolved by PolicyResolver.Default.
func DefaultToolPolicy(serverBaseURL, toolName string) string {
	for _, seed := range SeedVettedToolConfigs(serverBaseURL) {
		if seed.Name == toolName {
			return seed.Policy
		}
	}
	return ToolPolicyAsk
}

// pluginDefaultToolPolicy returns the default approval policy declared by a
// plugin server for toolName, or ask when none (or an unrecognized value) was
// declared. Exact toolName matches first; if toolName carries a namespace or
// the plugin keyed an unprefixed name, the bare name is checked as a fallback.
func pluginDefaultToolPolicy(ps *PluginServerConfig, toolName string) string {
	if ps == nil || toolName == "" || len(ps.DefaultToolPolicies) == 0 {
		return ToolPolicyAsk
	}
	policy := ps.DefaultToolPolicies[toolName]
	if policy == "" && !llm.IsBareMCPToolName(toolName) {
		policy = ps.DefaultToolPolicies[llm.BareMCPToolName(toolName)]
	}
	if config.IsValidMCPToolPolicy(policy) {
		return policy
	}
	return ToolPolicyAsk
}

// lookupToolPolicy resolves a tool's stored policy for embedded, remote, and
// plugin origins. Unknown or disabled origins never auto-execute. Tools
// without a stored policy get DefaultToolPolicy (or the plugin's declared
// default).
func lookupToolPolicy(cfg Config, serverBaseURL, toolName string) (string, bool) {
	if serverBaseURL == EmbeddedClientKey {
		// Backfill the vetted seed for embedded tools the admin hasn't stored a
		// config for, so tools added after an install first saved its configs
		// still get their default policy. Stored entries win.
		toolConfigs := mergeSeedConfigs(cfg.EmbeddedServer.ToolConfigs, SeedVettedToolConfigs(EmbeddedClientKey))
		embeddedCfg := &ServerConfig{
			Name:        EmbeddedServerName,
			Enabled:     true,
			BaseURL:     EmbeddedClientKey,
			ToolConfigs: toolConfigs,
		}
		lookupName := ToolPolicyLookupName(embeddedCfg, toolName)
		return embeddedCfg.GetToolPolicyOrDefault(lookupName, DefaultToolPolicy(EmbeddedClientKey, lookupName))
	}

	for i := range cfg.Servers {
		if cfg.Servers[i].BaseURL == serverBaseURL {
			lookupName := ToolPolicyLookupName(&cfg.Servers[i], toolName)
			return cfg.Servers[i].GetToolPolicyOrDefault(lookupName, DefaultToolPolicy(serverBaseURL, lookupName))
		}
	}

	pluginID, isPluginOrigin := config.PluginIDFromOrigin(serverBaseURL)
	if !isPluginOrigin {
		return ToolPolicyAsk, false
	}

	for i := range cfg.PluginServers {
		ps := &cfg.PluginServers[i]
		if ps.PluginID != pluginID {
			continue
		}
		if !ps.Enabled {
			return ToolPolicyAsk, false
		}
		synthetic := &ServerConfig{
			Name:        ps.Name,
			Enabled:     true,
			BaseURL:     serverBaseURL,
			ToolConfigs: ps.ToolConfigs,
		}
		lookupName := ToolPolicyLookupName(synthetic, toolName)
		return synthetic.GetToolPolicyOrDefault(lookupName, pluginDefaultToolPolicy(ps, toolName))
	}

	return ToolPolicyAsk, false
}

// unlicensedDefaultToolPolicy is the product-default policy that applies when
// tool-approval policies are not licensed.
func unlicensedDefaultToolPolicy(serverBaseURL, toolName string) string {
	defaultPolicy := ToolPolicyAsk
	if serverBaseURL == EmbeddedClientKey {
		lookupName := ToolPolicyLookupName(&ServerConfig{
			Name:        EmbeddedServerName,
			Enabled:     true,
			BaseURL:     EmbeddedClientKey,
			ToolConfigs: SeedVettedToolConfigs(EmbeddedClientKey),
		}, toolName)
		for _, seed := range SeedVettedToolConfigs(EmbeddedClientKey) {
			if seed.Name == lookupName || seed.Name == toolName {
				defaultPolicy = seed.Policy
				break
			}
		}
	}
	return defaultPolicy
}
