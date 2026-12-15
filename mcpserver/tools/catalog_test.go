// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestToolCatalogNoDuplicateNames guards against accidental duplicate tool
// registrations across the (now large) catalog, in both production and dev mode.
func TestToolCatalogNoDuplicateNames(t *testing.T) {
	for _, devMode := range []bool{false, true} {
		provider := &MattermostToolProvider{
			logger:         &testLogger{t: t},
			accessMode:     AccessModeRemote,
			devMode:        devMode,
			pluginBackends: allStubPluginBackends(),
		}

		seen := make(map[string]bool)
		for _, name := range provider.ToolNames() {
			require.False(t, seen[name], "duplicate tool name %q (devMode=%t)", name, devMode)
			seen[name] = true
		}
	}
}

// TestToolCatalogContainsExpectedFamilies verifies a representative tool from
// each new domain family is registered, so a missing group wiring is caught.
func TestToolCatalogContainsExpectedFamilies(t *testing.T) {
	provider := &MattermostToolProvider{
		logger:         &testLogger{t: t},
		accessMode:     AccessModeRemote,
		pluginBackends: allStubPluginBackends(),
	}

	names := make(map[string]bool)
	for _, name := range provider.ToolNames() {
		names[name] = true
	}

	expected := []string{
		// modifications
		"add_channel_member", "add_team_member",
		// posts & scheduled
		"get_post_info", "update_post", "pin_post", "save_post", "unsave_post",
		"acknowledge_post", "unacknowledge_post", "get_post_acknowledgements",
		"create_scheduled_post", "set_post_reminder",
		// drafts
		"list_drafts", "create_draft", "delete_draft",
		// reactions & emoji
		"get_post_reactions", "add_reaction", "list_custom_emoji",
		// threads & unread
		"get_threads", "get_mentions", "get_unread_counts", "mark_channel_read", "set_thread_follow",
		"mark_thread_read", "mark_all_threads_read",
		// channels
		"get_channel_stats", "search_channels", "update_channel", "archive_channel", "convert_channel_privacy",
		// channel members & settings
		"get_channel_member", "add_channel_members", "set_channel_mute", "set_channel_favorite", "update_channel_notify_props",
		// sidebar
		"create_sidebar_category", "update_sidebar_category", "delete_sidebar_category", "reorder_sidebar_categories",
		// bookmarks
		"list_channel_bookmarks", "create_channel_bookmark",
		// users & profiles
		"get_me", "get_user", "get_user_by_username", "get_users_by_ids", "list_cpa_fields", "update_user",
		"update_user_cpa_values", "get_user_preferences", "update_user_preferences",
		// status
		"get_user_status", "set_status", "set_dnd", "set_custom_status", "clear_custom_status",
		// teams
		"create_team", "get_team_member", "get_team_stats", "search_teams", "invite_users_to_team", "invite_guests_to_team",
		"update_team", "archive_team", "regenerate_team_invite_id",
		// files
		"get_file_info", "get_post_files", "get_file_link", "search_files", "upload_file",
		// integrations
		"get_bot", "list_bots", "list_incoming_webhooks", "list_outgoing_webhooks",
		// groups
		"get_group_info", "list_groups", "get_users_in_group_channels", "get_group_members", "list_group_syncables",
		"create_group", "update_group", "delete_group", "add_group_members", "remove_group_members",
		"link_group_syncable", "unlink_group_syncable",
		// roles
		"get_role", "get_channel_moderations", "update_channel_moderations", "update_channel_member_roles", "update_team_member_roles",
		// agents & versioning
		"list_agents", "get_agent", "create_agent", "update_agent", "delete_agent",
		"list_ai_services", "list_service_models",
		"list_agent_versions", "get_agent_version", "restore_agent_version", "delete_agent_versions",
		// channel auto-reply
		"get_channel_autoreply", "set_channel_autoreply",
		// AI conversations
		"list_ai_conversations", "get_ai_conversation", "rename_ai_conversation", "archive_ai_conversation",
		// skills
		"list_skills", "get_skill", "create_skill", "update_skill", "delete_skill", "set_skill_pin", "render_skill",
	}

	for _, name := range expected {
		assert.True(t, names[name], "expected tool %q to be registered", name)
	}
}

func TestToolCatalogOmitsPluginBackedToolsWhenServicesUnset(t *testing.T) {
	provider := &MattermostToolProvider{
		logger:     &testLogger{t: t},
		accessMode: AccessModeRemote,
	}
	names := make(map[string]bool)
	for _, name := range provider.ToolNames() {
		names[name] = true
	}

	assert.True(t, names["list_agents"], "legacy list_agents remains available without AgentsService")
	for _, omitted := range []string{
		"get_agent", "create_agent", "list_ai_services", "list_agent_versions",
		"get_channel_autoreply", "set_channel_autoreply",
		"list_ai_conversations", "get_ai_conversation",
		"list_skills", "create_skill", "render_skill",
	} {
		assert.False(t, names[omitted], "tool %q must be omitted when its plugin service is nil", omitted)
	}
}
