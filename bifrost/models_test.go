// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

func TestConvertBifrostModels(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	strPtr := func(s string) *string { return &s }

	input := []schemas.Model{
		{
			ID:              "anthropic/claude-sonnet-4-5",
			Name:            strPtr("Claude Sonnet 4.5"),
			MaxInputTokens:  intPtr(200000),
			MaxOutputTokens: intPtr(8192),
			ContextLength:   intPtr(200000),
		},
		{
			// Cohere / Mistral / Groq publish ContextLength only; the converter
			// must use it as the InputTokenLimit so the UI can auto-fill.
			ID:            "cohere/command-r",
			ContextLength: intPtr(128000),
		},
		{
			// Provider gave us nothing — pointers stay nil.
			ID: "custom-model",
		},
	}

	got := convertBifrostModels(input)
	require.Len(t, got, 3)

	assert.Equal(t, "claude-sonnet-4-5", got[0].ID)
	assert.Equal(t, "Claude Sonnet 4.5", got[0].DisplayName)
	require.NotNil(t, got[0].InputTokenLimit)
	assert.Equal(t, 200000, *got[0].InputTokenLimit)
	require.NotNil(t, got[0].OutputTokenLimit)
	assert.Equal(t, 8192, *got[0].OutputTokenLimit)
	require.NotNil(t, got[0].ContextLength)
	assert.Equal(t, 200000, *got[0].ContextLength)

	assert.Equal(t, "command-r", got[1].ID)
	assert.Equal(t, "command-r", got[1].DisplayName)
	require.NotNil(t, got[1].InputTokenLimit, "InputTokenLimit must fall back to ContextLength")
	assert.Equal(t, 128000, *got[1].InputTokenLimit)
	assert.Nil(t, got[1].OutputTokenLimit, "MaxOutputTokens not provided → nil")
	require.NotNil(t, got[1].ContextLength)
	assert.Equal(t, 128000, *got[1].ContextLength)

	assert.Equal(t, "custom-model", got[2].ID)
	assert.Nil(t, got[2].InputTokenLimit)
	assert.Nil(t, got[2].OutputTokenLimit)
	assert.Nil(t, got[2].ContextLength)
}

func TestFetchNorthModels(t *testing.T) {
	const apiKey = "north-test-key"
	intPtr := func(v int) *int { return &v }

	tests := []struct {
		name             string
		status           int
		pages            []map[string]any
		oversizedBody    bool
		wantIDs          []string
		wantDisplay      []string
		wantInput        *int
		wantOutput       *int
		wantErrSubstring string
		wantAuth         bool
		wantPageCount    int
	}{
		{
			name: "success with pagination",
			pages: []map[string]any{
				{
					"data": []map[string]any{
						{
							"id":             "ignored",
							"name":           "command-a",
							"display_name":   "Command A",
							"context_length": 128000,
							"max_tokens":     8192,
						},
					},
					"next_token": "page-2",
				},
				{
					"data": []map[string]any{
						{
							"name":         "command-b",
							"display_name": "",
						},
					},
					"next_token": nil,
				},
			},
			wantIDs:       []string{"command-a", "command-b"},
			wantDisplay:   []string{"Command A", "command-b"},
			wantInput:     intPtr(128000),
			wantOutput:    intPtr(8192),
			wantAuth:      true,
			wantPageCount: 2,
		},
		{
			name:             "404 error",
			status:           http.StatusNotFound,
			wantErrSubstring: "404",
			wantAuth:         true,
		},
		{
			name:             "oversized body",
			oversizedBody:    true,
			wantErrSubstring: fmt.Sprintf("exceeded %d bytes", northModelsMaxBodyBytes),
			wantAuth:         true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var page int
			var sawAuth string
			var paths []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sawAuth = r.Header.Get("Authorization")
				paths = append(paths, r.URL.Path+"?"+r.URL.RawQuery)
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "application/json", r.Header.Get("Accept"))
				assert.Equal(t, "/api/v2/models", r.URL.Path)

				if tt.status != 0 {
					w.WriteHeader(tt.status)
					_, _ = fmt.Fprintf(w, `{"error":%q}`, apiKey)
					return
				}
				if tt.oversizedBody {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(strings.Repeat("a", northModelsMaxBodyBytes+1)))
					return
				}

				idx := page
				page++
				if idx >= len(tt.pages) {
					http.Error(w, "unexpected extra page", http.StatusInternalServerError)
					return
				}
				if idx == 0 {
					assert.Empty(t, r.URL.Query().Get("next_token"))
				} else {
					assert.Equal(t, "page-2", r.URL.Query().Get("next_token"))
				}
				assert.Equal(t, "100", r.URL.Query().Get("limit"))
				w.Header().Set("Content-Type", "application/json")
				assert.NoError(t, json.NewEncoder(w).Encode(tt.pages[idx]))
			}))
			defer server.Close()

			models, err := FetchModelsForService(context.Background(), llm.ServiceConfig{
				Type:   llm.ServiceTypeNorth,
				APIKey: apiKey,
				APIURL: server.URL,
			})

			if tt.wantAuth {
				assert.Equal(t, "Bearer "+apiKey, sawAuth)
			}
			if tt.wantErrSubstring != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErrSubstring)
				assert.NotContains(t, err.Error(), apiKey)
				return
			}
			require.NoError(t, err)
			require.Len(t, models, len(tt.wantIDs))
			for i, id := range tt.wantIDs {
				assert.Equal(t, id, models[i].ID)
				assert.Equal(t, tt.wantDisplay[i], models[i].DisplayName)
			}
			if tt.wantInput != nil {
				require.NotNil(t, models[0].InputTokenLimit)
				assert.Equal(t, *tt.wantInput, *models[0].InputTokenLimit)
				require.NotNil(t, models[0].ContextLength)
				assert.Equal(t, *tt.wantInput, *models[0].ContextLength)
			}
			if tt.wantOutput != nil {
				require.NotNil(t, models[0].OutputTokenLimit)
				assert.Equal(t, *tt.wantOutput, *models[0].OutputTokenLimit)
			}
			if tt.wantPageCount > 0 {
				assert.Len(t, paths, tt.wantPageCount)
			}
		})
	}
}

