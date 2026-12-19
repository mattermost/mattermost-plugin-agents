// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bots

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise/enterprisetest"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/loadtest"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// newPassthroughAccessChecker builds an ABAC checker that always reports
// no_policy, so tests exercise pure legacy permission behavior.
func newPassthroughAccessChecker() *accesscontrol.Checker {
	return accesscontrol.New(accesscontrol.PassthroughClient{}, nil, accesscontrol.NoMCPServerIDs, nil)
}

type failingAgentStore struct{}

func (failingAgentStore) ListAgents() ([]*llm.BotConfig, error) {
	return nil, fmt.Errorf("list agents failed")
}

type mockConfig struct {
	bots                []llm.BotConfig
	services            []llm.ServiceConfig
	enableTokenLogging  bool
	transcriptBotName   string
	transcriptBotUserID string
}

func (m *mockConfig) GetBots() []llm.BotConfig {
	return m.bots
}

func (m *mockConfig) GetServiceByID(id string) (llm.ServiceConfig, bool) {
	for _, service := range m.services {
		if service.ID == id {
			return service, true
		}
	}
	return llm.ServiceConfig{}, false
}

func (m *mockConfig) GetServices() []llm.ServiceConfig {
	return m.services
}

func (m *mockConfig) GetDefaultBotName() string {
	return "testbot"
}

func (m *mockConfig) EnableTokenUsageLogging() bool {
	return m.enableTokenLogging
}

func (m *mockConfig) EnableTokenUsageLogToPlugin() bool {
	return true
}

func (m *mockConfig) EnableTokenUsageLogToFile() bool {
	return false
}

func (m *mockConfig) GetTranscriptGenerator() string {
	return m.transcriptBotName
}

func (m *mockConfig) GetTranscriptBotUserID() string {
	return m.transcriptBotUserID
}

func newTestMMBots(t *testing.T, cfg *mockConfig) *MMBots {
	t.Helper()
	mockAPI := &plugintest.API{}
	enterprisetest.StubLicense(mockAPI, enterprise.LevelEnterpriseAdvanced)
	client := pluginapi.NewClient(mockAPI, nil)
	allowBotsLogging(mockAPI)
	licenseChecker := enterprise.NewLicenseChecker(client)
	return New(mockAPI, client, licenseChecker, cfg, nil, newPassthroughAccessChecker(), &http.Client{}, nil)
}

func allowBotsLogging(mockAPI *plugintest.API) {
	for arity := 1; arity <= 12; arity++ {
		args := make([]any, arity)
		for i := range args {
			args[i] = mock.Anything
		}
		mockAPI.On("LogWarn", args...).Return().Maybe()
		mockAPI.On("LogError", args...).Return().Maybe()
		mockAPI.On("LogDebug", args...).Return().Maybe()
	}
}

func loadTestService(raw json.RawMessage) llm.ServiceConfig {
	return llm.ServiceConfig{
		ID:                 "loadtest-svc",
		Name:               "Load test",
		Type:               llm.ServiceTypeLoadTestMock,
		LoadTestMockConfig: raw,
	}
}

func loadTestBot() llm.BotConfig {
	return llm.BotConfig{
		Name: "loadtest-bot",
	}
}

func buildTinyLoadTestProfile(t *testing.T, profileWeights map[string]float64) json.RawMessage {
	t.Helper()
	type lat struct {
		TTFTMs                    [2]int `json:"ttft_ms"`
		ChunkCount                [2]int `json:"chunk_count"`
		ChunkIntervalMs           [2]int `json:"chunk_interval_ms"`
		TotalWallTimeMsPerRequest [2]int `json:"total_wall_time_ms_per_request"`
	}
	zero := lat{[2]int{0, 0}, [2]int{0, 0}, [2]int{0, 0}, [2]int{0, 0}}
	if profileWeights == nil {
		profileWeights = map[string]float64{
			"realistic_default": 1,
			"realistic_fast":    0,
			"realistic_slow":    0,
		}
	}
	payload := struct {
		LatencyProfiles map[string]lat     `json:"latency_profiles"`
		ProfileWeights  map[string]float64 `json:"profile_weights"`
	}{
		LatencyProfiles: map[string]lat{
			"realistic_default": zero,
			"realistic_fast":    zero,
			"realistic_slow":    zero,
		},
		ProfileWeights: profileWeights,
	}
	b, err := json.Marshal(payload)
	require.NoError(t, err)
	return b
}

func TestGetBaseLLMLoadTestMockReturnsMock(t *testing.T) {
	cfg := &mockConfig{}
	mmBots := newTestMMBots(t, cfg)
	mockAPI := mmBots.ensureBotsClusterMutex.(*plugintest.API)

	mockAPI.On("LogInfo",
		"Initialized load-test mock LLM",
		"service_id", "loadtest-svc",
		"service_name", "Load test",
		"profile_summary", mock.MatchedBy(func(summary string) bool { return summary != "" }),
	).Return().Once()

	client, err := mmBots.newProviderClient(loadTestService(buildTinyLoadTestProfile(t, nil)), nil)
	require.NoError(t, err)
	require.IsType(t, &loadtest.MockLLM{}, client.model)
	mockAPI.AssertExpectations(t)
}

func TestGetLLMLoadTestMockUsesWrapperChain(t *testing.T) {
	cfg := &mockConfig{}
	mmBots := newTestMMBots(t, cfg)
	mockAPI := mmBots.ensureBotsClusterMutex.(*plugintest.API)

	mockAPI.On("LogInfo", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()

	model, providerServices, err := mmBots.getLLM(loadTestService(buildTinyLoadTestProfile(t, nil)), loadTestBot(), nil)
	require.NoError(t, err)
	require.NotNil(t, model)
	require.Equal(t, 100000, model.InputTokenLimit())
	n, err := model.CountTokens(context.Background(), llm.CompletionRequest{Posts: []llm.Post{{Message: "abcd"}}})
	require.NoError(t, err)
	require.Equal(t, 1, n)

	// The mock talks to no provider, so tools needing provider-side services
	// (e.g. sandbox file attachment) must not be offered for a load-test bot.
	require.False(t, providerServices.CanDownloadFiles())
}

func TestGetLLMResolvesProviderServicesThroughWrapperChain(t *testing.T) {
	cfg := &mockConfig{}
	mmBots := newTestMMBots(t, cfg)

	service := llm.ServiceConfig{
		ID:           "anthropic-svc",
		Type:         llm.ServiceTypeAnthropic,
		APIKey:       "test-key",
		DefaultModel: "claude-sonnet-4-6",
	}
	botCfg := llm.BotConfig{
		Name:               "sandbox-bot",
		EnabledNativeTools: []string{llm.NativeToolCodeInterpreter},
	}

	model, providerServices, err := mmBots.getLLM(service, botCfg, nil)
	require.NoError(t, err)
	t.Cleanup(mmBots.ShutdownServiceLLMs)
	require.NotNil(t, model)

	require.True(t, providerServices.CanDownloadFiles(), "an Anthropic bot must expose provider file download")

	_, assertable := model.(llm.ProviderFileDownloader)
	require.False(t, assertable, "the wrapped model must not be relied on for provider capabilities")
}

func TestGetLLMProviderServicesForNonDownloadablePrimary(t *testing.T) {
	anthropicFallback := llm.ServiceConfig{
		ID:           "anthropic-svc",
		Type:         llm.ServiceTypeAnthropic,
		APIKey:       "fallback-key",
		DefaultModel: "claude-sonnet-4-6",
	}
	tests := []struct {
		name             string
		fallbacks        []llm.ServiceConfig
		wantFileDownload bool
	}{
		{name: "OpenAI alone cannot download files"},
		{
			name:             "an Anthropic fallback can download the files of turns it serves",
			fallbacks:        []llm.ServiceConfig{anthropicFallback},
			wantFileDownload: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &mockConfig{}
			mmBots := newTestMMBots(t, cfg)

			service := llm.ServiceConfig{
				ID:           "openai-svc",
				Type:         llm.ServiceTypeOpenAI,
				APIKey:       "test-key",
				DefaultModel: "gpt-5",
			}
			botCfg := llm.BotConfig{
				Name:               "openai-sandbox-bot",
				EnabledNativeTools: []string{llm.NativeToolCodeInterpreter},
			}

			_, providerServices, err := mmBots.getLLM(service, botCfg, tt.fallbacks)
			require.NoError(t, err)
			t.Cleanup(mmBots.ShutdownServiceLLMs)
			require.Equal(t, tt.wantFileDownload, providerServices.CanDownloadFiles())
		})
	}
}

