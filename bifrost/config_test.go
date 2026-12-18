// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// NewFromServiceConfig creates an agent's LLM that owns its Bifrost client, so
// the caller shuts it down. Provider model-list fetching is disabled here, for
// the primary and every fallback, because existing unit tests pass offline
// fake keys or POST-only test servers; limit detection is tested directly
// through NewServiceClient.
func NewFromServiceConfig(serviceConfig llm.ServiceConfig, botConfig llm.BotConfig, fallbackServices []llm.ServiceConfig, opts ...ServiceClientOption) (*LLM, error) {
	service, err := NewServiceClient(serviceConfig, fallbackServices, opts...)
	if err != nil {
		return nil, err
	}
	for _, entry := range service.model.account.entries {
		entry.limits.shutdown()
		entry.limits = nil
	}
	agent, err := service.ForAgent(botConfig)
	if err != nil {
		service.Shutdown()
		return nil, err
	}
	return agent, nil
}

func TestSupportsNativeTools(t *testing.T) {
	tests := []struct {
		serviceType string
		want        bool
	}{
		{llm.ServiceTypeOpenAI, true},
		{llm.ServiceTypeOpenAICompatible, true},
		{llm.ServiceTypeAzure, true},
		{llm.ServiceTypeAnthropic, true},
		{llm.ServiceTypeGemini, true},
		{llm.ServiceTypeVertex, true},
		{llm.ServiceTypeBedrock, false},
		{llm.ServiceTypeCohere, false},
		{llm.ServiceTypeNorth, false},
		{llm.ServiceTypeMistral, false},
		{llm.ServiceTypeScale, false},
		{"unknown", false},
	}
	for _, tt := range tests {
		t.Run(tt.serviceType, func(t *testing.T) {
			assert.Equal(t, tt.want, SupportsNativeTools(tt.serviceType))
		})
	}
}

// OpenAI runs a sandbox but its container files are not retrievable.
func TestSupportsProviderFileDownload(t *testing.T) {
	tests := []struct {
		serviceType string
		want        bool
	}{
		{llm.ServiceTypeAnthropic, true},
		{llm.ServiceTypeOpenAI, false},
		{llm.ServiceTypeOpenAICompatible, false},
		{llm.ServiceTypeAzure, false},
		{llm.ServiceTypeGemini, false},
		{llm.ServiceTypeVertex, false},
		{llm.ServiceTypeBedrock, false},
		{llm.ServiceTypeCohere, false},
		{llm.ServiceTypeNorth, false},
		{llm.ServiceTypeMistral, false},
		{llm.ServiceTypeLoadTestMock, false},
		{"unknown", false},
	}
	for _, tt := range tests {
		t.Run(tt.serviceType, func(t *testing.T) {
			assert.Equal(t, tt.want, SupportsProviderFileDownload(tt.serviceType))
		})
	}
}

