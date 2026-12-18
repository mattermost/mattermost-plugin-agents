// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package evals

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/bifrost"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

func TestLoadThreadFromJSON(t *testing.T) {
	evalT := &EvalT{T: t}
	path := filepath.Join("..", "threads", "eval_timed_dnd.json")

	threadData := LoadThreadFromJSON(evalT, path)

	// Validate thread data fields
	assert.NotNil(t, threadData.RootPost, "RootPost should not be nil")
	assert.NotNil(t, threadData.PostList, "PostList should not be nil")
	assert.NotNil(t, threadData.Channel, "Channel should not be nil")
	assert.NotNil(t, threadData.Team, "Team should not be nil")
	assert.NotEmpty(t, threadData.Users, "Users should not be empty")

	// Check for specific expected data based on known content
	assert.Equal(t, "17bfnb1uwb8epewp4q3x3rx9go", threadData.Channel.Id)
	assert.Equal(t, "Developers: Server", threadData.Channel.DisplayName)
	assert.Equal(t, "rcgiyftm7jyrxnma1osd8zswby", threadData.Team.Id)
	assert.Equal(t, "Contributors", threadData.Team.DisplayName)

	// Validate user data
	require.Contains(t, threadData.Users, "guk95b7obfrq7b995jcxaknxga")
	assert.Equal(t, "harrison", threadData.Users["guk95b7obfrq7b995jcxaknxga"].Username)
}

func TestIsTransientProviderError(t *testing.T) {
	tests := []struct {
		name string
		msg  string
		want bool
	}{
		{"rate limit", "bifrost error: Rate limit exceeded (status=429 type=rate_limited code=1300 provider=mistral)", true},
		{"server error", "bifrost error: upstream unavailable (status=503 provider=openai)", true},
		{"timeout", "bifrost error: context deadline exceeded", true},
		{"rejected credentials", "bifrost error: all configured keys returned permanent per-key errors (401/402/403) (status=502 type=upstream_credentials_exhausted provider=openai)", false},
		{"exhausted quota", "bifrost error: You exceeded your current quota (status=429 type=insufficient_quota code=insufficient_quota provider=openai)", false},
		{"missing deployment", "bifrost error: The API deployment for this resource does not exist. (status=404 type=invalid_request_error code=DeploymentNotFound provider=azure)", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, isTransientProviderError(errors.New(tc.msg)))
		})
	}
}

