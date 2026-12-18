// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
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

// modelsServer answers GET /v1/models with the given model list and counts the
// requests; respond, when set, answers everything else.
func modelsServer(t *testing.T, models string, respond http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(models))
			return
		}
		if respond != nil {
			respond(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	return server, &hits
}

func TestServiceClientModelLimits(t *testing.T) {
	upstream, modelsHits := modelsServer(t, `{
		"object": "list",
		"data": [
			{"id": "small-model", "max_model_len": 32768, "max_output_tokens": 4096},
			{"id": "large-model", "max_model_len": 131072, "max_output_tokens": 16384},
			{"id": "input-only", "max_model_len": 65536},
			{"id": "no-limits"}
		]
	}`, nil)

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

			// A request waits for the first model-list fetch.
			assert.Equal(t, tt.wantOutput, agent.createConfig(context.Background(), nil).MaxGeneratedTokens)
			assert.Equal(t, tt.wantInput, agent.RequestInputTokenLimit(context.Background()))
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

// TestModelLimitsStayOffTheRequestPath pins that looking up model limits never
// holds up a caller that cannot wait: InputTokenLimit and OutputTokenLimit
// return the configured limits while the model list is still being fetched,
// a request never waits for a limit it configures, and a request whose
// context ends stops waiting.
func TestModelLimitsStayOffTheRequestPath(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	client, err := NewServiceClient(llm.ServiceConfig{
		ID:               "svc-compat",
		Type:             llm.ServiceTypeOpenAICompatible,
		APIURL:           "http://localhost:8000/v1",
		DefaultModel:     "model-a",
		InputTokenLimit:  1000,
		OutputTokenLimit: 0,
	}, nil)
	require.NoError(t, err)
	defer client.Shutdown()
	client.model.primaryLimits().fetcher = func(ctx context.Context, _ llm.ServiceConfig) ([]llm.ModelInfo, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, errors.New("stopped")
	}
	client.WarmModelLimits()

	agent, err := client.ForAgent(llm.BotConfig{})
	require.NoError(t, err)

	done := make(chan struct{})
	go func() {
		defer close(done)
		assert.Equal(t, 1000, agent.InputTokenLimit())
		assert.Equal(t, 0, agent.OutputTokenLimit())

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		assert.Equal(t, 1000, agent.RequestInputTokenLimit(context.Background()))
		assert.Equal(t, 0, agent.createConfig(ctx, nil).MaxGeneratedTokens)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.Fail(t, "a limit lookup waited for the model list")
	}
}

// TestFallbackHopUsesItsDetectedOutputLimit pins that a fallback whose output
// token limit is unset gets the limit its own provider reports for its model,
// as the primary does, rather than none.
func TestFallbackHopUsesItsDetectedOutputLimit(t *testing.T) {
	var fallbackBody atomic.Pointer[map[string]any]
	fallback, _ := modelsServer(t, `{"object":"list","data":[{"id":"local-model","max_model_len":32768,"max_output_tokens":3000}]}`,
		func(w http.ResponseWriter, r *http.Request) {
			data, _ := io.ReadAll(r.Body)
			var parsed map[string]any
			_ = json.Unmarshal(data, &parsed)
			fallbackBody.Store(&parsed)
			chatCompletionSSE(w, "ok")
		})
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		unauthorized(w)
	}))
	t.Cleanup(primary.Close)

	client, err := NewServiceClient(
		llm.ServiceConfig{ID: "anthropic", Type: llm.ServiceTypeAnthropic, APIKey: "k", APIURL: primary.URL, DefaultModel: "claude-sonnet-4-6", OutputTokenLimit: 8000, InputTokenLimit: 100000, FallbackServiceID: "local"},
		[]llm.ServiceConfig{{ID: "local", Type: llm.ServiceTypeOpenAICompatible, APIKey: "k", APIURL: fallback.URL + "/v1", DefaultModel: "local-model"}},
	)
	require.NoError(t, err)
	defer client.Shutdown()
	client.WarmModelLimits()
	require.Eventually(t, func() bool {
		entry := client.model.account.entries[client.model.fallbacks[0].fallback.Provider]
		return entry.limits.cached("local-model").OutputTokenLimit == 3000
	}, 5*time.Second, 10*time.Millisecond)

	agent, err := client.ForAgent(llm.BotConfig{})
	require.NoError(t, err)
	out, err := agent.ChatCompletionNoStream(context.Background(), llm.CompletionRequest{
		Posts: []llm.Post{{Role: llm.PostRoleUser, Message: "hi"}},
	})
	require.NoError(t, err)
	assert.Equal(t, "ok", out)

	body := fallbackBody.Load()
	require.NotNil(t, body, "the fallback must serve the request")
	maxTokens, ok := maxTokensOnWire(*body)
	require.True(t, ok, "the fallback must get its detected output limit")
	assert.Equal(t, float64(3000), maxTokens)
}

