// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines

import (
	"slices"
	"sync"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
)

// MemStore is an in-memory Persistence for tests across packages.
// Prefer the Postgres Store in production.
type MemStore struct {
	mu       sync.Mutex
	byID     map[string]Routine
	runs     []RoutineRun
	forceRun *int
}

var _ Persistence = (*MemStore)(nil)

func NewMemStoreForTest() *MemStore {
	return &MemStore{byID: map[string]Routine{}}
}

func (m *MemStore) setForceRunning(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.forceRun = &n
}

func (m *MemStore) Create(r Routine) (Routine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r.ID == "" {
		r.ID = model.NewId()
	}
	now := model.GetMillis()
	r.CreateAt = now
	r.UpdateAt = now
	if r.SkillIDs == nil {
		r.SkillIDs = []string{}
	}
	m.byID[r.ID] = r
	return r, nil
}

func (m *MemStore) Get(id string) (Routine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.byID[id]
	if !ok || r.DeleteAt != 0 {
		return Routine{}, ErrNotFound
	}
	return r, nil
}

func (m *MemStore) ListByAgent(agentID string) ([]Routine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Routine
	for _, r := range m.byID {
		if r.AgentID == agentID && r.DeleteAt == 0 {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *MemStore) CountByAgent(agentID string) (int, error) {
	list, err := m.ListByAgent(agentID)
	return len(list), err
}

func (m *MemStore) CountFiresSince(deliveryUserID string, sinceMillis int64) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, r := range m.byID {
		if r.DeliveryUserID == deliveryUserID && r.DeleteAt == 0 && r.LastRunAt >= sinceMillis && r.LastStatus != StatusPending {
			n++
		}
	}
	return n, nil
}

func (m *MemStore) CountRunning() (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.forceRun != nil {
		return *m.forceRun, nil
	}
	cutoff := model.GetMillis() - MaxRunningAge.Milliseconds()
	n := 0
	for _, r := range m.byID {
		if r.LastStatus == StatusRunning && r.DeleteAt == 0 && r.LastRunAt >= cutoff {
			n++
		}
	}
	return n, nil
}

func (m *MemStore) Update(r Routine, expectedUpdatedAt int64) (Routine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.byID[r.ID]
	if !ok || cur.DeleteAt != 0 {
		return Routine{}, ErrNotFound
	}
	if expectedUpdatedAt != 0 && cur.UpdateAt != expectedUpdatedAt {
		return Routine{}, ErrStaleUpdate
	}
	r.CreateAt = cur.CreateAt
	r.LastRunAt = cur.LastRunAt
	r.RunCount = cur.RunCount
	r.LastStatus = cur.LastStatus
	r.LastSkipReason = cur.LastSkipReason
	r.LastConversationID = cur.LastConversationID
	r.LastPostID = cur.LastPostID
	now := model.GetMillis()
	if now <= cur.UpdateAt {
		now = cur.UpdateAt + 1
	}
	r.UpdateAt = now
	if r.SkillIDs == nil {
		r.SkillIDs = []string{}
	}
	m.byID[r.ID] = r
	return r, nil
}

func (m *MemStore) SoftDelete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.byID[id]
	if !ok || r.DeleteAt != 0 {
		return ErrNotFound
	}
	r.DeleteAt = model.GetMillis()
	r.Enabled = false
	r.UpdateAt = r.DeleteAt
	m.byID[id] = r
	return nil
}

func (m *MemStore) SetEnabled(id string, enabled bool, nextRunAt int64, expectEnabled bool) (Routine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.byID[id]
	if !ok || r.DeleteAt != 0 {
		return Routine{}, ErrNotFound
	}
	if r.Enabled != expectEnabled {
		return Routine{}, ErrNotFound
	}
	r.Enabled = enabled
	r.NextRunAt = nextRunAt
	r.UpdateAt = model.GetMillis()
	m.byID[id] = r
	return r, nil
}

