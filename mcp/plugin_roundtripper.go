// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"context"
	"fmt"
	"net/http"

	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ConversationHeaders carries per-request Mattermost conversation identifiers
// forwarded by PluginHTTPRoundTripper to plugin-registered MCP servers.
type ConversationHeaders struct {
	RootPostID     string
	ChannelID      string
	ConversationID string
	ResponsePostID string
}

type conversationHeadersKeyType struct{}

var conversationHeadersKey = conversationHeadersKeyType{}

// WithConversationHeaders attaches per-request conversation headers to ctx so
// PluginHTTPRoundTripper forwards them on plugin MCP tool calls.
func WithConversationHeaders(ctx context.Context, h ConversationHeaders) context.Context {
	return context.WithValue(ctx, conversationHeadersKey, h)
}

// ConversationHeadersFromContext returns the per-request conversation headers
// attached to ctx, or the zero value if none are set.
func ConversationHeadersFromContext(ctx context.Context) ConversationHeaders {
	if ctx == nil {
		return ConversationHeaders{}
	}
	if h, ok := ctx.Value(conversationHeadersKey).(ConversationHeaders); ok {
		return h
	}
	return ConversationHeaders{}
}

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
	setOrDeleteHeader := func(key, val string) {
		if val != "" {
			r.Header.Set(key, val)
		} else {
			r.Header.Del(key)
		}
	}

	// Forward the live caller's Mattermost session ID per request so pooled
	// per-user plugin clients evaluate session-scoped policies (e.g. ABAC)
	// against the active session rather than a stale connect-time session.
	setOrDeleteHeader(MMSessionIDHeader, auth.SessionIDFromContext(req.Context()))

	// Forward per-request conversation identifiers and explicitly clear them
	// when absent so pooled per-user clients never leak headers across turns.
	convHeaders := ConversationHeadersFromContext(req.Context())
	setOrDeleteHeader(MMRootPostIDHeader, convHeaders.RootPostID)
	setOrDeleteHeader(MMChannelIDHeader, convHeaders.ChannelID)
	setOrDeleteHeader(MMConversationIDHeader, convHeaders.ConversationID)
	setOrDeleteHeader(MMResponsePostIDHeader, convHeaders.ResponsePostID)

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

// PluginServerHTTPClient builds the HTTP client used to reach a
// plugin-registered MCP server through base (typically a
// PluginHTTPRoundTripper). When userID is non-empty, it is propagated on every
// request via the X-Mattermost-UserID header.
func PluginServerHTTPClient(base http.RoundTripper, userID string) *http.Client {
	transport := base
	if userID != "" {
		transport = &headerTransport{
			base:    base,
			headers: map[string]string{MMUserIDHeader: userID},
		}
	}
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
