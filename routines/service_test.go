// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubConfig struct {
	enabled  bool
	settings Settings
}

func (c stubConfig) EnableRoutines() bool      { return c.enabled }
func (c stubConfig) RoutineSettings() Settings { return c.settings }

type stubLicense struct {
	err         error
	allows      bool
	development bool
}

func (l stubLicense) Check(enterprise.Capability) error { return l.err }
func (l stubLicense) Allows(enterprise.Capability) bool { return l.allows }
func (l stubLicense) IsDevelopment() bool               { return l.development }

type recordingScheduler struct {
	scheduled []string
	canceled  []string
}

func (s *recordingScheduler) ScheduleOnce(key string, _ time.Time, _ any) error {
	s.scheduled = append(s.scheduled, key)
	return nil
}

func (s *recordingScheduler) Cancel(key string) {
	s.canceled = append(s.canceled, key)
}

func baseCreateInput(agentID string) CreateInput {
	return CreateInput{
		Title:          "Morning brief",
		Prompt:         "Summarize unreads",
		AgentID:        agentID,
		OwnerUserID:    model.NewId(),
		DaysOfWeek:     EveryDay,
		TimeOfDay:      "15:00",
		Timezone:       "UTC",
		IsRecurring:    true,
		Enabled:        true,
		DeliveryMode:   DeliveryModeDM,
		DeliveryUserID: model.NewId(),
		SkillIDs:       []string{},
	}
}

func TestServiceCreate(t *testing.T) {
	fixedNow := time.Date(2026, 3, 18, 10, 0, 0, 0, time.UTC)
	agentID := model.NewId()

	tests := []struct {
		name      string
		enabled   bool
		settings  Settings
		seed      int
		in        func() CreateInput
		wantErr   error
		wantSched bool
		checkNext func(t *testing.T, next int64)
	}{
		{
			name:    "feature disabled",
			enabled: false,
			in:      func() CreateInput { return baseCreateInput(agentID) },
			wantErr: ErrDisabled,
		},
		{
			name:    "max scheduled per agent",
			enabled: true,
			settings: Settings{
				DefaultLimits:            &LimitSettings{MaxScheduledPerAgent: model.NewPointer(1)},
				EnforceScheduledPerAgent: model.NewPointer(true),
				EnforceMinInterval:       model.NewPointer(false),
			},
			seed:    1,
			in:      func() CreateInput { return baseCreateInput(agentID) },
			wantErr: ErrLimitExceeded,
		},
		{
			name:    "enabled false skips scheduling",
			enabled: true,
			settings: Settings{
				EnforceMinInterval: model.NewPointer(false),
			},
			in: func() CreateInput {
				in := baseCreateInput(agentID)
				in.Enabled = false
				return in
			},
			wantSched: false,
		},
		{
			name:    "min interval bumps first fire",
			enabled: true,
			settings: Settings{
				DefaultLimits:      &LimitSettings{MinIntervalMinutes: model.NewPointer(60)},
				EnforceMinInterval: model.NewPointer(true),
			},
			in: func() CreateInput {
				in := baseCreateInput(agentID)
				in.TimeOfDay = "10:30" // would be 30m from fixedNow without bump
				return in
			},
			wantSched: true,
			checkNext: func(t *testing.T, next int64) {
				t.Helper()
				minNext := fixedNow.Add(60 * time.Minute).UnixMilli()
				assert.GreaterOrEqual(t, next, minNext)
			},
		},
		{
			name:      "happy path schedules",
			enabled:   true,
			settings:  Settings{EnforceMinInterval: model.NewPointer(false)},
			in:        func() CreateInput { return baseCreateInput(agentID) },
			wantSched: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := NewMemStoreForTest()
			for i := 0; i < tc.seed; i++ {
				_, err := store.Create(Routine{
					Title: "seed", Prompt: "p", AgentID: agentID, OwnerUserID: model.NewId(),
					DaysOfWeek: EveryDay, TimeOfDay: "09:00", Timezone: "UTC",
					DeliveryMode: DeliveryModeDM, DeliveryUserID: model.NewId(), SkillIDs: []string{},
				})
				require.NoError(t, err)
			}
			sched := &recordingScheduler{}
			svc := NewService(store, stubConfig{enabled: tc.enabled, settings: tc.settings}, stubLicense{allows: true}, sched)
			svc.now = func() time.Time { return fixedNow }

			created, err := svc.Create(context.Background(), tc.in())
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				assert.Empty(t, sched.scheduled)
				return
			}
			require.NoError(t, err)
			if tc.wantSched {
				require.Len(t, sched.scheduled, 1)
				assert.Equal(t, FireJobKey(created.ID, created.NextRunAt), sched.scheduled[0])
			} else {
				assert.Empty(t, sched.scheduled)
				assert.Zero(t, created.NextRunAt)
			}
			if tc.checkNext != nil {
				tc.checkNext(t, created.NextRunAt)
			}
		})
	}
}