func TestFetchOpenAICompatibleModels(t *testing.T) {
	const apiKey = "compat-secret-key"
	intPtr := func(v int) *int { return &v }

	tests := []struct {
		name             string
		apiKey           string
		orgID            string
		apiURLSuffix     string
		status           int
		body             string
		oversizedBody    bool
		overrideURL      string
		wantModels       []llm.ModelInfo
		wantErrSubstring string
		wantAuthHeader   string
		wantOrgHeader    string
	}{
		{
			name:         "parses vLLM, Groq, OpenRouter, LM Studio, and standard OpenAI fields",
			apiKey:       apiKey,
			orgID:        "org-123",
			apiURLSuffix: "/v1",
			body: `{
				"object": "list",
				"data": [
					{"id": "vllm-llama", "max_model_len": 131072, "max_output_tokens": 16384},
					{"id": "groq-qwen", "context_window": 32768, "max_completion_tokens": 8192},
					{"id": "openrouter-model", "name": "OR Model", "context_length": 200000, "top_provider": {"max_completion_tokens": 64000}},
					{"id": "lmstudio-local", "display_name": "Local LM", "max_context_length": 65536, "max_tokens": 4096},
					{"id": "explicit-input", "max_input_tokens": 100000, "context_length": 128000, "max_output_tokens": 0},
					{"id": "plain-model"}
				]
			}`,
			wantModels: []llm.ModelInfo{
				{ID: "vllm-llama", DisplayName: "vllm-llama", InputTokenLimit: intPtr(131072), OutputTokenLimit: intPtr(16384), ContextLength: intPtr(131072)},
				{ID: "groq-qwen", DisplayName: "groq-qwen", InputTokenLimit: intPtr(32768), OutputTokenLimit: intPtr(8192), ContextLength: intPtr(32768)},
				{ID: "openrouter-model", DisplayName: "OR Model", InputTokenLimit: intPtr(200000), OutputTokenLimit: intPtr(64000), ContextLength: intPtr(200000)},
				{ID: "lmstudio-local", DisplayName: "Local LM", InputTokenLimit: intPtr(65536), OutputTokenLimit: intPtr(4096), ContextLength: intPtr(65536)},
				{ID: "explicit-input", DisplayName: "explicit-input", InputTokenLimit: intPtr(100000), OutputTokenLimit: nil, ContextLength: intPtr(128000)},
				{ID: "plain-model", DisplayName: "plain-model"},
			},
			wantAuthHeader: "Bearer " + apiKey,
			wantOrgHeader:  "org-123",
		},
		{
			name:   "keyless local server with bare array omits Authorization header",
			apiKey: "",
			body:   `[{"id": "local-gemma", "context_length": 32768, "max_tokens": 4096}]`,
			wantModels: []llm.ModelInfo{
				{ID: "local-gemma", DisplayName: "local-gemma", InputTokenLimit: intPtr(32768), OutputTokenLimit: intPtr(4096), ContextLength: intPtr(32768)},
			},
		},
		{
			name:             "non-2xx error redacts API key",
			apiKey:           apiKey,
			status:           http.StatusUnauthorized,
			body:             fmt.Sprintf(`{"error": %q}`, apiKey),
			wantErrSubstring: "401",
			wantAuthHeader:   "Bearer " + apiKey,
		},
		{
			name:             "oversized body rejected",
			apiKey:           apiKey,
			oversizedBody:    true,
			wantErrSubstring: fmt.Sprintf("exceeded %d bytes", northModelsMaxBodyBytes),
			wantAuthHeader:   "Bearer " + apiKey,
		},
		{
			name:             "rejects URL with embedded credentials",
			overrideURL:      "http://user:pass@localhost:8000/v1",
			wantErrSubstring: "invalid OpenAI-compatible API URL",
		},
		{
			name:             "rejects non-http scheme",
			overrideURL:      "file:///etc/passwd",
			wantErrSubstring: "invalid OpenAI-compatible API URL",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var sawAuth, sawOrg, sawPath string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sawAuth = r.Header.Get("Authorization")
				sawOrg = r.Header.Get("OpenAI-Organization")
				sawPath = r.URL.Path
				if tt.status != 0 {
					w.WriteHeader(tt.status)
					_, _ = w.Write([]byte(tt.body))
					return
				}
				if tt.oversizedBody {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(strings.Repeat("a", northModelsMaxBodyBytes+1)))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			targetURL := server.URL + tt.apiURLSuffix
			if tt.overrideURL != "" {
				targetURL = tt.overrideURL
			}

			got, err := FetchModelsForService(context.Background(), llm.ServiceConfig{
				Type:   llm.ServiceTypeOpenAICompatible,
				APIURL: targetURL,
				APIKey: tt.apiKey,
				OrgID:  tt.orgID,
			})

			if tt.wantErrSubstring != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErrSubstring)
				if tt.apiKey != "" {
					assert.NotContains(t, err.Error(), tt.apiKey)
				}
				return
			}

			require.NoError(t, err)
			assert.Equal(t, "/v1/models", sawPath)
			assert.Equal(t, tt.wantAuthHeader, sawAuth)
			assert.Equal(t, tt.wantOrgHeader, sawOrg)
			assert.Equal(t, tt.wantModels, got)
		})
	}
}

