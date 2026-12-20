// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines

import "time"

// Persistence is the DB surface used by Service and Worker.
type Persistence interface {
	Create(r Routine) (Routine, error)
	Get(id string) (Routine, error)
	ListByAgent(agentID string) ([]Routine, error)
	CountByAgent(agentID string) (int, error)
	CountFiresSince(deliveryUserID string, sinceMillis int64) (int, error)
	CountRunning() (int, error)
	Update(r Routine, expectedUpdatedAt int64) (Routine, error)
	SoftDelete(id string) error
	SetEnabled(id string, enabled bool, nextRunAt int64, expectEnabled bool) (Routine, error)
	ClaimFire(id string, expectedNextRunAt int64, out ClaimFireOutcome) (Routine, error)
	ClaimManualFire(id string, out ClaimFireOutcome) (Routine, error)
	FinalizeFire(id string, claimedAt int64, status, skipReason, conversationID, postID string) error
	ListRunning(limit uint64) ([]Routine, error)
	InsertRun(run RoutineRun) (RoutineRun, error)
	AttachRunConversation(routineID string, startedAt int64, conversationID string) error
	GetRun(id string) (RoutineRun, error)
	ListRuns(routineID string, limit uint64) ([]RoutineRun, error)
	ListEnabledScheduled(limit uint64) ([]Routine, error)
	GetDueBefore(before time.Time, limit uint64) ([]Routine, error)
}

// Ensure the Postgres store implements Persistence.
var _ Persistence = (*Store)(nil)
