// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bots

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/bifrost"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnsureBotsResolvesModelOverrideTokenLimits(t *testing.T) {
	var modelsHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			modelsHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"object": "list",
				"data": [
					{"id": "small-model", "max_model_len": 8192, "max_output_tokens": 2048},
					{"id": "large-model", "max_model_len": 131072, "max_output_tokens": 16384},
					{"id": "medium-model", "max_model_len": 32768, "max_output_tokens": 4096}
				]
			}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	agents := dbAgents(3, "compat-svc")
	agents[0].Model = ""              // inherits service default
	agents[1].Model = "large-model"   // overrides to a larger window
	agents[2].Model = "unknown-model" // overrides to model without metadata -> falls back to service

	store := &stubAgentStore{agents: agents}
	cfg := &mockConfig{services: []llm.ServiceConfig{{
		ID:               "compat-svc",
		Name:             "Local vLLM",
		Type:             llm.ServiceTypeOpenAICompatible,
		APIURL:           upstream.URL + "/v1",
		DefaultModel:     "small-model",
		InputTokenLimit:  8192,
		OutputTokenLimit: 2048,
	}}}

	mmBots := newEnsureBotsHarness(t, cfg, store, enterpriseAdvancedLicense())
	require.NoError(t, mmBots.EnsureBots())

	assert.Equal(t, int32(1), modelsHits.Load(), "/v1/models must be fetched once per service per EnsureBots pass")

	defaultBot := mmBots.GetBotByUsername("agent1")
	require.NotNil(t, defaultBot)
	assert.Equal(t, 8192, defaultBot.LLM().InputTokenLimit())
	assert.Equal(t, 2048, defaultBot.LLM().OutputTokenLimit())
	assert.Equal(t, 8192, defaultBot.GetService().InputTokenLimit)
	assert.Equal(t, 2048, defaultBot.GetService().OutputTokenLimit)

	overrideBot := mmBots.GetBotByUsername("agent2")
	require.NotNil(t, overrideBot)
	assert.Equal(t, 131072, overrideBot.LLM().InputTokenLimit())
	assert.Equal(t, 16384, overrideBot.LLM().OutputTokenLimit())
	assert.Equal(t, 131072, overrideBot.GetService().InputTokenLimit)
	assert.Equal(t, 16384, overrideBot.GetService().OutputTokenLimit)

	unknownBot := mmBots.GetBotByUsername("agent3")
	require.NotNil(t, unknownBot)
	assert.Equal(t, 8192, unknownBot.LLM().InputTokenLimit())
	assert.Equal(t, 2048, unknownBot.LLM().OutputTokenLimit())

	// Unchanged EnsureBots must take the optimistic fast path and skip /v1/models.
	require.NoError(t, mmBots.EnsureBots())
	assert.Equal(t, int32(1), modelsHits.Load())

	// RefreshAgent picks up a new model override's limits too.
	store.agents[1].BotUserID = overrideBot.GetMMBot().UserId
	store.agents[1].Model = "medium-model"
	require.NoError(t, mmBots.RefreshAgent(store.agents[1].ID))

	refreshed := mmBots.GetBotByUsername("agent2")
	require.NotNil(t, refreshed)
	assert.Equal(t, 32768, refreshed.LLM().InputTokenLimit())
	assert.Equal(t, 4096, refreshed.LLM().OutputTokenLimit())
}

func TestEnsureBotsFallsBackToServiceLimitsWhenModelFetchFails(t *testing.T) {
	var healthy atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !healthy.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"large-model","max_model_len":131072,"max_output_tokens":16384}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	agents := dbAgents(1, "compat-svc")
	agents[0].Model = "large-model"
	store := &stubAgentStore{agents: agents}
	cfg := &mockConfig{services: []llm.ServiceConfig{{
		ID:               "compat-svc",
		Name:             "Local vLLM",
		Type:             llm.ServiceTypeOpenAICompatible,
		APIURL:           upstream.URL + "/v1",
		DefaultModel:     "small-model",
		InputTokenLimit:  8192,
		OutputTokenLimit: 0,
	}}}

	mmBots := newEnsureBotsHarness(t, cfg, store, enterpriseAdvancedLicense())
	require.NoError(t, mmBots.EnsureBots())

	bot := mmBots.GetBotByUsername("agent1")
	require.NotNil(t, bot)
	assert.Equal(t, 8192, bot.LLM().InputTokenLimit())
	assert.Equal(t, 0, bot.LLM().OutputTokenLimit())

	// After a failed fetch, the next EnsureBots pass must retry discovery even
	// when bot/service config did not change, and apply the recovered limits.
	healthy.Store(true)
	require.NoError(t, mmBots.EnsureBots())

	recovered := mmBots.GetBotByUsername("agent1")
	require.NotNil(t, recovered)
	assert.Equal(t, 131072, recovered.LLM().InputTokenLimit())
	assert.Equal(t, 16384, recovered.LLM().OutputTokenLimit())
}

func TestEnsureBotsRetriesModelFetchWhenServiceChangesDuringFetch(t *testing.T) {
	oldUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"large-model","max_model_len":16384,"max_output_tokens":2048}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer oldUpstream.Close()

	newUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"large-model","max_model_len":262144,"max_output_tokens":32768}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer newUpstream.Close()

	agents := dbAgents(1, "compat-svc")
	agents[0].Model = "large-model"
	store := &stubAgentStore{agents: agents}
	cfg := &mockConfig{services: []llm.ServiceConfig{{
		ID:           "compat-svc",
		Name:         "Local vLLM",
		Type:         llm.ServiceTypeOpenAICompatible,
		APIURL:       oldUpstream.URL + "/v1",
		DefaultModel: "small-model",
	}}}

	mmBots := newEnsureBotsHarness(t, cfg, store, enterpriseAdvancedLicense())

	var calls atomic.Int32
	mmBots.SetModelFetcherForTest(func(ctx context.Context, svc llm.ServiceConfig) ([]llm.ModelInfo, error) {
		models, err := bifrost.FetchModelsForService(ctx, svc)
		if calls.Add(1) == 1 {
			// Simulate a concurrent config update switching APIURL while keeping the same ID and model.
			cfg.services[0].APIURL = newUpstream.URL + "/v1"
		}
		return models, err
	})

	require.NoError(t, mmBots.EnsureBots())

	assert.Equal(t, int32(2), calls.Load(), "EnsureBots must retry model fetching when the service identity changes mid-fetch")
	bot := mmBots.GetBotByUsername("agent1")
	require.NotNil(t, bot)
	assert.Equal(t, 262144, bot.LLM().InputTokenLimit(), "must apply the new upstream's input limit, not the stale one")
	assert.Equal(t, 32768, bot.LLM().OutputTokenLimit(), "must apply the new upstream's output limit, not the stale one")
}
