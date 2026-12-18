// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"net/url"
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// IsRemoteServerOrigin reports whether an MCP server origin points at a
// remote/external server. Built-in tools carry an empty origin and the
// embedded Mattermost server uses EmbeddedClientKey; neither counts as
// remote. Every other origin — remote HTTP servers and plugin-registered
// servers — belongs to the licensed "MCP Support" feature.
func IsRemoteServerOrigin(origin string) bool {
	origin = llm.NormalizeMCPServerOrigin(origin)
	return origin != "" && origin != EmbeddedClientKey
}

// SeedVettedToolConfigs returns one-time seed tool configs for vetted MCP hosts.
//
// Only Mattermost-curated READ-only tools are seeded, enabled with policy
// auto_run_in_dm. Non-READ tools are intentionally not persisted here; tools
// without config fall back to DefaultToolPolicy (or the plugin's declared
// default), enabled=true, until an admin explicitly configures them. Servers
// that annotate their read tools with readOnlyHint, such as GitHub's, need no
// seed.
func SeedVettedToolConfigs(baseURL string) []ToolConfig {
	return cloneToolConfigs(vettedSeedToolConfigs(baseURL))
}

// vettedSeedToolConfigs returns the shared seed for baseURL, which callers
// must not modify; SeedVettedToolConfigs returns a copy.
func vettedSeedToolConfigs(baseURL string) []ToolConfig {
	if baseURL == EmbeddedClientKey {
		return mattermostVettedToolConfigs
	}

	host, ok := vettedHostFromBaseURL(baseURL)
	if !ok {
		return nil
	}

	switch {
	case host == "mcp.atlassian.com" || strings.HasSuffix(host, ".mcp.atlassian.com"):
		return atlassianVettedToolConfigs
	case host == "mcp.figma.com" || strings.HasSuffix(host, ".mcp.figma.com"):
		return figmaVettedToolConfigs
	default:
		return nil
	}
}

// vettedSeedPolicy returns the seed policy of toolName on baseURL, if the
// seed has one, without copying the seed. Policy resolution runs it for
// every tool of every request.
func vettedSeedPolicy(baseURL, toolName string) (string, bool) {
	for _, seed := range vettedSeedToolConfigs(baseURL) {
		if seed.Name == toolName {
			return seed.Policy, true
		}
	}
	return "", false
}

func vettedHostFromBaseURL(baseURL string) (string, bool) {
	if baseURL == "" {
		return "", false
	}

	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" {
		return "", false
	}

	host := u.Hostname()
	if host == "" {
		return "", false
	}

	return host, true
}

func cloneToolConfigs(src []ToolConfig) []ToolConfig {
	if len(src) == 0 {
		return nil
	}

	dst := make([]ToolConfig, len(src))
	copy(dst, src)
	return dst
}

// mergeSeedConfigs appends seed entries for tool names missing from stored, so
// stored entries win. Inputs are not mutated.
func mergeSeedConfigs(stored, seed []ToolConfig) []ToolConfig {
	if len(stored) == 0 {
		return seed
	}

	present := make(map[string]bool, len(stored))
	merged := make([]ToolConfig, 0, len(stored)+len(seed))
	for _, tc := range stored {
		present[tc.Name] = true
		merged = append(merged, tc)
	}
	for _, tc := range seed {
		if !present[tc.Name] {
			merged = append(merged, tc)
		}
	}
	return merged
}

func autoRunInDMToolConfigs(toolNames []string) []ToolConfig {
	configs := make([]ToolConfig, 0, len(toolNames))
	for _, toolName := range toolNames {
		configs = append(configs, ToolConfig{
			Name:    toolName,
			Policy:  ToolPolicyAutoRunInDM,
			Enabled: true,
		})
	}
	return configs
}

var atlassianVettedToolConfigs = autoRunInDMToolConfigs([]string{
	"search",
	"fetch",
	"atlassianUserInfo",
	"getAccessibleAtlassianResources",
	"getConfluenceSpaces",
	"getConfluencePage",
	"getPagesInConfluenceSpace",
	"getConfluencePageAncestors",
	"getConfluencePageDescendants",
	"getConfluencePageFooterComments",
	"getConfluencePageInlineComments",
	"searchConfluenceUsingCql",
	"getJiraIssue",
	"getJiraIssueRemoteIssueLinks",
	"getTransitionsForJiraIssue",
	"getVisibleJiraProjects",
	"getJiraProjectIssueTypesMetadata",
	"getJiraIssueTypeMetaWithFields",
	"lookupJiraAccountId",
	"searchJiraIssuesUsingJql",
})

