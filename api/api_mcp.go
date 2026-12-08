// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmtools"
	"github.com/mattermost/mattermost/server/public/model"
)

// UserMCPToolsResponse is the top-level response for GET /mcp/tools.
type UserMCPToolsResponse struct {
	Servers []UserMCPServerInfo `json:"servers"`
}

// UserMCPServerInfo describes a single MCP server and its visible tools.
type UserMCPServerInfo struct {
	Name                     string            `json:"name"`
	ServerOrigin             string            `json:"serverOrigin"`
	Kind                     string            `json:"kind"`
	Authenticated            bool              `json:"authenticated"`
	NeedsOAuth               bool              `json:"needsOAuth"`
	AuthEmail                string            `json:"authEmail,omitempty"`
	AuthURL                  string            `json:"authURL,omitempty"`
	ServiceAccountConfigured bool              `json:"serviceAccountConfigured"`
	Tools                    []UserMCPToolInfo `json:"tools"`
}

// UserMCPToolInfo describes a single tool within a server response.
type UserMCPToolInfo struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	Enabled      bool   `json:"enabled"`
	Policy       string `json:"policy"`
	InputSchema  any    `json:"inputSchema,omitempty"`
	ReadOnlyHint bool   `json:"readOnlyHint,omitempty"`
}

const (
	mcpToolsCatalogServiceAccount = "service_account"
	mcpToolsPurposeAgentConfig    = "agent_config"
)

// resolveMCPToolsRequest parses the query parameters shared by GET /mcp/tools
// and POST /mcp/tools/refresh and returns the resulting CatalogRequest.
func (a *API) resolveMCPToolsRequest(c *gin.Context, userID string) (mcp.CatalogRequest, bool) {
	purpose := c.Query("purpose")
	if purpose != "" && purpose != mcpToolsPurposeAgentConfig {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("purpose must be empty or %s", mcpToolsPurposeAgentConfig))
		return mcp.CatalogRequest{}, false
	}
	req, ok := a.resolveMCPToolsCatalog(c, userID)
	if !ok {
		return mcp.CatalogRequest{}, false
	}
	req.IgnoreAccessPolicy = purpose == mcpToolsPurposeAgentConfig && a.canBypassServicePolicies(userID)
	req.IncludeDisabledTools = purpose == mcpToolsPurposeAgentConfig
	return req, true
}

// handleGetUserMCPTools returns MCP tools grouped by server.
//
// The default user catalog deliberately passes the widest ToolSelection so it
// shows every admin-enabled server, including servers no agent has allowlisted.
// Pass catalog=service_account to preview the service-account catalog an agent
// actually uses at runtime. agent_id is required unless the caller is a system
// admin creating an agent that does not exist yet. Pass purpose=agent_config
// from the agent editor: system admins then also see servers whose access
// policy denies them, as GET /services shows them every service, and disabled
// tools are kept (with enabled=false) so authors can see why a tool is off.
func (a *API) handleGetUserMCPTools(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	req, ok := a.resolveMCPToolsRequest(c, userID)
	if !ok {
		return
	}

	access := a.mcpClientManager.GetCatalogAccess(c.Request.Context(), req)
	if !abortIfCatalogUnavailable(c, access) {
		return
	}
	c.JSON(http.StatusOK, a.buildUserMCPToolsResponse(userID, access, req.ServiceAccount))
}

// abortIfCatalogUnavailable fails the request when MCP server access policy
// could not be evaluated: the access then denies nothing, so listing servers
// from it would show servers the user may not use. It returns false once it
// has aborted.
func abortIfCatalogUnavailable(c *gin.Context, access mcp.CatalogAccess) bool {
	if !access.Unavailable() {
		return true
	}
	c.AbortWithError(http.StatusServiceUnavailable, errors.New("MCP tools are temporarily unavailable"))
	return false
}