func TestSandboxFileGatesFollowTheServingChain(t *testing.T) {
	openAI := llm.ServiceConfig{ID: "openai-svc", Type: llm.ServiceTypeOpenAI, APIKey: "k", DefaultModel: "gpt-5"}
	anthropic := llm.ServiceConfig{ID: "anthropic-svc", Type: llm.ServiceTypeAnthropic, APIKey: "k2", DefaultModel: "claude-sonnet-4-6"}
	openAIWithAnthropicFallback := openAI
	openAIWithAnthropicFallback.FallbackServiceID = anthropic.ID

	tests := []struct {
		name        string
		services    []llm.ServiceConfig
		primaryID   string
		wantPromise bool
		wantAttach  bool
	}{
		{
			name:       "OpenAI primary with an Anthropic fallback attaches files but does not promise them",
			services:   []llm.ServiceConfig{openAIWithAnthropicFallback, anthropic},
			primaryID:  openAI.ID,
			wantAttach: true,
		},
		{
			name:        "Anthropic primary promises and attaches files",
			services:    []llm.ServiceConfig{anthropic},
			primaryID:   anthropic.ID,
			wantPromise: true,
			wantAttach:  true,
		},
		{
			name:      "OpenAI alone neither promises nor attaches files",
			services:  []llm.ServiceConfig{openAI},
			primaryID: openAI.ID,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &mockConfig{services: tt.services}
			agentStore := &stubAgentStore{agents: []llm.BotConfig{{
				ID: "bot1", Name: "sandbox", DisplayName: "Sandbox", ServiceID: tt.primaryID,
				EnabledNativeTools: []string{llm.NativeToolCodeInterpreter},
			}}}
			mmBots := newEnsureBotsHarness(t, cfg, agentStore, enterpriseAdvancedLicense())

			require.NoError(t, mmBots.EnsureBots())
			bots := mmBots.GetAllBots()
			require.Len(t, bots, 1)
			require.True(t, bots[0].HasNativeCodeExecutionEnabled())

			assert.Equal(t, tt.wantPromise, bots[0].ShouldPromiseSandboxFiles(), "prompt gate")
			assert.Equal(t, tt.wantAttach, bots[0].CanAttachSandboxFiles(), "attach gate")
		})
	}
}

func TestGetLLMLoadTestMockInvalidProfileJSON(t *testing.T) {
	cfg := &mockConfig{}
	mmBots := newTestMMBots(t, cfg)

	_, _, err := mmBots.getLLM(loadTestService(json.RawMessage(`{`)), loadTestBot(), nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "failed to parse load-test mock profile")
	require.Contains(t, err.Error(), "loadtest profile")

	_, _, err = mmBots.getLLM(loadTestService(json.RawMessage(`{"unknown_top_level":true}`)), loadTestBot(), nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "failed to parse load-test mock profile")
}

func TestGetBaseLLMLoadTestMockEmptyConfigUsesDefaultProfile(t *testing.T) {
	cfg := &mockConfig{}
	mmBots := newTestMMBots(t, cfg)
	mockAPI := mmBots.ensureBotsClusterMutex.(*plugintest.API)

	var summary string
	mockAPI.On("LogInfo",
		"Initialized load-test mock LLM",
		"service_id", "loadtest-svc",
		"service_name", "Load test",
		"profile_summary", mock.MatchedBy(func(s string) bool {
			summary = s
			return strings.Contains(s, "name=read_search_heavy_default") &&
				strings.Contains(s, "streaming=true") &&
				strings.Contains(s, "defaults_source=spikes/llm-latency-benchmark") &&
				strings.Contains(s, "realistic_default") &&
				strings.Contains(s, "realistic_fast") &&
				strings.Contains(s, "realistic_slow") &&
				strings.Contains(s, "0.7000") &&
				strings.Contains(s, "0.2000") &&
				strings.Contains(s, "0.1000") &&
				strings.Contains(s, "reasoning_skip_p=0.1000") &&
				strings.Contains(s, "post_limits=10,25,50,100") &&
				strings.Contains(s, "status update")
		}),
	).Return().Once()

	svc := loadTestService(nil)
	svc.LoadTestMockConfig = nil

	client, err := mmBots.newProviderClient(svc, nil)
	require.NoError(t, err)
	require.IsType(t, &loadtest.MockLLM{}, client.model)
	require.NotEmpty(t, summary)
	mockAPI.AssertExpectations(t)
}

func TestGetBaseLLMLoadTestMockProfileWeightOverride(t *testing.T) {
	cfg := &mockConfig{}
	mmBots := newTestMMBots(t, cfg)
	mockAPI := mmBots.ensureBotsClusterMutex.(*plugintest.API)

	var summary string
	mockAPI.On("LogInfo",
		"Initialized load-test mock LLM",
		"service_id", "loadtest-svc",
		"service_name", "Load test",
		"profile_summary", mock.MatchedBy(func(s string) bool {
			summary = s
			return strings.Contains(s, "realistic_default=1.0000") &&
				strings.Contains(s, "realistic_fast=0.0000") &&
				strings.Contains(s, "realistic_slow=0.0000")
		}),
	).Return().Once()

	weights := map[string]float64{
		"realistic_default": 1.0,
		"realistic_fast":    0.0,
		"realistic_slow":    0.0,
	}
	client, err := mmBots.newProviderClient(loadTestService(buildTinyLoadTestProfile(t, weights)), nil)
	require.NoError(t, err)
	require.IsType(t, &loadtest.MockLLM{}, client.model)
	require.NotEmpty(t, summary)
	mockAPI.AssertExpectations(t)
}

func TestGetAllBotUserIDs(t *testing.T) {
	tests := []struct {
		name     string
		bots     []*Bot
		expected []string
	}{
		{
			name:     "returns empty slice when no bots configured",
			bots:     nil,
			expected: []string{},
		},
		{
			name:     "returns empty slice when bots slice is empty",
			bots:     []*Bot{},
			expected: []string{},
		},
		{
			name: "returns all bot user IDs when bots exist",
			bots: []*Bot{
				{mmBot: &model.Bot{UserId: "bot1-user-id"}},
				{mmBot: &model.Bot{UserId: "bot2-user-id"}},
			},
			expected: []string{"bot1-user-id", "bot2-user-id"},
		},
		{
			name: "skips bots with nil mmBot",
			bots: []*Bot{
				{mmBot: &model.Bot{UserId: "bot1-user-id"}},
				{mmBot: nil},
				{mmBot: &model.Bot{UserId: "bot3-user-id"}},
			},
			expected: []string{"bot1-user-id", "bot3-user-id"},
		},
		{
			name: "returns correct count with single bot",
			bots: []*Bot{
				{mmBot: &model.Bot{UserId: "single-bot-id"}},
			},
			expected: []string{"single-bot-id"},
		},
		{
			name: "returns empty slice when all bots have nil mmBot",
			bots: []*Bot{
				{mmBot: nil},
				{mmBot: nil},
			},
			expected: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mmBots := &MMBots{}
			mmBots.SetBotsForTesting(tt.bots)

			result := mmBots.GetAllBotUserIDs()
			require.Equal(t, tt.expected, result)
		})
	}
}

