// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost/server/public/model"
)

// Identity fields (ID, Type, Version, Active) are always overwritten from the
// route, never trusted from the body.

func abortPolicyRequest(c *gin.Context, err error) {
	var appErr *model.AppError
	switch {
	case errors.Is(err, accesscontrol.ErrPolicyNotFound):
		abortAgentRequest(c, http.StatusNotFound, err)
	case errors.Is(err, accesscontrol.ErrAccessDenied):
		abortAgentRequest(c, http.StatusForbidden, err)
	case errors.As(err, &appErr) && appErr.StatusCode >= http.StatusBadRequest && appErr.StatusCode < http.StatusInternalServerError:
		abortAgentRequest(c, appErr.StatusCode, err)
	default:
		abortAgentRequest(c, http.StatusInternalServerError, err)
	}
}

// Legacy non-26-char resource IDs can never carry an access policy: the
// checker short-circuits them to a no_policy decision and the server's policy
// APIs reject them. The gates below keep the upstream 400 from surfacing as a
// UI load failure.

// policyReadableID: an invalid resource ID means the policy cannot exist (404).
func policyReadableID(c *gin.Context, resourceID string) bool {
	if model.IsValidId(resourceID) {
		return true
	}
	abortPolicyRequest(c, accesscontrol.ErrPolicyNotFound)
	return false
}

// policyWritableID: writes against an invalid resource ID get an explicit 400
// instead of a confusing upstream error.
func policyWritableID(c *gin.Context, resourceID string) bool {
	if model.IsValidId(resourceID) {
		return true
	}
	abortAgentRequest(c, http.StatusBadRequest, errors.New("resource has a legacy ID that cannot carry an access policy"))
	return false
}

func validPolicyResourceType(t string) bool {
	switch t {
	case accesscontrol.ResourceTypeAgent, accesscontrol.ResourceTypeService, accesscontrol.ResourceTypeMCP:
		return true
	}
	return false
}

func bindCappedJSONBody(c *gin.Context, out any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, MaxAgentRequestBodyBytes)
	if err := c.ShouldBindJSON(out); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			abortAgentRequest(c, http.StatusRequestEntityTooLarge, fmt.Errorf("request body too large: %w", err))
			return false
		}
		abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return false
	}
	return true
}

func bindPolicyBody(c *gin.Context) *model.AccessControlPolicy {
	var policy model.AccessControlPolicy
	if !bindCappedJSONBody(c, &policy) {
		return nil
	}
	return &policy
}

func (a *API) loadManagedAgent(c *gin.Context) *llm.BotConfig {
	userID := c.GetHeader("Mattermost-User-Id")
	agentID := c.Param("agentid")

	cfg, err := a.agentStore.GetAgent(agentID)
	if err != nil {
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to get agent: %w", err))
		return nil
	}
	if cfg == nil {
		c.AbortWithStatus(http.StatusNotFound)
		return nil
	}
	if !a.canManageAgent(cfg, userID) {
		abortAgentRequest(c, http.StatusForbidden, errors.New("not authorized to manage this agent's access policy"))
		return nil
	}
	return cfg
}

func auditPolicyMutation(c *gin.Context, resourceType, resourceID string) {
	audit.AddParam(auditRec(c), audit.KeyABACResourceType, resourceType)
	audit.AddParam(auditRec(c), audit.KeyABACResourceID, audit.TruncateID(resourceID))
}

func (a *API) handleGetAgentPolicy(c *gin.Context) {
	cfg := a.loadManagedAgent(c)
	if cfg == nil {
		return
	}
	if !policyReadableID(c, cfg.ID) {
		return
	}
	policy, err := a.accessChecker.GetPolicy(c.Request.Context(), cfg.ID)
	if err != nil {
		abortPolicyRequest(c, err)
		return
	}
	c.JSON(http.StatusOK, policy)
}

func (a *API) handlePutAgentPolicy(c *gin.Context) {
	if !a.requireCapability(c, enterprise.CapAttributeBasedAccess) {
		return
	}
	userID := c.GetHeader("Mattermost-User-Id")
	// Identify the target early so 400/404/403 fail records carry it.
	auditPolicyMutation(c, accesscontrol.ResourceTypeAgent, c.Param("agentid"))

	// The body is read before the agent is loaded so the access check runs
	// against the agent as it is once the whole request has arrived.
	policy := bindPolicyBody(c)
	if policy == nil {
		return
	}
	cfg := a.loadManagedAgent(c)
	if cfg == nil {
		return
	}
	if serviceAccountPolicyWriteNeedsAdmin(cfg) && !a.canManageServiceAccounts(userID) {
		abortAgentRequest(c, http.StatusForbidden, errServiceAccountAuthRequiresAdmin)
		return
	}
	if !policyWritableID(c, cfg.ID) {
		return
	}
	saved, err := a.accessChecker.SavePolicy(c.Request.Context(), userID, accesscontrol.ResourceTypeAgent, cfg.ID, cfg.DisplayName, policy)
	if err != nil {
		abortPolicyRequest(c, err)
		return
	}
	c.JSON(http.StatusOK, saved)
}

