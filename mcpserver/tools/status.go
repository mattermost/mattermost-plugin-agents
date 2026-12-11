// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"fmt"
	"strings"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/format"
	"github.com/mattermost/mattermost/server/public/model"
)

// GetUserStatusArgs represents arguments for the get_user_status tool.
type GetUserStatusArgs struct {
	UserID string `json:"user_id" jsonschema:"The user whose presence to fetch,minLength=26,maxLength=26"`
}

// GetUsersStatusesArgs represents arguments for the get_users_statuses tool.
type GetUsersStatusesArgs struct {
	UserIDs []string `json:"user_ids" jsonschema:"The user IDs whose presence to fetch"`
}

// GetUserCustomStatusArgs represents arguments for the get_user_custom_status tool.
type GetUserCustomStatusArgs struct {
	UserID string `json:"user_id" jsonschema:"The user whose custom status to fetch,minLength=26,maxLength=26"`
}

// SetStatusArgs represents arguments for the set_status tool.
type SetStatusArgs struct {
	Status string `json:"status" jsonschema:"Your presence status,enum=online,enum=away,enum=offline,enum=dnd"`
}

// SetDndArgs represents arguments for the set_dnd tool.
type SetDndArgs struct {
	EndTime string `json:"end_time,omitempty" jsonschema:"Optional ISO 8601 / RFC3339 time when Do Not Disturb should end; omit for indefinite,format=date-time"`
}

// SetCustomStatusArgs represents arguments for the set_custom_status tool.
type SetCustomStatusArgs struct {
	Emoji     string `json:"emoji,omitempty" jsonschema:"Emoji name without colons (e.g. calendar, palm_tree)"`
	Text      string `json:"text,omitempty" jsonschema:"Custom status text (max 100 characters),maxLength=100"`
	Duration  string `json:"duration,omitempty" jsonschema:"Expiration preset,enum=thirty_minutes,enum=one_hour,enum=four_hours,enum=today,enum=this_week,enum=date_and_time"`
	ExpiresAt string `json:"expires_at,omitempty" jsonschema:"RFC3339 expiration timestamp (sets duration to date_and_time if duration is omitted),format=date-time"`
}

// ClearCustomStatusArgs represents arguments for the clear_custom_status tool.
type ClearCustomStatusArgs struct{}

const (
	getUserStatusDescription       = "Get a user's presence: online, away, do not disturb (dnd), or offline. Parameters: user_id (required)."
	getUsersStatusesDescription    = "Batch-fetch presence for a list of user IDs. Parameters: user_ids (required list)."
	getUserCustomStatusDescription = "Get a user's custom status (emoji, text, expiry). Parameters: user_id (required)."
	setStatusDescription           = "Set your own presence: online, away, offline, or do not disturb (dnd). Parameters: status (required)."
	setDndDescription              = "Set your own Do Not Disturb (dnd) status, optionally until a given time. Parameters: end_time (optional ISO 8601 timestamp)."
	setCustomStatusDescription     = "Set your own custom status with an emoji, text, and optional expiration."
	clearCustomStatusDescription   = "Clear your own custom status."
)

// getStatusTools returns the presence and custom-status tools.
func (p *MattermostToolProvider) getStatusTools() []MCPTool {
	return []MCPTool{
		mcpReadTool(p, "get_user_status", getUserStatusDescription, p.toolGetUserStatus),
		mcpReadTool(p, "get_users_statuses", getUsersStatusesDescription, p.toolGetUsersStatuses),
		mcpReadTool(p, "get_user_custom_status", getUserCustomStatusDescription, p.toolGetUserCustomStatus),
		mcpTool(p, "set_status", setStatusDescription, p.toolSetStatus),
		mcpTool(p, "set_dnd", setDndDescription, p.toolSetDnd),
		mcpTool(p, "set_custom_status", setCustomStatusDescription, p.toolSetCustomStatus),
		mcpTool(p, "clear_custom_status", clearCustomStatusDescription, p.toolClearCustomStatus),
	}
}

