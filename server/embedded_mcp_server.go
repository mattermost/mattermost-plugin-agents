// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/tools"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// EmbeddedMCPServer manages the lifecycle of an embedded MCP server within the plugin
// This provides in-memory communication between the plugin and MCP server, eliminating
// the need for OAuth flows and network communication
type EmbeddedMCPServer struct {
	server *mcpserver.MattermostInMemoryMCPServer
	logger pluginapi.LogService
}

// NewEmbeddedMCPServer creates a new embedded MCP server instance
// searchService and fileContentService are optional and can be nil when the
// corresponding capability is unavailable.
// allowStateChangingTools is a runtime predicate evaluated per request; a nil
// predicate means state-changing tools are not available.
func NewEmbeddedMCPServer(pluginAPI *pluginapi.Client, logger pluginapi.LogService, searchService tools.SemanticSearchService, fileContentService tools.FileContentService, allowStateChangingTools func() bool, pluginBackends tools.PluginBackends) (*EmbeddedMCPServer, error) {
	// Get site URL from plugin configuration
	siteURL := ""
	if config := pluginAPI.Configuration.GetConfig(); config != nil && config.ServiceSettings.SiteURL != nil {
		siteURL = *config.ServiceSettings.SiteURL
	}

	if siteURL == "" {
		return nil, errors.New("site URL not configured, cannot initialize embedded MCP server")
	}

	// Determine the internal server URL for API communication
	internalServerURL := deriveInternalServerURL(pluginAPI, siteURL)

	logger.Debug("Embedded MCP server configuration",
		"siteURL", siteURL,
		"internalServerURL", internalServerURL)

	// Create configuration for in-memory transport
	config := mcpserver.InMemoryConfig{
		MMServerURL: siteURL,
		// Use the internal server URL for API communication within the container
		MMInternalServerURL: internalServerURL,
		DevMode:             false,
	}

	// Create a logger adapter that routes MCP server logs through the plugin's logging system
	// This is now a simple pass-through since both use the same interface
	mcpLogger := NewPluginAPILoggerAdapter(logger)

	// Create the in-memory MCP server
	server, err := mcpserver.NewInMemoryServer(config, mcpLogger, searchService, fileContentService, allowStateChangingTools, pluginBackends)
	if err != nil {
		return nil, err
	}

	embeddedServer := &EmbeddedMCPServer{
		server: server,
		logger: logger,
	}

	return embeddedServer, nil
}

// CreateClientTransport creates a new in-memory transport for a client connection.
// sessionToken is the session's token when the caller already holds it; it
// covers lookups that miss a just-created session on a lagging DB read replica.
func (e *EmbeddedMCPServer) CreateClientTransport(connCtx context.Context, userID, sessionID, sessionToken string, pluginAPI *pluginapi.Client) (*mcp.InMemoryTransport, error) {
	// The resolver closes over pluginAPI so the mcpserver can get fresh
	// tokens without storing raw tokens in context.
	tokenResolver := newSessionTokenResolver(pluginAPI.Session.Get, e.logger, userID, sessionID, sessionToken)

	// Create the connection through the server with resolver
	clientTransport, err := e.server.CreateConnectionForUser(connCtx, userID, sessionID, tokenResolver)
	if err != nil {
		return nil, err
	}

	e.logger.Debug("Created client transport for embedded MCP server",
		"user_id", userID,
		"session_id", sessionID)

	return clientTransport, nil
}

// newSessionTokenResolver resolves a session ID to its token, preferring a
// fresh lookup. Session lookups by ID read from a DB read replica, so when the
// lookup for knownSessionID fails, the token the caller already held is used;
// the Mattermost server still validates it on every API call.
func newSessionTokenResolver(getSession func(string) (*model.Session, error), logger pluginapi.LogService, userID, knownSessionID, knownToken string) func(string) (string, error) {
	return func(sid string) (string, error) {
		session, err := getSession(sid)
		if err == nil && session != nil {
			return session.Token, nil
		}
		if sid == knownSessionID && knownToken != "" {
			return knownToken, nil
		}
		if err != nil {
			logger.Debug("Failed to get session for token resolution",
				"user_id", userID,
				"session_id", sid,
				"error", err)
			return "", fmt.Errorf("failed to get session: %w", err)
		}
		return "", fmt.Errorf("session not found")
	}
}

// deriveInternalServerURL determines the internal server URL for API
// communication. We prefer the listen address (localhost) so the call stays
// in-process and survives external port remapping (e.g. Docker), but when
// Mattermost terminates TLS itself we fall back to SiteURL — hitting localhost
// on the HTTPS listener fails cert verification because the cert is issued for
// the public hostname (MM-69180). The SiteURL path is kept on the localhost
// URL; without it, subpath deployments answer with a redirect that turns POST
// requests into GETs.
func deriveInternalServerURL(pluginAPI *pluginapi.Client, siteURL string) string {
	return deriveInternalServerURLFromConfig(pluginAPI.Configuration.GetConfig(), siteURL)
}

func deriveInternalServerURLFromConfig(config *model.Config, siteURL string) string {
	const defaultURL = "http://localhost:8065"
	path := siteURLPath(siteURL)
	if config == nil {
		return defaultURL + path
	}

	tlsTerminated := config.ServiceSettings.ConnectionSecurity != nil &&
		*config.ServiceSettings.ConnectionSecurity == model.ConnSecurityTLS

	if tlsTerminated && siteURL != "" {
		return siteURL
	}

	scheme := "http://"
	if tlsTerminated {
		scheme = "https://"
	}

	if config.ServiceSettings.ListenAddress == nil || *config.ServiceSettings.ListenAddress == "" {
		return defaultURL + path
	}
	listenAddr := *config.ServiceSettings.ListenAddress
	switch {
	case listenAddr[0] == ':':
		return scheme + "localhost" + listenAddr + path
	case strings.HasPrefix(listenAddr, "0.0.0.0"):
		return scheme + "localhost" + listenAddr[len("0.0.0.0"):] + path
	case strings.HasPrefix(listenAddr, "[::]:"):
		return scheme + "localhost:" + listenAddr[len("[::]:"):] + path
	default:
		return scheme + listenAddr + path
	}
}

// siteURLPath returns the path of siteURL without a trailing slash, or "" when
// Mattermost is served from the root.
func siteURLPath(siteURL string) string {
	u, err := url.Parse(siteURL)
	if err != nil {
		return ""
	}
	return strings.TrimRight(u.EscapedPath(), "/")
}
