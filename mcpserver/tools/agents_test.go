// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/agents"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestAIBotsServer(t *testing.T, bots []AIBotInfo) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("/plugins/mattermost-ai/ai_bots", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(AIBotsResponse{Bots: bots})
	})

	return httptest.NewServer(mux)
}

type fakeAgentBackend struct {
	listAgentsFn          func(ctx context.Context, userID string) ([]agents.ListItem, error)
	getAgentFn            func(ctx context.Context, userID, agentID string) (*llm.BotConfig, error)
	createAgentFn         func(ctx context.Context, userID string, input agents.CreateInput) (*llm.BotConfig, error)
	updateAgentFn         func(ctx context.Context, userID, agentID string, patch agents.Patch) (*llm.BotConfig, error)
	deleteAgentFn         func(ctx context.Context, userID, agentID string) error
	listServicesFn        func(ctx context.Context, userID string) ([]agents.ProviderInfo, error)
	listServiceModelsFn   func(ctx context.Context, userID, serviceID string) ([]llm.ModelInfo, error)
	listAgentVersionsFn   func(ctx context.Context, userID, agentID string, before, limit int) (store.AgentVersionPage, error)
	getAgentVersionFn     func(ctx context.Context, userID, agentID string, version int) (*store.AgentVersionDetail, error)
	restoreAgentVersionFn func(ctx context.Context, userID, agentID string, version int) (*llm.BotConfig, error)
	deleteAgentVersionsFn func(ctx context.Context, userID, agentID string, versions []int, all bool) (int64, error)
}

func (f *fakeAgentBackend) ListAgents(ctx context.Context, userID string) ([]agents.ListItem, error) {
	return f.listAgentsFn(ctx, userID)
}

func (f *fakeAgentBackend) GetAgent(ctx context.Context, userID, agentID string) (*llm.BotConfig, error) {
	return f.getAgentFn(ctx, userID, agentID)
}

func (f *fakeAgentBackend) CreateAgent(ctx context.Context, userID string, input agents.CreateInput) (*llm.BotConfig, error) {
	return f.createAgentFn(ctx, userID, input)
}

func (f *fakeAgentBackend) PatchAgent(ctx context.Context, userID, agentID string, patch agents.Patch) (*llm.BotConfig, error) {
	return f.updateAgentFn(ctx, userID, agentID, patch)
}

func (f *fakeAgentBackend) DeleteAgent(ctx context.Context, userID, agentID string) error {
	return f.deleteAgentFn(ctx, userID, agentID)
}

func (f *fakeAgentBackend) ListProviders(ctx context.Context, userID string) ([]agents.ProviderInfo, error) {
	return f.listServicesFn(ctx, userID)
}

func (f *fakeAgentBackend) ListProviderModels(ctx context.Context, userID, serviceID string) ([]llm.ModelInfo, error) {
	return f.listServiceModelsFn(ctx, userID, serviceID)
}

func (f *fakeAgentBackend) ListVersions(ctx context.Context, userID, agentID string, before, limit int) (store.AgentVersionPage, error) {
	return f.listAgentVersionsFn(ctx, userID, agentID, before, limit)
}

func (f *fakeAgentBackend) GetVersion(ctx context.Context, userID, agentID string, version int) (*store.AgentVersionDetail, error) {
	return f.getAgentVersionFn(ctx, userID, agentID, version)
}

func (f *fakeAgentBackend) RestoreVersion(ctx context.Context, userID, agentID string, version int) (*llm.BotConfig, error) {
	return f.restoreAgentVersionFn(ctx, userID, agentID, version)
}

func (f *fakeAgentBackend) DeleteVersions(ctx context.Context, userID, agentID string, versions []int, all bool) (int64, error) {
	return f.deleteAgentVersionsFn(ctx, userID, agentID, versions, all)
}

