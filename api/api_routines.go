// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/routines"
	"github.com/mattermost/mattermost-plugin-agents/v2/skills"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
)

const routineMaxRequestBodyBytes = 512 << 10 // 512 KiB

// SetRoutinesService installs the Routines domain service (admin CRUD).
func (a *API) SetRoutinesService(svc *routines.Service) {
	a.routinesService = svc
}

func (a *API) routines() *routines.Service {
	return a.routinesService
}

type routineErrorResponse struct {
	Error string `json:"error"`
}

func abortRoutineError(c *gin.Context, err error) {
	if _, ok := errors.AsType[*enterprise.LicenseError](err); ok {
		abortNotLicensed(c, err)
		return
	}
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, routines.ErrValidation), errors.Is(err, routines.ErrChannelDeferred):
		status = http.StatusBadRequest
	case errors.Is(err, routines.ErrForbidden), errors.Is(err, routines.ErrDisabled):
		status = http.StatusForbidden
	case errors.Is(err, routines.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, routines.ErrStaleUpdate), errors.Is(err, routines.ErrAlreadyRunning),
		errors.Is(err, routines.ErrNotClaimed), errors.Is(err, routines.ErrNotRunning):
		status = http.StatusConflict
	case errors.Is(err, routines.ErrLimitExceeded):
		status = http.StatusTooManyRequests
	}
	_ = c.Error(err)
	publicMsg := err.Error()
	if status >= http.StatusInternalServerError {
		publicMsg = "internal server error"
	}
	c.AbortWithStatusJSON(status, routineErrorResponse{Error: publicMsg})
}

func (a *API) requireRoutinesManageableAgent(c *gin.Context) (agentID, userID string, cfg *llm.BotConfig, ok bool) {
	userID = c.GetHeader("Mattermost-User-Id")
	agentID = c.Param("agentid")
	if a.routines() == nil {
		c.AbortWithError(http.StatusServiceUnavailable, errors.New("routines service unavailable"))
		return "", "", nil, false
	}
	if err := a.licenseChecker.Check(enterprise.CapRoutines); err != nil {
		abortNotLicensed(c, err)
		return "", "", nil, false
	}
	if !a.config.EnableRoutines() {
		c.AbortWithError(http.StatusForbidden, routines.ErrDisabled)
		return "", "", nil, false
	}
	mgr := a.agents()
	cfg, err := mgr.LoadManageable(c.Request.Context(), agentID, userID, "not authorized to manage routines for this agent", nil)
	if err != nil {
		abortAgentDomainError(c, err)
		return "", "", nil, false
	}
	return agentID, userID, cfg, true
}

// routineRunLogResponse is GET .../runs/:runid — run metadata plus the agent
// conversation log when one was recorded (null for skips / pre-turn failures).
type routineRunLogResponse struct {
	Run          routines.RoutineRun   `json:"run"`
	Conversation *ConversationResponse `json:"conversation"`
}

func (a *API) routineBotUserID(agentID string, cfg *llm.BotConfig) string {
	if cfg != nil && cfg.BotUserID != "" {
		return cfg.BotUserID
	}
	if a.bots == nil {
		return ""
	}
	bot := a.bots.GetBotByAgentID(agentID)
	if bot == nil || bot.GetMMBot() == nil {
		return ""
	}
	return bot.GetMMBot().UserId
}

type routineRequest struct {
	Title              string   `json:"title"`
	Prompt             string   `json:"prompt"`
	DaysOfWeek         int      `json:"days_of_week"`
	TimeOfDay          string   `json:"time_of_day"`
	Timezone           string   `json:"timezone"`
	IsRecurring        bool     `json:"is_recurring"`
	Recurrence         string   `json:"recurrence"`
	RecurrenceInterval int      `json:"recurrence_interval"`
	MonthWeek          int      `json:"month_week"`
	MonthDay           int      `json:"month_day"`
	Month              int      `json:"month"`
	Enabled            bool     `json:"enabled"`
	DeliveryMode       string   `json:"delivery_mode"`
	DeliveryUserID     string   `json:"delivery_user_id"`
	DeliveryChannelID  string   `json:"delivery_channel_id"`
	DeliveryRootPostID string   `json:"delivery_root_post_id"`
	ActingUserID       string   `json:"acting_user_id"`
	SkillIDs           []string `json:"skill_ids"`
	UpdatedAt          int64    `json:"updated_at"`
}

