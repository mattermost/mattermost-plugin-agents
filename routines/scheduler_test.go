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

type stubTurns struct {
	err            error
	called         int
	notifyCalled   int
	lastStatus     string
	lastSkipReason string
	lastMeta       TurnMeta
}

func (s *stubTurns) StartRoutineTurn(_ context.Context, _ Routine, meta TurnMeta) (string, string, error) {
	s.called++
	s.lastMeta = meta
	if s.err != nil {
		return "", "", s.err
	}
	return "convid", "postid", nil
}

func (s *stubTurns) NotifyRoutineOutcome(_ context.Context, _ Routine, status, skipReason string) {
	s.notifyCalled++
	s.lastStatus = status
	s.lastSkipReason = skipReason
}

func seedDueRoutine(t *testing.T, store *MemStore, mutate func(*Routine)) Routine {
	t.Helper()
	next := time.Date(2026, 3, 18, 15, 0, 0, 0, time.UTC).UnixMilli()
	r := Routine{
		ID:             model.NewId(),
		Title:          "t",
		Prompt:         "p",
		AgentID:        model.NewId(),
		OwnerUserID:    model.NewId(),
		DaysOfWeek:     EveryDay,
		TimeOfDay:      "15:00",
		Timezone:       "UTC",
		IsRecurring:    true,
		Enabled:        true,
		DeliveryMode:   DeliveryModeDM,
		DeliveryUserID: model.NewId(),
		SkillIDs:       []string{},
		NextRunAt:      next,
	}
	if mutate != nil {
		mutate(&r)
	}
	created, err := store.Create(r)
	require.NoError(t, err)
	return created
}

func TestDecodeFireJob(t *testing.T) {
	tests := []struct {
		name    string
		props   any
		wantID  string
		wantFor int64
		wantErr bool
	}{
		{name: "struct", props: FireJob{RoutineID: "r1", ScheduledFor: 9}, wantID: "r1", wantFor: 9},
		{name: "pointer", props: &FireJob{RoutineID: "r2", ScheduledFor: 8}, wantID: "r2", wantFor: 8},
		{name: "map", props: map[string]any{"routine_id": "r3", "scheduled_for": float64(7)}, wantID: "r3", wantFor: 7},
		{name: "nil pointer", props: (*FireJob)(nil), wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeFireJob(tc.props)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantID, got.RoutineID)
			assert.Equal(t, tc.wantFor, got.ScheduledFor)
		})
	}
}

