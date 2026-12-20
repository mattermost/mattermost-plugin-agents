// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost/server/public/model"
)

// ConfigProvider exposes system-wide Routines settings.
type ConfigProvider interface {
	EnableRoutines() bool
	RoutineSettings() Settings
}

// LicenseChecker gates Enterprise capability and exposes the Mattermost
// developer-mode flag (EnableDeveloper + EnableTesting).
type LicenseChecker interface {
	Check(enterprise.Capability) error
	Allows(enterprise.Capability) bool
	IsDevelopment() bool
}

// Scheduler schedules and cancels JobOnce fires.
type Scheduler interface {
	ScheduleOnce(key string, runAt time.Time, props any) error
	Cancel(key string)
}

// CreateInput is the create payload (admin editor).
type CreateInput struct {
	Title              string
	Prompt             string
	AgentID            string
	OwnerUserID        string
	DaysOfWeek         int
	TimeOfDay          string
	Timezone           string
	IsRecurring        bool
	Recurrence         string
	RecurrenceInterval int
	MonthWeek          int
	MonthDay           int
	Month              int
	Enabled            bool
	DeliveryMode       string
	DeliveryUserID     string
	DeliveryChannelID  string
	DeliveryRootPostID string
	ActingUserID       string
	SkillIDs           []string
}

// UpdateInput is the update payload.
type UpdateInput struct {
	Title              string
	Prompt             string
	DaysOfWeek         int
	TimeOfDay          string
	Timezone           string
	IsRecurring        bool
	Recurrence         string
	RecurrenceInterval int
	MonthWeek          int
	MonthDay           int
	Month              int
	DeliveryMode       string
	DeliveryUserID     string
	DeliveryChannelID  string
	DeliveryRootPostID string
	ActingUserID       string
	SkillIDs           []string
	UpdatedAt          int64
}

// ImmediateRunner runs a Routine outside the JobOnce schedule (Run now).
type ImmediateRunner interface {
	FireNow(ctx context.Context, routineID string) (Routine, error)
}

// RunCanceler cancels a Routine's running fire (usually *Worker).
type RunCanceler interface {
	CancelRun(ctx context.Context, r Routine) (Routine, error)
}

// Service owns CRUD + schedule enqueue for Routines.
type Service struct {
	store    Persistence
	config   ConfigProvider
	license  LicenseChecker
	schedule Scheduler
	runner   ImmediateRunner
	canceler RunCanceler
	log      Logger
	now      func() time.Time
}

// NewService wires a Routines service.
func NewService(store Persistence, config ConfigProvider, license LicenseChecker, schedule Scheduler) *Service {
	return &Service{
		store:    store,
		config:   config,
		license:  license,
		schedule: schedule,
		now:      time.Now,
	}
}

// SetLogger installs an optional logger for best-effort schedule enqueue warnings.
func (s *Service) SetLogger(log Logger) {
	if s == nil {
		return
	}
	s.log = log
}

// SetImmediateRunner installs the Run-now fire path (usually *Worker).
func (s *Service) SetImmediateRunner(runner ImmediateRunner) {
	if s == nil {
		return
	}
	s.runner = runner
}

// RunNow fires an enabled Routine immediately. Advances the schedule like a
// scheduled fire. Successful runs stay silent; skips/failures notify the delivery user.
func (s *Service) RunNow(ctx context.Context, id string) (Routine, error) {
	if err := s.requireFeature(); err != nil {
		return Routine{}, err
	}
	if s.runner == nil {
		return Routine{}, fmt.Errorf("%w: fire runner unavailable", ErrDisabled)
	}
	if _, err := s.store.Get(id); err != nil {
		return Routine{}, err
	}
	return s.runner.FireNow(ctx, id)
}

// SetRunCanceler installs the cancel path for running fires (usually *Worker).
func (s *Service) SetRunCanceler(canceler RunCanceler) {
	if s == nil {
		return
	}
	s.canceler = canceler
}

