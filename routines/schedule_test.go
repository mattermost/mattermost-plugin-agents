// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines

import (
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestComputeNextRunAt(t *testing.T) {
	tests := []struct {
		name      string
		days      int
		timeOfDay string
		timezone  string
		from      string
		wantLocal string
	}{
		{
			name:      "same day later",
			days:      EveryDay,
			timeOfDay: "15:00",
			timezone:  "UTC",
			from:      "2026-03-18T10:00:00Z",
			wantLocal: "2026-03-18T15:00:00Z",
		},
		{
			name:      "same day later after earlier fire",
			days:      EveryDay,
			timeOfDay: "14:56",
			timezone:  "UTC",
			from:      "2026-03-18T14:15:00Z",
			wantLocal: "2026-03-18T14:56:00Z",
		},
		{
			name:      "tomorrow when time passed",
			days:      EveryDay,
			timeOfDay: "09:00",
			timezone:  "UTC",
			from:      "2026-03-18T10:00:00Z",
			wantLocal: "2026-03-19T09:00:00Z",
		},
		{
			name:      "tomorrow at exact scheduled time",
			days:      EveryDay,
			timeOfDay: "14:15",
			timezone:  "UTC",
			from:      "2026-03-18T14:15:00Z",
			wantLocal: "2026-03-19T14:15:00Z",
		},
		{
			name:      "next weekday",
			days:      Weekdays,
			timeOfDay: "09:00",
			timezone:  "UTC",
			from:      "2026-03-20T10:00:00Z", // Friday
			wantLocal: "2026-03-23T09:00:00Z", // Monday
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			from, err := time.Parse(time.RFC3339, tc.from)
			require.NoError(t, err)
			want, err := time.Parse(time.RFC3339, tc.wantLocal)
			require.NoError(t, err)

			r := Routine{DaysOfWeek: tc.days, TimeOfDay: tc.timeOfDay, Timezone: tc.timezone}
			got, err := r.ComputeNextRunAt(from)
			require.NoError(t, err)
			assert.Equal(t, want.UnixMilli(), got)
		})
	}
}

func TestRoutineValidateDM(t *testing.T) {
	r := Routine{
		Title:          "Morning brief",
		Prompt:         "Summarize unreads",
		AgentID:        model.NewId(),
		OwnerUserID:    model.NewId(),
		DaysOfWeek:     Weekdays,
		TimeOfDay:      "09:00",
		Timezone:       "America/Toronto",
		DeliveryMode:   DeliveryModeDM,
		DeliveryUserID: model.NewId(),
		SkillIDs:       []string{},
	}
	require.NoError(t, r.Validate())

	r.DeliveryMode = DeliveryChannel
	require.ErrorIs(t, r.Validate(), ErrValidation)

	r.DeliveryMode = DeliveryModeDM
	r.DeliveryUserID = ""
	require.ErrorIs(t, r.Validate(), ErrValidation)
}

func TestRoutineValidatePadsTimeOfDay(t *testing.T) {
	r := Routine{
		Title:          "Brief",
		Prompt:         "Go",
		AgentID:        model.NewId(),
		OwnerUserID:    model.NewId(),
		DaysOfWeek:     Weekdays,
		TimeOfDay:      "9:05",
		Timezone:       " America/Toronto ",
		DeliveryMode:   DeliveryModeDM,
		DeliveryUserID: model.NewId(),
	}
	require.NoError(t, r.Validate())
	assert.Equal(t, "09:05", r.TimeOfDay)
	assert.Equal(t, "America/Toronto", r.Timezone)

	r.TimeOfDay = "9:00 AM"
	require.ErrorIs(t, r.Validate(), ErrValidation)
}

func TestResolveLimitsDefaults(t *testing.T) {
	got := ResolveLimits(nil)
	assert.Equal(t, DefaultMaxFiresPerDay, got.MaxFiresPerDay)
	assert.Equal(t, DefaultMaxScheduledPerAgent, got.MaxScheduledPerAgent)
	assert.Equal(t, DefaultMinIntervalMinutes, got.MinIntervalMinutes)
	assert.Equal(t, DefaultMaxConcurrentFires, got.MaxConcurrentFires)
	assert.True(t, got.EnforceFiresPerDay)
	assert.True(t, got.EnforceMaxConcurrent)
}

func TestFireJobKey(t *testing.T) {
	assert.Equal(t, "routine_fire_abc_123", FireJobKey("abc", 123))
}
