// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines

import (
	"fmt"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost/server/public/model"
)

const (
	tableName     = "Agents_Routines"
	runsTableName = "Agents_RoutineRuns"
	// DefaultListRunsLimit caps history returned to the editor.
	DefaultListRunsLimit = 100
)

var routineColumns = []string{
	"ID", "Title", "Prompt", "AgentID", "OwnerUserID",
	"DaysOfWeek", "TimeOfDay", "Timezone", "IsRecurring",
	"Recurrence", "RecurrenceInterval", "MonthWeek", "MonthDay", "Month",
	"Enabled",
	"DeliveryMode", "DeliveryUserID", "DeliveryChannelID", "DeliveryRootPostID",
	"ActingUserID", "SkillIDs",
	"NextRunAt", "LastRunAt", "RunCount",
	"LastStatus", "LastSkipReason", "LastConversationID", "LastPostID",
	"CreateAt", "UpdateAt", "DeleteAt",
}

// Store provides Postgres access to Agents_Routines.
type Store struct {
	db *mmapi.DBClient
}

// NewStore creates a Routines store.
func NewStore(db *mmapi.DBClient) *Store {
	return &Store{db: db}
}

func decodeRoutine(r *Routine) error {
	if err := r.UnmarshalSkillIDs(); err != nil {
		return err
	}
	if r.SkillIDs == nil {
		r.SkillIDs = []string{}
	}
	return nil
}

func (s *Store) scanOne(query sq.Sqlizer) (Routine, error) {
	var rows []Routine
	if err := s.db.DoQuery(&rows, query); err != nil {
		return Routine{}, fmt.Errorf("query routine: %w", err)
	}
	if len(rows) == 0 {
		return Routine{}, ErrNotFound
	}
	r := rows[0]
	if err := decodeRoutine(&r); err != nil {
		return Routine{}, err
	}
	return r, nil
}

