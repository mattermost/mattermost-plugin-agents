// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/agents"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
)

func parseVersionNumber(raw string) (int, bool) {
	value, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || value < 1 {
		return 0, false
	}
	return int(value), true
}

func parsePositiveIntQuery(c *gin.Context, name string, fallback int) (int, bool) {
	raw, present := c.GetQuery(name)
	if !present {
		return fallback, true
	}
	value, ok := parseVersionNumber(raw)
	if !ok {
		abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("invalid %s %q: must be a positive integer", name, raw))
		return 0, false
	}
	return value, true
}

func parseAgentVersionParam(c *gin.Context) (int, bool) {
	raw := c.Param("version")
	version, ok := parseVersionNumber(raw)
	if !ok {
		abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("invalid version %q: must be a positive integer", raw))
		return 0, false
	}
	return version, true
}

// handleListAgentVersions handles GET /agents/:agentid/versions.
func (a *API) handleListAgentVersions(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	agentID := c.Param("agentid")

	before, ok := parsePositiveIntQuery(c, "before", 0)
	if !ok {
		return
	}
	limit, ok := parsePositiveIntQuery(c, "limit", agents.DefaultVersionPageSize)
	if !ok {
		return
	}

	page, err := a.domain().Agents.ListVersions(c.Request.Context(), userID, agentID, before, limit)
	if err != nil {
		abortAgentDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}

// handleGetAgentVersion handles GET /agents/:agentid/versions/:version.
func (a *API) handleGetAgentVersion(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	agentID := c.Param("agentid")

	version, ok := parseAgentVersionParam(c)
	if !ok {
		return
	}

	detail, err := a.domain().Agents.GetVersion(c.Request.Context(), userID, agentID, version)
	if err != nil {
		abortAgentDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, detail)
}

// handleRestoreAgentVersion handles POST /agents/:agentid/versions/:version/restore.
func (a *API) handleRestoreAgentVersion(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	agentID := c.Param("agentid")
	audit.AddParam(auditRec(c), audit.KeyAgentID, audit.TruncateID(agentID))

	version, ok := parseAgentVersionParam(c)
	if !ok {
		return
	}

	updated, err := a.domain().Agents.RestoreVersion(c.Request.Context(), userID, agentID, version)
	if err != nil {
		abortAgentDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, updated)
}

// DeleteAgentVersionsRequest is the JSON body for DELETE /agents/:agentid/versions.
type DeleteAgentVersionsRequest struct {
	Versions []int `json:"versions"`
	All      bool  `json:"all"`
}

type deleteAgentVersionsResponse struct {
	Deleted int64 `json:"deleted"`
}

// handleDeleteAgentVersions handles DELETE /agents/:agentid/versions.
func (a *API) handleDeleteAgentVersions(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	agentID := c.Param("agentid")
	audit.AddParam(auditRec(c), audit.KeyAgentID, audit.TruncateID(agentID))

	mgr := a.domain().Agents
	if _, err := mgr.LoadManageable(c.Request.Context(), agentID, userID, "not authorized to modify this agent", nil); err != nil {
		abortAgentDomainError(c, err)
		return
	}

	var req DeleteAgentVersionsRequest
	if !bindAgentRequestJSON(c, &req) {
		return
	}

	deleted, err := mgr.DeleteVersionsPrechecked(c.Request.Context(), agentID, req.Versions, req.All)
	if err != nil {
		abortAgentDomainError(c, err)
		return
	}
	c.JSON(http.StatusOK, deleteAgentVersionsResponse{Deleted: deleted})
}
