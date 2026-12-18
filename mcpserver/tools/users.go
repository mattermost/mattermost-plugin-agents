// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/format"
	"github.com/mattermost/mattermost/server/public/model"
)

// GetMeArgs represents arguments for the get_me tool.
type GetMeArgs struct{}

// GetUserArgs represents arguments for the get_user tool.
type GetUserArgs struct {
	UserID string `json:"user_id" resolve:"user" jsonschema:"The ID of the user,minLength=26,maxLength=26"`
}

// GetUserByUsernameArgs represents arguments for the get_user_by_username tool.
type GetUserByUsernameArgs struct {
	Username string `json:"username" resolve:"user_or_username" jsonschema:"The username (without @). A user ID is also accepted.,minLength=1"`
}

// GetUserByEmailArgs represents arguments for the get_user_by_email tool.
type GetUserByEmailArgs struct {
	Email string `json:"email" jsonschema:"The user's email address,minLength=1"`
}

// GetUsersByIDsArgs represents arguments for the get_users_by_ids tool.
type GetUsersByIDsArgs struct {
	UserIDs []string `json:"user_ids" resolve:"user" jsonschema:"The user IDs to fetch"`
}

// GetUsersByUsernamesArgs represents arguments for the get_users_by_usernames tool.
type GetUsersByUsernamesArgs struct {
	Usernames []string `json:"usernames" jsonschema:"The usernames (without @) to fetch"`
}

// GetUserStatsArgs represents arguments for the get_user_stats tool.
type GetUserStatsArgs struct{}

// GetUserCPAValuesArgs represents arguments for the get_user_cpa_values tool.
type GetUserCPAValuesArgs struct {
	UserID string `json:"user_id" resolve:"user" jsonschema:"The user whose custom profile attribute (CPA) values to fetch,minLength=26,maxLength=26"`
}

// ListCPAFieldsArgs represents arguments for the list_cpa_fields tool.
type ListCPAFieldsArgs struct{}

// UpdateUserArgs represents arguments for the update_user tool.
type UpdateUserArgs struct {
	UserID    string  `json:"user_id,omitempty" resolve:"user" jsonschema:"The user to update; omit for yourself,maxLength=26"`
	Nickname  *string `json:"nickname,omitempty" jsonschema:"New nickname (optional)"`
	FirstName *string `json:"first_name,omitempty" jsonschema:"New first name (optional)"`
	LastName  *string `json:"last_name,omitempty" jsonschema:"New last name (optional)"`
	Position  *string `json:"position,omitempty" jsonschema:"New position/title (optional)"`
}

// UpdateUserCPAValuesArgs represents arguments for the update_user_cpa_values tool.
type UpdateUserCPAValuesArgs struct {
	UserID string         `json:"user_id,omitempty" resolve:"user" jsonschema:"Target user ID; omit for yourself,maxLength=26"`
	Values map[string]any `json:"values" resolve:"cpa_field_map" jsonschema:"Map of CPA field ID or field name to new value"`
}

// GetUserPreferencesArgs represents arguments for the get_user_preferences tool.
type GetUserPreferencesArgs struct {
	Category string `json:"category,omitempty" jsonschema:"Optional preference category (e.g. notifications, display_settings, theme)"`
	Name     string `json:"name,omitempty" jsonschema:"Optional preference name within the category (requires category)"`
}

// UserPreferenceInput specifies a single Mattermost preference entry.
type UserPreferenceInput struct {
	Category string `json:"category" jsonschema:"Preference category,minLength=1,maxLength=32"`
	Name     string `json:"name" jsonschema:"Preference name,minLength=1,maxLength=32"`
	Value    string `json:"value" jsonschema:"Preference value,maxLength=2000"`
}

// UpdateUserPreferencesArgs represents arguments for the update_user_preferences tool.
type UpdateUserPreferencesArgs struct {
	Preferences []UserPreferenceInput `json:"preferences" resolve:"preference_list" jsonschema:"Preferences to create or update"`
}

