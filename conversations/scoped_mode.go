// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/llmcontext"
	"github.com/mattermost/mattermost/server/public/model"
)

// ScopedChannelMode decides, for turns and LLM Bridge calls alike, how bot's
// scoped channel mode serves requesterID in channel. applies is false when the
// agent's mode is off or cannot apply to channel (DMs and group messages run
// unscoped); active is whether it takes effect now. While it is active, a
// requester who cannot read the team's public channels is refused with
// llmcontext.ErrScopedRequesterCannotReadTeamChannels, since the scoped
// session reads them, and so is everyone when that cannot be checked. An empty
// requesterID, a bridge call on no user's behalf, is not checked.
//
// Where the mode applies but is not active, callers differ on purpose: a turn
// asks the requester before its tools run, while the bridge, which cannot
// ask, refuses tool requests. The multiplayer-channels license is not part of
// this decision: turns require it for every channel turn, and the bridge
// deliberately does not, because its callers are internal plugins that
// enforce their own licensing.
func ScopedChannelMode(builder *llmcontext.Builder, bot *bots.Bot, requesterID string, channel *model.Channel) (applies, active bool, err error) {
	if !llmcontext.ScopedChannelModeConfigured(bot) || !llmcontext.ScopedChannelModeAppliesTo(channel) {
		return false, false, nil
	}
	if builder == nil {
		return true, false, llmcontext.ErrScopedRequesterCannotReadTeamChannels
	}
	active = builder.ScopedChannelModeActive(bot, channel)
	if active && requesterID != "" && !builder.RequesterCanUseScopedChannelMode(requesterID, channel) {
		return true, true, llmcontext.ErrScopedRequesterCannotReadTeamChannels
	}
	return true, active, nil
}
