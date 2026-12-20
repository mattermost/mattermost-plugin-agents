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

	// Recurrence mirrors Google Calendar's repeat presets (custom expands the same fields).
	RecurrenceOnce     = "once"
	RecurrenceDaily    = "daily"
	RecurrenceWeekly   = "weekly"
	RecurrenceMonthly  = "monthly"
	RecurrenceYearly   = "yearly"
	RecurrenceWeekdays = "weekdays"
	RecurrenceCustom   = "custom"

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
	// Turn-path failure reasons (StatusFailed). Skipped stays precheck/limits-only.
	SkipReasonIncompleteGoal    = "incomplete_goal"
	SkipReasonResultNotReported = "result_not_reported"
	// SkipReasonCanceled marks a running fire a manager canceled.
	SkipReasonCanceled = "canceled"
	// SkipReasonInterrupted marks a running fire whose node stopped (restart,
	// crash) before it finished.
	SkipReasonInterrupted = "interrupted"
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
	Recurrence         string   `json:"recurrence" db:"recurrence"`
	RecurrenceInterval int      `json:"recurrence_interval" db:"recurrenceinterval"`
	MonthWeek          int      `json:"month_week" db:"monthweek"`
	MonthDay           int      `json:"month_day" db:"monthday"`
	Month              int      `json:"month" db:"month"`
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
	r.normalizeRecurrenceFields()
	if err := r.validateRecurrence(); err != nil {
		return err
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
func (r *Routine) ComputeNextRunAt(fromTime time.Time) (int64, error) {
	loc, err := time.LoadLocation(r.Timezone)
	if err != nil {
		return 0, fmt.Errorf("%w: invalid timezone", ErrValidation)
	}
	if !timeOfDayRegex.MatchString(r.TimeOfDay) {
		return 0, fmt.Errorf("%w: time_of_day must be HH:MM", ErrValidation)
	}
	r.normalizeRecurrenceFields()
	if err := r.validateRecurrence(); err != nil {
		return 0, err
	}

	parts := strings.Split(r.TimeOfDay, ":")
	hour, _ := strconv.Atoi(parts[0])
	minute, _ := strconv.Atoi(parts[1])
	interval := max(r.RecurrenceInterval, 1)

	switch r.Recurrence {
	case RecurrenceMonthly:
		return nextMonthlyNthWeekday(fromTime, loc, hour, minute, r.DaysOfWeek, r.MonthWeek, interval)
	case RecurrenceYearly:
		return nextYearly(fromTime, loc, hour, minute, r.Month, r.MonthDay, interval)
	case RecurrenceDaily:
		return nextDaily(fromTime, loc, hour, minute, interval)
	default:
		// once, weekly, weekdays, custom-as-weekly
		return nextByDaysOfWeek(fromTime, loc, hour, minute, r.DaysOfWeek, interval)
	}
}

func (r *Routine) normalizeRecurrenceFields() {
	r.Recurrence = strings.ToLower(strings.TrimSpace(r.Recurrence))
	if r.Recurrence == "" {
		switch {
		case !r.IsRecurring:
			r.Recurrence = RecurrenceOnce
		case r.DaysOfWeek == Weekdays:
			r.Recurrence = RecurrenceWeekdays
		default:
			r.Recurrence = RecurrenceWeekly
		}
	}
	if r.RecurrenceInterval < 1 {
		r.RecurrenceInterval = 1
	}
	switch r.Recurrence {
	case RecurrenceOnce:
		r.IsRecurring = false
	case RecurrenceDaily:
		r.IsRecurring = true
		if r.DaysOfWeek == 0 {
			r.DaysOfWeek = EveryDay
		}
	case RecurrenceWeekdays:
		r.IsRecurring = true
		r.DaysOfWeek = Weekdays
	case RecurrenceWeekly, RecurrenceCustom, RecurrenceMonthly, RecurrenceYearly:
		r.IsRecurring = true
	}
}

func (r *Routine) validateRecurrence() error {
	switch r.Recurrence {
	case RecurrenceOnce, RecurrenceDaily, RecurrenceWeekly, RecurrenceWeekdays, RecurrenceCustom:
		if r.DaysOfWeek < MinDaysOfWeek || r.DaysOfWeek > MaxDaysOfWeek {
			return fmt.Errorf("%w: days_of_week must be between %d and %d", ErrValidation, MinDaysOfWeek, MaxDaysOfWeek)
		}
	case RecurrenceMonthly:
		if r.MonthWeek == 0 || r.MonthWeek < -1 || r.MonthWeek > 4 {
			return fmt.Errorf("%w: month_week must be 1-4 or -1 (last)", ErrValidation)
		}
		if bits := bitsSet(r.DaysOfWeek); bits != 1 {
			return fmt.Errorf("%w: monthly recurrence requires exactly one weekday", ErrValidation)
		}
	case RecurrenceYearly:
		if r.Month < 1 || r.Month > 12 {
			return fmt.Errorf("%w: month must be 1-12", ErrValidation)
		}
		if r.MonthDay < 1 || r.MonthDay > 31 {
			return fmt.Errorf("%w: month_day must be 1-31", ErrValidation)
		}
	default:
		return fmt.Errorf("%w: invalid recurrence", ErrValidation)
	}
	if r.RecurrenceInterval < 1 || r.RecurrenceInterval > 365 {
		return fmt.Errorf("%w: recurrence_interval must be 1-365", ErrValidation)
	}
	return nil
}

func bitsSet(mask int) int {
	n := 0
	for mask != 0 {
		n += mask & 1
		mask >>= 1
	}
	return n
}

func atTimeOfDay(day time.Time, hour, minute int) time.Time {
	return time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, day.Location())
}