func TestBotConfigsEqual(t *testing.T) {
	baseBotConfig := func() llm.BotConfig {
		return llm.BotConfig{
			ID:                 "bot1",
			Name:               "testbot",
			DisplayName:        "Test Bot",
			CustomInstructions: "Be helpful",
			ServiceID:          "svc1",
			Model:              "gpt-4o",
			EnableVision:       true,
			DisableTools:       false,
			ChannelAccessLevel: llm.ChannelAccessLevelAll,
			ChannelIDs:         []string{"ch1", "ch2"},
			UserAccessLevel:    llm.UserAccessLevelAll,
			UserIDs:            []string{"u1"},
			TeamIDs:            []string{"t1"},
			MaxFileSize:        1024,
			EnabledNativeTools: []string{llm.NativeToolWebSearch},
			ReasoningEnabled:   true,
			ReasoningEffort:    "medium",
			ThinkingBudget:     4096,
		}
	}

	testCases := []struct {
		name     string
		a        []llm.BotConfig
		b        []llm.BotConfig
		expected bool
	}{
		{
			name:     "both empty",
			a:        []llm.BotConfig{},
			b:        []llm.BotConfig{},
			expected: true,
		},
		{
			name:     "both nil",
			a:        nil,
			b:        nil,
			expected: true,
		},
		{
			name:     "identical configs",
			a:        []llm.BotConfig{baseBotConfig()},
			b:        []llm.BotConfig{baseBotConfig()},
			expected: true,
		},
		{
			name:     "different lengths",
			a:        []llm.BotConfig{baseBotConfig()},
			b:        []llm.BotConfig{},
			expected: false,
		},
		{
			name: "different Name",
			a:    []llm.BotConfig{baseBotConfig()},
			b: func() []llm.BotConfig {
				c := baseBotConfig()
				c.Name = "otherbot"
				return []llm.BotConfig{c}
			}(),
			expected: false,
		},
		{
			name: "different EnabledNativeTools",
			a:    []llm.BotConfig{baseBotConfig()},
			b: func() []llm.BotConfig {
				c := baseBotConfig()
				c.EnabledNativeTools = []string{}
				return []llm.BotConfig{c}
			}(),
			expected: false,
		},
		{
			name: "EnabledNativeTools added",
			a: func() []llm.BotConfig {
				c := baseBotConfig()
				c.EnabledNativeTools = nil
				return []llm.BotConfig{c}
			}(),
			b: func() []llm.BotConfig {
				c := baseBotConfig()
				c.EnabledNativeTools = []string{"web_search"}
				return []llm.BotConfig{c}
			}(),
			expected: false,
		},
		{
			name: "different CustomInstructions",
			a:    []llm.BotConfig{baseBotConfig()},
			b: func() []llm.BotConfig {
				c := baseBotConfig()
				c.CustomInstructions = "Be concise"
				return []llm.BotConfig{c}
			}(),
			expected: false,
		},
		{
			name: "different EnableVision",
			a:    []llm.BotConfig{baseBotConfig()},
			b: func() []llm.BotConfig {
				c := baseBotConfig()
				c.EnableVision = false
				return []llm.BotConfig{c}
			}(),
			expected: false,
		},
		{
			name: "different DisableTools",
			a:    []llm.BotConfig{baseBotConfig()},
			b: func() []llm.BotConfig {
				c := baseBotConfig()
				c.DisableTools = true
				return []llm.BotConfig{c}
			}(),
			expected: false,
		},
		{
			name: "different ChannelAccessLevel",
			a:    []llm.BotConfig{baseBotConfig()},
			b: func() []llm.BotConfig {
				c := baseBotConfig()
				c.ChannelAccessLevel = llm.ChannelAccessLevelBlock
				return []llm.BotConfig{c}
			}(),
			expected: false,
		},
		{
			name: "different ChannelIDs",
			a:    []llm.BotConfig{baseBotConfig()},
			b: func() []llm.BotConfig {
				c := baseBotConfig()
				c.ChannelIDs = []string{"ch3"}
				return []llm.BotConfig{c}
			}(),
			expected: false,
		},
		{
			name: "different UserIDs",
			a:    []llm.BotConfig{baseBotConfig()},
			b: func() []llm.BotConfig {
				c := baseBotConfig()
				c.UserIDs = []string{"u2", "u3"}
				return []llm.BotConfig{c}
			}(),
			expected: false,
		},
		{
			name: "different TeamIDs",
			a:    []llm.BotConfig{baseBotConfig()},
			b: func() []llm.BotConfig {
				c := baseBotConfig()
				c.TeamIDs = []string{"t2"}
				return []llm.BotConfig{c}
			}(),
			expected: false,
		},
		{
			name: "different MaxFileSize",
			a:    []llm.BotConfig{baseBotConfig()},
			b: func() []llm.BotConfig {
				c := baseBotConfig()
				c.MaxFileSize = 2048
				return []llm.BotConfig{c}
			}(),
			expected: false,
		},
		{
			name: "different ReasoningEnabled",
			a:    []llm.BotConfig{baseBotConfig()},
			b: func() []llm.BotConfig {
				c := baseBotConfig()
				c.ReasoningEnabled = false
				return []llm.BotConfig{c}
			}(),
			expected: false,
		},
		{
			name: "different ReasoningEffort",
			a:    []llm.BotConfig{baseBotConfig()},
			b: func() []llm.BotConfig {
				c := baseBotConfig()
				c.ReasoningEffort = "high"
				return []llm.BotConfig{c}
			}(),
			expected: false,
		},
		{
			name: "different ThinkingBudget",
			a:    []llm.BotConfig{baseBotConfig()},
			b: func() []llm.BotConfig {
				c := baseBotConfig()
				c.ThinkingBudget = 8192
				return []llm.BotConfig{c}
			}(),
			expected: false,
		},
		{
			name: "different order same configs",
			a: func() []llm.BotConfig {
				c1 := baseBotConfig()
				c2 := baseBotConfig()
				c2.ID = "bot2"
				c2.Name = "testbot2"
				return []llm.BotConfig{c1, c2}
			}(),
			b: func() []llm.BotConfig {
				c1 := baseBotConfig()
				c2 := baseBotConfig()
				c2.ID = "bot2"
				c2.Name = "testbot2"
				return []llm.BotConfig{c2, c1}
			}(),
			expected: true,
		},
		{
			name: "missing bot ID in second slice",
			a: func() []llm.BotConfig {
				c1 := baseBotConfig()
				c2 := baseBotConfig()
				c2.ID = "bot2"
				return []llm.BotConfig{c1, c2}
			}(),
			b: func() []llm.BotConfig {
				c1 := baseBotConfig()
				c3 := baseBotConfig()
				c3.ID = "bot3"
				return []llm.BotConfig{c1, c3}
			}(),
			expected: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			result := botConfigsEqual(tc.a, tc.b)
			require.Equal(t, tc.expected, result)
		})
	}
}

func TestServiceConfigsEqual(t *testing.T) {
	baseServiceConfig := func() llm.ServiceConfig {
		return llm.ServiceConfig{
			ID:                      "svc1",
			Name:                    "OpenAI Service",
			Type:                    llm.ServiceTypeOpenAI,
			APIKey:                  "sk-test",
			DefaultModel:            "gpt-4o",
			APIURL:                  "https://api.openai.com/v1",
			InputTokenLimit:         128000,
			OutputTokenLimit:        4096,
			StreamingTimeoutSeconds: 30,
			UseResponsesAPI:         true,
		}
	}

	testCases := []struct {
		name     string
		a        map[string]llm.ServiceConfig
		b        map[string]llm.ServiceConfig
		expected bool
	}{
		{
			name:     "both empty",
			a:        map[string]llm.ServiceConfig{},
			b:        map[string]llm.ServiceConfig{},
			expected: true,
		},
		{
			name:     "both nil",
			a:        nil,
			b:        nil,
			expected: true,
		},
		{
			name:     "identical configs",
			a:        map[string]llm.ServiceConfig{"svc1": baseServiceConfig()},
			b:        map[string]llm.ServiceConfig{"svc1": baseServiceConfig()},
			expected: true,
		},
		{
			name:     "different lengths",
			a:        map[string]llm.ServiceConfig{"svc1": baseServiceConfig()},
			b:        map[string]llm.ServiceConfig{},
			expected: false,
		},
		{
			name: "different APIURL",
			a:    map[string]llm.ServiceConfig{"svc1": baseServiceConfig()},
			b: func() map[string]llm.ServiceConfig {
				c := baseServiceConfig()
				c.APIURL = "https://custom.api.com/v1"
				return map[string]llm.ServiceConfig{"svc1": c}
			}(),
			expected: false,
		},
		{
			name: "different OutputTokenLimit",
			a:    map[string]llm.ServiceConfig{"svc1": baseServiceConfig()},
			b: func() map[string]llm.ServiceConfig {
				c := baseServiceConfig()
				c.OutputTokenLimit = 8192
				return map[string]llm.ServiceConfig{"svc1": c}
			}(),
			expected: false,
		},
		{
			name: "different UseResponsesAPI",
			a:    map[string]llm.ServiceConfig{"svc1": baseServiceConfig()},
			b: func() map[string]llm.ServiceConfig {
				c := baseServiceConfig()
				c.UseResponsesAPI = false
				return map[string]llm.ServiceConfig{"svc1": c}
			}(),
			expected: false,
		},
		{
			name: "different APIKey",
			a:    map[string]llm.ServiceConfig{"svc1": baseServiceConfig()},
			b: func() map[string]llm.ServiceConfig {
				c := baseServiceConfig()
				c.APIKey = "sk-new-key"
				return map[string]llm.ServiceConfig{"svc1": c}
			}(),
			expected: false,
		},
		{
			name: "missing service ID",
			a: map[string]llm.ServiceConfig{
				"svc1": baseServiceConfig(),
				"svc2": baseServiceConfig(),
			},
			b: map[string]llm.ServiceConfig{
				"svc1": baseServiceConfig(),
				"svc3": baseServiceConfig(),
			},
			expected: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			result := serviceConfigsEqual(tc.a, tc.b)
			require.Equal(t, tc.expected, result)
		})
	}
}