type setEnabledRequest struct {
	Enabled bool `json:"enabled"`
}

// validateRoutineActingUser restricts acting_user_id to the caller or the
// delivery user until a broader "act as" policy exists.
func (a *API) validateRoutineActingUser(callerID, deliveryUserID, actingUserID string) error {
	if actingUserID == "" || actingUserID == deliveryUserID || actingUserID == callerID {
		return nil
	}
	return fmt.Errorf("%w: acting_user_id must be the caller or delivery user", routines.ErrForbidden)
}

func (a *API) validateRoutineSkills(viewerUserID string, skillIDs []string) error {
	if len(skillIDs) == 0 {
		return nil
	}
	if a.skillsStore == nil {
		return fmt.Errorf("%w: skills unavailable", routines.ErrValidation)
	}
	loader := skills.RoutineTemplateLoader{Store: a.skillsStore}
	for _, id := range skillIDs {
		if err := loader.VisibleTo(id, viewerUserID); err != nil {
			return fmt.Errorf("%w: skill %s is not visible", routines.ErrForbidden, audit.TruncateID(id))
		}
	}
	return nil
}

type routinePreflightRequest struct {
	Prompt         string   `json:"prompt"`
	SkillIDs       []string `json:"skill_ids"`
	DeliveryUserID string   `json:"delivery_user_id"`
	ActingUserID   string   `json:"acting_user_id"`
}

// handlePreflightAgentRoutine validates draft instructions against the agent's
// fire-time auto-run tool catalog (read-only; does not persist).
func (a *API) handlePreflightAgentRoutine(c *gin.Context) {
	agentID, userID, _, ok := a.requireRoutinesManageableAgent(c)
	if !ok {
		return
	}
	if a.conversationsService == nil {
		c.AbortWithError(http.StatusServiceUnavailable, errors.New("conversations service unavailable"))
		return
	}

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, routineMaxRequestBodyBytes)
	var req routinePreflightRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			c.AbortWithError(http.StatusRequestEntityTooLarge, fmt.Errorf("request body too large: %w", err))
			return
		}
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}
	if req.SkillIDs == nil {
		req.SkillIDs = []string{}
	}
	if req.DeliveryUserID == "" {
		req.DeliveryUserID = userID
	}
	if err := a.validateRoutineActingUser(userID, req.DeliveryUserID, req.ActingUserID); err != nil {
		abortRoutineError(c, err)
		return
	}
	if err := a.validateRoutineSkills(userID, req.SkillIDs); err != nil {
		abortRoutineError(c, err)
		return
	}

	result, err := a.conversationsService.PreflightRoutine(c.Request.Context(), conversations.PreflightInput{
		Prompt:         req.Prompt,
		SkillIDs:       req.SkillIDs,
		AgentID:        agentID,
		DeliveryUserID: req.DeliveryUserID,
		ActingUserID:   req.ActingUserID,
		OwnerUserID:    userID,
	})
	if err != nil {
		abortRoutineError(c, err)
		return
	}
	if result.Issues == nil {
		result.Issues = []conversations.PreflightIssue{}
	}
	if result.AutoRunTools == nil {
		result.AutoRunTools = []string{}
	}
	c.JSON(http.StatusOK, result)
}

// handleListAgentRoutines lists Routines for an agent (managers only).
func (a *API) handleListAgentRoutines(c *gin.Context) {
	agentID, _, _, ok := a.requireRoutinesManageableAgent(c)
	if !ok {
		return
	}
	list, err := a.routines().ListByAgent(c.Request.Context(), agentID)
	if err != nil {
		abortRoutineError(c, err)
		return
	}
	c.JSON(http.StatusOK, list)
}