func TestWorkerFireSkipPaths(t *testing.T) {
	fixedNow := time.Date(2026, 3, 18, 15, 0, 0, 0, time.UTC)

	tests := []struct {
		name        string
		cfgEnabled  bool
		licenseOK   bool
		development bool
		settings    Settings
		mutate      func(*Routine)
		forceRun    *int
		wantReason  string
		wantTurn    bool
	}{
		{
			name:       "system disabled",
			cfgEnabled: false,
			licenseOK:  true,
			wantReason: SkipReasonSystemDisabled,
		},
		{
			name:       "license denied",
			cfgEnabled: true,
			licenseOK:  false,
			wantReason: SkipReasonLicense,
		},
		{
			name:       "routine disabled",
			cfgEnabled: true,
			licenseOK:  true,
			mutate:     func(r *Routine) { r.Enabled = false },
			wantReason: SkipReasonDisabled,
		},
		{
			name:       "stale scheduled_for",
			cfgEnabled: true,
			licenseOK:  true,
			mutate:     func(r *Routine) { r.NextRunAt++ },
			wantReason: SkipReasonDisabled,
		},
		{
			name:       "channel deferred",
			cfgEnabled: true,
			licenseOK:  true,
			mutate: func(r *Routine) {
				r.DeliveryMode = DeliveryChannel
				r.DeliveryChannelID = model.NewId()
			},
			wantReason: SkipReasonChannelDeferred,
		},
		{
			name:       "cluster capacity",
			cfgEnabled: true,
			licenseOK:  true,
			settings: Settings{
				DefaultLimits:        &LimitSettings{MaxConcurrentFires: model.NewPointer(1)},
				EnforceMaxConcurrent: model.NewPointer(true),
				EnforceFiresPerDay:   model.NewPointer(false),
				EnforceMinInterval:   model.NewPointer(false),
			},
			forceRun:   model.NewPointer(1),
			wantReason: SkipReasonClusterCapacity,
		},
		{
			name:       "daily limit",
			cfgEnabled: true,
			licenseOK:  true,
			settings: Settings{
				DefaultLimits:        &LimitSettings{MaxFiresPerDay: model.NewPointer(1)},
				EnforceFiresPerDay:   model.NewPointer(true),
				EnforceMaxConcurrent: model.NewPointer(false),
				EnforceMinInterval:   model.NewPointer(false),
			},
			mutate: func(r *Routine) {
				r.LastRunAt = fixedNow.UnixMilli()
				r.LastStatus = StatusSuccess
			},
			wantReason: SkipReasonDailyLimit,
		},
		{
			name:       "min interval",
			cfgEnabled: true,
			licenseOK:  true,
			settings: Settings{
				DefaultLimits:        &LimitSettings{MinIntervalMinutes: model.NewPointer(60)},
				EnforceMinInterval:   model.NewPointer(true),
				EnforceFiresPerDay:   model.NewPointer(false),
				EnforceMaxConcurrent: model.NewPointer(false),
			},
			mutate: func(r *Routine) {
				r.LastRunAt = fixedNow.Add(-30 * time.Minute).UnixMilli()
				r.LastStatus = StatusSuccess
			},
			wantReason: SkipReasonMinInterval,
		},
		{
			name:        "min interval skipped in development",
			cfgEnabled:  true,
			licenseOK:   true,
			development: true,
			settings: Settings{
				DefaultLimits:        &LimitSettings{MinIntervalMinutes: model.NewPointer(60)},
				EnforceMinInterval:   model.NewPointer(true),
				EnforceFiresPerDay:   model.NewPointer(false),
				EnforceMaxConcurrent: model.NewPointer(false),
			},
			mutate: func(r *Routine) {
				r.LastRunAt = fixedNow.Add(-30 * time.Minute).UnixMilli()
				r.LastStatus = StatusSuccess
			},
			wantTurn: true,
		},
		{
			name:       "min interval ignores skipped last run",
			cfgEnabled: true,
			licenseOK:  true,
			settings: Settings{
				DefaultLimits:        &LimitSettings{MinIntervalMinutes: model.NewPointer(60)},
				EnforceMinInterval:   model.NewPointer(true),
				EnforceFiresPerDay:   model.NewPointer(false),
				EnforceMaxConcurrent: model.NewPointer(false),
			},
			mutate: func(r *Routine) {
				r.LastRunAt = fixedNow.Add(-30 * time.Minute).UnixMilli()
				r.LastStatus = StatusSkipped
				r.LastSkipReason = SkipReasonAgentUnavailable
			},
			wantTurn: true,
		},
		{
			name:       "success",
			cfgEnabled: true,
			licenseOK:  true,
			settings: Settings{
				EnforceFiresPerDay:   model.NewPointer(false),
				EnforceMaxConcurrent: model.NewPointer(false),
				EnforceMinInterval:   model.NewPointer(false),
			},
			wantTurn: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := NewMemStoreForTest()
			if tc.forceRun != nil {
				store.setForceRunning(*tc.forceRun)
			}
			r := seedDueRoutine(t, store, tc.mutate)
			sched := &recordingScheduler{}
			lic := stubLicense{allows: tc.licenseOK, development: tc.development}
			svc := NewService(store, stubConfig{enabled: tc.cfgEnabled, settings: tc.settings}, lic, sched)
			svc.now = func() time.Time { return fixedNow }
			turns := &stubTurns{}
			w := NewWorker(store, svc, stubConfig{enabled: tc.cfgEnabled, settings: tc.settings}, lic, turns, nil)
			w.now = func() time.Time { return fixedNow }

			job := FireJob{RoutineID: r.ID, ScheduledFor: r.NextRunAt}
			if tc.name == "stale scheduled_for" {
				job.ScheduledFor = r.NextRunAt - 1
			}
			// Channel delivery fails Validate; seed due with channel mode stored directly.
			if tc.name == "channel deferred" {
				job.ScheduledFor = r.NextRunAt
			}
			// Disabled routine: ClaimFire requires Enabled=true so skip is a no-op claim miss.
			err := w.Fire(context.Background(), job)
			require.NoError(t, err)

			if tc.wantTurn {
				assert.Equal(t, 1, turns.called)
				got, getErr := store.Get(r.ID)
				require.NoError(t, getErr)
				assert.Equal(t, StatusSuccess, got.LastStatus)
				assert.Equal(t, "convid", got.LastConversationID)
				return
			}
			assert.Zero(t, turns.called)
			if tc.wantReason == SkipReasonDisabled && !r.Enabled {
				// Disabled rows cannot be claimed; nothing is written.
				return
			}
			if tc.wantReason == SkipReasonDisabled && r.Enabled {
				// Stale job: NextRunAt mismatch — also unclaimed.
				return
			}
			got, getErr := store.Get(r.ID)
			require.NoError(t, getErr)
			assert.Equal(t, StatusSkipped, got.LastStatus)
			assert.Equal(t, tc.wantReason, got.LastSkipReason)
			assert.Equal(t, 1, turns.notifyCalled)
			assert.Equal(t, StatusSkipped, turns.lastStatus)
			assert.Equal(t, tc.wantReason, turns.lastSkipReason)
		})
	}
}

