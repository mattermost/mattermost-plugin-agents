// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise/enterprisetest"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/stretchr/testify/require"
)

func TestLookupToolPolicy(t *testing.T) {
	const remoteURL = "https://remote.example.com/mcp"
	const pluginID = "com.example.demo"
	const pluginOrigin = "plugin://" + pluginID
	const pluginToolName = "com_example_demo__add"
	const remoteToolName = "remote_tool"

	seeds := SeedVettedToolConfigs(EmbeddedClientKey)
	require.NotEmpty(t, seeds, "embedded server must have vetted seed tools")

	tests := []struct {
		name        string
		cfg         Config
		origin      string
		toolName    string
		wantPolicy  string
		wantEnabled bool
	}{
		{
			name: "plugin auto_run_everywhere enabled propagates",
			cfg: Config{PluginServers: []PluginServerConfig{{
				PluginID:    pluginID,
				Name:        "Demo Plugin",
				Enabled:     true,
				ToolConfigs: []ToolConfig{{Name: pluginToolName, Policy: ToolPolicyAutoRunEverywhere, Enabled: true}},
			}}},
			origin:      pluginOrigin,
			toolName:    pluginToolName,
			wantPolicy:  ToolPolicyAutoRunEverywhere,
			wantEnabled: true,
		},
		{
			name: "plugin auto_run_in_dm enabled propagates",
			cfg: Config{PluginServers: []PluginServerConfig{{
				PluginID:    pluginID,
				Name:        "Demo Plugin",
				Enabled:     true,
				ToolConfigs: []ToolConfig{{Name: pluginToolName, Policy: ToolPolicyAutoRunInDM, Enabled: true}},
			}}},
			origin:      pluginOrigin,
			toolName:    pluginToolName,
			wantPolicy:  ToolPolicyAutoRunInDM,
			wantEnabled: true,
		},
		{
			name: "plugin tool disabled preserves configured policy",
			cfg: Config{PluginServers: []PluginServerConfig{{
				PluginID:    pluginID,
				Name:        "Demo Plugin",
				Enabled:     true,
				ToolConfigs: []ToolConfig{{Name: pluginToolName, Policy: ToolPolicyAutoRunEverywhere, Enabled: false}},
			}}},
			origin:      pluginOrigin,
			toolName:    pluginToolName,
			wantPolicy:  ToolPolicyAutoRunEverywhere,
			wantEnabled: false,
		},
		{
			name: "plugin server without tool configs or defaults falls back to ask",
			cfg: Config{PluginServers: []PluginServerConfig{{
				PluginID: pluginID,
				Name:     "Demo Plugin",
				Enabled:  true,
			}}},
			origin:      pluginOrigin,
			toolName:    pluginToolName,
			wantPolicy:  ToolPolicyAsk,
			wantEnabled: true,
		},
		{
			name: "plugin declared auto_run_in_dm applies when unconfigured",
			cfg: Config{PluginServers: []PluginServerConfig{{
				PluginID:            pluginID,
				Name:                "Demo Plugin",
				Enabled:             true,
				DefaultToolPolicies: map[string]string{pluginToolName: ToolPolicyAutoRunInDM},
			}}},
			origin:      pluginOrigin,
			toolName:    pluginToolName,
			wantPolicy:  ToolPolicyAutoRunInDM,
			wantEnabled: true,
		},
		{
			name: "plugin declared auto_run_everywhere applies when unconfigured",
			cfg: Config{PluginServers: []PluginServerConfig{{
				PluginID:            pluginID,
				Name:                "Demo Plugin",
				Enabled:             true,
				DefaultToolPolicies: map[string]string{pluginToolName: ToolPolicyAutoRunEverywhere},
			}}},
			origin:      pluginOrigin,
			toolName:    pluginToolName,
			wantPolicy:  ToolPolicyAutoRunEverywhere,
			wantEnabled: true,
		},
		{
			name: "plugin declared default matches runtime-namespaced tool name",
			cfg: Config{PluginServers: []PluginServerConfig{{
				PluginID:            pluginID,
				Name:                "Demo Plugin",
				Enabled:             true,
				DefaultToolPolicies: map[string]string{pluginToolName: ToolPolicyAutoRunInDM},
			}}},
			origin:      pluginOrigin,
			toolName:    "demo_plugin__" + pluginToolName,
			wantPolicy:  ToolPolicyAutoRunInDM,
			wantEnabled: true,
		},
		{
			name: "plugin declared default matches unprefixed key",
			cfg: Config{PluginServers: []PluginServerConfig{{
				PluginID:            pluginID,
				Name:                "Demo Plugin",
				Enabled:             true,
				DefaultToolPolicies: map[string]string{"add": ToolPolicyAutoRunInDM},
			}}},
			origin:      pluginOrigin,
			toolName:    pluginToolName,
			wantPolicy:  ToolPolicyAutoRunInDM,
			wantEnabled: true,
		},
		{
			name: "plugin unrecognized declared default fails closed to ask",
			cfg: Config{PluginServers: []PluginServerConfig{{
				PluginID:            pluginID,
				Name:                "Demo Plugin",
				Enabled:             true,
				DefaultToolPolicies: map[string]string{pluginToolName: "bogus"},
			}}},
			origin:      pluginOrigin,
			toolName:    pluginToolName,
			wantPolicy:  ToolPolicyAsk,
			wantEnabled: true,
		},
		{
			name: "admin explicit ask overrides plugin declared default",
			cfg: Config{PluginServers: []PluginServerConfig{{
				PluginID:            pluginID,
				Name:                "Demo Plugin",
				Enabled:             true,
				DefaultToolPolicies: map[string]string{pluginToolName: ToolPolicyAutoRunEverywhere},
				ToolConfigs:         []ToolConfig{{Name: pluginToolName, Policy: ToolPolicyAsk, Enabled: true}},
			}}},
			origin:      pluginOrigin,
			toolName:    pluginToolName,
			wantPolicy:  ToolPolicyAsk,
			wantEnabled: true,
		},
		{
			name: "disabled plugin server returns ask false even with declared default",
			cfg: Config{PluginServers: []PluginServerConfig{{
				PluginID:            pluginID,
				Name:                "Demo Plugin",
				Enabled:             false,
				DefaultToolPolicies: map[string]string{pluginToolName: ToolPolicyAutoRunEverywhere},
				ToolConfigs:         []ToolConfig{{Name: pluginToolName, Policy: ToolPolicyAutoRunEverywhere, Enabled: true}},
			}}},
			origin:      pluginOrigin,
			toolName:    pluginToolName,
			wantPolicy:  ToolPolicyAsk,
			wantEnabled: false,
		},
		{
			name: "unknown plugin origin returns ask false",
			cfg: Config{PluginServers: []PluginServerConfig{{
				PluginID:            pluginID,
				Name:                "Demo Plugin",
				Enabled:             true,
				DefaultToolPolicies: map[string]string{pluginToolName: ToolPolicyAutoRunEverywhere},
			}}},
			origin:      "plugin://com.unknown.other",
			toolName:    pluginToolName,
			wantPolicy:  ToolPolicyAsk,
			wantEnabled: false,
		},
		{
			name: "remote server propagates configured policy",
			cfg: Config{Servers: []ServerConfig{{
				Name:        "Remote",
				Enabled:     true,
				BaseURL:     remoteURL,
				ToolConfigs: []ToolConfig{{Name: remoteToolName, Policy: ToolPolicyAutoRunEverywhere, Enabled: true}},
			}}},
			origin:      remoteURL,
			toolName:    remoteToolName,
			wantPolicy:  ToolPolicyAutoRunEverywhere,
			wantEnabled: true,
		},
		{
			name: "remote namespaced tool matches bare configured policy",
			cfg: Config{Servers: []ServerConfig{{
				Name:        "Remote",
				Enabled:     true,
				BaseURL:     remoteURL,
				ToolConfigs: []ToolConfig{{Name: remoteToolName, Policy: ToolPolicyAutoRunEverywhere, Enabled: true}},
			}}},
			origin:      remoteURL,
			toolName:    "remote__" + remoteToolName,
			wantPolicy:  ToolPolicyAutoRunEverywhere,
			wantEnabled: true,
		},
		{
			name: "embedded server with empty tool configs falls back to vetted seed",
			cfg: Config{EmbeddedServer: EmbeddedServerConfig{
				Enabled:     true,
				ToolConfigs: nil,
			}},
			origin:      EmbeddedClientKey,
			toolName:    seeds[0].Name,
			wantPolicy:  seeds[0].Policy,
			wantEnabled: seeds[0].Enabled,
		},
		{
			name: "embedded backfills seed policy for a tool missing from stored configs",
			cfg: Config{EmbeddedServer: EmbeddedServerConfig{
				Enabled:     true,
				ToolConfigs: []ToolConfig{{Name: "search_posts", Policy: ToolPolicyAutoRunInDM, Enabled: true}},
			}},
			origin:      EmbeddedClientKey,
			toolName:    "read_file",
			wantPolicy:  ToolPolicyAutoRunInDM,
			wantEnabled: true,
		},
		{
			name: "embedded explicit config overrides the vetted seed",
			cfg: Config{EmbeddedServer: EmbeddedServerConfig{
				Enabled:     true,
				ToolConfigs: []ToolConfig{{Name: "read_file", Policy: ToolPolicyAsk, Enabled: false}},
			}},
			origin:      EmbeddedClientKey,
			toolName:    "read_file",
			wantPolicy:  ToolPolicyAsk,
			wantEnabled: false,
		},
		{
			name:        "unknown origin returns ask false",
			cfg:         Config{},
			origin:      "bogus://nowhere",
			toolName:    "x",
			wantPolicy:  ToolPolicyAsk,
			wantEnabled: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			policy, enabled := lookupToolPolicy(tt.cfg, tt.origin, tt.toolName)
			require.Equal(t, tt.wantPolicy, policy)
			require.Equal(t, tt.wantEnabled, enabled)
		})
	}
}

