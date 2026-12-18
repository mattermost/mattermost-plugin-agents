// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"fmt"
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/format"
	"github.com/mattermost/mattermost/server/public/model"
)

// GetGroupInfoArgs represents arguments for the get_group_info tool.
type GetGroupInfoArgs struct {
	GroupID string `json:"group_id" resolve:"group" jsonschema:"The group ID,minLength=26,maxLength=26"`
}

// ListGroupsArgs represents arguments for the list_groups tool.
type ListGroupsArgs struct {
	Query   string `json:"query,omitempty" jsonschema:"Optional search term to filter groups by name"`
	Page    int    `json:"page,omitempty" jsonschema:"Page number for pagination (default: 0),minimum=0"`
	PerPage int    `json:"per_page,omitempty" jsonschema:"Groups per page (default: 60, max: 200),minimum=1,maximum=200"`
}

// GetUserGroupsArgs represents arguments for the get_user_groups tool.
type GetUserGroupsArgs struct {
	UserID string `json:"user_id,omitempty" resolve:"user" jsonschema:"The user; omit for yourself,maxLength=26"`
}

// GetChannelGroupsArgs represents arguments for the get_channel_groups tool.
type GetChannelGroupsArgs struct {
	ChannelID string `json:"channel_id" resolve:"channel" jsonschema:"The channel,minLength=26,maxLength=26"`
	Page      int    `json:"page,omitempty" jsonschema:"Page number for pagination (default: 0),minimum=0"`
	PerPage   int    `json:"per_page,omitempty" jsonschema:"Groups per page (default: 60, max: 200),minimum=1,maximum=200"`
}

// GetTeamGroupsArgs represents arguments for the get_team_groups tool.
type GetTeamGroupsArgs struct {
	TeamID  string `json:"team_id" resolve:"team" jsonschema:"The team,minLength=26,maxLength=26"`
	Page    int    `json:"page,omitempty" jsonschema:"Page number for pagination (default: 0),minimum=0"`
	PerPage int    `json:"per_page,omitempty" jsonschema:"Groups per page (default: 60, max: 200),minimum=1,maximum=200"`
}

// GetUsersInGroupChannelsArgs represents arguments for the get_users_in_group_channels tool.
type GetUsersInGroupChannelsArgs struct {
	ChannelIDs []string `json:"channel_ids" resolve:"channel" jsonschema:"The group-message (GM) channel IDs"`
}

// CreateGroupArgs represents arguments for the create_group tool.
type CreateGroupArgs struct {
	DisplayName string `json:"display_name" jsonschema:"The group's display name,minLength=1,maxLength=128"`
	Name        string `json:"name" jsonschema:"Mention handle (lowercase letters, numbers, periods, dashes, underscores),minLength=1,maxLength=64"`
	Description string `json:"description,omitempty" jsonschema:"Optional group description,maxLength=1024"`
}

// UpdateGroupArgs represents arguments for the update_group tool.
type UpdateGroupArgs struct {
	GroupID     string  `json:"group_id" resolve:"group" jsonschema:"The custom group to update,minLength=26,maxLength=26"`
	DisplayName *string `json:"display_name,omitempty" jsonschema:"New display name"`
	Name        *string `json:"name,omitempty" jsonschema:"New mention handle (lowercase letters, numbers, periods, dashes, underscores),maxLength=64"`
	Description *string `json:"description,omitempty" jsonschema:"New description. Pass an empty string to clear it,maxLength=1024"`
}

// DeleteGroupArgs represents arguments for the delete_group tool.
type DeleteGroupArgs struct {
	GroupID string `json:"group_id" resolve:"group" jsonschema:"The custom group to delete,minLength=26,maxLength=26"`
}

// GetGroupMembersArgs represents arguments for the get_group_members tool.
type GetGroupMembersArgs struct {
	GroupID string `json:"group_id" resolve:"group" jsonschema:"Group ID,minLength=26,maxLength=26"`
	Page    int    `json:"page,omitempty" jsonschema:"Page number (default: 0),minimum=0"`
	PerPage int    `json:"per_page,omitempty" jsonschema:"Members per page (default: 60, max: 200),minimum=1,maximum=200"`
}

// AddGroupMembersArgs represents arguments for the add_group_members tool.
type AddGroupMembersArgs struct {
	GroupID string   `json:"group_id" resolve:"group" jsonschema:"Custom group ID,minLength=26,maxLength=26"`
	UserIDs []string `json:"user_ids" resolve:"user" jsonschema:"User IDs to add"`
}