func (s *Store) scanMany(query sq.Sqlizer) ([]Routine, error) {
	var rows []Routine
	if err := s.db.DoQuery(&rows, query); err != nil {
		return nil, fmt.Errorf("query routines: %w", err)
	}
	out := make([]Routine, 0, len(rows))
	for i := range rows {
		r := rows[i]
		if err := decodeRoutine(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// Create inserts a new Routine.
func (s *Store) Create(r Routine) (Routine, error) {
	if r.ID == "" {
		r.ID = model.NewId()
	}
	now := model.GetMillis()
	r.CreateAt = now
	r.UpdateAt = now
	r.DeleteAt = 0
	if err := r.MarshalSkillIDs(); err != nil {
		return Routine{}, err
	}

	// JSONB must be bound as text (string), not []byte — []byte is sent as bytea
	// and Postgres rejects it for JSONB columns (same pattern as store/turns.go).
	_, err := s.db.ExecBuilder(s.db.Builder().
		Insert(tableName).
		Columns(routineColumns...).
		Values(
			r.ID, r.Title, r.Prompt, r.AgentID, r.OwnerUserID,
			r.DaysOfWeek, r.TimeOfDay, r.Timezone, r.IsRecurring,
			r.Recurrence, r.RecurrenceInterval, r.MonthWeek, r.MonthDay, r.Month,
			r.Enabled,
			r.DeliveryMode, r.DeliveryUserID, r.DeliveryChannelID, r.DeliveryRootPostID,
			r.ActingUserID, string(r.SkillIDsJSON),
			r.NextRunAt, r.LastRunAt, r.RunCount,
			r.LastStatus, r.LastSkipReason, r.LastConversationID, r.LastPostID,
			r.CreateAt, r.UpdateAt, r.DeleteAt,
		))
	if err != nil {
		return Routine{}, fmt.Errorf("create routine: %w", err)
	}
	if r.SkillIDs == nil {
		r.SkillIDs = []string{}
	}
	return r, nil
}

// Get returns a non-deleted Routine by ID.
func (s *Store) Get(id string) (Routine, error) {
	return s.scanOne(s.db.Builder().
		Select(routineColumns...).
		From(tableName).
		Where(sq.Eq{"ID": id}).
		Where(sq.Eq{"DeleteAt": 0}))
}

// ListByAgent returns non-deleted Routines for an agent, newest first.
func (s *Store) ListByAgent(agentID string) ([]Routine, error) {
	return s.scanMany(s.db.Builder().
		Select(routineColumns...).
		From(tableName).
		Where(sq.Eq{"AgentID": agentID}).
		Where(sq.Eq{"DeleteAt": 0}).
		OrderBy("CreateAt DESC"))
}

// ListByOwner returns non-deleted Routines owned by userID (PR2 shape).
func (s *Store) ListByOwner(ownerUserID string) ([]Routine, error) {
	return s.scanMany(s.db.Builder().
		Select(routineColumns...).
		From(tableName).
		Where(sq.Eq{"OwnerUserID": ownerUserID}).
		Where(sq.Eq{"DeleteAt": 0}).
		OrderBy("CreateAt DESC"))
}

// CountByAgent returns how many non-deleted Routines an agent has.
func (s *Store) CountByAgent(agentID string) (int, error) {
	var counts []struct {
		Count int `db:"count"`
	}
	if err := s.db.DoQuery(&counts, s.db.Builder().
		Select("COUNT(*) AS count").
		From(tableName).
		Where(sq.Eq{"AgentID": agentID}).
		Where(sq.Eq{"DeleteAt": 0})); err != nil {
		return 0, fmt.Errorf("count routines: %w", err)
	}
	if len(counts) == 0 {
		return 0, nil
	}
	return counts[0].Count, nil
}

// CountFiresSince counts successful or skipped-with-attempt fires for deliveryUser
// since sinceMillis (for daily limit; uses LastRunAt).
func (s *Store) CountFiresSince(deliveryUserID string, sinceMillis int64) (int, error) {
	var counts []struct {
		Count int `db:"count"`
	}
	if err := s.db.DoQuery(&counts, s.db.Builder().
		Select("COUNT(*) AS count").
		From(tableName).
		Where(sq.Eq{"DeliveryUserID": deliveryUserID}).
		Where(sq.Eq{"DeleteAt": 0}).
		Where(sq.GtOrEq{"LastRunAt": sinceMillis}).
		Where(sq.NotEq{"LastStatus": StatusPending})); err != nil {
		return 0, fmt.Errorf("count fires: %w", err)
	}
	if len(counts) == 0 {
		return 0, nil
	}
	return counts[0].Count, nil
}

// MaxRunningAge is how long a LastStatus=running row still counts toward
// cluster capacity. Older rows are treated as abandoned (e.g. plugin restart).
const MaxRunningAge = 2 * time.Hour

// CountRunning returns how many Routines are currently marked running and
// were claimed recently enough to still be active.
func (s *Store) CountRunning() (int, error) {
	var counts []struct {
		Count int `db:"count"`
	}
	cutoff := model.GetMillis() - MaxRunningAge.Milliseconds()
	if err := s.db.DoQuery(&counts, s.db.Builder().
		Select("COUNT(*) AS count").
		From(tableName).
		Where(sq.Eq{"LastStatus": StatusRunning}).
		Where(sq.Eq{"DeleteAt": 0}).
		Where(sq.GtOrEq{"LastRunAt": cutoff})); err != nil {
		return 0, fmt.Errorf("count running routines: %w", err)
	}
	if len(counts) == 0 {
		return 0, nil
	}
	return counts[0].Count, nil
}

// Update replaces mutable fields. Conditional on UpdateAt when expectedUpdatedAt != 0.
func (s *Store) Update(r Routine, expectedUpdatedAt int64) (Routine, error) {
	if err := r.MarshalSkillIDs(); err != nil {
		return Routine{}, err
	}
	now := model.GetMillis()
	query := s.db.Builder().
		Update(tableName).
		Set("Title", r.Title).
		Set("Prompt", r.Prompt).
		Set("DaysOfWeek", r.DaysOfWeek).
		Set("TimeOfDay", r.TimeOfDay).
		Set("Timezone", r.Timezone).
		Set("IsRecurring", r.IsRecurring).
		Set("Recurrence", r.Recurrence).
		Set("RecurrenceInterval", r.RecurrenceInterval).
		Set("MonthWeek", r.MonthWeek).
		Set("MonthDay", r.MonthDay).
		Set("Month", r.Month).
		Set("Enabled", r.Enabled).
		Set("DeliveryMode", r.DeliveryMode).
		Set("DeliveryUserID", r.DeliveryUserID).
		Set("DeliveryChannelID", r.DeliveryChannelID).
		Set("DeliveryRootPostID", r.DeliveryRootPostID).
		Set("ActingUserID", r.ActingUserID).
		Set("SkillIDs", string(r.SkillIDsJSON)).
		Set("NextRunAt", r.NextRunAt).
		Set("UpdateAt", sq.Expr("GREATEST(?, UpdateAt + 1)", now)).
		Where(sq.Eq{"ID": r.ID}).
		Where(sq.Eq{"DeleteAt": 0}).
		Suffix("RETURNING " + joinColumns(routineColumns))
	if expectedUpdatedAt != 0 {
		query = query.Where(sq.Eq{"UpdateAt": expectedUpdatedAt})
	}

	updated, err := s.scanOne(query)
	if err != nil {
		if expectedUpdatedAt != 0 && errorsIsNotFound(err) {
			return Routine{}, ErrStaleUpdate
		}
		return Routine{}, err
	}
	return updated, nil
}

func errorsIsNotFound(err error) bool {
	return err != nil && err == ErrNotFound
}

// SoftDelete marks a Routine deleted.
func (s *Store) SoftDelete(id string) error {
	now := model.GetMillis()
	result, err := s.db.ExecBuilder(s.db.Builder().
		Update(tableName).
		Set("DeleteAt", now).
		Set("Enabled", false).
		Set("UpdateAt", now).
		Where(sq.Eq{"ID": id}).
		Where(sq.Eq{"DeleteAt": 0}))
	if err != nil {
		return fmt.Errorf("delete routine: %w", err)
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetEnabled toggles Enabled and optionally NextRunAt. Conditional on prior Enabled.
func (s *Store) SetEnabled(id string, enabled bool, nextRunAt int64, expectEnabled bool) (Routine, error) {
	now := model.GetMillis()
	query := s.db.Builder().
		Update(tableName).
		Set("Enabled", enabled).
		Set("NextRunAt", nextRunAt).
		Set("UpdateAt", sq.Expr("GREATEST(?, UpdateAt + 1)", now)).
		Where(sq.Eq{"ID": id}).
		Where(sq.Eq{"DeleteAt": 0}).
		Where(sq.Eq{"Enabled": expectEnabled}).
		Suffix("RETURNING " + joinColumns(routineColumns))
	return s.scanOne(query)
}

// ClaimFireOutcome is written after a successful claim.
type ClaimFireOutcome struct {
	NextRunAt  int64
	Enabled    bool
	LastStatus string
	SkipReason string
}

// ClaimFire atomically advances schedule and marks running (or skipped).
// Matches expectedNextRunAt so a crash/retry cannot double-fire.
func (s *Store) ClaimFire(id string, expectedNextRunAt int64, out ClaimFireOutcome) (Routine, error) {
	now := model.GetMillis()
	query := s.db.Builder().
		Update(tableName).
		Set("NextRunAt", out.NextRunAt).
		Set("Enabled", out.Enabled).
		Set("LastRunAt", now).
		Set("LastStatus", out.LastStatus).
		Set("LastSkipReason", out.SkipReason).
		Set("RunCount", sq.Expr("RunCount + 1")).
		Set("UpdateAt", sq.Expr("GREATEST(?, UpdateAt + 1)", now)).
		Where(sq.Eq{"ID": id}).
		Where(sq.Eq{"DeleteAt": 0}).
		Where(sq.Eq{"Enabled": true}).
		Where(sq.Eq{"NextRunAt": expectedNextRunAt}).
		Suffix("RETURNING " + joinColumns(routineColumns))

	r, err := s.scanOne(query)
	if err != nil {
		if err == ErrNotFound {
			return Routine{}, ErrNotClaimed
		}
		return Routine{}, err
	}
	return r, nil
}

// ClaimManualFire claims an enabled Routine for an immediate (Run now) fire
// without matching NextRunAt. Rejects when another fire is still marked running
// within MaxRunningAge.
func (s *Store) ClaimManualFire(id string, out ClaimFireOutcome) (Routine, error) {
	now := model.GetMillis()
	runningCutoff := now - MaxRunningAge.Milliseconds()
	query := s.db.Builder().
		Update(tableName).
		Set("NextRunAt", out.NextRunAt).
		Set("Enabled", out.Enabled).
		Set("LastRunAt", now).
		Set("LastStatus", out.LastStatus).
		Set("LastSkipReason", out.SkipReason).
		Set("RunCount", sq.Expr("RunCount + 1")).
		Set("UpdateAt", sq.Expr("GREATEST(?, UpdateAt + 1)", now)).
		Where(sq.Eq{"ID": id}).
		Where(sq.Eq{"DeleteAt": 0}).
		Where(sq.Eq{"Enabled": true}).
		Where(sq.Or{
			sq.NotEq{"LastStatus": StatusRunning},
			sq.Lt{"LastRunAt": runningCutoff},
		}).
		Suffix("RETURNING " + joinColumns(routineColumns))

	r, err := s.scanOne(query)
	if err != nil {
		if err == ErrNotFound {
			return Routine{}, ErrNotClaimed
		}
		return Routine{}, err
	}
	return r, nil
}

// FinalizeFire ends the running claim made at claimedAt (its LastRunAt).
// Conditional on that claim still running, so a cancel, a stale-run sweep, and
// the fire itself finalize it exactly once. Returns ErrNotClaimed otherwise.
func (s *Store) FinalizeFire(id string, claimedAt int64, status, skipReason, conversationID, postID string) error {
	now := model.GetMillis()
	result, err := s.db.ExecBuilder(s.db.Builder().
		Update(tableName).
		Set("LastStatus", status).
		Set("LastSkipReason", skipReason).
		Set("LastConversationID", conversationID).
		Set("LastPostID", postID).
		Set("UpdateAt", sq.Expr("GREATEST(?, UpdateAt + 1)", now)).
		Where(sq.Eq{"ID": id}).
		Where(sq.Eq{"DeleteAt": 0}).
		Where(sq.Eq{"LastStatus": StatusRunning}).
		Where(sq.Eq{"LastRunAt": claimedAt}))
	if err != nil {
		return fmt.Errorf("finalize routine fire: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("finalize routine fire: %w", err)
	}
	if n == 0 {
		return ErrNotClaimed
	}
	return nil
}

// ListRunning returns non-deleted Routines whose last fire is still marked running.
func (s *Store) ListRunning(limit uint64) ([]Routine, error) {
	if limit == 0 {
		limit = 500
	}
	return s.scanMany(s.db.Builder().
		Select(routineColumns...).
		From(tableName).
		Where(sq.Eq{"LastStatus": StatusRunning}).
		Where(sq.Eq{"DeleteAt": 0}).
		OrderBy("LastRunAt ASC").
		Limit(limit))
}

// AttachRunConversation links a conversation to the run that started at
// startedAt when another path (cancel) recorded it before the turn ended.
func (s *Store) AttachRunConversation(routineID string, startedAt int64, conversationID string) error {
	if _, err := s.db.ExecBuilder(s.db.Builder().
		Update(runsTableName).
		Set("ConversationID", conversationID).
		Where(sq.Eq{"RoutineID": routineID}).
		Where(sq.Eq{"StartedAt": startedAt}).
		Where(sq.Eq{"ConversationID": ""})); err != nil {
		return fmt.Errorf("attach routine run conversation: %w", err)
	}
	if _, err := s.db.ExecBuilder(s.db.Builder().
		Update(tableName).
		Set("LastConversationID", conversationID).
		Where(sq.Eq{"ID": routineID}).
		Where(sq.Eq{"LastRunAt": startedAt}).
		Where(sq.Eq{"LastConversationID": ""})); err != nil {
		return fmt.Errorf("attach routine conversation: %w", err)
	}
	return nil
}

// GetDueBefore returns enabled due Routines with NextRunAt <= before, capped.
func (s *Store) GetDueBefore(before time.Time, limit uint64) ([]Routine, error) {
	if limit == 0 {
		limit = 100
	}
	return s.scanMany(s.db.Builder().
		Select(routineColumns...).
		From(tableName).
		Where(sq.Eq{"Enabled": true}).
		Where(sq.Eq{"DeleteAt": 0}).
		Where(sq.LtOrEq{"NextRunAt": before.UnixMilli()}).
		Where(sq.Gt{"NextRunAt": 0}).
		OrderBy("NextRunAt ASC").
		Limit(limit))
}

// ListEnabledScheduled returns enabled Routines that have a next fire time.
func (s *Store) ListEnabledScheduled(limit uint64) ([]Routine, error) {
	if limit == 0 {
		limit = 500
	}
	return s.scanMany(s.db.Builder().
		Select(routineColumns...).
		From(tableName).
		Where(sq.Eq{"Enabled": true}).
		Where(sq.Eq{"DeleteAt": 0}).
		Where(sq.Gt{"NextRunAt": 0}).
		OrderBy("NextRunAt ASC").
		Limit(limit))
}

var runColumns = []string{
	"ID", "RoutineID", "AgentID", "ScheduledFor", "StartedAt", "FinishedAt",
	"Status", "SkipReason", "ConversationID", "PostID", "CreateAt",
}

// InsertRun persists one fire attempt for history.
func (s *Store) InsertRun(run RoutineRun) (RoutineRun, error) {
	if run.ID == "" {
		run.ID = model.NewId()
	}
	now := model.GetMillis()
	if run.CreateAt == 0 {
		run.CreateAt = now
	}
	if run.StartedAt == 0 {
		run.StartedAt = now
	}
	if run.FinishedAt == 0 {
		run.FinishedAt = now
	}
	_, err := s.db.ExecBuilder(s.db.Builder().
		Insert(runsTableName).
		Columns(runColumns...).
		Values(
			run.ID, run.RoutineID, run.AgentID, run.ScheduledFor,
			run.StartedAt, run.FinishedAt, run.Status, run.SkipReason,
			run.ConversationID, run.PostID, run.CreateAt,
		))
	if err != nil {
		return RoutineRun{}, fmt.Errorf("insert routine run: %w", err)
	}
	return run, nil
}

// GetRun returns one fire attempt by ID.
func (s *Store) GetRun(id string) (RoutineRun, error) {
	var rows []RoutineRun
	if err := s.db.DoQuery(&rows, s.db.Builder().
		Select(runColumns...).
		From(runsTableName).
		Where(sq.Eq{"ID": id}).
		Limit(1)); err != nil {
		return RoutineRun{}, fmt.Errorf("get routine run: %w", err)
	}
	if len(rows) == 0 {
		return RoutineRun{}, ErrNotFound
	}
	return rows[0], nil
}

// ListRuns returns recent fires for a Routine, newest first.
func (s *Store) ListRuns(routineID string, limit uint64) ([]RoutineRun, error) {
	if limit == 0 {
		limit = DefaultListRunsLimit
	}
	var rows []RoutineRun
	if err := s.db.DoQuery(&rows, s.db.Builder().
		Select(runColumns...).
		From(runsTableName).
		Where(sq.Eq{"RoutineID": routineID}).
		OrderBy("StartedAt DESC").
		Limit(limit)); err != nil {
		return nil, fmt.Errorf("list routine runs: %w", err)
	}
	if rows == nil {
		rows = []RoutineRun{}
	}
	return rows, nil
}

func joinColumns(cols []string) string {
	var out strings.Builder
	for i, c := range cols {
		if i > 0 {
			out.WriteString(", ")
		}
		out.WriteString(c)
	}
	return out.String()
}