func TestPolicyResolverEffective(t *testing.T) {
	const remoteURL = "https://remote.example.com/mcp"
	const pluginOrigin = "plugin://com.example.demo"

	cfg := Config{
		EmbeddedServer: EmbeddedServerConfig{
			Enabled: true,
			ToolConfigs: []ToolConfig{
				{Name: "read_file", Policy: ToolPolicyAutoRunEverywhere, Enabled: true},
				{Name: "read_post", Policy: ToolPolicyAsk, Enabled: true},
				{Name: "custom_unseeded", Policy: ToolPolicyAutoRunEverywhere, Enabled: true},
				{Name: "disabled_tool", Policy: ToolPolicyAutoRunEverywhere, Enabled: false},
			},
		},
		Servers: []ServerConfig{{
			Name:    "remote",
			Enabled: true,
			BaseURL: remoteURL,
			ToolConfigs: []ToolConfig{
				{Name: "remote_tool", Policy: ToolPolicyAutoRunEverywhere, Enabled: true},
				{Name: "remote_disabled", Policy: ToolPolicyAutoRunEverywhere, Enabled: false},
			},
		}},
		PluginServers: []PluginServerConfig{{
			PluginID: "com.example.demo",
			Name:     "Demo Plugin",
			Enabled:  true,
			DefaultToolPolicies: map[string]string{
				"com_example_demo__default_dm":         ToolPolicyAutoRunInDM,
				"com_example_demo__default_everywhere": ToolPolicyAutoRunEverywhere,
			},
			ToolConfigs: []ToolConfig{
				{Name: "plugin_tool", Policy: ToolPolicyAutoRunEverywhere, Enabled: true},
			},
		}},
	}

	for _, level := range enterprisetest.AllLevels {
		t.Run(level.String(), func(t *testing.T) {
			licensed := level >= enterprise.LevelEnterprise

			policy, enabled := PolicyResolver{Config: cfg, PoliciesLicensed: licensed}.Effective(EmbeddedClientKey, "read_file")
			require.True(t, enabled)
			if licensed {
				require.Equal(t, ToolPolicyAutoRunEverywhere, policy)
			} else {
				require.Equal(t, ToolPolicyAutoRunInDM, policy, "embedded seed policy is used below Enterprise")
			}

			policy, enabled = PolicyResolver{Config: cfg, PoliciesLicensed: licensed}.Effective(EmbeddedClientKey, "read_post")
			require.True(t, enabled)
			require.Equal(t, ToolPolicyAsk, policy, "an admin's narrower policy than the seed holds at every level")

			policy, enabled = PolicyResolver{Config: cfg, PoliciesLicensed: licensed}.Effective(EmbeddedClientKey, "custom_unseeded")
			require.True(t, enabled)
			if licensed {
				require.Equal(t, ToolPolicyAutoRunEverywhere, policy)
			} else {
				require.Equal(t, ToolPolicyAsk, policy, "unseeded embedded tools use ask below Enterprise")
			}

			_, enabled = PolicyResolver{Config: cfg, PoliciesLicensed: licensed}.Effective(EmbeddedClientKey, "disabled_tool")
			require.False(t, enabled, "Enabled=false is honored at every level")

			policy, enabled = PolicyResolver{Config: cfg, PoliciesLicensed: licensed}.Effective(remoteURL, "remote_tool")
			require.True(t, enabled)
			if licensed {
				require.Equal(t, ToolPolicyAutoRunEverywhere, policy)
			} else {
				require.Equal(t, ToolPolicyAsk, policy)
			}

			_, enabled = PolicyResolver{Config: cfg, PoliciesLicensed: licensed}.Effective(remoteURL, "remote_disabled")
			require.False(t, enabled, "remote Enabled=false is honored at every level")

			policy, enabled = PolicyResolver{Config: cfg, PoliciesLicensed: licensed}.Effective(pluginOrigin, "plugin_tool")
			require.True(t, enabled)
			if licensed {
				require.Equal(t, ToolPolicyAutoRunEverywhere, policy)
			} else {
				require.Equal(t, ToolPolicyAsk, policy)
			}

			policy, enabled = PolicyResolver{Config: cfg, PoliciesLicensed: licensed}.Effective(pluginOrigin, "com_example_demo__default_dm")
			require.True(t, enabled)
			if licensed {
				require.Equal(t, ToolPolicyAutoRunInDM, policy, "plugin declared auto_run_in_dm applies at Enterprise+")
			} else {
				require.Equal(t, ToolPolicyAsk, policy, "plugin declared defaults are capped to ask below Enterprise")
			}

			policy, enabled = PolicyResolver{Config: cfg, PoliciesLicensed: licensed}.Effective(pluginOrigin, "com_example_demo__default_everywhere")
			require.True(t, enabled)
			if licensed {
				require.Equal(t, ToolPolicyAutoRunEverywhere, policy, "plugin declared auto_run_everywhere applies at Enterprise+")
			} else {
				require.Equal(t, ToolPolicyAsk, policy, "plugin declared auto_run_everywhere is capped to ask below Enterprise")
			}
		})
	}

	t.Run("turning off a tool stays disabled when policies are available", func(t *testing.T) {
		policy, enabled := PolicyResolver{Config: cfg, PoliciesLicensed: true}.Effective(EmbeddedClientKey, "disabled_tool")
		require.Equal(t, ToolPolicyAutoRunEverywhere, policy)
		require.False(t, enabled)
	})
}