// resolveMCPToolsCatalog decides whose tools to list. ok is false when the
// handler has already aborted.
func (a *API) resolveMCPToolsCatalog(c *gin.Context, userID string) (mcp.CatalogRequest, bool) {
	catalog := c.Query("catalog")
	agentID := c.Query("agent_id")
	if catalog != "" && catalog != mcpToolsCatalogServiceAccount {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("catalog must be empty or %s", mcpToolsCatalogServiceAccount))
		return mcp.CatalogRequest{}, false
	}
	if catalog != mcpToolsCatalogServiceAccount || !a.licenseChecker.Allows(enterprise.CapMCPServiceAccount) {
		return mcp.UserCatalogRequest(userID), true
	}

	if agentID == "" {
		if !a.canManageServiceAccounts(userID) {
			c.AbortWithError(http.StatusForbidden, errors.New("not authorized to view the service account catalog"))
			return mcp.CatalogRequest{}, false
		}
		// Unsaved-agent preview: the viewer is both remote-pool owner and invoker.
		return mcp.ServiceAccountCatalogRequest(userID, userID), true
	}

	cfg, err := a.agentStore.GetAgent(agentID)
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to get agent: %w", err))
		return mcp.CatalogRequest{}, false
	}
	if cfg == nil {
		c.AbortWithStatus(http.StatusNotFound)
		return mcp.CatalogRequest{}, false
	}
	if !a.canManageAgent(c.Request.Context(), cfg, userID) {
		c.AbortWithError(http.StatusForbidden, errors.New("not authorized to view this agent's catalog"))
		return mcp.CatalogRequest{}, false
	}
	if !cfg.UseServiceAccountAuth && !a.canManageServiceAccounts(userID) {
		c.AbortWithError(http.StatusForbidden, errors.New("not authorized to view the service account catalog"))
		return mcp.CatalogRequest{}, false
	}

	if cfg.BotUserID == "" {
		c.AbortWithError(http.StatusInternalServerError, errors.New("agent has no bot user"))
		return mcp.CatalogRequest{}, false
	}
	return mcp.ServiceAccountCatalogRequest(cfg.BotUserID, userID), true
}

// handleRefreshUserMCPTools forces rediscovery of the current user's MCP tools.
func (a *API) handleRefreshUserMCPTools(c *gin.Context) {
	if err := a.enforceEmptyBody(c); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	userID := c.GetHeader("Mattermost-User-Id")
	req, ok := a.resolveMCPToolsRequest(c, userID)
	if !ok {
		return
	}
	access, err := a.mcpClientManager.RefreshCatalogAccess(c.Request.Context(), req)
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to refresh MCP tools: %w", err))
		return
	}
	if !abortIfCatalogUnavailable(c, access) {
		return
	}

	c.JSON(http.StatusOK, a.buildUserMCPToolsResponse(userID, access, req.ServiceAccount))
}

