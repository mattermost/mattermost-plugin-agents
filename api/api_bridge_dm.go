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
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/public/bridgeclient"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
)

type bridgeCreateDMThreadRequest struct {
	UserID        string                           `json:"user_id"`
	SessionID     string                           `json:"session_id"`
	BotID         string                           `json:"bot_id"`
	Message       string                           `json:"message"`
	Title         string                           `json:"title"`
	PluginContext *store.PluginConversationContext `json:"plugin_context"`
}

type bridgeCreateDMThreadResponse struct {
	ConversationID string `json:"conversation_id"`
	ChannelID      string `json:"channel_id"`
	RootPostID     string `json:"root_post_id"`
}

type bridgeUpdateDMThreadContextRequest struct {
	UserID        string                           `json:"user_id"`
	PluginContext *store.PluginConversationContext `json:"plugin_context"`
}

type bridgeUpdateDMThreadContextResponse struct {
	ConversationID string `json:"conversation_id"`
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
	if req.PluginContext == nil {
		c.JSON(http.StatusBadRequest, bridgeclient.ErrorResponse{
			Error: "plugin_context is required",
		})
		return
	}
	if req.PluginContext.PluginID != trustedPluginID {
		c.JSON(http.StatusForbidden, bridgeclient.ErrorResponse{
			Error: "plugin_context.plugin_id must match Mattermost-Plugin-ID",
		})
		return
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
	if req.SessionID != "" {
		ctx = auth.WithSessionID(ctx, req.SessionID)
	}

	result, err := a.conversationsService.HandleBridgeDMThread(ctx, bot, user, conversations.BridgeDMThreadRequest{
		Message:       req.Message,
		Title:         req.Title,
		PluginContext: req.PluginContext,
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
		ConversationID: result.ConversationID,
		ChannelID:      result.ChannelID,
		RootPostID:     result.RootPostID,
	})
}

// handleBridgeUpdateDMThreadContext handles PATCH /bridge/dm/threads/:rootPostId/context
// using the authenticated Mattermost-Plugin-ID header.
func (a *API) handleBridgeUpdateDMThreadContext(c *gin.Context) {
	trustedPluginID := c.GetHeader("Mattermost-Plugin-ID")
	audit.AddParam(auditRec(c), audit.KeyCallerPluginID, audit.TruncateID(trustedPluginID))
	if trustedPluginID == "" {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}

	rootPostID := strings.TrimSpace(c.Param("rootPostId"))
	if rootPostID == "" {
		c.JSON(http.StatusBadRequest, bridgeclient.ErrorResponse{
			Error: "rootPostId is required",
		})
		return
	}

	var req bridgeUpdateDMThreadContextRequest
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
	if req.PluginContext == nil {
		c.JSON(http.StatusBadRequest, bridgeclient.ErrorResponse{
			Error: "plugin_context is required",
		})
		return
	}
	if req.PluginContext.PluginID != trustedPluginID {
		c.JSON(http.StatusForbidden, bridgeclient.ErrorResponse{
			Error: "plugin_context.plugin_id must match Mattermost-Plugin-ID",
		})
		return
	}
	if a.convService == nil {
		c.JSON(http.StatusInternalServerError, bridgeclient.ErrorResponse{
			Error: "conversation service not configured",
		})
		return
	}

	conv, err := a.convService.GetConversationByRootPostAndUser(rootPostID, req.UserID)
	if err != nil {
		if errors.Is(err, store.ErrConversationNotFound) {
			c.JSON(http.StatusNotFound, bridgeclient.ErrorResponse{
				Error: "conversation not found",
			})
			return
		}
		c.JSON(http.StatusInternalServerError, bridgeclient.ErrorResponse{
			Error: fmt.Sprintf("failed to load conversation: %v", err),
		})
		return
	}

	if conv.UserID != req.UserID {
		c.JSON(http.StatusForbidden, bridgeclient.ErrorResponse{
			Error: "conversation does not belong to user_id",
		})
		return
	}
	if conv.PluginContext == nil || conv.PluginContext.PluginID != trustedPluginID {
		c.JSON(http.StatusForbidden, bridgeclient.ErrorResponse{
			Error: "conversation is not owned by this plugin",
		})
		return
	}

	if err := a.convService.UpdateConversationPluginContext(conv.ID, req.PluginContext); err != nil {
		if errors.Is(err, store.ErrConversationNotFound) {
			c.JSON(http.StatusNotFound, bridgeclient.ErrorResponse{
				Error: "conversation not found",
			})
			return
		}
		c.JSON(http.StatusInternalServerError, bridgeclient.ErrorResponse{
			Error: fmt.Sprintf("failed to update conversation plugin context: %v", err),
		})
		return
	}

	c.JSON(http.StatusOK, bridgeUpdateDMThreadContextResponse{
		ConversationID: conv.ID,
	})
}