const (
	getMeDescription                 = "Get the authenticated agent/bot's own user profile (current user). No parameters."
	getUserDescription               = "Get a single user's full profile by ID. Parameters: user_id (required)."
	getUserByUsernameDescription     = "Get a user's profile by username. Parameters: username (required, without @; a user ID is also accepted)."
	getUserByEmailDescription        = "Get a user's profile by email. Parameters: email (required)."
	getUsersByIDsDescription         = "Batch-fetch user profiles by a list of IDs. Parameters: user_ids (required list)."
	getUsersByUsernamesDescription   = "Batch-fetch user profiles by a list of usernames. Parameters: usernames (required list, without @)."
	getUserStatsDescription          = "Get the total user count on the server. No parameters."
	getUserCPAValuesDescription      = "Get a user's Custom Profile Attribute (CPA) values. Parameters: user_id (required)."
	listCPAFieldsDescription         = "List the server's Custom Profile Attribute (CPA) field definitions. No parameters."
	updateUserDescription            = "Update profile fields (nickname, first name, last name, position). Parameters: user_id (optional, defaults to you), plus any of nickname, first_name, last_name, position."
	updateUserCPAValuesDescription   = "Update Custom Profile Attribute (CPA) values for yourself or another user. Keys may be field IDs or case-insensitive field names."
	getUserPreferencesDescription    = "Read your own Mattermost preferences, optionally filtered by category or category and name."
	updateUserPreferencesDescription = "Create or update one or more of your own Mattermost preferences."
)

// getUserTools returns the user profile read/update tools.
func (p *MattermostToolProvider) getUserTools() []MCPTool {
	return []MCPTool{
		mcpReadTool(p, "get_me", getMeDescription, p.toolGetMe),
		mcpReadTool(p, "get_user", getUserDescription, p.toolGetUser),
		mcpReadTool(p, "get_user_by_username", getUserByUsernameDescription, p.toolGetUserByUsername),
		mcpReadTool(p, "get_user_by_email", getUserByEmailDescription, p.toolGetUserByEmail),
		mcpReadTool(p, "get_users_by_ids", getUsersByIDsDescription, p.toolGetUsersByIDs),
		mcpReadTool(p, "get_users_by_usernames", getUsersByUsernamesDescription, p.toolGetUsersByUsernames),
		mcpReadTool(p, "get_user_stats", getUserStatsDescription, p.toolGetUserStats),
		mcpReadTool(p, "get_user_cpa_values", getUserCPAValuesDescription, p.toolGetUserCPAValues),
		mcpReadTool(p, "list_cpa_fields", listCPAFieldsDescription, p.toolListCPAFields),
		mcpTool(p, "update_user", updateUserDescription, p.toolUpdateUser),
		mcpTool(p, "update_user_cpa_values", updateUserCPAValuesDescription, p.toolUpdateUserCPAValues),
		mcpReadTool(p, "get_user_preferences", getUserPreferencesDescription, p.toolGetUserPreferences),
		mcpTool(p, "update_user_preferences", updateUserPreferencesDescription, p.toolUpdateUserPreferences),
	}
}

// toolGetMe implements the get_me tool.
func (p *MattermostToolProvider) toolGetMe(mcpContext *MCPToolContext, _ GetMeArgs) (string, error) {
	user, _, err := mcpContext.Client.GetMe(mcpContext.Ctx, "")
	if err != nil {
		return "", fmt.Errorf("error fetching current user: %w", err)
	}
	return formatSingleUser(user), nil
}

// toolGetUser implements the get_user tool.
func (p *MattermostToolProvider) toolGetUser(mcpContext *MCPToolContext, args GetUserArgs) (string, error) {
	if err := requireID("user_id", args.UserID); err != nil {
		return "", err
	}
	user, _, err := mcpContext.Client.GetUser(mcpContext.Ctx, args.UserID, "")
	if err != nil {
		return "", fmt.Errorf("error fetching user: %w", err)
	}
	return formatSingleUser(user), nil
}