func TestServiceUpdateStaleAndReschedule(t *testing.T) {
	store := NewMemStoreForTest()
	sched := &recordingScheduler{}
	svc := NewService(store, stubConfig{enabled: true, settings: Settings{EnforceMinInterval: model.NewPointer(false)}}, stubLicense{allows: true}, sched)
	fixedNow := time.Date(2026, 3, 18, 10, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return fixedNow }

	created, err := svc.Create(context.Background(), baseCreateInput(model.NewId()))
	require.NoError(t, err)
	require.NotEmpty(t, sched.scheduled)
	sched.scheduled = nil

	_, err = svc.Update(context.Background(), created.ID, UpdateInput{
		Title: "Renamed", Prompt: created.Prompt, DaysOfWeek: created.DaysOfWeek,
		TimeOfDay: created.TimeOfDay, Timezone: created.Timezone, IsRecurring: true,
		DeliveryMode: DeliveryModeDM, DeliveryUserID: created.DeliveryUserID,
		SkillIDs: []string{}, UpdatedAt: created.UpdateAt - 1,
	})
	require.ErrorIs(t, err, ErrStaleUpdate)

	updated, err := svc.Update(context.Background(), created.ID, UpdateInput{
		Title: "Renamed", Prompt: created.Prompt, DaysOfWeek: created.DaysOfWeek,
		TimeOfDay: "16:00", Timezone: created.Timezone, IsRecurring: true,
		DeliveryMode: DeliveryModeDM, DeliveryUserID: created.DeliveryUserID,
		SkillIDs: []string{}, UpdatedAt: created.UpdateAt,
	})
	require.NoError(t, err)
	assert.Equal(t, "Renamed", updated.Title)
	require.NotEmpty(t, sched.canceled)
	require.Len(t, sched.scheduled, 1)
}

func TestServiceUpdateMinIntervalIgnoresSkippedLastRun(t *testing.T) {
	store := NewMemStoreForTest()
	sched := &recordingScheduler{}
	svc := NewService(store, stubConfig{enabled: true, settings: Settings{
		DefaultLimits:      &LimitSettings{MinIntervalMinutes: model.NewPointer(60)},
		EnforceMinInterval: model.NewPointer(true),
	}}, stubLicense{allows: true}, sched)
	// Wednesday 14:15 — a skipped fire just happened; user edits time to 14:56.
	fixedNow := time.Date(2026, 3, 18, 14, 15, 0, 0, time.UTC)
	svc.now = func() time.Time { return fixedNow }

	seeded, err := store.Create(Routine{
		Title: "t", Prompt: "p", AgentID: model.NewId(), OwnerUserID: model.NewId(),
		DaysOfWeek: EveryDay, TimeOfDay: "14:15", Timezone: "UTC", IsRecurring: true,
		Enabled: true, DeliveryMode: DeliveryModeDM, DeliveryUserID: model.NewId(),
		SkillIDs: []string{}, LastRunAt: fixedNow.UnixMilli(), LastStatus: StatusSkipped,
		LastSkipReason: SkipReasonAgentUnavailable,
	})
	require.NoError(t, err)

	updated, err := svc.Update(context.Background(), seeded.ID, UpdateInput{
		Title: seeded.Title, Prompt: seeded.Prompt, DaysOfWeek: EveryDay,
		TimeOfDay: "14:56", Timezone: seeded.Timezone, IsRecurring: true,
		DeliveryMode: DeliveryModeDM, DeliveryUserID: seeded.DeliveryUserID,
		SkillIDs: []string{}, UpdatedAt: seeded.UpdateAt,
	})
	require.NoError(t, err)
	want := time.Date(2026, 3, 18, 14, 56, 0, 0, time.UTC).UnixMilli()
	assert.Equal(t, want, updated.NextRunAt, "skipped last run must not bump a same-day edit past min interval")
}