func (a *API) handleDeleteAgentPolicy(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	cfg := a.loadManagedAgent(c)
	if cfg == nil {
		return
	}
	auditPolicyMutation(c, accesscontrol.ResourceTypeAgent, cfg.ID)
	if serviceAccountPolicyWriteNeedsAdmin(cfg) && !a.canManageServiceAccounts(userID) {
		abortAgentRequest(c, http.StatusForbidden, errServiceAccountAuthRequiresAdmin)
		return
	}
	if !policyWritableID(c, cfg.ID) {
		return
	}
	if err := a.accessChecker.DeletePolicy(c.Request.Context(), userID, accesscontrol.ResourceTypeAgent, cfg.ID); err != nil {
		abortPolicyRequest(c, err)
		return
	}
	c.Status(http.StatusOK)
}

// Existence doubles as the ID-validity gate: policies cannot be written against nonexistent resources.
func (a *API) resolveServiceForPolicy(c *gin.Context) *llm.ServiceConfig {
	serviceID := c.Param("serviceid")
	cfg, ok := a.loadPluginConfigForAgents(c)
	if !ok {
		return nil
	}
	for i := range cfg.Services {
		if cfg.Services[i].ID == serviceID {
			return &cfg.Services[i]
		}
	}
	c.AbortWithStatus(http.StatusNotFound)
	return nil
}

func (a *API) handleGetServicePolicy(c *gin.Context) {
	svc := a.resolveServiceForPolicy(c)
	if svc == nil {
		return
	}
	if !policyReadableID(c, svc.ID) {
		return
	}
	policy, err := a.accessChecker.GetPolicy(c.Request.Context(), svc.ID)
	if err != nil {
		abortPolicyRequest(c, err)
		return
	}
	c.JSON(http.StatusOK, policy)
}

func (a *API) handlePutServicePolicy(c *gin.Context) {
	if !a.requireCapability(c, enterprise.CapAttributeBasedAccess) {
		return
	}
	userID := c.GetHeader("Mattermost-User-Id")
	svc := a.resolveServiceForPolicy(c)
	if svc == nil {
		return
	}
	auditPolicyMutation(c, accesscontrol.ResourceTypeService, svc.ID)
	if !policyWritableID(c, svc.ID) {
		return
	}
	policy := bindPolicyBody(c)
	if policy == nil {
		return
	}
	saved, err := a.accessChecker.SavePolicy(c.Request.Context(), userID, accesscontrol.ResourceTypeService, svc.ID, svc.Name, policy)
	if err != nil {
		abortPolicyRequest(c, err)
		return
	}
	c.JSON(http.StatusOK, saved)
}

func (a *API) handleDeleteServicePolicy(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	svc := a.resolveServiceForPolicy(c)
	if svc == nil {
		return
	}
	auditPolicyMutation(c, accesscontrol.ResourceTypeService, svc.ID)
	if !policyWritableID(c, svc.ID) {
		return
	}
	if err := a.accessChecker.DeletePolicy(c.Request.Context(), userID, accesscontrol.ResourceTypeService, svc.ID); err != nil {
		abortPolicyRequest(c, err)
		return
	}
	c.Status(http.StatusOK)
}

// Embedded/plugin entries return a synthetic MCPServerConfig so handlers can reuse ID/Name.
func (a *API) resolveMCPServerForPolicy(c *gin.Context) *config.MCPServerConfig {
	serverID := c.Param("serverid")
	cfg, ok := a.loadPluginConfigForAgents(c)
	if !ok {
		return nil
	}
	for i := range cfg.MCP.Servers {
		if cfg.MCP.Servers[i].ID == serverID {
			return &cfg.MCP.Servers[i]
		}
	}
	if cfg.MCP.EmbeddedServer.ID != "" && cfg.MCP.EmbeddedServer.ID == serverID {
		return &config.MCPServerConfig{
			ID:   cfg.MCP.EmbeddedServer.ID,
			Name: mcp.EmbeddedServerName,
		}
	}
	for i := range cfg.MCP.PluginServers {
		ps := &cfg.MCP.PluginServers[i]
		if ps.ID != serverID {
			continue
		}
		name := ps.Name
		if name == "" {
			name = ps.PluginID
		}
		return &config.MCPServerConfig{
			ID:   ps.ID,
			Name: name,
		}
	}
	c.AbortWithStatus(http.StatusNotFound)
	return nil
}

