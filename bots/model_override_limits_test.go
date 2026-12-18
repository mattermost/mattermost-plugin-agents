// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bots

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnsureBotsResolvesDefaultAndOverrideTokenLimits(t *testing.T) {
	var modelsHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			modelsHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"object": "list",
				"data": [
					{"id": "small-model", "max_model_len": 8192, "max_output_tokens": 2048},
					{"id": "large-model", "max_model_len": 131072, "max_output_tokens": 16384}
				]
			}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	agents := dbAgents(3, "compat-svc")
	agents[0].Model = ""              // uses service default (small-model)
	agents[1].Model = "large-model"   // overrides to a larger window
	agents[2].Model = "unknown-model" // overrides to model without metadata -> stays 0 (unlimited)

	// Service provisioned with 0 limits (as from Terraform / headless admin API).
	store := &stubAgentStore{agents: agents}
	cfg := &mockConfig{services: []llm.ServiceConfig{{
		ID:           "compat-svc",
		Name:         "Local vLLM",
		Type:         llm.ServiceTypeOpenAICompatible,
		APIURL:       upstream.URL + "/v1",
		DefaultModel: "small-model",
	}}}

	mmBots := newEnsureBotsHarness(t, cfg, store, enterpriseAdvancedLicense())
	require.NoError(t, mmBots.EnsureBots())

	// EnsureBots starts fetching the limits in the background, so requests
	// rarely wait for them; reads return them once fetched.
	defaultBot := mmBots.GetBotByUsername("agent1")
	require.NotNil(t, defaultBot)
	require.Eventually(t, func() bool {
		return defaultBot.LLM().InputTokenLimit() == 8192
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, 2048, defaultBot.LLM().OutputTokenLimit())

	overrideBot := mmBots.GetBotByUsername("agent2")
	require.NotNil(t, overrideBot)
	assert.Equal(t, 131072, overrideBot.LLM().InputTokenLimit())
	assert.Equal(t, 16384, overrideBot.LLM().OutputTokenLimit())

	unknownBot := mmBots.GetBotByUsername("agent3")
	require.NotNil(t, unknownBot)
	assert.Equal(t, 0, unknownBot.LLM().InputTokenLimit())
	assert.Equal(t, 0, unknownBot.LLM().OutputTokenLimit())

	// All three agents share the service's ServiceClient and trigger only one /v1/models fetch.
	assert.Equal(t, int32(1), modelsHits.Load())
}

func TestEnsureBotsFallsBackToConfiguredLimitsWhenModelFetchFails(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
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
}