func TestFilterNativeToolsForServiceType(t *testing.T) {
	allTools := []string{
		llm.NativeToolWebSearch,
		llm.NativeToolWebFetch,
		llm.NativeToolFileSearch,
		llm.NativeToolCodeInterpreter,
	}

	tests := []struct {
		name        string
		serviceType string
		tools       []string
		want        []string
	}{
		{
			// file_search is dropped even for OpenAI: the plugin cannot
			// configure the vector_store_ids the tool requires, and sending
			// the bare tool would 400 every completion.
			name:        "OpenAI keeps its Responses API tools, drops web_fetch and file_search",
			serviceType: llm.ServiceTypeOpenAI,
			tools:       allTools,
			want:        []string{llm.NativeToolWebSearch, llm.NativeToolCodeInterpreter},
		},
		{
			name:        "Azure keeps its Responses API tools, drops web_fetch and file_search",
			serviceType: llm.ServiceTypeAzure,
			tools:       allTools,
			want:        []string{llm.NativeToolWebSearch, llm.NativeToolCodeInterpreter},
		},
		{
			name:        "OpenAI-compatible keeps its Responses API tools, drops web_fetch and file_search",
			serviceType: llm.ServiceTypeOpenAICompatible,
			tools:       allTools,
			want:        []string{llm.NativeToolWebSearch, llm.NativeToolCodeInterpreter},
		},
		{
			name:        "Anthropic keeps its server tools, drops file_search",
			serviceType: llm.ServiceTypeAnthropic,
			tools:       allTools,
			want:        []string{llm.NativeToolWebSearch, llm.NativeToolWebFetch, llm.NativeToolCodeInterpreter},
		},
		{
			name:        "Gemini keeps only web_search",
			serviceType: llm.ServiceTypeGemini,
			tools:       allTools,
			want:        []string{llm.NativeToolWebSearch},
		},
		{
			name:        "Vertex keeps only web_search",
			serviceType: llm.ServiceTypeVertex,
			tools:       allTools,
			want:        []string{llm.NativeToolWebSearch},
		},
		{
			name:        "North drops all native tools",
			serviceType: llm.ServiceTypeNorth,
			tools:       allTools,
			want:        []string{},
		},
		{
			name:        "unknown tool ids are dropped",
			serviceType: llm.ServiceTypeAnthropic,
			tools:       []string{"totally_made_up", llm.NativeToolWebSearch},
			want:        []string{llm.NativeToolWebSearch},
		},
		{"Bedrock drops tools", llm.ServiceTypeBedrock, []string{llm.NativeToolWebSearch}, []string{}},
		{"Cohere drops tools", llm.ServiceTypeCohere, []string{llm.NativeToolWebSearch}, []string{}},
		{"North drops tools", llm.ServiceTypeNorth, []string{llm.NativeToolWebSearch}, []string{}},
		{"Mistral drops tools", llm.ServiceTypeMistral, []string{llm.NativeToolWebSearch}, []string{}},
		{"nil tools stay nil", llm.ServiceTypeOpenAI, nil, nil},
		{"empty tools stay empty", llm.ServiceTypeOpenAI, []string{}, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := filterNativeToolsForServiceType(tt.serviceType, tt.tools)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestNewFromServiceConfigOpenAIForcesResponsesAPI(t *testing.T) {
	tests := []struct {
		name                string
		serviceType         string
		useResponsesAPI     bool
		wantUseResponsesAPI bool
	}{
		{"OpenAI direct always uses Responses API", llm.ServiceTypeOpenAI, false, true},
		{"OpenAI direct with flag true", llm.ServiceTypeOpenAI, true, true},
		{"North always uses Responses API", llm.ServiceTypeNorth, false, true},
		{"North with flag true", llm.ServiceTypeNorth, true, true},
		{"OpenAI Compatible respects flag false", llm.ServiceTypeOpenAICompatible, false, false},
		{"OpenAI Compatible respects flag true", llm.ServiceTypeOpenAICompatible, true, true},
		{"Anthropic with native tools uses Responses", llm.ServiceTypeAnthropic, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := llm.ServiceConfig{
				ID:              "test",
				Type:            tt.serviceType,
				APIKey:          "key",
				APIURL:          "http://localhost",
				Region:          "us-east-1",
				UseResponsesAPI: tt.useResponsesAPI,
			}
			bot := llm.BotConfig{
				EnabledNativeTools: []string{"web_search"},
			}
			llmInstance, err := NewFromServiceConfig(service, bot, nil)
			require.NoError(t, err)
			defer llmInstance.Shutdown()
			assert.Equal(t, tt.wantUseResponsesAPI, llmInstance.apiMode == apiResponses)
		})
	}
}

// TestNewFromServiceConfigPropagatesInputTokenLimit pins the contract that a
// manually-set "Input token limit" in the system console flows through to
// the running LLM, so the context indicator can compute utilization. A user
// configured 250000 for an OpenAI bot and the context endpoint returned no
// input_token_limit; this catches that regression at the boundary.
func TestNewFromServiceConfigPropagatesInputTokenLimit(t *testing.T) {
	tests := []struct {
		name            string
		inputTokenLimit int
	}{
		{"manual 250000", 250000},
		{"zero passes through unchanged", 0},
		{"small value", 4096},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := llm.ServiceConfig{
				ID:              "test",
				Type:            llm.ServiceTypeOpenAI,
				APIKey:          "key",
				APIURL:          "http://localhost",
				InputTokenLimit: tt.inputTokenLimit,
			}
			llmInstance, err := NewFromServiceConfig(service, llm.BotConfig{}, nil)
			require.NoError(t, err)
			defer llmInstance.client.Shutdown()

			assert.Equal(t, tt.inputTokenLimit, llmInstance.InputTokenLimit(),
				"the manually-configured token limit must survive the trip through bifrost.Config "+
					"so the /context endpoint can render a utilization ring")
		})
	}
}