func TestWorkerFireTurnErrorMapsSkip(t *testing.T) {
	store := NewMemStoreForTest()
	r := seedDueRoutine(t, store, nil)
	cfg := stubConfig{enabled: true, settings: Settings{
		EnforceFiresPerDay: model.NewPointer(false), EnforceMaxConcurrent: model.NewPointer(false), EnforceMinInterval: model.NewPointer(false),
	}}
	svc := NewService(store, cfg, stubLicense{allows: true}, &recordingScheduler{})
	fixedNow := time.Date(2026, 3, 18, 15, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return fixedNow }
	turns := &stubTurns{err: ErrChannelDeferred}
	w := NewWorker(store, svc, cfg, stubLicense{allows: true}, turns, nil)
	w.now = func() time.Time { return fixedNow }

	require.NoError(t, w.Fire(context.Background(), FireJob{RoutineID: r.ID, ScheduledFor: r.NextRunAt}))
	got, err := store.Get(r.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSkipped, got.LastStatus)
	assert.Equal(t, SkipReasonChannelDeferred, got.LastSkipReason)
	assert.Equal(t, 1, turns.notifyCalled)
	assert.Equal(t, StatusSkipped, turns.lastStatus)
}

func TestWorkerFireNow(t *testing.T) {
	store := NewMemStoreForTest()
	r := seedDueRoutine(t, store, nil)
	cfg := stubConfig{enabled: true, settings: Settings{
		EnforceFiresPerDay: model.NewPointer(false), EnforceMaxConcurrent: model.NewPointer(false), EnforceMinInterval: model.NewPointer(false),
	}}
	sched := &recordingScheduler{}
	svc := NewService(store, cfg, stubLicense{allows: true}, sched)
	fixedNow := time.Date(2026, 3, 18, 15, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return fixedNow }
	turns := &stubTurns{}
	w := NewWorker(store, svc, cfg, stubLicense{allows: true}, turns, nil)
	w.now = func() time.Time { return fixedNow }
	svc.SetImmediateRunner(w)

	claimed, err := svc.RunNow(context.Background(), r.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusRunning, claimed.LastStatus)

	require.Eventually(t, func() bool {
		got, getErr := store.Get(r.ID)
		return getErr == nil && got.LastStatus == StatusSuccess
	}, time.Second, 10*time.Millisecond)
	assert.Equal(t, 1, turns.called)
	assert.Zero(t, turns.notifyCalled)
	updated, getErr := store.Get(r.ID)
	require.NoError(t, getErr)
	assert.Equal(t, "convid", updated.LastConversationID)
	runs, listErr := store.ListRuns(r.ID, 10)
	require.NoError(t, listErr)
	require.Len(t, runs, 1)
	assert.Equal(t, StatusSuccess, runs[0].Status)

	t.Run("disabled rejected", func(t *testing.T) {
		disabled := seedDueRoutine(t, store, func(r *Routine) { r.Enabled = false })
		_, runErr := svc.RunNow(context.Background(), disabled.ID)
		require.ErrorIs(t, runErr, ErrValidation)
		assert.Equal(t, 1, turns.called)
	})
}