// getUserByUsernameOrID resolves a user by username or, when the value is
// shaped like a Mattermost ID, by user ID. Models sometimes pass a user ID
// where a username is expected (e.g. from a scheduled prompt that embeds one).
// A 26-character lowercase alphanumeric username is also a valid ID, so for
// ID-shaped values both lookups run; if they resolve to different accounts the
// call fails rather than letting a username squat on another user's ID.
func getUserByUsernameOrID(ctx context.Context, client *model.Client4, value string) (*model.User, error) {
	byName, nameResp, err := client.GetUserByUsername(ctx, value, "")
	if !model.IsValidId(value) {
		if err != nil {
			return nil, fmt.Errorf("error getting user by username %q: %w", value, err)
		}
		return byName, nil
	}

	// Only a confirmed not-found counts as an absent candidate; any other
	// failure could hide a collision, so it is returned as is.
	byID, idResp, idErr := client.GetUser(ctx, value, "")
	if err != nil && !isNotFound(nameResp) {
		return nil, fmt.Errorf("error getting user by username %q: %w", value, err)
	}
	if idErr != nil && !isNotFound(idResp) {
		return nil, fmt.Errorf("error getting user by ID %q: %w", value, idErr)
	}

	switch {
	case err == nil && idErr == nil && byName.Id != byID.Id:
		return nil, fmt.Errorf("%q is ambiguous: it is the username of one user and the ID of another; ask the user which account they mean", value)
	case idErr == nil:
		return byID, nil
	case err == nil:
		return byName, nil
	default:
		return nil, fmt.Errorf("error getting user by username %q: %w", value, err)
	}
}

func isNotFound(resp *model.Response) bool {
	return resp != nil && resp.StatusCode == http.StatusNotFound
}

// toolGetUserByUsername implements the get_user_by_username tool.
func (p *MattermostToolProvider) toolGetUserByUsername(mcpContext *MCPToolContext, args GetUserByUsernameArgs) (string, error) {
	username := strings.TrimPrefix(strings.TrimSpace(args.Username), "@")
	if username == "" {
		return "", fmt.Errorf("username cannot be empty")
	}
	user, err := getUserByUsernameOrID(mcpContext.Ctx, mcpContext.Client, username)
	if err != nil {
		return "", err
	}
	return formatSingleUser(user), nil
}

// toolGetUserByEmail implements the get_user_by_email tool.
func (p *MattermostToolProvider) toolGetUserByEmail(mcpContext *MCPToolContext, args GetUserByEmailArgs) (string, error) {
	if strings.TrimSpace(args.Email) == "" {
		return "", fmt.Errorf("email cannot be empty")
	}
	user, _, err := mcpContext.Client.GetUserByEmail(mcpContext.Ctx, args.Email, "")
	if err != nil {
		return "", fmt.Errorf("error fetching user by email: %w", err)
	}
	return formatSingleUser(user), nil
}

// toolGetUsersByIDs implements the get_users_by_ids tool.
func (p *MattermostToolProvider) toolGetUsersByIDs(mcpContext *MCPToolContext, args GetUsersByIDsArgs) (string, error) {
	if err := requireIDs("user_ids", args.UserIDs); err != nil {
		return "", err
	}
	users, _, err := mcpContext.Client.GetUsersByIds(mcpContext.Ctx, args.UserIDs)
	if err != nil {
		return "", fmt.Errorf("error fetching users: %w", err)
	}
	return p.formatUserList(users, "users", false), nil
}

// toolGetUsersByUsernames implements the get_users_by_usernames tool.
func (p *MattermostToolProvider) toolGetUsersByUsernames(mcpContext *MCPToolContext, args GetUsersByUsernamesArgs) (string, error) {
	if len(args.Usernames) == 0 {
		return "", fmt.Errorf("usernames cannot be empty")
	}
	cleaned := make([]string, 0, len(args.Usernames))
	for _, u := range args.Usernames {
		cleaned = append(cleaned, strings.TrimPrefix(strings.TrimSpace(u), "@"))
	}
	users, _, err := mcpContext.Client.GetUsersByUsernames(mcpContext.Ctx, cleaned)
	if err != nil {
		return "", fmt.Errorf("error fetching users: %w", err)
	}
	return p.formatUserList(users, "users", false), nil
}

