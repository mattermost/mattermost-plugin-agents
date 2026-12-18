// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bots

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/bifrost"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// mockPluginAPI exposes the plugintest API the test MMBots was built with.
func mockPluginAPI(b *MMBots) *plugintest.API {
	return b.ensureBotsClusterMutex.(*plugintest.API)
}

// jsonSchemaOption requests structured output for a small object schema.
func jsonSchemaOption() llm.LanguageModelOption {
	schema := llm.NewJSONSchemaFromStruct[struct {
		Name string `json:"name"`
	}]()
	return func(cfg *llm.LanguageModelConfig) {
		cfg.JSONOutputFormat = schema
	}
}

// promptFallbackApplied reports whether the built model rewrote the request
// into prompt instructions instead of sending the schema natively. The
// load-test mock counts tokens across the request's posts, so the injected
// system instruction is directly observable.
func promptFallbackApplied(t *testing.T, model llm.LanguageModel) bool {
	t.Helper()

	request := llm.CompletionRequest{Posts: []llm.Post{
		{Role: llm.PostRoleUser, Message: "Summarize the channel."},
	}}

	plain, err := model.CountTokens(context.Background(), request)
	require.NoError(t, err)
	withSchema, err := model.CountTokens(context.Background(), request, jsonSchemaOption())
	require.NoError(t, err)

	return withSchema > plain
}

func mockServiceWithPolicy(id string, policy llm.StructuredOutputPolicy) llm.ServiceConfig {
	return llm.ServiceConfig{
		ID:                     id,
		Name:                   id + " service",
		Type:                   llm.ServiceTypeLoadTestMock,
		DefaultModel:           "mock-model",
		StructuredOutputPolicy: policy,
	}
}

func geminiService(id, model string, policy llm.StructuredOutputPolicy) llm.ServiceConfig {
	return llm.ServiceConfig{
		ID:                     id,
		Name:                   id + " service",
		Type:                   llm.ServiceTypeGemini,
		APIKey:                 "key",
		DefaultModel:           model,
		StructuredOutputPolicy: policy,
	}
}

func TestBuildLLMStructuredOutputPolicy(t *testing.T) {
	tests := []struct {
		name               string
		service            llm.ServiceConfig
		botConfig          *llm.BotConfig
		fallbacks          []llm.ServiceConfig
		wantPromptFallback bool
	}{
		{
			name:               "native policy sends the schema to the provider",
			service:            mockServiceWithPolicy("mock", llm.StructuredOutputPolicyNative),
			wantPromptFallback: false,
		},
		{
			name:               "prompt fallback policy rewrites the request",
			service:            mockServiceWithPolicy("mock", llm.StructuredOutputPolicyPromptFallback),
			wantPromptFallback: true,
		},
		{
			name:               "auto policy on a provider without native support rewrites the request",
			service:            mockServiceWithPolicy("mock", llm.StructuredOutputPolicyAuto),
			wantPromptFallback: true,
		},
		{
			name:               "empty policy behaves like auto",
			service:            mockServiceWithPolicy("mock", ""),
			wantPromptFallback: true,
		},
		{
			name:               "invalid policy value falls back to prompt instructions",
			service:            mockServiceWithPolicy("mock", llm.StructuredOutputPolicy("sometimes")),
			wantPromptFallback: true,
		},
		{
			name:    "deprecated agent structured output flag is ignored",
			service: mockServiceWithPolicy("mock", llm.StructuredOutputPolicyAuto),
			botConfig: &llm.BotConfig{
				Name:                    "agent",
				StructuredOutputEnabled: true, //nolint:staticcheck // the deprecated flag must be ignored at runtime
			},
			wantPromptFallback: true,
		},
		{
			name:    "deprecated agent flag cannot disable a native service policy",
			service: mockServiceWithPolicy("mock", llm.StructuredOutputPolicyNative),
			botConfig: &llm.BotConfig{
				Name:                    "agent",
				StructuredOutputEnabled: false, //nolint:staticcheck // the deprecated flag must be ignored at runtime
			},
			wantPromptFallback: false,
		},
		{
			name:    "native primary with a capable auto fallback stays native",
			service: mockServiceWithPolicy("mock", llm.StructuredOutputPolicyNative),
			fallbacks: []llm.ServiceConfig{
				geminiService("gemini", "gemini-2.5-pro", llm.StructuredOutputPolicyAuto),
			},
			wantPromptFallback: false,
		},
		{
			name:    "native primary with an unknown auto fallback rewrites the request",
			service: mockServiceWithPolicy("mock", llm.StructuredOutputPolicyNative),
			fallbacks: []llm.ServiceConfig{
				geminiService("gemma", "gemma-3-27b-it", llm.StructuredOutputPolicyAuto),
			},
			wantPromptFallback: true,
		},
		{
			name:    "native primary with a prompt-fallback fallback rewrites the request",
			service: mockServiceWithPolicy("mock", llm.StructuredOutputPolicyNative),
			fallbacks: []llm.ServiceConfig{
				geminiService("gemini", "gemini-2.5-pro", llm.StructuredOutputPolicyPromptFallback),
			},
			wantPromptFallback: true,
		},
		{
			name:    "every attempt native keeps the schema",
			service: mockServiceWithPolicy("mock", llm.StructuredOutputPolicyNative),
			fallbacks: []llm.ServiceConfig{
				geminiService("gemini", "gemini-2.5-pro", llm.StructuredOutputPolicyNative),
				geminiService("gemini-2", "gemini-2.0-flash", llm.StructuredOutputPolicyNative),
			},
			wantPromptFallback: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mmBots := newTestMMBots(t, &mockConfig{})
			mockAPI := mockPluginAPI(mmBots)
			mockAPI.On("LogInfo", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

			model := buildTestLLM(t, mmBots, tt.service, tt.botConfig, tt.fallbacks)
			require.NotNil(t, model)

			assert.Equal(t, tt.wantPromptFallback, promptFallbackApplied(t, model))
		})
	}
}