// RemoveGroupMembersArgs represents arguments for the remove_group_members tool.
type RemoveGroupMembersArgs struct {
	GroupID string   `json:"group_id" resolve:"group" jsonschema:"Custom group ID,minLength=26,maxLength=26"`
	UserIDs []string `json:"user_ids" resolve:"user" jsonschema:"User IDs to remove"`
}

// ListGroupSyncablesArgs represents arguments for the list_group_syncables tool.
type ListGroupSyncablesArgs struct {
	GroupID      string `json:"group_id" resolve:"group" jsonschema:"Group ID,minLength=26,maxLength=26"`
	SyncableType string `json:"syncable_type" jsonschema:"Type of synced targets to list,enum=team,enum=channel"`
}

// LinkGroupSyncableArgs represents arguments for the link_group_syncable tool.
type LinkGroupSyncableArgs struct {
	GroupID      string `json:"group_id" resolve:"group" jsonschema:"Group ID,minLength=26,maxLength=26"`
	SyncableID   string `json:"syncable_id" resolve:"syncable,type=syncable_type" jsonschema:"Team or channel ID to link,minLength=26,maxLength=26"`
	SyncableType string `json:"syncable_type" jsonschema:"Target type,enum=team,enum=channel"`
	AutoAdd      *bool  `json:"auto_add,omitempty" jsonschema:"Automatically add group members to the team or channel"`
	SchemeAdmin  *bool  `json:"scheme_admin,omitempty" jsonschema:"Grant group members admin role in the linked team or channel"`
}

// UnlinkGroupSyncableArgs represents arguments for the unlink_group_syncable tool.
type UnlinkGroupSyncableArgs struct {
	GroupID      string `json:"group_id" resolve:"group" jsonschema:"Group ID,minLength=26,maxLength=26"`
	SyncableID   string `json:"syncable_id" resolve:"syncable,type=syncable_type" jsonschema:"Team or channel ID to unlink,minLength=26,maxLength=26"`
	SyncableType string `json:"syncable_type" jsonschema:"Target type,enum=team,enum=channel"`
}

const (
	getGroupInfoDescription            = "Get a group's metadata. Parameters: group_id (required)."
	listGroupsDescription              = "List or search custom and LDAP-synced groups. Parameters: query (optional search term), page, per_page."
	getUserGroupsDescription           = "Get the groups a user belongs to. Parameters: user_id (optional, defaults to you)."
	getChannelGroupsDescription        = "Get the groups synced to a channel. Parameters: channel_id (required), page, per_page."
	getTeamGroupsDescription           = "Get the groups synced to a team. Parameters: team_id (required), page, per_page."
	getUsersInGroupChannelsDescription = "Get the members of given group-message (GM) channels. Parameters: channel_ids (required list)."
	createGroupDescription             = "Create a custom user group. Parameters: display_name (required), name (required mention handle), description (optional). Custom groups are always mentionable. LDAP and plugin-synced groups cannot be created this way."
	updateGroupDescription             = "Update a custom user group's display name, mention handle, or description. LDAP and plugin-synced groups are refused; use add_group_members or remove_group_members for membership changes."
	deleteGroupDescription             = "Delete a custom user group (a soft delete). Parameters: group_id (required). LDAP and plugin-synced groups are refused."
	getGroupMembersDescription         = "List members of a user group with pagination."
	addGroupMembersDescription         = "Add users to a custom user group. LDAP and plugin-synced groups are refused."
	removeGroupMembersDescription      = "Remove users from a custom user group. LDAP and plugin-synced groups are refused."
	listGroupSyncablesDescription      = "List teams or channels synced to a user group."
	linkGroupSyncableDescription       = "Link a user group to a team or channel with optional auto-add and admin role settings."
	unlinkGroupSyncableDescription     = "Unlink a user group from a team or channel."
)

