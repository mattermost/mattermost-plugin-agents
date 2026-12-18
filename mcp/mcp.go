// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

// Package mcp provides a client for the Model Control Protocol (MCP) that allows
// the AI plugin to access external tools provided by MCP servers.
//
// The UserClients represents a single user's connection to multiple MCP servers.
// The Client represents a connection to a single MCP server.
// The UserClients currently only supports authentication via Mattermost user ID header
// X-Mattermost-UserID. In the future it will support our OAuth implementation.
//
// The ClientManager manages multiple UserClients, allowing for efficient mangement
// of connections. It is responsible for creating and closing UserClients as needed.
//
// The organization reflects the need for each user to have their own connection to
// the MCP server given the design of MCP.
package mcp

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Errors represents a collection of errors from MCP operations.
type Errors struct {
	ToolAuthErrors []llm.ToolAuthError // Authentication errors users need to resolve
	Errors         []error             // Generic errors (connection, config, etc.)
}

// Type aliases for MCP config types, which are defined in the config package
// to avoid circular imports. Existing callers can continue to use mcp.Config, etc.
type Config = config.MCPConfig
type ServerConfig = config.MCPServerConfig
type EmbeddedServerConfig = config.MCPEmbeddedServerConfig
type ToolConfig = config.MCPToolConfig
type PluginServerConfig = config.PluginServerConfig

// DiscoverRemoteServerTools creates a temporary connection to a remote MCP server and discovers its tools
func DiscoverRemoteServerTools(
	ctx context.Context,
	userID string,
	serverConfig ServerConfig,
	log pluginapi.LogService,
	oauthManger *OAuthManager,
	httpClient *http.Client,
	toolsCache *ToolsCache,
) ([]ToolInfo, error) {
	// Create and connect to the remote server
	client, err := NewClient(ctx, userID, serverConfig, log, oauthManger, httpClient, toolsCache, false)
	if err != nil {
		return nil, err
	}
	defer client.Close()

	return toToolInfos(client.Tools()), nil
}

// DiscoverPluginServerTools lists tools from a plugin-registered MCP server
// over PluginHTTP, bypassing the per-user client cache.
func DiscoverPluginServerTools(
	ctx context.Context,
	userID string,
	cfg PluginServerConfig,
	sourcePluginAPI mmapi.Client,
	log pluginapi.LogService,
) ([]ToolInfo, error) {
	if sourcePluginAPI == nil {
		return nil, fmt.Errorf("sourcePluginAPI is nil; plugin MCP server %s cannot be reached", cfg.PluginID)
	}

	httpClient := PluginServerHTTPClient(NewPluginHTTPRoundTripper(cfg.PluginID, cfg.Path, sourcePluginAPI), userID)
	session, err := ConnectPluginServer(ctx, "mattermost-agents-admin-probe", cfg.Path, httpClient)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to plugin MCP server %s: %w", cfg.PluginID, err)
	}
	defer func() { _ = session.Close() }()

	remoteTools, err := listAllTools(ctx, session)
	if err != nil {
		return nil, fmt.Errorf("failed to list tools on plugin MCP server %s: %w", cfg.PluginID, err)
	}
	return toToolInfos(dropInvalidSchemaTools(remoteTools, log, userID, config.PluginServerOrigin(cfg.PluginID))), nil
}

// DiscoverEmbeddedServerTools creates a temporary connection to an embedded MCP server and discovers its tools
func DiscoverEmbeddedServerTools(
	ctx context.Context,
	userID string,
	sessionID string,
	embeddedServer EmbeddedMCPServer,
	log pluginapi.LogService,
	pluginAPI *pluginapi.Client,
) ([]ToolInfo, error) {
	// Create embedded client helper and connect to the embedded server
	embeddedClient := NewEmbeddedServerClient(embeddedServer, log, pluginAPI)

	client, err := embeddedClient.CreateClient(ctx, userID, sessionID)
	if err != nil {
		return nil, err
	}
	defer client.Close()

	return toToolInfos(client.Tools()), nil
}

// toToolInfos converts discovered tools to the admin discovery shape, in name
// order.
func toToolInfos(tools map[string]*mcp.Tool) []ToolInfo {
	infos := make([]ToolInfo, 0, len(tools))
	for _, name := range slices.Sorted(maps.Keys(tools)) {
		tool := tools[name]
		infos = append(infos, ToolInfo{
			Name:         tool.Name,
			Description:  tool.Description,
			InputSchema:  tool.InputSchema,
			ReadOnlyHint: toolReadOnlyHint(tool),
		})
	}
	return infos
}
