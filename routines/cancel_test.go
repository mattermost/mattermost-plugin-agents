// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// blockingTurns starts a conversation and blocks until the fire context ends.
type blockingTurns struct {
	mu       sync.Mutex
	started  chan struct{}
	ended    chan struct{}
	cause    error
	notified []string
}

func newBlockingTurns() *blockingTurns {
	return &blockingTurns{started: make(chan struct{}, 1), ended: make(chan struct{})}
}

func (b *blockingTurns) StartRoutineTurn(ctx context.Context, _ Routine, _ TurnMeta) (string, string, error) {
	b.started <- struct{}{}
	<-ctx.Done()
	b.mu.Lock()
	b.cause = context.Cause(ctx)
	b.mu.Unlock()
	close(b.ended)
	return "partialconv", "", ctx.Err()
}

func (b *blockingTurns) NotifyRoutineOutcome(_ context.Context, _ Routine, status, skipReason string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.notified = append(b.notified, status+":"+skipReason)
}

func (b *blockingTurns) notifications() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.notified...)
}

type memLeases struct {
	mu     sync.Mutex
	held   map[fireKey]bool
	getErr error
}

func newMemLeases() *memLeases { return &memLeases{held: map[fireKey]bool{}} }

func (l *memLeases) Renew(routineID string, claimedAt int64, _ time.Duration) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held[fireKey{routineID, claimedAt}] = true
	return nil
}

func (l *memLeases) Release(routineID string, claimedAt int64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.held, fireKey{routineID, claimedAt})
	return nil
}

func (l *memLeases) Held(routineID string, claimedAt int64) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.getErr != nil {
		return false, l.getErr
	}
	return l.held[fireKey{routineID, claimedAt}], nil
}

func unlimitedConfig() stubConfig {
	return stubConfig{enabled: true, settings: Settings{
		EnforceFiresPerDay: model.NewPointer(false), EnforceMaxConcurrent: model.NewPointer(false), EnforceMinInterval: model.NewPointer(false),
	}}
}

func TestServiceCancelRun(t *testing.T) {
	tests := []struct {
		name string
		// peer cancels through a second Worker sharing the store, as another HA node would.
		peer        bool
		cancelTwice bool
	}{
		{name: "local fire is stopped and recorded as canceled"},
		{name: "peer cancel stops the fire through its watcher", peer: true},
		{name: "second cancel is rejected as not running", cancelTwice: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prevInterval := fireWatchInterval
			fireWatchInterval = 10 * time.Millisecond
			t.Cleanup(func() { fireWatchInterval = prevInterval })

			store := NewMemStoreForTest()
			r := seedDueRoutine(t, store, nil)
			cfg := unlimitedConfig()
			svc := NewService(store, cfg, stubLicense{allows: true}, &recordingScheduler{})
			turns := newBlockingTurns()
			leases := newMemLeases()
			runner := NewWorker(store, svc, cfg, stubLicense{allows: true}, turns, nil)
			runner.SetLeases(leases)
			svc.SetImmediateRunner(runner)
			svc.SetRunCanceler(runner)

			cancelSvc := svc
			if tc.peer {
				cancelSvc = NewService(store, cfg, stubLicense{allows: true}, &recordingScheduler{})
				peer := NewWorker(store, cancelSvc, cfg, stubLicense{allows: true}, newBlockingTurns(), nil)
				peer.SetLeases(leases)
				cancelSvc.SetRunCanceler(peer)
			}

			claimed, err := svc.RunNow(t.Context(), r.ID)
			require.NoError(t, err)
			<-turns.started

			canceled, err := cancelSvc.CancelRun(t.Context(), r.AgentID, r.ID)
			require.NoError(t, err)
			assert.Equal(t, StatusFailed, canceled.LastStatus)
			assert.Equal(t, SkipReasonCanceled, canceled.LastSkipReason)

			select {
			case <-turns.ended:
			case <-time.After(2 * time.Second):
				require.Fail(t, "running turn was not canceled")
			}
			turns.mu.Lock()
			assert.ErrorIs(t, turns.cause, errFireCanceled)
			turns.mu.Unlock()

			if tc.cancelTwice {
				_, err = cancelSvc.CancelRun(t.Context(), r.AgentID, r.ID)
				require.ErrorIs(t, err, ErrNotRunning)
			}

			require.Eventually(t, func() bool {
				runs, listErr := store.ListRuns(r.ID, 10)
				return listErr == nil && len(runs) == 1 && runs[0].ConversationID == "partialconv"
			}, 2*time.Second, 10*time.Millisecond)
			runs, err := store.ListRuns(r.ID, 10)
			require.NoError(t, err)
			assert.Equal(t, StatusFailed, runs[0].Status)
			assert.Equal(t, SkipReasonCanceled, runs[0].SkipReason)
			assert.Equal(t, claimed.LastRunAt, runs[0].StartedAt)

			got, err := store.Get(r.ID)
			require.NoError(t, err)
			assert.Equal(t, StatusFailed, got.LastStatus)
			assert.Equal(t, SkipReasonCanceled, got.LastSkipReason)
			assert.Empty(t, turns.notifications(), "a manager cancel does not DM the delivery user")
			require.Eventually(t, func() bool {
				held, _ := leases.Held(r.ID, claimed.LastRunAt)
				return !held
			}, time.Second, 10*time.Millisecond)
		})
	}
}