func TestServiceUpdateMinIntervalHonorsSuccessfulLastRun(t *testing.T) {
	store := NewMemStoreForTest()
	sched := &recordingScheduler{}
	svc := NewService(store, stubConfig{enabled: true, settings: Settings{
		DefaultLimits:      &LimitSettings{MinIntervalMinutes: model.NewPointer(60)},
		EnforceMinInterval: model.NewPointer(true),
	}}, stubLicense{allows: true}, sched)
	fixedNow := time.Date(2026, 3, 18, 14, 15, 0, 0, time.UTC)
	svc.now = func() time.Time { return fixedNow }

	seeded, err := store.Create(Routine{
		Title: "t", Prompt: "p", AgentID: model.NewId(), OwnerUserID: model.NewId(),
		DaysOfWeek: EveryDay, TimeOfDay: "14:15", Timezone: "UTC", IsRecurring: true,
		Enabled: true, DeliveryMode: DeliveryModeDM, DeliveryUserID: model.NewId(),
		SkillIDs: []string{}, LastRunAt: fixedNow.UnixMilli(), LastStatus: StatusSuccess,
	})
	require.NoError(t, err)

	updated, err := svc.Update(context.Background(), seeded.ID, UpdateInput{
		Title: seeded.Title, Prompt: seeded.Prompt, DaysOfWeek: EveryDay,
		TimeOfDay: "14:56", Timezone: seeded.Timezone, IsRecurring: true,
		DeliveryMode: DeliveryModeDM, DeliveryUserID: seeded.DeliveryUserID,
		SkillIDs: []string{}, UpdatedAt: seeded.UpdateAt,
	})
	require.NoError(t, err)
	want := time.Date(2026, 3, 19, 14, 56, 0, 0, time.UTC).UnixMilli()
	assert.Equal(t, want, updated.NextRunAt, "successful last run still enforces min interval")
}

func TestServiceUpdateMinIntervalSkippedInDevelopment(t *testing.T) {
	store := NewMemStoreForTest()
	sched := &recordingScheduler{}
	svc := NewService(store, stubConfig{enabled: true, settings: Settings{
		DefaultLimits:      &LimitSettings{MinIntervalMinutes: model.NewPointer(60)},
		EnforceMinInterval: model.NewPointer(true),
	}}, stubLicense{allows: true, development: true}, sched)
	fixedNow := time.Date(2026, 3, 18, 14, 15, 0, 0, time.UTC)
	svc.now = func() time.Time { return fixedNow }

	seeded, err := store.Create(Routine{
		Title: "t", Prompt: "p", AgentID: model.NewId(), OwnerUserID: model.NewId(),
		DaysOfWeek: EveryDay, TimeOfDay: "14:15", Timezone: "UTC", IsRecurring: true,
		Enabled: true, DeliveryMode: DeliveryModeDM, DeliveryUserID: model.NewId(),
		SkillIDs: []string{}, LastRunAt: fixedNow.UnixMilli(), LastStatus: StatusSuccess,
	})
	require.NoError(t, err)

	updated, err := svc.Update(context.Background(), seeded.ID, UpdateInput{
		Title: seeded.Title, Prompt: seeded.Prompt, DaysOfWeek: EveryDay,
		TimeOfDay: "14:56", Timezone: seeded.Timezone, IsRecurring: true,
		DeliveryMode: DeliveryModeDM, DeliveryUserID: seeded.DeliveryUserID,
		SkillIDs: []string{}, UpdatedAt: seeded.UpdateAt,
	})
	require.NoError(t, err)
	want := time.Date(2026, 3, 18, 14, 56, 0, 0, time.UTC).UnixMilli()
	assert.Equal(t, want, updated.NextRunAt, "development mode skips success min-interval throttle")
}

