// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"github.com/mattermost/mattermost/server/public/model"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// JobKeyPrefix namespaces Routine fire JobOnce keys.
const JobKeyPrefix = "routine_fire_"

// FireJob is the JobOnce props payload. Reload the Routine row at fire time.
type FireJob struct {
	RoutineID    string `json:"routine_id"`
	ScheduledFor int64  `json:"scheduled_for"`
}

// TurnMeta carries schedule facts for a Routine fire turn (captured before claim
// overwrites LastRunAt). LastSuccessfulRunAt is 0 when the Routine has never
// succeeded.
type TurnMeta struct {
	LastSuccessfulRunAt int64
	NextRunAt           int64
}

// TurnStarter starts a real conversation turn for a Routine fire and notifies
// the delivery user on skip/failure (not on success).
type TurnStarter interface {
	StartRoutineTurn(ctx context.Context, r Routine, meta TurnMeta) (conversationID, postID string, err error)
	NotifyRoutineOutcome(ctx context.Context, r Routine, status, skipReason string)
}

// Logger is a minimal plugin logger.
type Logger interface {
	LogError(msg string, keyValuePairs ...any)
	LogWarn(msg string, keyValuePairs ...any)
}

// Worker runs Routine fires from JobOnce callbacks.
type Worker struct {
	store   Persistence
	service *Service
	config  ConfigProvider
	license LicenseChecker
	turns   TurnStarter
	log     Logger
	now     func() time.Time
	leases  FireLeases

	firesMu sync.Mutex
	fires   map[fireKey]fireHandle
}

// NewWorker creates a fire worker.
func NewWorker(store Persistence, service *Service, config ConfigProvider, license LicenseChecker, turns TurnStarter, log Logger) *Worker {
	return &Worker{
		store:   store,
		service: service,
		config:  config,
		license: license,
		turns:   turns,
		log:     log,
		now:     time.Now,
	}
}

// HandleJobOnce dispatches JobOnce callbacks whose key is a Routine fire.
// Returns true when the key was handled (even if the fire was skipped).
func (w *Worker) HandleJobOnce(key string, props any) bool {
	if !strings.HasPrefix(key, JobKeyPrefix) {
		return false
	}
	job, err := decodeFireJob(props)
	if err != nil {
		if w.log != nil {
			w.log.LogError("routines: invalid fire job props", "error", err, "key", key)
		}
		return true
	}
	go func() {
		ctx := context.Background()
		if err := w.Fire(ctx, job); err != nil && w.log != nil {
			w.log.LogError("routines: fire failed", "error", err, "routine_id", job.RoutineID)
		}
	}()
	return true
}

func decodeFireJob(props any) (FireJob, error) {
	switch v := props.(type) {
	case FireJob:
		return v, nil
	case *FireJob:
		if v == nil {
			return FireJob{}, errors.New("nil fire job")
		}
		return *v, nil
	case map[string]any:
		b, err := json.Marshal(v)
		if err != nil {
			return FireJob{}, err
		}
		var job FireJob
		if err := json.Unmarshal(b, &job); err != nil {
			return FireJob{}, err
		}
		return job, nil
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return FireJob{}, fmt.Errorf("unsupported props type %T", props)
		}
		var job FireJob
		if err := json.Unmarshal(b, &job); err != nil {
			return FireJob{}, err
		}
		return job, nil
	}
}

