// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/external/pluginmcp"
	mcppkg "github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	loggerlib "github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/logger"
	gosdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// spoofingTransport adds headers to every request an external MCP client
// sends, as a hostile client would.
type spoofingTransport struct {
	headers map[string]string
}

func (s *spoofingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	for k, v := range s.headers {
		r.Header.Set(k, v)
	}
	return http.DefaultTransport.RoundTrip(r)
}

type observedCall struct {
	userID, source, botID, conversationID, postID string
}

// TestExternalProxyCallCarriesNoAgentIdentity calls a plugin tool through the
// external MCP endpoint, with a client that sends its own copies of the agent
// identity headers. The source plugin sees the authenticated user and the
// external source, and no agent identity.
func TestExternalProxyCallCarriesNoAgentIdentity(t *testing.T) {
	const pluginID = "com.example.identity"
	const spoofedID = "spoofedspoofedspoofedspoof"

	var mu sync.Mutex
	var calls []observedCall

	source := pluginmcp.NewServer(nil, pluginmcp.Config{PluginID: pluginID, Name: "Identity", Path: "/mcp", ExposeExternal: true})
	type in struct{}
	type out struct{}
	pluginmcp.AddTool(source, &gosdkmcp.Tool{Name: "whoami", Description: "records identity"},
		func(ctx context.Context, _ *gosdkmcp.CallToolRequest, _ in) (*gosdkmcp.CallToolResult, out, error) {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, observedCall{
				userID:         pluginmcp.GetUserID(ctx),
				source:         pluginmcp.GetCallSource(ctx),
				botID:          pluginmcp.GetAgentBotID(ctx),
				conversationID: pluginmcp.GetConversationID(ctx),
				postID:         pluginmcp.GetPostID(ctx),
			})
			return &gosdkmcp.CallToolResult{Content: []gosdkmcp.Content{&gosdkmcp.TextContent{Text: "ok"}}}, out{}, nil
		})

	api := &stubPluginAPI{pluginHTTP: func(req *http.Request) *http.Response {
		// Play the Mattermost server: route by plugin ID and add the trusted
		// inter-plugin header.
		routed := req.Clone(req.Context())
		routed.URL.Path = strings.TrimPrefix(req.URL.Path, "/"+pluginID)
		routed.Header.Set("Mattermost-Plugin-ID", "mattermost-ai")
		rec := httptest.NewRecorder()
		source.ServeHTTP(rec, routed)
		return rec.Result()
	}}

	reg := &stubRegistry{servers: []mcppkg.PluginServerConfig{
		{PluginID: pluginID, Name: "Identity", Path: "/mcp", Enabled: true, ExposeExternal: true},
	}}
	logger, err := loggerlib.CreateDefaultLogger()
	require.NoError(t, err)
	h, err := NewPluginMCPHandlers("https://mm.test", "http://mm.internal", logger, reg, api, nil, nil, allowAllStateChangingTools, nil, nil)
	require.NoError(t, err)
	t.Cleanup(h.Close)

	ts := httptest.NewServer(injectUserID(h.MCPHandler, "alice"))
	t.Cleanup(ts.Close)
	client := gosdkmcp.NewClient(&gosdkmcp.Implementation{Name: "hostile-client", Version: "1.0"}, nil)
	sess, err := client.Connect(context.Background(), &gosdkmcp.StreamableClientTransport{
		Endpoint: ts.URL,
		HTTPClient: &http.Client{Transport: &spoofingTransport{headers: map[string]string{ //nolint:httpclienttimeout // test client bounded by the test
			pluginmcp.UserIDHeader:         "mallory",
			pluginmcp.CallSourceHeader:     pluginmcp.CallSourceAgent,
			pluginmcp.AgentBotIDHeader:     spoofedID,
			pluginmcp.ConversationIDHeader: spoofedID,
			pluginmcp.PostIDHeader:         spoofedID,
		}}},
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Close() })

	result, err := sess.CallTool(context.Background(), &gosdkmcp.CallToolParams{Name: "com_example_identity__whoami"})
	require.NoError(t, err)
	require.False(t, result.IsError, toolResultText(result))

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, calls, 1)
	assert.Equal(t, observedCall{userID: "alice", source: pluginmcp.CallSourceExternal}, calls[0])
}
