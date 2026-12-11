// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mmapi

import (
	"fmt"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

// ChannelPermissionChecker is what CanReadChannelContent needs to decide.
type ChannelPermissionChecker interface {
	HasPermissionToChannel(userID, channelID string, permission *model.Permission) bool
	HasPermissionToTeam(userID, teamID string, permission *model.Permission) bool
	GetConfig() *model.Config
}

// ChannelContentAccess adds the channel lookup CanReadChannelContentByID
// needs. Client satisfies it; PluginChannelContentAccess adapts a
// *pluginapi.Client.
type ChannelContentAccess interface {
	ChannelPermissionChecker
	GetChannel(channelID string) (*model.Channel, error)
}

// CanReadChannelContent reports whether userID may read channel's posts and
// files, mirroring the server's HasPermissionToReadChannelRBACOnly.
// read_channel is not enough: delegated admin roles hold it system-wide
// without being members, and the server does not let them read content.
func CanReadChannelContent(perms ChannelPermissionChecker, userID string, channel *model.Channel) bool {
	if userID == "" || channel == nil || channel.Id == "" {
		return false
	}
	if perms.HasPermissionToChannel(userID, channel.Id, model.PermissionReadChannelContent) {
		return true
	}
	return canReadOpenChannelContent(perms, userID, channel)
}

// CanReadChannelContentByID is CanReadChannelContent for a channel ID. The
// channel is looked up only when channel-level permission does not already
// grant access; a missing channel denies, and any other lookup error is
// returned with a denial.
func CanReadChannelContentByID(access ChannelContentAccess, userID, channelID string) (bool, error) {
	if userID == "" || channelID == "" {
		return false, nil
	}
	if access.HasPermissionToChannel(userID, channelID, model.PermissionReadChannelContent) {
		return true, nil
	}
	channel, err := access.GetChannel(channelID)
	if IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to get channel %s: %w", channelID, err)
	}
	return canReadOpenChannelContent(access, userID, channel), nil
}

// canReadOpenChannelContent is the server's fallback for non-members: team
// members may read public channels unless compliance mode is on. A config the
// plugin cannot read denies.
func canReadOpenChannelContent(perms ChannelPermissionChecker, userID string, channel *model.Channel) bool {
	if channel == nil || channel.Type != model.ChannelTypeOpen {
		return false
	}
	cfg := perms.GetConfig()
	if cfg == nil || model.SafeDereference(cfg.ComplianceSettings.Enable) {
		return false
	}
	return perms.HasPermissionToTeam(userID, channel.TeamId, model.PermissionReadPublicChannel)
}

// PluginChannelContentAccess adapts a *pluginapi.Client to ChannelContentAccess.
func PluginChannelContentAccess(client *pluginapi.Client) ChannelContentAccess {
	return pluginChannelContentAccess{client: client}
}

type pluginChannelContentAccess struct {
	client *pluginapi.Client
}

func (p pluginChannelContentAccess) HasPermissionToChannel(userID, channelID string, permission *model.Permission) bool {
	return p.client.User.HasPermissionToChannel(userID, channelID, permission)
}

func (p pluginChannelContentAccess) HasPermissionToTeam(userID, teamID string, permission *model.Permission) bool {
	return p.client.User.HasPermissionToTeam(userID, teamID, permission)
}

func (p pluginChannelContentAccess) GetConfig() *model.Config {
	return p.client.Configuration.GetConfig()
}

func (p pluginChannelContentAccess) GetChannel(channelID string) (*model.Channel, error) {
	return p.client.Channel.Get(channelID)
}