func TestNewFromServiceConfigFiltersNativeTools(t *testing.T) {
	tests := []struct {
		name        string
		serviceType string
		wantTools   bool
	}{
		{"OpenAI keeps native tools", llm.ServiceTypeOpenAI, true},
		{"Anthropic keeps native tools", llm.ServiceTypeAnthropic, true},
		{"Gemini keeps native tools", llm.ServiceTypeGemini, true},
		{"Vertex keeps native tools", llm.ServiceTypeVertex, true},
		{"Bedrock drops native tools", llm.ServiceTypeBedrock, false},
		{"Cohere drops native tools", llm.ServiceTypeCohere, false},
		{"North drops native tools", llm.ServiceTypeNorth, false},
		{"Mistral drops native tools", llm.ServiceTypeMistral, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := llm.ServiceConfig{
				ID:              "test",
				Type:            tt.serviceType,
				APIKey:          "key",
				APIURL:          "http://localhost",
				Region:          "us-east-1",
				VertexProjectID: "my-project",
			}
			bot := llm.BotConfig{
				EnabledNativeTools: []string{"web_search"},
			}
			llmInstance, err := NewFromServiceConfig(service, bot, nil)
			require.NoError(t, err)
			if tt.wantTools {
				assert.Equal(t, []string{"web_search"}, llmInstance.enabledNativeTools)
			} else {
				assert.Empty(t, llmInstance.enabledNativeTools)
			}
		})
	}
}

func TestMapServiceTypeToProviderAndIsSupported(t *testing.T) {
	tests := []struct {
		serviceType   string
		wantProvider  schemas.ModelProvider
		wantSupported bool
		wantMapError  bool
	}{
		{llm.ServiceTypeOpenAI, schemas.OpenAI, true, false},
		{llm.ServiceTypeOpenAICompatible, schemas.OpenAI, true, false},
		{llm.ServiceTypeNorth, schemas.OpenAI, true, false},
		{llm.ServiceTypeAnthropic, schemas.Anthropic, true, false},
		{llm.ServiceTypeScale, "", false, true},
		{"unknown", "", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.serviceType, func(t *testing.T) {
			assert.Equal(t, tt.wantSupported, IsSupported(tt.serviceType))
			got, err := MapServiceTypeToProvider(tt.serviceType)
			if tt.wantMapError {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantProvider, got)
		})
	}
}

func TestNormalizeNorthBaseURL(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty stays empty", input: "", want: ""},
		{name: "instance root", input: "http://host", want: "http://host/api"},
		{name: "instance root trailing slash", input: "http://host/", want: "http://host/api"},
		{name: "already /api", input: "http://host/api", want: "http://host/api"},
		{name: "/api trailing slash", input: "http://host/api/", want: "http://host/api"},
		{name: "/api/v1", input: "http://host/api/v1", want: "http://host/api"},
		{name: "/api/v1 trailing slash", input: "http://host/api/v1/", want: "http://host/api"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, normalizeNorthBaseURL(tt.input))
		})
	}
}

func TestProviderSettingsDisableStore(t *testing.T) {
	tests := []struct {
		name        string
		serviceType string
		want        bool
	}{
		{"north disables store", llm.ServiceTypeNorth, true},
		{"openai leaves store enabled", llm.ServiceTypeOpenAI, false},
		{"openai compatible leaves store enabled", llm.ServiceTypeOpenAICompatible, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := llm.ServiceConfig{
				ID:     "test",
				Type:   tt.serviceType,
				APIKey: "key",
				APIURL: "http://localhost",
			}
			provider, err := MapServiceTypeToProvider(svc.Type)
			require.NoError(t, err)
			settings := providerSettingsFromService(provider, svc)
			assert.Equal(t, tt.want, settings.DisableStore)

			acc := &providerAccount{ProviderSettings: settings}
			cfg, err := acc.GetConfigForProvider(acc.registeredName())
			require.NoError(t, err)
			if tt.want {
				require.NotNil(t, cfg.OpenAIConfig)
				assert.True(t, cfg.OpenAIConfig.DisableStore)
			} else {
				assert.Nil(t, cfg.OpenAIConfig)
			}
		})
	}
}