func (a *API) buildUserMCPToolsResponse(userID string, access mcp.CatalogAccess, serviceAccount bool) UserMCPToolsResponse {
	mcpCfg := a.config.MCP()

	// Group tools by ServerOrigin
	toolsByOrigin := make(map[string][]llm.Tool, len(access.Tools))
	for _, t := range access.Tools {
		toolsByOrigin[t.ServerOrigin] = append(toolsByOrigin[t.ServerOrigin], t)
	}

	authErrorsByOrigin := make(map[string]llm.ToolAuthError)
	if access.Errors != nil {
		for _, authErr := range access.Errors.ToolAuthErrors {
			authErrorsByOrigin[authErr.ServerOrigin] = authErr
		}
	}

	oauthManager := a.mcpClientManager.GetOAuthManager()
	servers := make([]UserMCPServerInfo, 0, len(mcpCfg.Servers)+1)
	denied := access.DeniedOrigins

	for i := range mcpCfg.Servers {
		serverConfig := &mcpCfg.Servers[i]
		if !serverConfig.Enabled || serverConfig.BaseURL == "" {
			continue
		}
		if denied[llm.NormalizeMCPServerOrigin(serverConfig.BaseURL)] {
			continue
		}

		servers = append(servers, a.buildUserMCPServerInfo(
			userID,
			oauthManager,
			serverConfig,
			nil,
			toolsByOrigin[serverConfig.BaseURL],
			authErrorsByOrigin,
			serviceAccount,
		))
	}

	if a.mcpClientManager.GetEmbeddedServer() != nil && !denied[mcp.EmbeddedClientKey] {
		toolConfigs := mcpCfg.EmbeddedServer.ToolConfigs
		if len(toolConfigs) == 0 {
			toolConfigs = mcp.SeedVettedToolConfigs(mcp.EmbeddedClientKey)
		}

		embeddedConfig := &mcp.ServerConfig{
			Name:        mcp.EmbeddedServerName,
			Enabled:     true,
			BaseURL:     mcp.EmbeddedClientKey,
			ToolConfigs: toolConfigs,
		}

		servers = append(servers, a.buildUserMCPServerInfo(
			userID,
			oauthManager,
			embeddedConfig,
			nil,
			toolsByOrigin[mcp.EmbeddedClientKey],
			authErrorsByOrigin,
			serviceAccount,
		))
	}

	// Reuse the request-scoped plugin snapshot used by policy evaluation,
	// connection planning, and tool filtering.
	for i := range access.PluginServers {
		cfg := access.PluginServers[i]
		if !cfg.Enabled {
			continue
		}

		origin := config.PluginServerOrigin(cfg.PluginID)
		if denied[origin] {
			continue
		}

		pluginConfig := &mcp.ServerConfig{
			Name:        cfg.Name,
			Enabled:     true,
			BaseURL:     origin,
			ToolConfigs: cfg.ToolConfigs,
		}

		servers = append(servers, a.buildUserMCPServerInfo(
			userID,
			oauthManager,
			pluginConfig,
			&cfg,
			toolsByOrigin[origin],
			authErrorsByOrigin,
			serviceAccount,
		))
	}

	if serviceAccount {
		servers = append(servers, builtinToolsServerInfo())
	}

	return UserMCPToolsResponse{Servers: servers}
}

// builtinToolsServerInfo lists the built-in tools an agent's allowlist can
// name. It is only part of the service-account catalog, the one agents with
// scoped channel mode use, and which names each of its tools.
func builtinToolsServerInfo() UserMCPServerInfo {
	return UserMCPServerInfo{
		Name:          "Built-in tools",
		ServerOrigin:  llm.BuiltinToolsOrigin,
		Kind:          mcp.ServerKindBuiltin,
		Authenticated: true,
		Tools: []UserMCPToolInfo{
			{
				Name:        mmtools.WebSearchToolName,
				Description: "Search the web with the provider set in the plugin settings.",
				Enabled:     true,
				Policy:      mcp.ToolPolicyAsk,
			},
			{
				Name:        mmtools.WebSearchSourceToolName,
				Description: "Read the text of a page returned by a web search.",
				Enabled:     true,
				Policy:      mcp.ToolPolicyAsk,
			},
		},
	}
}