// Fire claims and runs one scheduled fire.
func (w *Worker) Fire(ctx context.Context, job FireJob) error {
	ctx, span := telemetry.Tracer().Start(ctx, "routine.fire",
		trace.WithAttributes(telemetry.RoutineID.String(job.RoutineID)),
	)
	defer span.End()

	r, err := w.store.Get(job.RoutineID)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "load routine")
		return err
	}
	span.SetAttributes(telemetry.AgentID.String(r.AgentID))

	if skip, reason := w.precheck(r, job); skip {
		return w.claimAndSkip(ctx, r, job, reason)
	}

	if skip, reason, limErr := w.limitSkip(r); limErr != nil {
		return limErr
	} else if skip {
		return w.claimAndSkip(ctx, r, job, reason)
	}

	now := w.now()
	lastSuccessAt := w.previousSuccessfulRunAt(r)
	nextRun, enabled := w.nextAfterFire(r, now)
	claimed, err := w.store.ClaimFire(r.ID, job.ScheduledFor, ClaimFireOutcome{
		NextRunAt:  nextRun,
		Enabled:    enabled,
		LastStatus: StatusRunning,
		SkipReason: "",
	})
	if err != nil {
		if errors.Is(err, ErrNotClaimed) {
			return nil
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, "claim")
		return err
	}

	if enabled && nextRun > 0 {
		if enqErr := w.service.enqueue(claimed); enqErr != nil && w.log != nil {
			w.log.LogWarn("routines: failed to schedule next fire", "error", enqErr, "routine_id", claimed.ID)
		}
	}

	return w.runClaimed(ctx, claimed, job.ScheduledFor, lastSuccessAt)
}

// FireNow claims and runs a Routine immediately (⋯ "Run Routine now").
// The Routine must be enabled. Advances the schedule like a normal fire.
func (w *Worker) FireNow(ctx context.Context, routineID string) (Routine, error) {
	ctx, span := telemetry.Tracer().Start(ctx, "routine.fire_now",
		trace.WithAttributes(telemetry.RoutineID.String(routineID)),
	)
	defer span.End()

	r, err := w.store.Get(routineID)
	if err != nil {
		span.RecordError(err)
		return Routine{}, err
	}
	span.SetAttributes(telemetry.AgentID.String(r.AgentID))

	if !r.Enabled {
		return Routine{}, fmt.Errorf("%w: enable the Routine before running it", ErrValidation)
	}
	if skip, reason := w.precheckManual(r); skip {
		if claimErr := w.manualSkip(ctx, r, reason); claimErr != nil {
			return Routine{}, claimErr
		}
		updated, getErr := w.store.Get(routineID)
		if getErr != nil {
			return Routine{}, getErr
		}
		return updated, nil
	}
	if skip, reason, limErr := w.limitSkip(r); limErr != nil {
		return Routine{}, limErr
	} else if skip {
		if claimErr := w.manualSkip(ctx, r, reason); claimErr != nil {
			return Routine{}, claimErr
		}
		updated, getErr := w.store.Get(routineID)
		if getErr != nil {
			return Routine{}, getErr
		}
		return updated, nil
	}

	now := w.now()
	scheduledFor := now.UnixMilli()
	lastSuccessAt := w.previousSuccessfulRunAt(r)
	nextRun, enabled := w.nextAfterFire(r, now)

	w.service.cancelPending(r)

	claimed, err := w.store.ClaimManualFire(r.ID, ClaimFireOutcome{
		NextRunAt:  nextRun,
		Enabled:    enabled,
		LastStatus: StatusRunning,
		SkipReason: "",
	})
	if err != nil {
		if errors.Is(err, ErrNotClaimed) {
			err = ErrAlreadyRunning
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, "claim")
		return Routine{}, err
	}

	if enabled && nextRun > 0 {
		if enqErr := w.service.enqueue(claimed); enqErr != nil && w.log != nil {
			w.log.LogWarn("routines: failed to schedule next fire after run-now", "error", enqErr, "routine_id", claimed.ID)
		}
	}

	// Run the turn in the background (same as JobOnce). Blocking the HTTP
	// request on the LLM turn times out proxies and returns "Failed to run
	// Routine" to the client without writing run history. Detach from the
	// request so cancellation of the HTTP context does not abort the turn.
	bg := context.WithoutCancel(ctx)
	go func() {
		if runErr := w.runClaimed(bg, claimed, scheduledFor, lastSuccessAt); runErr != nil && w.log != nil {
			w.log.LogError("routines: run-now fire failed", "error", runErr, "routine_id", claimed.ID)
		}
	}()
	return claimed, nil
}