// toolGetUserStats implements the get_user_stats tool.
func (p *MattermostToolProvider) toolGetUserStats(mcpContext *MCPToolContext, _ GetUserStatsArgs) (string, error) {
	stats, _, err := mcpContext.Client.GetTotalUsersStats(mcpContext.Ctx, "")
	if err != nil {
		return "", fmt.Errorf("error fetching user stats: %w", err)
	}
	return fmt.Sprintf("Total users: %d", stats.TotalUsersCount), nil
}

// toolGetUserCPAValues implements the get_user_cpa_values tool.
func (p *MattermostToolProvider) toolGetUserCPAValues(mcpContext *MCPToolContext, args GetUserCPAValuesArgs) (string, error) {
	if err := requireID("user_id", args.UserID); err != nil {
		return "", err
	}
	values, _, err := mcpContext.Client.ListCPAValues(mcpContext.Ctx, args.UserID)
	if err != nil {
		return "", fmt.Errorf("error fetching custom profile attribute values: %w", err)
	}
	if len(values) == 0 {
		return "no custom profile attribute (CPA) values set for this user", nil
	}
	fieldIDs := make([]string, 0, len(values))
	for fieldID := range values {
		fieldIDs = append(fieldIDs, fieldID)
	}
	slices.Sort(fieldIDs)

	var result strings.Builder
	fmt.Fprintf(&result, "Custom Profile Attribute (CPA) values for user %s:\n", args.UserID)
	for _, fieldID := range fieldIDs {
		fmt.Fprintf(&result, "%s: %s\n", fieldID, string(values[fieldID]))
	}
	return result.String(), nil
}

// toolListCPAFields implements the list_cpa_fields tool.
func (p *MattermostToolProvider) toolListCPAFields(mcpContext *MCPToolContext, _ ListCPAFieldsArgs) (string, error) {
	fields, _, err := mcpContext.Client.ListCPAFields(mcpContext.Ctx)
	if err != nil {
		return "", fmt.Errorf("error fetching custom profile attribute fields: %w", err)
	}
	if len(fields) == 0 {
		return "no custom profile attribute (CPA) fields defined", nil
	}
	var result strings.Builder
	fmt.Fprintf(&result, "Custom Profile Attribute (CPA) fields (%d):\n\n", len(fields))
	for i, field := range fields {
		format.WriteCPAField(&result, format.CPAFieldEntry{
			HeaderLabel: fmt.Sprintf("Field %d", i+1),
			Field:       field,
		})
	}
	return result.String(), nil
}

// toolUpdateUser implements the update_user tool.
func (p *MattermostToolProvider) toolUpdateUser(mcpContext *MCPToolContext, args UpdateUserArgs) (string, error) {
	if err := optionalID("user_id", args.UserID); err != nil {
		return "", err
	}
	if args.Nickname == nil && args.FirstName == nil && args.LastName == nil && args.Position == nil {
		return "", fmt.Errorf("provide at least one of nickname, first_name, last_name, position to update")
	}

	userID, err := p.resolveUserIDOrDefault(mcpContext, args.UserID)
	if err != nil {
		return "", err
	}

	patch := &model.UserPatch{
		Nickname:  args.Nickname,
		FirstName: args.FirstName,
		LastName:  args.LastName,
		Position:  args.Position,
	}
	updated, _, err := mcpContext.Client.PatchUser(mcpContext.Ctx, userID, patch)
	if err != nil {
		return "", fmt.Errorf("error updating user: %w", err)
	}
	return fmt.Sprintf("Successfully updated user '%s' (ID: %s)", updated.Username, updated.Id), nil
}

