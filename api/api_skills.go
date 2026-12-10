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
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/skills"
	"github.com/mattermost/mattermost/server/public/model"
)

// handleCreateSkill creates a new skill for the authenticated user.
func (a *API) handleCreateSkill(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")

	var skill skills.Skill
	if err := c.ShouldBindJSON(&skill); err != nil {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}

	skill.CreatorID = userID

	if err := skill.Validate(); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	if skill.IsShared && !a.requireCapability(c, enterprise.CapSharedSkills) {
		return
	}

	created, err := a.skillsStore.Create(skill)
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to create skill: %w", err))
		return
	}

	// Audit that a skill was created and whether it is shared — never its
	// name or template, which are user content.
	rec := auditRec(c)
	audit.AddParam(rec, "skill_id", created.ID)
	audit.AddParam(rec, "is_shared", created.IsShared)

	c.JSON(http.StatusCreated, created)
}

// handleListSkills returns skills visible to the authenticated user.
// Shared skills are available at Enterprise and above; below that
// level only the caller's own skills are returned.
func (a *API) handleListSkills(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")

	includeShared := a.licenseChecker.Allows(enterprise.CapSharedSkills)
	list, err := a.skillsStore.ListForUser(userID, includeShared)
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to list skills: %w", err))
		return
	}

	c.JSON(http.StatusOK, list)
}

// handleUpdateSkill updates an existing skill. Only the creator can update.
// A body updated_at makes the update conditional on the skill being unchanged
// since that read; a stale one is rejected with 409.
func (a *API) handleUpdateSkill(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	skillID := c.Param("id")

	// Record the target before the ownership check so denial and not-found
	// failures still identify which skill was targeted.
	audit.AddParam(auditRec(c), "skill_id", audit.TruncateID(skillID))

	existing, ok := a.requireSkillOwnership(c, skillID, userID)
	if !ok {
		return
	}

	var skill skills.Skill
	if err := c.ShouldBindJSON(&skill); err != nil {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}

	// Sharing state is the only body field audited — never the name or
	// template, which are user content.
	audit.AddParam(auditRec(c), "is_shared", skill.IsShared)

	skill.ID = skillID
	skill.CreatorID = userID

	if err := skill.Validate(); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	if !existing.IsShared && skill.IsShared && !a.requireCapability(c, enterprise.CapSharedSkills) {
		return
	}

	if err := a.skillsStore.Update(skill); err != nil {
		if errors.Is(err, skills.ErrStaleUpdate) {
			c.AbortWithError(http.StatusConflict, err)
			return
		}
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to update skill: %w", err))
		return
	}

	c.Status(http.StatusNoContent)
}

// handleDeleteSkill soft-deletes a skill. Only the creator can delete.
func (a *API) handleDeleteSkill(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	skillID := c.Param("id")

	// Record the target before the ownership check so denial and not-found
	// failures still identify which skill was targeted.
	audit.AddParam(auditRec(c), "skill_id", audit.TruncateID(skillID))

	if _, ok := a.requireSkillOwnership(c, skillID, userID); !ok {
		return
	}

	if err := a.skillsStore.Delete(skillID, userID); err != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to delete skill: %w", err))
		return
	}

	c.Status(http.StatusNoContent)
}

// handleGetSkillPins returns the pinned skill IDs for the authenticated user.
func (a *API) handleGetSkillPins(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")

	ids, err := a.skillsStore.GetPinnedIDs(userID)
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to get pinned skills: %w", err))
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
	if skillID == "" {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("skill_id is required"))
		return
	}

	if req.Pinned {
		skill, err := a.skillsStore.Get(skillID)
		if err != nil {
			c.AbortWithError(http.StatusNotFound, fmt.Errorf("skill not found: %w", err))
			return
		}
		if skill.CreatorID != userID && !a.requireCapability(c, enterprise.CapSharedSkills) {
			return
		}
	}

	if err := a.skillsStore.SetPinned(userID, skillID, req.Pinned); err != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to set skill pin: %w", err))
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
	if req.BotID != "" && !model.IsValidId(req.BotID) {
		return nil, errors.New("invalid bot_id: must be a bot user ID")
	}
	return a.bots.GetBotByIDOrUsername(req.BotID, req.BotUsername), nil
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
	bot, err := a.renderRequestBot(req)
	if err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	skill, err := a.skillsStore.Get(skillID)
	if err != nil {
		c.AbortWithError(http.StatusNotFound, fmt.Errorf("skill not found: %w", err))
		return
	}

	// Enforce visibility: only the creator or shared skills are accessible
	if skill.CreatorID != userID && !skill.IsShared {
		c.AbortWithError(http.StatusNotFound, errors.New("skill not found or not accessible"))
		return
	}
	if skill.CreatorID != userID && !a.requireCapability(c, enterprise.CapSharedSkills) {
		return
	}

	// Build context options
	var opts []llm.ContextOption

	if a.contextBuilder != nil {
		opts = append(opts, a.contextBuilder.WithLLMContextServerInfo())
	}

	// Add requesting user context
	user, userErr := a.pluginAPI.User.Get(userID)
	if userErr != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to get user: %w", userErr))
		return
	}
	if a.contextBuilder != nil {
		opts = append(opts, a.contextBuilder.WithLLMContextRequestingUser(user))
	}

	// Add channel context if provided
	if req.ChannelID != "" {
		if !a.pluginAPI.User.HasPermissionToChannel(userID, req.ChannelID, model.PermissionReadChannel) {
			c.AbortWithError(http.StatusForbidden, errors.New("user doesn't have permission to read channel"))
			return
		}
		channel, channelErr := a.pluginAPI.Channel.Get(req.ChannelID)
		if channelErr != nil {
			c.AbortWithError(http.StatusBadRequest, fmt.Errorf("failed to get channel: %w", channelErr))
			return
		}
		if a.contextBuilder != nil {
			opts = append(opts, a.contextBuilder.WithLLMContextChannel(channel))
		}
	}

	// Add bot context if provided
	if bot != nil && a.contextBuilder != nil {
		opts = append(opts, a.contextBuilder.WithLLMContextBot(bot))
	}

	ctx := llm.NewContext(opts...)

	// Render the template with only whitelisted variables
	rendered, renderErr := a.prompts.FormatString(skill.Template, ctx.SkillVars())
	if renderErr != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to render skill: %w", renderErr))
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"rendered": rendered,
	})
}
