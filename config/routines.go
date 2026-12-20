// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package config

import "github.com/mattermost/mattermost-plugin-agents/v2/routines"

// RoutineSettings is the plugin config block for Routines limits.
// Mirrors Recaps AIRecapSettings.DefaultLimits shape.
type RoutineSettings = routines.Settings

// RoutineLimitSettings is the nested DefaultLimits block.
type RoutineLimitSettings = routines.LimitSettings