// getGroupTools returns the group tools.
func (p *MattermostToolProvider) getGroupTools() []MCPTool {
	return []MCPTool{
		mcpReadTool(p, "get_group_info", getGroupInfoDescription, p.toolGetGroupInfo),
		mcpReadTool(p, "list_groups", listGroupsDescription, p.toolListGroups),
		mcpReadTool(p, "get_user_groups", getUserGroupsDescription, p.toolGetUserGroups),
		mcpReadTool(p, "get_channel_groups", getChannelGroupsDescription, p.toolGetChannelGroups),
		mcpReadTool(p, "get_team_groups", getTeamGroupsDescription, p.toolGetTeamGroups),
		mcpReadTool(p, "get_users_in_group_channels", getUsersInGroupChannelsDescription, p.toolGetUsersInGroupChannels),
		mcpReadTool(p, "get_group_members", getGroupMembersDescription, p.toolGetGroupMembers),
		mcpReadTool(p, "list_group_syncables", listGroupSyncablesDescription, p.toolListGroupSyncables),
		mcpTool(p, "create_group", createGroupDescription, p.toolCreateGroup),
		mcpTool(p, "update_group", updateGroupDescription, p.toolUpdateGroup),
		mcpTool(p, "delete_group", deleteGroupDescription, p.toolDeleteGroup),
		mcpTool(p, "add_group_members", addGroupMembersDescription, p.toolAddGroupMembers),
		mcpTool(p, "remove_group_members", removeGroupMembersDescription, p.toolRemoveGroupMembers),
		mcpTool(p, "link_group_syncable", linkGroupSyncableDescription, p.toolLinkGroupSyncable),
		mcpTool(p, "unlink_group_syncable", unlinkGroupSyncableDescription, p.toolUnlinkGroupSyncable),
	}
}

// toolGetGroupInfo implements the get_group_info tool.
func (p *MattermostToolProvider) toolGetGroupInfo(mcpContext *MCPToolContext, args GetGroupInfoArgs) (string, error) {
	if err := requireID("group_id", args.GroupID); err != nil {
		return "", err
	}
	group, _, err := mcpContext.Client.GetGroup(mcpContext.Ctx, args.GroupID, "")
	if err != nil {
		return "", fmt.Errorf("error fetching group: %w", err)
	}
	var result strings.Builder
	format.WriteGroup(&result, format.GroupEntry{Group: group})
	return result.String(), nil
}

// toolListGroups implements the list_groups tool.
func (p *MattermostToolProvider) toolListGroups(mcpContext *MCPToolContext, args ListGroupsArgs) (string, error) {
	page, perPage := normalizePage(args.Page, args.PerPage, 60, 200)
	opts := model.GroupSearchOpts{Q: args.Query, PageOpts: &model.PageOpts{Page: page, PerPage: perPage}}
	groups, _, err := mcpContext.Client.GetGroups(mcpContext.Ctx, opts)
	if err != nil {
		return "", fmt.Errorf("error fetching groups: %w", err)
	}
	return formatGroupList(groups), nil
}

// toolGetUserGroups implements the get_user_groups tool.
func (p *MattermostToolProvider) toolGetUserGroups(mcpContext *MCPToolContext, args GetUserGroupsArgs) (string, error) {
	if err := optionalID("user_id", args.UserID); err != nil {
		return "", err
	}
	userID, err := p.resolveUserIDOrDefault(mcpContext, args.UserID)
	if err != nil {
		return "", err
	}
	groups, _, err := mcpContext.Client.GetGroupsByUserId(mcpContext.Ctx, userID)
	if err != nil {
		return "", fmt.Errorf("error fetching user groups: %w", err)
	}
	return formatGroupList(groups), nil
}

// toolGetChannelGroups implements the get_channel_groups tool.
func (p *MattermostToolProvider) toolGetChannelGroups(mcpContext *MCPToolContext, args GetChannelGroupsArgs) (string, error) {
	if err := requireID("channel_id", args.ChannelID); err != nil {
		return "", err
	}
	page, perPage := normalizePage(args.Page, args.PerPage, 60, 200)
	groups, _, _, err := mcpContext.Client.GetGroupsByChannel(mcpContext.Ctx, args.ChannelID, model.GroupSearchOpts{PageOpts: &model.PageOpts{Page: page, PerPage: perPage}})
	if err != nil {
		return "", fmt.Errorf("error fetching channel groups: %w", err)
	}
	return formatGroupListWithSchemeAdmin(groups), nil
}

// toolGetTeamGroups implements the get_team_groups tool.
func (p *MattermostToolProvider) toolGetTeamGroups(mcpContext *MCPToolContext, args GetTeamGroupsArgs) (string, error) {
	if err := requireID("team_id", args.TeamID); err != nil {
		return "", err
	}
	page, perPage := normalizePage(args.Page, args.PerPage, 60, 200)
	groups, _, _, err := mcpContext.Client.GetGroupsByTeam(mcpContext.Ctx, args.TeamID, model.GroupSearchOpts{PageOpts: &model.PageOpts{Page: page, PerPage: perPage}})
	if err != nil {
		return "", fmt.Errorf("error fetching team groups: %w", err)
	}
	return formatGroupListWithSchemeAdmin(groups), nil
}

