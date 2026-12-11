// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mmapi_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type channelContentAccessCase struct {
	name           string
	channel        *model.Channel
	readContent    bool
	teamReadPublic bool
	nilConfig      bool
	compliance     *bool
	wantAllowed    bool
}

func channelContentAccessCases(teamID string) []channelContentAccessCase {
	return []channelContentAccessCase{
		{
			name:        "private channel member is allowed",
			channel:     &model.Channel{Id: model.NewId(), TeamId: teamID, Type: model.ChannelTypePrivate},
			readContent: true,
			wantAllowed: true,
		},
		{
			name:           "private channel non-member delegated admin role is denied",
			channel:        &model.Channel{Id: model.NewId(), TeamId: teamID, Type: model.ChannelTypePrivate},
			teamReadPublic: true,
		},
		{
			name:           "group message non-member delegated admin role is denied",
			channel:        &model.Channel{Id: model.NewId(), Type: model.ChannelTypeGroup},
			teamReadPublic: true,
		},
		{
			name:           "direct message non-member delegated admin role is denied",
			channel:        &model.Channel{Id: model.NewId(), Type: model.ChannelTypeDirect},
			teamReadPublic: true,
		},
		{
			name:           "public channel non-member with team read_public_channel is allowed",
			channel:        &model.Channel{Id: model.NewId(), TeamId: teamID, Type: model.ChannelTypeOpen},
			teamReadPublic: true,
			compliance:     model.NewPointer(false),
			wantAllowed:    true,
		},
		{
			name:           "public channel non-member is allowed when RPC drops false compliance pointer",
			channel:        &model.Channel{Id: model.NewId(), TeamId: teamID, Type: model.ChannelTypeOpen},
			teamReadPublic: true,
			compliance:     nil,
			wantAllowed:    true,
		},
		{
			name:       "public channel non-member without team read_public_channel is denied",
			channel:    &model.Channel{Id: model.NewId(), TeamId: teamID, Type: model.ChannelTypeOpen},
			compliance: model.NewPointer(false),
		},
		{
			name:           "public channel non-member is denied when compliance is enabled",
			channel:        &model.Channel{Id: model.NewId(), TeamId: teamID, Type: model.ChannelTypeOpen},
			teamReadPublic: true,
			compliance:     model.NewPointer(true),
		},
		{
			name:           "public channel non-member fails closed when config is nil",
			channel:        &model.Channel{Id: model.NewId(), TeamId: teamID, Type: model.ChannelTypeOpen},
			teamReadPublic: true,
			nilConfig:      true,
		},
		{
			name:           "public channel with empty team ID fails closed without team check",
			channel:        &model.Channel{Id: model.NewId(), Type: model.ChannelTypeOpen},
			teamReadPublic: true,
			compliance:     model.NewPointer(false),
		},
	}
}

func mockAccessCase(mm *mocks.MockClient, userID string, tc channelContentAccessCase) {
	mm.EXPECT().HasPermissionToChannel(userID, tc.channel.Id, model.PermissionReadChannel).Return(true).Maybe()
	mm.EXPECT().HasPermissionToChannel(userID, tc.channel.Id, model.PermissionReadChannelContent).Return(tc.readContent)
	if !tc.readContent && tc.channel.Type == model.ChannelTypeOpen && tc.channel.TeamId != "" {
		if tc.nilConfig {
			mm.EXPECT().GetConfig().Return(nil)
		} else {
			mm.EXPECT().GetConfig().Return(&model.Config{
				ComplianceSettings: model.ComplianceSettings{Enable: tc.compliance},
			})
			if !model.SafeDereference(tc.compliance) {
				mm.EXPECT().HasPermissionToTeam(userID, tc.channel.TeamId, model.PermissionReadPublicChannel).Return(tc.teamReadPublic)
			}
		}
	}
}

func TestCanReadChannelContent(t *testing.T) {
	userID := model.NewId()
	teamID := model.NewId()

	for _, tc := range channelContentAccessCases(teamID) {
		t.Run(tc.name, func(t *testing.T) {
			mm := mocks.NewMockClient(t)
			mockAccessCase(mm, userID, tc)
			assert.Equal(t, tc.wantAllowed, mmapi.CanReadChannelContent(mm, userID, tc.channel))
		})
	}

	t.Run("invalid inputs fail closed", func(t *testing.T) {
		ch := &model.Channel{Id: model.NewId(), TeamId: teamID, Type: model.ChannelTypeOpen}
		mm := mocks.NewMockClient(t)
		assert.False(t, mmapi.CanReadChannelContent(nil, userID, ch))
		assert.False(t, mmapi.CanReadChannelContent(mm, "", ch))
		assert.False(t, mmapi.CanReadChannelContent(mm, userID, nil))
		assert.False(t, mmapi.CanReadChannelContent(mm, userID, &model.Channel{Type: model.ChannelTypeOpen}))
	})
}

func TestCanReadChannelContentByID(t *testing.T) {
	userID := model.NewId()
	teamID := model.NewId()

	for _, tc := range channelContentAccessCases(teamID) {
		t.Run(tc.name, func(t *testing.T) {
			mm := mocks.NewMockClient(t)
			mockAccessCase(mm, userID, tc)
			if !tc.readContent {
				mm.EXPECT().GetChannel(tc.channel.Id).Return(tc.channel, nil)
			}

			allowed, err := mmapi.CanReadChannelContentByID(mm, userID, tc.channel.Id)
			require.NoError(t, err)
			assert.Equal(t, tc.wantAllowed, allowed)
		})
	}

	t.Run("lookup errors and invalid inputs", func(t *testing.T) {
		dbErr := errors.New("db unavailable")
		tests := []struct {
			name    string
			nilMM   bool
			userID  string
			chanID  string
			getErr  error
			wantErr error
		}{
			{name: "nil client fails closed", nilMM: true, userID: userID, chanID: model.NewId()},
			{name: "empty user ID fails closed", chanID: model.NewId()},
			{name: "empty channel ID fails closed", userID: userID},
			{name: "pluginapi.ErrNotFound denies without error", userID: userID, chanID: model.NewId(), getErr: pluginapi.ErrNotFound},
			{name: "404 AppError denies without error", userID: userID, chanID: model.NewId(), getErr: model.NewAppError("GetChannel", "not_found", nil, "", http.StatusNotFound)},
			{name: "transient GetChannel error is propagated", userID: userID, chanID: model.NewId(), getErr: dbErr, wantErr: dbErr},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				var client mmapi.Client
				if !tt.nilMM {
					mm := mocks.NewMockClient(t)
					if tt.userID != "" && tt.chanID != "" {
						mm.EXPECT().HasPermissionToChannel(tt.userID, tt.chanID, model.PermissionReadChannelContent).Return(false)
						mm.EXPECT().GetChannel(tt.chanID).Return(nil, tt.getErr)
					}
					client = mm
				}

				allowed, err := mmapi.CanReadChannelContentByID(client, tt.userID, tt.chanID)
				assert.False(t, allowed)
				if tt.wantErr != nil {
					require.ErrorIs(t, err, tt.wantErr)
					return
				}
				require.NoError(t, err)
			})
		}
	})
}
