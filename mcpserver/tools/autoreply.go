// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"fmt"

	"github.com/mattermost/mattermost-plugin-agents/v2/autoreply"
	"github.com/mattermost/mattermost-plugin-agents/v2/format"
)

const (
	getChannelAutoReplyDescription = "Get a channel's AI auto-reply configuration. Ambient instructions are omitted unless you can manage the channel."
	setChannelAutoReplyDescription = "Configure or disable AI auto-reply for a public or private channel. Requires channel-management permission."
)

// GetChannelAutoReplyArgs represents arguments for the get_channel_autoreply tool.
type GetChannelAutoReplyArgs struct {
	ChannelID string `json:"channel_id" resolve:"channel" jsonschema:"Channel ID,minLength=26,maxLength=26"`
}

// SetChannelAutoReplyArgs represents arguments for the set_channel_autoreply tool.
type SetChannelAutoReplyArgs struct {
	ChannelID    string `json:"channel_id" resolve:"channel" jsonschema:"Public or private channel ID,minLength=26,maxLength=26"`
	Mode         string `json:"mode" jsonschema:"Auto-reply mode,enum=off,enum=root_posts,enum=threads,enum=ambient,enum=ambient_threads"`
	BotID        string `json:"bot_id,omitempty" resolve:"user" jsonschema:"Agent bot user ID (required when mode is not off),maxLength=26"`
	Instructions string `json:"instructions,omitempty" jsonschema:"Optional classifier instructions for ambient modes"`
}

// getAutoReplyTools returns channel auto-reply configuration tools when the
// in-process AutoReply service is wired.
func (p *MattermostToolProvider) getAutoReplyTools() []MCPTool {
	if p.pluginBackends.AutoReply == nil {
		return nil
	}
	return []MCPTool{
		mcpReadTool(p, "get_channel_autoreply", getChannelAutoReplyDescription, p.toolGetChannelAutoReply),
		mcpTool(p, "set_channel_autoreply", setChannelAutoReplyDescription, p.toolSetChannelAutoReply),
	}
}

func (p *MattermostToolProvider) toolGetChannelAutoReply(mcpContext *MCPToolContext, args GetChannelAutoReplyArgs) (string, error) {
	if err := requireID("channel_id", args.ChannelID); err != nil {
		return "", err
	}
	if p.pluginBackends.AutoReply == nil {
		return "", fmt.Errorf("channel auto-reply service is not available")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}
	setting, err := p.pluginBackends.AutoReply.GetForUser(mcpContext.Ctx, userID, args.ChannelID)
	if err != nil {
		return "", fmt.Errorf("failed to get channel auto-reply: %w", err)
	}
	if setting == nil {
		return format.ChannelAutoReply(format.AutoReplyEntry{
			ChannelID: args.ChannelID,
			Mode:      string(autoreply.ModeOff),
		}), nil
	}
	return format.ChannelAutoReply(format.AutoReplyEntry{
		ChannelID:    args.ChannelID,
		Mode:         string(setting.Mode),
		BotID:        setting.BotID,
		UpdatedBy:    setting.UpdatedBy,
		UpdateAt:     setting.UpdateAt,
		Instructions: setting.Instructions,
	}), nil
}

func (p *MattermostToolProvider) toolSetChannelAutoReply(mcpContext *MCPToolContext, args SetChannelAutoReplyArgs) (string, error) {
	if err := requireID("channel_id", args.ChannelID); err != nil {
		return "", err
	}
	mode := autoreply.Mode(args.Mode)
	if mode != autoreply.ModeOff && !mode.IsStorable() {
		return "", fmt.Errorf("invalid mode %q: must be one of off, root_posts, threads, ambient, ambient_threads", args.Mode)
	}
	if mode != autoreply.ModeOff {
		if err := requireID("bot_id", args.BotID); err != nil {
			return "", err
		}
	} else if err := optionalID("bot_id", args.BotID); err != nil {
		return "", err
	}
	if p.pluginBackends.AutoReply == nil {
		return "", fmt.Errorf("channel auto-reply service is not available")
	}
	userID, err := p.resolveUserID(mcpContext)
	if err != nil {
		return "", err
	}
	saved, err := p.pluginBackends.AutoReply.SetForUser(mcpContext.Ctx, userID, args.ChannelID, mode, args.BotID, args.Instructions)
	if err != nil {
		return "", fmt.Errorf("failed to set channel auto-reply: %w", err)
	}
	entry := format.AutoReplyEntry{
		ChannelID: args.ChannelID,
		Mode:      string(mode),
	}
	if saved != nil {
		entry.Mode = string(saved.Mode)
		entry.BotID = saved.BotID
		entry.UpdatedBy = saved.UpdatedBy
		entry.UpdateAt = saved.UpdateAt
		entry.Instructions = saved.Instructions
	}
	return "Updated channel auto-reply configuration.\n\n" + format.ChannelAutoReply(entry), nil
}