func TestForAgentSharesServiceClient(t *testing.T) {
	service := llm.ServiceConfig{
		ID:           "svc-anthropic",
		Type:         llm.ServiceTypeAnthropic,
		APIKey:       "anthropic-key",
		DefaultModel: "claude-sonnet-4-6",
	}
	client, err := NewServiceClient(service, nil)
	require.NoError(t, err)
	defer client.Shutdown()
	serviceLLM := client.LLM()

	agent, err := client.ForAgent(llm.BotConfig{
		Model:              "claude-opus-4-1",
		EnabledNativeTools: []string{llm.NativeToolWebSearch, "unsupported"},
		ReasoningEnabled:   true,
		ReasoningEffort:    "high",
		ThinkingBudget:     2048,
	})
	require.NoError(t, err)

	assert.Same(t, serviceLLM.client, agent.client, "an agent must not start its own Bifrost client")
	assert.Equal(t, "claude-opus-4-1", agent.defaultModel)
	assert.Equal(t, []string{llm.NativeToolWebSearch}, agent.enabledNativeTools)
	assert.True(t, agent.reasoningEnabled)
	assert.Equal(t, "high", agent.reasoningEffort)
	assert.Equal(t, 2048, agent.thinkingBudget)

	assert.Equal(t, "claude-sonnet-4-6", serviceLLM.defaultModel, "ForAgent must not change the service LLM")
	assert.Empty(t, serviceLLM.enabledNativeTools)
	assert.False(t, serviceLLM.reasoningEnabled)
}

func TestNewFromServiceConfigNorthFallbackCompatibility(t *testing.T) {
	northFallback := llm.ServiceConfig{
		ID:           "svc-north",
		Type:         llm.ServiceTypeNorth,
		APIKey:       "north-key",
		APIURL:       "http://localhost",
		DefaultModel: "command-a",
	}
	openaiFallback := llm.ServiceConfig{
		ID:           "svc-openai",
		Type:         llm.ServiceTypeOpenAI,
		APIKey:       "openai-key",
		DefaultModel: "gpt-4o",
	}

	tests := []struct {
		name          string
		primary       llm.ServiceConfig
		fallback      llm.ServiceConfig
		bot           llm.BotConfig
		wantErrSubstr string
	}{
		{
			name: "chat-path primary rejects north fallback",
			primary: llm.ServiceConfig{
				ID:           "svc-anthropic",
				Type:         llm.ServiceTypeAnthropic,
				APIKey:       "anthropic-key",
				DefaultModel: "claude-sonnet-4-20250514",
			},
			fallback:      northFallback,
			bot:           llm.BotConfig{ID: "bot-1", ServiceID: "svc-anthropic"},
			wantErrSubstr: "requires a primary service that uses the Responses API",
		},
		{
			name: "openaicompatible chat path rejects north fallback",
			primary: llm.ServiceConfig{
				ID:           "svc-compat",
				Type:         llm.ServiceTypeOpenAICompatible,
				APIKey:       "compat-key",
				APIURL:       "http://localhost",
				DefaultModel: "llama3",
			},
			fallback:      northFallback,
			bot:           llm.BotConfig{ID: "bot-1", ServiceID: "svc-compat"},
			wantErrSubstr: "requires a primary service that uses the Responses API",
		},
		{
			name: "openai responses primary with north fallback is ok",
			primary: llm.ServiceConfig{
				ID:           "svc-openai",
				Type:         llm.ServiceTypeOpenAI,
				APIKey:       "openai-key",
				DefaultModel: "gpt-4o",
			},
			fallback: northFallback,
			bot:      llm.BotConfig{ID: "bot-1", ServiceID: "svc-openai"},
		},
		{
			name: "openai primary with native tools rejects north fallback",
			primary: llm.ServiceConfig{
				ID:           "svc-openai",
				Type:         llm.ServiceTypeOpenAI,
				APIKey:       "openai-key",
				DefaultModel: "gpt-4o",
			},
			fallback: northFallback,
			bot: llm.BotConfig{
				ID:                 "bot-1",
				ServiceID:          "svc-openai",
				EnabledNativeTools: []string{llm.NativeToolWebSearch},
			},
			wantErrSubstr: "does not support provider-native tools",
		},
		{
			name: "north primary with openai fallback is ok",
			primary: llm.ServiceConfig{
				ID:           "svc-north",
				Type:         llm.ServiceTypeNorth,
				APIKey:       "north-key",
				APIURL:       "http://localhost",
				DefaultModel: "command-a",
			},
			fallback: openaiFallback,
			bot:      llm.BotConfig{ID: "bot-1", ServiceID: "svc-north"},
		},
		{
			name: "openaicompatible with responses api accepts north fallback",
			primary: llm.ServiceConfig{
				ID:              "svc-compat",
				Type:            llm.ServiceTypeOpenAICompatible,
				APIKey:          "compat-key",
				APIURL:          "http://localhost",
				DefaultModel:    "gpt-oss",
				UseResponsesAPI: true,
			},
			fallback: northFallback,
			bot:      llm.BotConfig{ID: "bot-1", ServiceID: "svc-compat"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			llmInstance, err := NewFromServiceConfig(tt.primary, tt.bot, []llm.ServiceConfig{tt.fallback})
			if tt.wantErrSubstr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErrSubstr)
				assert.Contains(t, err.Error(), tt.fallback.ID)
				return
			}
			require.NoError(t, err)
			defer llmInstance.Shutdown()
			require.Len(t, llmInstance.fallbacks, 1)
			assert.Equal(t, tt.fallback.ID, llmInstance.fallbacks[0].serviceID)
		})
	}
}