// toolUpdateUserCPAValues implements the update_user_cpa_values tool.
func (p *MattermostToolProvider) toolUpdateUserCPAValues(mcpContext *MCPToolContext, args UpdateUserCPAValuesArgs) (string, error) {
	if err := optionalID("user_id", args.UserID); err != nil {
		return "", err
	}
	if len(args.Values) == 0 {
		return "", fmt.Errorf("values cannot be empty")
	}

	keys := make([]string, 0, len(args.Values))
	needsLookup := false
	for k := range args.Values {
		keys = append(keys, k)
		if !model.IsValidId(k) {
			needsLookup = true
		}
	}
	slices.Sort(keys)

	var fields []*model.PropertyField
	byName := make(map[string]string)
	if needsLookup {
		var err error
		fields, _, err = mcpContext.Client.ListCPAFields(mcpContext.Ctx)
		if err != nil {
			return "", fmt.Errorf("error fetching custom profile attribute fields: %w", err)
		}
		for _, field := range fields {
			if field != nil {
				byName[strings.ToLower(strings.TrimSpace(field.Name))] = field.ID
			}
		}
	}

	resolved := make(map[string]json.RawMessage, len(args.Values))
	for _, k := range keys {
		fieldID := k
		if !model.IsValidId(k) {
			matchedID, ok := byName[strings.ToLower(strings.TrimSpace(k))]
			if !ok {
				return "", fmt.Errorf("unknown custom profile attribute field %q; available fields: %s", k, format.CPAFieldSummary(fields))
			}
			fieldID = matchedID
		}
		if _, dup := resolved[fieldID]; dup {
			return "", fmt.Errorf("duplicate custom profile attribute field %q", fieldID)
		}
		raw, err := json.Marshal(args.Values[k])
		if err != nil {
			return "", fmt.Errorf("error encoding value for field %q: %w", k, err)
		}
		resolved[fieldID] = raw
	}

	if args.UserID == "" {
		if _, _, err := mcpContext.Client.PatchCPAValues(mcpContext.Ctx, resolved); err != nil {
			return "", fmt.Errorf("error updating custom profile attribute values: %w", err)
		}
		return fmt.Sprintf("Successfully updated %d custom profile attribute value(s)", len(resolved)), nil
	}

	if _, _, err := mcpContext.Client.PatchCPAValuesForUser(mcpContext.Ctx, args.UserID, resolved); err != nil {
		return "", fmt.Errorf("error updating custom profile attribute values: %w", err)
	}
	return fmt.Sprintf("Successfully updated %d custom profile attribute value(s) for user %s", len(resolved), args.UserID), nil
}

// toolGetUserPreferences implements the get_user_preferences tool.
func (p *MattermostToolProvider) toolGetUserPreferences(mcpContext *MCPToolContext, args GetUserPreferencesArgs) (string, error) {
	category := strings.TrimSpace(args.Category)
	name := strings.TrimSpace(args.Name)
	if name != "" && category == "" {
		return "", fmt.Errorf("category is required when name is provided")
	}

	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	var prefs model.Preferences
	switch {
	case category != "" && name != "":
		pref, _, pErr := mcpContext.Client.GetPreferenceByCategoryAndName(mcpContext.Ctx, userID, category, name)
		if pErr != nil {
			return "", fmt.Errorf("error fetching preference: %w", pErr)
		}
		if pref != nil {
			prefs = model.Preferences{*pref}
		}
	case category != "":
		var pErr error
		prefs, _, pErr = mcpContext.Client.GetPreferencesByCategory(mcpContext.Ctx, userID, category)
		if pErr != nil {
			return "", fmt.Errorf("error fetching preferences: %w", pErr)
		}
	default:
		var pErr error
		prefs, _, pErr = mcpContext.Client.GetPreferences(mcpContext.Ctx, userID)
		if pErr != nil {
			return "", fmt.Errorf("error fetching preferences: %w", pErr)
		}
	}

	if len(prefs) == 0 {
		if category != "" {
			return fmt.Sprintf("no preferences found in category %q", category), nil
		}
		return "no preferences found", nil
	}

	var result strings.Builder
	format.WritePreferences(&result, prefs)
	return result.String(), nil
}

