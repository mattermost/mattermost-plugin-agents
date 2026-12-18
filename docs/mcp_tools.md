# Mattermost MCP tool reference

The 172 tools of the built-in Mattermost MCP server, each marked read-only or state-changing. 89 are read-only and 83 change state. The count includes `upload_file`, which works only on the standalone stdio server, so 171 are usable by agents in Mattermost and over HTTP. The same tools serve agents inside Mattermost and, when an admin enables the HTTP endpoint, external MCP clients. See [Mattermost MCP server](mcp_server.md) for connecting a client.

## How the tools behave

- **Every call runs as the signed-in user.** A tool returns only what that user can see, and acts only where that user may. Channel membership, team membership, and roles apply.
- **Read-only tools work at every license level.** The tools that change state need an Enterprise license. Below that, they're missing from the tool list, and a call returns a licensing message. Some individual capabilities (such as channel auto-reply or shared skills) enforce their own license level.
- **Approval.** For agents inside Mattermost, most read-only tools default to **Auto Run (DM)** and the rest ask. See [Connect agents to MCP servers](mcp_integrations.md#enable-and-approve-tools). External clients aren't covered by Mattermost approval policies. The client decides how to confirm calls.
- **Bulk ID limits.** List arguments that carry Mattermost IDs (such as `user_ids`, `channel_ids`, `team_ids`, `category_ids`, `preferences`, and `group_message` `usernames`) accept at most 50 items per call. For bulk membership updates, split larger lists across multiple calls; for `update_sidebar_category`, use `add_channel_ids` or `remove_channel_ids` instead of replacing more than 50 channels at once.
- **Strict argument validation.** Tool calls must use exact schema-defined lowercase parameter names with no duplicate or unknown keys. Calls with mismatched casing, extra properties, or lists over the 50-item limit are rejected before execution.
- **Discovery.** With dynamic tool loading on, agents find tools with `search_tools` and load them with `load_tool`, instead of receiving every schema at once.
- **Posts the server creates are marked as AI-generated.**
- **File attachments.** Post, thread, draft, and scheduled post read tools list each attached file's name, File ID, MIME type, and size, so attachment-only posts are visible. Pass a File ID to `read_file` to read plain text or extracted document content. Attachments withheld by file-access policy appear as unavailable without naming the file.
- **Plugin tools aren't listed here.** Tools from plugin-registered MCP servers are configured separately. See [Connect agents to MCP servers](mcp_integrations.md#plugin-registered-mcp-servers).
- **Plugin-backed tools.** Tools under **Skills**, **Agents and versioning** (except `list_agents`), **Channel auto-reply**, and **AI conversations** run in-process inside the plugin and are available to Mattermost agents and external clients using `/plugins/mattermost-ai/mcp-server/mcp`. They aren't exposed by the standalone development binary.
- **Development tools.** Two more tools, `create_post_as_user` and `create_user`, exist only on the standalone development server. They're not available in the embedded server or over HTTP.

## Posts and messages

| Tool | Type | What it does |
|---|---|---|
| `read_post` | Read-only | Read a specific post and its thread from Mattermost |
| `get_post_info` | Read-only | Get metadata and channel/team context for a single post (without the thread) |
| `get_post_acknowledgements` | Read-only | Get a post's priority settings and list of users who acknowledged it |
| `list_pinned_posts` | Read-only | List the pinned posts in a channel |
| `list_saved_posts` | Read-only | List your saved (flagged) posts, optionally scoped to a channel or team |
| `create_post` | Changes state | Post a message in a channel or reply in a thread, optionally with priority (`important`/`urgent`), acknowledgement request, persistent notifications (urgent only), or inline text files. Needs the channel and team display names as a safety check |
| `dm` | Changes state | Send a direct message to a user, optionally with inline text files. Without a username, it messages you |
| `group_message` | Changes state | Send a message to a group conversation with at least two other users, optionally with inline text files |
| `update_post` | Changes state | Edit the message text of an existing post |
| `delete_post` | Changes state | Delete (soft-remove) a post by ID |
| `pin_post` | Changes state | Pin a post to its channel |
| `unpin_post` | Changes state | Unpin a post from its channel |
| `save_post` | Changes state | Save (flag) a post for yourself so you can find it later |
| `unsave_post` | Changes state | Remove a post from your saved (flagged) posts |
| `acknowledge_post` | Changes state | Add your acknowledgement to a post that requests one |
| `unacknowledge_post` | Changes state | Remove your acknowledgement from a post |

## Scheduled posts, reminders, and drafts

| Tool | Type | What it does |
|---|---|---|
| `list_scheduled_posts` | Read-only | List your pending scheduled posts for a team |
| `list_drafts` | Read-only | List your unsent message drafts for a team, including direct and group message drafts |
| `create_scheduled_post` | Changes state | Schedule a message to send to a channel (or thread) at a future time |
| `update_scheduled_post` | Changes state | Change a pending scheduled post's text or send time |
| `delete_scheduled_post` | Changes state | Cancel a pending scheduled post |
| `set_post_reminder` | Changes state | Set yourself a reminder about a post at a given time |
| `create_draft` | Changes state | Save a draft in a channel or thread for you to review and send yourself. Nothing is posted |
| `delete_draft` | Changes state | Delete your draft in a channel (or thread) |

## Reactions and emoji

| Tool | Type | What it does |
|---|---|---|
| `get_post_reactions` | Read-only | List the emoji reactions on a post and who reacted |
| `list_custom_emoji` | Read-only | List the server's custom emoji |
| `search_custom_emoji` | Read-only | Search custom emoji by name |
| `add_reaction` | Changes state | Add an emoji reaction to a post |
| `remove_reaction` | Changes state | Remove your emoji reaction from a post |

## Threads, mentions, and unread state

| Tool | Type | What it does |
|---|---|---|
| `get_threads` | Read-only | Get your threads inbox for a team: followed and unread threads |
| `get_mentions` | Read-only | Get recent posts containing unread at-mentions of you (Recent Mentions) |
| `get_unread_counts` | Read-only | Get your unread message, mention, and thread counts across teams, or for one team |
| `get_channel_unread` | Read-only | Get unread message and mention counts for one channel |
| `get_posts_around_unread` | Read-only | Get the posts surrounding your last-read line in a channel |
| `mark_channel_read` | Changes state | Mark a channel viewed/read to clear its unread badge |
| `mark_channels_viewed` | Changes state | Mark one or more channels viewed/read (bulk) |
| `mark_post_unread` | Changes state | Mark a channel unread starting at a specific post |
| `set_thread_follow` | Changes state | Follow or unfollow a thread |
| `mark_thread_read` | Changes state | Mark a specific thread as read up to an optional timestamp |
| `mark_all_threads_read` | Changes state | Mark all threads in a team as read |

## Channels

| Tool | Type | What it does |
|---|---|---|
| `read_channel` | Read-only | Read recent posts from a Mattermost channel, with history pagination |
| `get_channel_info` | Read-only | Get channel details by ID or name. A name that matches several teams returns every match |
| `get_channel_stats` | Read-only | Get a channel's statistics: member, guest, pinned-post, and file counts |
| `get_channel_member_counts` | Read-only | Get member counts for a batch of channels |
| `search_channels` | Read-only | Search channels by term |
| `list_team_channels` | Read-only | List a team's public and private channels |
| `list_archived_channels` | Read-only | List a team's archived (deleted) channels |
| `get_user_channels` | Read-only | Get the channels the signed-in user belongs to, including direct and group messages |
| `create_channel` | Changes state | Create a public or private channel in a team |
| `update_channel` | Changes state | Update a channel's display name, URL name, header, or purpose |
| `archive_channel` | Changes state | Archive (soft-delete) a channel |
| `restore_channel` | Changes state | Restore (unarchive) an archived channel |
| `convert_channel_privacy` | Changes state | Convert a channel between public and private |

## Channel members, settings, and sidebar

| Tool | Type | What it does |
|---|---|---|
| `get_channel_members` | Read-only | Get a channel's members, with paging |
| `get_channel_member` | Read-only | Get your (or a given user's) membership in a channel: roles, mute, last-viewed |
| `get_channel_members_by_ids` | Read-only | Get membership records for a specific set of users in a channel |
| `get_channel_members_by_status` | Read-only | Get a channel's members ordered by presence status (online first) |
| `get_user_channel_memberships` | Read-only | Get a user's channel membership records within a team (roles per channel) |
| `get_users_not_in_channel` | Read-only | Get team members who are not in a channel (candidates to add) |
| `search_users_in_channel` | Read-only | Search for users within (or excluding) a channel |
| `list_sidebar_categories` | Read-only | List your sidebar categories and their channels for a team |
| `add_channel_member` | Changes state | Add a user to a channel (channel membership) |
| `add_channel_members` | Changes state | Add several users to a channel (bulk; pairs with `add_channel_member`) |
| `remove_channel_member` | Changes state | Remove a user from a channel |
| `set_channel_mute` | Changes state | Mute or unmute a channel for yourself |
| `set_channel_favorite` | Changes state | Add or remove a channel from your favorites |
| `update_channel_notify_props` | Changes state | Set your per-channel notifications (desktop/push level, and unread/mute level) |
| `create_sidebar_category` | Changes state | Create a custom sidebar category in a team, optionally populated with channels |
| `update_sidebar_category` | Changes state | Rename, update settings, or add/remove/replace channels in a sidebar category |
| `delete_sidebar_category` | Changes state | Delete a custom sidebar category in a team |
| `reorder_sidebar_categories` | Changes state | Set the display order of your sidebar categories in a team |

## Channel bookmarks

| Tool | Type | What it does |
|---|---|---|
| `list_channel_bookmarks` | Read-only | List a channel's bookmarks (pinned links and files) |
| `create_channel_bookmark` | Changes state | Add a link or file bookmark to a channel |
| `update_channel_bookmark` | Changes state | Edit a channel bookmark (name, link, or emoji) |
| `delete_channel_bookmark` | Changes state | Remove a channel bookmark |

## Users, profiles, and preferences

| Tool | Type | What it does |
|---|---|---|
| `get_me` | Read-only | Get the profile of the signed-in user |
| `get_user` | Read-only | Get a single user's full profile by ID |
| `get_user_by_username` | Read-only | Get a user's profile by username |
| `get_user_by_email` | Read-only | Get a user's profile by email |
| `get_users_by_ids` | Read-only | Batch-fetch user profiles by a list of IDs |
| `get_users_by_usernames` | Read-only | Batch-fetch user profiles by a list of usernames |
| `get_user_stats` | Read-only | Get the server's total user count |
| `get_user_cpa_values` | Read-only | Get a user's Custom Profile Attribute (CPA) values |
| `list_cpa_fields` | Read-only | List the server's Custom Profile Attribute (CPA) field definitions |
| `get_user_preferences` | Read-only | Read your own Mattermost preferences, optionally filtered by category or category and name |
| `search_users` | Read-only | Find users by username, email, or name |
| `update_user` | Changes state | Update profile fields (nickname, first name, last name, position) |
| `update_user_cpa_values` | Changes state | Update Custom Profile Attribute (CPA) values for yourself or another user |
| `update_user_preferences` | Changes state | Create or update one or more of your own Mattermost preferences |

## Status and presence

| Tool | Type | What it does |
|---|---|---|
| `get_user_status` | Read-only | Get a user's presence: online, away, do not disturb (dnd), or offline |
| `get_users_statuses` | Read-only | Batch-fetch presence for a list of user IDs |
| `get_user_custom_status` | Read-only | Get a user's custom status (emoji, text, expiry) |
| `set_status` | Changes state | Set your own presence: online, away, offline, or do not disturb (dnd) |
| `set_dnd` | Changes state | Set your own Do Not Disturb (dnd) status, optionally until a given time |
| `set_custom_status` | Changes state | Set your own custom status with an emoji, text, and optional expiration |
| `clear_custom_status` | Changes state | Clear your own custom status |

## Teams and team members

| Tool | Type | What it does |
|---|---|---|
| `get_team_info` | Read-only | Get team details by ID or name |
| `get_team_members` | Read-only | Get a team's members, with paging |
| `get_team_member` | Read-only | Get a user's team membership record (roles) |
| `get_team_stats` | Read-only | Get a team's member counts (total and active) |
| `get_user_teams` | Read-only | Get the teams a user belongs to |
| `get_users_in_team` | Read-only | Get the member profiles of a team |
| `get_users_not_in_team` | Read-only | Get users who are not members of a team |
| `get_new_users_in_team` | Read-only | Get the most recently joined members of a team |
| `get_dm_common_teams` | Read-only | Get teams shared by all members of a direct message (DM) or group message (GM) channel |
| `search_teams` | Read-only | Search teams by name or display name |
| `search_users_in_team` | Read-only | Search for users within (or excluding) a team |
| `create_team` | Changes state | Create a new open or invite-only team |
| `add_team_member` | Changes state | Add a user to a team (team membership) |
| `add_team_members` | Changes state | Add several users to a team (bulk) |
| `remove_team_member` | Changes state | Remove a user from a team |
| `update_team` | Changes state | Update team fields (display name, description, open-invite setting) |
| `archive_team` | Changes state | Archive (soft-delete) a team |
| `regenerate_team_invite_id` | Changes state | Regenerate a team's invite link token, invalidating the previous invite link |
| `invite_users_to_team` | Changes state | Email-invite users to a team |
| `invite_users_to_team_and_channels` | Changes state | Email-invite users to a team and specific channels |
| `invite_guests_to_team` | Changes state | Invite external guest users by email to a team and specific channels |

## Files

| Tool | Type | What it does |
|---|---|---|
| `read_file` | Read-only | Read the text of a file attachment by file ID, with extracted text for PDF and Office documents and paged reads for large files |
| `get_file_info` | Read-only | Get metadata for a single file/attachment |
| `get_post_files` | Read-only | Get the file attachments on a post (metadata per file) |
| `get_file_link` | Read-only | Get a public link to a file. The link bypasses normal file access checks |
| `search_files` | Read-only | Search file attachments by filename/content within a team |
| `upload_file` | Changes state | Upload a file from a local path or URL. Listed on every server, but works only on the standalone stdio server (local access mode). Elsewhere it returns an error. Use `files` on `create_post` instead |

## Search

| Tool | Type | What it does |
|---|---|---|
| `search_posts` | Read-only | Search posts by keyword, with semantic results added when semantic search is on. Accepts team, channel, author, and date filters |

## Integrations

| Tool | Type | What it does |
|---|---|---|
| `get_bot` | Read-only | Get a single bot account's details |
| `list_bots` | Read-only | List bot accounts |
| `list_incoming_webhooks` | Read-only | List incoming webhooks |
| `list_outgoing_webhooks` | Read-only | List outgoing webhooks for a team or channel |

## Groups

| Tool | Type | What it does |
|---|---|---|
| `get_group_info` | Read-only | Get a group's metadata |
| `list_groups` | Read-only | List or search custom and LDAP-synced groups |
| `get_user_groups` | Read-only | Get the groups a user belongs to |
| `get_channel_groups` | Read-only | Get the groups synced to a channel |
| `get_team_groups` | Read-only | Get the groups synced to a team |
| `get_users_in_group_channels` | Read-only | Get the members of given group-message (GM) channels |
| `get_group_members` | Read-only | List members of a user group, with pagination |
| `list_group_syncables` | Read-only | List teams or channels linked to a user group |
| `create_group` | Changes state | Create a mentionable custom user group with a display name and a mention handle. Can't create LDAP or plugin-synced groups |
| `update_group` | Changes state | Update a custom group's display name, mention handle, or description. Refuses LDAP and plugin-synced groups. Use `add_group_members`/`remove_group_members` for membership |
| `delete_group` | Changes state | Delete (soft-delete) a custom group. Refuses LDAP and plugin-synced groups |
| `add_group_members` | Changes state | Add users to a custom user group |
| `remove_group_members` | Changes state | Remove users from a custom user group |
| `link_group_syncable` | Changes state | Link a user group to a team or channel |
| `unlink_group_syncable` | Changes state | Unlink a user group from a team or channel |

## Roles and permissions

| Tool | Type | What it does |
|---|---|---|
| `get_role` | Read-only | Get a role definition and its permission set |
| `get_channel_moderations` | Read-only | Get a channel's moderation settings (which actions members and guests may take) |
| `update_channel_moderations` | Changes state | Update channel moderation rules controlling which actions members and guests can perform |
| `update_channel_member_roles` | Changes state | Promote or demote a channel member to or from channel admin |
| `update_team_member_roles` | Changes state | Promote or demote a team member to or from team admin |

## Skills

| Tool | Type | What it does |
|---|---|---|
| `list_skills` | Read-only | List your personal and shared skills, with visibility, pin state, and descriptions |
| `get_skill` | Read-only | Get a skill's full details, including its instructions template and revision timestamp |
| `render_skill` | Read-only | Render a skill's template using your user profile and optional channel/agent context |
| `create_skill` | Changes state | Create a reusable personal or workspace-shared skill with Go `text/template` instructions |
| `update_skill` | Changes state | Update a skill you created; omitted fields keep their current values |
| `delete_skill` | Changes state | Delete (soft-remove) a skill you created |
| `set_skill_pin` | Changes state | Pin or unpin a visible skill for quick access |

## Agents and versioning

| Tool | Type | What it does |
|---|---|---|
| `list_agents` | Read-only | List the agents available to the user, with each agent's ID, bot user ID, display name, username, status, and management permissions |
| `get_agent` | Read-only | Get the configuration of an AI agent by ID. Manager-only fields are omitted if you can't manage the agent |
| `list_ai_services` | Read-only | List configured LLM services available for agents (no secrets) |
| `list_service_models` | Read-only | List available models for a configured LLM service |
| `list_agent_versions` | Read-only | List version history for an AI agent you manage |
| `get_agent_version` | Read-only | Inspect a specific version snapshot of an AI agent you manage |
| `create_agent` | Changes state | Create a new AI agent backed by a configured LLM service and bot account |
| `update_agent` | Changes state | Update an existing AI agent by ID, changing only the supplied fields and recording a new version |
| `delete_agent` | Changes state | Delete an AI agent and deactivate its Mattermost bot account |
| `restore_agent_version` | Changes state | Restore an AI agent to an earlier version, saving it as a new latest version |
| `delete_agent_versions` | Changes state | Permanently delete specific historical versions or all previous versions of an AI agent |

## Channel auto-reply

| Tool | Type | What it does |
|---|---|---|
| `get_channel_autoreply` | Read-only | Get a channel's AI auto-reply configuration. Ambient instructions are omitted unless you can manage the channel |
| `set_channel_autoreply` | Changes state | Configure or disable AI auto-reply for a public or private channel. Enabling a mode requires Enterprise Advanced |

## AI conversations

| Tool | Type | What it does |
|---|---|---|
| `list_ai_conversations` | Read-only | List your active AI conversations, most recently updated first |
| `get_ai_conversation` | Read-only | Get an AI conversation's metadata and formatted turn history |
| `rename_ai_conversation` | Changes state | Rename an active AI conversation you own |
| `archive_ai_conversation` | Changes state | Archive an AI conversation you own while preserving its Mattermost posts |