func (w *Worker) runClaimed(ctx context.Context, claimed Routine, scheduledFor, lastSuccessAt int64) error {
	if w.turns == nil {
		status := StatusFailed
		skipReason := ""
		if w.finalizeOwnClaim(claimed, scheduledFor, status, skipReason, "", "") {
			w.recordRun(claimed, scheduledFor, status, skipReason, "", "")
		}
		return errors.New("routine turn starter unavailable")
	}

	ctx, stopFire := w.startFire(ctx, claimed, scheduledFor)
	defer stopFire()

	convID, postID, turnErr := w.turns.StartRoutineTurn(ctx, claimed, TurnMeta{
		LastSuccessfulRunAt: lastSuccessAt,
		NextRunAt:           claimed.NextRunAt,
	})
	status := StatusSuccess
	skipReason := ""
	if turnErr != nil {
		// Turn-path errors are always Failed with a reason. Skipped is
		// reserved for precheck / load-limit paths (claimAndSkip, manualSkip).
		status = StatusFailed
		skipReason = failReasonFrom(turnErr)
		if span := trace.SpanFromContext(ctx); span.IsRecording() {
			span.RecordError(turnErr)
			span.SetStatus(codes.Error, "turn")
		}
		if w.log != nil {
			w.log.LogWarn("routines: turn ended with error", "error", turnErr, "routine_id", claimed.ID, "status", status)
		}
	}
	if !w.finalizeOwnClaim(claimed, scheduledFor, status, skipReason, convID, postID) {
		// A cancel or stale-run sweep already finalized and recorded this
		// claim; keep its outcome and only link the partial conversation.
		if convID != "" {
			if attachErr := w.store.AttachRunConversation(claimed.ID, claimed.LastRunAt, convID); attachErr != nil && w.log != nil {
				w.log.LogWarn("routines: attach conversation to finalized run", "error", attachErr, "routine_id", claimed.ID)
			}
		}
		return nil
	}
	// Always write history for this attempt — including fail/skip and one-shot
	// fires — so Run now / JobOnce attempts appear in the run history modal.
	w.recordRun(claimed, scheduledFor, status, skipReason, convID, postID)
	// Detached: a canceled fire context must not drop the failure DM.
	w.notifyOutcome(context.WithoutCancel(ctx), claimed, status, skipReason)
	return nil
}

// finalizeOwnClaim finalizes the claim this fire made. Returns false when
// another path (cancel, stale-run sweep) already finalized that claim, in
// which case that path owns history and notification. A newer claim on the
// same row (overlapping fire) or a store error still records this attempt.
func (w *Worker) finalizeOwnClaim(claimed Routine, scheduledFor int64, status, skipReason, convID, postID string) bool {
	err := w.store.FinalizeFire(claimed.ID, claimed.LastRunAt, status, skipReason, convID, postID)
	if err == nil {
		return true
	}
	if errors.Is(err, ErrNotClaimed) {
		if current, getErr := w.store.Get(claimed.ID); getErr == nil && current.LastRunAt == claimed.LastRunAt {
			return false
		}
	}
	if w.log != nil {
		w.log.LogWarn("routines: finalize fire", "error", err, "routine_id", claimed.ID, "scheduled_for", scheduledFor)
	}
	return true
}

func (w *Worker) notifyOutcome(ctx context.Context, r Routine, status, skipReason string) {
	if w.turns == nil || (status != StatusFailed && status != StatusSkipped) {
		return
	}
	w.turns.NotifyRoutineOutcome(ctx, r, status, skipReason)
}

func (w *Worker) precheck(r Routine, job FireJob) (bool, string) {
	if skip, reason := w.precheckManual(r); skip {
		return true, reason
	}
	if !r.Enabled {
		return true, SkipReasonDisabled
	}
	if r.NextRunAt != job.ScheduledFor {
		// Stale job for a rescheduled Routine.
		return true, SkipReasonDisabled
	}
	return false, ""
}

