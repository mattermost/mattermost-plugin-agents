// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bots

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// usageReportingLLM answers every completion with text, one usage event per
// tool round, and an end event.
type usageReportingLLM struct {
	capturingLLM
	rounds []llm.TokenUsage
}

func (m *usageReportingLLM) ChatCompletion(_ context.Context, _ llm.CompletionRequest, _ ...llm.LanguageModelOption) (*llm.TextStreamResult, error) {
	stream := make(chan llm.TextStreamEvent, len(m.rounds)+2)
	stream <- llm.TextStreamEvent{Type: llm.EventTypeText, Value: "hello"}
	for _, usage := range m.rounds {
		stream <- llm.TextStreamEvent{Type: llm.EventTypeUsage, Value: usage}
	}
	stream <- llm.TextStreamEvent{Type: llm.EventTypeEnd}
	close(stream)
	return &llm.TextStreamResult{Stream: stream}, nil
}

// allowLogInfo accepts LogInfo calls with up to 63 key-value arguments, as
// the token usage log makes, and passes each to onCall when it is set.
func allowLogInfo(mockAPI *plugintest.API, onCall func(mock.Arguments)) {
	for arity := 1; arity <= 64; arity++ {
		args := make([]any, arity)
		for i := range args {
			args[i] = mock.Anything
		}
		call := mockAPI.On("LogInfo", args...)
		if onCall != nil {
			call.Run(onCall)
		}
		call.Return().Maybe()
	}
}

// TestTokenUsageReachesCallerWithLoggingOnOrOff pins
// that agent and service models built by the bot registry hand every usage
// event to their caller, which records it on the turn and returns it to LLM
// Bridge callers, while the usage log still gets the round's total.
func TestTokenUsageReachesCallerWithLoggingOnOrOff(t *testing.T) {
	rounds := []llm.TokenUsage{
		{InputTokens: 10, OutputTokens: 5},
		{InputTokens: 2, OutputTokens: 3},
	}

	tests := []struct {
		name       string
		loggingOn  bool
		botConfig  *llm.BotConfig
		wantLogged bool
	}{
		{name: "agent model, logging off", botConfig: &llm.BotConfig{Name: "agent"}},
		{name: "agent model, logging on", loggingOn: true, botConfig: &llm.BotConfig{Name: "agent"}, wantLogged: true},
		{name: "service model, logging off"},
		{name: "service model, logging on", loggingOn: true, wantLogged: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mmBots := newTestMMBots(t, &mockConfig{enableTokenLogging: tc.loggingOn})
			mockAPI := mockPluginAPI(mmBots)
			var logged []map[string]any
			allowLogInfo(mockAPI, func(call mock.Arguments) {
				if call.String(0) != "LLM token usage" {
					return
				}
				fields := map[string]any{}
				for i := 1; i+1 < len(call); i += 2 {
					fields[call.String(i)] = call[i+1]
				}
				logged = append(logged, fields)
			})
			mmBots.reconcileTokenUsageSinks()

			mmBots.SetBaseLLMBuilderForTest(func(llm.ServiceConfig, []llm.ServiceConfig) (llm.LanguageModel, func(), error) {
				return &usageReportingLLM{rounds: rounds}, func() {}, nil
			})
			service := openAIService("svc", "")
			service.DefaultModel = "gpt-test"
			model := buildTestLLM(t, mmBots, service, tc.botConfig, nil)

			result, err := model.ChatCompletion(context.Background(), llm.CompletionRequest{
				Posts:     []llm.Post{{Role: llm.PostRoleUser, Message: "hi"}},
				Operation: llm.OperationConversation,
			})
			require.NoError(t, err)

			var received []llm.TokenUsage
			for event := range result.Stream {
				if event.Type == llm.EventTypeUsage {
					received = append(received, event.Value.(llm.TokenUsage))
				}
			}
			assert.Equal(t, rounds, received, "every usage event must reach the caller")

			if !tc.wantLogged {
				assert.Empty(t, logged)
				return
			}
			require.Len(t, logged, 1, "the usage log gets one total per completion")
			assert.EqualValues(t, 12, logged[0]["input_tokens"])
			assert.EqualValues(t, 8, logged[0]["output_tokens"])
		})
	}
}

type recordedTokenMetric struct {
	botName                   string
	inputTokens, outputTokens int
}

type recordingMetrics struct {
	mu    sync.Mutex
	calls []recordedTokenMetric
}

func (m *recordingMetrics) ObserveTokenUsage(botName, _, _ string, inputTokens, outputTokens int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, recordedTokenMetric{botName: botName, inputTokens: inputTokens, outputTokens: outputTokens})
}

func (m *recordingMetrics) snapshot() []recordedTokenMetric {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

// TestTokenMetricsDoNotDependOnUsageLogging pins that the token counters are
// recorded at Professional and above whether or not the usage log is on, and
// never below Professional.
func TestTokenMetricsDoNotDependOnUsageLogging(t *testing.T) {
	tests := []struct {
		name        string
		level       enterprise.Level
		loggingOn   bool
		wantMetrics []recordedTokenMetric
	}{
		{name: "professional, logging off", level: enterprise.LevelProfessional, wantMetrics: []recordedTokenMetric{{botName: "agent", inputTokens: 12, outputTokens: 8}}},
		{name: "professional, logging on", level: enterprise.LevelProfessional, loggingOn: true, wantMetrics: []recordedTokenMetric{{botName: "agent", inputTokens: 12, outputTokens: 8}}},
		{name: "unlicensed, logging on", level: enterprise.LevelUnlicensed, loggingOn: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mmBots, mockAPI := newLicensedMMBots(t, tc.level, &mockConfig{enableTokenLogging: tc.loggingOn}, nil)
			allowLogInfo(mockAPI, nil)
			metrics := &recordingMetrics{}
			mmBots.metrics = metrics
			mmBots.reconcileTokenUsageSinks()

			mmBots.SetBaseLLMBuilderForTest(func(llm.ServiceConfig, []llm.ServiceConfig) (llm.LanguageModel, func(), error) {
				return &usageReportingLLM{rounds: []llm.TokenUsage{{InputTokens: 10, OutputTokens: 5}, {InputTokens: 2, OutputTokens: 3}}}, func() {}, nil
			})
			model := buildTestLLM(t, mmBots, openAIService("svc", ""), &llm.BotConfig{Name: "agent"}, nil)

			result, err := model.ChatCompletion(context.Background(), llm.CompletionRequest{
				Posts: []llm.Post{{Role: llm.PostRoleUser, Message: "hi"}},
			})
			require.NoError(t, err)
			for event := range result.Stream {
				require.NotEqual(t, llm.EventTypeError, event.Type)
			}

			assert.Equal(t, tc.wantMetrics, metrics.snapshot())
		})
	}
}
