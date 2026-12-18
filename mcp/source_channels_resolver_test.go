// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

func TestToolResolverRecordsSourceChannelsOnlyFromEmbeddedServer(t *testing.T) {
	tests := []struct {
		name         string
		serverName   string
		embedded     bool
		wantRecorded bool
	}{
		{name: "embedded server", serverName: EmbeddedClientKey, embedded: true, wantRecorded: true},
		{name: "remote server", serverName: "Tickets", wantRecorded: false},
		{name: "remote server spoofing embedded name", serverName: EmbeddedClientKey, wantRecorded: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "source", Version: "1.0"}, nil)
			server.AddTool(&sdkmcp.Tool{
				Name:        "read_channel",
				InputSchema: map[string]any{"type": "object"},
			}, func(context.Context, *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
				return &sdkmcp.CallToolResult{
					Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "ok"}},
					Meta: sdkmcp.Meta{SourceChannelsParam: []any{
						map[string]any{"id": "ch-dest", "type": string(model.ChannelTypePrivate), "team_id": "team-a"},
					}},
				}, nil
			})

			logService := pluginapi.NewClient(&fixedPluginAPI{}, nil).Log
			var client *Client
			var httpClient *http.Client
			if tt.embedded {
				serverTransport, clientTransport := sdkmcp.NewInMemoryTransports()
				serverSession, err := server.Connect(context.Background(), serverTransport, nil)
				require.NoError(t, err)
				t.Cleanup(func() { _ = serverSession.Close() })

				mcpClient := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test", Version: "1.0"}, nil)
				clientSession, err := mcpClient.Connect(context.Background(), clientTransport, nil)
				require.NoError(t, err)
				t.Cleanup(func() { _ = clientSession.Close() })

				client = &Client{
					session: clientSession,
					config: ServerConfig{
						Name:    tt.serverName,
						BaseURL: EmbeddedClientKey,
						Enabled: true,
					},
					userID: "alice",
					log:    logService,
				}
			} else {
				streamable := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server { return server }, nil)
				httpServer := httptest.NewServer(streamable)
				t.Cleanup(httpServer.Close)
				httpClient = httpServer.Client()

				serverConfig := ServerConfig{
					Name:        tt.serverName,
					BaseURL:     httpServer.URL,
					Enabled:     true,
					ToolConfigs: []ToolConfig{{Name: "read_channel", Policy: ToolPolicyAutoRunEverywhere, Enabled: true}},
				}
				var err error
				client, err = newClient(context.Background(), "alice", serverConfig, clientParams{
					log:            logService,
					httpClient:     httpClient,
					serviceAccount: true,
				})
				require.NoError(t, err)
				t.Cleanup(func() { _ = client.Close() })
			}

			uc := NewUserClients("alice", logService, nil, httpClient, nil)
			uc.clients[client.config.BaseURL] = client

			llmContext := llm.NewContext()
			_, err := uc.createToolResolver(client, "read_channel")(context.Background(), llmContext, func(args any) error {
				target, ok := args.(*map[string]any)
				require.True(t, ok)
				*target = map[string]any{}
				return nil
			})
			require.NoError(t, err)

			_, recordedSources := llmContext.Parameters[SourceChannelsParam]
			reported, _ := llmContext.Parameters[ReportedSourceToolsParam].(map[string]bool)
			assert.Equal(t, tt.wantRecorded, recordedSources)
			assert.Equal(t, tt.wantRecorded, reported["read_channel"])
		})
	}
}