func (w *Worker) precheckManual(r Routine) (bool, string) {
	if w.config == nil || !w.config.EnableRoutines() {
		return true, SkipReasonSystemDisabled
	}
	if w.license != nil && !w.license.Allows(enterprise.CapRoutines) {
		return true, SkipReasonLicense
	}
	if r.DeliveryMode == DeliveryChannel {
		return true, SkipReasonChannelDeferred
	}
	return false, ""
}

func (w *Worker) limitSkip(r Routine) (bool, string, error) {
	limits := w.service.limits()
	now := w.now()

	if limits.EnforceMaxConcurrent && !IsUnlimited(limits.MaxConcurrentFires) {
		running, countErr := w.store.CountRunning()
		if countErr != nil {
			return false, "", countErr
		}
		if running >= limits.MaxConcurrentFires {
			return true, SkipReasonClusterCapacity, nil
		}
	}

	if limits.EnforceFiresPerDay && !IsUnlimited(limits.MaxFiresPerDay) {
		midnight, tzErr := MidnightInTimezone(now, r.Timezone)
		if tzErr != nil {
			midnight = time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
		}
		n, fireErr := w.store.CountFiresSince(r.DeliveryUserID, midnight.UnixMilli())
		if fireErr != nil {
			return false, "", fireErr
		}
		if n >= limits.MaxFiresPerDay {
			return true, SkipReasonDailyLimit, nil
		}
	}

	// Min interval only after a successful fire. Skips/failures do not start
	// the gap — otherwise a bad agent ID would burn today's slot and block
	// a same-day retry for an hour. Development mode skips this throttle.
	if w.service.enforceSuccessMinInterval(limits) &&
		r.LastRunAt > 0 && r.LastStatus == StatusSuccess {
		minNext := time.UnixMilli(r.LastRunAt).Add(time.Duration(limits.MinIntervalMinutes) * time.Minute)
		if now.Before(minNext) {
			return true, SkipReasonMinInterval, nil
		}
	}
	return false, "", nil
}

func (w *Worker) claimAndSkip(ctx context.Context, r Routine, job FireJob, reason string) error {
	now := w.now()
	nextRun, enabled := w.nextAfterFire(r, now)
	claimed, err := w.store.ClaimFire(r.ID, job.ScheduledFor, ClaimFireOutcome{
		NextRunAt:  nextRun,
		Enabled:    enabled,
		LastStatus: StatusSkipped,
		SkipReason: reason,
	})
	if err != nil {
		if errors.Is(err, ErrNotClaimed) {
			return nil
		}
		return err
	}
	if enabled && nextRun > 0 {
		if enqErr := w.service.enqueue(claimed); enqErr != nil && w.log != nil {
			w.log.LogWarn("routines: failed to schedule next fire after skip", "error", enqErr, "routine_id", claimed.ID)
		}
	}
	w.recordRun(claimed, job.ScheduledFor, StatusSkipped, reason, "", "")
	w.notifyOutcome(ctx, claimed, StatusSkipped, reason)
	return nil
}

func (w *Worker) manualSkip(ctx context.Context, r Routine, reason string) error {
	now := w.now()
	scheduledFor := now.UnixMilli()
	nextRun, enabled := w.nextAfterFire(r, now)
	w.service.cancelPending(r)
	claimed, err := w.store.ClaimManualFire(r.ID, ClaimFireOutcome{
		NextRunAt:  nextRun,
		Enabled:    enabled,
		LastStatus: StatusSkipped,
		SkipReason: reason,
	})
	if err != nil {
		return err
	}
	if enabled && nextRun > 0 {
		if enqErr := w.service.enqueue(claimed); enqErr != nil && w.log != nil {
			w.log.LogWarn("routines: failed to schedule next fire after run-now skip", "error", enqErr, "routine_id", claimed.ID)
		}
	}
	w.recordRun(claimed, scheduledFor, StatusSkipped, reason, "", "")
	w.notifyOutcome(ctx, claimed, StatusSkipped, reason)
	return nil
}