// toolGetUsersInGroupChannels implements the get_users_in_group_channels tool.
func (p *MattermostToolProvider) toolGetUsersInGroupChannels(mcpContext *MCPToolContext, args GetUsersInGroupChannelsArgs) (string, error) {
	if err := requireIDs("channel_ids", args.ChannelIDs); err != nil {
		return "", err
	}

	byChannel, _, err := mcpContext.Client.GetUsersByGroupChannelIds(mcpContext.Ctx, args.ChannelIDs)
	if err != nil {
		return "", fmt.Errorf("error fetching users in group channels: %w", err)
	}
	if len(byChannel) == 0 {
		return "no members found in the given group-message channels", nil
	}

	var result strings.Builder
	for _, channelID := range args.ChannelIDs {
		users := byChannel[channelID]
		fmt.Fprintf(&result, "Group message %s (%d members):\n", channelID, len(users))
		for _, user := range users {
			format.WriteUser(&result, format.UserEntry{User: user})
		}
		result.WriteString("\n")
	}
	return result.String(), nil
}

// formatGroupList renders a slice of groups.
func formatGroupList(groups []*model.Group) string {
	if len(groups) == 0 {
		return "no groups found"
	}
	var result strings.Builder
	fmt.Fprintf(&result, "Found %d group(s):\n\n", len(groups))
	for i, group := range groups {
		format.WriteGroup(&result, format.GroupEntry{HeaderLabel: fmt.Sprintf("Group %d", i+1), Group: group})
	}
	return result.String()
}

// formatGroupListWithSchemeAdmin renders groups returned with scheme-admin metadata.
func formatGroupListWithSchemeAdmin(groups []*model.GroupWithSchemeAdmin) string {
	if len(groups) == 0 {
		return "no groups found"
	}
	var result strings.Builder
	fmt.Fprintf(&result, "Found %d group(s):\n\n", len(groups))
	for i, group := range groups {
		format.WriteGroup(&result, format.GroupEntry{HeaderLabel: fmt.Sprintf("Group %d", i+1), Group: &group.Group})
	}
	return result.String()
}

// toolCreateGroup implements the create_group tool.
// Source is always custom: callers cannot create LDAP or plugin-synced groups.
func (p *MattermostToolProvider) toolCreateGroup(mcpContext *MCPToolContext, args CreateGroupArgs) (string, error) {
	if err := validateGroupDisplayName(args.DisplayName); err != nil {
		return "", err
	}
	if err := validateGroupDescription(args.Description); err != nil {
		return "", err
	}
	if args.Name == "" {
		return "", fmt.Errorf("name is required")
	}
	if err := validateGroupName(args.Name); err != nil {
		return "", err
	}

	// Custom groups must be mentionable. The server rejects allow_reference false.
	group := &model.Group{
		DisplayName:    args.DisplayName,
		Description:    args.Description,
		Source:         model.GroupSourceCustom,
		AllowReference: true,
		Name:           &args.Name,
	}

	created, _, err := mcpContext.Client.CreateGroup(mcpContext.Ctx, group)
	if err != nil {
		return "", fmt.Errorf("error creating group: %w", err)
	}
	return fmt.Sprintf("Successfully created custom group '%s' (ID: %s)", created.DisplayName, created.Id), nil
}

// toolUpdateGroup implements the update_group tool.
func (p *MattermostToolProvider) toolUpdateGroup(mcpContext *MCPToolContext, args UpdateGroupArgs) (string, error) {
	if err := requireID("group_id", args.GroupID); err != nil {
		return "", err
	}
	if args.DisplayName == nil && args.Name == nil && args.Description == nil {
		return "", fmt.Errorf("provide at least one of display_name, name, description to update")
	}
	if args.DisplayName != nil {
		if err := validateGroupDisplayName(*args.DisplayName); err != nil {
			return "", err
		}
	}
	if args.Name != nil {
		if err := validateGroupName(*args.Name); err != nil {
			return "", err
		}
	}
	if args.Description != nil {
		if err := validateGroupDescription(*args.Description); err != nil {
			return "", err
		}
	}
	if _, err := requireCustomGroup(mcpContext, args.GroupID, "updated"); err != nil {
		return "", err
	}

	patch := &model.GroupPatch{
		Name:        args.Name,
		DisplayName: args.DisplayName,
		Description: args.Description,
	}
	updated, _, err := mcpContext.Client.PatchGroup(mcpContext.Ctx, args.GroupID, patch)
	if err != nil {
		return "", fmt.Errorf("error updating group: %w", err)
	}
	return fmt.Sprintf("Successfully updated group '%s' (ID: %s)", updated.DisplayName, updated.Id), nil
}