func TestListAgents(t *testing.T) {
	sampleBots := []AIBotInfo{
		{ID: "bot1id12345678901234567", DisplayName: "Otto", Username: "otto"},
		{ID: "bot2id12345678901234567", DisplayName: "Claude", Username: "claude"},
	}

	ts := newTestAIBotsServer(t, sampleBots)
	defer ts.Close()

	t.Run("legacy fallback marks self agent", func(t *testing.T) {
		provider := newTestProvider(t, ts.URL)
		mcpCtx := &MCPToolContext{BotUserID: "bot1id12345678901234567", Client: newTestClient(ts.URL)}

		result, err := provider.toolListAgents(mcpCtx, ListAgentsArgs{})
		require.NoError(t, err)
		assert.Contains(t, result, "This is YOU")
	})

	t.Run("legacy fallback unreachable server", func(t *testing.T) {
		provider := newTestProvider(t, "http://127.0.0.1:1")
		mcpCtx := &MCPToolContext{Client: newTestClient("http://127.0.0.1:1")}

		_, err := provider.toolListAgents(mcpCtx, ListAgentsArgs{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to fetch agents")
	})

	t.Run("uses plugin service when configured", func(t *testing.T) {
		botID := model.NewId()
		agentID := model.NewId()
		provider := newTestProvider(t, ts.URL)
		provider.pluginBackends.Agents = &fakeAgentBackend{
			listAgentsFn: func(_ context.Context, userID string) ([]agents.ListItem, error) {
				assert.Equal(t, "user-1", userID)
				return []agents.ListItem{
					{
						BotConfig: &llm.BotConfig{
							ID:          agentID,
							BotUserID:   botID,
							DisplayName: "Helper",
							Name:        "helper",
						},
						InactiveReason: config.AgentInactiveAgentLimit,
						CanManage:      true,
					},
				}, nil
			},
		}
		mcpCtx := &MCPToolContext{Ctx: context.Background(), UserID: "user-1", BotUserID: botID, Client: newTestClient(ts.URL)}

		result, err := provider.toolListAgents(mcpCtx, ListAgentsArgs{})
		require.NoError(t, err)
		assert.Contains(t, result, agentID)
		assert.Contains(t, result, botID)
		assert.Contains(t, result, "inactive (agent_limit)")
		assert.Contains(t, result, "Can Manage: true")
		assert.Contains(t, result, "This is YOU")
	})
}

func TestAgentCRUDTools(t *testing.T) {
	validAgentID := model.NewId()
	validBotID := model.NewId()
	validChanID := model.NewId()
	userID := model.NewId()

	t.Run("get_agent", func(t *testing.T) {
		tests := []struct {
			name        string
			args        GetAgentArgs
			service     AgentBackend
			wantErr     string
			wantContain string
		}{
			{
				name:    "invalid agent_id",
				args:    GetAgentArgs{AgentID: "bad"},
				wantErr: "agent_id must be a valid ID",
			},
			{
				name:    "service unavailable",
				args:    GetAgentArgs{AgentID: validAgentID},
				wantErr: "not available",
			},
			{
				name: "returns formatted config",
				args: GetAgentArgs{AgentID: validAgentID},
				service: &fakeAgentBackend{
					getAgentFn: func(_ context.Context, gotUser, gotAgent string) (*llm.BotConfig, error) {
						assert.Equal(t, userID, gotUser)
						assert.Equal(t, validAgentID, gotAgent)
						return &llm.BotConfig{
							ID:                 validAgentID,
							BotUserID:          validBotID,
							DisplayName:        "Ops Bot",
							Name:               "opsbot",
							ServiceID:          "svc1",
							CustomInstructions: "Follow runbooks.",
						}, nil
					},
				},
				wantContain: "Follow runbooks.",
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				p := newTestProvider(t, "http://example.test")
				p.pluginBackends.Agents = tt.service
				out, err := p.toolGetAgent(&MCPToolContext{Ctx: context.Background(), UserID: userID}, tt.args)
				if tt.wantErr != "" {
					require.Error(t, err)
					assert.Contains(t, err.Error(), tt.wantErr)
					return
				}
				require.NoError(t, err)
				assert.Contains(t, out, tt.wantContain)
			})
		}
	})

	t.Run("create_agent", func(t *testing.T) {
		tests := []struct {
			name    string
			args    CreateAgentArgs
			service AgentBackend
			wantErr string
		}{
			{
				name:    "missing username",
				args:    CreateAgentArgs{DisplayName: "Bot", ServiceID: "svc1"},
				wantErr: "username is required",
			},
			{
				name:    "missing display_name",
				args:    CreateAgentArgs{Username: "mybot", ServiceID: "svc1"},
				wantErr: "display_name is required",
			},
			{
				name:    "invalid channel_id",
				args:    CreateAgentArgs{Username: "mybot", DisplayName: "Bot", ServiceID: "svc1", ChannelIDs: []string{"bad"}},
				wantErr: "channel_ids must be a valid ID",
			},
			{
				name: "creates agent successfully",
				args: CreateAgentArgs{
					Username:    "mybot",
					DisplayName: "My Bot",
					ServiceID:   "svc1",
					ChannelIDs:  []string{validChanID},
					Model:       "gpt-5",
				},
				service: &fakeAgentBackend{
					createAgentFn: func(_ context.Context, gotUser string, in agents.CreateInput) (*llm.BotConfig, error) {
						assert.Equal(t, userID, gotUser)
						assert.Equal(t, "mybot", in.Username)
						assert.Equal(t, "gpt-5", in.Model)
						return &llm.BotConfig{ID: validAgentID, BotUserID: validBotID, Name: in.Username, DisplayName: in.DisplayName, ServiceID: in.ServiceID, Model: in.Model}, nil
					},
				},
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				p := newTestProvider(t, "http://example.test")
				p.pluginBackends.Agents = tt.service
				out, err := p.toolCreateAgent(&MCPToolContext{Ctx: context.Background(), UserID: userID}, tt.args)
				if tt.wantErr != "" {
					require.Error(t, err)
					assert.Contains(t, err.Error(), tt.wantErr)
					return
				}
				require.NoError(t, err)
				assert.Contains(t, out, "Created agent successfully.")
				assert.Contains(t, out, validAgentID)
			})
		}
	})

	t.Run("update_agent", func(t *testing.T) {
		newDisplay := "Renamed Bot"
		p := newTestProvider(t, "http://example.test")
		p.pluginBackends.Agents = &fakeAgentBackend{
			updateAgentFn: func(_ context.Context, gotUser, gotAgent string, patch agents.Patch) (*llm.BotConfig, error) {
				assert.Equal(t, userID, gotUser)
				assert.Equal(t, validAgentID, gotAgent)
				require.NotNil(t, patch.DisplayName)
				assert.Equal(t, newDisplay, *patch.DisplayName)
				assert.Nil(t, patch.Model)
				return &llm.BotConfig{ID: validAgentID, Name: "bot", DisplayName: newDisplay, ServiceID: "svc1"}, nil
			},
		}
		out, err := p.toolUpdateAgent(&MCPToolContext{Ctx: context.Background(), UserID: userID}, UpdateAgentArgs{
			AgentID:     validAgentID,
			DisplayName: &newDisplay,
		})
		require.NoError(t, err)
		assert.Contains(t, out, "Updated agent successfully.")
		assert.Contains(t, out, newDisplay)
	})

	t.Run("delete_agent", func(t *testing.T) {
		p := newTestProvider(t, "http://example.test")
		p.pluginBackends.Agents = &fakeAgentBackend{
			deleteAgentFn: func(_ context.Context, gotUser, gotAgent string) error {
				assert.Equal(t, userID, gotUser)
				assert.Equal(t, validAgentID, gotAgent)
				return nil
			},
		}
		out, err := p.toolDeleteAgent(&MCPToolContext{Ctx: context.Background(), UserID: userID}, DeleteAgentArgs{AgentID: validAgentID})
		require.NoError(t, err)
		assert.Contains(t, out, validAgentID)
	})
}

