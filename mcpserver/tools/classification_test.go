// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"context"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	mcppkg "github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// expectedToolReadOnly is the explicit classification of every built-in MCP
// tool: true means read-only. A newly added tool without a row fails the test.
var expectedToolReadOnly = map[string]bool{
	// posts
	"read_post":                 true,
	"create_post":               false,
	"dm":                        false,
	"group_message":             false,
	"get_post_info":             true,
	"list_pinned_posts":         true,
	"list_saved_posts":          true,
	"update_post":               false,
	"delete_post":               false,
	"pin_post":                  false,
	"unpin_post":                false,
	"save_post":                 false,
	"unsave_post":               false,
	"acknowledge_post":          false,
	"unacknowledge_post":        false,
	"get_post_acknowledgements": true,
	"create_post_as_user":       false, // dev

	// scheduled posts
	"list_scheduled_posts":  true,
	"create_scheduled_post": false,
	"update_scheduled_post": false,
	"delete_scheduled_post": false,
	"set_post_reminder":     false,

	// drafts
	"list_drafts":  true,
	"create_draft": false,
	"delete_draft": false,

	// reactions
	"get_post_reactions":  true,
	"list_custom_emoji":   true,
	"search_custom_emoji": true,
	"add_reaction":        false,
	"remove_reaction":     false,

	// threads
	"get_threads":             true,
	"get_mentions":            true,
	"get_unread_counts":       true,
	"get_channel_unread":      true,
	"get_posts_around_unread": true,
	"mark_channel_read":       false,
	"mark_channels_viewed":    false,
	"mark_post_unread":        false,
	"set_thread_follow":       false,
	"mark_thread_read":        false,
	"mark_all_threads_read":   false,

	// channels
	"read_channel":              true,
	"create_channel":            false,
	"get_channel_info":          true,
	"get_channel_members":       true,
	"add_channel_member":        false,
	"get_user_channels":         true,
	"get_channel_stats":         true,
	"get_channel_member_counts": true,
	"search_channels":           true,
	"list_team_channels":        true,
	"list_archived_channels":    true,
	"update_channel":            false,
	"archive_channel":           false,
	"restore_channel":           false,
	"convert_channel_privacy":   false,

	// channel members
	"get_channel_member":            true,
	"get_channel_members_by_ids":    true,
	"get_channel_members_by_status": true,
	"get_user_channel_memberships":  true,
	"get_users_not_in_channel":      true,
	"search_users_in_channel":       true,
	"list_sidebar_categories":       true,
	"add_channel_members":           false,
	"remove_channel_member":         false,
	"set_channel_mute":              false,
	"set_channel_favorite":          false,
	"update_channel_notify_props":   false,

	// sidebar
	"create_sidebar_category":    false,
	"update_sidebar_category":    false,
	"delete_sidebar_category":    false,
	"reorder_sidebar_categories": false,

	// bookmarks
	"list_channel_bookmarks":  true,
	"create_channel_bookmark": false,
	"update_channel_bookmark": false,
	"delete_channel_bookmark": false,

	// users
	"get_me":                  true,
	"get_user":                true,
	"get_user_by_username":    true,
	"get_user_by_email":       true,
	"get_users_by_ids":        true,
	"get_users_by_usernames":  true,
	"get_user_stats":          true,
	"get_user_cpa_values":     true,
	"list_cpa_fields":         true,
	"update_user":             false,
	"update_user_cpa_values":  false,
	"get_user_preferences":    true,
	"update_user_preferences": false,
	"create_user":             false, // dev

	// status
	"get_user_status":        true,
	"get_users_statuses":     true,
	"get_user_custom_status": true,
	"set_status":             false,
	"set_dnd":                false,
	"set_custom_status":      false,
	"clear_custom_status":    false,

	// teams
	"get_team_info":                     true,
	"get_team_members":                  true,
	"add_team_member":                   false,
	"get_team_member":                   true,
	"get_team_stats":                    true,
	"get_user_teams":                    true,
	"get_users_in_team":                 true,
	"get_users_not_in_team":             true,
	"get_new_users_in_team":             true,
	"get_dm_common_teams":               true,
	"search_teams":                      true,
	"search_users_in_team":              true,
	"add_team_members":                  false,
	"remove_team_member":                false,
	"update_team":                       false,
	"archive_team":                      false,
	"regenerate_team_invite_id":         false,
	"invite_users_to_team":              false,
	"invite_users_to_team_and_channels": false,
	"invite_guests_to_team":             false,
	"create_team":                       false,

	// search
	"search_posts": true,
	"search_users": true,

	// files
	"read_file":      true,
	"get_file_info":  true,
	"get_post_files": true,
	"get_file_link":  true,
	"search_files":   true,
	"upload_file":    false,

	// integrations
	"get_bot":                true,
	"list_bots":              true,
	"list_incoming_webhooks": true,
	"list_outgoing_webhooks": true,

	// groups
	"get_group_info":              true,
	"list_groups":                 true,
	"get_user_groups":             true,
	"get_channel_groups":          true,
	"get_team_groups":             true,
	"get_users_in_group_channels": true,
	"get_group_members":           true,
	"list_group_syncables":        true,
	"create_group":                false,
	"update_group":                false,
	"delete_group":                false,
	"add_group_members":           false,
	"remove_group_members":        false,
	"link_group_syncable":         false,
	"unlink_group_syncable":       false,

	// roles
	"get_role":                    true,
	"get_channel_moderations":     true,
	"update_channel_moderations":  false,
	"update_channel_member_roles": false,
	"update_team_member_roles":    false,

	// agents & versioning
	"list_agents":           true,
	"get_agent":             true,
	"create_agent":          false,
	"update_agent":          false,
	"delete_agent":          false,
	"list_ai_services":      true,
	"list_service_models":   true,
	"list_agent_versions":   true,
	"get_agent_version":     true,
	"restore_agent_version": false,
	"delete_agent_versions": false,

	// channel auto-reply
	"get_channel_autoreply": true,
	"set_channel_autoreply": false,

	// AI conversations
	"list_ai_conversations":   true,
	"get_ai_conversation":     true,
	"rename_ai_conversation":  false,
	"archive_ai_conversation": false,

	// skills
	"list_skills":   true,
	"get_skill":     true,
	"create_skill":  false,
	"update_skill":  false,
	"delete_skill":  false,
	"set_skill_pin": false,
	"render_skill":  true,
}