// CancelRun cancels the running fire of a Routine owned by agentID. Missing or
// foreign Routines are ErrNotFound; a Routine with no running fire is
// ErrNotRunning.
func (s *Service) CancelRun(ctx context.Context, agentID, routineID string) (Routine, error) {
	if err := s.requireFeature(); err != nil {
		return Routine{}, err
	}
	if s.canceler == nil {
		return Routine{}, fmt.Errorf("%w: cancel unavailable", ErrDisabled)
	}
	r, err := s.store.Get(routineID)
	if err != nil {
		return Routine{}, err
	}
	if r.AgentID != agentID {
		return Routine{}, ErrNotFound
	}
	return s.canceler.CancelRun(ctx, r)
}

func (s *Service) requireFeature() error {
	if s.config == nil || !s.config.EnableRoutines() {
		return ErrDisabled
	}
	if s.license != nil {
		if err := s.license.Check(enterprise.CapRoutines); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) limits() ResolvedLimits {
	if s.config == nil {
		return ResolveLimits(nil)
	}
	st := s.config.RoutineSettings()
	return ResolveLimits(&st)
}

// enforceSuccessMinInterval is the post-success 60m gap used by Update and
// fire prechecks. Disabled on development servers so schedules can fire more
// often while testing; production behavior is unchanged.
func (s *Service) enforceSuccessMinInterval(limits ResolvedLimits) bool {
	if !limits.EnforceMinInterval || limits.MinIntervalMinutes <= 0 {
		return false
	}
	if s != nil && s.license != nil && s.license.IsDevelopment() {
		return false
	}
	return true
}

// Create creates a Routine for an agent and schedules the next fire when enabled.
func (s *Service) Create(_ context.Context, in CreateInput) (Routine, error) {
	if err := s.requireFeature(); err != nil {
		return Routine{}, err
	}
	if in.SkillIDs == nil {
		in.SkillIDs = []string{}
	}
	if in.DeliveryMode == "" {
		in.DeliveryMode = DeliveryModeDM
	}
	r := Routine{
		Title:              in.Title,
		Prompt:             in.Prompt,
		AgentID:            in.AgentID,
		OwnerUserID:        in.OwnerUserID,
		DaysOfWeek:         in.DaysOfWeek,
		TimeOfDay:          in.TimeOfDay,
		Timezone:           in.Timezone,
		IsRecurring:        in.IsRecurring,
		Recurrence:         in.Recurrence,
		RecurrenceInterval: in.RecurrenceInterval,
		MonthWeek:          in.MonthWeek,
		MonthDay:           in.MonthDay,
		Month:              in.Month,
		Enabled:            in.Enabled,
		DeliveryMode:       in.DeliveryMode,
		DeliveryUserID:     in.DeliveryUserID,
		DeliveryChannelID:  in.DeliveryChannelID,
		DeliveryRootPostID: in.DeliveryRootPostID,
		ActingUserID:       in.ActingUserID,
		SkillIDs:           in.SkillIDs,
	}
	if err := r.Validate(); err != nil {
		return Routine{}, err
	}

	limits := s.limits()
	if limits.EnforceScheduled && !IsUnlimited(limits.MaxScheduledPerAgent) {
		n, err := s.store.CountByAgent(in.AgentID)
		if err != nil {
			return Routine{}, err
		}
		if n >= limits.MaxScheduledPerAgent {
			return Routine{}, fmt.Errorf("%w: max %d scheduled routines per agent", ErrLimitExceeded, limits.MaxScheduledPerAgent)
		}
	}

	now := s.now()
	if r.Enabled {
		next, err := r.ComputeNextRunAt(now)
		if err != nil {
			return Routine{}, err
		}
		if limits.EnforceMinInterval && limits.MinIntervalMinutes > 0 {
			// First schedule: ensure next is at least min interval from now.
			minNext := now.Add(time.Duration(limits.MinIntervalMinutes) * time.Minute).UnixMilli()
			if next < minNext {
				// Recompute from minNext boundary.
				next2, err := r.ComputeNextRunAt(time.UnixMilli(minNext))
				if err != nil {
					return Routine{}, err
				}
				next = next2
			}
		}
		r.NextRunAt = next
	}

	created, err := s.store.Create(r)
	if err != nil {
		return Routine{}, err
	}
	// Persist succeeded: schedule is best-effort. Failing the request after insert
	// left orphan rows and made agent Save report "Routines could not be saved"
	// when JobOnce was not started yet (or ScheduleOnce otherwise failed).
	s.enqueueBestEffort(created)
	return created, nil
}

// Get returns a Routine by ID.
func (s *Service) Get(_ context.Context, id string) (Routine, error) {
	return s.store.Get(id)
}

// ListByAgent lists Routines for an agent.
func (s *Service) ListByAgent(_ context.Context, agentID string) ([]Routine, error) {
	list, err := s.store.ListByAgent(agentID)
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []Routine{}
	}
	return list, nil
}

