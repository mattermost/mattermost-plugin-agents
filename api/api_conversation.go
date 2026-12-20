// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
)

// ConversationResponse is the JSON shape returned by GET /conversations/{id}.
type ConversationResponse struct {
	ID         string         `json:"id"`
	UserID     string         `json:"user_id"`
	BotID      string         `json:"bot_id"`
	ChannelID  *string        `json:"channel_id"`
	RootPostID *string        `json:"root_post_id"`
	Title      string         `json:"title"`
	Operation  string         `json:"operation"`
	Turns      []TurnResponse `json:"turns"`

	// ActiveWait is set only while a wait_for_async_work pause is pending in
	// this conversation's thread, so the webapp can render a live countdown.
	ActiveWait *ActiveWaitResponse `json:"active_wait,omitempty"`
}

// ActiveWaitResponse describes a pending wait_for_async_work pause. Times are
// unix millis. RequesterUserID is the only user allowed to check-now or cancel
// the wait; the webapp also uses it to pick the owner vs onlooker rendering.
type ActiveWaitResponse struct {
	PostID          string `json:"post_id"`
	RequesterUserID string `json:"requester_user_id"`
	ScheduledAt     int64  `json:"scheduled_at"`
	ResumeAt        int64  `json:"resume_at"`
	DurationMinutes int    `json:"duration_minutes"`
}

// TurnResponse is the JSON shape for a single turn within a conversation response.
type TurnResponse struct {
	ID            string          `json:"id"`
	PostID        *string         `json:"post_id"`
	Role          string          `json:"role"`
	Content       json.RawMessage `json:"content"`
	TokensIn      int64           `json:"tokens_in"`
	TokensOut     int64           `json:"tokens_out"`
	Sequence      int             `json:"sequence"`
	ApprovalState string          `json:"approval_state,omitempty"`
	Status        string          `json:"status"`
	RunPostID     *string         `json:"run_post_id,omitempty"`
}

func conversationResponseFromView(view *conversation.View) ConversationResponse {
	turnResponses := make([]TurnResponse, len(view.Turns))
	for i, turn := range view.Turns {
		var approvalState string
		if i < len(view.ApprovalStates) {
			approvalState = view.ApprovalStates[i]
		}
		turnResponses[i] = TurnResponse{
			ID:            turn.ID,
			PostID:        turn.PostID,
			Role:          turn.Role,
			Content:       turn.Content,
			TokensIn:      turn.TokensIn,
			TokensOut:     turn.TokensOut,
			Sequence:      turn.Sequence,
			ApprovalState: approvalState,
			Status:        turn.Status,
			RunPostID:     turn.RunPostID,
		}
	}

	conv := view.Conversation
	return ConversationResponse{
		ID:         conv.ID,
		UserID:     conv.UserID,
		BotID:      conv.BotID,
		ChannelID:  conv.ChannelID,
		RootPostID: conv.RootPostID,
		Title:      view.Title,
		Operation:  conv.Operation,
		Turns:      turnResponses,
	}
}

// handleGetConversation returns a conversation and its turns with privacy filtering applied.
func (a *API) handleGetConversation(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	conversationID := c.Param("conversationid")

	view, err := a.history().GetForUser(c.Request.Context(), userID, conversationID)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrConversationNotFound):
			c.AbortWithError(http.StatusNotFound, errors.New("conversation not found"))
		case errors.Is(err, conversation.ErrForbidden):
			c.AbortWithError(http.StatusForbidden, err)
		default:
			c.AbortWithError(http.StatusInternalServerError, err)
		}
		return
	}

	resp := conversationResponseFromView(view)

	// A pending wait_for_async_work pause is surfaced so the webapp can show a
	// live countdown. It is best-effort: the conversation still renders if the
	// lookup fails.
	conv := view.Conversation
	if a.conversationsService != nil && conv.RootPostID != nil {
		wait, waitErr := a.conversationsService.ActiveWaitForConversation(conv.ID, *conv.RootPostID, conv.BotID)
		if waitErr != nil {
			a.pluginAPI.Log.Warn("failed to load active wait for conversation", "error", waitErr.Error())
		} else if wait != nil {
			resp.ActiveWait = &ActiveWaitResponse{
				PostID:          wait.ResponsePostID,
				RequesterUserID: wait.RequesterUserID,
				ScheduledAt:     wait.ScheduledAt,
				ResumeAt:        wait.ResumeAt,
				DurationMinutes: wait.DurationMinutes,
			}
		}
	}

	c.JSON(http.StatusOK, resp)
}

func (a *API) checkRootPost(conv *store.Conversation) error {
	return a.history().CheckRootPost(conv)
}

// postBatchGetter returns a.dbClient as a PostBatchGetter, or a nil interface
// when no DB client is wired (unit tests).
func (a *API) postBatchGetter() conversation.PostBatchGetter {
	if a.dbClient == nil {
		return nil
	}
	return a.dbClient
}

// turnsToResponse adapts conversation.SanitizeTurnsForViewer for unit tests.
func turnsToResponse(
	turns []store.Turn,
	filterForNonRequester bool,
	agentUsername string,
	anchored *conversation.AnchoredPosts,
) ([]TurnResponse, bool, error) {
	sanitized, states, openingChanged, err := conversation.SanitizeTurnsForViewer(turns, filterForNonRequester, agentUsername, anchored)
	if err != nil {
		return nil, false, err
	}
	out := make([]TurnResponse, len(sanitized))
	for i, turn := range sanitized {
		out[i] = TurnResponse{
			ID:            turn.ID,
			PostID:        turn.PostID,
			Role:          turn.Role,
			Content:       turn.Content,
			TokensIn:      turn.TokensIn,
			TokensOut:     turn.TokensOut,
			Sequence:      turn.Sequence,
			ApprovalState: states[i],
			Status:        turn.Status,
			RunPostID:     turn.RunPostID,
		}
	}
	return out, openingChanged, nil
}