func TestServiceDeleteCancelsPending(t *testing.T) {
	store := NewMemStoreForTest()
	sched := &recordingScheduler{}
	svc := NewService(store, stubConfig{enabled: true, settings: Settings{EnforceMinInterval: model.NewPointer(false)}}, stubLicense{allows: true}, sched)
	svc.now = func() time.Time { return time.Date(2026, 3, 18, 10, 0, 0, 0, time.UTC) }

	created, err := svc.Create(context.Background(), baseCreateInput(model.NewId()))
	require.NoError(t, err)
	require.NoError(t, svc.Delete(context.Background(), created.ID))
	require.NotEmpty(t, sched.canceled)
	_, err = store.Get(created.ID)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestServiceGetRun(t *testing.T) {
	mem := NewMemStoreForTest()
	svc := NewService(mem, stubConfig{enabled: true, settings: Settings{EnforceMinInterval: model.NewPointer(false)}}, stubLicense{allows: true}, &recordingScheduler{})
	svc.now = func() time.Time { return time.Date(2026, 3, 18, 10, 0, 0, 0, time.UTC) }

	agentID := model.NewId()
	created, err := svc.Create(context.Background(), baseCreateInput(agentID))
	require.NoError(t, err)

	run, err := mem.InsertRun(RoutineRun{
		RoutineID: created.ID, AgentID: agentID, Status: StatusSuccess,
		ScheduledFor: 1, StartedAt: 1, FinishedAt: 2,
	})
	require.NoError(t, err)

	got, err := svc.GetRun(context.Background(), agentID, created.ID, run.ID)
	require.NoError(t, err)
	assert.Equal(t, run.ID, got.ID)

	_, err = svc.GetRun(context.Background(), agentID, created.ID, model.NewId())
	require.ErrorIs(t, err, ErrNotFound)

	_, err = svc.GetRun(context.Background(), model.NewId(), created.ID, run.ID)
	require.ErrorIs(t, err, ErrNotFound)
}

type failingScheduler struct {
	recordingScheduler
	err error
}

func (s *failingScheduler) ScheduleOnce(key string, runAt time.Time, props any) error {
	if s.err != nil {
		return s.err
	}
	return s.recordingScheduler.ScheduleOnce(key, runAt, props)
}

type warnLog struct {
	warns []string
}

func (l *warnLog) LogError(string, ...any) {}
func (l *warnLog) LogWarn(msg string, _ ...any) {
	l.warns = append(l.warns, msg)
}

func TestServiceCreateEnqueueFailureStillReturnsRow(t *testing.T) {
	store := NewMemStoreForTest()
	sched := &failingScheduler{err: errors.New("start the scheduler before adding jobs")}
	log := &warnLog{}
	svc := NewService(store, stubConfig{enabled: true, settings: Settings{EnforceMinInterval: model.NewPointer(false)}}, stubLicense{allows: true}, sched)
	svc.SetLogger(log)
	svc.now = func() time.Time { return time.Date(2026, 3, 18, 10, 0, 0, 0, time.UTC) }

	created, err := svc.Create(context.Background(), baseCreateInput(model.NewId()))
	require.NoError(t, err)
	require.NotEmpty(t, created.ID)
	assert.True(t, created.Enabled)
	assert.Positive(t, created.NextRunAt)
	require.Len(t, log.warns, 1)

	got, err := store.Get(created.ID)
	require.NoError(t, err)
	assert.Equal(t, created.ID, got.ID)
}

func TestServiceSetEnabled(t *testing.T) {
	store := NewMemStoreForTest()
	sched := &recordingScheduler{}
	svc := NewService(store, stubConfig{enabled: true, settings: Settings{EnforceMinInterval: model.NewPointer(false)}}, stubLicense{allows: true}, sched)
	svc.now = func() time.Time { return time.Date(2026, 3, 18, 10, 0, 0, 0, time.UTC) }

	in := baseCreateInput(model.NewId())
	in.Enabled = false
	created, err := svc.Create(context.Background(), in)
	require.NoError(t, err)
	assert.Empty(t, sched.scheduled)

	same, err := svc.SetEnabled(context.Background(), created.ID, false)
	require.NoError(t, err)
	assert.Equal(t, created.ID, same.ID)
	assert.Empty(t, sched.scheduled)

	enabled, err := svc.SetEnabled(context.Background(), created.ID, true)
	require.NoError(t, err)
	assert.True(t, enabled.Enabled)
	require.Len(t, sched.scheduled, 1)

	paused, err := svc.SetEnabled(context.Background(), created.ID, false)
	require.NoError(t, err)
	assert.False(t, paused.Enabled)
	assert.Zero(t, paused.NextRunAt)
	require.NotEmpty(t, sched.canceled)
}

func TestEnsureScheduledReenqueuesEnabled(t *testing.T) {
	store := NewMemStoreForTest()
	sched := &recordingScheduler{}
	svc := NewService(store, stubConfig{enabled: true, settings: Settings{EnforceMinInterval: model.NewPointer(false)}}, stubLicense{allows: true}, sched)
	svc.now = func() time.Time { return time.Date(2026, 3, 18, 10, 0, 0, 0, time.UTC) }

	created, err := svc.Create(context.Background(), baseCreateInput(model.NewId()))
	require.NoError(t, err)
	require.Len(t, sched.scheduled, 1)

	sched.scheduled = nil
	svc.EnsureScheduled(context.Background())
	require.Len(t, sched.scheduled, 1)
	assert.Equal(t, FireJobKey(created.ID, created.NextRunAt), sched.scheduled[0])
}
