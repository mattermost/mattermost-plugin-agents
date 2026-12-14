// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/external/pluginmcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestPluginClient_SurfacesServerInstructions(t *testing.T) {
	const wantInstructions = "Always read the draft before applying edits."

	pluginSrv := pluginmcp.NewServer(nil, pluginmcp.Config{
		PluginID:     "com.mattermost.weave",
		Name:         "Weave",
		Path:         "/mcp",
		Instructions: wantInstructions,
	})
	pluginmcp.AddTool[struct{}, struct{}](pluginSrv, &sdkmcp.Tool{
		Name:        "weave_get_draft",
		Description: "Fetch draft",
	}, func(_ context.Context, _ *sdkmcp.CallToolRequest, _ struct{}) (*sdkmcp.CallToolResult, struct{}, error) {
		return &sdkmcp.CallToolResult{}, struct{}{}, nil
	})

	mockAPI := mocks.NewMockClient(t)
	mockAPI.On("PluginHTTP", mock.Anything).Return(func(req *http.Request) *http.Response {
		req.Header.Set("Mattermost-Plugin-ID", "mattermost-ai")
		rec := httptest.NewRecorder()
		pluginSrv.ServeHTTP(rec, req)
		return rec.Result()
	})

	cfg := PluginServerConfig{
		PluginID: "com.mattermost.weave",
		Name:     "Weave",
		Path:     "/mcp",
		Enabled:  true,
	}
	client, err := NewPluginClient(t.Context(), "user-1", cfg, mockAPI, newTestLogService())
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	assert.Equal(t, wantInstructions, client.Instructions())

	// Verify UserClients.GetTools attaches ServerInstructions onto llm.Tool
	// and llm.Context.LoadedMCPServerInstructions() surfaces it when loaded.
	uc := newLocalClients("user-1", newTestLogService(), nil, nil)
	uc.clients[cfg.Name] = client
	tools := uc.GetTools(t.Context())
	require.Len(t, tools, 1)
	assert.Equal(t, wantInstructions, tools[0].ServerInstructions)

	toolStore := llm.NewToolStore()
	toolStore.AddTools(tools)
	llmCtx := &llm.Context{Tools: toolStore}
	assert.Equal(t, []string{wantInstructions}, llmCtx.LoadedMCPServerInstructions())

	// Verify dynamic load_tool also returns server_instructions when loaded.
	dynStore := llm.NewToolStore()
	dynStore.SetUnloadedMCPTools(tools)
	registry := NewToolRegistry(tools)
	var loadTool llm.Tool
	for _, mt := range NewMetaTools(registry) {
		if mt.Name == LoadToolName {
			loadTool = mt
			break
		}
	}
	require.NotNil(t, loadTool.Resolver)

	dynCtx := &llm.Context{Tools: dynStore}
	assert.Empty(t, dynCtx.LoadedMCPServerInstructions(), "unloaded server instructions should not appear before load")

	rawResult, err := loadTool.Resolver(t.Context(), dynCtx, func(args any) error {
		return json.Unmarshal([]byte(`{"name":"`+tools[0].Name+`"}`), args)
	})
	require.NoError(t, err)
	var loadRes LoadToolResult
	require.NoError(t, json.Unmarshal([]byte(rawResult), &loadRes))
	assert.True(t, loadRes.Loaded)
	assert.Equal(t, wantInstructions, loadRes.ServerInstructions)
	assert.Equal(t, []string{wantInstructions}, dynCtx.LoadedMCPServerInstructions())
}