func TestServiceChainFor(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "anthropic-key")
	t.Setenv("ANTHROPIC_MODEL", "")
	t.Setenv("OPENAI_API_KEY", "openai-key")
	t.Setenv("OPENAI_MODEL", "")
	t.Setenv("GEMINI_API_KEY", "gemini-key")
	t.Setenv("GEMINI_MODEL", "")
	t.Setenv("VERTEX_PROJECT_ID", "project")
	t.Setenv("VERTEX_REGION", "")
	t.Setenv("VERTEX_MODEL", "")
	t.Setenv("MISTRAL_API_KEY", "")

	type hop struct {
		id, serviceType, model, fallbackID string
	}
	tests := []struct {
		name         string
		provider     string
		override     string
		want         []hop
		wantServing  string
		wantErrorSub string
	}{
		{
			name:        "single provider",
			provider:    "gemini",
			want:        []hop{{"gemini", llm.ServiceTypeGemini, DefaultGeminiModel, ""}},
			wantServing: DefaultGeminiModel,
		},
		{
			name:        "vertex defaults to the global region",
			provider:    "vertex",
			want:        []hop{{"vertex", llm.ServiceTypeVertex, DefaultVertexModel, ""}},
			wantServing: DefaultVertexModel,
		},
		{
			name:     "primary with a fallback, override on the primary only",
			provider: "Anthropic+OpenAI",
			override: "claude-test",
			want: []hop{
				{"anthropic", llm.ServiceTypeAnthropic, "claude-test", "openai"},
				{"openai", llm.ServiceTypeOpenAI, DefaultOpenAIModel, ""},
			},
			wantServing: "claude-test",
		},
		{
			name:     "a repeated provider gets its own service ID",
			provider: "openai+openai",
			want: []hop{
				{"openai", llm.ServiceTypeOpenAI, DefaultOpenAIModel, "openai-2"},
				{"openai-2", llm.ServiceTypeOpenAI, DefaultOpenAIModel, ""},
			},
			wantServing: DefaultOpenAIModel,
		},
		{
			name:     "an unavailable primary is served by its fallback",
			provider: "unavailable+gemini",
			want: []hop{
				{"unavailable", llm.ServiceTypeAnthropic, DefaultAnthropicModel, "gemini"},
				{"gemini", llm.ServiceTypeGemini, DefaultGeminiModel, ""},
			},
			wantServing: DefaultGeminiModel,
		},
		{
			name:     "every unavailable provider is skipped for the serving model",
			provider: "unavailable+unavailable+openai",
			want: []hop{
				{"unavailable", llm.ServiceTypeAnthropic, DefaultAnthropicModel, "unavailable-2"},
				{"unavailable-2", llm.ServiceTypeAnthropic, DefaultAnthropicModel, "openai"},
				{"openai", llm.ServiceTypeOpenAI, DefaultOpenAIModel, ""},
			},
			wantServing: DefaultOpenAIModel,
		},
		{name: "missing credentials in a fallback", provider: "anthropic+mistral", wantErrorSub: "MISTRAL_API_KEY"},
		{name: "empty chain entry", provider: "anthropic+", wantErrorSub: "empty entry"},
		{name: "unknown provider", provider: "anthropic+nope", wantErrorSub: "unknown provider"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			chain, err := serviceChainFor(tc.provider, tc.override)
			if tc.wantErrorSub != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErrorSub)
				return
			}
			require.NoError(t, err)
			defer chain.close()
			services := chain.services

			got := make([]hop, 0, len(services))
			for _, svc := range services {
				assert.True(t, llm.IsValidService(svc), "service %s must be valid", svc.ID)
				got = append(got, hop{svc.ID, svc.Type, svc.DefaultModel, svc.FallbackServiceID})
			}
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.wantServing, chain.servingModel())
			if services[0].Type == llm.ServiceTypeVertex {
				assert.Equal(t, DefaultVertexRegion, services[0].Region)
			}

			resolved, err := llm.ResolveFallbackChain(services[0].ID, llm.ServiceLookup(services))
			require.NoError(t, err, "the chain must resolve as the plugin resolves it")
			assert.Len(t, resolved, len(services)-1)

			client, err := bifrost.NewServiceClient(services[0], resolved)
			require.NoError(t, err, "the plugin must accept the chain")
			client.Shutdown()
		})
	}
}

func TestEveryProviderInAllIsKnown(t *testing.T) {
	for _, provider := range allProviders {
		t.Run(provider, func(t *testing.T) {
			chain, err := serviceChainFor(provider, "")
			chain.close()
			if err != nil {
				assert.Contains(t, err.Error(), "environment variable is not set", "only missing credentials may stop a provider in the all list")
			}
		})
	}
}

func TestEveryChainWithAnOpenAIServiceUsesTheServiceTier(t *testing.T) {
	t.Setenv(openAIServiceTierEnv, "flex")
	tests := []struct {
		provider string
		wantTier string
	}{
		{provider: "openai", wantTier: "flex"},
		{provider: "anthropic+openai", wantTier: "flex"},
		{provider: "unavailable+openai", wantTier: "flex"},
		{provider: "anthropic", wantTier: ""},
		{provider: "gemini+openaicompatible", wantTier: ""},
	}
	for _, tc := range tests {
		t.Run(tc.provider, func(t *testing.T) {
			metered, ok := roleModel{provider: tc.provider}.metered(&usageMeter{}, false).(*meteredLLM)
			require.True(t, ok)
			assert.Equal(t, tc.wantTier, metered.serviceTier)
		})
	}
}