func TestChainAPIMode(t *testing.T) {
	openaiSvc := llm.ServiceConfig{ID: "openai", Type: llm.ServiceTypeOpenAI, APIKey: "k", DefaultModel: "gpt-5.2"}
	anthropicSvc := llm.ServiceConfig{ID: "anthropic", Type: llm.ServiceTypeAnthropic, APIKey: "k", DefaultModel: "claude-opus-5-5"}
	geminiSvc := llm.ServiceConfig{ID: "gemini", Type: llm.ServiceTypeGemini, APIKey: "k", DefaultModel: "gemini-2.5-flash"}
	mistralSvc := llm.ServiceConfig{ID: "mistral", Type: llm.ServiceTypeMistral, APIKey: "k", DefaultModel: "mistral-large-latest"}
	bedrockSvc := llm.ServiceConfig{ID: "bedrock", Type: llm.ServiceTypeBedrock, Region: "us-east-1", DefaultModel: "anthropic.claude-sonnet-4-6"}
	compatChat := llm.ServiceConfig{ID: "compat-chat", Type: llm.ServiceTypeOpenAICompatible, APIURL: "http://localhost", DefaultModel: "llama3"}
	compatResponses := llm.ServiceConfig{ID: "compat-resp", Type: llm.ServiceTypeOpenAICompatible, APIURL: "http://localhost", DefaultModel: "gpt-oss", UseResponsesAPI: true}
	azureChat := llm.ServiceConfig{ID: "azure-chat", Type: llm.ServiceTypeAzure, APIKey: "k", APIURL: "https://example.openai.azure.com", DefaultModel: "gpt-4o"}
	azureResponses := llm.ServiceConfig{ID: "azure-resp", Type: llm.ServiceTypeAzure, APIKey: "k", APIURL: "https://example.openai.azure.com", DefaultModel: "gpt-4o", UseResponsesAPI: true}

	tests := []struct {
		name          string
		primary       llm.ServiceConfig
		fallbacks     []llm.ServiceConfig
		want          apiMode
		wantBlockedBy string
	}{
		{name: "Anthropic alone uses chat", primary: anthropicSvc, want: apiChat},
		{name: "Anthropic with OpenAI fallback uses Responses", primary: anthropicSvc, fallbacks: []llm.ServiceConfig{openaiSvc}, want: apiResponses},
		{name: "Anthropic with OpenAI and chat-only Ollama stays on chat", primary: anthropicSvc, fallbacks: []llm.ServiceConfig{openaiSvc, compatChat}, want: apiChat},
		{name: "Mistral with OpenAI fallback stays on chat", primary: mistralSvc, fallbacks: []llm.ServiceConfig{openaiSvc}, want: apiChatOnly},
		{name: "Anthropic with Mistral and OpenAI stays on chat", primary: anthropicSvc, fallbacks: []llm.ServiceConfig{mistralSvc, openaiSvc}, want: apiChat},
		{name: "Bedrock with OpenAI fallback uses Responses", primary: bedrockSvc, fallbacks: []llm.ServiceConfig{openaiSvc}, want: apiResponses},
		{name: "OpenAI primary keeps Responses with a Mistral fallback", primary: openaiSvc, fallbacks: []llm.ServiceConfig{mistralSvc}, want: apiResponses},
		{name: "OpenAI primary keeps Responses with a chat-only Azure fallback", primary: openaiSvc, fallbacks: []llm.ServiceConfig{azureChat}, want: apiResponses},
		{name: "Anthropic with chat-only OpenAI-compatible uses chat", primary: anthropicSvc, fallbacks: []llm.ServiceConfig{compatChat}, want: apiChat},
		{name: "Anthropic with Responses OpenAI-compatible uses Responses", primary: anthropicSvc, fallbacks: []llm.ServiceConfig{compatResponses}, want: apiResponses},
		{name: "Anthropic with Responses Azure uses Responses", primary: anthropicSvc, fallbacks: []llm.ServiceConfig{azureResponses}, want: apiResponses},
		{name: "Anthropic with OpenAI and chat-only Azure stays on chat for every agent", primary: anthropicSvc, fallbacks: []llm.ServiceConfig{openaiSvc, azureChat}, want: apiChatOnly, wantBlockedBy: "azure-chat"},
		{name: "Gemini with OpenAI fallback uses Responses", primary: geminiSvc, fallbacks: []llm.ServiceConfig{openaiSvc}, want: apiResponses},
		{name: "explicit chat-only OpenAI-compatible primary stays on chat", primary: compatChat, fallbacks: []llm.ServiceConfig{openaiSvc}, want: apiChatOnly},
		{name: "explicit chat-only Azure primary stays on chat", primary: azureChat, fallbacks: []llm.ServiceConfig{openaiSvc}, want: apiChatOnly},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mode, blockedBy := chainAPIMode(tt.primary, tt.fallbacks)
			assert.Equal(t, tt.want, mode)
			assert.Equal(t, tt.wantBlockedBy, blockedBy)
		})
	}
}

