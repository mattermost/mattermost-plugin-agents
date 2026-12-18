// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"fmt"
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/format"
	"github.com/mattermost/mattermost/server/public/model"
)

// CreateSidebarCategoryArgs represents arguments for the create_sidebar_category tool.
type CreateSidebarCategoryArgs struct {
	TeamID      string   `json:"team_id" resolve:"team" jsonschema:"Team ID,minLength=26,maxLength=26"`
	DisplayName string   `json:"display_name" jsonschema:"Category display name,minLength=1,maxLength=64"`
	ChannelIDs  []string `json:"channel_ids,omitempty" resolve:"channel" jsonschema:"Optional channel IDs to include in the category"`
	Sorting     string   `json:"sorting,omitempty" jsonschema:"Optional channel sort order,enum=alpha,enum=recent,enum=manual"`
}

// UpdateSidebarCategoryArgs represents arguments for the update_sidebar_category tool.
type UpdateSidebarCategoryArgs struct {
	TeamID           string    `json:"team_id" resolve:"team" jsonschema:"Team ID,minLength=26,maxLength=26"`
	CategoryID       string    `json:"category_id" resolve:"sidebar_category,team=team_id" jsonschema:"Sidebar category ID to update,minLength=1"`
	DisplayName      *string   `json:"display_name,omitempty" jsonschema:"New display name"`
	Sorting          *string   `json:"sorting,omitempty" jsonschema:"Channel sort order,enum=alpha,enum=recent,enum=manual"`
	Collapsed        *bool     `json:"collapsed,omitempty" jsonschema:"Whether the category is collapsed"`
	Muted            *bool     `json:"muted,omitempty" jsonschema:"Whether the category is muted"`
	ChannelIDs       *[]string `json:"channel_ids,omitempty" resolve:"channel" jsonschema:"Full replacement channel ID list (cannot be combined with add_channel_ids or remove_channel_ids)"`
	AddChannelIDs    []string  `json:"add_channel_ids,omitempty" resolve:"channel" jsonschema:"Channel IDs to add to the category"`
	RemoveChannelIDs []string  `json:"remove_channel_ids,omitempty" resolve:"channel" jsonschema:"Channel IDs to remove from the category"`
}

// DeleteSidebarCategoryArgs represents arguments for the delete_sidebar_category tool.
type DeleteSidebarCategoryArgs struct {
	TeamID     string `json:"team_id" resolve:"team" jsonschema:"Team ID,minLength=26,maxLength=26"`
	CategoryID string `json:"category_id" resolve:"sidebar_category,team=team_id" jsonschema:"Custom sidebar category ID to delete,minLength=1"`
}

// ReorderSidebarCategoriesArgs represents arguments for the reorder_sidebar_categories tool.
type ReorderSidebarCategoriesArgs struct {
	TeamID      string   `json:"team_id" resolve:"team" jsonschema:"Team ID,minLength=26,maxLength=26"`
	CategoryIDs []string `json:"category_ids" resolve:"sidebar_category,team=team_id" jsonschema:"Complete ordered list of sidebar category IDs for the team"`
}

const (
	createSidebarCategoryDescription    = "Create a custom sidebar category in a team, optionally populated with channels."
	updateSidebarCategoryDescription    = "Update a sidebar category's name, settings, or channels. Omitted fields are preserved."
	deleteSidebarCategoryDescription    = "Delete a custom sidebar category in a team; its channels move back to default categories."
	reorderSidebarCategoriesDescription = "Set the display order of your sidebar categories in a team."
)

// getSidebarTools returns the sidebar organization tools.
func (p *MattermostToolProvider) getSidebarTools() []MCPTool {
	return []MCPTool{
		mcpTool(p, "create_sidebar_category", createSidebarCategoryDescription, p.toolCreateSidebarCategory),
		mcpTool(p, "update_sidebar_category", updateSidebarCategoryDescription, p.toolUpdateSidebarCategory),
		mcpTool(p, "delete_sidebar_category", deleteSidebarCategoryDescription, p.toolDeleteSidebarCategory),
		mcpTool(p, "reorder_sidebar_categories", reorderSidebarCategoriesDescription, p.toolReorderSidebarCategories),
	}
}