func TestEnsureBots(t *testing.T) {
	testCases := []struct {
		name               string
		cfgBots            []llm.BotConfig
		cfgServices        []llm.ServiceConfig
		isMultiLLMLicensed bool
		numCreatedBots     int
		expectError        bool
	}{
		{
			name:               "empty bots config with unlicensed server should not crash",
			cfgBots:            []llm.BotConfig{},
			cfgServices:        []llm.ServiceConfig{},
			isMultiLLMLicensed: false,
			expectError:        false,
			numCreatedBots:     0,
		},
		{
			name:               "empty bots config with licensed server should not crash",
			cfgBots:            []llm.BotConfig{},
			cfgServices:        []llm.ServiceConfig{},
			isMultiLLMLicensed: true,
			expectError:        false,
			numCreatedBots:     0,
		},
		{
			name: "single bot config with unlicensed server should work",
			cfgBots: []llm.BotConfig{
				{
					ID:          "test1",
					Name:        "testbot1",
					DisplayName: "Test Bot 1",
					ServiceID:   "service1",
				},
			},
			cfgServices: []llm.ServiceConfig{
				{
					ID:           "service1",
					Type:         llm.ServiceTypeOpenAI,
					APIKey:       "test-api-key",
					DefaultModel: "gpt-4o",
				},
			},
			isMultiLLMLicensed: false,
			expectError:        false,
			numCreatedBots:     1,
		},
		{
			name: "multiple bots config with unlicensed server should limit to one",
			cfgBots: []llm.BotConfig{
				{
					ID:          "test1",
					Name:        "testbot1",
					DisplayName: "Test Bot 1",
					ServiceID:   "service1",
				},
				{
					ID:          "test2",
					Name:        "testbot2",
					DisplayName: "Test Bot 2",
					ServiceID:   "service2",
				},
			},
			cfgServices: []llm.ServiceConfig{
				{
					ID:     "service1",
					Type:   llm.ServiceTypeOpenAI,
					APIKey: "test-api-key",
				},
				{
					ID:     "service2",
					Type:   llm.ServiceTypeOpenAI,
					APIKey: "test-api-key-2",
				},
			},
			isMultiLLMLicensed: false,
			expectError:        false,
			numCreatedBots:     1,
		},
		{
			name: "multiple bots config with licensed server should not limit",
			cfgBots: []llm.BotConfig{
				{
					ID:          "test1",
					Name:        "testbot1",
					DisplayName: "Test Bot 1",
					ServiceID:   "service1",
				},
				{
					ID:          "test2",
					Name:        "testbot2",
					DisplayName: "Test Bot 2",
					ServiceID:   "service2",
				},
			},
			cfgServices: []llm.ServiceConfig{
				{
					ID:     "service1",
					Type:   llm.ServiceTypeOpenAI,
					APIKey: "test-api-key",
				},
				{
					ID:     "service2",
					Type:   llm.ServiceTypeOpenAI,
					APIKey: "test-api-key-2",
				},
			},
			isMultiLLMLicensed: true,
			expectError:        false,
			numCreatedBots:     2,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI := &plugintest.API{}
			client := pluginapi.NewClient(mockAPI, nil)

			// Mock the license check
			if tc.isMultiLLMLicensed {
				config := &model.Config{}
				license := &model.License{}
				license.Features = &model.Features{}
				license.Features.SetDefaults()
				license.SkuShortName = model.LicenseShortSkuEnterprise
				mockAPI.On("GetConfig").Return(config).Maybe()
				mockAPI.On("GetLicense").Return(license).Maybe()
			} else {
				config := &model.Config{}
				mockAPI.On("GetConfig").Return(config).Maybe()
				mockAPI.On("GetLicense").Return((*model.License)(nil)).Maybe()
			}

			// Mock bot operations
			mockAPI.On("GetBots", mock.AnythingOfType("*model.BotGetOptions")).Return([]*model.Bot{}, nil).Maybe()
			if tc.numCreatedBots > 0 {
				mockAPI.On("CreateBot", mock.AnythingOfType("*model.Bot")).Return(func(bot *model.Bot) *model.Bot {
					for _, botCfg := range tc.cfgBots {
						if botCfg.Name != bot.Username {
							continue
						}
						for _, svc := range tc.cfgServices {
							if svc.ID != botCfg.ServiceID {
								continue
							}
							model := botCfg.Model
							if model == "" {
								model = svc.DefaultModel
							}
							assert.Equal(t, poweredByDescription(svc.Type, model), bot.Description)
							return bot
						}
					}
					return bot
				}, nil).Times(tc.numCreatedBots)
				mockAPI.On("GetUser", mock.AnythingOfType("string")).Return(&model.User{LastPictureUpdate: 0}, nil).Times(tc.numCreatedBots)
				mockAPI.On("SetProfileImage", mock.AnythingOfType("string"), mock.AnythingOfType("[]uint8")).Return(nil).Times(tc.numCreatedBots)
			}
			mockAPI.On("UpdateBotActive", mock.AnythingOfType("string"), mock.AnythingOfType("bool")).Return(&model.Bot{}, nil).Maybe()
			mockAPI.On("PatchBot", mock.AnythingOfType("string"), mock.AnythingOfType("*model.BotPatch")).Return(&model.Bot{}, nil).Maybe()

			// Mock mutex operations
			mockAPI.On("KVSetWithOptions", mock.AnythingOfType("string"), mock.AnythingOfType("[]uint8"), mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil).Maybe()
			mockAPI.On("KVDelete", mock.AnythingOfType("string")).Return(nil).Maybe()

			// Mock logging
			allowBotsLogging(mockAPI)

			licenseChecker := enterprise.NewLicenseChecker(client)
			cfg := &mockConfig{
				bots:     tc.cfgBots,
				services: tc.cfgServices,
			}
			mmBots := New(mockAPI, client, licenseChecker, cfg, nil, newPassthroughAccessChecker(), &http.Client{}, nil)

			defer mockAPI.AssertExpectations(t)

			err := mmBots.EnsureBots()
			if tc.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestEnsureBotsReusesExistingBotAccounts(t *testing.T) {
	services := []llm.ServiceConfig{
		{ID: "svc1", Type: llm.ServiceTypeOpenAI, APIKey: "k", DefaultModel: "gpt-4o"},
	}

	testCases := []struct {
		name            string
		cfgBots         []llm.BotConfig
		dbAgents        []llm.BotConfig
		previousMMBots  []*model.Bot
		expectedRenames map[string]string
		expectedPatched []string
		expectedCreates []string
		expectedRetired []string
	}{
		{
			name:            "renamed DB agent renames its existing bot account",
			dbAgents:        []llm.BotConfig{{ID: "a1", BotUserID: "bot-1", Name: "new-name", DisplayName: "Agent", ServiceID: "svc1"}},
			previousMMBots:  []*model.Bot{{UserId: "bot-1", Username: "old-name"}},
			expectedRenames: map[string]string{"bot-1": "new-name"},
			expectedPatched: []string{"bot-1"},
		},
		{
			name:            "unchanged DB agent keeps its username",
			dbAgents:        []llm.BotConfig{{ID: "a1", BotUserID: "bot-1", Name: "same-name", DisplayName: "Agent", ServiceID: "svc1"}},
			previousMMBots:  []*model.Bot{{UserId: "bot-1", Username: "same-name"}},
			expectedPatched: []string{"bot-1"},
		},
		{
			name:            "renamed DB agent does not take over a stale bot with its new name",
			dbAgents:        []llm.BotConfig{{ID: "a1", BotUserID: "bot-1", Name: "new-name", DisplayName: "Agent", ServiceID: "svc1"}},
			previousMMBots:  []*model.Bot{{UserId: "bot-1", Username: "old-name"}, {UserId: "bot-2", Username: "new-name"}},
			expectedRenames: map[string]string{"bot-1": "new-name"},
			expectedPatched: []string{"bot-1"},
			expectedRetired: []string{"bot-2"},
		},
		{
			name:            "config-defined bot is matched by username",
			cfgBots:         []llm.BotConfig{{ID: "f1", Name: "filebot", DisplayName: "File Bot", ServiceID: "svc1"}},
			previousMMBots:  []*model.Bot{{UserId: "file-bot-user", Username: "filebot"}},
			expectedPatched: []string{"file-bot-user"},
		},
		{
			name:            "DB agent whose bot account is missing gets a new one",
			dbAgents:        []llm.BotConfig{{ID: "a1", BotUserID: "bot-gone", Name: "agent", DisplayName: "Agent", ServiceID: "svc1"}},
			previousMMBots:  []*model.Bot{{UserId: "bot-other", Username: "other"}},
			expectedCreates: []string{"agent"},
			expectedRetired: []string{"bot-other"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI := &plugintest.API{}
			client := pluginapi.NewClient(mockAPI, nil)

			mockAPI.On("GetConfig").Return(&model.Config{}).Maybe()
			mockAPI.On("GetLicense").Return(&model.License{SkuShortName: model.LicenseShortSkuEnterprise, Features: &model.Features{}}).Maybe()
			mockAPI.On("GetBots", mock.AnythingOfType("*model.BotGetOptions")).Return(tc.previousMMBots, nil)
			mockAPI.On("GetUser", mock.AnythingOfType("string")).Return(&model.User{LastPictureUpdate: 1}, nil).Maybe()
			mockAPI.On("KVSetWithOptions", mock.AnythingOfType("string"), mock.AnythingOfType("[]uint8"), mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil).Maybe()
			mockAPI.On("KVDelete", mock.AnythingOfType("string")).Return(nil).Maybe()
			mockAPI.On("LogError", mock.Anything).Return(nil).Maybe()

			renames := map[string]string{}
			var patched, creates, retired []string
			mockAPI.On("PatchBot", mock.AnythingOfType("string"), mock.AnythingOfType("*model.BotPatch")).Return(func(userID string, patch *model.BotPatch) *model.Bot {
				patched = append(patched, userID)
				username := ""
				for _, prev := range tc.previousMMBots {
					if prev.UserId == userID {
						username = prev.Username
					}
				}
				if patch.Username != nil {
					renames[userID] = *patch.Username
					username = *patch.Username
				}
				return &model.Bot{UserId: userID, Username: username}
			}, nil).Maybe()
			mockAPI.On("CreateBot", mock.AnythingOfType("*model.Bot")).Return(func(bot *model.Bot) *model.Bot {
				creates = append(creates, bot.Username)
				bot.UserId = "created-" + bot.Username
				return bot
			}, nil).Maybe()
			mockAPI.On("UpdateBotActive", mock.AnythingOfType("string"), mock.AnythingOfType("bool")).Return(func(userID string, active bool) *model.Bot {
				if !active {
					retired = append(retired, userID)
				}
				return &model.Bot{UserId: userID}
			}, nil).Maybe()

			cfg := &mockConfig{bots: tc.cfgBots, services: services}
			mmBots := New(mockAPI, client, enterprise.NewLicenseChecker(client), cfg, &stubAgentStore{agents: tc.dbAgents}, newPassthroughAccessChecker(), &http.Client{}, nil)

			require.NoError(t, mmBots.EnsureBots())

			if tc.expectedRenames == nil {
				tc.expectedRenames = map[string]string{}
			}
			assert.Equal(t, tc.expectedRenames, renames)
			assert.ElementsMatch(t, tc.expectedPatched, patched)
			assert.ElementsMatch(t, tc.expectedCreates, creates)
			assert.ElementsMatch(t, tc.expectedRetired, retired)
		})
	}
}

func TestEnsureBotsReactivatesOnlyDeactivatedAccounts(t *testing.T) {
	tests := []struct {
		name             string
		botDeleteAt      int64
		userDeleteAt     int64
		expectReactivate bool
	}{
		{name: "active account is left alone", expectReactivate: false},
		{name: "deactivated bot is reactivated", botDeleteAt: 1234, userDeleteAt: 1234, expectReactivate: true},
		{name: "user deactivated through the user API is reactivated", userDeleteAt: 1234, expectReactivate: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI := &plugintest.API{}
			client := pluginapi.NewClient(mockAPI, nil)
			enterprisetest.StubLicense(mockAPI, enterprise.LevelEnterprise)
			allowBotsLogging(mockAPI)
			mockAPI.On("GetBots", mock.AnythingOfType("*model.BotGetOptions")).Return([]*model.Bot{
				{UserId: "mm-1", Username: "bot1", DeleteAt: tc.botDeleteAt},
			}, nil)
			mockAPI.On("GetUser", "mm-1").Return(&model.User{Id: "mm-1", LastPictureUpdate: 1, DeleteAt: tc.userDeleteAt}, nil).Once()
			mockAPI.On("PatchBot", "mm-1", mock.AnythingOfType("*model.BotPatch")).Return(&model.Bot{UserId: "mm-1", Username: "bot1"}, nil)
			mockAPI.On("UpdateBotActive", "mm-1", true).Return(&model.Bot{UserId: "mm-1"}, nil).Maybe()
			mockAPI.On("KVSetWithOptions", mock.AnythingOfType("string"), mock.AnythingOfType("[]uint8"), mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil).Maybe()
			mockAPI.On("KVDelete", mock.AnythingOfType("string")).Return(nil).Maybe()

			cfg := &mockConfig{
				bots:     []llm.BotConfig{validBot("file-1", "bot1", "svc1")},
				services: []llm.ServiceConfig{validOpenAIService("svc1")},
			}
			mmBots := New(mockAPI, client, enterprise.NewLicenseChecker(client), cfg, &stubAgentStore{}, newPassthroughAccessChecker(), &http.Client{}, nil)

			require.NoError(t, mmBots.EnsureBots())
			if tc.expectReactivate {
				mockAPI.AssertCalled(t, "UpdateBotActive", "mm-1", true)
			} else {
				mockAPI.AssertNotCalled(t, "UpdateBotActive", "mm-1", true)
			}
		})
	}
}

func TestEnsureBotsRetriesBotWhoseAccountSyncFailed(t *testing.T) {
	mockAPI := &plugintest.API{}
	client := pluginapi.NewClient(mockAPI, nil)
	mockAPI.On("GetConfig").Return(&model.Config{}).Maybe()
	mockAPI.On("GetLicense").Return(&model.License{SkuShortName: model.LicenseShortSkuEnterprise, Features: &model.Features{}}).Maybe()
	mockAPI.On("GetBots", mock.AnythingOfType("*model.BotGetOptions")).Return([]*model.Bot{
		{UserId: "bot-1", Username: "old-name"},
		{UserId: "bot-2", Username: "steady"},
	}, nil)
	mockAPI.On("GetUser", mock.AnythingOfType("string")).Return(&model.User{LastPictureUpdate: 1}, nil).Maybe()
	mockAPI.On("UpdateBotActive", mock.AnythingOfType("string"), true).Return(&model.Bot{}, nil).Maybe()
	mockAPI.On("KVSetWithOptions", mock.AnythingOfType("string"), mock.AnythingOfType("[]uint8"), mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil).Maybe()
	mockAPI.On("KVDelete", mock.AnythingOfType("string")).Return(nil).Maybe()
	allowBotsLogging(mockAPI)

	mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).
		Return(nil, model.NewAppError("PatchBot", "app.user.save.username_exists.app_error", nil, "", http.StatusBadRequest)).Once()
	mockAPI.On("PatchBot", "bot-1", mock.AnythingOfType("*model.BotPatch")).
		Return(&model.Bot{UserId: "bot-1", Username: "new-name"}, nil).Once()
	mockAPI.On("PatchBot", "bot-2", mock.AnythingOfType("*model.BotPatch")).
		Return(&model.Bot{UserId: "bot-2", Username: "steady"}, nil)

	services := []llm.ServiceConfig{{ID: "svc1", Type: llm.ServiceTypeOpenAI, APIKey: "k", DefaultModel: "gpt-4o"}}
	store := &stubAgentStore{agents: []llm.BotConfig{
		{ID: "a1", BotUserID: "bot-1", Name: "new-name", DisplayName: "Renamed", ServiceID: "svc1"},
		{ID: "a2", BotUserID: "bot-2", Name: "steady", DisplayName: "Steady", ServiceID: "svc1"},
	}}
	mmBots := New(mockAPI, client, enterprise.NewLicenseChecker(client), &mockConfig{services: services}, store, newPassthroughAccessChecker(), &http.Client{}, nil)
	t.Cleanup(mmBots.ShutdownServiceLLMs)

	require.NoError(t, mmBots.EnsureBots())
	assert.Nil(t, mmBots.GetBotByID("bot-1"), "a bot whose account could not be synced must not be served")
	require.NotNil(t, mmBots.GetBotByID("bot-2"))

	require.NoError(t, mmBots.EnsureBots())
	renamed := mmBots.GetBotByID("bot-1")
	require.NotNil(t, renamed, "an unchanged config must still retry the failed account sync")
	assert.Equal(t, "new-name", renamed.GetMMBot().Username)

	require.NoError(t, mmBots.EnsureBots())
	mockAPI.AssertNumberOfCalls(t, "PatchBot", 4)
}

func TestGetBotByUsernameFindsRenamedBotAccount(t *testing.T) {
	other := NewBot(llm.BotConfig{Name: "other"}, llm.ServiceConfig{}, &model.Bot{UserId: "bot-2", Username: "other"}, nil)
	renamed := NewBot(llm.BotConfig{Name: "old-name"}, llm.ServiceConfig{}, &model.Bot{UserId: "bot-1", Username: "old-name"}, nil)
	notFound := model.NewAppError("GetUserByUsername", "app.user.missing_account.const", nil, "", http.StatusNotFound)

	testCases := []struct {
		name       string
		username   string
		account    *model.User
		accountErr *model.AppError
		// renamedTo is the username bot-1's account holds now; empty means
		// it still holds old-name.
		renamedTo     string
		expected      *Bot
		expectedFirst *Bot
	}{
		{
			name:          "name in the registry",
			username:      "old-name",
			expected:      renamed,
			expectedFirst: renamed,
		},
		{
			name:          "new name already held by the agent's bot account",
			username:      "new-name",
			account:       &model.User{Id: "bot-1", Username: "new-name", IsBot: true},
			renamedTo:     "new-name",
			expected:      renamed,
			expectedFirst: renamed,
		},
		{
			name:     "name held by a bot account outside the registry",
			username: "unmanaged",
			account:  &model.User{Id: "bot-3", Username: "unmanaged", IsBot: true},
		},
		{
			name:       "name nobody holds",
			username:   "missing",
			accountErr: notFound,
		},
		{
			name:          "no name given",
			username:      "",
			expectedFirst: other,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			mmBots := newTestMMBots(t, &mockConfig{})
			mockAPI := mmBots.ensureBotsClusterMutex.(*plugintest.API)
			if tc.account != nil || tc.accountErr != nil {
				mockAPI.On("GetUserByUsername", tc.username).Return(tc.account, tc.accountErr)
			}
			liveUsername := cmp.Or(tc.renamedTo, "old-name")
			mockAPI.On("GetUser", "bot-1").Return(&model.User{Id: "bot-1", Username: liveUsername, IsBot: true}, nil).Maybe()
			mockAPI.On("GetUser", "bot-2").Return(&model.User{Id: "bot-2", Username: "other", IsBot: true}, nil).Maybe()
			mmBots.SetBotsForTesting([]*Bot{other, renamed})

			assert.Same(t, tc.expected, mmBots.GetBotByUsername(tc.username))
			assert.Same(t, tc.expectedFirst, mmBots.GetBotByUsernameOrFirst(tc.username))
		})
	}
}