// toolDeleteGroup implements the delete_group tool.
func (p *MattermostToolProvider) toolDeleteGroup(mcpContext *MCPToolContext, args DeleteGroupArgs) (string, error) {
	if err := requireID("group_id", args.GroupID); err != nil {
		return "", err
	}
	group, err := requireCustomGroup(mcpContext, args.GroupID, "deleted")
	if err != nil {
		return "", err
	}
	if _, _, err := mcpContext.Client.DeleteGroup(mcpContext.Ctx, args.GroupID); err != nil {
		return "", fmt.Errorf("error deleting group: %w", err)
	}
	return fmt.Sprintf("Successfully deleted custom group '%s' (ID: %s)", group.DisplayName, group.Id), nil
}

// toolGetGroupMembers implements the get_group_members tool.
func (p *MattermostToolProvider) toolGetGroupMembers(mcpContext *MCPToolContext, args GetGroupMembersArgs) (string, error) {
	if err := requireID("group_id", args.GroupID); err != nil {
		return "", err
	}
	page, perPage := normalizePage(args.Page, args.PerPage, 60, 200)
	users, _, err := mcpContext.Client.GetUsersInGroup(mcpContext.Ctx, args.GroupID, page, perPage, "")
	if err != nil {
		return "", fmt.Errorf("error fetching group members: %w", err)
	}
	return p.formatUserList(users, fmt.Sprintf("group members (page %d)", page), false), nil
}

// toolAddGroupMembers implements the add_group_members tool.
func (p *MattermostToolProvider) toolAddGroupMembers(mcpContext *MCPToolContext, args AddGroupMembersArgs) (string, error) {
	if err := requireID("group_id", args.GroupID); err != nil {
		return "", err
	}
	if err := requireIDs("user_ids", args.UserIDs); err != nil {
		return "", err
	}
	group, err := requireCustomGroup(mcpContext, args.GroupID, "modified")
	if err != nil {
		return "", err
	}
	if _, _, err := mcpContext.Client.UpsertGroupMembers(mcpContext.Ctx, args.GroupID, &model.GroupModifyMembers{UserIds: args.UserIDs}); err != nil {
		return "", fmt.Errorf("error adding group members: %w", err)
	}
	return fmt.Sprintf("Successfully added %d user(s) to custom group '%s' (ID: %s)", len(args.UserIDs), group.DisplayName, group.Id), nil
}

// toolRemoveGroupMembers implements the remove_group_members tool.
func (p *MattermostToolProvider) toolRemoveGroupMembers(mcpContext *MCPToolContext, args RemoveGroupMembersArgs) (string, error) {
	if err := requireID("group_id", args.GroupID); err != nil {
		return "", err
	}
	if err := requireIDs("user_ids", args.UserIDs); err != nil {
		return "", err
	}
	group, err := requireCustomGroup(mcpContext, args.GroupID, "modified")
	if err != nil {
		return "", err
	}
	if _, _, err := mcpContext.Client.DeleteGroupMembers(mcpContext.Ctx, args.GroupID, &model.GroupModifyMembers{UserIds: args.UserIDs}); err != nil {
		return "", fmt.Errorf("error removing group members: %w", err)
	}
	return fmt.Sprintf("Successfully removed %d user(s) from custom group '%s' (ID: %s)", len(args.UserIDs), group.DisplayName, group.Id), nil
}

// toolListGroupSyncables implements the list_group_syncables tool.
func (p *MattermostToolProvider) toolListGroupSyncables(mcpContext *MCPToolContext, args ListGroupSyncablesArgs) (string, error) {
	if err := requireID("group_id", args.GroupID); err != nil {
		return "", err
	}
	syncableType, err := parseGroupSyncableType(args.SyncableType)
	if err != nil {
		return "", err
	}
	syncables, _, err := mcpContext.Client.GetGroupSyncables(mcpContext.Ctx, args.GroupID, syncableType, "")
	if err != nil {
		return "", fmt.Errorf("error fetching group syncables: %w", err)
	}
	if len(syncables) == 0 {
		return fmt.Sprintf("no synced %ss found for group %s", args.SyncableType, args.GroupID), nil
	}
	var result strings.Builder
	fmt.Fprintf(&result, "Found %d synced %s(s):\n\n", len(syncables), args.SyncableType)
	for i, s := range syncables {
		format.WriteGroupSyncable(&result, format.GroupSyncableEntry{
			HeaderLabel: fmt.Sprintf("Syncable %d", i+1),
			Syncable:    s,
		})
	}
	return result.String(), nil
}