func nextByDaysOfWeek(fromTime time.Time, loc *time.Location, hour, minute, daysOfWeek, interval int) (int64, error) {
	localNow := fromTime.In(loc)
	day := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	candidate := atTimeOfDay(day, hour, minute)
	if !candidate.After(localNow) {
		day = day.AddDate(0, 0, 1)
		candidate = atTimeOfDay(day, hour, minute)
	}

	for range 7 {
		weekday := int(candidate.Weekday())
		dayBit := 1 << weekday
		if daysOfWeek&dayBit != 0 {
			if interval > 1 {
				fromDay := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
				fromBit := 1 << int(localNow.Weekday())
				slotToday := atTimeOfDay(fromDay, hour, minute)
				if daysOfWeek&fromBit != 0 && !slotToday.After(localNow) {
					candidate = atTimeOfDay(fromDay, hour, minute).AddDate(0, 0, 7*interval)
				}
			}
			return candidate.UnixMilli(), nil
		}
		day = day.AddDate(0, 0, 1)
		candidate = atTimeOfDay(day, hour, minute)
	}
	return 0, errors.New("no valid day of week")
}

func nextDaily(fromTime time.Time, loc *time.Location, hour, minute, interval int) (int64, error) {
	localNow := fromTime.In(loc)
	day := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	candidate := atTimeOfDay(day, hour, minute)
	if candidate.After(localNow) {
		return candidate.UnixMilli(), nil
	}
	if interval < 1 {
		interval = 1
	}
	day = day.AddDate(0, 0, interval)
	return atTimeOfDay(day, hour, minute).UnixMilli(), nil
}

func nextMonthlyNthWeekday(fromTime time.Time, loc *time.Location, hour, minute, daysOfWeek, monthWeek, interval int) (int64, error) {
	weekday := weekdayFromMask(daysOfWeek)
	if weekday < 0 {
		return 0, fmt.Errorf("%w: monthly recurrence requires a weekday", ErrValidation)
	}
	localNow := fromTime.In(loc)
	year, month := localNow.Year(), localNow.Month()
	for range 48 { // up to 4 years of months
		candidate := nthWeekdayOfMonth(year, month, weekday, monthWeek, hour, minute, loc)
		if candidate.After(localNow) {
			return candidate.UnixMilli(), nil
		}
		month = time.Month(int(month) + interval)
		for month > 12 {
			month -= 12
			year++
		}
	}
	return 0, errors.New("no valid monthly occurrence")
}

func nextYearly(fromTime time.Time, loc *time.Location, hour, minute, month, monthDay, interval int) (int64, error) {
	localNow := fromTime.In(loc)
	year := localNow.Year()
	for range 8 {
		candidate := clampMonthDay(year, time.Month(month), monthDay, hour, minute, loc)
		if candidate.After(localNow) {
			return candidate.UnixMilli(), nil
		}
		year += interval
	}
	return 0, errors.New("no valid yearly occurrence")
}

func weekdayFromMask(daysOfWeek int) int {
	for d := range 7 {
		if daysOfWeek&(1<<d) != 0 {
			return d
		}
	}
	return -1
}

func nthWeekdayOfMonth(year int, month time.Month, weekday, nth, hour, minute int, loc *time.Location) time.Time {
	if nth == -1 {
		// Last weekday: start from day 1 of next month and step back.
		firstNext := time.Date(year, month+1, 1, hour, minute, 0, 0, loc)
		d := firstNext.AddDate(0, 0, -1)
		for int(d.Weekday()) != weekday {
			d = d.AddDate(0, 0, -1)
		}
		return d
	}
	d := time.Date(year, month, 1, hour, minute, 0, 0, loc)
	for int(d.Weekday()) != weekday {
		d = d.AddDate(0, 0, 1)
	}
	d = d.AddDate(0, 0, 7*(nth-1))
	if d.Month() != month {
		// Nth doesn't exist (e.g. 5th); use last.
		return nthWeekdayOfMonth(year, month, weekday, -1, hour, minute, loc)
	}
	return d
}

func clampMonthDay(year int, month time.Month, day, hour, minute int, loc *time.Location) time.Time {
	d := time.Date(year, month, day, hour, minute, 0, 0, loc)
	// time.Date normalizes overflow (e.g. Feb 31 → Mar); clamp back to month end.
	if d.Month() != month {
		d = time.Date(year, month+1, 0, hour, minute, 0, 0, loc)
	}
	return d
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