func TestConfigToolPolicyCheckerDefaults(t *testing.T) {
	const remoteURL = "https://mcp.example.com/mcp"
	const figmaURL = "https://mcp.figma.com/mcp"
	pluginOrigin := config.PluginServerOrigin("com.example.plugin")

	cfg := Config{
		Servers: []ServerConfig{
			{Name: "Remote", BaseURL: remoteURL, Enabled: true, ToolConfigs: []ToolConfig{
				{Name: "configured_dm", Policy: ToolPolicyAutoRunInDM, Enabled: true},
				{Name: "configured_disabled", Policy: ToolPolicyAsk, Enabled: false},
				{Name: "toggled_only", Enabled: false},
			}},
			{Name: "Figma", BaseURL: figmaURL, Enabled: true, ToolConfigs: []ToolConfig{
				{Name: "whoami", Enabled: true},
			}},
			{Name: "Off", BaseURL: "https://off.example.com", Enabled: false},
		},
		PluginServers: []PluginServerConfig{
			{
				PluginID: "com.example.plugin",
				Name:     "Plugin",
				Enabled:  true,
				DefaultToolPolicies: map[string]string{
					"com_example_plugin__list_things":           ToolPolicyAutoRunInDM,
					"com_example_plugin__public_info":           ToolPolicyAutoRunEverywhere,
					"com_example_plugin__explicit_ask":          ToolPolicyAutoRunInDM,
					"com_example_plugin__toggled_off_default":   ToolPolicyAutoRunInDM,
					"com_example_plugin__override_only_default": ToolPolicyAutoRunEverywhere,
				},
				ToolConfigs: []ToolConfig{
					{Name: "com_example_plugin__explicit_ask", Policy: ToolPolicyAsk, Enabled: true},
					{Name: "com_example_plugin__explicit_everywhere", Policy: ToolPolicyAutoRunEverywhere, Enabled: true},
					{Name: "com_example_plugin__toggled_off_default", Enabled: false},
					{Name: "com_example_plugin__override_only_default", Enabled: true, RetrievalDescriptionOverride: "Custom summary"},
				},
			},
			{
				PluginID:            "com.example.disabled",
				Name:                "Disabled Plugin",
				Enabled:             false,
				DefaultToolPolicies: map[string]string{"com_example_disabled__list_things": ToolPolicyAutoRunEverywhere},
			},
		},
		EmbeddedServer: EmbeddedServerConfig{ToolConfigs: []ToolConfig{{Name: "read_post", Enabled: true}}},
	}

	tests := []struct {
		name        string
		origin      string
		toolName    string
		licensed    bool
		wantPolicy  string
		wantEnabled bool
	}{
		{"unconfigured remote tool asks", remoteURL, "list_things", true, ToolPolicyAsk, true},
		{"stored policy applies", remoteURL, "configured_dm", true, ToolPolicyAutoRunInDM, true},
		{"namespaced name finds the stored policy", remoteURL, "remote__configured_dm", true, ToolPolicyAutoRunInDM, true},
		{"stored disabled stays disabled", remoteURL, "configured_disabled", true, ToolPolicyAsk, false},
		{"empty stored policy keeps the ask default", remoteURL, "toggled_only", true, ToolPolicyAsk, false},
		{"empty stored policy keeps the vetted seed", figmaURL, "whoami", true, ToolPolicyAutoRunInDM, true},
		{"empty stored embedded policy keeps the seed", EmbeddedClientKey, "read_post", true, ToolPolicyAutoRunInDM, true},
		{"unseeded embedded tool asks", EmbeddedClientKey, "get_file_link", true, ToolPolicyAsk, true},
		{"undeclared plugin tool asks", pluginOrigin, "com_example_plugin__mutate_things", true, ToolPolicyAsk, true},
		{"plugin declared auto_run_in_dm applies when licensed", pluginOrigin, "com_example_plugin__list_things", true, ToolPolicyAutoRunInDM, true},
		{"plugin declared auto_run_everywhere applies when licensed", pluginOrigin, "com_example_plugin__public_info", true, ToolPolicyAutoRunEverywhere, true},
		{"plugin declared default capped to ask when unlicensed", pluginOrigin, "com_example_plugin__list_things", false, ToolPolicyAsk, true},
		{"plugin declared auto_run_everywhere capped to ask when unlicensed", pluginOrigin, "com_example_plugin__public_info", false, ToolPolicyAsk, true},
		{"explicit plugin ask overrides declared default", pluginOrigin, "com_example_plugin__explicit_ask", true, ToolPolicyAsk, true},
		{"explicit plugin auto_run_everywhere overrides undeclared default", pluginOrigin, "com_example_plugin__explicit_everywhere", true, ToolPolicyAutoRunEverywhere, true},
		{"plugin empty policy toggled off keeps declared default and stays disabled", pluginOrigin, "com_example_plugin__toggled_off_default", true, ToolPolicyAutoRunInDM, false},
		{"plugin empty policy with retrieval override keeps declared default", pluginOrigin, "com_example_plugin__override_only_default", true, ToolPolicyAutoRunEverywhere, true},
		{"disabled plugin server never auto-runs even with declared default", config.PluginServerOrigin("com.example.disabled"), "com_example_disabled__list_things", true, ToolPolicyAsk, false},
		{"disabled server never auto-runs", "https://off.example.com", "list_things", true, ToolPolicyAsk, false},
		{"unknown origin never auto-runs", "https://unknown.example.com", "list_things", true, ToolPolicyAsk, false},
		{"unlicensed policies cap stored auto-run", remoteURL, "configured_dm", false, ToolPolicyAsk, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checker := NewConfigToolPolicyChecker(func() Config { return cfg }, func() bool { return tt.licensed })

			policy, enabled := checker.GetToolPolicy(tt.origin, tt.toolName)

			require.Equal(t, tt.wantPolicy, policy)
			require.Equal(t, tt.wantEnabled, enabled)
		})
	}
}