func TestGetBotByAgentID(t *testing.T) {
	agentID := model.NewId()
	botUserID := model.NewId()
	bot := NewBot(
		llm.BotConfig{ID: agentID, Name: "scheduled", BotUserID: botUserID},
		llm.ServiceConfig{},
		&model.Bot{UserId: botUserID, Username: "scheduled"},
		nil,
	)
	other := NewBot(
		llm.BotConfig{ID: model.NewId(), Name: "other", BotUserID: "bot-other"},
		llm.ServiceConfig{},
		&model.Bot{UserId: "bot-other", Username: "other"},
		nil,
	)

	mmBots := newTestMMBots(t, &mockConfig{})
	mmBots.SetBotsForTesting([]*Bot{bot, other})

	assert.Same(t, bot, mmBots.GetBotByAgentID(agentID))
	assert.Nil(t, mmBots.GetBotByAgentID(botUserID), "Mattermost bot user IDs are not agent config IDs")
	assert.Nil(t, mmBots.GetBotByAgentID(""))
	assert.Nil(t, mmBots.GetBotByAgentID(model.NewId()))
	assert.Same(t, bot, mmBots.GetBotByID(botUserID), "GetBotByID still resolves the bot user ID")
}

func TestGetBotByIDOrUsername(t *testing.T) {
	alpha := NewBot(llm.BotConfig{Name: "alpha"}, llm.ServiceConfig{}, &model.Bot{UserId: "bot-a", Username: "alpha"}, nil)
	beta := NewBot(llm.BotConfig{Name: "beta"}, llm.ServiceConfig{}, &model.Bot{UserId: "bot-b", Username: "beta"}, nil)
	notFound := model.NewAppError("GetUserByUsername", "app.user.missing_account.const", nil, "", http.StatusNotFound)

	testCases := []struct {
		name           string
		botUserID      string
		legacyUsername string
		// alphaHolds is the username alpha's account holds now.
		alphaHolds string
		expected   *Bot
	}{
		{name: "ID of an available agent", botUserID: "bot-b", expected: beta},
		{name: "ID wins over the legacy name", botUserID: "bot-b", legacyUsername: "alpha", expected: beta},
		{name: "ID of a missing agent does not fall back to the legacy name", botUserID: "bot-gone", legacyUsername: "alpha"},
		{name: "ID of a missing agent does not fall back to the first agent", botUserID: "bot-gone"},
		{name: "legacy name held by the agent's account", legacyUsername: "alpha", expected: alpha},
		{name: "legacy name the agent's account released", legacyUsername: "alpha", alphaHolds: "alpha-renamed"},
		{name: "nothing configured"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &mockConfig{transcriptBotUserID: tc.botUserID, transcriptBotName: tc.legacyUsername}
			mmBots := newTestMMBots(t, cfg)
			mockAPI := mmBots.ensureBotsClusterMutex.(*plugintest.API)
			mockAPI.On("GetUser", "bot-a").Return(&model.User{Id: "bot-a", Username: cmp.Or(tc.alphaHolds, "alpha"), IsBot: true}, nil).Maybe()
			mockAPI.On("GetUser", "bot-b").Return(&model.User{Id: "bot-b", Username: "beta", IsBot: true}, nil).Maybe()
			mockAPI.On("GetUserByUsername", mock.Anything).Return(nil, notFound).Maybe()
			mmBots.SetBotsForTesting([]*Bot{alpha, beta})

			assert.Same(t, tc.expected, mmBots.GetBotByIDOrUsername(tc.botUserID, tc.legacyUsername))
			assert.Same(t, tc.expected, mmBots.getTranscriberBot(), "the transcript agent setting must resolve the same way")
		})
	}
}

