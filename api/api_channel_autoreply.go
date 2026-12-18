// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/autoreply"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost/server/public/model"
)

// WebsocketEventChannelAutoReplyUpdated is the event name for PublishWebSocketEvent
// (webapp: custom_mattermost-ai_<name>).
const WebsocketEventChannelAutoReplyUpdated = autoreply.WebsocketEventChannelAutoReplyUpdated

// channelAutoReplyMaxRequestBodyBytes caps the PUT body; ambient mode may
// include instructions up to autoreply.MaxInstructionsRunes.
const channelAutoReplyMaxRequestBodyBytes = 64 << 10 // 64 KiB

// ChannelAutoReply is the request and response payload for
// GET/PUT /channel/{channelid}/autoreply.
type ChannelAutoReply struct {
	BotID        string `json:"bot_id"`
	Mode         string `json:"mode"`
	Instructions string `json:"instructions,omitempty"`
}

func abortAutoReplyError(c *gin.Context, err error) {
	if _, ok := errors.AsType[*enterprise.LicenseError](err); ok {
		abortNotLicensed(c, err)
		return
	}
	switch {
	case errors.Is(err, autoreply.ErrUnsupportedChannel), errors.Is(err, autoreply.ErrValidation):
		c.AbortWithError(http.StatusBadRequest, err)
	case errors.Is(err, autoreply.ErrForbidden):
		c.AbortWithError(http.StatusForbidden, err)
	case errors.Is(err, autoreply.ErrChannelNotFound):
		c.AbortWithError(http.StatusNotFound, err)
	case errors.Is(err, autoreply.ErrAmbientDisabled):
		c.AbortWithError(http.StatusConflict, err)
	default:
		c.AbortWithError(http.StatusInternalServerError, err)
	}
}

// handleGetChannelAutoReply returns the channel's auto-reply setting.
func (a *API) handleGetChannelAutoReply(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	channel := c.MustGet(ContextChannelKey).(*model.Channel)

	setting, err := a.domain().AutoReply.GetForChannel(c.Request.Context(), userID, channel)
	if err != nil {
		abortAutoReplyError(c, err)
		return
	}
	c.JSON(http.StatusOK, channelAutoReplyFromSetting(setting))
}

// handlePutChannelAutoReply updates the channel's auto-reply setting.
func (a *API) handlePutChannelAutoReply(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	channel := c.MustGet(ContextChannelKey).(*model.Channel)
	audit.AddParam(auditRec(c), audit.KeyChannelID, channel.Id)

	channels := a.domain().AutoReply
	if err := channels.AuthorizeManage(userID, channel); err != nil {
		abortAutoReplyError(c, err)
		return
	}

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, channelAutoReplyMaxRequestBodyBytes)
	var req ChannelAutoReply
	if err := c.ShouldBindJSON(&req); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			c.AbortWithError(http.StatusRequestEntityTooLarge, fmt.Errorf("request body too large: %w", err))
			return
		}
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}

	saved, err := channels.SetForChannel(c.Request.Context(), userID, channel, autoreply.Mode(req.Mode), req.BotID, req.Instructions)
	if err != nil {
		abortAutoReplyError(c, err)
		return
	}
	c.JSON(http.StatusOK, channelAutoReplyFromSetting(saved))
}

func channelAutoReplyFromSetting(setting *autoreply.Setting) ChannelAutoReply {
	return ChannelAutoReply{
		BotID:        setting.BotID,
		Mode:         string(setting.Mode),
		Instructions: setting.Instructions,
	}
}