func TestPolicyResolverDefault(t *testing.T) {
	const remoteURL = "https://mcp.example.com/mcp"
	const figmaURL = "https://mcp.figma.com/mcp"

	tests := []struct {
		name     string
		origin   string
		toolName string
		licensed bool
		want     string
	}{
		{"remote tool stays ask", remoteURL, "list_things", true, ToolPolicyAsk},
		{"vetted remote seed defaults to auto_run_in_dm when licensed", figmaURL, "whoami", true, ToolPolicyAutoRunInDM},
		{"vetted remote seed capped to ask when unlicensed", figmaURL, "whoami", false, ToolPolicyAsk},
		{"embedded unseeded tool stays ask", EmbeddedClientKey, "get_file_link", true, ToolPolicyAsk},
		{"embedded seeded read tool defaults to auto_run_in_dm even unlicensed", EmbeddedClientKey, "read_post", false, ToolPolicyAutoRunInDM},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, PolicyResolver{PoliciesLicensed: tt.licensed}.Default(tt.origin, tt.toolName, nil))
		})
	}
}

func TestPolicyResolverPluginDefault(t *testing.T) {
	ps := &PluginServerConfig{
		PluginID: "com.example.plugin",
		DefaultToolPolicies: map[string]string{
			"com_example_plugin__read":       ToolPolicyAutoRunInDM,
			"com_example_plugin__everywhere": ToolPolicyAutoRunEverywhere,
			"com_example_plugin__ask":        ToolPolicyAsk,
			"com_example_plugin__invalid":    "invalid_policy",
			"unprefixed":                     ToolPolicyAutoRunInDM,
		},
	}

	tests := []struct {
		name     string
		ps       *PluginServerConfig
		toolName string
		licensed bool
		want     string
	}{
		{"nil plugin config fails closed to ask", nil, "com_example_plugin__read", true, ToolPolicyAsk},
		{"declared auto_run_in_dm when licensed", ps, "com_example_plugin__read", true, ToolPolicyAutoRunInDM},
		{"declared auto_run_everywhere when licensed", ps, "com_example_plugin__everywhere", true, ToolPolicyAutoRunEverywhere},
		{"declared ask when licensed", ps, "com_example_plugin__ask", true, ToolPolicyAsk},
		{"undeclared tool defaults to ask", ps, "com_example_plugin__other", true, ToolPolicyAsk},
		{"invalid declared policy fails closed to ask", ps, "com_example_plugin__invalid", true, ToolPolicyAsk},
		{"unprefixed key matches prefixed lookup", ps, "com_example_plugin__unprefixed", true, ToolPolicyAutoRunInDM},
		{"declared auto_run_in_dm capped to ask when unlicensed", ps, "com_example_plugin__read", false, ToolPolicyAsk},
		{"declared auto_run_everywhere capped to ask when unlicensed", ps, "com_example_plugin__everywhere", false, ToolPolicyAsk},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, PolicyResolver{PoliciesLicensed: tt.licensed}.Default(config.PluginServerOrigin("com.example.plugin"), tt.toolName, tt.ps))
		})
	}
}

