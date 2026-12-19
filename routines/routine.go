// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
)

// Day-of-week bitmask constants following Go's time.Weekday (Sunday=0).
// Copied from Mattermost Recaps schedule math for plugin-local use.
const (
	Sunday    = 1 << 0
	Monday    = 1 << 1
	Tuesday   = 1 << 2
	Wednesday = 1 << 3
	Thursday  = 1 << 4
	Friday    = 1 << 5
	Saturday  = 1 << 6

	Weekdays = Monday | Tuesday | Wednesday | Thursday | Friday
	Weekend  = Saturday | Sunday
	EveryDay = Weekdays | Weekend

	MinDaysOfWeek = 1
	MaxDaysOfWeek = 127

	TitleMaxLength  = 255
	PromptMaxRunes  = 32000
	MinInterval     = time.Hour
	DeliveryModeDM  = "dm"
	DeliveryChannel = "channel"

	StatusSuccess = "success"
	StatusFailed  = "failed"
	StatusSkipped = "skipped"
	StatusRunning = "running"
	StatusPending = ""

	SkipReasonDailyLimit       = "daily_limit_reached"
	SkipReasonMinInterval      = "min_interval"
	SkipReasonClusterCapacity  = "cluster_capacity"
	SkipReasonDisabled         = "disabled"
	SkipReasonSystemDisabled   = "system_disabled"
	SkipReasonLicense          = "license"
	SkipReasonAgentUnavailable = "agent_unavailable"
	SkipReasonAccessDenied     = "access_denied"
	SkipReasonChannelDeferred  = "channel_delivery_deferred"
	SkipReasonToolsNeedAsk     = "tools_need_approval"
	SkipReasonSkillsMissing    = "skills_missing"
)

var timeOfDayRegex = regexp.MustCompile(`^([0-1][0-9]|2[0-3]):([0-5][0-9])$`)

// looseTimeOfDayRegex accepts H:MM or HH:MM so Validate can pad before the strict check.
var looseTimeOfDayRegex = regexp.MustCompile(`^(\d{1,2}):([0-5][0-9])$`)

// NormalizeTimeOfDay pads H:MM to HH:MM. Returns false when the value is not a 24-hour clock time.
func NormalizeTimeOfDay(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	parts := looseTimeOfDayRegex.FindStringSubmatch(trimmed)
	if parts == nil {
		return "", false
	}
	hour, err := strconv.Atoi(parts[1])
	if err != nil || hour > 23 {
		return "", false
	}
	return fmt.Sprintf("%02d:%s", hour, parts[2]), true
}

// Routine is a durable schedule that starts an agent turn.
type Routine struct {
	ID                 string   `json:"id" db:"id"`
	Title              string   `json:"title" db:"title"`
	Prompt             string   `json:"prompt" db:"prompt"`
	AgentID            string   `json:"agent_id" db:"agentid"`
	OwnerUserID        string   `json:"owner_user_id" db:"owneruserid"`
	DaysOfWeek         int      `json:"days_of_week" db:"daysofweek"`
	TimeOfDay          string   `json:"time_of_day" db:"timeofday"`
	Timezone           string   `json:"timezone" db:"timezone"`
	IsRecurring        bool     `json:"is_recurring" db:"isrecurring"`
	Enabled            bool     `json:"enabled" db:"enabled"`
	DeliveryMode       string   `json:"delivery_mode" db:"deliverymode"`
	DeliveryUserID     string   `json:"delivery_user_id" db:"deliveryuserid"`
	DeliveryChannelID  string   `json:"delivery_channel_id" db:"deliverychannelid"`
	DeliveryRootPostID string   `json:"delivery_root_post_id,omitempty" db:"deliveryrootpostid"`
	ActingUserID       string   `json:"acting_user_id,omitempty" db:"actinguserid"`
	SkillIDs           []string `json:"skill_ids" db:"-"`
	SkillIDsJSON       []byte   `json:"-" db:"skillids"`
	NextRunAt          int64    `json:"next_run_at" db:"nextrunat"`
	LastRunAt          int64    `json:"last_run_at" db:"lastrunat"`
	RunCount           int      `json:"run_count" db:"runcount"`
	LastStatus         string   `json:"last_status" db:"laststatus"`
	LastSkipReason     string   `json:"last_skip_reason,omitempty" db:"lastskipreason"`
	LastConversationID string   `json:"last_conversation_id,omitempty" db:"lastconversationid"`
	LastPostID         string   `json:"last_post_id,omitempty" db:"lastpostid"`
	CreateAt           int64    `json:"create_at" db:"createat"`
	UpdateAt           int64    `json:"update_at" db:"updateat"`
	DeleteAt           int64    `json:"delete_at" db:"deleteat"`
}

// RoutineRun is one fire attempt (scheduled or skipped).
type RoutineRun struct {
	ID             string `json:"id" db:"id"`
	RoutineID      string `json:"routine_id" db:"routineid"`
	AgentID        string `json:"agent_id" db:"agentid"`
	ScheduledFor   int64  `json:"scheduled_for" db:"scheduledfor"`
	StartedAt      int64  `json:"started_at" db:"startedat"`
	FinishedAt     int64  `json:"finished_at" db:"finishedat"`
	Status         string `json:"status" db:"status"`
	SkipReason     string `json:"skip_reason,omitempty" db:"skipreason"`
	ConversationID string `json:"conversation_id,omitempty" db:"conversationid"`
	PostID         string `json:"post_id,omitempty" db:"postid"`
	CreateAt       int64  `json:"create_at" db:"createat"`
}