// stubAgentStore returns a fixed slice. Tests can swap the slice between
// EnsureBots calls to mimic a config save changing the DB-backed agent, and
// set listErr to make ListAgents fail.
type stubAgentStore struct {
	agents  []llm.BotConfig
	listErr error
}

func (s *stubAgentStore) ListAgents() ([]*llm.BotConfig, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	out := make([]*llm.BotConfig, len(s.agents))
	for i := range s.agents {
		cfg := s.agents[i]
		out[i] = &cfg
	}
	return out, nil
}

// newEnsureBotsHarness returns an MMBots whose plugin API accepts every call
// EnsureBots makes, so tests can drive real rebuilds against cfg and store.
// Provider clients are shut down when the test ends.
func newEnsureBotsHarness(t *testing.T, cfg *mockConfig, store AgentStore, license *model.License) *MMBots {
	t.Helper()

	accounts := &botAccounts{byUserID: map[string]*model.Bot{}}
	mockAPI := &plugintest.API{}
	client := pluginapi.NewClient(mockAPI, nil)
	mockAPI.On("GetConfig").Return(&model.Config{}).Maybe()
	mockAPI.On("GetLicense").Return(license).Maybe()
	mockAPI.On("GetBots", mock.AnythingOfType("*model.BotGetOptions")).Return([]*model.Bot{}, nil).Maybe()
	mockAPI.On("CreateBot", mock.AnythingOfType("*model.Bot")).Return(accounts.create).Maybe()
	mockAPI.On("GetUser", mock.AnythingOfType("string")).Return(accounts.user).Maybe()
	mockAPI.On("SetProfileImage", mock.AnythingOfType("string"), mock.AnythingOfType("[]uint8")).Return(nil).Maybe()
	mockAPI.On("UpdateBotActive", mock.AnythingOfType("string"), mock.AnythingOfType("bool")).Return(&model.Bot{}, nil).Maybe()
	mockAPI.On("PatchBot", mock.AnythingOfType("string"), mock.AnythingOfType("*model.BotPatch")).Return(&model.Bot{}, nil).Maybe()
	mockAPI.On("KVSetWithOptions", mock.AnythingOfType("string"), mock.AnythingOfType("[]uint8"), mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil).Maybe()
	mockAPI.On("KVDelete", mock.AnythingOfType("string")).Return(nil).Maybe()
	mockAPI.On("LogInfo", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Maybe()
	allowBotsLogging(mockAPI)

	mmBots := New(mockAPI, client, enterprise.NewLicenseChecker(client), cfg, store, newPassthroughAccessChecker(), &http.Client{}, nil)
	t.Cleanup(mmBots.ShutdownServiceLLMs)
	return mmBots
}

func enterpriseAdvancedLicense() *model.License {
	return &model.License{SkuShortName: model.LicenseShortSkuEnterpriseAdvanced}
}

// dbAgents returns n DB-backed agent configs that all reference serviceID.
func dbAgents(n int, serviceID string) []llm.BotConfig {
	agents := make([]llm.BotConfig, n)
	for i := range n {
		agents[i] = llm.BotConfig{
			ID:          fmt.Sprintf("bot%d", i+1),
			Name:        fmt.Sprintf("agent%d", i+1),
			DisplayName: fmt.Sprintf("Agent %d", i+1),
			ServiceID:   serviceID,
		}
	}
	return agents
}

// TestSnapshotBotsAndServicesDoesNotMutateConfigBots pins that
// snapshotBotsAndServices treats config.GetBots() as read-only. Without the
// clone, an unlicensed-server truncate-then-append overwrites the config's
// backing array at index 1.
func TestSnapshotBotsAndServicesDoesNotMutateConfigBots(t *testing.T) {
	mockAPI := &plugintest.API{}
	client := pluginapi.NewClient(mockAPI, nil)
	mockAPI.On("GetConfig").Return(&model.Config{}).Maybe()
	mockAPI.On("GetLicense").Return((*model.License)(nil)).Maybe()
	allowBotsLogging(mockAPI)

	originalBots := []llm.BotConfig{
		{ID: "file-bot-1", Name: "filebot1", DisplayName: "File Bot 1", ServiceID: "svc1"},
		{ID: "file-bot-2", Name: "filebot2", DisplayName: "File Bot 2", ServiceID: "svc1"},
	}
	cfg := &mockConfig{
		bots: originalBots,
		services: []llm.ServiceConfig{
			{ID: "svc1", Type: llm.ServiceTypeOpenAI, APIKey: "k", DefaultModel: "gpt-5.4"},
		},
	}
	agentStore := &stubAgentStore{
		agents: []llm.BotConfig{
			{ID: "db-agent-1", Name: "dbagent1", DisplayName: "DB Agent 1", ServiceID: "svc1"},
		},
	}
	mmBots := New(mockAPI, client, enterprise.NewLicenseChecker(client), cfg, agentStore, newPassthroughAccessChecker(), &http.Client{}, nil)

	_, _, _, err := mmBots.snapshotBotsAndServices()
	require.NoError(t, err)

	require.Equal(t, originalBots[1].ID, cfg.GetBots()[1].ID,
		"snapshotBotsAndServices must not write into the config-owned slice")
	assert.Equal(t, "file-bot-2", cfg.GetBots()[1].ID)
}

// TestEnsureBotsRebuildsBotWhenServiceInputTokenLimitChanges pins that
// EnsureBots rebuilds when a service referenced only by a DB-backed agent
// changes. Without the snapshot-based equality check, the optimistic
// fast-path misses the change and the bot's LLM keeps the stale limit.
func TestEnsureBotsRebuildsBotWhenServiceInputTokenLimitChanges(t *testing.T) {
	// DB-backed agent only — no file-config bot — exercises the path
	// where the service is referenced only by an agent in the store.
	cfg := &mockConfig{
		bots: []llm.BotConfig{},
		services: []llm.ServiceConfig{
			{
				ID:              "svc1",
				Type:            llm.ServiceTypeOpenAI,
				APIKey:          "k",
				DefaultModel:    "gpt-5.4",
				InputTokenLimit: 0,
			},
		},
	}
	agentStore := &stubAgentStore{
		agents: []llm.BotConfig{
			{ID: "bot1", Name: "openai", DisplayName: "OpenAI", ServiceID: "svc1"},
		},
	}
	mmBots := newEnsureBotsHarness(t, cfg, agentStore, nil)

	require.NoError(t, mmBots.EnsureBots())
	bots := mmBots.GetAllBots()
	require.Len(t, bots, 1)
	require.NotNil(t, bots[0].LLM(), "bot must have an LLM after initial EnsureBots")
	// Capture instead of hardcoding 0: providers may return a hardcoded
	// fallback for InputTokenLimit=0 (e.g. OpenAI → 128000).
	initialLimit := bots[0].LLM().InputTokenLimit()

	// 250000 is chosen to not coincide with any provider hardcoded default.
	cfg.services = []llm.ServiceConfig{
		{
			ID:              "svc1",
			Type:            llm.ServiceTypeOpenAI,
			APIKey:          "k",
			DefaultModel:    "gpt-5.4",
			InputTokenLimit: 250000,
		},
	}

	require.NoError(t, mmBots.EnsureBots())
	bots = mmBots.GetAllBots()
	require.Len(t, bots, 1)
	require.NotNil(t, bots[0].LLM())
	require.NotEqual(t, initialLimit, bots[0].LLM().InputTokenLimit(),
		"EnsureBots must rebuild after a service-config change for a DB-backed agent")
	assert.Equal(t, 250000, bots[0].LLM().InputTokenLimit())
}

// TestEnsureBotsRebuildsBotWhenFallbackServiceChanges pins that EnsureBots
// detects changes to a service reached only through another service's fallback
// chain. resolveServiceCfgs must include fallback-chain services in the snapshot
// used for optimistic change detection; otherwise a change to a fallback service
// is missed and the bot keeps an LLM built from the stale fallback config. The
// bot references only svc1, which falls back to svc2 — so svc2 is visible to
// change detection solely because resolveServiceCfgs walks the chain.
func TestEnsureBotsRebuildsBotWhenFallbackServiceChanges(t *testing.T) {
	primaryWithFallback := func(fallbackModel string) []llm.ServiceConfig {
		return []llm.ServiceConfig{
			{
				ID:                "svc1",
				Type:              llm.ServiceTypeOpenAI,
				APIKey:            "k",
				DefaultModel:      "gpt-5.4",
				FallbackServiceID: "svc2",
			},
			{
				ID:           "svc2",
				Type:         llm.ServiceTypeAnthropic,
				APIKey:       "k2",
				DefaultModel: fallbackModel,
			},
		}
	}
	cfg := &mockConfig{
		bots:     []llm.BotConfig{},
		services: primaryWithFallback("claude-sonnet-4-20250514"),
	}
	agentStore := &stubAgentStore{
		agents: []llm.BotConfig{
			{ID: "bot1", Name: "openai", DisplayName: "OpenAI", ServiceID: "svc1"},
		},
	}
	mmBots := newEnsureBotsHarness(t, cfg, agentStore, enterpriseAdvancedLicense())

	require.NoError(t, mmBots.EnsureBots())
	bots := mmBots.GetAllBots()
	require.Len(t, bots, 1)
	require.NotNil(t, bots[0].LLM(), "bot must have an LLM after initial EnsureBots")
	initialLLM := bots[0].LLM()

	// Control: with no config change EnsureBots must take the optimistic
	// fast-path and keep the same LLM instance. This proves the fallback service
	// is represented in the snapshot *stably* — it must not look changed on every
	// run, which would defeat the fast-path.
	require.NoError(t, mmBots.EnsureBots())
	bots = mmBots.GetAllBots()
	require.Len(t, bots, 1)
	require.Same(t, initialLLM, bots[0].LLM(), "EnsureBots must not rebuild when nothing changed")

	// Mutate ONLY the fallback service (svc2). The bot references svc1, so this
	// change reaches change-detection solely through the fallback chain.
	cfg.services = primaryWithFallback("claude-3-7-sonnet-20250219")

	require.NoError(t, mmBots.EnsureBots())
	bots = mmBots.GetAllBots()
	require.Len(t, bots, 1)
	require.NotSame(t, initialLLM, bots[0].LLM(),
		"EnsureBots must rebuild when a fallback-chain service changes")
}

func TestEnsureBotsFailsWhenListAgentsFails(t *testing.T) {
	mockAPI := &plugintest.API{}
	client := pluginapi.NewClient(mockAPI, nil)

	config := &model.Config{}
	license := &model.License{}
	license.Features = &model.Features{}
	license.Features.SetDefaults()
	license.SkuShortName = model.LicenseShortSkuEnterprise
	mockAPI.On("GetConfig").Return(config).Maybe()
	mockAPI.On("GetLicense").Return(license).Maybe()

	mockAPI.On("GetBots", mock.AnythingOfType("*model.BotGetOptions")).Return([]*model.Bot{}, nil).Maybe()
	mockAPI.On("KVSetWithOptions", mock.AnythingOfType("string"), mock.AnythingOfType("[]uint8"), mock.AnythingOfType("model.PluginKVSetOptions")).Return(true, nil).Maybe()
	mockAPI.On("KVDelete", mock.AnythingOfType("string")).Return(nil).Maybe()
	allowBotsLogging(mockAPI)

	licenseChecker := enterprise.NewLicenseChecker(client)
	cfg := &mockConfig{
		bots: []llm.BotConfig{
			{ID: "b1", Name: "testbot1", DisplayName: "Test Bot 1", ServiceID: "service1"},
		},
		services: []llm.ServiceConfig{
			{ID: "service1", Type: llm.ServiceTypeOpenAI, APIKey: "key"},
		},
	}
	mmBots := New(mockAPI, client, licenseChecker, cfg, failingAgentStore{}, newPassthroughAccessChecker(), &http.Client{}, nil)

	defer mockAPI.AssertExpectations(t)

	err := mmBots.EnsureBots()
	require.Error(t, err)
	require.Contains(t, err.Error(), "list user agents")
}

// HasNativeWebSearchEnabled must be false when the service does not support
// native tools through Bifrost, even if the bot config lists web_search.
func TestHasNativeWebSearchEnabledUnsupportedServiceType(t *testing.T) {
	b := NewBot(
		llm.BotConfig{EnabledNativeTools: []string{llm.NativeToolWebSearch}},
		llm.ServiceConfig{Type: llm.ServiceTypeCohere},
		&model.Bot{UserId: "b1"},
		nil,
	)
	require.False(t, b.HasNativeWebSearchEnabled())
}

func TestHasNativeWebSearchEnabledSupportedServiceType(t *testing.T) {
	b := NewBot(
		llm.BotConfig{EnabledNativeTools: []string{llm.NativeToolWebSearch}},
		llm.ServiceConfig{Type: llm.ServiceTypeGemini},
		&model.Bot{UserId: "b1"},
		nil,
	)
	require.True(t, b.HasNativeWebSearchEnabled())
}

func TestHasNativeWebSearchEnabledRequiresResponsesAPIForOpenAICompatibleServices(t *testing.T) {
	tests := []struct {
		name     string
		service  llm.ServiceConfig
		expected bool
	}{
		{
			name:     "OpenAI-compatible disabled",
			service:  llm.ServiceConfig{Type: llm.ServiceTypeOpenAICompatible},
			expected: false,
		},
		{
			name: "OpenAI-compatible enabled",
			service: llm.ServiceConfig{
				Type:            llm.ServiceTypeOpenAICompatible,
				UseResponsesAPI: true,
			},
			expected: true,
		},
		{
			name:     "Azure disabled",
			service:  llm.ServiceConfig{Type: llm.ServiceTypeAzure},
			expected: false,
		},
		{
			name: "Azure enabled",
			service: llm.ServiceConfig{
				Type:            llm.ServiceTypeAzure,
				UseResponsesAPI: true,
			},
			expected: true,
		},
		{
			name:     "direct OpenAI always enabled",
			service:  llm.ServiceConfig{Type: llm.ServiceTypeOpenAI},
			expected: true,
		},
		{
			name:     "north does not deliver native web search",
			service:  llm.ServiceConfig{Type: llm.ServiceTypeNorth},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := NewBot(
				llm.BotConfig{EnabledNativeTools: []string{llm.NativeToolWebSearch}},
				tt.service,
				&model.Bot{UserId: "b1"},
				nil,
			)
			require.Equal(t, tt.expected, b.HasNativeWebSearchEnabled())
		})
	}
}