func (a *API) buildUserMCPServerInfo(
	userID string,
	oauthManager *mcp.OAuthManager,
	serverConfig *mcp.ServerConfig,
	pluginServerConfig *mcp.PluginServerConfig,
	originTools []llm.Tool,
	authErrorsByOrigin map[string]llm.ToolAuthError,
	serviceAccount bool,
) UserMCPServerInfo {
	policiesLicensed := a.licenseChecker.Allows(enterprise.CapToolApprovalPolicies)
	toolInfos := make([]UserMCPToolInfo, 0, len(originTools))
	for _, t := range originTools {
		lookupName := mcp.ToolPolicyLookupName(serverConfig, t.Name)
		bareName := llm.BareMCPToolName(t.Name)
		var defaultPolicy string
		if pluginServerConfig != nil {
			defaultPolicy = mcp.EffectivePluginDefaultToolPolicy(pluginServerConfig, bareName, policiesLicensed)
		} else {
			defaultPolicy = mcp.EffectiveDefaultToolPolicy(serverConfig.BaseURL, lookupName, policiesLicensed)
		}
		policy, enabled := serverConfig.GetToolPolicyOrDefault(lookupName, defaultPolicy)
		if !policiesLicensed && config.ToolPolicyReach(policy) > config.ToolPolicyReach(defaultPolicy) {
			policy = defaultPolicy
		}
		toolInfos = append(toolInfos, UserMCPToolInfo{
			Name:         bareName,
			Description:  t.Description,
			Enabled:      enabled,
			Policy:       policy,
			InputSchema:  t.Schema,
			ReadOnlyHint: t.ReadOnlyHint,
		})
	}

	slices.SortFunc(toolInfos, func(x, y UserMCPToolInfo) int {
		return cmp.Compare(x.Name, y.Name)
	})

	kind := mcp.ServerKind(serverConfig.BaseURL)
	info := UserMCPServerInfo{
		Name:                     serverConfig.Name,
		ServerOrigin:             serverConfig.BaseURL,
		Kind:                     kind,
		Tools:                    toolInfos,
		ServiceAccountConfigured: serverConfig.HasServiceAccountAuth(),
	}

	if serviceAccount {
		// SA mode never uses per-user OAuth; a Connect URL would be misleading.
		// Authenticated means tools were discovered. Local servers are not
		// service-account connections — the UI uses Kind for that, not this flag.
		info.Authenticated = len(originTools) > 0
		return info
	}

	authError, hasAuthError := authErrorsByOrigin[serverConfig.BaseURL]

	hasStoredToken := false
	if oauthManager != nil {
		var err error
		hasStoredToken, err = oauthManager.HasStoredToken(userID, *serverConfig)
		if err != nil {
			hasStoredToken = false
			a.pluginAPI.Log.Debug("Failed to check MCP OAuth token presence", "userID", userID, "serverName", serverConfig.Name, "serverOrigin", serverConfig.BaseURL, "error", err)
		}
	}

	var authNeededState *mcp.OAuthNeededState
	if oauthManager != nil {
		var err error
		authNeededState, err = oauthManager.LoadAuthNeededState(userID, serverConfig.Name)
		if err != nil {
			authNeededState = nil
			a.pluginAPI.Log.Debug("Failed to load MCP OAuth-needed state", "userID", userID, "serverName", serverConfig.Name, "serverOrigin", serverConfig.BaseURL, "error", err)
		}
	}
	hasPersistedAuthNeeded := authNeededState != nil && authNeededState.AuthURL != ""

	info.Authenticated = isUserMCPServerAuthenticated(serverConfig, len(originTools) > 0, hasAuthError, hasStoredToken, hasPersistedAuthNeeded)
	staticOAuthConfigured := serverConfig.ClientID != ""
	info.NeedsOAuth = hasAuthError || hasStoredToken || hasPersistedAuthNeeded || (!info.Authenticated && staticOAuthConfigured)
	switch {
	case hasAuthError && !info.Authenticated && authError.AuthURL != "":
		info.AuthURL = authError.AuthURL
	case hasPersistedAuthNeeded && !info.Authenticated:
		info.AuthURL = authNeededState.AuthURL
	case !info.Authenticated && oauthManager != nil && staticOAuthConfigured:
		info.AuthURL = oauthManager.StartURL(serverConfig.Name)
	}
	return info
}

func isUserMCPServerAuthenticated(
	serverConfig *mcp.ServerConfig,
	hasDiscoveredTools bool,
	hasAuthError bool,
	hasStoredToken bool,
	hasPersistedAuthNeeded bool,
) bool {
	if serverConfig.BaseURL == mcp.EmbeddedClientKey {
		return true
	}

	if hasAuthError || hasPersistedAuthNeeded {
		return false
	}

	if hasDiscoveredTools {
		return true
	}

	return hasStoredToken
}

// handleGetUserPreferences returns the user's MCP tool provider preferences.
func (a *API) handleGetUserPreferences(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")

	prefs, err := mcp.LoadUserPreferences(a.mmClient, userID)
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to load preferences: %w", err))
		return
	}

	c.JSON(http.StatusOK, prefs)
}