// toolUpdateUserPreferences implements the update_user_preferences tool.
func (p *MattermostToolProvider) toolUpdateUserPreferences(mcpContext *MCPToolContext, args UpdateUserPreferencesArgs) (string, error) {
	if len(args.Preferences) == 0 {
		return "", fmt.Errorf("preferences cannot be empty")
	}
	if len(args.Preferences) > MaxBulkIDs {
		return "", fmt.Errorf("preferences accepts at most %d items (got %d)", MaxBulkIDs, len(args.Preferences))
	}

	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	prefs := make(model.Preferences, 0, len(args.Preferences))
	for i, item := range args.Preferences {
		category := strings.TrimSpace(item.Category)
		name := strings.TrimSpace(item.Name)
		if category == "" {
			return "", fmt.Errorf("preferences[%d].category cannot be empty", i)
		}
		if name == "" {
			return "", fmt.Errorf("preferences[%d].name cannot be empty", i)
		}
		prefs = append(prefs, model.Preference{
			UserId:   userID,
			Category: category,
			Name:     name,
			Value:    item.Value,
		})
	}

	if _, err := mcpContext.Client.UpdatePreferences(mcpContext.Ctx, userID, prefs); err != nil {
		return "", fmt.Errorf("error updating preferences: %w", err)
	}
	return fmt.Sprintf("Successfully updated %d preference(s)", len(prefs)), nil
}

// formatSingleUser renders a single user profile.
func formatSingleUser(user *model.User) string {
	var result strings.Builder
	format.WriteUser(&result, format.UserEntry{HeaderLabel: "User", User: user})
	return result.String()
}

// CreateUserArgs represents arguments for the create_user tool (dev mode only)
type CreateUserArgs struct {
	Username     string `json:"username" jsonschema:"Username for the new user"`
	Email        string `json:"email" jsonschema:"Email address for the new user"`
	Password     string `json:"password" jsonschema:"Password for the new user"`
	FirstName    string `json:"first_name,omitempty" jsonschema:"First name of the user"`
	LastName     string `json:"last_name,omitempty" jsonschema:"Last name of the user"`
	Nickname     string `json:"nickname,omitempty" jsonschema:"Nickname for the user"`
	ProfileImage string `json:"profile_image,omitempty" access:"local" jsonschema:"Optional file path or URL to profile image (supports .jpeg, .jpg, .png, .gif)"`
}

// getDevUserTools returns development user-related tools for MCP
func (p *MattermostToolProvider) getDevUserTools() []MCPTool {
	return []MCPTool{
		mcpTool(p, "create_user", "Create a new user account (dev mode only)", p.toolCreateUser),
	}
}

// toolCreateUser implements the create_user tool using the context client
func (p *MattermostToolProvider) toolCreateUser(mcpContext *MCPToolContext, args CreateUserArgs) (string, error) {
	// Validate required fields
	if args.Username == "" {
		return "", fmt.Errorf("username cannot be empty")
	}
	if args.Email == "" {
		return "", fmt.Errorf("email cannot be empty")
	}
	if args.Password == "" {
		return "", fmt.Errorf("password cannot be empty")
	}

	// Get client from context
	client := mcpContext.Client
	ctx := mcpContext.Ctx

	// Create the user
	user := &model.User{
		Username:  args.Username,
		Email:     args.Email,
		Password:  args.Password,
		FirstName: args.FirstName,
		LastName:  args.LastName,
		Nickname:  args.Nickname,
	}

	createdUser, _, err := client.CreateUser(ctx, user)
	if err != nil {
		return "", fmt.Errorf("error creating user: %w", err)
	}

	var profileImageMessage string
	// Upload profile image if specified
	if args.ProfileImage != "" {
		// Validate image file type
		fileName := extractFileNameForLocal(args.ProfileImage, mcpContext.AccessMode)
		if !isValidImageFile(fileName) {
			profileImageMessage = " (profile image upload failed: unsupported file type, only .jpeg, .jpg, .png, .gif are supported)"
		} else {
			imageData, err := fetchFileDataForLocal(mcpContext.Ctx, args.ProfileImage, mcpContext.AccessMode)
			if err != nil {
				profileImageMessage = fmt.Sprintf(" (profile image upload failed: %v)", err)
			} else {
				_, err = client.SetProfileImage(ctx, createdUser.Id, imageData)
				if err != nil {
					profileImageMessage = fmt.Sprintf(" (profile image upload failed: %v)", err)
				} else {
					profileImageMessage = " (profile image uploaded successfully)"
				}
			}
		}
	}

	return fmt.Sprintf("Successfully created user '%s' with ID: %s%s", createdUser.Username, createdUser.Id, profileImageMessage), nil
}
