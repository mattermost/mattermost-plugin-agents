// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bots

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// TestNativeWebSearchFollowsTheFallbackChain pins that an agent reports
// provider-native web search only when its whole fallback chain can carry it.
// An Azure fallback set to Chat Completions keeps the chain on chat, where
// native tools are not sent, so Mattermost's own web search must stand in.
func TestNativeWebSearchFollowsTheFallbackChain(t *testing.T) {
	anthropic := llm.ServiceConfig{ID: "anthropic-svc", Type: llm.ServiceTypeAnthropic, APIKey: "k", DefaultModel: "claude-sonnet-4-6"}
	azureChat := llm.ServiceConfig{ID: "azure-chat", Type: llm.ServiceTypeAzure, APIKey: "k", APIURL: "https://example.openai.azure.com", DefaultModel: "gpt-4o"}
	azureResponses := azureChat
	azureResponses.ID = "azure-responses"
	azureResponses.UseResponsesAPI = true
	withFallback := func(svc llm.ServiceConfig, fallbackID string) llm.ServiceConfig {
		svc.FallbackServiceID = fallbackID
		return svc
	}

	tests := []struct {
		name          string
		services      []llm.ServiceConfig
		wantWebSearch bool
	}{
		{name: "Anthropic alone", services: []llm.ServiceConfig{anthropic}, wantWebSearch: true},
		{name: "Anthropic with a Responses Azure fallback", services: []llm.ServiceConfig{withFallback(anthropic, azureResponses.ID), azureResponses}, wantWebSearch: true},
		{name: "Anthropic with a chat Azure fallback", services: []llm.ServiceConfig{withFallback(anthropic, azureChat.ID), azureChat}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agentStore := &stubAgentStore{agents: []llm.BotConfig{{
				ID: "bot1", Name: "searcher", DisplayName: "Searcher", ServiceID: anthropic.ID,
				EnabledNativeTools: []string{llm.NativeToolWebSearch},
			}}}
			mmBots := newEnsureBotsHarness(t, &mockConfig{services: tt.services}, agentStore, enterpriseAdvancedLicense())

			require.NoError(t, mmBots.EnsureBots())
			bots := mmBots.GetAllBots()
			require.Len(t, bots, 1)
			assert.Equal(t, tt.wantWebSearch, bots[0].HasNativeWebSearchEnabled())
		})
	}
}
