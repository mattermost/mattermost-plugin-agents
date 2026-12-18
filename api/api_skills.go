// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/skills"
)

// skillMaxRequestBodyBytes caps skill create and update JSON request bodies.
const skillMaxRequestBodyBytes = 512 << 10 // 512 KiB

func abortSkillError(c *gin.Context, err error) {
	if _, ok := errors.AsType[*enterprise.LicenseError](err); ok {
		abortNotLicensed(c, err)
		return
	}
	switch {
	case errors.Is(err, skills.ErrValidation):
		c.AbortWithError(http.StatusBadRequest, err)
	case errors.Is(err, skills.ErrForbidden):
		c.AbortWithError(http.StatusForbidden, err)
	case errors.Is(err, skills.ErrNotFound):
		c.AbortWithError(http.StatusNotFound, err)
	case errors.Is(err, skills.ErrStaleUpdate):
		c.AbortWithError(http.StatusConflict, err)
	default:
		c.AbortWithError(http.StatusInternalServerError, err)
	}
}

// handleCreateSkill creates a new skill for the authenticated user.
func (a *API) handleCreateSkill(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, skillMaxRequestBodyBytes)
	var sk skills.Skill
	if err := c.ShouldBindJSON(&sk); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			c.AbortWithError(http.StatusRequestEntityTooLarge, fmt.Errorf("request body too large: %w", err))
			return
		}
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}

	created, err := a.domain().Skills.Create(c.Request.Context(), userID, skills.CreateInput{
		Name:        sk.Name,
		Description: sk.Description,
		Template:    sk.Template,
		IsShared:    sk.IsShared,
	})
	if err != nil {
		abortSkillError(c, err)
		return
	}

	c.JSON(http.StatusCreated, created)
}

// handleListSkills returns skills visible to the authenticated user.
func (a *API) handleListSkills(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")

	list, err := a.domain().Skills.ListVisible(c.Request.Context(), userID)
	if err != nil {
		abortSkillError(c, err)
		return
	}

	c.JSON(http.StatusOK, list)
}

// handleUpdateSkill updates an existing skill. Only the creator can update.
func (a *API) handleUpdateSkill(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	skillID := c.Param("id")
	audit.AddParam(auditRec(c), "skill_id", audit.TruncateID(skillID))

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, skillMaxRequestBodyBytes)
	var sk skills.Skill
	if err := c.ShouldBindJSON(&sk); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			c.AbortWithError(http.StatusRequestEntityTooLarge, fmt.Errorf("request body too large: %w", err))
			return
		}
		if _, ownErr := a.domain().Skills.RequireOwnership(skillID, userID); ownErr != nil {
			abortSkillError(c, ownErr)
			return
		}
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}

	if _, err := a.domain().Skills.Update(c.Request.Context(), userID, skillID, sk); err != nil {
		abortSkillError(c, err)
		return
	}

	c.Status(http.StatusNoContent)
}

// handleDeleteSkill soft-deletes a skill. Only the creator can delete.
func (a *API) handleDeleteSkill(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	skillID := c.Param("id")

	if err := a.domain().Skills.Delete(c.Request.Context(), userID, skillID); err != nil {
		abortSkillError(c, err)
		return
	}

	c.Status(http.StatusNoContent)
}

// handleGetSkillPins returns the pinned skill IDs for the authenticated user.
func (a *API) handleGetSkillPins(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")

	ids, err := a.domain().Skills.Pins(c.Request.Context(), userID)
	if err != nil {
		abortSkillError(c, err)
		return
	}

	c.JSON(http.StatusOK, ids)
}

// SetSkillPinRequest represents the request body for pinning/unpinning a skill.
// PromptID is accepted as a legacy fallback when SkillID is empty.
type SetSkillPinRequest struct {
	SkillID  string `json:"skill_id"`
	PromptID string `json:"prompt_id"`
	Pinned   bool   `json:"pinned"`
}

// handleSetSkillPin pins or unpins a skill for the authenticated user.
func (a *API) handleSetSkillPin(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")

	var req SetSkillPinRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}

	skillID := req.SkillID
	if skillID == "" {
		skillID = req.PromptID
	}

	if err := a.domain().Skills.SetPin(c.Request.Context(), userID, skillID, req.Pinned); err != nil {
		abortSkillError(c, err)
		return
	}

	c.Status(http.StatusOK)
}

// RenderRequest represents the request body for rendering a skill template.
type RenderRequest struct {
	ChannelID string `json:"channel_id"`
	// BotID is the agent's bot user ID; it takes precedence over BotUsername.
	BotID string `json:"bot_id"`
	// BotUsername is deprecated: it selects only the agent whose account
	// currently holds the name.
	BotUsername string `json:"bot_username"`
}

// renderRequestBot returns the agent a render request selects, or nil when it
// selects none or the agent is not available.
func (a *API) renderRequestBot(req RenderRequest) (*bots.Bot, error) {
	return a.domain().Skills.ResolveRenderBot(req.BotID, req.BotUsername)
}

// handleRenderSkill renders a skill template with the current context.
func (a *API) handleRenderSkill(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	skillID := c.Param("id")

	var req RenderRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}

	rendered, err := a.domain().Skills.Render(c.Request.Context(), userID, skillID, req.ChannelID, req.BotID, req.BotUsername)
	if err != nil {
		abortSkillError(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"rendered": rendered,
	})
}