// Independent of file retrieval: OpenAI runs the sandbox but cannot serve its files.
func TestHasNativeCodeExecutionEnabled(t *testing.T) {
	tests := []struct {
		name     string
		service  llm.ServiceConfig
		expected bool
	}{
		{
			name:     "anthropic with code_interpreter enabled",
			service:  llm.ServiceConfig{Type: llm.ServiceTypeAnthropic},
			expected: true,
		},
		{
			name:     "openai with code_interpreter enabled",
			service:  llm.ServiceConfig{Type: llm.ServiceTypeOpenAI},
			expected: true,
		},
		{
			name:     "openai-compatible without responses api cannot deliver native tools",
			service:  llm.ServiceConfig{Type: llm.ServiceTypeOpenAICompatible},
			expected: false,
		},
		{
			name:     "openai-compatible with responses api",
			service:  llm.ServiceConfig{Type: llm.ServiceTypeOpenAICompatible, UseResponsesAPI: true},
			expected: true,
		},
		{
			// Gemini supports native tools, but not code_interpreter.
			name:     "gemini does not support code_interpreter",
			service:  llm.ServiceConfig{Type: llm.ServiceTypeGemini},
			expected: false,
		},
		{
			name:     "service without native tool support",
			service:  llm.ServiceConfig{Type: llm.ServiceTypeCohere},
			expected: false,
		},
		{
			name:     "north does not support code_interpreter",
			service:  llm.ServiceConfig{Type: llm.ServiceTypeNorth},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := NewBot(
				llm.BotConfig{EnabledNativeTools: []string{llm.NativeToolWebSearch, llm.NativeToolCodeInterpreter}},
				tt.service,
				&model.Bot{UserId: "b1"},
				nil,
			)
			require.Equal(t, tt.expected, b.HasNativeCodeExecutionEnabled())
		})
	}
}