// PolicyResolver.Suggested pre-selects auto_run_in_dm for readOnlyHint tools on
// remote servers when licensed; the vetted seed, the embedded server's curated
// list, plugin servers (which use declared defaults), and the license still win.
func TestPolicyResolverSuggested(t *testing.T) {
	const remoteURL = "https://mcp.example.com/mcp"
	const figmaURL = "https://mcp.figma.com/mcp"

	tests := []struct {
		name         string
		origin       string
		toolName     string
		readOnlyHint bool
		licensed     bool
		want         string
	}{
		{"read-only remote tool suggests auto-run in DMs", remoteURL, "list_things", true, true, ToolPolicyAutoRunInDM},
		{"remote tool without the hint suggests ask", remoteURL, "delete_things", false, true, ToolPolicyAsk},
		{"vetted seed is suggested without the hint", figmaURL, "whoami", false, true, ToolPolicyAutoRunInDM},
		{"plugin origin ignores readOnlyHint", config.PluginServerOrigin("com.example.plugin"), "list_things", true, true, ToolPolicyAsk},
		{"embedded server ignores the hint", EmbeddedClientKey, "get_file_link", true, true, ToolPolicyAsk},
		{"embedded server suggests its seed", EmbeddedClientKey, "read_post", false, true, ToolPolicyAutoRunInDM},
		{"unlicensed policies suggest ask", remoteURL, "list_things", true, false, ToolPolicyAsk},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, PolicyResolver{PoliciesLicensed: tt.licensed}.Suggested(tt.origin, tt.toolName, tt.readOnlyHint, nil))
		})
	}
}