func TestServiceCancelRunRejects(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*Routine)
		agentID func(Routine) string
		id      func(Routine) string
		wantErr error
	}{
		{
			name:    "not running",
			agentID: func(r Routine) string { return r.AgentID },
			id:      func(r Routine) string { return r.ID },
			wantErr: ErrNotRunning,
		},
		{
			name:    "foreign agent",
			mutate:  func(r *Routine) { r.LastStatus = StatusRunning; r.LastRunAt = 1 },
			agentID: func(Routine) string { return model.NewId() },
			id:      func(r Routine) string { return r.ID },
			wantErr: ErrNotFound,
		},
		{
			name:    "missing routine",
			agentID: func(r Routine) string { return r.AgentID },
			id:      func(Routine) string { return model.NewId() },
			wantErr: ErrNotFound,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := NewMemStoreForTest()
			r := seedDueRoutine(t, store, tc.mutate)
			cfg := unlimitedConfig()
			svc := NewService(store, cfg, stubLicense{allows: true}, &recordingScheduler{})
			svc.SetRunCanceler(NewWorker(store, svc, cfg, stubLicense{allows: true}, newBlockingTurns(), nil))

			_, err := svc.CancelRun(t.Context(), tc.agentID(r), tc.id(r))
			require.ErrorIs(t, err, tc.wantErr)

			got, getErr := store.Get(r.ID)
			require.NoError(t, getErr)
			assert.Equal(t, r.LastStatus, got.LastStatus, "rejected cancel leaves the row unchanged")
			runs, listErr := store.ListRuns(r.ID, 10)
			require.NoError(t, listErr)
			assert.Empty(t, runs)
		})
	}
}

