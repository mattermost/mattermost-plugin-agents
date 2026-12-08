// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"sync/atomic"

	"github.com/mattermost/mattermost-plugin-agents/v2/config"
)

// registerGenerativeUISwitchListener calls publish when the server-wide
// generative UI switch changes. /ai_bots carries the switch and each bot's
// effective setting, so clients must refetch it. Local saves and HA peer
// reloads both go through config.Container.Update, so every node publishes to
// its own clients.
func registerGenerativeUISwitchListener(cfg *config.Container, publish func()) {
	var enabled atomic.Bool
	enabled.Store(cfg.EnableGenerativeUI())
	cfg.RegisterUpdateListener(func() {
		now := cfg.EnableGenerativeUI()
		if enabled.Swap(now) != now {
			publish()
		}
	})
}