// ListRuns returns fire history for a Routine owned by agentID.
func (s *Service) ListRuns(_ context.Context, agentID, routineID string) ([]RoutineRun, error) {
	if err := s.requireFeature(); err != nil {
		return nil, err
	}
	r, err := s.store.Get(routineID)
	if err != nil {
		return nil, err
	}
	if r.AgentID != agentID {
		return nil, ErrNotFound
	}
	list, err := s.store.ListRuns(routineID, DefaultListRunsLimit)
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []RoutineRun{}
	}
	return list, nil
}

// GetRun returns one fire attempt for a Routine owned by agentID.
func (s *Service) GetRun(_ context.Context, agentID, routineID, runID string) (RoutineRun, error) {
	if err := s.requireFeature(); err != nil {
		return RoutineRun{}, err
	}
	r, err := s.store.Get(routineID)
	if err != nil {
		return RoutineRun{}, err
	}
	if r.AgentID != agentID {
		return RoutineRun{}, ErrNotFound
	}
	run, err := s.store.GetRun(runID)
	if err != nil {
		return RoutineRun{}, err
	}
	if run.RoutineID != routineID || run.AgentID != agentID {
		return RoutineRun{}, ErrNotFound
	}
	return run, nil
}

// Update updates a Routine and reschedules when needed.
func (s *Service) Update(_ context.Context, id string, in UpdateInput) (Routine, error) {
	if err := s.requireFeature(); err != nil {
		return Routine{}, err
	}
	current, err := s.store.Get(id)
	if err != nil {
		return Routine{}, err
	}
	previous := current

	if in.SkillIDs == nil {
		in.SkillIDs = []string{}
	}
	current.Title = in.Title
	current.Prompt = in.Prompt
	current.DaysOfWeek = in.DaysOfWeek
	current.TimeOfDay = in.TimeOfDay
	current.Timezone = in.Timezone
	current.IsRecurring = in.IsRecurring
	current.Recurrence = in.Recurrence
	current.RecurrenceInterval = in.RecurrenceInterval
	current.MonthWeek = in.MonthWeek
	current.MonthDay = in.MonthDay
	current.Month = in.Month
	current.DeliveryMode = in.DeliveryMode
	if current.DeliveryMode == "" {
		current.DeliveryMode = DeliveryModeDM
	}
	current.DeliveryUserID = in.DeliveryUserID
	current.DeliveryChannelID = in.DeliveryChannelID
	current.DeliveryRootPostID = in.DeliveryRootPostID
	current.ActingUserID = in.ActingUserID
	current.SkillIDs = in.SkillIDs

	if valErr := current.Validate(); valErr != nil {
		return Routine{}, valErr
	}

	now := s.now()
	limits := s.limits()
	if current.Enabled {
		next, nextErr := current.ComputeNextRunAt(now)
		if nextErr != nil {
			return Routine{}, nextErr
		}
		// Only successful fires enforce the min gap. Skipped/failed attempts
		// (e.g. agent unavailable) must not push an edited soon-slot to the
		// next calendar day. Development mode skips this throttle.
		if s.enforceSuccessMinInterval(limits) &&
			current.LastRunAt > 0 && current.LastStatus == StatusSuccess {
			minNext := time.UnixMilli(current.LastRunAt).Add(time.Duration(limits.MinIntervalMinutes) * time.Minute).UnixMilli()
			if next < minNext {
				next2, next2Err := current.ComputeNextRunAt(time.UnixMilli(minNext))
				if next2Err != nil {
					return Routine{}, next2Err
				}
				next = next2
			}
		}
		current.NextRunAt = next
	} else {
		current.NextRunAt = 0
	}

	updated, err := s.store.Update(current, in.UpdatedAt)
	if err != nil {
		return Routine{}, err
	}
	if !updated.Enabled || updated.NextRunAt != previous.NextRunAt {
		s.cancelPending(previous)
	}
	if updated.Enabled && updated.NextRunAt != previous.NextRunAt {
		s.enqueueBestEffort(updated)
	}
	return updated, nil
}

