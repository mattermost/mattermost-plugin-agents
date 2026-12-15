// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/public/bridgeclient"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
)

type bridgeCreateDMThreadRequest struct {
	UserID  string            `json:"user_id"`
	BotID   string            `json:"bot_id"`
	Message string            `json:"message"`
	Title   string            `json:"title,omitempty"`
	Context *llm.EmbedContext `json:"context,omitempty"`
}

type bridgeCreateDMThreadResponse struct {
	ChannelID  string `json:"channel_id"`
	RootPostID string `json:"root_post_id"`
}

// handleBridgeCreateDMThread handles POST /bridge/dm/threads using the
// authenticated Mattermost-Plugin-ID header.
func (a *API) handleBridgeCreateDMThread(c *gin.Context) {
	trustedPluginID := c.GetHeader("Mattermost-Plugin-ID")
	audit.AddParam(auditRec(c), audit.KeyCallerPluginID, audit.TruncateID(trustedPluginID))
	if trustedPluginID == "" {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}

	var req bridgeCreateDMThreadRequest
	if err := c.BindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, bridgeclient.ErrorResponse{
			Error: fmt.Sprintf("invalid request body: %v", err),
		})
		return
	}

	if strings.TrimSpace(req.UserID) == "" {
		c.JSON(http.StatusBadRequest, bridgeclient.ErrorResponse{
			Error: "user_id is required",
		})
		return
	}
	if strings.TrimSpace(req.BotID) == "" {
		c.JSON(http.StatusBadRequest, bridgeclient.ErrorResponse{
			Error: "bot_id is required",
		})
		return
	}
	if strings.TrimSpace(req.Message) == "" {
		c.JSON(http.StatusBadRequest, bridgeclient.ErrorResponse{
			Error: "message is required",
		})
		return
	}

	var embedCtx *llm.EmbedContext
	if req.Context != nil {
		if req.Context.PluginID != trustedPluginID {
			c.JSON(http.StatusForbidden, bridgeclient.ErrorResponse{
				Error: "context.plugin_id must match Mattermost-Plugin-ID",
			})
			return
		}
		validated, err := conversations.ValidateEmbedContextFormat(req.Context)
		if err != nil {
			c.JSON(http.StatusBadRequest, bridgeclient.ErrorResponse{
				Error: fmt.Sprintf("invalid context: %v", err),
			})
			return
		}
		embedCtx = validated
	}

	bot := a.bots.GetBotByID(req.BotID)
	if bot == nil {
		c.JSON(http.StatusNotFound, bridgeclient.ErrorResponse{
			Error: fmt.Sprintf("agent not available: %s", req.BotID),
		})
		return
	}

	user, err := a.mmClient.GetUser(req.UserID)
	if err != nil {
		status := http.StatusInternalServerError
		if mmapi.IsNotFound(err) {
			status = http.StatusNotFound
		}
		c.JSON(status, bridgeclient.ErrorResponse{
			Error: fmt.Sprintf("failed to load user: %v", err),
		})
		return
	}

	ctx := telemetry.DetachContext(c.Request.Context())
	result, err := a.conversationsService.HandleBridgeDMThread(ctx, bot, user, conversations.BridgeDMThreadRequest{
		Message: req.Message,
		Title:   req.Title,
		Context: embedCtx,
	})
	if err != nil {
		if errors.Is(err, bots.ErrUsageRestriction) {
			c.JSON(http.StatusForbidden, bridgeclient.ErrorResponse{
				Error: err.Error(),
			})
			return
		}
		c.JSON(http.StatusInternalServerError, bridgeclient.ErrorResponse{
			Error: fmt.Sprintf("failed to create DM thread: %v", err),
		})
		return
	}

	c.JSON(http.StatusCreated, bridgeCreateDMThreadResponse{
		ChannelID:  result.ChannelID,
		RootPostID: result.RootPostID,
	})
}