func TestWorkerFireSuccessDoesNotNotify(t *testing.T) {
	store := NewMemStoreForTest()
	r := seedDueRoutine(t, store, nil)
	cfg := stubConfig{enabled: true, settings: Settings{
		EnforceFiresPerDay: model.NewPointer(false), EnforceMaxConcurrent: model.NewPointer(false), EnforceMinInterval: model.NewPointer(false),
	}}
	svc := NewService(store, cfg, stubLicense{allows: true}, &recordingScheduler{})
	fixedNow := time.Date(2026, 3, 18, 15, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return fixedNow }
	turns := &stubTurns{}
	w := NewWorker(store, svc, cfg, stubLicense{allows: true}, turns, nil)
	w.now = func() time.Time { return fixedNow }

	require.NoError(t, w.Fire(context.Background(), FireJob{RoutineID: r.ID, ScheduledFor: r.NextRunAt}))
	assert.Equal(t, 1, turns.called)
	assert.Zero(t, turns.notifyCalled)
	assert.Zero(t, turns.lastMeta.LastSuccessfulRunAt)
	assert.Greater(t, turns.lastMeta.NextRunAt, int64(0))
}

func TestPreviousSuccessfulRunAt(t *testing.T) {
	store := NewMemStoreForTest()
	w := NewWorker(store, nil, stubConfig{}, stubLicense{}, &stubTurns{}, nil)

	tests := []struct {
		name string
		seed func(t *testing.T) Routine
		want int64
	}{
		{
			name: "row last status success",
			seed: func(t *testing.T) Routine {
				return seedDueRoutine(t, store, func(r *Routine) {
					r.LastStatus = StatusSuccess
					r.LastRunAt = 111
				})
			},
			want: 111,
		},
		{
			name: "history after skipped last",
			seed: func(t *testing.T) Routine {
				r := seedDueRoutine(t, store, func(r *Routine) {
					r.LastStatus = StatusSkipped
					r.LastRunAt = 999
				})
				_, err := store.InsertRun(RoutineRun{
					RoutineID: r.ID, AgentID: r.AgentID, Status: StatusSuccess, StartedAt: 222, FinishedAt: 223,
				})
				require.NoError(t, err)
				_, err = store.InsertRun(RoutineRun{
					RoutineID: r.ID, AgentID: r.AgentID, Status: StatusSkipped, StartedAt: 999, FinishedAt: 1000,
				})
				require.NoError(t, err)
				return r
			},
			want: 222,
		},
		{
			name: "never succeeded",
			seed: func(t *testing.T) Routine {
				return seedDueRoutine(t, store, func(r *Routine) {
					r.LastStatus = ""
					r.LastRunAt = 0
				})
			},
			want: 0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.seed(t)
			assert.Equal(t, tc.want, w.previousSuccessfulRunAt(r))
		})
	}
}

func TestFailReasonFrom(t *testing.T) {
	assert.Equal(t, SkipReasonSystemDisabled, failReasonFrom(ErrDisabled))
	assert.Equal(t, SkipReasonAccessDenied, failReasonFrom(ErrForbidden))
	assert.Equal(t, SkipReasonChannelDeferred, failReasonFrom(ErrChannelDeferred))
	assert.Equal(t, SkipReasonToolsNeedAsk, failReasonFrom(errors.New(SkipReasonToolsNeedAsk)))
	assert.Equal(t, SkipReasonIncompleteGoal, failReasonFrom(errors.New(SkipReasonIncompleteGoal)))
	assert.Equal(t, "calendar tool unavailable", failReasonFrom(errors.New(SkipReasonIncompleteGoal+": calendar tool unavailable")))
	assert.Equal(t, SkipReasonResultNotReported, failReasonFrom(errors.New(SkipReasonResultNotReported)))
	assert.Empty(t, failReasonFrom(errors.New("other")))
	licErr := &enterprise.LicenseError{}
	assert.Equal(t, SkipReasonLicense, failReasonFrom(licErr))
}

func TestHandleJobOncePrefix(t *testing.T) {
	w := NewWorker(NewMemStoreForTest(), nil, stubConfig{}, stubLicense{}, &stubTurns{}, nil)
	assert.False(t, w.HandleJobOnce("other_key", nil))
}