func TestAgentServicesAndVersionsTools(t *testing.T) {
	validAgentID := model.NewId()
	userID := model.NewId()

	t.Run("list_ai_services", func(t *testing.T) {
		p := newTestProvider(t, "http://example.test")
		p.pluginBackends.Agents = &fakeAgentBackend{
			listServicesFn: func(_ context.Context, gotUser string) ([]agents.ProviderInfo, error) {
				assert.Equal(t, userID, gotUser)
				return []agents.ProviderInfo{{ID: "svc1", Name: "OpenAI", Type: "openai", DefaultModel: "gpt-5"}}, nil
			},
		}
		out, err := p.toolListAIServices(&MCPToolContext{Ctx: context.Background(), UserID: userID}, ListAIServicesArgs{})
		require.NoError(t, err)
		assert.Contains(t, out, "OpenAI")
		assert.Contains(t, out, "gpt-5")
	})

	t.Run("list_service_models", func(t *testing.T) {
		p := newTestProvider(t, "http://example.test")
		p.pluginBackends.Agents = &fakeAgentBackend{
			listServiceModelsFn: func(_ context.Context, _, serviceID string) ([]llm.ModelInfo, error) {
				assert.Equal(t, "svc1", serviceID)
				return []llm.ModelInfo{{ID: "gpt-5", DisplayName: "GPT-5"}}, nil
			},
		}
		out, err := p.toolListServiceModels(&MCPToolContext{Ctx: context.Background(), UserID: userID}, ListServiceModelsArgs{ServiceID: "svc1"})
		require.NoError(t, err)
		assert.Contains(t, out, "gpt-5 (GPT-5)")
	})

	t.Run("version tools", func(t *testing.T) {
		p := newTestProvider(t, "http://example.test")
		p.pluginBackends.Agents = &fakeAgentBackend{
			listAgentVersionsFn: func(_ context.Context, _, agentID string, before, limit int) (store.AgentVersionPage, error) {
				assert.Equal(t, validAgentID, agentID)
				assert.Equal(t, 0, before)
				assert.Equal(t, defaultAgentVersionsLimit, limit)
				return store.AgentVersionPage{
					CurrentVersion: 2,
					Versions:       []store.AgentVersion{{Version: 2, Source: store.AgentVersionSourceUpdate, ChangedFields: []string{"model"}}},
				}, nil
			},
			getAgentVersionFn: func(_ context.Context, _, _ string, version int) (*store.AgentVersionDetail, error) {
				assert.Equal(t, 1, version)
				return &store.AgentVersionDetail{
					Version: 1,
					Source:  store.AgentVersionSourceCreate,
					Config:  llm.BotConfig{DisplayName: "V1 Bot", Name: "v1bot", ServiceID: "svc1"},
				}, nil
			},
			restoreAgentVersionFn: func(_ context.Context, _, _ string, version int) (*llm.BotConfig, error) {
				assert.Equal(t, 1, version)
				return &llm.BotConfig{ID: validAgentID, DisplayName: "V1 Bot", Name: "v1bot", ServiceID: "svc1"}, nil
			},
			deleteAgentVersionsFn: func(_ context.Context, _, _ string, versions []int, all bool) (int64, error) {
				if all {
					return 3, nil
				}
				if len(versions) == 1 && versions[0] == 99 {
					return 0, errors.New("current version")
				}
				return int64(len(versions)), nil
			},
		}
		mcpCtx := &MCPToolContext{Ctx: context.Background(), UserID: userID}

		listOut, err := p.toolListAgentVersions(mcpCtx, ListAgentVersionsArgs{AgentID: validAgentID})
		require.NoError(t, err)
		assert.Contains(t, listOut, "v2 (current)")

		getOut, err := p.toolGetAgentVersion(mcpCtx, GetAgentVersionArgs{AgentID: validAgentID, Version: 1})
		require.NoError(t, err)
		assert.Contains(t, getOut, "V1 Bot")

		restoreOut, err := p.toolRestoreAgentVersion(mcpCtx, RestoreAgentVersionArgs{AgentID: validAgentID, Version: 1})
		require.NoError(t, err)
		assert.Contains(t, restoreOut, "Restored agent")

		delOut, err := p.toolDeleteAgentVersions(mcpCtx, DeleteAgentVersionsArgs{AgentID: validAgentID, All: true})
		require.NoError(t, err)
		assert.Contains(t, delOut, "Deleted 3 historical version(s)")

		_, err = p.toolDeleteAgentVersions(mcpCtx, DeleteAgentVersionsArgs{AgentID: validAgentID, Versions: []int{1}, All: true})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not both")

		_, err = p.toolDeleteAgentVersions(mcpCtx, DeleteAgentVersionsArgs{AgentID: validAgentID})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "at least one version")
	})

	t.Run("all agent tool schemas generate cleanly", func(t *testing.T) {
		p := &MattermostToolProvider{logger: &testLogger{t: t}, accessMode: AccessModeRemote}
		for _, tool := range p.getAgentTools() {
			require.NotNil(t, tool.Schema, "tool %s should have a schema", tool.Name)
		}
	})
}
