// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/agents"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
)

// WebsocketEventBotsInvalidate is the event name for PublishWebSocketEvent (webapp: custom_mattermost-ai_<name>).
const WebsocketEventBotsInvalidate = agents.WebsocketEventBotsInvalidate

// WebsocketEventMCPConnectionUpdated is the event name for user-scoped MCP OAuth connection updates (webapp: custom_mattermost-ai_<name>).
const WebsocketEventMCPConnectionUpdated = "mcp_connection_updated"

// MaxAgentRequestBodyBytes caps agent create/update JSON bodies.
const MaxAgentRequestBodyBytes = 2 << 20 // 2 MiB

// maxAvatarRequestBodyBytes caps agent avatar upload bodies: the 10 MB image
// plus room for the multipart framing.
const maxAvatarRequestBodyBytes = 11 << 20

// AgentActiveCountHeader is returned on GET /agents when agents are capped so the
// webapp can gate creation against the server-wide combined pool.
const AgentActiveCountHeader = "X-Agent-Active-Count"

type agentErrorResponse struct {
	Error string         `json:"error"`
	Code  agentErrorCode `json:"code,omitempty"`
}

type agentErrorCode string

const (
	agentErrorUsernameTaken                agentErrorCode = "username_taken"
	agentErrorUsernameHeldByDeactivatedBot agentErrorCode = "username_held_by_deactivated_bot"
	agentErrorAgentModified                agentErrorCode = "agent_modified"
)

// AgentRequestFields, CreateAgentRequest, UpdateAgentRequest, and ServiceInfo
// alias the canonical domain types in package agents.
type (
	AgentRequestFields = agents.Fields
	CreateAgentRequest = agents.CreateInput
	UpdateAgentRequest = agents.UpdateInput
	ServiceInfo        = agents.ProviderInfo
)

var errServiceAccountAuthRequiresAdmin = agents.ErrServiceAccountAuthRequiresAdmin

func abortAgentRequest(c *gin.Context, status int, err error) {
	_ = c.Error(err)
	publicMsg := err.Error()
	if status >= http.StatusInternalServerError {
		publicMsg = "internal server error"
	}
	c.AbortWithStatusJSON(status, agentErrorResponse{Error: publicMsg})
}

func abortAgentRequestWithCode(c *gin.Context, status int, code agentErrorCode, err error) {
	_ = c.Error(err)
	c.AbortWithStatusJSON(status, agentErrorResponse{Error: err.Error(), Code: code})
}

// abortAgentDomainError maps domain errors from package agents to HTTP responses.
func abortAgentDomainError(c *gin.Context, err error) {
	if _, ok := errors.AsType[*enterprise.LicenseError](err); ok {
		abortNotLicensed(c, err)
		return
	}
	switch {
	case errors.Is(err, agents.ErrUsernameHeldByDeactivatedBot):
		abortAgentRequestWithCode(c, http.StatusConflict, agentErrorUsernameHeldByDeactivatedBot, err)
	case errors.Is(err, agents.ErrUsernameTaken):
		abortAgentRequestWithCode(c, http.StatusConflict, agentErrorUsernameTaken, err)
	case errors.Is(err, agents.ErrAgentModified):
		abortAgentRequestWithCode(c, http.StatusConflict, agentErrorAgentModified, err)
	case errors.Is(err, agents.ErrConflict):
		abortAgentRequest(c, http.StatusConflict, err)
	case errors.Is(err, agents.ErrNotFound):
		c.AbortWithStatus(http.StatusNotFound)
	case errors.Is(err, agents.ErrVersionNotFound), errors.Is(err, accesscontrol.ErrPolicyNotFound):
		abortAgentRequest(c, http.StatusNotFound, err)
	case errors.Is(err, agents.ErrForbidden), errors.Is(err, accesscontrol.ErrAccessDenied):
		abortAgentRequest(c, http.StatusForbidden, err)
	case errors.Is(err, agents.ErrValidation), errors.Is(err, accesscontrol.ErrABACUnavailable):
		abortAgentRequest(c, http.StatusBadRequest, err)
	default:
		if appErr, ok := errors.AsType[*model.AppError](err); ok && appErr.StatusCode >= http.StatusBadRequest && appErr.StatusCode < http.StatusInternalServerError {
			abortAgentRequest(c, appErr.StatusCode, err)
			return
		}
		abortAgentRequest(c, http.StatusInternalServerError, err)
	}
}

func bindAgentRequestJSON(c *gin.Context, dst any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, MaxAgentRequestBodyBytes)
	if err := c.ShouldBindJSON(dst); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			abortAgentRequest(c, http.StatusRequestEntityTooLarge, fmt.Errorf("request body too large: %w", err))
			return false
		}
		abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return false
	}
	return true
}

// loadPluginConfigForAgents loads plugin config; used by api_access_control.go.
func (a *API) loadPluginConfigForAgents(c *gin.Context) (*config.Config, bool) {
	cfg, err := a.configStore.GetConfig()
	if err != nil {
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to read config: %w", err))
		return nil, false
	}
	if cfg == nil {
		abortAgentRequest(c, http.StatusInternalServerError, errors.New("no plugin configuration available"))
		return nil, false
	}
	return cfg, true
}

