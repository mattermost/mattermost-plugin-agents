// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines

import (
	"time"

	"github.com/mattermost/mattermost/server/public/pluginapi/cluster"
)

// JobOnceScheduler adapts cluster.JobOnceScheduler to Scheduler.
type JobOnceScheduler struct {
	Inner *cluster.JobOnceScheduler
}

// ScheduleOnce schedules a one-shot job.
func (s *JobOnceScheduler) ScheduleOnce(key string, runAt time.Time, props any) error {
	if s == nil || s.Inner == nil {
		return nil
	}
	_, err := s.Inner.ScheduleOnce(key, runAt, props)
	return err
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
