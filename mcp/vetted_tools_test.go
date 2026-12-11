// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSeedVettedToolConfigs(t *testing.T) {
	tests := []struct {
		name      string
		baseURL   string
		wantCount int
		wantNil   bool
	}{
		{
			name:      "Atlassian seeds 20 read tools",
			baseURL:   "https://mcp.atlassian.com/v1/mcp",
			wantCount: 20,
		},
		{
			// GitHub annotates its read tools, so it relies on readOnlyHint.
			name:    "GitHub has no seed",
			baseURL: "https://api.githubcopilot.com/mcp/",
			wantNil: true,
		},
		{
			name:      "Figma seeds 8 read tools",
			baseURL:   "https://mcp.figma.com/mcp",
			wantCount: 8,
		},
		{
			name:      "Mattermost seeds 84 read tools",
			baseURL:   EmbeddedClientKey,
			wantCount: 84,
		},
		{
			name:    "unknown host returns nil",
			baseURL: "https://unknown.example.com/mcp",
			wantNil: true,
		},
		{
			name:    "remote mattermost hostname returns nil",
			baseURL: "https://mattermost/mcp",
			wantNil: true,
		},
		{
			name:    "remote mattermost subdomain returns nil",
			baseURL: "https://evil.mattermost/mcp",
			wantNil: true,
		},
		{
			name:    "empty URL returns nil",
			baseURL: "",
			wantNil: true,
		},
		{
			name:    "invalid URL returns nil",
			baseURL: "://bad-url",
			wantNil: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SeedVettedToolConfigs(tt.baseURL)

			if tt.wantNil {
				require.Nil(t, got)
				return
			}

			require.Len(t, got, tt.wantCount)
			for _, cfg := range got {
				require.True(t, cfg.Enabled)
				require.Equal(t, ToolPolicyAutoRunInDM, cfg.Policy)
				require.NotEmpty(t, cfg.Name)
			}
		})
	}
}

func TestSeedVettedToolConfigsSpotChecks(t *testing.T) {
	t.Run("Atlassian", func(t *testing.T) {
		configs := SeedVettedToolConfigs("https://mcp.atlassian.com/v1/mcp")
		requireToolConfig(t, configs, "getJiraIssue", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "search", ToolPolicyAutoRunInDM, true)
		requireNoToolConfig(t, configs, "createJiraIssue")
	})

	t.Run("Figma", func(t *testing.T) {
		configs := SeedVettedToolConfigs("https://mcp.figma.com/mcp")
		requireToolConfig(t, configs, "get_design_context", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "whoami", ToolPolicyAutoRunInDM, true)
		requireNoToolConfig(t, configs, "generate_diagram")
	})

	t.Run("Mattermost", func(t *testing.T) {
		configs := SeedVettedToolConfigs(EmbeddedClientKey)
		requireToolConfig(t, configs, "search_posts", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "search_users", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "read_file", ToolPolicyAutoRunInDM, true)
		// New read-only tools added to the catalog also auto-run in DMs.
		requireToolConfig(t, configs, "get_post_info", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "get_user", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "get_channel_member", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "search_files", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "get_user_preferences", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "get_post_acknowledgements", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "get_group_members", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "list_group_syncables", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "get_agent", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "list_ai_services", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "list_service_models", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "list_agent_versions", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "get_agent_version", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "get_channel_autoreply", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "list_ai_conversations", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "get_ai_conversation", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "list_skills", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "get_skill", ToolPolicyAutoRunInDM, true)
		requireToolConfig(t, configs, "render_skill", ToolPolicyAutoRunInDM, true)
		// Write tools are never seeded.
		requireNoToolConfig(t, configs, "create_post")
		requireNoToolConfig(t, configs, "update_user")
		requireNoToolConfig(t, configs, "create_group")
		requireNoToolConfig(t, configs, "update_group")
		requireNoToolConfig(t, configs, "delete_group")
		requireNoToolConfig(t, configs, "set_custom_status")
		requireNoToolConfig(t, configs, "create_sidebar_category")
		requireNoToolConfig(t, configs, "archive_team")
		requireNoToolConfig(t, configs, "create_agent")
		requireNoToolConfig(t, configs, "update_agent")
		requireNoToolConfig(t, configs, "delete_agent")
		requireNoToolConfig(t, configs, "restore_agent_version")
		requireNoToolConfig(t, configs, "delete_agent_versions")
		requireNoToolConfig(t, configs, "set_channel_autoreply")
		requireNoToolConfig(t, configs, "rename_ai_conversation")
		requireNoToolConfig(t, configs, "archive_ai_conversation")
		requireNoToolConfig(t, configs, "create_skill")
		requireNoToolConfig(t, configs, "update_skill")
		requireNoToolConfig(t, configs, "delete_skill")
		requireNoToolConfig(t, configs, "set_skill_pin")
		// Credential-exposing reads stay at the runtime default (policy="ask").
		requireNoToolConfig(t, configs, "get_file_link")
		requireNoToolConfig(t, configs, "list_incoming_webhooks")
		requireNoToolConfig(t, configs, "list_outgoing_webhooks")
	})
}

