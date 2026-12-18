// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"context"
	"fmt"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// GetToolsForUser is a test-only shorthand for a selected user-mode catalog.
func (m *ClientManager) GetToolsForUser(ctx context.Context, userID string, selection ToolSelection) ([]llm.Tool, *Errors) {
	return m.GetToolsWithSelection(ctx, UserCatalogRequest(userID), selection)
}

// GetTools is a test-only view of one bag's namespaced tools.
func (c *UserClients) GetTools(context.Context) []llm.Tool {
	return collectToolsFromSnapshots(c.userID, c.log, c.snapshotClients())
}

// The helpers below are test-only shorthands over the production entry points.

// GetTools returns the MCP tools available to a user or service-account agent,
// narrowed by the request's selection before any server is contacted.
//
// Eligible servers this user has not connected yet are dialed now, in one
// concurrent batch, so a cold request costs roughly the slowest server rather
// than the sum of all of them. Servers outside the selection are never
// contacted and never contribute tools, even if an earlier request cached a
// session for one.
func (m *ClientManager) GetTools(ctx context.Context, req CatalogRequest) ([]llm.Tool, *Errors) {
	access := m.GetCatalogAccess(ctx, req)
	return access.Tools, access.Errors
}

// RefreshToolsForUser drops the cached user client and shared server tool
// lists, then rediscovers every eligible server from scratch.
func (m *ClientManager) RefreshToolsForUser(ctx context.Context, userID string) ([]llm.Tool, *Errors, error) {
	access, err := m.RefreshCatalogAccess(ctx, UserCatalogRequest(userID))
	if err != nil {
		return nil, nil, err
	}
	return access.Tools, access.Errors, nil
}

// UpdatePluginServer replaces a live registration and preserves the
// identity-change invalidation used by existing registry callers.
func (m *ClientManager) UpdatePluginServer(cfg PluginServerConfig) {
	cloned := clonePluginServerConfig(cfg)
	m.updatePluginRegistry(cloned.PluginID, func() {
		m.pluginServers[cloned.PluginID] = cloned
	})
}

// filterToolsByConfig filters raw discovered tools against admin-configured
// policies. Result is ordered by configured server order, then by tool name.
// The embedded server falls back to the vetted seed when ToolConfigs is empty.
// Plugin-registered servers flow through via synthetic ServerConfig entries
// keyed by "plugin://<pluginID>".
func filterToolsByConfig(rawTools []llm.Tool, cfg Config, embeddedClient *EmbeddedServerClient, pluginServers []PluginServerConfig) []llm.Tool {
	return filterToolsByConfigWithOptions(rawTools, cfg, embeddedClient, pluginServers, false)
}

// ConnectToRemoteServers connects an explicitly constructed remote bag. The
// manager normally narrows this list by request eligibility before calling the
// same task machinery.
func (c *UserClients) ConnectToRemoteServers(ctx context.Context, servers []ServerConfig, forceRefresh bool) *Errors {
	if !c.allowsRemote() {
		return &Errors{Errors: []error{fmt.Errorf("remote connect is only valid on remote client bags")}}
	}

	tasks := make([]connectTask, 0, len(servers))
	for _, server := range servers {
		if !server.Enabled || server.BaseURL == "" {
			continue
		}
		if c.serviceAccount() && !server.HasServiceAccountAuth() {
			continue
		}
		tasks = append(tasks, c.remoteConnectTask(ctx, server, RemoteConnectTimeout, forceRefresh))
	}
	return c.ensureConnections(ctx, tasks)
}

// ConnectToEmbeddedServerIfAvailable connects a local bag when the session has
// changed. It delegates to the singleflight task path used by ClientManager.
func (c *UserClients) ConnectToEmbeddedServerIfAvailable(ctx context.Context, sessionID string, embeddedClient *EmbeddedServerClient) error {
	if !c.allowsLocal() {
		return fmt.Errorf("embedded connect is only valid on local client bags")
	}
	if embeddedClient == nil || !c.needsEmbeddedReconnect(sessionID) {
		return nil
	}

	task := c.embeddedConnectTask(ctx, sessionID, nil, embeddedClient)
	task.silent = false
	return firstConnectError(c.ensureConnections(ctx, []connectTask{task}))
}

// ConnectToPluginServer connects a local bag through PluginHTTP using the
// invoking user's identity.
func (c *UserClients) ConnectToPluginServer(ctx context.Context, cfg PluginServerConfig, sourcePluginAPI mmapi.Client) error {
	if !c.allowsLocal() {
		return fmt.Errorf("plugin connect is only valid on local client bags")
	}
	return firstConnectError(c.ensureConnections(ctx, []connectTask{
		c.pluginConnectTask(ctx, cfg, pluginConnectTimeout, sourcePluginAPI),
	}))
}

// GetTools retrieves cached tools for a server, returns nil if missing
func (tc *ToolsCache) GetTools(serverID string) map[string]*mcp.Tool {
	return tc.GetToolsForURL(serverID, "")
}