// toolGetUserStatus implements the get_user_status tool.
func (p *MattermostToolProvider) toolGetUserStatus(mcpContext *MCPToolContext, args GetUserStatusArgs) (string, error) {
	if err := requireID("user_id", args.UserID); err != nil {
		return "", err
	}
	status, _, err := mcpContext.Client.GetUserStatus(mcpContext.Ctx, args.UserID, "")
	if err != nil {
		return "", fmt.Errorf("error fetching user status: %w", err)
	}
	var result strings.Builder
	format.WriteStatus(&result, format.StatusEntry{
		Status:   status,
		Username: p.usernameFor(mcpContext.Ctx, mcpContext.Client, args.UserID),
	})
	return result.String(), nil
}

// toolGetUsersStatuses implements the get_users_statuses tool.
func (p *MattermostToolProvider) toolGetUsersStatuses(mcpContext *MCPToolContext, args GetUsersStatusesArgs) (string, error) {
	if err := requireIDs("user_ids", args.UserIDs); err != nil {
		return "", err
	}
	statuses, _, err := mcpContext.Client.GetUsersStatusesByIds(mcpContext.Ctx, args.UserIDs)
	if err != nil {
		return "", fmt.Errorf("error fetching user statuses: %w", err)
	}
	if len(statuses) == 0 {
		return "no statuses found", nil
	}
	var result strings.Builder
	fmt.Fprintf(&result, "Statuses for %d user(s):\n\n", len(statuses))
	for i, status := range statuses {
		format.WriteStatus(&result, format.StatusEntry{
			HeaderLabel: fmt.Sprintf("Status %d", i+1),
			Status:      status,
		})
	}
	return result.String(), nil
}

// toolGetUserCustomStatus implements the get_user_custom_status tool. There is no
// getter endpoint; the custom status is read from the user profile props.
func (p *MattermostToolProvider) toolGetUserCustomStatus(mcpContext *MCPToolContext, args GetUserCustomStatusArgs) (string, error) {
	if err := requireID("user_id", args.UserID); err != nil {
		return "", err
	}
	user, _, err := mcpContext.Client.GetUser(mcpContext.Ctx, args.UserID, "")
	if err != nil {
		return "", fmt.Errorf("error fetching user: %w", err)
	}
	var result strings.Builder
	format.WriteCustomStatus(&result, args.UserID, user.GetCustomStatus())
	return result.String(), nil
}

// toolSetStatus implements the set_status tool.
func (p *MattermostToolProvider) toolSetStatus(mcpContext *MCPToolContext, args SetStatusArgs) (string, error) {
	switch args.Status {
	case model.StatusOnline, model.StatusAway, model.StatusOffline, model.StatusDnd:
	default:
		return "", fmt.Errorf("invalid status %q (must be online, away, offline, or dnd)", args.Status)
	}

	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	if _, _, err := mcpContext.Client.UpdateUserStatus(mcpContext.Ctx, userID, &model.Status{UserId: userID, Status: args.Status}); err != nil {
		return "", fmt.Errorf("error setting status: %w", err)
	}
	return fmt.Sprintf("Successfully set your status to %s", args.Status), nil
}

// toolSetDnd implements the set_dnd tool.
func (p *MattermostToolProvider) toolSetDnd(mcpContext *MCPToolContext, args SetDndArgs) (string, error) {
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	status := &model.Status{UserId: userID, Status: model.StatusDnd}
	if args.EndTime != "" {
		endMillis, parseErr := parseTimeMillis(args.EndTime)
		if parseErr != nil {
			return "", parseErr
		}
		// DNDEndTime is expressed in seconds.
		status.DNDEndTime = endMillis / 1000
	}

	if _, _, err := mcpContext.Client.UpdateUserStatus(mcpContext.Ctx, userID, status); err != nil {
		return "", fmt.Errorf("error setting do not disturb: %w", err)
	}

	if args.EndTime != "" {
		return fmt.Sprintf("Successfully set Do Not Disturb until %s", args.EndTime), nil
	}
	return "Successfully set Do Not Disturb", nil
}