func TestWorkerReconcileStaleRuns(t *testing.T) {
	now := time.Date(2026, 3, 18, 15, 0, 0, 0, time.UTC)
	old := now.Add(-10 * time.Minute).UnixMilli()

	tests := []struct {
		name        string
		lastRunAt   int64
		leaseHeld   bool
		leaseErr    error
		noLeases    bool
		wantSwept   bool
		wantNotices int
	}{
		{name: "running row without a lease is interrupted", lastRunAt: old, wantSwept: true, wantNotices: 1},
		{name: "live lease on another node keeps it running", lastRunAt: old, leaseHeld: true},
		{name: "fresh claim within the lease TTL is left alone", lastRunAt: now.Add(-10 * time.Second).UnixMilli()},
		{name: "lease lookup error fails closed", lastRunAt: old, leaseErr: errors.New("kv down")},
		{name: "no lease store disables the sweep", lastRunAt: old, noLeases: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := NewMemStoreForTest()
			r := seedDueRoutine(t, store, func(r *Routine) {
				r.LastStatus = StatusRunning
				r.LastRunAt = tc.lastRunAt
			})
			turns := newBlockingTurns()
			w := NewWorker(store, nil, unlimitedConfig(), stubLicense{allows: true}, turns, nil)
			w.now = func() time.Time { return now }
			leases := newMemLeases()
			leases.getErr = tc.leaseErr
			if tc.leaseHeld {
				require.NoError(t, leases.Renew(r.ID, r.LastRunAt, time.Minute))
			}
			if !tc.noLeases {
				w.SetLeases(leases)
			}

			w.ReconcileStaleRuns(t.Context())

			got, err := store.Get(r.ID)
			require.NoError(t, err)
			runs, err := store.ListRuns(r.ID, 10)
			require.NoError(t, err)
			if !tc.wantSwept {
				assert.Equal(t, StatusRunning, got.LastStatus)
				assert.Empty(t, runs)
				assert.Empty(t, turns.notifications())
				return
			}
			assert.Equal(t, StatusFailed, got.LastStatus)
			assert.Equal(t, SkipReasonInterrupted, got.LastSkipReason)
			require.Len(t, runs, 1)
			assert.Equal(t, SkipReasonInterrupted, runs[0].SkipReason)
			assert.Len(t, turns.notifications(), tc.wantNotices)

			w.ReconcileStaleRuns(t.Context())
			runs, err = store.ListRuns(r.ID, 10)
			require.NoError(t, err)
			assert.Len(t, runs, 1, "a second sweep does not record the run again")
		})
	}
}

// A fire that finishes after a peer canceled it keeps the canceled outcome.
func TestWorkerFireFinishedAfterCancelKeepsCanceled(t *testing.T) {
	store := NewMemStoreForTest()
	r := seedDueRoutine(t, store, nil)
	cfg := unlimitedConfig()
	svc := NewService(store, cfg, stubLicense{allows: true}, &recordingScheduler{})
	turns := &cancelingTurns{store: store}
	w := NewWorker(store, svc, cfg, stubLicense{allows: true}, turns, nil)
	svc.SetImmediateRunner(w)

	_, err := svc.RunNow(t.Context(), r.ID)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		runs, listErr := store.ListRuns(r.ID, 10)
		return listErr == nil && len(runs) == 1 && runs[0].ConversationID == "convid"
	}, 2*time.Second, 10*time.Millisecond)
	runs, err := store.ListRuns(r.ID, 10)
	require.NoError(t, err)
	assert.Equal(t, SkipReasonCanceled, runs[0].SkipReason)
	got, err := store.Get(r.ID)
	require.NoError(t, err)
	assert.Equal(t, StatusFailed, got.LastStatus)
	assert.Equal(t, SkipReasonCanceled, got.LastSkipReason)
	assert.Equal(t, "convid", got.LastConversationID)
}

// cancelingTurns simulates a peer cancel landing just before the turn returns success.
type cancelingTurns struct {
	store *MemStore
}

func (c *cancelingTurns) StartRoutineTurn(_ context.Context, r Routine, _ TurnMeta) (string, string, error) {
	peer := NewWorker(c.store, nil, unlimitedConfig(), stubLicense{allows: true}, nil, nil)
	current, err := c.store.Get(r.ID)
	if err != nil {
		return "", "", err
	}
	if _, err := peer.CancelRun(context.Background(), current); err != nil {
		return "", "", err
	}
	return "convid", "", nil
}

func (c *cancelingTurns) NotifyRoutineOutcome(context.Context, Routine, string, string) {}
