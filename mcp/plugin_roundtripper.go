// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"context"
	"fmt"
	"net/http"

	"github.com/mattermost/mattermost-plugin-agents/v2/external/pluginmcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// PluginHTTPRoundTripper routes requests to a source plugin's MCP endpoint via
// PluginHTTP. Callers layer user headers above it.
type PluginHTTPRoundTripper struct {
	pluginID string
	basePath string
	// pluginAPI is the Agents plugin's mmapi client used to reach the source plugin.
	pluginAPI mmapi.Client
}

// NewPluginHTTPRoundTripper constructs a PluginHTTP-based transport for a
// source plugin MCP endpoint.
func NewPluginHTTPRoundTripper(pluginID, basePath string, pluginAPI mmapi.Client) *PluginHTTPRoundTripper {
	return &PluginHTTPRoundTripper{
		pluginID:  pluginID,
		basePath:  basePath,
		pluginAPI: pluginAPI,
	}
}

// RoundTrip rewrites req.URL.Path to "/{pluginID}{basePath}", the path
// PluginHTTP dispatches on, and returns as soon as the request context is done.
// The underlying PluginHTTP call cannot be canceled, so it keeps running on its
// own goroutine; a response that arrives after cancellation is closed rather
// than leaked.
func (p *PluginHTTPRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if p == nil || p.pluginAPI == nil {
		return nil, fmt.Errorf("plugin MCP round tripper not initialized")
	}

	r := req.Clone(req.Context())
	basePath := p.basePath
	if basePath != "" && basePath[0] != '/' {
		basePath = "/" + basePath
	}
	r.URL.Path = "/" + p.pluginID + basePath
	// Forward the live caller's Mattermost session ID per request so pooled
	// per-user plugin clients evaluate session-scoped policies (e.g. ABAC)
	// against the active session rather than a stale connect-time session.
	if sessionID := auth.SessionIDFromContext(req.Context()); sessionID != "" {
		r.Header.Set(MMSessionIDHeader, sessionID)
	} else {
		r.Header.Del(MMSessionIDHeader)
	}

	// The handoff is unbuffered so a response the caller has stopped waiting for
	// is closed instead of being left unread in the channel.
	responses := make(chan *http.Response)
	go func() {
		resp := p.pluginAPI.PluginHTTP(r)
		select {
		case responses <- resp:
		case <-r.Context().Done():
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
		}
	}()

	select {
	case resp := <-responses:
		if resp == nil {
			return nil, fmt.Errorf("PluginHTTP returned nil response for plugin %s", p.pluginID)
		}
		return resp, nil
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
}

// pluginCallHeaders are the headers that carry identity on calls to plugin MCP
// servers. pluginCallTransport removes every one of them from each request
// before setting its own, so only values derived from server-side state reach
// the source plugin, whatever the request carried before.
var pluginCallHeaders = []string{
	pluginmcp.UserIDHeader,
	pluginmcp.CallSourceHeader,
	pluginmcp.AgentBotIDHeader,
	pluginmcp.ConversationIDHeader,
	pluginmcp.PostIDHeader,
}

// pluginCallTransport sets the identity headers on requests to a plugin MCP
// server. The agent identity headers are sent only on agent-source
// connections, and only when the request context carries an identity derived
// for the connection's user (see withAgentIdentity).
type pluginCallTransport struct {
	base   http.RoundTripper
	userID string
	source string
}

func (t *pluginCallTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	for _, header := range pluginCallHeaders {
		r.Header.Del(header)
	}
	if t.userID != "" {
		r.Header.Set(pluginmcp.UserIDHeader, t.userID)
	}
	if t.source != "" {
		r.Header.Set(pluginmcp.CallSourceHeader, t.source)
	}
	if t.source == pluginmcp.CallSourceAgent {
		if identity := agentIdentityFor(r.Context(), t.userID); identity.botUserID != "" {
			r.Header.Set(pluginmcp.AgentBotIDHeader, identity.botUserID)
			if identity.conversationID != "" {
				r.Header.Set(pluginmcp.ConversationIDHeader, identity.conversationID)
			}
			if identity.postID != "" {
				r.Header.Set(pluginmcp.PostIDHeader, identity.postID)
			}
		}
	}
	return t.base.RoundTrip(r)
}

// PluginServerHTTPClient builds the HTTP client used to reach a
// plugin-registered MCP server through base (typically a
// PluginHTTPRoundTripper). When userID is non-empty, it is propagated on every
// request via the X-Mattermost-UserID header. source is
// pluginmcp.CallSourceAgent for connections agents use,
// pluginmcp.CallSourceExternal for the external MCP endpoint, or "" for
// connections that serve neither, such as probes. Only agent connections
// forward the agent identity attached by withAgentIdentity.
func PluginServerHTTPClient(base http.RoundTripper, userID, source string) *http.Client {
	transport := &pluginCallTransport{base: base, userID: userID, source: source}
	return &http.Client{Transport: transport} //nolint:httpclienttimeout // MCP sessions hold long-lived streams; PluginHTTPRoundTripper bounds each request by its context
}

// ConnectPluginServer connects a hardened MCP client (see NewSDKClient) named
// clientName to the plugin-registered MCP server at path, using httpClient for
// PluginHTTP transport.
func ConnectPluginServer(ctx context.Context, clientName, path string, httpClient *http.Client) (*mcp.ClientSession, error) {
	client := NewSDKClient(
		&mcp.Implementation{
			Name:    clientName,
			Version: "1.0",
		},
		nil,
	)
	return client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   "http://plugin" + path,
		HTTPClient: httpClient,
	}, nil)
}