func TestBuildLLMServiceCallKeepsServiceDefaults(t *testing.T) {
	mmBots := newTestMMBots(t, &mockConfig{})
	mockAPI := mockPluginAPI(mmBots)
	mockAPI.On("LogInfo", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	service := mockServiceWithPolicy("mock", llm.StructuredOutputPolicyNative)
	service.LoadTestMockConfig = buildTinyLoadTestProfile(t, nil)

	model := buildTestLLM(t, mmBots, service, nil, nil)

	// The chain is usable end to end without an agent behind it.
	assert.Equal(t, 100000, model.InputTokenLimit())
	response, err := model.ChatCompletionNoStream(context.Background(), llm.CompletionRequest{
		Posts: []llm.Post{{Role: llm.PostRoleUser, Message: "hi"}},
	})
	require.NoError(t, err)
	assert.NotEmpty(t, response)

	assert.Equal(t, "mock-model", effectiveModelFor(service, nil), "a service call runs the service default model")
}

// TestAgentModelOverrideParticipatesInCapabilityResolution pins that the model
// an agent actually runs — not the service default — decides whether a native
// schema is sent, using the real resolver.
func TestAgentModelOverrideParticipatesInCapabilityResolution(t *testing.T) {
	service := geminiService("primary", "gemini-2.5-pro", llm.StructuredOutputPolicyAuto)

	tests := []struct {
		name               string
		botConfig          *llm.BotConfig
		wantPromptFallback bool
	}{
		{
			name:               "capable service default model sends the schema",
			botConfig:          &llm.BotConfig{Name: "agent"},
			wantPromptFallback: false,
		},
		{
			name:               "override to a model without native support rewrites the request",
			botConfig:          &llm.BotConfig{Name: "agent", Model: "gemma-3-27b-it"},
			wantPromptFallback: true,
		},
		{
			name:               "override to another capable model still sends the schema",
			botConfig:          &llm.BotConfig{Name: "agent", Model: "gemini-2.0-flash"},
			wantPromptFallback: false,
		},
		{
			name:               "deprecated structured output flag does not change the decision",
			botConfig:          &llm.BotConfig{Name: "agent", Model: "gemma-3-27b-it", StructuredOutputEnabled: true}, //nolint:staticcheck // the deprecated flag must be ignored at runtime
			wantPromptFallback: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := &recordingLanguageModel{}
			wrapper := llm.NewStructuredOutputFallbackWrapper(recorder, llm.NewNativeStructuredOutputDecision(
				service, effectiveModelFor(service, tt.botConfig), nil, bifrost.ResolveStructuredOutputCapability))

			_, err := wrapper.ChatCompletionNoStream(context.Background(), llm.CompletionRequest{
				Posts: []llm.Post{{Role: llm.PostRoleUser, Message: "Summarize the channel."}},
			}, jsonSchemaOption())
			require.NoError(t, err)

			if tt.wantPromptFallback {
				assert.Nil(t, recorder.config.JSONOutputFormat, "schema must not reach the provider")
				assert.Len(t, recorder.posts, 2, "a system instruction must be injected")
			} else {
				assert.NotNil(t, recorder.config.JSONOutputFormat, "schema must reach the provider")
				assert.Len(t, recorder.posts, 1)
			}
		})
	}
}

