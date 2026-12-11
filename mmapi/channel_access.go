// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mmapi

import (
	"fmt"

	"github.com/mattermost/mattermost/server/public/model"
)

// CanReadChannelContent reports whether userID may read channel's posts and
// files, mirroring the server's HasPermissionToReadChannelRBACOnly.
// read_channel is not enough: delegated admin roles hold it system-wide
// without being members, and the server does not let them read content.
func CanReadChannelContent(mm Client, userID string, channel *model.Channel) bool {
	if mm == nil || userID == "" || channel == nil || channel.Id == "" {
		return false
	}
	if mm.HasPermissionToChannel(userID, channel.Id, model.PermissionReadChannelContent) {
		return true
	}
	return canReadOpenChannelContent(mm, userID, channel)
}

// CanReadChannelContentByID is CanReadChannelContent for a channel ID. The
// channel is looked up only when channel-level permission does not already
// grant access; a missing channel denies, and any other lookup error is
// returned with a denial.
func CanReadChannelContentByID(mm Client, userID, channelID string) (bool, error) {
	if mm == nil || userID == "" || channelID == "" {
		return false, nil
	}
	if mm.HasPermissionToChannel(userID, channelID, model.PermissionReadChannelContent) {
		return true, nil
	}
	channel, err := mm.GetChannel(channelID)
	if IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to get channel %s: %w", channelID, err)
	}
	return canReadOpenChannelContent(mm, userID, channel), nil
}

// canReadOpenChannelContent is the server's fallback for non-members: team
// members may read public channels unless compliance mode is on. A config the
// plugin cannot read denies.
func canReadOpenChannelContent(mm Client, userID string, channel *model.Channel) bool {
	if channel == nil || channel.Type != model.ChannelTypeOpen || channel.TeamId == "" {
		return false
	}
	cfg := mm.GetConfig()
	if cfg == nil || model.SafeDereference(cfg.ComplianceSettings.Enable) {
		return false
	}
	return mm.HasPermissionToTeam(userID, channel.TeamId, model.PermissionReadPublicChannel)
}