func TestRoutingForAgent(t *testing.T) {
	openaiSvc := llm.ServiceConfig{ID: "openai", Type: llm.ServiceTypeOpenAI, APIKey: "k", DefaultModel: "gpt-5.2"}
	anthropicSvc := llm.ServiceConfig{ID: "anthropic", Type: llm.ServiceTypeAnthropic, APIKey: "k", DefaultModel: "claude-opus-5-5"}
	bedrockSvc := llm.ServiceConfig{ID: "bedrock", Type: llm.ServiceTypeBedrock, Region: "us-east-1", DefaultModel: "anthropic.claude-sonnet-4-6"}
	mistralSvc := llm.ServiceConfig{ID: "mistral", Type: llm.ServiceTypeMistral, APIKey: "k", DefaultModel: "mistral-large-latest"}
	compatChat := llm.ServiceConfig{ID: "compat-chat", Type: llm.ServiceTypeOpenAICompatible, APIURL: "http://localhost", DefaultModel: "llama3"}
	compatResponses := llm.ServiceConfig{ID: "compat-resp", Type: llm.ServiceTypeOpenAICompatible, APIURL: "http://localhost", DefaultModel: "gpt-oss", UseResponsesAPI: true}
	azureChat := llm.ServiceConfig{ID: "azure-chat", Type: llm.ServiceTypeAzure, APIKey: "k", APIURL: "https://example.openai.azure.com", DefaultModel: "gpt-4o"}
	webSearch := []string{llm.NativeToolWebSearch}

	tests := []struct {
		name        string
		primary     llm.ServiceConfig
		fallbacks   []llm.ServiceConfig
		nativeTools []string
		want        AgentRouting
	}{
		{name: "chain on chat loses nothing", primary: anthropicSvc, fallbacks: []llm.ServiceConfig{mistralSvc, compatChat}},
		{
			name: "native tools put the chain on Responses", primary: anthropicSvc, fallbacks: []llm.ServiceConfig{mistralSvc, openaiSvc, compatChat}, nativeTools: webSearch,
			want: AgentRouting{NativeTools: webSearch, DowngradedFallbacks: []string{"mistral", "compat-chat"}},
		},
		{name: "Responses primary", primary: openaiSvc, fallbacks: []llm.ServiceConfig{mistralSvc, compatResponses}, want: AgentRouting{DowngradedFallbacks: []string{"mistral"}}},
		{name: "native tools the primary cannot send", primary: bedrockSvc, fallbacks: []llm.ServiceConfig{mistralSvc}, nativeTools: webSearch},
		{name: "chat-only primary drops native tools", primary: compatChat, fallbacks: []llm.ServiceConfig{mistralSvc}, nativeTools: webSearch},
		{
			name: "chat-only Azure fallback drops native tools", primary: anthropicSvc, fallbacks: []llm.ServiceConfig{mistralSvc, azureChat}, nativeTools: webSearch,
			want: AgentRouting{NativeToolsBlockedBy: "azure-chat"},
		},
		{name: "chat-only Azure fallback with no native tools enabled", primary: anthropicSvc, fallbacks: []llm.ServiceConfig{azureChat}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := RoutingForAgent(tt.primary, tt.fallbacks, tt.nativeTools)
			assert.ElementsMatch(t, tt.want.NativeTools, got.NativeTools)
			assert.Equal(t, tt.want.NativeToolsBlockedBy, got.NativeToolsBlockedBy)
			assert.Equal(t, tt.want.DowngradedFallbacks, got.DowngradedFallbacks)
		})
	}
}

