// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mmapi_test

import (
	"net/http"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/require"
)

// channelContentReadCase describes a requester's standing on a file's channel.
// Every case grants read_channel, which delegated admin roles (System Manager,
// User Manager, Viewer) hold system-wide; only read_channel_content, or team
// read_public_channel on an open channel with compliance disabled, may grant
// access to channel content.
type channelContentReadCase struct {
	name              string
	channelType       model.ChannelType
	readContent       bool
	teamReadPublic    bool
	complianceEnabled bool
	wantAllowed       bool
}

var channelContentReadCases = []channelContentReadCase{
	{
		name:        "private channel member is allowed",
		channelType: model.ChannelTypePrivate,
		readContent: true,
		wantAllowed: true,
	},
	{
		name:           "private channel non-member delegated admin role is denied",
		channelType:    model.ChannelTypePrivate,
		teamReadPublic: true,
	},
	{
		name:           "group message non-member delegated admin role is denied",
		channelType:    model.ChannelTypeGroup,
		teamReadPublic: true,
	},
	{
		name:           "direct message non-member delegated admin role is denied",
		channelType:    model.ChannelTypeDirect,
		teamReadPublic: true,
	},
	{
		name:           "public channel non-member with team read_public_channel is allowed",
		channelType:    model.ChannelTypeOpen,
		teamReadPublic: true,
		wantAllowed:    true,
	},
	{
		name:        "public channel non-member without team read_public_channel is denied",
		channelType: model.ChannelTypeOpen,
	},
	{
		name:              "public channel non-member is denied when compliance is enabled",
		channelType:       model.ChannelTypeOpen,
		teamReadPublic:    true,
		complianceEnabled: true,
	},
}

// mockChannelContentRead registers permissive expectations for every lookup a
// channel-content read check may reasonably make, answering per tc.
// HasPermissionToTeam and GetChannelMember are registered by name so the
// expectations stay valid whether or not the Client interface exposes them.
func mockChannelContentRead(mm *mocks.MockClient, userID string, channel *model.Channel, tc channelContentReadCase) {
	cfg := &model.Config{}
	cfg.SetDefaults()
	cfg.ComplianceSettings.Enable = model.NewPointer(tc.complianceEnabled)

	mm.EXPECT().GetChannel(channel.Id).Return(channel, nil).Maybe()
	mm.EXPECT().GetConfig().Return(cfg).Maybe()
	mm.EXPECT().HasPermissionToChannel(userID, channel.Id, model.PermissionReadChannel).Return(true).Maybe()
	mm.EXPECT().HasPermissionToChannel(userID, channel.Id, model.PermissionReadChannelContent).Return(tc.readContent).Maybe()
	mm.On("HasPermissionToTeam", userID, channel.TeamId, model.PermissionReadPublicChannel).Return(tc.teamReadPublic).Maybe()
	if tc.readContent {
		mm.On("GetChannelMember", channel.Id, userID).Return(&model.ChannelMember{ChannelId: channel.Id, UserId: userID}, nil).Maybe()
	} else {
		mm.On("GetChannelMember", channel.Id, userID).Return(nil, model.NewAppError("GetChannelMember", "app.channel.get_member.missing.app_error", nil, "", http.StatusNotFound)).Maybe()
	}
}

func TestCheckFileChannelReadRequiresChannelContentPermission(t *testing.T) {
	userID := model.NewId()
	teamID := model.NewId()

	for _, tc := range channelContentReadCases {
		t.Run(tc.name, func(t *testing.T) {
			channel := &model.Channel{Id: model.NewId(), TeamId: teamID, Type: tc.channelType}
			mm := mocks.NewMockClient(t)
			mockChannelContentRead(mm, userID, channel, tc)

			err := mmapi.CheckFileChannelRead(mm, userID, &model.FileInfo{Id: model.NewId(), ChannelId: channel.Id})
			if tc.wantAllowed {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, mmapi.ErrFileChannelForbidden)
		})
	}
}

func TestGetReadableFileInfoRequiresChannelContentPermission(t *testing.T) {
	userID := model.NewId()
	sessionID := model.NewId()
	teamID := model.NewId()

	for _, tc := range channelContentReadCases {
		t.Run(tc.name, func(t *testing.T) {
			channel := &model.Channel{Id: model.NewId(), TeamId: teamID, Type: tc.channelType}
			fileID := model.NewId()
			mm := mocks.NewMockClient(t)
			mm.EXPECT().HasPermissionToFileAction(sessionID, fileID, model.AccessControlPolicyActionDownloadFileAttachment).Return(true)
			mm.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{Id: fileID, ChannelId: channel.Id}, nil)
			mockChannelContentRead(mm, userID, channel, tc)

			info, err := mmapi.GetReadableFileInfo(mm, sessionID, userID, fileID)
			if tc.wantAllowed {
				require.NoError(t, err)
				require.Equal(t, fileID, info.Id)
				return
			}
			require.ErrorIs(t, err, mmapi.ErrFileChannelForbidden)
			require.Nil(t, info)
		})
	}
}