func (a *API) handleGetMCPPolicy(c *gin.Context) {
	server := a.resolveMCPServerForPolicy(c)
	if server == nil {
		return
	}
	if !policyReadableID(c, server.ID) {
		return
	}
	policy, err := a.accessChecker.GetPolicy(c.Request.Context(), server.ID)
	if err != nil {
		abortPolicyRequest(c, err)
		return
	}
	c.JSON(http.StatusOK, policy)
}

func (a *API) handlePutMCPPolicy(c *gin.Context) {
	if !a.requireCapability(c, enterprise.CapAttributeBasedAccess) {
		return
	}
	userID := c.GetHeader("Mattermost-User-Id")
	server := a.resolveMCPServerForPolicy(c)
	if server == nil {
		return
	}
	auditPolicyMutation(c, accesscontrol.ResourceTypeMCP, server.ID)
	if !policyWritableID(c, server.ID) {
		return
	}
	policy := bindPolicyBody(c)
	if policy == nil {
		return
	}
	saved, err := a.accessChecker.SavePolicy(c.Request.Context(), userID, accesscontrol.ResourceTypeMCP, server.ID, server.Name, policy)
	if err != nil {
		abortPolicyRequest(c, err)
		return
	}
	c.JSON(http.StatusOK, saved)
}

func (a *API) handleDeleteMCPPolicy(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	server := a.resolveMCPServerForPolicy(c)
	if server == nil {
		return
	}
	auditPolicyMutation(c, accesscontrol.ResourceTypeMCP, server.ID)
	if !policyWritableID(c, server.ID) {
		return
	}
	if err := a.accessChecker.DeletePolicy(c.Request.Context(), userID, accesscontrol.ResourceTypeMCP, server.ID); err != nil {
		abortPolicyRequest(c, err)
		return
	}
	c.Status(http.StatusOK)
}

// canAuthorAgentCEL reports whether userID may author an agent access policy:
// manage_own_agent / manage_others_agent / manage_system, or ?agent_id= plus
// canManageAgent. Mirrors "anyone can create a channel" for agents.
func (a *API) canAuthorAgentCEL(c *gin.Context, userID string) bool {
	if a.canConfigureAgentServices(userID) {
		return true
	}
	if agentID := c.Query("agent_id"); agentID != "" {
		cfg, err := a.agentStore.GetAgent(agentID)
		if err == nil && cfg != nil && a.canManageAgent(cfg, userID) {
			return true
		}
	}
	return false
}

// celRouteAuthzRequired: schema/lint editor routes (check, visual_ast,
// autocomplete). /cel/test uses canAuthorCELTest instead. Users with read/write
// access to the plugin configuration author service and MCP server policies
// there, and the editor renders through these routes.
func (a *API) celRouteAuthzRequired(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	if a.canAuthorAgentCEL(c, userID) || a.settingsAccessLevel(userID) == config.SettingsAccessWrite {
		c.Next()
		return
	}
	abortAgentRequest(c, http.StatusForbidden, errors.New("not authorized to use the access policy editor"))
}

// canAuthorCELTest: people who could save that policy may Test it. Agent
// policies are authorable by agent managers; service/MCP policies are /admin
// CRUD, so system admins and users with read/write settings access.
func (a *API) canAuthorCELTest(c *gin.Context, userID, resourceType string) bool {
	switch resourceType {
	case accesscontrol.ResourceTypeAgent:
		return a.canAuthorAgentCEL(c, userID)
	case accesscontrol.ResourceTypeService, accesscontrol.ResourceTypeMCP:
		return a.settingsAccessLevel(userID) == config.SettingsAccessWrite
	default:
		return false
	}
}

type celExpressionRequest struct {
	ResourceType string `json:"resource_type"`
	Expression   string `json:"expression"`
}

func (a *API) bindCELExpressionRequest(c *gin.Context) *celExpressionRequest {
	var req celExpressionRequest
	if !bindCappedJSONBody(c, &req) {
		return nil
	}
	if !validPolicyResourceType(req.ResourceType) {
		abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("invalid resource_type %q", req.ResourceType))
		return nil
	}
	return &req
}

func (a *API) handleCELCheck(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	req := a.bindCELExpressionRequest(c)
	if req == nil {
		return
	}
	celErrors, err := a.accessChecker.CheckExpression(c.Request.Context(), userID, req.ResourceType, req.Expression)
	if err != nil {
		abortPolicyRequest(c, err)
		return
	}
	if celErrors == nil {
		celErrors = []model.CELExpressionError{}
	}
	c.JSON(http.StatusOK, celErrors)
}