var figmaVettedToolConfigs = autoRunInDMToolConfigs([]string{
	"get_design_context",
	"get_metadata",
	"get_screenshot",
	"get_variable_defs",
	"get_figjam",
	"get_code_connect_map",
	"get_code_connect_suggestions",
	"whoami",
})

// Read-only Mattermost tools auto-run in DMs but ask in channels, where results
// are visible to everyone. Every tool here is a caller-scoped read that only
// returns data the requesting user can already access, so auto-running it in a
// private DM surfaces nothing new to that user.
//
// Deliberately excluded (left at the runtime default of policy="ask"):
//   - get_file_link mints a public, unauthenticated bypass link for a file.
//   - list_incoming_webhooks / list_outgoing_webhooks surface webhook IDs and
//     tokens that are effectively posting credentials.
//   - list_service_models makes outbound HTTP calls to configured LLM providers
//     using admin credentials.
//   - list_agents, get_agent, list_agent_versions, get_agent_version,
//     list_ai_conversations, get_ai_conversation, render_skill,
//     get_user_preferences, and list_drafts are likewise not seeded because
//     they expose private configuration, prompt instructions, or history.
//
// GitHub has no seed here, so its tools default to ask. Its read tools,
// including code scanning, Dependabot, secret scanning, and security advisory
// reads, are only suggested as auto_run_in_dm from their readOnlyHint during
// review and take effect once an admin saves them, so admins must check them
// before accepting.
var mattermostVettedToolConfigs = autoRunInDMToolConfigs([]string{
	// Posts & scheduled posts
	"read_post",
	"get_post_info",
	"get_post_acknowledgements",
	"list_pinned_posts",
	"list_saved_posts",
	"list_scheduled_posts",

	// Reactions & emoji
	"get_post_reactions",
	"list_custom_emoji",
	"search_custom_emoji",

	// Threads & unread
	"get_threads",
	"get_mentions",
	"get_unread_counts",
	"get_posts_around_unread",
	"get_channel_unread",
	"list_sidebar_categories",

	// Channels
	"read_channel",
	"get_channel_info",
	"get_channel_stats",
	"get_channel_member_counts",
	"search_channels",
	"list_team_channels",
	"list_archived_channels",

	// Channel members & bookmarks
	"get_channel_members",
	"get_channel_member",
	"get_channel_members_by_ids",
	"get_channel_members_by_status",
	"get_users_not_in_channel",
	"search_users_in_channel",
	"get_user_channel_memberships",
	"list_channel_bookmarks",

	// Users & profiles
	"get_me",
	"get_user",
	"get_user_by_username",
	"get_user_by_email",
	"get_users_by_ids",
	"get_users_by_usernames",
	"get_user_stats",
	"get_user_channels",
	"list_cpa_fields",
	"get_user_cpa_values",

	// Status & presence
	"get_user_status",
	"get_users_statuses",
	"get_user_custom_status",

	// Teams
	"get_team_info",
	"get_team_members",
	"get_team_member",
	"get_team_stats",
	"search_teams",
	"get_users_in_team",
	"get_users_not_in_team",
	"get_new_users_in_team",
	"get_dm_common_teams",
	"get_user_teams",
	"search_users_in_team",

	// Search & files. read_file only checks the caller's own access, so it stays
	// auto-run-in-DM (not auto-run-everywhere): auto-running it in a channel
	// could surface a file the channel can't see.
	"search_posts",
	"search_users",
	"search_files",
	"get_file_info",
	"get_post_files",
	"read_file",

	// Integrations
	"get_bot",
	"list_bots",

	// Groups
	"get_group_info",
	"list_groups",
	"get_channel_groups",
	"get_team_groups",
	"get_user_groups",
	"get_users_in_group_channels",
	"get_group_members",
	"list_group_syncables",

	// Roles
	"get_role",
	"get_channel_moderations",

	// AI services, auto-reply, and skills
	"list_ai_services",
	"get_channel_autoreply",
	"list_skills",
	"get_skill",
})