func TestWorkerFireNowRecordsHistoryOnFailure(t *testing.T) {
	tests := []struct {
		name       string
		oneShot    bool
		turnErr    error
		wantStatus string
		wantReason string
	}{
		{
			name:       "one-shot turn failure is recorded",
			oneShot:    true,
			turnErr:    errors.New(SkipReasonAgentUnavailable),
			wantStatus: StatusFailed,
			wantReason: SkipReasonAgentUnavailable,
		},
		{
			name:       "tools needing approval fail with reason",
			turnErr:    errors.New(SkipReasonToolsNeedAsk),
			wantStatus: StatusFailed,
			wantReason: SkipReasonToolsNeedAsk,
		},
		{
			name:       "incomplete goal stores model reason",
			turnErr:    errors.New(SkipReasonIncompleteGoal + ": needed calendar tool"),
			wantStatus: StatusFailed,
			wantReason: "needed calendar tool",
		},
		{
			name:       "recurring turn failure is recorded",
			turnErr:    errors.New("llm blew up"),
			wantStatus: StatusFailed,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := NewMemStoreForTest()
			r := seedDueRoutine(t, store, func(r *Routine) {
				if tc.oneShot {
					r.IsRecurring = false
					r.Recurrence = RecurrenceOnce
				}
			})
			cfg := stubConfig{enabled: true, settings: Settings{
				EnforceFiresPerDay: model.NewPointer(false), EnforceMaxConcurrent: model.NewPointer(false), EnforceMinInterval: model.NewPointer(false),
			}}
			svc := NewService(store, cfg, stubLicense{allows: true}, &recordingScheduler{})
			fixedNow := time.Date(2026, 3, 18, 15, 0, 0, 0, time.UTC)
			svc.now = func() time.Time { return fixedNow }
			turns := &stubTurns{err: tc.turnErr}
			w := NewWorker(store, svc, cfg, stubLicense{allows: true}, turns, nil)
			w.now = func() time.Time { return fixedNow }
			svc.SetImmediateRunner(w)

			claimed, err := svc.RunNow(context.Background(), r.ID)
			require.NoError(t, err)
			assert.Equal(t, StatusRunning, claimed.LastStatus)
			if tc.oneShot {
				assert.False(t, claimed.Enabled, "one-shot disables when claimed")
			}

			require.Eventually(t, func() bool {
				got, getErr := store.Get(r.ID)
				return getErr == nil && got.LastStatus == tc.wantStatus
			}, time.Second, 10*time.Millisecond)

			updated, getErr := store.Get(r.ID)
			require.NoError(t, getErr)
			assert.Equal(t, tc.wantReason, updated.LastSkipReason)

			runs, listErr := store.ListRuns(r.ID, 10)
			require.NoError(t, listErr)
			require.Len(t, runs, 1, "fail/skip Run now must create run history")
			assert.Equal(t, tc.wantStatus, runs[0].Status)
			assert.Equal(t, tc.wantReason, runs[0].SkipReason)
		})
	}
}

func TestWorkerFireNowRecordsHistoryOnLimitSkip(t *testing.T) {
	store := NewMemStoreForTest()
	fixedNow := time.Date(2026, 3, 18, 15, 0, 0, 0, time.UTC)
	r := seedDueRoutine(t, store, func(r *Routine) {
		r.IsRecurring = false
		r.Recurrence = RecurrenceOnce
		r.LastRunAt = fixedNow.Add(-30 * time.Minute).UnixMilli()
		r.LastStatus = StatusSuccess
	})
	cfg := stubConfig{enabled: true, settings: Settings{
		DefaultLimits:        &LimitSettings{MinIntervalMinutes: model.NewPointer(60)},
		EnforceMinInterval:   model.NewPointer(true),
		EnforceFiresPerDay:   model.NewPointer(false),
		EnforceMaxConcurrent: model.NewPointer(false),
	}}
	svc := NewService(store, cfg, stubLicense{allows: true}, &recordingScheduler{})
	svc.now = func() time.Time { return fixedNow }
	turns := &stubTurns{}
	w := NewWorker(store, svc, cfg, stubLicense{allows: true}, turns, nil)
	w.now = func() time.Time { return fixedNow }
	svc.SetImmediateRunner(w)

	updated, err := svc.RunNow(context.Background(), r.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusSkipped, updated.LastStatus)
	assert.Equal(t, SkipReasonMinInterval, updated.LastSkipReason)
	assert.Zero(t, turns.called)

	runs, listErr := store.ListRuns(r.ID, 10)
	require.NoError(t, listErr)
	require.Len(t, runs, 1)
	assert.Equal(t, StatusSkipped, runs[0].Status)
	assert.Equal(t, SkipReasonMinInterval, runs[0].SkipReason)
}