// recordRun writes fire history; failures are logged and do not fail the fire.
func (w *Worker) recordRun(r Routine, scheduledFor int64, status, skipReason, conversationID, postID string) {
	now := model.GetMillis()
	started := r.LastRunAt
	if started == 0 {
		started = now
	}
	_, err := w.store.InsertRun(RoutineRun{
		RoutineID:      r.ID,
		AgentID:        r.AgentID,
		ScheduledFor:   scheduledFor,
		StartedAt:      started,
		FinishedAt:     now,
		Status:         status,
		SkipReason:     skipReason,
		ConversationID: conversationID,
		PostID:         postID,
	})
	if err != nil && w.log != nil {
		w.log.LogWarn("routines: failed to record run history", "error", err, "routine_id", r.ID)
	}
}

// previousSuccessfulRunAt returns the most recent successful fire time before
// this claim. Prefer the row when LastStatus is already success; otherwise scan
// run history (newest first). Returns 0 when none exists or lookup fails.
func (w *Worker) previousSuccessfulRunAt(r Routine) int64 {
	if r.LastStatus == StatusSuccess && r.LastRunAt > 0 {
		return r.LastRunAt
	}
	if w.store == nil {
		return 0
	}
	runs, err := w.store.ListRuns(r.ID, DefaultListRunsLimit)
	if err != nil {
		return 0
	}
	for _, run := range runs {
		if run.Status == StatusSuccess && run.StartedAt > 0 {
			return run.StartedAt
		}
	}
	return 0
}

func (w *Worker) nextAfterFire(r Routine, now time.Time) (nextRunAt int64, enabled bool) {
	if !r.IsRecurring {
		return 0, false
	}
	next, err := r.ComputeNextRunAt(now)
	if err != nil {
		return 0, false
	}
	return next, true
}

// failReasonFrom maps a turn error to the reason stored on Failed runs.
// Known codes stay stable for the UI; incomplete_goal may carry a free-text
// detail after the code prefix for display.
func failReasonFrom(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, ErrDisabled):
		return SkipReasonSystemDisabled
	case errors.Is(err, ErrForbidden):
		return SkipReasonAccessDenied
	case errors.Is(err, ErrChannelDeferred):
		return SkipReasonChannelDeferred
	default:
		if _, ok := errors.AsType[*enterprise.LicenseError](err); ok {
			return SkipReasonLicense
		}
		msg := err.Error()
		if detail := incompleteGoalDetail(msg); detail != "" {
			return detail
		}
		if strings.Contains(msg, SkipReasonResultNotReported) {
			return SkipReasonResultNotReported
		}
		if strings.Contains(msg, SkipReasonIncompleteGoal) {
			return SkipReasonIncompleteGoal
		}
		if strings.Contains(msg, SkipReasonToolsNeedAsk) {
			return SkipReasonToolsNeedAsk
		}
		if strings.Contains(msg, SkipReasonSkillsMissing) {
			return SkipReasonSkillsMissing
		}
		if strings.Contains(msg, SkipReasonAgentUnavailable) {
			return SkipReasonAgentUnavailable
		}
		return ""
	}
}

// incompleteGoalDetail returns a free-text failure reason when the error is
// "incomplete_goal: <detail>". Empty when there is no detail.
func incompleteGoalDetail(msg string) string {
	const prefix = SkipReasonIncompleteGoal + ": "
	if !strings.HasPrefix(msg, prefix) && !strings.Contains(msg, prefix) {
		return ""
	}
	_, detail, ok := strings.Cut(msg, prefix)
	if !ok {
		return ""
	}
	detail = strings.TrimSpace(detail)
	if detail == "" {
		return ""
	}
	return detail
}
