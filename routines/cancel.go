// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines

import (
	"context"
	"errors"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// errFireCanceled is the cancel cause of a fire whose row another path
// already finalized (manager cancel on any node).
var errFireCanceled = errors.New(SkipReasonCanceled)

const (
	// fireLeaseTTL bounds how long a fire on a node that stopped still looks
	// alive to the stale-run sweep.
	fireLeaseTTL = time.Minute
	// staleRunLimit caps how many running rows one sweep inspects.
	staleRunLimit = 500
)

// fireWatchInterval is how often a running fire renews its lease and checks
// whether its row was canceled on another node.
var fireWatchInterval = 10 * time.Second

type fireHandle struct {
	cancel       context.CancelCauseFunc
	scheduledFor int64
}

type fireKey struct {
	routineID string
	claimedAt int64
}

// SetLeases installs the cluster lease store used to tell live fires from
// abandoned ones. Without it the stale-run sweep is a no-op.
func (w *Worker) SetLeases(leases FireLeases) {
	w.leases = leases
}

func (w *Worker) trackFire(key fireKey, h fireHandle) {
	w.firesMu.Lock()
	defer w.firesMu.Unlock()
	if w.fires == nil {
		w.fires = map[fireKey]fireHandle{}
	}
	w.fires[key] = h
}

func (w *Worker) untrackFire(key fireKey) {
	w.firesMu.Lock()
	defer w.firesMu.Unlock()
	delete(w.fires, key)
}

func (w *Worker) localFire(key fireKey) (fireHandle, bool) {
	w.firesMu.Lock()
	defer w.firesMu.Unlock()
	h, ok := w.fires[key]
	return h, ok
}

// startFire registers a cancellable handle for a claimed fire and starts its
// watcher. The returned stop func must run after the fire is finalized.
func (w *Worker) startFire(ctx context.Context, claimed Routine, scheduledFor int64) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	key := fireKey{routineID: claimed.ID, claimedAt: claimed.LastRunAt}
	w.trackFire(key, fireHandle{cancel: cancel, scheduledFor: scheduledFor})
	w.renewLease(key)

	watchDone := make(chan struct{})
	stopWatch := make(chan struct{})
	go func() {
		defer close(watchDone)
		ticker := time.NewTicker(fireWatchInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopWatch:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				w.renewLease(key)
				if w.claimFinalizedElsewhere(key) {
					cancel(errFireCanceled)
					return
				}
			}
		}
	}()

	return ctx, func() {
		close(stopWatch)
		<-watchDone
		w.untrackFire(key)
		cancel(nil)
		if w.leases != nil {
			if err := w.leases.Release(key.routineID, key.claimedAt); err != nil && w.log != nil {
				w.log.LogWarn("routines: release fire lease", "error", err, "routine_id", key.routineID)
			}
		}
	}
}

func (w *Worker) renewLease(key fireKey) {
	if w.leases == nil {
		return
	}
	if err := w.leases.Renew(key.routineID, key.claimedAt, fireLeaseTTL); err != nil && w.log != nil {
		w.log.LogWarn("routines: renew fire lease", "error", err, "routine_id", key.routineID)
	}
}

// claimFinalizedElsewhere reports whether this fire's claim is no longer
// running (a cancel on another node). Lookup errors keep the fire running.
func (w *Worker) claimFinalizedElsewhere(key fireKey) bool {
	r, err := w.store.Get(key.routineID)
	if err != nil {
		return false
	}
	return r.LastRunAt == key.claimedAt && r.LastStatus != StatusRunning
}

// CancelRun cancels the running fire of r: finalizes it as failed/canceled
// (conditional on that claim still running), records history, and stops the
// in-process turn when this node runs it. Peers notice the transition through
// their fire watcher. Returns ErrNotRunning when no fire is running.
func (w *Worker) CancelRun(ctx context.Context, r Routine) (Routine, error) {
	_, span := telemetry.Tracer().Start(ctx, "routine.cancel",
		trace.WithAttributes(
			telemetry.RoutineID.String(r.ID),
			telemetry.AgentID.String(r.AgentID),
		),
	)
	defer span.End()

	if r.LastStatus != StatusRunning {
		return Routine{}, ErrNotRunning
	}
	if err := w.store.FinalizeFire(r.ID, r.LastRunAt, StatusFailed, SkipReasonCanceled, "", ""); err != nil {
		if errors.Is(err, ErrNotClaimed) {
			return Routine{}, ErrNotRunning
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, "finalize")
		return Routine{}, err
	}

	key := fireKey{routineID: r.ID, claimedAt: r.LastRunAt}
	scheduledFor := r.LastRunAt
	if h, ok := w.localFire(key); ok {
		scheduledFor = h.scheduledFor
		h.cancel(errFireCanceled)
	}
	w.recordRun(r, scheduledFor, StatusFailed, SkipReasonCanceled, "", "")
	return w.store.Get(r.ID)
}

// ReconcileStaleRuns finalizes running rows whose fire no longer runs on any
// node (no live lease) as failed/interrupted. Rows claimed within the lease
// TTL are left alone so a fire that just claimed is not swept before its first
// lease write. Lease lookup errors fail closed (row kept running).
func (w *Worker) ReconcileStaleRuns(ctx context.Context) {
	if w.leases == nil {
		return
	}
	list, err := w.store.ListRunning(staleRunLimit)
	if err != nil {
		if w.log != nil {
			w.log.LogWarn("routines: list running for stale sweep", "error", err)
		}
		return
	}
	cutoff := w.now().Add(-fireLeaseTTL).UnixMilli()
	for _, r := range list {
		if r.LastRunAt > cutoff {
			continue
		}
		if _, ok := w.localFire(fireKey{routineID: r.ID, claimedAt: r.LastRunAt}); ok {
			continue
		}
		held, heldErr := w.leases.Held(r.ID, r.LastRunAt)
		if heldErr != nil || held {
			continue
		}
		if finErr := w.store.FinalizeFire(r.ID, r.LastRunAt, StatusFailed, SkipReasonInterrupted, "", ""); finErr != nil {
			if !errors.Is(finErr, ErrNotClaimed) && w.log != nil {
				w.log.LogWarn("routines: finalize stale run", "error", finErr, "routine_id", r.ID)
			}
			continue
		}
		w.recordRun(r, r.LastRunAt, StatusFailed, SkipReasonInterrupted, "", "")
		w.notifyOutcome(ctx, r, StatusFailed, SkipReasonInterrupted)
	}
}
