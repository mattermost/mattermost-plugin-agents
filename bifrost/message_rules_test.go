// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/stretchr/testify/assert"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// TestMessageRulesFor covers hops the failover tests cannot reach: Vertex has
// no test endpoint, and the registration name alone decides the rest.
func TestMessageRulesFor(t *testing.T) {
	b := &LLM{account: testAccount(
		&providerAccount{Provider: schemas.OpenAI},
		&providerAccount{Provider: schemas.OpenAI, ServiceType: llm.ServiceTypeOpenAI, name: customProviderName(schemas.OpenAI, "openai")},
		&providerAccount{Provider: schemas.OpenAI, ServiceType: llm.ServiceTypeOpenAICompatible, name: customProviderName(schemas.OpenAI, "compat")},
		&providerAccount{Provider: schemas.OpenAI, ServiceType: llm.ServiceTypeNorth, name: customProviderName(schemas.OpenAI, "north")},
		&providerAccount{Provider: schemas.Mistral, ServiceType: llm.ServiceTypeMistral},
		&providerAccount{Provider: schemas.Cohere, ServiceType: llm.ServiceTypeCohere},
		&providerAccount{Provider: schemas.Gemini, ServiceType: llm.ServiceTypeGemini},
		&providerAccount{Provider: schemas.Vertex},
		&providerAccount{Provider: schemas.Azure},
		&providerAccount{Provider: schemas.Bedrock},
		customAccount(schemas.Anthropic, "svc2"),
	)}

	tests := []struct {
		name     string
		provider schemas.ModelProvider
		model    string
		want     messageRules
	}{
		{
			name:     "custom Anthropic registration follows Anthropic",
			provider: customProviderName(schemas.Anthropic, "svc2"), model: "claude-sonnet-4-6",
			want: messageRules{imageLimits: imageLimitsFor(schemas.Anthropic, schemas.Anthropic), strictMessages: true, promptCaching: true, midConversationSystem: true},
		},
		{
			name:     "Claude on Vertex follows Anthropic's messages API without prompt caching",
			provider: schemas.Vertex, model: "claude-sonnet-4-6@20250929",
			want: messageRules{imageLimits: imageLimitsFor(schemas.Vertex, schemas.Anthropic), strictMessages: true, midConversationSystem: true},
		},
		{
			name:     "Claude on Azure follows Anthropic's messages API without prompt caching",
			provider: schemas.Azure, model: "claude-sonnet-4-6",
			want: messageRules{imageLimits: imageLimitsFor(schemas.Azure, schemas.Anthropic), strictMessages: true, midConversationSystem: true},
		},
		{
			name:     "Gemini on Vertex allows mid-conversation system via Bifrost",
			provider: schemas.Vertex, model: "gemini-2.5-pro",
			want: messageRules{imageLimits: imageLimitsFor(schemas.Vertex, schemas.Vertex), midConversationSystem: true},
		},
		{
			name:     "Gemini allows mid-conversation system via Bifrost",
			provider: schemas.Gemini, model: "gemini-2.5-pro",
			want: messageRules{imageLimits: imageLimitsFor(schemas.Gemini, schemas.Gemini), midConversationSystem: true},
		},
		{
			name:     "GPT on Azure follows Azure image limits and mid-conversation system",
			provider: schemas.Azure, model: "gpt-5",
			want: messageRules{imageLimits: imageLimitsFor(schemas.Azure, schemas.Azure), midConversationSystem: true},
		},
		{
			name:     "Claude on Bedrock is strict with prompt caching",
			provider: schemas.Bedrock, model: "anthropic.claude-sonnet-4-6",
			want: messageRules{imageLimits: imageLimitsFor(schemas.Bedrock, schemas.Bedrock), strictMessages: true, promptCaching: true, midConversationSystem: true},
		},
		{
			name:     "Bedrock models without cache points get no prompt caching",
			provider: schemas.Bedrock, model: "meta.llama3-70b-instruct-v1:0",
			want: messageRules{imageLimits: imageLimitsFor(schemas.Bedrock, schemas.Bedrock), strictMessages: true, midConversationSystem: true},
		},
		{
			name:     "OpenAI service type enables mid-conversation system",
			provider: customProviderName(schemas.OpenAI, "openai"), model: "gpt-5",
			want: messageRules{imageLimits: imageLimitsFor(schemas.OpenAI, schemas.OpenAI), midConversationSystem: true},
		},
		{
			name:     "OpenAI with empty service type fails safe to inlining",
			provider: schemas.OpenAI, model: "gpt-5",
			want: messageRules{imageLimits: imageLimitsFor(schemas.OpenAI, schemas.OpenAI), midConversationSystem: false},
		},
		{
			name:     "OpenAI-compatible disables mid-conversation system",
			provider: customProviderName(schemas.OpenAI, "compat"), model: "llama-3.3",
			want: messageRules{imageLimits: imageLimitsFor(schemas.OpenAI, schemas.OpenAI), midConversationSystem: false},
		},
		{
			name:     "Cohere North disables mid-conversation system",
			provider: customProviderName(schemas.OpenAI, "north"), model: "command-a",
			want: messageRules{imageLimits: imageLimitsFor(schemas.OpenAI, schemas.OpenAI), midConversationSystem: false},
		},
		{
			name:     "Mistral disables mid-conversation system",
			provider: schemas.Mistral, model: "mistral-large-latest",
			want: messageRules{imageLimits: imageLimitsFor(schemas.Mistral, schemas.Mistral), midConversationSystem: false},
		},
		{
			name:     "Cohere disables mid-conversation system",
			provider: schemas.Cohere, model: "command-r-plus",
			want: messageRules{imageLimits: imageLimitsFor(schemas.Cohere, schemas.Cohere), midConversationSystem: false},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, b.messageRulesFor(tt.provider, tt.model))
		})
	}
}