// TestAnthropic401FallbackToOpenAIUsesResponsesAndOmitsPrimaryOutputLimit pins
// the end-to-end failover when an Anthropic primary (high outputTokenLimit,
// invalid key) falls back to OpenAI (outputTokenLimit=0) with >128 flat tools.
// OpenAI must receive /v1/responses (avoiding /v1/chat/completions' 128-tool
// cap) and must not inherit the primary's output token limit.
func TestAnthropic401FallbackToOpenAIUsesResponsesAndOmitsPrimaryOutputLimit(t *testing.T) {
	var anthropicHits, openaiHits atomic.Int32
	var openaiPath atomic.Value
	var openaiBody atomic.Value

	anthropicSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		anthropicHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
	}))
	defer anthropicSrv.Close()

	openaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openaiHits.Add(1)
		openaiPath.Store(r.URL.Path)
		body, _ := io.ReadAll(r.Body)
		openaiBody.Store(body)
		responsesSSE(w, "answered by openai")
	}))
	defer openaiSrv.Close()

	primary := llm.ServiceConfig{
		ID:                "svc-anthropic",
		Type:              llm.ServiceTypeAnthropic,
		APIKey:            "bogus-key",
		APIURL:            anthropicSrv.URL,
		DefaultModel:      "claude-opus-5-5",
		OutputTokenLimit:  819200,
		FallbackServiceID: "svc-openai",
	}
	fallback := llm.ServiceConfig{
		ID:              "svc-openai",
		Type:            llm.ServiceTypeOpenAI,
		APIKey:          "sk-valid",
		APIURL:          openaiSrv.URL,
		DefaultModel:    "gpt-6.2-sol",
		UseResponsesAPI: true,
	}
	bot := llm.BotConfig{ID: "bot-1", ServiceID: primary.ID}

	lm, err := NewFromServiceConfig(primary, bot, []llm.ServiceConfig{fallback})
	require.NoError(t, err)
	defer lm.Shutdown()

	toolStore := llm.NewToolStore()
	tools := make([]llm.Tool, 0, 140)
	for i := range 140 {
		tools = append(tools, llm.Tool{
			Name:        fmt.Sprintf("tool_%03d", i),
			Description: "test tool",
			Schema:      map[string]any{"type": "object", "properties": map[string]any{}},
		})
	}
	toolStore.AddTools(tools)

	out, err := lm.ChatCompletionNoStream(context.Background(), llm.CompletionRequest{
		Posts: []llm.Post{
			{Role: llm.PostRoleSystem, Message: "You are helpful."},
			{Role: llm.PostRoleUser, Message: "hello"},
		},
		Context: &llm.Context{Tools: toolStore},
	})
	require.NoError(t, err)
	assert.Equal(t, "answered by openai", out)
	assert.Equal(t, int32(1), anthropicHits.Load())
	assert.Equal(t, int32(1), openaiHits.Load())
	assert.Equal(t, "/v1/responses", openaiPath.Load(), "OpenAI fallback must hit /v1/responses")

	var parsed map[string]any
	require.NoError(t, json.Unmarshal(openaiBody.Load().([]byte), &parsed))
	_, hasMaxOutput := parsed["max_output_tokens"]
	_, hasMaxCompletion := parsed["max_completion_tokens"]
	assert.False(t, hasMaxOutput, "OpenAI fallback with outputTokenLimit=0 must not inherit primary max_output_tokens")
	assert.False(t, hasMaxCompletion, "OpenAI fallback with outputTokenLimit=0 must not inherit primary max_completion_tokens")
	sentTools, _ := parsed["tools"].([]any)
	assert.Len(t, sentTools, 140)
}