func TestMergeSeedConfigs(t *testing.T) {
	tests := []struct {
		name   string
		stored []ToolConfig
		seed   []ToolConfig
		want   []ToolConfig
	}{
		{
			name:   "empty stored returns the seed",
			stored: nil,
			seed:   []ToolConfig{{Name: "read_file", Policy: ToolPolicyAutoRunInDM, Enabled: true}},
			want:   []ToolConfig{{Name: "read_file", Policy: ToolPolicyAutoRunInDM, Enabled: true}},
		},
		{
			name:   "tool missing from stored is appended from the seed",
			stored: []ToolConfig{{Name: "search_posts", Policy: ToolPolicyAutoRunInDM, Enabled: true}},
			seed:   []ToolConfig{{Name: "read_file", Policy: ToolPolicyAutoRunInDM, Enabled: true}},
			want: []ToolConfig{
				{Name: "search_posts", Policy: ToolPolicyAutoRunInDM, Enabled: true},
				{Name: "read_file", Policy: ToolPolicyAutoRunInDM, Enabled: true},
			},
		},
		{
			// Conflicting non-default values on both sides prove the stored
			// entry wins (rather than coinciding with the unconfigured default)
			// and that no duplicate read_file reaches last-match-wins resolution.
			name:   "stored entry wins over a conflicting seed entry",
			stored: []ToolConfig{{Name: "read_file", Policy: ToolPolicyAutoRunEverywhere, Enabled: false}},
			seed:   []ToolConfig{{Name: "read_file", Policy: ToolPolicyAutoRunInDM, Enabled: true}},
			want:   []ToolConfig{{Name: "read_file", Policy: ToolPolicyAutoRunEverywhere, Enabled: false}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Callers pass the live config slice as stored, so the merge must
			// not mutate its inputs.
			storedBefore := append([]ToolConfig(nil), tt.stored...)
			seedBefore := append([]ToolConfig(nil), tt.seed...)

			got := mergeSeedConfigs(tt.stored, tt.seed)

			require.Equal(t, tt.want, got)
			require.Equal(t, storedBefore, tt.stored)
			require.Equal(t, seedBefore, tt.seed)
		})
	}
}

func requireToolConfig(t *testing.T, configs []ToolConfig, name, policy string, enabled bool) {
	t.Helper()

	for _, cfg := range configs {
		if cfg.Name == name {
			require.Equal(t, policy, cfg.Policy)
			require.Equal(t, enabled, cfg.Enabled)
			return
		}
	}

	t.Fatalf("expected tool config for %q", name)
}

func requireNoToolConfig(t *testing.T, configs []ToolConfig, name string) {
	t.Helper()

	for _, cfg := range configs {
		if cfg.Name == name {
			t.Fatalf("did not expect tool config for %q", name)
		}
	}
}