// Delete soft-deletes a Routine and cancels its pending job.
func (s *Service) Delete(_ context.Context, id string) error {
	if err := s.requireFeature(); err != nil {
		return err
	}
	current, err := s.store.Get(id)
	if err != nil {
		return err
	}
	if err := s.store.SoftDelete(id); err != nil {
		return err
	}
	s.cancelPending(current)
	return nil
}

// SetEnabled pauses or resumes a Routine.
func (s *Service) SetEnabled(_ context.Context, id string, enabled bool) (Routine, error) {
	if err := s.requireFeature(); err != nil {
		return Routine{}, err
	}
	current, err := s.store.Get(id)
	if err != nil {
		return Routine{}, err
	}
	if current.Enabled == enabled {
		return current, nil
	}
	previous := current

	next := int64(0)
	if enabled {
		n, nextErr := current.ComputeNextRunAt(s.now())
		if nextErr != nil {
			return Routine{}, nextErr
		}
		next = n
	}
	updated, err := s.store.SetEnabled(id, enabled, next, current.Enabled)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return Routine{}, ErrStaleUpdate
		}
		return Routine{}, err
	}
	if !updated.Enabled || updated.NextRunAt != previous.NextRunAt {
		s.cancelPending(previous)
	}
	if updated.Enabled && updated.NextRunAt != previous.NextRunAt {
		s.enqueueBestEffort(updated)
	}
	return updated, nil
}

func (s *Service) enqueueBestEffort(r Routine) {
	if err := s.enqueue(r); err != nil && s.log != nil {
		s.log.LogWarn("routines: schedule enqueue failed after persist",
			"error", err,
			"routine_id", r.ID,
			"next_run_at", r.NextRunAt,
		)
	}
}

func (s *Service) enqueue(r Routine) error {
	if s.schedule == nil || !r.Enabled || r.NextRunAt <= 0 {
		return nil
	}
	key := FireJobKey(r.ID, r.NextRunAt)
	runAt := time.UnixMilli(r.NextRunAt)
	// Past-due jobs fire as soon as the JobOnce timer sees a non-positive wait.
	if err := s.schedule.ScheduleOnce(key, runAt, FireJob{
		RoutineID:    r.ID,
		ScheduledFor: r.NextRunAt,
	}); err != nil {
		return fmt.Errorf("schedule routine fire: %w", err)
	}
	return nil
}

// EnsureScheduled re-enqueues JobOnce keys for every enabled Routine that has a
// next_run_at. Used on activate and by the safety-net ticker so soft-fail
// enqueues (scheduler not ready) and lost KV keys still fire. Duplicate keys
// are ignored.
func (s *Service) EnsureScheduled(_ context.Context) {
	if s.schedule == nil || s.config == nil || !s.config.EnableRoutines() {
		return
	}
	list, err := s.store.ListEnabledScheduled(500)
	if err != nil {
		if s.log != nil {
			s.log.LogWarn("routines: ensure scheduled list failed", "error", err)
		}
		return
	}
	for _, r := range list {
		s.enqueueBestEffort(r)
	}
}

func (s *Service) cancelPending(r Routine) {
	if s.schedule == nil || r.NextRunAt <= 0 {
		return
	}
	s.schedule.Cancel(FireJobKey(r.ID, r.NextRunAt))
}

// FireJobKey builds the JobOnce key for a fire.
func FireJobKey(routineID string, scheduledFor int64) string {
	return fmt.Sprintf("routine_fire_%s_%d", routineID, scheduledFor)
}

// MidnightInTimezone returns the start of the calendar day containing t in tz.
func MidnightInTimezone(t time.Time, tz string) (time.Time, error) {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.Time{}, err
	}
	local := t.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc), nil
}

// Ensure model.NewId is used — silence unused if compile complains.
var _ = model.NewId