func TestHasNativeCodeExecutionEnabledRequiresBotOptIn(t *testing.T) {
	b := NewBot(
		llm.BotConfig{EnabledNativeTools: []string{llm.NativeToolWebSearch}},
		llm.ServiceConfig{Type: llm.ServiceTypeAnthropic},
		&model.Bot{UserId: "b1"},
		nil,
	)
	require.False(t, b.HasNativeCodeExecutionEnabled())

	b = NewBot(
		llm.BotConfig{},
		llm.ServiceConfig{Type: llm.ServiceTypeAnthropic},
		&model.Bot{UserId: "b1"},
		nil,
	)
	require.False(t, b.HasNativeCodeExecutionEnabled())
}

func TestWithConfigPreservesDependencies(t *testing.T) {
	mmBot := &model.Bot{UserId: "b1"}
	service := llm.ServiceConfig{ID: "svc-1", Type: llm.ServiceTypeAnthropic}
	services := &llm.ProviderServices{FileDownloader: stubFileDownloader{}}

	original := NewBot(llm.BotConfig{Name: "agent", AutoEnableNewMCPTools: false}, service, mmBot, nil)
	original.SetProviderServicesForTest(services)

	derivedCfg := original.GetConfig()
	derivedCfg.AutoEnableNewMCPTools = true
	derived := original.WithConfig(derivedCfg)

	require.True(t, derived.GetConfig().AutoEnableNewMCPTools)
	require.Equal(t, "agent", derived.GetConfig().Name)
	require.Equal(t, service, derived.GetService())
	require.Equal(t, mmBot, derived.GetMMBot())
	require.True(t, derived.ProviderServices().CanDownloadFiles())

	require.False(t, original.GetConfig().AutoEnableNewMCPTools)
}

type stubFileDownloader struct{}

func (stubFileDownloader) DownloadProviderFile(context.Context, llm.ProviderFileReference, int64) (llm.ProviderFile, error) {
	return llm.ProviderFile{Name: "out.txt", ContentType: "text/plain", Content: []byte("x")}, nil
}

func TestPoweredByDescription(t *testing.T) {
	prefix := "Powered by openai - "
	longModel := strings.Repeat("m", model.BotDescriptionMaxRunes)

	tests := []struct {
		name        string
		serviceType string
		model       string
		want        string
	}{
		{
			name:        "service type and model",
			serviceType: "openai",
			model:       "gpt-4o",
			want:        "Powered by openai - gpt-4o",
		},
		{
			name:        "service type only when model empty",
			serviceType: "anthropic",
			model:       "",
			want:        "Powered by anthropic",
		},
		{
			name:        "azure with deployment model",
			serviceType: "azure",
			model:       "gpt-4",
			want:        "Powered by azure - gpt-4",
		},
		{
			name:        "truncates to Mattermost bot description limit",
			serviceType: "openai",
			model:       longModel,
			want:        string([]rune(prefix + longModel)[:model.BotDescriptionMaxRunes]),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := poweredByDescription(tt.serviceType, tt.model)
			assert.Equal(t, tt.want, got)
			assert.LessOrEqual(t, utf8.RuneCountInString(got), model.BotDescriptionMaxRunes)
		})
	}
}