// toolCreateSidebarCategory implements the create_sidebar_category tool.
func (p *MattermostToolProvider) toolCreateSidebarCategory(mcpContext *MCPToolContext, args CreateSidebarCategoryArgs) (string, error) {
	if err := requireID("team_id", args.TeamID); err != nil {
		return "", err
	}
	displayName := strings.TrimSpace(args.DisplayName)
	if displayName == "" {
		return "", fmt.Errorf("display_name cannot be empty")
	}
	if err := optionalIDs("channel_ids", args.ChannelIDs); err != nil {
		return "", err
	}
	sorting, err := parseSidebarSorting(args.Sorting, true)
	if err != nil {
		return "", err
	}

	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	channels := args.ChannelIDs
	if channels == nil {
		channels = []string{}
	}
	category := &model.SidebarCategoryWithChannels{
		UserId:      userID,
		TeamId:      args.TeamID,
		DisplayName: displayName,
		Type:        model.SidebarCategoryCustom,
		Sorting:     sorting,
		Channels:    channels,
	}

	created, _, err := mcpContext.Client.CreateSidebarCategoryForTeamForUser(mcpContext.Ctx, userID, args.TeamID, category)
	if err != nil {
		return "", fmt.Errorf("error creating sidebar category: %w", err)
	}

	var result strings.Builder
	result.WriteString("Successfully created sidebar category:\n\n")
	format.WriteSidebarCategory(&result, format.SidebarCategoryEntry{Category: created})
	return result.String(), nil
}

// toolUpdateSidebarCategory implements the update_sidebar_category tool.
func (p *MattermostToolProvider) toolUpdateSidebarCategory(mcpContext *MCPToolContext, args UpdateSidebarCategoryArgs) (string, error) {
	if err := requireID("team_id", args.TeamID); err != nil {
		return "", err
	}
	if err := requireCategoryID("category_id", args.CategoryID); err != nil {
		return "", err
	}
	if args.ChannelIDs != nil && (len(args.AddChannelIDs) > 0 || len(args.RemoveChannelIDs) > 0) {
		return "", fmt.Errorf("channel_ids cannot be combined with add_channel_ids or remove_channel_ids")
	}
	if args.DisplayName == nil && args.Sorting == nil && args.Collapsed == nil && args.Muted == nil &&
		args.ChannelIDs == nil && len(args.AddChannelIDs) == 0 && len(args.RemoveChannelIDs) == 0 {
		return "", fmt.Errorf("provide at least one field to update")
	}
	if args.DisplayName != nil && strings.TrimSpace(*args.DisplayName) == "" {
		return "", fmt.Errorf("display_name cannot be empty")
	}
	var sorting model.SidebarCategorySorting
	if args.Sorting != nil {
		var err error
		sorting, err = parseSidebarSorting(*args.Sorting, false)
		if err != nil {
			return "", err
		}
	}
	if args.ChannelIDs != nil {
		if err := optionalIDs("channel_ids", *args.ChannelIDs); err != nil {
			return "", err
		}
	}
	if err := optionalIDs("add_channel_ids", args.AddChannelIDs); err != nil {
		return "", err
	}
	if err := optionalIDs("remove_channel_ids", args.RemoveChannelIDs); err != nil {
		return "", err
	}

	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	current, _, err := mcpContext.Client.GetSidebarCategoryForTeamForUser(mcpContext.Ctx, userID, args.TeamID, args.CategoryID, "")
	if err != nil {
		return "", fmt.Errorf("error fetching sidebar category: %w", err)
	}

	if args.DisplayName != nil {
		current.DisplayName = strings.TrimSpace(*args.DisplayName)
	}
	if args.Sorting != nil {
		current.Sorting = sorting
	}
	if args.Collapsed != nil {
		current.Collapsed = *args.Collapsed
	}
	if args.Muted != nil {
		current.Muted = *args.Muted
	}

	switch {
	case args.ChannelIDs != nil:
		replaced := make([]string, len(*args.ChannelIDs))
		copy(replaced, *args.ChannelIDs)
		current.Channels = replaced
	case len(args.AddChannelIDs) > 0 || len(args.RemoveChannelIDs) > 0:
		removeSet := make(map[string]bool, len(args.RemoveChannelIDs))
		for _, id := range args.RemoveChannelIDs {
			removeSet[id] = true
		}
		updatedChannels := make([]string, 0, len(current.Channels)+len(args.AddChannelIDs))
		present := make(map[string]bool, len(current.Channels)+len(args.AddChannelIDs))
		for _, id := range current.Channels {
			if !removeSet[id] && !present[id] {
				present[id] = true
				updatedChannels = append(updatedChannels, id)
			}
		}
		for _, id := range args.AddChannelIDs {
			if !present[id] {
				present[id] = true
				updatedChannels = append(updatedChannels, id)
			}
		}
		current.Channels = updatedChannels
	}

	updated, _, err := mcpContext.Client.UpdateSidebarCategoryForTeamForUser(mcpContext.Ctx, userID, args.TeamID, args.CategoryID, current)
	if err != nil {
		return "", fmt.Errorf("error updating sidebar category: %w", err)
	}

	var result strings.Builder
	result.WriteString("Successfully updated sidebar category:\n\n")
	format.WriteSidebarCategory(&result, format.SidebarCategoryEntry{Category: updated})
	return result.String(), nil
}