// handleCreateAgentRoutine creates a Routine on an agent.
func (a *API) handleCreateAgentRoutine(c *gin.Context) {
	agentID, userID, _, ok := a.requireRoutinesManageableAgent(c)
	if !ok {
		return
	}
	audit.AddParam(auditRec(c), audit.KeyAgentID, audit.TruncateID(agentID))

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, routineMaxRequestBodyBytes)
	var req routineRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			c.AbortWithError(http.StatusRequestEntityTooLarge, fmt.Errorf("request body too large: %w", err))
			return
		}
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}
	if req.SkillIDs == nil {
		req.SkillIDs = []string{}
	}
	if req.DeliveryMode == "" {
		req.DeliveryMode = routines.DeliveryModeDM
	}
	if req.DeliveryUserID == "" {
		req.DeliveryUserID = userID
	}
	if err := a.validateRoutineActingUser(userID, req.DeliveryUserID, req.ActingUserID); err != nil {
		abortRoutineError(c, err)
		return
	}
	if err := a.validateRoutineSkills(userID, req.SkillIDs); err != nil {
		abortRoutineError(c, err)
		return
	}

	created, err := a.routines().Create(c.Request.Context(), routines.CreateInput{
		Title:              req.Title,
		Prompt:             req.Prompt,
		AgentID:            agentID,
		OwnerUserID:        userID,
		DaysOfWeek:         req.DaysOfWeek,
		TimeOfDay:          req.TimeOfDay,
		Timezone:           req.Timezone,
		IsRecurring:        req.IsRecurring,
		Recurrence:         req.Recurrence,
		RecurrenceInterval: req.RecurrenceInterval,
		MonthWeek:          req.MonthWeek,
		MonthDay:           req.MonthDay,
		Month:              req.Month,
		Enabled:            req.Enabled,
		DeliveryMode:       req.DeliveryMode,
		DeliveryUserID:     req.DeliveryUserID,
		DeliveryChannelID:  req.DeliveryChannelID,
		DeliveryRootPostID: req.DeliveryRootPostID,
		ActingUserID:       req.ActingUserID,
		SkillIDs:           req.SkillIDs,
	})
	if err != nil {
		abortRoutineError(c, err)
		return
	}
	audit.AddParam(auditRec(c), audit.KeyRoutineID, audit.TruncateID(created.ID))
	c.JSON(http.StatusCreated, created)
}

// handleGetAgentRoutine returns one Routine owned by the agent.
func (a *API) handleGetAgentRoutine(c *gin.Context) {
	agentID, _, _, ok := a.requireRoutinesManageableAgent(c)
	if !ok {
		return
	}
	r, err := a.routines().Get(c.Request.Context(), c.Param("routineid"))
	if err != nil {
		abortRoutineError(c, err)
		return
	}
	if r.AgentID != agentID {
		c.AbortWithError(http.StatusNotFound, routines.ErrNotFound)
		return
	}
	c.JSON(http.StatusOK, r)
}

// handleListAgentRoutineRuns returns fire history for one Routine.
func (a *API) handleListAgentRoutineRuns(c *gin.Context) {
	agentID, _, _, ok := a.requireRoutinesManageableAgent(c)
	if !ok {
		return
	}
	list, err := a.routines().ListRuns(c.Request.Context(), agentID, c.Param("routineid"))
	if err != nil {
		abortRoutineError(c, err)
		return
	}
	c.JSON(http.StatusOK, list)
}

