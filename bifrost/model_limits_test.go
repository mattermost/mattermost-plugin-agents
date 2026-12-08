// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

func TestServiceClientLazyModelLimits(t *testing.T) {
	var modelsHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			modelsHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"object": "list",
				"data": [
					{"id": "small-model", "max_model_len": 32768, "max_output_tokens": 4096},
					{"id": "large-model", "max_model_len": 131072, "max_output_tokens": 16384},
					{"id": "input-only", "max_model_len": 65536},
					{"id": "no-limits"}
				]
			}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	tests := []struct {
		name             string
		serviceInput     int
		serviceOutput    int
		botModel         string
		wantInput        int
		wantOutput       int
		wantFetchMinimum int32
	}{
		{
			name:             "unset service limits auto-detect from provider",
			wantInput:        32768,
			wantOutput:       4096,
			wantFetchMinimum: 1,
		},
		{
			name:             "explicit non-zero service limits win without fetching",
			serviceInput:     50000,
			serviceOutput:    2048,
			wantInput:        50000,
			wantOutput:       2048,
			wantFetchMinimum: 0,
		},
		{
			name:             "agent model override resolves overridden model limits over service limits",
			serviceInput:     8192,
			serviceOutput:    2048,
			botModel:         "large-model",
			wantInput:        131072,
			wantOutput:       16384,
			wantFetchMinimum: 1,
		},
		{
			name:             "agent model override with only input reported keeps service output fallback",
			serviceInput:     8192,
			serviceOutput:    2048,
			botModel:         "input-only",
			wantInput:        65536,
			wantOutput:       2048,
			wantFetchMinimum: 1,
		},
		{
			name:             "agent model override without reported limits falls back to service limits",
			serviceInput:     8192,
			serviceOutput:    0,
			botModel:         "no-limits",
			wantInput:        8192,
			wantOutput:       0,
			wantFetchMinimum: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			modelsHits.Store(0)
			client, err := NewServiceClient(llm.ServiceConfig{
				ID:               "svc-compat",
				Type:             llm.ServiceTypeOpenAICompatible,
				APIURL:           upstream.URL + "/v1",
				DefaultModel:     "small-model",
				InputTokenLimit:  tt.serviceInput,
				OutputTokenLimit: tt.serviceOutput,
			}, nil)
			require.NoError(t, err)
			defer client.Shutdown()

			agent, err := client.ForAgent(llm.BotConfig{Model: tt.botModel})
			require.NoError(t, err)

			assert.Equal(t, tt.wantInput, agent.InputTokenLimit())
			assert.Equal(t, tt.wantOutput, agent.OutputTokenLimit())
			assert.Equal(t, tt.wantOutput, agent.GetDefaultConfig().MaxGeneratedTokens)

			if tt.wantFetchMinimum == 0 {
				assert.Equal(t, int32(0), modelsHits.Load())
			} else {
				assert.Equal(t, int32(1), modelsHits.Load(), "repeated reads must reuse the cached model list")
			}
		})
	}
}

func TestModelLimitResolverSingleFlightAndFailureCooldown(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex

	var fetchCalls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var shouldFail atomic.Bool
	shouldFail.Store(true)

	resolver := newModelLimitResolver(llm.ServiceConfig{
		ID:           "svc-1",
		Type:         llm.ServiceTypeOpenAICompatible,
		APIURL:       "http://localhost:8000/v1",
		DefaultModel: "model-a",
	})
	require.NotNil(t, resolver)
	defer resolver.shutdown()

	resolver.now = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	resolver.retryCooldown = time.Minute
	resolver.fetcher = func(_ context.Context, _ llm.ServiceConfig) ([]llm.ModelInfo, error) {
		n := fetchCalls.Add(1)
		if n == 1 {
			started <- struct{}{}
			<-release
		}
		if shouldFail.Load() {
			return nil, errors.New("upstream booting")
		}
		return []llm.ModelInfo{
			{ID: "model-a", InputTokenLimit: intPtr(131072), OutputTokenLimit: intPtr(16384)},
		}, nil
	}

	// Concurrent callers share a single in-flight fetch.
	var wg sync.WaitGroup
	results := make([]ModelTokenLimits, 4)
	for i := range results {
		wg.Go(func() {
			results[i] = resolver.resolve(context.Background(), "model-a")
		})
	}
	<-started
	close(release)
	wg.Wait()

	assert.Equal(t, int32(1), fetchCalls.Load(), "concurrent callers must share one single-flight fetch")
	for _, res := range results {
		assert.Equal(t, ModelTokenLimits{}, res)
	}

	// Within retry cooldown, subsequent calls return immediately without re-fetching.
	assert.Equal(t, ModelTokenLimits{}, resolver.resolve(context.Background(), "model-a"))
	assert.Equal(t, int32(1), fetchCalls.Load())

	// Once cooldown elapses and the server recovers, the next call populates and caches limits.
	shouldFail.Store(false)
	nowMu.Lock()
	now = now.Add(time.Minute)
	nowMu.Unlock()

	got := resolver.resolve(context.Background(), "model-a")
	assert.Equal(t, ModelTokenLimits{InputTokenLimit: 131072, OutputTokenLimit: 16384}, got)
	assert.Equal(t, int32(2), fetchCalls.Load())

	// Subsequent calls hit the loaded cache without fetching again.
	assert.Equal(t, got, resolver.resolve(context.Background(), "model-a"))
	assert.Equal(t, int32(2), fetchCalls.Load())
}
