// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines

import (
	"fmt"

	"github.com/mattermost/mattermost/server/public/model"
)

// Default limit values mirroring Recaps AIRecapSettings.DefaultLimits, plus
// max concurrent fires cluster-wide (new vs Recaps).
const (
	DefaultMaxFiresPerDay       = 10
	DefaultMaxScheduledPerAgent = 5
	DefaultMinIntervalMinutes   = 60
	DefaultMaxConcurrentFires   = 10
)

// LimitSettings mirrors Recaps RecapLimitSettings for Routines.
// Pointer ints: nil uses default on resolve; -1 = unlimited.
type LimitSettings struct {
	MaxFiresPerDay       *int `json:"maxFiresPerDay"`
	MaxScheduledPerAgent *int `json:"maxScheduledPerAgent"`
	MinIntervalMinutes   *int `json:"minIntervalMinutes"`
	MaxConcurrentFires   *int `json:"maxConcurrentFires"`
}

// Settings is the admin-tunable Routines block on plugin Config.
type Settings struct {
	DefaultLimits *LimitSettings `json:"defaultLimits,omitempty"`

	EnforceFiresPerDay       *bool `json:"enforceFiresPerDay,omitempty"`
	EnforceScheduledPerAgent *bool `json:"enforceScheduledPerAgent,omitempty"`
	EnforceMinInterval       *bool `json:"enforceMinInterval,omitempty"`
	EnforceMaxConcurrent     *bool `json:"enforceMaxConcurrent,omitempty"`
}

// SetDefaults fills missing limit pointers with Recaps-parity defaults.
func (s *LimitSettings) SetDefaults() {
	if s.MaxFiresPerDay == nil {
		s.MaxFiresPerDay = model.NewPointer(DefaultMaxFiresPerDay)
	}
	if s.MaxScheduledPerAgent == nil {
		s.MaxScheduledPerAgent = model.NewPointer(DefaultMaxScheduledPerAgent)
	}
	if s.MinIntervalMinutes == nil {
		s.MinIntervalMinutes = model.NewPointer(DefaultMinIntervalMinutes)
	}
	if s.MaxConcurrentFires == nil {
		s.MaxConcurrentFires = model.NewPointer(DefaultMaxConcurrentFires)
	}
}

// SetDefaults ensures DefaultLimits and enforce toggles exist.
func (s *Settings) SetDefaults() {
	if s.DefaultLimits == nil {
		s.DefaultLimits = &LimitSettings{}
	}
	s.DefaultLimits.SetDefaults()
	if s.EnforceFiresPerDay == nil {
		s.EnforceFiresPerDay = model.NewPointer(true)
	}
	if s.EnforceScheduledPerAgent == nil {
		s.EnforceScheduledPerAgent = model.NewPointer(true)
	}
	if s.EnforceMinInterval == nil {
		s.EnforceMinInterval = model.NewPointer(true)
	}
	if s.EnforceMaxConcurrent == nil {
		s.EnforceMaxConcurrent = model.NewPointer(true)
	}
}

func (s *LimitSettings) isValid() error {
	check := func(name string, v *int, allowZero bool) error {
		if v == nil {
			return nil
		}
		if *v == -1 {
			return nil
		}
		minVal := 1
		if allowZero {
			minVal = 0
		}
		if *v < minVal {
			return fmt.Errorf("%w: %s must be >= %d or -1", ErrValidation, name, minVal)
		}
		return nil
	}
	if err := check("maxFiresPerDay", s.MaxFiresPerDay, false); err != nil {
		return err
	}
	if err := check("maxScheduledPerAgent", s.MaxScheduledPerAgent, false); err != nil {
		return err
	}
	if err := check("minIntervalMinutes", s.MinIntervalMinutes, true); err != nil {
		return err
	}
	return check("maxConcurrentFires", s.MaxConcurrentFires, false)
}

// Validate checks RoutineSettings when present.
func (s *Settings) Validate() error {
	if s == nil || s.DefaultLimits == nil {
		return nil
	}
	return s.DefaultLimits.isValid()
}

func boolOr(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

func intOr(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

// ResolvedLimits is the effective limits after defaults.
type ResolvedLimits struct {
	MaxFiresPerDay       int
	MaxScheduledPerAgent int
	MinIntervalMinutes   int
	MaxConcurrentFires   int
	EnforceFiresPerDay   bool
	EnforceScheduled     bool
	EnforceMinInterval   bool
	EnforceMaxConcurrent bool
}

// Resolve returns effective limits from settings (nil-safe).
func ResolveLimits(s *Settings) ResolvedLimits {
	cfg := Settings{}
	if s != nil {
		cfg = *s
		if s.DefaultLimits != nil {
			copied := *s.DefaultLimits
			cfg.DefaultLimits = &copied
		}
	}
	cfg.SetDefaults()
	return ResolvedLimits{
		MaxFiresPerDay:       intOr(cfg.DefaultLimits.MaxFiresPerDay, DefaultMaxFiresPerDay),
		MaxScheduledPerAgent: intOr(cfg.DefaultLimits.MaxScheduledPerAgent, DefaultMaxScheduledPerAgent),
		MinIntervalMinutes:   intOr(cfg.DefaultLimits.MinIntervalMinutes, DefaultMinIntervalMinutes),
		MaxConcurrentFires:   intOr(cfg.DefaultLimits.MaxConcurrentFires, DefaultMaxConcurrentFires),
		EnforceFiresPerDay:   boolOr(cfg.EnforceFiresPerDay, true),
		EnforceScheduled:     boolOr(cfg.EnforceScheduledPerAgent, true),
		EnforceMinInterval:   boolOr(cfg.EnforceMinInterval, true),
		EnforceMaxConcurrent: boolOr(cfg.EnforceMaxConcurrent, true),
	}
}

// IsUnlimited reports whether limit is -1.
func IsUnlimited(limit int) bool {
	return limit == -1
}