// toolDeleteSidebarCategory implements the delete_sidebar_category tool.
func (p *MattermostToolProvider) toolDeleteSidebarCategory(mcpContext *MCPToolContext, args DeleteSidebarCategoryArgs) (string, error) {
	if err := requireID("team_id", args.TeamID); err != nil {
		return "", err
	}
	if err := requireCategoryID("category_id", args.CategoryID); err != nil {
		return "", err
	}

	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	if _, err := mcpContext.Client.DeleteSidebarCategoryForTeamForUser(mcpContext.Ctx, userID, args.TeamID, args.CategoryID); err != nil {
		return "", fmt.Errorf("error deleting sidebar category: %w", err)
	}
	return fmt.Sprintf("Successfully deleted sidebar category %s", args.CategoryID), nil
}

// toolReorderSidebarCategories implements the reorder_sidebar_categories tool.
func (p *MattermostToolProvider) toolReorderSidebarCategories(mcpContext *MCPToolContext, args ReorderSidebarCategoriesArgs) (string, error) {
	if err := requireID("team_id", args.TeamID); err != nil {
		return "", err
	}
	if len(args.CategoryIDs) == 0 {
		return "", fmt.Errorf("category_ids cannot be empty")
	}
	if len(args.CategoryIDs) > MaxBulkIDs {
		return "", fmt.Errorf("category_ids accepts at most %d items (got %d)", MaxBulkIDs, len(args.CategoryIDs))
	}
	for _, categoryID := range args.CategoryIDs {
		if err := requireCategoryID("category_ids", categoryID); err != nil {
			return "", err
		}
	}

	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	order, _, err := mcpContext.Client.UpdateSidebarCategoryOrderForTeamForUser(mcpContext.Ctx, userID, args.TeamID, args.CategoryIDs)
	if err != nil {
		return "", fmt.Errorf("error reordering sidebar categories: %w", err)
	}
	count := len(order)
	if count == 0 {
		count = len(args.CategoryIDs)
	}
	return fmt.Sprintf("Successfully reordered %d sidebar category(s) in team %s", count, args.TeamID), nil
}

// requireCategoryID validates a sidebar category ID. System categories use
// composite IDs (e.g. channels_<userId>_<teamId>) while custom categories use
// 26-character Mattermost IDs, so this allows safe identifier characters without
// enforcing a 26-character length.
func requireCategoryID(field, id string) error {
	if id == "" {
		return fmt.Errorf("%s cannot be empty", field)
	}
	for _, r := range id {
		isLower := r >= 'a' && r <= 'z'
		isUpper := r >= 'A' && r <= 'Z'
		isDigit := r >= '0' && r <= '9'
		if !isLower && !isUpper && !isDigit && r != '_' && r != '-' {
			return fmt.Errorf("%s contains invalid characters", field)
		}
	}
	return nil
}

func parseSidebarSorting(value string, allowEmpty bool) (model.SidebarCategorySorting, error) {
	switch model.SidebarCategorySorting(value) {
	case model.SidebarCategorySortDefault:
		if allowEmpty {
			return model.SidebarCategorySortDefault, nil
		}
	case model.SidebarCategorySortAlphabetical, model.SidebarCategorySortRecent, model.SidebarCategorySortManual:
		return model.SidebarCategorySorting(value), nil
	}
	return "", fmt.Errorf("invalid sorting %q (must be alpha, recent, or manual)", value)
}
