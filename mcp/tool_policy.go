// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"strings"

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
		return LookupEffectiveToolPolicy(getConfig(), serverBaseURL, toolName, policiesLicensed())
	})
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

func pluginIDFromOrigin(serverBaseURL string) (string, bool) {
	pluginID, ok := strings.CutPrefix(serverBaseURL, pluginServerOriginKey(""))
	return pluginID, ok && pluginID != ""
}

// DefaultToolPolicy returns the policy for a tool that has no stored policy:
// the server's vetted seed policy when it has one, and ask otherwise.
// Plugin-declared defaults are resolved via EffectivePluginDefaultToolPolicy.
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

// EffectiveDefaultToolPolicy is the default LookupEffectiveToolPolicy applies
// to a tool with no stored policy: DefaultToolPolicy when tool-approval
// policies are licensed, otherwise the product default (see
// LookupEffectiveToolPolicy).
func EffectiveDefaultToolPolicy(serverBaseURL, toolName string, policiesLicensed bool) string {
	if policiesLicensed {
		return DefaultToolPolicy(serverBaseURL, toolName)
	}
	return unlicensedDefaultToolPolicy(serverBaseURL, toolName)
}

// EffectivePluginDefaultToolPolicy returns the plugin's declared default policy
// when tool-approval policies are licensed, and ask otherwise.
func EffectivePluginDefaultToolPolicy(ps *PluginServerConfig, toolName string, policiesLicensed bool) string {
	if policiesLicensed {
		return pluginDefaultToolPolicy(ps, toolName)
	}
	return ToolPolicyAsk
}

// SuggestedToolPolicy is the policy the System Console pre-selects when an
// admin reviews a remote server's tools: the effective default, raised to
// auto_run_in_dm for a tool the server annotates as read-only. The annotation
// is only a suggestion and takes effect once an admin saves it. The embedded
// server keeps its curated defaults, plugin servers use their plugin-declared
// defaults via EffectivePluginDefaultToolPolicy, and nothing is raised when
// tool-approval policies are not licensed.
func SuggestedToolPolicy(serverBaseURL, toolName string, readOnlyHint, policiesLicensed bool) string {
	_, isPlugin := pluginIDFromOrigin(serverBaseURL)
	if !policiesLicensed || !readOnlyHint || serverBaseURL == EmbeddedClientKey || isPlugin {
		return EffectiveDefaultToolPolicy(serverBaseURL, toolName, policiesLicensed)
	}
	for _, seed := range SeedVettedToolConfigs(serverBaseURL) {
		if seed.Name == toolName {
			return seed.Policy
		}
	}
	return ToolPolicyAutoRunInDM
}

// LookupToolPolicy resolves a tool's policy for embedded, remote, and plugin
// origins. Unknown or disabled origins never auto-execute. Tools without a
// stored policy get DefaultToolPolicy (or the plugin's declared default).
func LookupToolPolicy(cfg Config, serverBaseURL, toolName string) (string, bool) {
	if serverBaseURL == "" {
		return ToolPolicyAsk, false
	}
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

	pluginID, isPluginOrigin := pluginIDFromOrigin(serverBaseURL)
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

// LookupEffectiveToolPolicy is LookupToolPolicy limited to the product-default
// policy when tool-approval policies are not available: the stored policy
// applies only where it auto-runs no more widely than the default, so an
// admin's narrower choice (such as ask) always holds. Enabled still comes from
// the stored config, so a disabled tool stays disabled at every level. The
// default is the vetted seed policy for EmbeddedClientKey tools (ask if the
// tool is not in the seed) and ask for every other origin.
func LookupEffectiveToolPolicy(cfg Config, serverBaseURL, toolName string, policiesLicensed bool) (string, bool) {
	policy, enabled := LookupToolPolicy(cfg, serverBaseURL, toolName)
	if policiesLicensed {
		return policy, enabled
	}

	defaultPolicy := unlicensedDefaultToolPolicy(serverBaseURL, toolName)
	if config.ToolPolicyReach(policy) < config.ToolPolicyReach(defaultPolicy) {
		return policy, enabled
	}
	return defaultPolicy, enabled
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
