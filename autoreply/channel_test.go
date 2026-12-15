// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package autoreply

import (
	"context"
	"errors"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type memoryChannelStore struct {
	items map[string]*Setting
}

func (m *memoryChannelStore) Get(channelID string) (*Setting, error) {
	return m.items[channelID], nil
}

func (m *memoryChannelStore) Set(s Setting) (*Setting, error) {
	cp := s
	m.items[s.ChannelID] = &cp
	return &cp, nil
}

func (m *memoryChannelStore) Delete(channelID string) error {
	delete(m.items, channelID)
	return nil
}

func TestChannelsGetAndSetPermissionBeforeExistence(t *testing.T) {
	userID := model.NewId()
	channelID := model.NewId()

	tests := []struct {
		name      string
		canRead   bool
		getErr    *model.AppError
		wantErrIs error
	}{
		{
			name:      "no read permission on private channel returns forbidden",
			canRead:   false,
			wantErrIs: ErrForbidden,
		},
		{
			name:      "not found when user has permission returns ErrChannelNotFound",
			canRead:   true,
			getErr:    model.NewAppError("GetChannel", "app.channel.get.existing.app_error", nil, "", 404),
			wantErrIs: ErrChannelNotFound,
		},
		{
			name:    "500 channel lookup error propagates without becoming ErrChannelNotFound",
			canRead: true,
			getErr:  model.NewAppError("GetChannel", "store.err", nil, "", 500),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI := &plugintest.API{}
			mockAPI.On("HasPermissionToChannel", userID, channelID, model.PermissionReadChannelContent).Return(tc.canRead)
			if tc.canRead {
				mockAPI.On("GetChannel", channelID).Return(nil, tc.getErr)
			} else {
				mockAPI.On("GetChannel", channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypePrivate}, nil)
			}
			pluginAPI := pluginapi.NewClient(mockAPI, nil)
			ch := NewChannels(&memoryChannelStore{items: map[string]*Setting{}}, pluginAPI, nil, nil, nil)

			_, getErr := ch.GetForUser(context.Background(), userID, channelID)
			require.Error(t, getErr)
			if tc.wantErrIs != nil {
				assert.ErrorIs(t, getErr, tc.wantErrIs)
			} else {
				assert.NotErrorIs(t, getErr, ErrChannelNotFound)
			}

			_, setErr := ch.SetForUser(context.Background(), userID, channelID, ModeOff, "", "")
			require.Error(t, setErr)
			if tc.wantErrIs != nil {
				assert.ErrorIs(t, setErr, tc.wantErrIs)
			} else {
				assert.NotErrorIs(t, setErr, ErrChannelNotFound)
				assert.False(t, errors.Is(setErr, ErrForbidden))
			}

			mockAPI.AssertExpectations(t)
		})
	}
}
