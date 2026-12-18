// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	loggerlib "github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/logger"
	gosdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// A built-in tool the admin disables on the Tools tab must disappear from the
// external MCP endpoint and be refused there, without a restart, through the
// predicate activation passes to the handlers.
func TestEmbeddedToolEnabledGatesExternalMCPTools(t *testing.T) {
	const (
		toggledTool = "create_post"
		otherTool   = "read_post"
	)

	var cfg config.Container
	cfg.Update(&config.Config{})

	logger, err := loggerlib.CreateDefaultLogger()
	require.NoError(t, err)
	handlers, err := mcpserver.NewPluginMCPHandlers("https://mm.test", "http://mm.internal", logger, nil, nil, nil, nil,
		func() bool { return true }, embeddedToolEnabled(&cfg))
	require.NoError(t, err)
	t.Cleanup(handlers.Close)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlers.MCPHandler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), auth.UserIDContextKey, "user-id")))
	}))
	t.Cleanup(server.Close)

	// One session spans every configuration change, so a tool list frozen
	// when the session was created would fail the later steps.
	client := gosdkmcp.NewClient(&gosdkmcp.Implementation{Name: "test-client", Version: "1.0"}, nil)
	session, err := client.Connect(context.Background(), &gosdkmcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{}}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })

	tests := []struct {
		name        string
		toolConfigs []config.MCPToolConfig
		wantToggled bool
	}{
		{name: "no tool settings keep the tool", wantToggled: true},
		{name: "disabling the tool hides and refuses it", toolConfigs: []config.MCPToolConfig{{Name: toggledTool, Enabled: false}}, wantToggled: false},
		{name: "enabling it again brings it back", toolConfigs: []config.MCPToolConfig{{Name: toggledTool, Enabled: true}}, wantToggled: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg.Update(&config.Config{MCP: config.MCPConfig{EmbeddedServer: config.MCPEmbeddedServerConfig{ToolConfigs: tc.toolConfigs}}})

			listed, err := session.ListTools(context.Background(), &gosdkmcp.ListToolsParams{})
			require.NoError(t, err)
			names := make([]string, 0, len(listed.Tools))
			for _, tool := range listed.Tools {
				names = append(names, tool.Name)
			}
			require.Contains(t, names, otherTool)
			if tc.wantToggled {
				require.Contains(t, names, toggledTool)
				return
			}
			require.NotContains(t, names, toggledTool)

			_, err = session.CallTool(context.Background(), &gosdkmcp.CallToolParams{
				Name:      toggledTool,
				Arguments: map[string]any{"channel_id": "channel-id", "message": "from test"},
			})
			require.ErrorContains(t, err, "tool not available")
		})
	}
}