type celTestRequest struct {
	ResourceType string `json:"resource_type"`
	Expression   string `json:"expression"`
	Term         string `json:"term"`
	After        string `json:"after"`
	Limit        int    `json:"limit"`
}

func (a *API) handleCELTest(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	var req celTestRequest
	if !bindCappedJSONBody(c, &req) {
		return
	}
	if !validPolicyResourceType(req.ResourceType) {
		abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("invalid resource_type %q", req.ResourceType))
		return
	}
	if !a.canAuthorCELTest(c, userID, req.ResourceType) {
		abortAgentRequest(c, http.StatusForbidden, errors.New("not authorized to test this access policy expression"))
		return
	}

	// Core Channel Settings: ManageSystem skips self-inclusion and gets the
	// unrestricted match list. Delegated authors must match the expression
	// first; a failed self-check returns an empty list (not 403), then a
	// successful check still dumps every match, not self-only.
	if !isSystemAdmin(a.pluginAPI, userID) {
		matches, err := a.accessChecker.RequesterMatchesExpression(c.Request.Context(), userID, req.ResourceType, req.Expression)
		if err != nil {
			abortPolicyRequest(c, err)
			return
		}
		if !matches {
			c.JSON(http.StatusOK, &model.AccessControlPolicyTestResponse{
				Users: []*model.User{},
				Total: 0,
			})
			return
		}
	}

	result, err := a.accessChecker.TestExpression(c.Request.Context(), userID, req.ResourceType, req.Expression, req.Term, req.After, req.Limit)
	if err != nil {
		abortPolicyRequest(c, err)
		return
	}
	// Plugin RPC (gob) turns an empty users slice into nil; JSON would then
	// emit "users": null and crash the host TestResultsModal on spread.
	if result != nil {
		if result.Users == nil {
			result.Users = []*model.User{}
		}
		a.sanitizeUsersForHTTPResponse(result.Users, userID)
	}
	c.JSON(http.StatusOK, result)
}

// sanitizeUsersForHTTPResponse applies core's profile sanitization to users
// returned over HTTP. Mirrors App.SanitizeProfile: options from
// Config.GetSanitizeOptions, with email/fullname/authservice forced on for
// PermissionManageSystem. auth_data is never opted in, so Sanitize blanks it
// for everyone.
func (a *API) sanitizeUsersForHTTPResponse(users []*model.User, actingUserID string) {
	asAdmin := isSystemAdmin(a.pluginAPI, actingUserID)
	options := a.userProfileSanitizeOptions(asAdmin)
	for _, user := range users {
		if user == nil {
			continue
		}
		user.SanitizeProfile(options, asAdmin)
	}
}

// userProfileSanitizeOptions mirrors core App.GetSanitizeOptions: privacy
// ShowEmailAddress/ShowFullName, plus email/fullname/authservice for sysadmins.
func (a *API) userProfileSanitizeOptions(asAdmin bool) map[string]bool {
	options := map[string]bool{
		"email":    false,
		"fullname": false,
	}
	if cfg := a.pluginAPI.Configuration.GetConfig(); cfg != nil &&
		cfg.PrivacySettings.ShowEmailAddress != nil &&
		cfg.PrivacySettings.ShowFullName != nil {
		options = cfg.GetSanitizeOptions()
	}
	if asAdmin {
		options["email"] = true
		options["fullname"] = true
		options["authservice"] = true
	}
	return options
}

func (a *API) handleCELAutocompleteFields(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	after := c.Query("after")
	limit := 0
	if raw := c.Query("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("invalid limit %q", raw))
			return
		}
		limit = parsed
	}
	fields, err := a.accessChecker.FieldsAutocomplete(c.Request.Context(), userID, after, limit)
	if err != nil {
		abortPolicyRequest(c, err)
		return
	}
	if fields == nil {
		fields = []*model.PropertyField{}
	}
	c.JSON(http.StatusOK, fields)
}

func (a *API) handleCELVisualAST(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	req := a.bindCELExpressionRequest(c)
	if req == nil {
		return
	}
	ast, err := a.accessChecker.VisualAST(c.Request.Context(), userID, req.ResourceType, req.Expression)
	if err != nil {
		abortPolicyRequest(c, err)
		return
	}
	c.JSON(http.StatusOK, ast)
}

type ABACStatusResponse struct {
	Available bool `json:"available"`
}

// handleABACStatus: the webapp hides all policy UI when ABAC is not available.
func (a *API) handleABACStatus(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	c.JSON(http.StatusOK, ABACStatusResponse{
		Available: a.accessChecker.IsAvailable(c.Request.Context(), userID),
	})
}