// handleGetAgentRoutineRun returns one fire attempt and its conversation log
// when present. Managers may read the log even when they are not the delivery
// user (GET /conversations/:id is owner-only for threadless routine turns).
func (a *API) handleGetAgentRoutineRun(c *gin.Context) {
	agentID, userID, cfg, ok := a.requireRoutinesManageableAgent(c)
	if !ok {
		return
	}
	routineID := c.Param("routineid")
	runID := c.Param("runid")

	run, err := a.routines().GetRun(c.Request.Context(), agentID, routineID, runID)
	if err != nil {
		abortRoutineError(c, err)
		return
	}

	resp := routineRunLogResponse{Run: run}
	if run.ConversationID == "" {
		c.JSON(http.StatusOK, resp)
		return
	}

	botUserID := a.routineBotUserID(agentID, cfg)
	if botUserID == "" {
		c.JSON(http.StatusOK, resp)
		return
	}

	view, histErr := a.history().GetForBotManager(userID, run.ConversationID, botUserID)
	if histErr != nil {
		switch {
		case errors.Is(histErr, store.ErrConversationNotFound):
			// Run row still useful when the conversation was purged.
			c.JSON(http.StatusOK, resp)
		case errors.Is(histErr, conversation.ErrForbidden):
			abortRoutineError(c, routines.ErrForbidden)
		default:
			abortRoutineError(c, histErr)
		}
		return
	}

	conv := conversationResponseFromView(view)
	resp.Conversation = &conv
	c.JSON(http.StatusOK, resp)
}

// handleUpdateAgentRoutine updates a Routine.
func (a *API) handleUpdateAgentRoutine(c *gin.Context) {
	agentID, userID, _, ok := a.requireRoutinesManageableAgent(c)
	if !ok {
		return
	}
	routineID := c.Param("routineid")
	audit.AddParam(auditRec(c), audit.KeyAgentID, audit.TruncateID(agentID))
	audit.AddParam(auditRec(c), audit.KeyRoutineID, audit.TruncateID(routineID))

	current, err := a.routines().Get(c.Request.Context(), routineID)
	if err != nil {
		abortRoutineError(c, err)
		return
	}
	if current.AgentID != agentID {
		c.AbortWithError(http.StatusNotFound, routines.ErrNotFound)
		return
	}

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, routineMaxRequestBodyBytes)
	var req routineRequest
	if bindErr := c.ShouldBindJSON(&req); bindErr != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](bindErr); ok {
			c.AbortWithError(http.StatusRequestEntityTooLarge, fmt.Errorf("request body too large: %w", bindErr))
			return
		}
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid request body: %w", bindErr))
		return
	}
	if req.SkillIDs == nil {
		req.SkillIDs = []string{}
	}
	if req.DeliveryMode == "" {
		req.DeliveryMode = routines.DeliveryModeDM
	}
	if req.DeliveryUserID == "" {
		req.DeliveryUserID = current.DeliveryUserID
	}
	if actingErr := a.validateRoutineActingUser(userID, req.DeliveryUserID, req.ActingUserID); actingErr != nil {
		abortRoutineError(c, actingErr)
		return
	}
	// Fire-time expansion uses the Routine owner; match that visibility check on save.
	if skillErr := a.validateRoutineSkills(current.OwnerUserID, req.SkillIDs); skillErr != nil {
		abortRoutineError(c, skillErr)
		return
	}

	updated, err := a.routines().Update(c.Request.Context(), routineID, routines.UpdateInput{
		Title:              req.Title,
		Prompt:             req.Prompt,
		DaysOfWeek:         req.DaysOfWeek,
		TimeOfDay:          req.TimeOfDay,
		Timezone:           req.Timezone,
		IsRecurring:        req.IsRecurring,
		Recurrence:         req.Recurrence,
		RecurrenceInterval: req.RecurrenceInterval,
		MonthWeek:          req.MonthWeek,
		MonthDay:           req.MonthDay,
		Month:              req.Month,
		DeliveryMode:       req.DeliveryMode,
		DeliveryUserID:     req.DeliveryUserID,
		DeliveryChannelID:  req.DeliveryChannelID,
		DeliveryRootPostID: req.DeliveryRootPostID,
		ActingUserID:       req.ActingUserID,
		SkillIDs:           req.SkillIDs,
		UpdatedAt:          req.UpdatedAt,
	})
	if err != nil {
		abortRoutineError(c, err)
		return
	}
	c.JSON(http.StatusOK, updated)
}