func allStubPluginBackends() PluginBackends {
	return PluginBackends{
		Agents:        &fakeAgentBackend{},
		AutoReply:     &fakeAutoReplyBackend{},
		Conversations: &fakeConversationBackend{},
		Skills:        &fakeSkillBackend{},
	}
}

func TestMCPToolClassification(t *testing.T) {
	seen := map[string]bool{}
	for _, devMode := range []bool{false, true} {
		provider := &MattermostToolProvider{
			logger:         &testLogger{t: t},
			accessMode:     AccessModeRemote,
			devMode:        devMode,
			pluginBackends: allStubPluginBackends(),
		}
		for _, tool := range provider.mcpTools() {
			want, ok := expectedToolReadOnly[tool.Name]
			require.True(t, ok, "missing expected classification row for %q (devMode=%t); add it to expectedToolReadOnly", tool.Name, devMode)
			assert.Equal(t, want, tool.ReadOnly, "ReadOnly mismatch for %q (devMode=%t)", tool.Name, devMode)
			seen[tool.Name] = true
		}
	}
	for name := range expectedToolReadOnly {
		assert.True(t, seen[name], "expected tool %q was not returned by mcpTools() with dev mode on or off", name)
	}
}

// scopedSupportedReadTools are the read-only tools that work under a scoped
// session, as audited against the scoped route allowlist. Every read-only tool
// is in this set or in scopedUnsupportedTools, so a new tool must be classified.
var scopedSupportedReadTools = map[string]bool{
	"read_channel": true, "get_channel_info": true, "search_channels": true, "list_team_channels": true,
	"get_channel_stats": true, "read_post": true, "list_pinned_posts": true, "get_post_acknowledgements": true,
	"get_post_reactions": true, "get_mentions": true, "search_posts": true, "search_users": true,
	"search_files": true, "read_file": true, "get_file_info": true, "get_post_files": true,
	"get_team_info": true, "search_teams": true, "get_me": true,
	"get_user": true, "get_user_custom_status": true, "get_user_by_username": true,
	"get_users_by_ids": true, "get_users_by_usernames": true,
}

