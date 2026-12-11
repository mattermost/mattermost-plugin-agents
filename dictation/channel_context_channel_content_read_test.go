// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package dictation

import (
	"net/http"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

// TestPluginChannelDirectoryRequiresChannelContentPermission pins that the
// plugin channel directory reads a channel's people and posts only for a
// requester who may read its content. Every case grants read_channel, which
// delegated admin roles hold system-wide without membership.
func TestPluginChannelDirectoryRequiresChannelContentPermission(t *testing.T) {
	tests := []struct {
		name              string
		channelType       model.ChannelType
		readContent       bool
		teamReadPublic    bool
		complianceEnabled bool
		wantAllowed       bool
	}{
		{name: "private channel member is allowed", channelType: model.ChannelTypePrivate, readContent: true, wantAllowed: true},
		{name: "private channel non-member delegated admin role is denied", channelType: model.ChannelTypePrivate, teamReadPublic: true},
		{name: "group message non-member delegated admin role is denied", channelType: model.ChannelTypeGroup, teamReadPublic: true},
		{name: "public channel non-member with team read_public_channel is allowed", channelType: model.ChannelTypeOpen, teamReadPublic: true, wantAllowed: true},
		{name: "public channel non-member without team read_public_channel is denied", channelType: model.ChannelTypeOpen},
		{name: "public channel non-member is denied when compliance is enabled", channelType: model.ChannelTypeOpen, teamReadPublic: true, complianceEnabled: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channel := &model.Channel{Id: model.NewId(), TeamId: model.NewId(), Type: tt.channelType}
			cfg := &model.Config{}
			cfg.SetDefaults()
			cfg.ComplianceSettings.Enable = model.NewPointer(tt.complianceEnabled)

			api := &plugintest.API{}
			defer api.AssertExpectations(t)
			api.On("GetConfig").Return(cfg).Maybe()
			api.On("GetChannel", channel.Id).Return(channel, nil).Maybe()
			api.On("HasPermissionToChannel", testUserID, channel.Id, model.PermissionReadChannel).Return(true).Maybe()
			api.On("HasPermissionToChannel", testUserID, channel.Id, model.PermissionReadChannelContent).Return(tt.readContent).Maybe()
			api.On("HasPermissionToTeam", testUserID, channel.TeamId, model.PermissionReadPublicChannel).Return(tt.teamReadPublic).Maybe()
			if tt.readContent {
				api.On("GetChannelMember", channel.Id, testUserID).Return(&model.ChannelMember{ChannelId: channel.Id, UserId: testUserID}, nil).Maybe()
			} else {
				api.On("GetChannelMember", channel.Id, testUserID).Return(nil, model.NewAppError("GetChannelMember", "app.channel.get_member.missing.app_error", nil, "", http.StatusNotFound)).Maybe()
			}
			api.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()

			d := NewPluginChannelDirectory(pluginapi.NewClient(api, nil))
			assert.Equal(t, tt.wantAllowed, d.CanReadChannel(testUserID, channel.Id))
		})
	}
}