func (m *MemStore) ClaimFire(id string, expectedNextRunAt int64, out ClaimFireOutcome) (Routine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.byID[id]
	if !ok || r.DeleteAt != 0 || !r.Enabled || r.NextRunAt != expectedNextRunAt {
		return Routine{}, ErrNotClaimed
	}
	now := model.GetMillis()
	r.NextRunAt = out.NextRunAt
	r.Enabled = out.Enabled
	r.LastRunAt = now
	r.LastStatus = out.LastStatus
	r.LastSkipReason = out.SkipReason
	r.RunCount++
	r.UpdateAt = now
	m.byID[id] = r
	return r, nil
}

func (m *MemStore) ClaimManualFire(id string, out ClaimFireOutcome) (Routine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.byID[id]
	if !ok || r.DeleteAt != 0 || !r.Enabled {
		return Routine{}, ErrNotClaimed
	}
	now := model.GetMillis()
	if r.LastStatus == StatusRunning && r.LastRunAt >= now-MaxRunningAge.Milliseconds() {
		return Routine{}, ErrNotClaimed
	}
	r.NextRunAt = out.NextRunAt
	r.Enabled = out.Enabled
	r.LastRunAt = now
	r.LastStatus = out.LastStatus
	r.LastSkipReason = out.SkipReason
	r.RunCount++
	r.UpdateAt = now
	m.byID[id] = r
	return r, nil
}

func (m *MemStore) FinalizeFire(id string, claimedAt int64, status, skipReason, conversationID, postID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.byID[id]
	if !ok || r.DeleteAt != 0 || r.LastStatus != StatusRunning || r.LastRunAt != claimedAt {
		return ErrNotClaimed
	}
	r.LastStatus = status
	r.LastSkipReason = skipReason
	r.LastConversationID = conversationID
	r.LastPostID = postID
	r.UpdateAt = model.GetMillis()
	m.byID[id] = r
	return nil
}

func (m *MemStore) ListRunning(limit uint64) ([]Routine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit == 0 {
		limit = 500
	}
	var out []Routine
	for _, r := range m.byID {
		if r.LastStatus == StatusRunning && r.DeleteAt == 0 {
			out = append(out, r)
			if uint64(len(out)) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (m *MemStore) AttachRunConversation(routineID string, startedAt int64, conversationID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, run := range m.runs {
		if run.RoutineID == routineID && run.StartedAt == startedAt && run.ConversationID == "" {
			m.runs[i].ConversationID = conversationID
		}
	}
	if r, ok := m.byID[routineID]; ok && r.LastRunAt == startedAt && r.LastConversationID == "" {
		r.LastConversationID = conversationID
		m.byID[routineID] = r
	}
	return nil
}

func (m *MemStore) InsertRun(run RoutineRun) (RoutineRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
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
	m.runs = append(m.runs, run)
	return run, nil
}

func (m *MemStore) GetRun(id string) (RoutineRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, run := range m.runs {
		if run.ID == id {
			return run, nil
		}
	}
	return RoutineRun{}, ErrNotFound
}

func (m *MemStore) ListRuns(routineID string, limit uint64) ([]RoutineRun, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit == 0 {
		limit = DefaultListRunsLimit
	}
	var out []RoutineRun
	for _, run := range slices.Backward(m.runs) {
		if run.RoutineID != routineID {
			continue
		}
		out = append(out, run)
		if uint64(len(out)) >= limit {
			break
		}
	}
	if out == nil {
		out = []RoutineRun{}
	}
	return out, nil
}

func (m *MemStore) ListEnabledScheduled(limit uint64) ([]Routine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit == 0 {
		limit = 500
	}
	var out []Routine
	for _, r := range m.byID {
		if r.Enabled && r.DeleteAt == 0 && r.NextRunAt > 0 {
			out = append(out, r)
			if uint64(len(out)) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (m *MemStore) GetDueBefore(before time.Time, limit uint64) ([]Routine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit == 0 {
		limit = 100
	}
	cutoff := before.UnixMilli()
	var out []Routine
	for _, r := range m.byID {
		if r.Enabled && r.DeleteAt == 0 && r.NextRunAt > 0 && r.NextRunAt <= cutoff {
			out = append(out, r)
			if uint64(len(out)) >= limit {
				break
			}
		}
	}
	return out, nil
}