// TestWarmModelLimitsSkipsConfiguredLimits pins that building a client
// fetches a service's model list only when a limit it uses is not configured.
func TestWarmModelLimitsSkipsConfiguredLimits(t *testing.T) {
	configured := llm.ServiceConfig{ID: "primary", Type: llm.ServiceTypeOpenAICompatible, APIURL: "http://localhost:8000/v1", DefaultModel: "model-a", InputTokenLimit: 1000, OutputTokenLimit: 500}
	outputUnset := configured
	outputUnset.OutputTokenLimit = 0
	fallback := llm.ServiceConfig{ID: "fallback", Type: llm.ServiceTypeOpenAICompatible, APIURL: "http://localhost:8001/v1", DefaultModel: "model-b"}
	fallbackWithOutput := fallback
	fallbackWithOutput.OutputTokenLimit = 300

	tests := []struct {
		name        string
		primary     llm.ServiceConfig
		fallbacks   []llm.ServiceConfig
		wantFetched []string
	}{
		{name: "primary configures both limits", primary: configured},
		{name: "primary without an output limit", primary: outputUnset, wantFetched: []string{"primary"}},
		{name: "fallback configures its output limit", primary: configured, fallbacks: []llm.ServiceConfig{fallbackWithOutput}},
		{name: "fallback without an output limit", primary: configured, fallbacks: []llm.ServiceConfig{fallback}, wantFetched: []string{"fallback"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, err := NewServiceClient(tt.primary, tt.fallbacks)
			require.NoError(t, err)

			var mu sync.Mutex
			var fetched []string
			for _, entry := range client.model.account.entries {
				if entry.limits == nil {
					continue
				}
				entry.limits.fetcher = func(_ context.Context, svc llm.ServiceConfig) ([]llm.ModelInfo, error) {
					mu.Lock()
					defer mu.Unlock()
					fetched = append(fetched, svc.ID)
					return nil, nil
				}
			}
			client.WarmModelLimits()
			// Shutdown waits for the fetches warming started.
			client.Shutdown()

			assert.ElementsMatch(t, tt.wantFetched, fetched)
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

	// Once cooldown elapses and the server recovers, the next call retries
	// in the background without waiting, and later calls get the limits.
	shouldFail.Store(false)
	nowMu.Lock()
	now = now.Add(time.Minute)
	nowMu.Unlock()

	assert.Equal(t, ModelTokenLimits{}, resolver.resolve(context.Background(), "model-a"), "a retry never holds up the caller")
	want := ModelTokenLimits{InputTokenLimit: 131072, OutputTokenLimit: 16384}
	require.Eventually(t, func() bool {
		return resolver.resolve(context.Background(), "model-a") == want
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, int32(2), fetchCalls.Load())

	// Subsequent calls hit the loaded cache without fetching again.
	assert.Equal(t, want, resolver.resolve(context.Background(), "model-a"))
	assert.Equal(t, int32(2), fetchCalls.Load())
}