// toolSetCustomStatus implements the set_custom_status tool.
func (p *MattermostToolProvider) toolSetCustomStatus(mcpContext *MCPToolContext, args SetCustomStatusArgs) (string, error) {
	emoji := strings.Trim(strings.TrimSpace(args.Emoji), ":")
	text := strings.TrimSpace(args.Text)
	if emoji == "" && text == "" {
		return "", fmt.Errorf("provide at least one of emoji or text")
	}
	if len([]rune(text)) > model.CustomStatusTextMaxRunes {
		return "", fmt.Errorf("text must be at most %d characters", model.CustomStatusTextMaxRunes)
	}

	duration := strings.TrimSpace(args.Duration)
	switch duration {
	case "", "thirty_minutes", "one_hour", "four_hours", "today", "this_week", "date_and_time":
	default:
		return "", fmt.Errorf("invalid duration %q (must be thirty_minutes, one_hour, four_hours, today, this_week, or date_and_time)", args.Duration)
	}

	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	var expiresAt time.Time
	if args.ExpiresAt != "" {
		if duration != "" && duration != "date_and_time" {
			return "", fmt.Errorf("cannot specify both expires_at and preset duration %q; omit duration or set duration to date_and_time", duration)
		}
		parsed, parseErr := time.Parse(time.RFC3339, args.ExpiresAt)
		if parseErr != nil {
			return "", fmt.Errorf("invalid expires_at format (expected ISO 8601 / RFC3339, e.g. 2024-01-01T15:00:00Z): %w", parseErr)
		}
		expiresAt = parsed
		duration = "date_and_time"
	} else if duration != "" {
		// Mattermost rejects preset durations with a zero ExpiresAt, so derive
		// the matching future timestamp when the caller omits expires_at.
		now := time.Now().UTC()
		if duration == "today" || duration == "this_week" {
			loc, locErr := p.userTimezoneLocation(mcpContext, userID)
			if locErr != nil {
				return "", locErr
			}
			now = now.In(loc)
		}
		derived, deriveErr := customStatusPresetExpiry(now, duration)
		if deriveErr != nil {
			return "", deriveErr
		}
		expiresAt = derived
	}

	cs := &model.CustomStatus{
		Emoji:     emoji,
		Text:      text,
		Duration:  duration,
		ExpiresAt: expiresAt,
	}
	if _, _, err := mcpContext.Client.UpdateUserCustomStatus(mcpContext.Ctx, userID, cs); err != nil {
		return "", fmt.Errorf("error setting custom status: %w", err)
	}

	var result strings.Builder
	result.WriteString("Successfully set custom status.\n")
	format.WriteCustomStatus(&result, userID, cs)
	return result.String(), nil
}

// toolClearCustomStatus implements the clear_custom_status tool.
func (p *MattermostToolProvider) toolClearCustomStatus(mcpContext *MCPToolContext, _ ClearCustomStatusArgs) (string, error) {
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}

	if _, err := mcpContext.Client.RemoveUserCustomStatus(mcpContext.Ctx, userID); err != nil {
		return "", fmt.Errorf("error clearing custom status: %w", err)
	}
	return "Successfully cleared your custom status", nil
}

func (p *MattermostToolProvider) userTimezoneLocation(mcpContext *MCPToolContext, userID string) (*time.Location, error) {
	if mcpContext == nil || mcpContext.Client == nil || userID == "" {
		return time.UTC, nil
	}
	user, _, err := mcpContext.Client.GetUser(mcpContext.Ctx, userID, "")
	if err != nil {
		return nil, fmt.Errorf("error fetching user timezone: %w", err)
	}
	if user == nil {
		return time.UTC, nil
	}
	tz := strings.TrimSpace(user.GetPreferredTimezone())
	if tz == "" {
		return time.UTC, nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		if p.logger != nil {
			p.logger.Warn("invalid user timezone, falling back to UTC", "timezone", tz, "error", err.Error())
		}
		return time.UTC, nil
	}
	return loc, nil
}

func customStatusPresetExpiry(now time.Time, duration string) (time.Time, error) {
	switch duration {
	case "thirty_minutes":
		return now.Add(30 * time.Minute), nil
	case "one_hour":
		return now.Add(time.Hour), nil
	case "four_hours":
		return now.Add(4 * time.Hour), nil
	case "today":
		return time.Date(now.Year(), now.Month(), now.Day(), 23, 59, 59, 0, now.Location()), nil
	case "this_week":
		daysUntilSunday := (7 - int(now.Weekday())) % 7
		end := now.AddDate(0, 0, daysUntilSunday)
		return time.Date(end.Year(), end.Month(), end.Day(), 23, 59, 59, 0, now.Location()), nil
	case "date_and_time":
		return time.Time{}, fmt.Errorf("expires_at is required when duration is date_and_time")
	default:
		return time.Time{}, fmt.Errorf("invalid duration %q", duration)
	}
}