// MarshalSkillIDs encodes SkillIDs into SkillIDsJSON for persistence.
func (r *Routine) MarshalSkillIDs() error {
	if r.SkillIDs == nil {
		r.SkillIDs = []string{}
	}
	b, err := json.Marshal(r.SkillIDs)
	if err != nil {
		return fmt.Errorf("marshal skill_ids: %w", err)
	}
	r.SkillIDsJSON = b
	return nil
}

// UnmarshalSkillIDs decodes SkillIDsJSON into SkillIDs. Empty JSON becomes [].
func (r *Routine) UnmarshalSkillIDs() error {
	if len(r.SkillIDsJSON) == 0 {
		r.SkillIDs = []string{}
		return nil
	}
	if err := json.Unmarshal(r.SkillIDsJSON, &r.SkillIDs); err != nil {
		return fmt.Errorf("unmarshal skill_ids: %w", err)
	}
	if r.SkillIDs == nil {
		r.SkillIDs = []string{}
	}
	return nil
}

// Validate checks create/update fields. Channel delivery is deferred in PR1.
func (r *Routine) Validate() error {
	if strings.TrimSpace(r.Title) == "" {
		return fmt.Errorf("%w: title is required", ErrValidation)
	}
	if len([]rune(r.Title)) > TitleMaxLength {
		return fmt.Errorf("%w: title must be at most %d characters", ErrValidation, TitleMaxLength)
	}
	if strings.TrimSpace(r.Prompt) == "" {
		return fmt.Errorf("%w: prompt is required", ErrValidation)
	}
	if len([]rune(r.Prompt)) > PromptMaxRunes {
		return fmt.Errorf("%w: prompt is too long", ErrValidation)
	}
	if !model.IsValidId(r.AgentID) {
		return fmt.Errorf("%w: agent_id is required", ErrValidation)
	}
	if !model.IsValidId(r.OwnerUserID) {
		return fmt.Errorf("%w: owner_user_id is required", ErrValidation)
	}
	if r.DaysOfWeek < MinDaysOfWeek || r.DaysOfWeek > MaxDaysOfWeek {
		return fmt.Errorf("%w: days_of_week must be between %d and %d", ErrValidation, MinDaysOfWeek, MaxDaysOfWeek)
	}
	r.Timezone = strings.TrimSpace(r.Timezone)
	if normalized, ok := NormalizeTimeOfDay(r.TimeOfDay); ok {
		r.TimeOfDay = normalized
	}
	if !timeOfDayRegex.MatchString(r.TimeOfDay) {
		return fmt.Errorf("%w: time_of_day must be HH:MM", ErrValidation)
	}
	if _, err := time.LoadLocation(r.Timezone); err != nil {
		return fmt.Errorf("%w: invalid timezone", ErrValidation)
	}
	switch r.DeliveryMode {
	case DeliveryModeDM:
		if !model.IsValidId(r.DeliveryUserID) {
			return fmt.Errorf("%w: delivery_user_id is required for DM delivery", ErrValidation)
		}
	case DeliveryChannel:
		return fmt.Errorf("%w: channel delivery is not available yet", ErrValidation)
	default:
		return fmt.Errorf("%w: delivery_mode must be %q", ErrValidation, DeliveryModeDM)
	}
	if r.ActingUserID != "" && !model.IsValidId(r.ActingUserID) {
		return fmt.Errorf("%w: acting_user_id is invalid", ErrValidation)
	}
	for _, id := range r.SkillIDs {
		if !model.IsValidId(id) {
			return fmt.Errorf("%w: skill_ids must be valid IDs", ErrValidation)
		}
	}
	return nil
}

// ComputeNextRunAt calculates the next scheduled execution time in UTC milliseconds.
// Copied from Mattermost Recaps ScheduledRecap.ComputeNextRunAt.
func (r *Routine) ComputeNextRunAt(fromTime time.Time) (int64, error) {
	loc, err := time.LoadLocation(r.Timezone)
	if err != nil {
		return 0, fmt.Errorf("%w: invalid timezone", ErrValidation)
	}
	if !timeOfDayRegex.MatchString(r.TimeOfDay) {
		return 0, fmt.Errorf("%w: time_of_day must be HH:MM", ErrValidation)
	}
	if r.DaysOfWeek < MinDaysOfWeek || r.DaysOfWeek > MaxDaysOfWeek {
		return 0, fmt.Errorf("%w: days_of_week out of range", ErrValidation)
	}

	parts := strings.Split(r.TimeOfDay, ":")
	hour, _ := strconv.Atoi(parts[0])
	minute, _ := strconv.Atoi(parts[1])

	localNow := fromTime.In(loc)
	day := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	candidate := time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, loc)
	if !candidate.After(localNow) {
		day = day.AddDate(0, 0, 1)
		candidate = time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, loc)
	}

	for range 7 {
		weekday := int(candidate.Weekday())
		dayBit := 1 << weekday
		if r.DaysOfWeek&dayBit != 0 {
			return candidate.UnixMilli(), nil
		}
		day = day.AddDate(0, 0, 1)
		candidate = time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, loc)
	}
	return 0, errors.New("no valid day of week")
}

// IntervalTooShort reports whether the schedule would fire more often than MinInterval.
// Recurring day+time schedules are always at least 24h apart for a given day bit;
// this guards one-shot reschedules and future denser triggers.
func (r *Routine) IntervalTooShort(fromTime time.Time, previousNext int64) bool {
	if previousNext <= 0 {
		return false
	}
	next, err := r.ComputeNextRunAt(fromTime)
	if err != nil {
		return false
	}
	return next-previousNext < MinInterval.Milliseconds() && next != previousNext
}