// Runtime approval reads a plugin's declared defaults from the configuration,
// which every node shares; the tool views must report the same default even
// when this node's live registration holds another copy.
func TestPolicyResolverPluginDefaultsFollowConfig(t *testing.T) {
	const tool = "com_example_plugin__read"
	origin := config.PluginServerOrigin("com.example.plugin")
	stored := PluginServerConfig{
		PluginID:            "com.example.plugin",
		Enabled:             true,
		DefaultToolPolicies: map[string]string{tool: ToolPolicyAutoRunInDM},
	}
	live := stored
	live.DefaultToolPolicies = map[string]string{tool: ToolPolicyAsk}

	tests := []struct {
		name string
		cfg  Config
		want string
	}{
		{name: "configuration row wins over the live copy", cfg: Config{PluginServers: []PluginServerConfig{stored}}, want: ToolPolicyAutoRunInDM},
		{name: "live registration before its row exists", cfg: Config{}, want: ToolPolicyAsk},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolver := PolicyResolver{Config: tt.cfg, PoliciesLicensed: true}
			require.Equal(t, tt.want, resolver.Default(origin, tool, &live))
			// The user's tool list sees the runtime name, namespaced by server.
			policy, _ := resolver.EffectiveForServer(&ServerConfig{Name: "Plugin", Enabled: true, BaseURL: origin}, &live, llm.NamespaceMCPToolName("plugin", tool))
			require.Equal(t, tt.want, policy)
			if len(tt.cfg.PluginServers) > 0 {
				runtimePolicy, _ := resolver.Effective(origin, tool)
				require.Equal(t, policy, runtimePolicy, "the view must match runtime approval")
			}
		})
	}
}