// toolLinkGroupSyncable implements the link_group_syncable tool.
func (p *MattermostToolProvider) toolLinkGroupSyncable(mcpContext *MCPToolContext, args LinkGroupSyncableArgs) (string, error) {
	if err := requireID("group_id", args.GroupID); err != nil {
		return "", err
	}
	if err := requireID("syncable_id", args.SyncableID); err != nil {
		return "", err
	}
	syncableType, err := parseGroupSyncableType(args.SyncableType)
	if err != nil {
		return "", err
	}
	patch := &model.GroupSyncablePatch{
		AutoAdd:     args.AutoAdd,
		SchemeAdmin: args.SchemeAdmin,
	}
	if _, _, err := mcpContext.Client.LinkGroupSyncable(mcpContext.Ctx, args.GroupID, args.SyncableID, syncableType, patch); err != nil {
		return "", fmt.Errorf("error linking group syncable: %w", err)
	}
	return fmt.Sprintf("Successfully linked group %s to %s %s", args.GroupID, args.SyncableType, args.SyncableID), nil
}

// toolUnlinkGroupSyncable implements the unlink_group_syncable tool.
func (p *MattermostToolProvider) toolUnlinkGroupSyncable(mcpContext *MCPToolContext, args UnlinkGroupSyncableArgs) (string, error) {
	if err := requireID("group_id", args.GroupID); err != nil {
		return "", err
	}
	if err := requireID("syncable_id", args.SyncableID); err != nil {
		return "", err
	}
	syncableType, err := parseGroupSyncableType(args.SyncableType)
	if err != nil {
		return "", err
	}
	if _, err := mcpContext.Client.UnlinkGroupSyncable(mcpContext.Ctx, args.GroupID, args.SyncableID, syncableType); err != nil {
		return "", fmt.Errorf("error unlinking group syncable: %w", err)
	}
	return fmt.Sprintf("Successfully unlinked group %s from %s %s", args.GroupID, args.SyncableType, args.SyncableID), nil
}

func parseGroupSyncableType(value string) (model.GroupSyncableType, error) {
	switch value {
	case "team":
		return model.GroupSyncableTypeTeam, nil
	case "channel":
		return model.GroupSyncableTypeChannel, nil
	default:
		return "", fmt.Errorf("invalid syncable_type %q (must be team or channel)", value)
	}
}

// requireCustomGroup fetches a group and refuses any that is not a custom group.
// A failed lookup is returned as an error so the caller never acts on an
// unverified group.
func requireCustomGroup(mcpContext *MCPToolContext, groupID, action string) (*model.Group, error) {
	group, _, err := mcpContext.Client.GetGroup(mcpContext.Ctx, groupID, "")
	if err != nil {
		return nil, fmt.Errorf("error fetching group: %w", err)
	}
	if group.Source != model.GroupSourceCustom {
		return nil, fmt.Errorf("group %s has source %q; only custom groups can be %s with this tool", group.Id, group.Source, action)
	}
	return group, nil
}

func validateGroupDisplayName(displayName string) error {
	if displayName == "" {
		return fmt.Errorf("display_name cannot be empty")
	}
	if len(displayName) > model.GroupDisplayNameMaxLength {
		return fmt.Errorf("display_name must be at most %d characters", model.GroupDisplayNameMaxLength)
	}
	return nil
}

func validateGroupDescription(description string) error {
	if len(description) > model.GroupDescriptionMaxLength {
		return fmt.Errorf("description must be at most %d characters", model.GroupDescriptionMaxLength)
	}
	return nil
}

// validateGroupName checks a mention handle with the same rules as model.Group.IsValidName.
func validateGroupName(name string) error {
	group := &model.Group{Name: &name}
	if appErr := group.IsValidName(); appErr != nil {
		return fmt.Errorf("name must be 1-%d characters of lowercase letters, numbers, periods, dashes, or underscores, and must not be all, here, or channel", model.GroupNameMaxLength)
	}
	return nil
}