// handleCreateAgent handles POST /agents.
func (a *API) handleCreateAgent(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	mgr := a.domain().Agents

	if err := mgr.CheckCreateAllowed(userID); err != nil {
		abortAgentDomainError(c, err)
		return
	}

	var req CreateAgentRequest
	if !bindAgentRequestJSON(c, &req) {
		return
	}

	agent, err := mgr.CreatePrechecked(c.Request.Context(), userID, req)
	if err != nil {
		abortAgentDomainError(c, err)
		return
	}
	c.JSON(http.StatusCreated, agent)
}

// handleListAgents handles GET /agents.
func (a *API) handleListAgents(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")

	res, err := a.domain().Agents.List(c.Request.Context(), userID)
	if err != nil {
		abortAgentDomainError(c, err)
		return
	}
	if res.HasActiveCap {
		c.Header(AgentActiveCountHeader, strconv.Itoa(res.ActiveCount))
	}
	c.JSON(http.StatusOK, res.Items)
}

// handleGetAgent handles GET /agents/:agentid.
func (a *API) handleGetAgent(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	agentID := c.Param("agentid")

	cfg, err := a.domain().Agents.Get(c.Request.Context(), userID, agentID)
	if err != nil {
		abortAgentDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, cfg)
}

// handleUpdateAgent handles PUT /agents/:agentid (full replace).
func (a *API) handleUpdateAgent(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	agentID := c.Param("agentid")
	audit.AddParam(auditRec(c), audit.KeyAgentID, audit.TruncateID(agentID))

	mgr := a.domain().Agents
	cfg, err := mgr.LoadManageable(c.Request.Context(), agentID, userID, "not authorized to modify this agent", nil)
	if err != nil {
		abortAgentDomainError(c, err)
		return
	}

	var req UpdateAgentRequest
	if !bindAgentRequestJSON(c, &req) {
		return
	}

	updated, err := mgr.UpdateLoaded(c.Request.Context(), userID, cfg, req, store.AgentVersionMeta{
		ActorID: userID,
		Source:  store.AgentVersionSourceUpdate,
	})
	if err != nil {
		abortAgentDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, updated)
}

// handleDeleteAgent handles DELETE /agents/:agentid.
func (a *API) handleDeleteAgent(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	agentID := c.Param("agentid")

	_, deactivateErr, err := a.domain().Agents.Delete(c.Request.Context(), userID, agentID)
	if err != nil {
		abortAgentDomainError(c, err)
		return
	}
	if deactivateErr != nil {
		_ = c.Error(fmt.Errorf("failed to deactivate bot: %w", deactivateErr))
	}
	c.Status(http.StatusOK)
}

// handleUploadAgentAvatar handles POST /agents/:agentid/avatar.
func (a *API) handleUploadAgentAvatar(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	agentID := c.Param("agentid")
	audit.AddParam(auditRec(c), audit.KeyAgentID, audit.TruncateID(agentID))

	cfg, err := a.domain().Agents.LoadManageable(c.Request.Context(), agentID, userID, "not authorized to modify this agent", nil)
	if err != nil {
		abortAgentDomainError(c, err)
		return
	}

	const maxAvatarSize = 10 << 20 // 10 MB
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxAvatarRequestBodyBytes)
	file, header, err := c.Request.FormFile("image")
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			abortAgentRequest(c, http.StatusRequestEntityTooLarge, errors.New("image file too large (max 10MB)"))
			return
		}
		abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("missing or invalid image file: %w", err))
		return
	}
	defer file.Close()

	if header.Size > maxAvatarSize {
		abortAgentRequest(c, http.StatusRequestEntityTooLarge, errors.New("image file too large (max 10MB)"))
		return
	}

	limitedReader := io.LimitReader(file, maxAvatarSize+1)
	imageBytes, err := io.ReadAll(limitedReader)
	if err != nil {
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to read image: %w", err))
		return
	}
	if len(imageBytes) > maxAvatarSize {
		abortAgentRequest(c, http.StatusRequestEntityTooLarge, errors.New("image file too large (max 10MB)"))
		return
	}

	if err := a.pluginAPI.User.SetProfileImage(cfg.BotUserID, bytes.NewReader(imageBytes)); err != nil {
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to set profile image: %w", err))
		return
	}

	c.Status(http.StatusOK)
}

func (a *API) canBypassServicePolicies(userID string) bool {
	return a.domain().Agents.ACL.CanBypassServicePolicies(userID)
}

// handleListServices handles GET /services (non-secret fields only).
func (a *API) handleListServices(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")

	services, err := a.domain().Agents.ListProviders(c.Request.Context(), userID)
	if err != nil {
		abortAgentDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, services)
}

// FetchModelsForServiceRequest is the JSON body for POST /agents/models/fetch.
type FetchModelsForServiceRequest struct {
	ServiceID string `json:"serviceID" binding:"required"`
}

// handleFetchModelsForService handles POST /agents/models/fetch.
func (a *API) handleFetchModelsForService(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	mgr := a.domain().Agents
	if !mgr.ACL.CanConfigureServices(userID) {
		abortAgentRequest(c, http.StatusForbidden, errors.New("user does not have permission to fetch models"))
		return
	}

	var req FetchModelsForServiceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}

	models, err := mgr.ListProviderModelsPrechecked(c.Request.Context(), userID, req.ServiceID)
	if err != nil {
		abortAgentDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, models)
}
