// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines

import (
	"errors"
	"strings"
	"time"

	"github.com/mattermost/mattermost/server/public/pluginapi/cluster"
)

// JobOnceScheduler adapts cluster.JobOnceScheduler to Scheduler.
type JobOnceScheduler struct {
	Inner *cluster.JobOnceScheduler
}

// ScheduleOnce schedules a one-shot job. A missing Inner is an error (not a
// silent no-op). Duplicate keys (job already in KV) are treated as success so
// reconcile can re-enqueue safely.
func (s *JobOnceScheduler) ScheduleOnce(key string, runAt time.Time, props any) error {
	if s == nil || s.Inner == nil {
		return errors.New("job once scheduler not ready")
	}
	_, err := s.Inner.ScheduleOnce(key, runAt, props)
	if err != nil && isAlreadyScheduled(err) {
		return nil
	}
	return err
}

func isAlreadyScheduled(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	// cluster.JobOnce saveMetadata returns "failed to set data" when the key
	// already exists (atomic create). Nested wraps may prefix that string.
	return strings.Contains(msg, "failed to set data")
}

// Cancel cancels a pending job by key.
func (s *JobOnceScheduler) Cancel(key string) {
	if s == nil || s.Inner == nil {
		return
	}
	s.Inner.Cancel(key)
}

// PluginLogger adapts pluginapi.Log to Logger.
type PluginLogger struct {
	Errorf func(msg string, keyValuePairs ...any)
	Warnf  func(msg string, keyValuePairs ...any)
}

// LogError implements Logger.
func (l PluginLogger) LogError(msg string, keyValuePairs ...any) {
	if l.Errorf != nil {
		l.Errorf(msg, keyValuePairs...)
	}
}

// LogWarn implements Logger.
func (l PluginLogger) LogWarn(msg string, keyValuePairs ...any) {
	if l.Warnf != nil {
		l.Warnf(msg, keyValuePairs...)
	}
}
