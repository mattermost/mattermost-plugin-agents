// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package autoreply

import (
	"context"
	"errors"
	"fmt"

	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

// WebsocketEventChannelAutoReplyUpdated is published to channel members when
// a channel's auto-reply configuration changes.
const WebsocketEventChannelAutoReplyUpdated = "channel_autoreply_updated"

var (
	ErrChannelNotFound    = errors.New("channel not found")
	ErrForbidden          = errors.New("forbidden")
	ErrUnsupportedChannel = errors.New("auto-reply cannot be configured for direct or group message channels")
	ErrAmbientDisabled    = errors.New("ambient auto-reply is disabled by the system admin")
)

// ChannelStore is the persistence contract used by Channels. *Service
// implements it directly.
type ChannelStore interface {
	Get(channelID string) (*Setting, error)
	Set(setting Setting) (*Setting, error)
	Delete(channelID string) error
}

// Channels owns user-authorized reading and updating of per-channel auto-reply
// settings, shared by REST handlers and in-process MCP tools.
type Channels struct {
	store          ChannelStore
	pluginAPI      *pluginapi.Client
	mmClient       mmapi.Client
	licenseChecker *enterprise.LicenseChecker
	enableAmbient  func() bool
}

// NewChannels constructs a Channels manager.
func NewChannels(store ChannelStore, pluginAPI *pluginapi.Client, mmClient mmapi.Client, licenseChecker *enterprise.LicenseChecker, enableAmbient func() bool) *Channels {
	return &Channels{
		store:          store,
		pluginAPI:      pluginAPI,
		mmClient:       mmClient,
		licenseChecker: licenseChecker,
		enableAmbient:  enableAmbient,
	}
}

// ManagePermission returns the permission required to configure auto-reply on
// channel, or nil for DM/GM channels.
func ManagePermission(channel *model.Channel) *model.Permission {
	switch channel.Type {
	case model.ChannelTypeOpen:
		return model.PermissionManagePublicChannelProperties
	case model.ChannelTypePrivate:
		return model.PermissionManagePrivateChannelProperties
	default:
		return nil
	}
}

// AuthorizeManage verifies that channel supports auto-reply and that userID
// has permission to configure it.
func (c *Channels) AuthorizeManage(userID string, channel *model.Channel) error {
	perm := ManagePermission(channel)
	if perm == nil {
		return ErrUnsupportedChannel
	}
	if c.pluginAPI == nil || !c.pluginAPI.User.HasPermissionToChannel(userID, channel.Id, perm) {
		return fmt.Errorf("%w: user doesn't have permission to manage channel properties", ErrForbidden)
	}
	return nil
}

// GetForChannel returns channel's auto-reply setting for userID, redacting
// ambient instructions unless userID can manage the channel.
func (c *Channels) GetForChannel(_ context.Context, userID string, channel *model.Channel) (*Setting, error) {
	if c.store == nil || c.pluginAPI == nil {
		return nil, errors.New("channel auto-reply is not configured")
	}
	if !c.pluginAPI.User.HasPermissionToChannel(userID, channel.Id, model.PermissionReadChannel) {
		return nil, fmt.Errorf("%w: user doesn't have permission to read channel", ErrForbidden)
	}
	setting, err := c.store.Get(channel.Id)
	if err != nil {
		return nil, fmt.Errorf("failed to get channel auto-reply setting: %w", err)
	}
	if setting == nil {
		return &Setting{ChannelID: channel.Id, Mode: ModeOff}, nil
	}
	out := *setting
	if out.Instructions != "" {
		perm := ManagePermission(channel)
		if perm == nil || !c.pluginAPI.User.HasPermissionToChannel(userID, channel.Id, perm) {
			out.Instructions = ""
		}
	}
	return &out, nil
}

// GetForUser resolves channelID and returns its auto-reply setting for userID.
func (c *Channels) GetForUser(ctx context.Context, userID, channelID string) (*Setting, error) {
	if c.pluginAPI == nil {
		return nil, errors.New("channel auto-reply is not configured")
	}
	// Check read permission before Channel.Get so missing and unreadable
	// private channels produce the same error instead of an existence oracle.
	if !c.pluginAPI.User.HasPermissionToChannel(userID, channelID, model.PermissionReadChannel) {
		return nil, fmt.Errorf("%w: user doesn't have permission to read channel", ErrForbidden)
	}
	channel, err := c.pluginAPI.Channel.Get(channelID)
	if err != nil {
		if errors.Is(err, pluginapi.ErrNotFound) {
			return nil, fmt.Errorf("%w: %w", ErrChannelNotFound, err)
		}
		return nil, fmt.Errorf("failed to get channel: %w", err)
	}
	return c.GetForChannel(ctx, userID, channel)
}

// SetForChannel updates or clears channel's auto-reply setting for userID.
func (c *Channels) SetForChannel(ctx context.Context, userID string, channel *model.Channel, mode Mode, botID, instructions string) (*Setting, error) {
	rec := audit.RecordFromContext(ctx)
	audit.AddParam(rec, audit.KeyChannelID, channel.Id)

	if err := c.AuthorizeManage(userID, channel); err != nil {
		return nil, err
	}
	if c.store == nil {
		return nil, errors.New("channel auto-reply is not configured")
	}

	// Body values are recorded before validation so fail records carry them
	// too; TruncateID clamps them since they are unvalidated request input.
	// Instructions are configuration content, never audited.
	audit.AddParam(rec, "mode", audit.TruncateID(string(mode)))
	if botID != "" {
		audit.AddParam(rec, "bot_user_id", audit.TruncateID(botID))
	}

	var saved *Setting
	switch {
	case mode == ModeOff:
		if err := c.store.Delete(channel.Id); err != nil {
			return nil, fmt.Errorf("failed to delete channel auto-reply setting: %w", err)
		}
		saved = &Setting{ChannelID: channel.Id, Mode: ModeOff}
	case mode.IsStorable():
		if c.licenseChecker == nil || !c.licenseChecker.Allows(enterprise.CapChannelAutoReply) {
			level := enterprise.LevelUnlicensed
			if c.licenseChecker != nil {
				level = c.licenseChecker.Level()
			}
			return nil, enterprise.NewLicenseError(enterprise.CapChannelAutoReply, level)
		}
		if mode.IsAmbient() && (c.enableAmbient == nil || !c.enableAmbient()) {
			return nil, ErrAmbientDisabled
		}
		stored, err := c.store.Set(Setting{
			ChannelID:    channel.Id,
			BotID:        botID,
			Mode:         mode,
			UpdatedBy:    userID,
			Instructions: instructions,
		})
		if err != nil {
			if errors.Is(err, ErrValidation) {
				return nil, fmt.Errorf("invalid auto-reply setting: %w", err)
			}
			return nil, fmt.Errorf("failed to save channel auto-reply setting: %w", err)
		}
		saved = stored
	default:
		return nil, fmt.Errorf("%w: invalid mode: %q", ErrValidation, mode)
	}

	c.publishUpdated(channel.Id, saved)
	return saved, nil
}

// SetForUser resolves channelID, verifies read and manage permissions, and
// updates or clears the channel's auto-reply setting.
func (c *Channels) SetForUser(ctx context.Context, userID, channelID string, mode Mode, botID, instructions string) (*Setting, error) {
	audit.AddParam(audit.RecordFromContext(ctx), audit.KeyChannelID, audit.TruncateID(channelID))
	if c.pluginAPI == nil {
		return nil, errors.New("channel auto-reply is not configured")
	}
	if !c.pluginAPI.User.HasPermissionToChannel(userID, channelID, model.PermissionReadChannel) {
		return nil, fmt.Errorf("%w: user doesn't have permission to read channel", ErrForbidden)
	}
	channel, err := c.pluginAPI.Channel.Get(channelID)
	if err != nil {
		if errors.Is(err, pluginapi.ErrNotFound) {
			return nil, fmt.Errorf("%w: %w", ErrChannelNotFound, err)
		}
		return nil, fmt.Errorf("failed to get channel: %w", err)
	}
	return c.SetForChannel(ctx, userID, channel, mode, botID, instructions)
}

func (c *Channels) publishUpdated(channelID string, saved *Setting) {
	if c.mmClient == nil {
		return
	}
	c.mmClient.PublishWebSocketEvent(
		WebsocketEventChannelAutoReplyUpdated,
		map[string]any{
			"channel_id": channelID,
			"bot_id":     saved.BotID,
			"mode":       string(saved.Mode),
		},
		&model.WebsocketBroadcast{ChannelId: channelID},
	)
}
