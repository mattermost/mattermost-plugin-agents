// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"context"
	"errors"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/autoreply"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeAutoReplyBackend struct {
	getFn func(ctx context.Context, userID, channelID string) (*autoreply.Setting, error)
	setFn func(ctx context.Context, userID, channelID string, mode autoreply.Mode, botID, instructions string) (*autoreply.Setting, error)
}

func (f *fakeAutoReplyBackend) GetForUser(ctx context.Context, userID, channelID string) (*autoreply.Setting, error) {
	return f.getFn(ctx, userID, channelID)
}

func (f *fakeAutoReplyBackend) SetForUser(ctx context.Context, userID, channelID string, mode autoreply.Mode, botID, instructions string) (*autoreply.Setting, error) {
	return f.setFn(ctx, userID, channelID, mode, botID, instructions)
}

func TestAutoReplyTools(t *testing.T) {
	channelID := model.NewId()
	botID := model.NewId()
	userID := model.NewId()

	t.Run("get_channel_autoreply", func(t *testing.T) {
		tests := []struct {
			name        string
			args        GetChannelAutoReplyArgs
			service     AutoReplyBackend
			wantErr     string
			wantContain []string
		}{
			{
				name:    "invalid channel_id",
				args:    GetChannelAutoReplyArgs{ChannelID: "short"},
				wantErr: "channel_id must be a valid ID",
			},
			{
				name:    "service unavailable",
				args:    GetChannelAutoReplyArgs{ChannelID: channelID},
				wantErr: "not available",
			},
			{
				name: "nil setting formats as off",
				args: GetChannelAutoReplyArgs{ChannelID: channelID},
				service: &fakeAutoReplyBackend{
					getFn: func(_ context.Context, gotUser, gotChan string) (*autoreply.Setting, error) {
						assert.Equal(t, userID, gotUser)
						assert.Equal(t, channelID, gotChan)
						return nil, nil
					},
				},
				wantContain: []string{"Mode: off", channelID},
			},
			{
				name: "active ambient setting",
				args: GetChannelAutoReplyArgs{ChannelID: channelID},
				service: &fakeAutoReplyBackend{
					getFn: func(_ context.Context, _, _ string) (*autoreply.Setting, error) {
						return &autoreply.Setting{
							ChannelID:    channelID,
							BotID:        botID,
							Mode:         autoreply.ModeAmbient,
							Instructions: "Answer support questions.",
						}, nil
					},
				},
				wantContain: []string{"Mode: ambient", botID, "Answer support questions."},
			},
			{
				name: "service error propagates",
				args: GetChannelAutoReplyArgs{ChannelID: channelID},
				service: &fakeAutoReplyBackend{
					getFn: func(_ context.Context, _, _ string) (*autoreply.Setting, error) {
						return nil, errors.New("forbidden")
					},
				},
				wantErr: "forbidden",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				p := newTestProvider(t, "http://example.test")
				p.pluginBackends.AutoReply = tt.service
				out, err := p.toolGetChannelAutoReply(&MCPToolContext{Ctx: context.Background(), UserID: userID}, tt.args)
				if tt.wantErr != "" {
					require.Error(t, err)
					assert.Contains(t, err.Error(), tt.wantErr)
					return
				}
				require.NoError(t, err)
				for _, want := range tt.wantContain {
					assert.Contains(t, out, want)
				}
			})
		}
	})

	t.Run("set_channel_autoreply", func(t *testing.T) {
		tests := []struct {
			name        string
			args        SetChannelAutoReplyArgs
			service     AutoReplyBackend
			wantErr     string
			wantContain []string
		}{
			{
				name:    "invalid channel_id",
				args:    SetChannelAutoReplyArgs{ChannelID: "bad", Mode: "off"},
				wantErr: "channel_id must be a valid ID",
			},
			{
				name:    "invalid mode",
				args:    SetChannelAutoReplyArgs{ChannelID: channelID, Mode: "always"},
				wantErr: "invalid mode",
			},
			{
				name:    "missing bot_id when enabling",
				args:    SetChannelAutoReplyArgs{ChannelID: channelID, Mode: "threads"},
				wantErr: "bot_id must be a valid ID",
			},
			{
				name: "disabling allows empty bot_id",
				args: SetChannelAutoReplyArgs{ChannelID: channelID, Mode: "off"},
				service: &fakeAutoReplyBackend{
					setFn: func(_ context.Context, gotUser, gotChan string, mode autoreply.Mode, gotBot, _ string) (*autoreply.Setting, error) {
						assert.Equal(t, userID, gotUser)
						assert.Equal(t, channelID, gotChan)
						assert.Equal(t, autoreply.ModeOff, mode)
						assert.Empty(t, gotBot)
						return &autoreply.Setting{ChannelID: channelID, Mode: autoreply.ModeOff}, nil
					},
				},
				wantContain: []string{"Mode: off"},
			},
			{
				name: "enabling ambient mode forwards instructions",
				args: SetChannelAutoReplyArgs{
					ChannelID:    channelID,
					Mode:         "ambient_threads",
					BotID:        botID,
					Instructions: "Only triage bugs.",
				},
				service: &fakeAutoReplyBackend{
					setFn: func(_ context.Context, _, _ string, mode autoreply.Mode, gotBot, instr string) (*autoreply.Setting, error) {
						assert.Equal(t, autoreply.ModeAmbientThreads, mode)
						assert.Equal(t, botID, gotBot)
						assert.Equal(t, "Only triage bugs.", instr)
						return &autoreply.Setting{ChannelID: channelID, BotID: botID, Mode: mode, Instructions: instr}, nil
					},
				},
				wantContain: []string{"Mode: ambient_threads", botID, "Only triage bugs."},
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				p := newTestProvider(t, "http://example.test")
				p.pluginBackends.AutoReply = tt.service
				out, err := p.toolSetChannelAutoReply(&MCPToolContext{Ctx: context.Background(), UserID: userID}, tt.args)
				if tt.wantErr != "" {
					require.Error(t, err)
					assert.Contains(t, err.Error(), tt.wantErr)
					return
				}
				require.NoError(t, err)
				for _, want := range tt.wantContain {
					assert.Contains(t, out, want)
				}
			})
		}
	})
}