// handlePutUserPreferences replaces the user's MCP tool provider preferences.
func (a *API) handlePutUserPreferences(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, mcp.UserPreferencesMaxRequestBodyBytes)

	var prefs mcp.UserToolProviderPreferences
	if err := c.ShouldBindJSON(&prefs); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			c.AbortWithError(http.StatusRequestEntityTooLarge, fmt.Errorf("request body too large: %w", err))
			return
		}
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}

	saved, err := mcp.SaveUserPreferences(a.mmClient, userID, &prefs)
	if err != nil {
		if errors.Is(err, mcp.ErrUserPreferencesInvalid) {
			c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid preferences: %w", err))
			return
		}
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to save preferences: %w", err))
		return
	}

	// Only names of actually-known servers are audited: the stored list is
	// user-supplied free text (up to 256 × 512-rune entries), which would
	// otherwise be an arbitrary-content injection channel into the audit
	// log. The count still covers the full persisted list.
	audit.AddParam(auditRec(c), "disabled_servers", a.knownMCPServerNames(saved.DisabledServers))
	audit.AddParam(auditRec(c), "disabled_servers_count", len(saved.DisabledServers))

	c.JSON(http.StatusOK, saved)
}

// knownMCPServerNames filters names down to servers that actually exist:
// configured remote servers, the embedded server, and registered plugin
// servers. Order is preserved; unknown entries are dropped.
func (a *API) knownMCPServerNames(names []string) []string {
	known := make(map[string]bool)
	known[mcp.EmbeddedServerName] = true
	for _, server := range a.config.MCP().Servers {
		known[server.Name] = true
	}
	for _, cfg := range a.mcpClientManager.ListPluginServers() {
		known[cfg.Name] = true
	}

	filtered := make([]string, 0, len(names))
	for _, name := range names {
		if known[name] {
			filtered = append(filtered, name)
		}
	}
	return filtered
}

// handleDeleteUserMCPOAuth disconnects the current user from an MCP server
// by removing their stored OAuth token.
func (a *API) handleDeleteUserMCPOAuth(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	serverName := c.Param("serverName")
	// Recorded before validation so every fail path carries the target
	// server; clamped, it is an unvalidated path parameter.
	audit.AddParam(auditRec(c), audit.KeyMCPServer, audit.TruncateID(serverName))

	if serverName == "" {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("serverName is required"))
		return
	}

	if err := a.mcpClientManager.DisconnectUserOAuth(c.Request.Context(), userID, serverName); err != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to disconnect: %w", err))
		return
	}

	a.publishMCPOAuthClusterInvalidation(userID)
	a.publishMCPDisconnected(userID, serverName)
	c.Status(http.StatusOK)
}

// publishMCPDisconnected notifies the webapp that the user disconnected an MCP server.
func (a *API) publishMCPDisconnected(userID, serverName string) {
	if a.mmClient == nil || userID == "" {
		return
	}

	payload := map[string]any{
		"status":     "disconnected",
		"serverName": serverName,
	}
	if sc, ok := a.getMCPServerConfig(serverName); ok && sc.BaseURL != "" {
		payload["serverOrigin"] = sc.BaseURL
	}

	a.mmClient.PublishWebSocketEvent(
		WebsocketEventMCPConnectionUpdated,
		payload,
		&model.WebsocketBroadcast{UserId: userID},
	)
}

// handleGetVettedToolSeed returns authoritative vetted default tool_configs for a base URL (admin).
func (a *API) handleGetVettedToolSeed(c *gin.Context) {
	baseURL := c.Query("base_url")
	if baseURL == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "base_url is required"})
		return
	}

	configs := mcp.SeedVettedToolConfigs(baseURL)
	if configs == nil {
		configs = []mcp.ToolConfig{}
	}

	c.JSON(http.StatusOK, gin.H{"tool_configs": configs})
}