// handleDeleteAgentRoutine soft-deletes a Routine.
func (a *API) handleDeleteAgentRoutine(c *gin.Context) {
	agentID, _, _, ok := a.requireRoutinesManageableAgent(c)
	if !ok {
		return
	}
	routineID := c.Param("routineid")
	audit.AddParam(auditRec(c), audit.KeyAgentID, audit.TruncateID(agentID))
	audit.AddParam(auditRec(c), audit.KeyRoutineID, audit.TruncateID(routineID))

	current, err := a.routines().Get(c.Request.Context(), routineID)
	if err != nil {
		abortRoutineError(c, err)
		return
	}
	if current.AgentID != agentID {
		c.AbortWithError(http.StatusNotFound, routines.ErrNotFound)
		return
	}
	if err := a.routines().Delete(c.Request.Context(), routineID); err != nil {
		abortRoutineError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// handleSetAgentRoutineEnabled pauses or resumes a Routine.
func (a *API) handleSetAgentRoutineEnabled(c *gin.Context) {
	agentID, _, _, ok := a.requireRoutinesManageableAgent(c)
	if !ok {
		return
	}
	routineID := c.Param("routineid")
	audit.AddParam(auditRec(c), audit.KeyAgentID, audit.TruncateID(agentID))
	audit.AddParam(auditRec(c), audit.KeyRoutineID, audit.TruncateID(routineID))

	current, err := a.routines().Get(c.Request.Context(), routineID)
	if err != nil {
		abortRoutineError(c, err)
		return
	}
	if current.AgentID != agentID {
		c.AbortWithError(http.StatusNotFound, routines.ErrNotFound)
		return
	}

	var req setEnabledRequest
	if bindErr := c.ShouldBindJSON(&req); bindErr != nil {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid request body: %w", bindErr))
		return
	}
	updated, err := a.routines().SetEnabled(c.Request.Context(), routineID, req.Enabled)
	if err != nil {
		abortRoutineError(c, err)
		return
	}
	c.JSON(http.StatusOK, updated)
}

// handleRunAgentRoutine fires a Routine immediately (⋯ Run Routine now).
func (a *API) handleRunAgentRoutine(c *gin.Context) {
	agentID, _, _, ok := a.requireRoutinesManageableAgent(c)
	if !ok {
		return
	}
	routineID := c.Param("routineid")
	audit.AddParam(auditRec(c), audit.KeyAgentID, audit.TruncateID(agentID))
	audit.AddParam(auditRec(c), audit.KeyRoutineID, audit.TruncateID(routineID))

	current, err := a.routines().Get(c.Request.Context(), routineID)
	if err != nil {
		abortRoutineError(c, err)
		return
	}
	if current.AgentID != agentID {
		abortRoutineError(c, routines.ErrNotFound)
		return
	}

	updated, err := a.routines().RunNow(c.Request.Context(), routineID)
	if err != nil {
		abortRoutineError(c, err)
		return
	}
	c.JSON(http.StatusOK, updated)
}

// handleCancelAgentRoutineRun cancels a Routine's running fire. The run is
// recorded as failed with reason canceled.
func (a *API) handleCancelAgentRoutineRun(c *gin.Context) {
	agentID, _, _, ok := a.requireRoutinesManageableAgent(c)
	if !ok {
		return
	}
	routineID := c.Param("routineid")
	audit.AddParam(auditRec(c), audit.KeyAgentID, audit.TruncateID(agentID))
	audit.AddParam(auditRec(c), audit.KeyRoutineID, audit.TruncateID(routineID))

	updated, err := a.routines().CancelRun(c.Request.Context(), agentID, routineID)
	if err != nil {
		abortRoutineError(c, err)
		return
	}
	c.JSON(http.StatusOK, updated)
}