func TestTokenUsageIdentity(t *testing.T) {
	service := llm.ServiceConfig{
		ID:           "svc-1",
		Name:         "Primary OpenAI",
		Type:         llm.ServiceTypeOpenAI,
		APIKey:       "key",
		DefaultModel: "gpt-4o",
	}
	folded := service
	folded.DefaultModel = "gpt-4.1"

	tests := []struct {
		name      string
		service   llm.ServiceConfig
		botConfig *llm.BotConfig
		wantModel string
		wantBot   string
	}{
		{
			name:      "agent without a model override reports the service default model",
			service:   service,
			botConfig: &llm.BotConfig{Name: "agent"},
			wantModel: "gpt-4o",
			wantBot:   "agent",
		},
		{
			name:      "agent with a model override reports the effective model",
			service:   service,
			botConfig: &llm.BotConfig{Name: "agent", Model: "gpt-4.1"},
			wantModel: "gpt-4.1",
			wantBot:   "agent",
		},
		{
			name:      "agent identity survives EnsureBots folding the override into the service",
			service:   folded,
			botConfig: &llm.BotConfig{Name: "agent", Model: "gpt-4.1"},
			wantModel: "gpt-4.1",
			wantBot:   "agent",
		},
		{
			name:      "service call has no agent username and uses the service default model",
			service:   service,
			wantModel: "gpt-4o",
			wantBot:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			identity := tokenUsageIdentity(tt.service, tt.botConfig)

			assert.Equal(t, tt.wantBot, identity.BotUsername)
			assert.Equal(t, tt.wantModel, identity.DefaultModel)
			assert.Equal(t, "svc-1", identity.ServiceID)
			assert.Equal(t, "Primary OpenAI", identity.ServiceName)
			assert.Equal(t, llm.ServiceTypeOpenAI, identity.ServiceType)
		})
	}
}

// buildTestLLM returns the model production hands out: an agent's when
// botConfig is set, otherwise a direct service call's. Provider clients are
// shut down when the test ends.
func buildTestLLM(t *testing.T, mmBots *MMBots, svc llm.ServiceConfig, botConfig *llm.BotConfig, fallbacks []llm.ServiceConfig) llm.LanguageModel {
	t.Helper()
	t.Cleanup(mmBots.ShutdownServiceLLMs)

	if botConfig == nil {
		model, release, err := mmBots.AcquireServiceLLM(svc, fallbacks)
		require.NoError(t, err)
		t.Cleanup(release)
		return model
	}
	model, _, err := mmBots.getLLM(svc, *botConfig, fallbacks)
	require.NoError(t, err)
	return model
}

// recordingLanguageModel captures the request and options it was called with.
type recordingLanguageModel struct {
	posts  []llm.Post
	config llm.LanguageModelConfig
}

func (m *recordingLanguageModel) capture(request llm.CompletionRequest, opts []llm.LanguageModelOption) {
	m.posts = request.Posts
	var cfg llm.LanguageModelConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	m.config = cfg
}

func (m *recordingLanguageModel) ChatCompletion(_ context.Context, request llm.CompletionRequest, opts ...llm.LanguageModelOption) (*llm.TextStreamResult, error) {
	m.capture(request, opts)
	return &llm.TextStreamResult{Stream: make(chan llm.TextStreamEvent)}, nil
}

func (m *recordingLanguageModel) ChatCompletionNoStream(_ context.Context, request llm.CompletionRequest, opts ...llm.LanguageModelOption) (string, error) {
	m.capture(request, opts)
	return "{}", nil
}

func (m *recordingLanguageModel) CountTokens(_ context.Context, request llm.CompletionRequest, opts ...llm.LanguageModelOption) (int, error) {
	m.capture(request, opts)
	return 0, nil
}

func (m *recordingLanguageModel) InputTokenLimit() int  { return 4096 }
func (m *recordingLanguageModel) OutputTokenLimit() int { return 4096 }

// TestFirstRequestTruncatesToTheDetectedInputLimit pins that an agent whose
// service leaves the input token limit unset truncates its first request to
// the limit the provider reports, even while the model list fetched when the
// client was built is still on its way, rather than sending the whole history.
func TestFirstRequestTruncatesToTheDetectedInputLimit(t *testing.T) {
	var chatBodies []string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			// The provider is slow to list its models.
			select {
			case <-time.After(500 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"small-model","max_model_len":1000}]}`))
		case r.URL.Path == "/v1/chat/completions":
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			chatBodies = append(chatBodies, string(body))
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"id":"x","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`+"\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	service := llm.ServiceConfig{
		ID:           "svc",
		Type:         llm.ServiceTypeOpenAICompatible,
		APIKey:       "key",
		APIURL:       server.URL + "/v1",
		DefaultModel: "small-model",
	}
	model := buildTestLLM(t, newTestMMBots(t, &mockConfig{}), service, &llm.BotConfig{Name: "agent"}, nil)

	// About 2,500 tokens of history, well past the 1,000 the model takes.
	var posts []llm.Post
	for i := range 25 {
		posts = append(posts, llm.Post{Role: llm.PostRoleUser, Message: fmt.Sprintf("old-message-%02d %s", i, strings.Repeat("word ", 80))})
	}
	posts = append(posts, llm.Post{Role: llm.PostRoleUser, Message: "the newest question"})

	_, err := model.ChatCompletionNoStream(context.Background(), llm.CompletionRequest{Posts: posts})
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, chatBodies, 1)
	assert.Contains(t, chatBodies[0], "the newest question")
	assert.NotContains(t, chatBodies[0], "old-message-00", "the oldest history must be truncated")
}