func TestMCPToolScopedSupportClassification(t *testing.T) {
	provider := &MattermostToolProvider{
		logger:         &testLogger{t: t},
		accessMode:     AccessModeRemote,
		devMode:        true,
		pluginBackends: allStubPluginBackends(),
	}
	seen := map[string]bool{}
	for _, tool := range provider.mcpTools() {
		seen[tool.Name] = true
		_, unsupported := scopedUnsupportedTools[tool.Name]
		assert.Equal(t, unsupported, tool.ScopedUnsupported, "ScopedUnsupported mismatch for %q", tool.Name)
		if !tool.ReadOnly {
			assert.False(t, unsupported, "%q is state-changing, so a scoped catalog drops it already; remove it from scopedUnsupportedTools", tool.Name)
			continue
		}
		assert.NotEqual(t, unsupported, scopedSupportedReadTools[tool.Name], "read-only tool %q must be in exactly one of scopedUnsupportedTools and scopedSupportedReadTools", tool.Name)
	}
	for name := range scopedUnsupportedTools {
		assert.True(t, seen[name], "scopedUnsupportedTools lists %q, which no tool has", name)
	}
	for name := range scopedSupportedReadTools {
		assert.True(t, seen[name], "scopedSupportedReadTools lists %q, which no tool has", name)
	}
}

func TestScopedUnsupportedToolsAreMarkedOverMCP(t *testing.T) {
	// The marker has to survive the trip over MCP, which is how the plugin reads it.
	provider := &MattermostToolProvider{logger: &testLogger{t: t}, accessMode: AccessModeRemote}
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	provider.ProvideTools(server)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx := context.Background()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })

	listed, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	require.NotEmpty(t, listed.Tools)
	for _, tool := range listed.Tools {
		_, unsupported := scopedUnsupportedTools[tool.Name]
		assert.Equal(t, unsupported, tool.Meta[llm.ScopedUnsupportedMetaKey] == true, "tool %q", tool.Name)
	}
}

// TestVettedEmbeddedToolsAreReadOnly keeps the auto-run seed in step with the
// registry: a seeded name that no tool has silently drops a default, and a
// seeded state-changing tool would auto-run a write in DMs without asking.
func TestVettedEmbeddedToolsAreReadOnly(t *testing.T) {
	provider := &MattermostToolProvider{
		logger:         &testLogger{t: t},
		accessMode:     AccessModeRemote,
		pluginBackends: allStubPluginBackends(),
	}
	readOnly := map[string]bool{}
	for _, tool := range provider.mcpTools() {
		readOnly[tool.Name] = tool.ReadOnly
	}

	seed := mcppkg.SeedVettedToolConfigs(mcppkg.EmbeddedClientKey)
	require.NotEmpty(t, seed)
	for _, vetted := range seed {
		isReadOnly, registered := readOnly[vetted.Name]
		assert.True(t, registered, "the vetted seed lists %q, which no built-in tool has", vetted.Name)
		assert.True(t, isReadOnly, "the vetted seed auto-runs %q, which changes state", vetted.Name)
	}
}