func TestFindModelTokenLimits(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	models := []llm.ModelInfo{
		{ID: "claude-sonnet-4-6", InputTokenLimit: intPtr(200000), OutputTokenLimit: intPtr(128000)},
		{ID: "vllm-llama", ContextLength: intPtr(65536)},
		{ID: "no-limits"},
	}

	tests := []struct {
		name      string
		model     string
		want      ModelTokenLimits
		wantFound bool
	}{
		{
			name:      "exact match returns input and output",
			model:     "claude-sonnet-4-6",
			want:      ModelTokenLimits{InputTokenLimit: 200000, OutputTokenLimit: 128000},
			wantFound: true,
		},
		{
			name:      "provider-prefixed model matches stripped ID",
			model:     "anthropic/claude-sonnet-4-6",
			want:      ModelTokenLimits{InputTokenLimit: 200000, OutputTokenLimit: 128000},
			wantFound: true,
		},
		{
			name:      "case-insensitive match falls back to context length",
			model:     "VLLM-LLAMA",
			want:      ModelTokenLimits{InputTokenLimit: 65536},
			wantFound: true,
		},
		{
			name:      "model without limits reports not found",
			model:     "no-limits",
			wantFound: false,
		},
		{
			name:      "unknown model reports not found",
			model:     "unknown",
			wantFound: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, found := FindModelTokenLimits(models, tt.model)
			assert.Equal(t, tt.wantFound, found)
			assert.Equal(t, tt.want, got)
		})
	}
}
