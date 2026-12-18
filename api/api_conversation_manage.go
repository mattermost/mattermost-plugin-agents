// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
)

// MaxConversationTitleLength bounds a user-set conversation title, in runes.
const MaxConversationTitleLength = conversation.MaxTitleLength

// renameConversationMaxRequestBodyBytes bounds the rename body: a title of
// MaxConversationTitleLength 4-byte runes plus JSON framing and escapes.
const renameConversationMaxRequestBodyBytes = 8 * 1024

var (
	errConversationNotFound = errors.New("conversation not found")
	errConversationInternal = errors.New("internal error")
)

type renameConversationRequest struct {
	Title string `json:"title"`
}

func (a *API) abortConversationManageError(c *gin.Context, conversationID string, err error) {
	switch {
	case errors.Is(err, conversation.ErrInvalidTitle):
		c.AbortWithError(http.StatusBadRequest, err)
	case errors.Is(err, store.ErrConversationNotFound):
		c.AbortWithError(http.StatusNotFound, errConversationNotFound)
	default:
		a.pluginAPI.Log.Error("Conversation management failed", "conversation_id", conversationID, "error", err.Error())
		c.AbortWithError(http.StatusInternalServerError, errConversationInternal)
	}
}

// handleRenameConversation sets the title of one of the caller's active
// conversations.
func (a *API) handleRenameConversation(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, renameConversationMaxRequestBodyBytes)
	var req renameConversationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}

	userID := c.GetHeader("Mattermost-User-Id")
	conversationID := c.Param("conversationid")
	if err := a.domain().History.RenameForUser(c.Request.Context(), userID, conversationID, req.Title); err != nil {
		a.abortConversationManageError(c, conversationID, err)
		return
	}

	c.JSON(http.StatusOK, struct{}{})
}

// handleArchiveConversation hides one of the caller's conversations from their
// thread lists.
func (a *API) handleArchiveConversation(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	conversationID := c.Param("conversationid")
	if err := a.domain().History.ArchiveForUser(c.Request.Context(), userID, conversationID); err != nil {
		a.abortConversationManageError(c, conversationID, err)
		return
	}

	c.JSON(http.StatusOK, struct{}{})
}
