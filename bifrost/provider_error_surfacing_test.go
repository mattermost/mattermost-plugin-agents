// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// TestProviderErrorDetailReachesCaller drives provider errors through Bifrost
// and checks the caller sees the provider's message and code, including when
// Bifrost reports the service's only key as exhausted.
func TestProviderErrorDetailReachesCaller(t *testing.T) {
	const quotaMessage = "You exceeded your current quota, please check your plan and billing details."

	tests := []struct {
		name            string
		useResponsesAPI bool
		handler         http.HandlerFunc
		wantSubstrings  []string
		wantAbsent      []string
	}{
		{
			name:            "Responses API in-band SSE error event on HTTP 200",
			useResponsesAPI: true,
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"in_progress\",\"output\":[]}}\n\n")
				fmt.Fprintf(w, "event: error\ndata: {\"type\":\"error\",\"sequence_number\":1,\"error\":{\"type\":\"insufficient_quota\",\"code\":\"insufficient_quota\",\"message\":%q,\"param\":null}}\n\n", quotaMessage)
			},
			wantSubstrings: []string{quotaMessage, "code=insufficient_quota", "provider=openai"},
		},
		{
			name:            "Responses API in-band SSE error event without a message still reports its type",
			useResponsesAPI: true,
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "event: error\ndata: {\"type\":\"error\",\"sequence_number\":0,\"details\":\"upstream exploded\"}\n\n")
			},
			wantSubstrings: []string{"type=error"},
			wantAbsent:     []string{"upstream exploded"},
		},
		{
			name:            "Chat Completions in-band SSE error object",
			useResponsesAPI: false,
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: {\"error\":{\"message\":%q,\"type\":\"insufficient_quota\",\"param\":null,\"code\":\"insufficient_quota\"}}\n\n", quotaMessage)
			},
			wantSubstrings: []string{quotaMessage, "code=insufficient_quota"},
		},
		{
			name:            "rejected API key keeps the provider's message",
			useResponsesAPI: true,
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, `{"error":{"message":"The API credential for this project was revoked.","type":"invalid_request_error","param":null,"code":"invalid_api_key"}}`)
			},
			wantSubstrings: []string{"The API credential for this project was revoked.", "status=401", "code=invalid_api_key"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(tt.handler)
			defer server.Close()

			// Native OpenAI always uses the Responses API; OpenAI-compatible with
			// the toggle off is how the plugin reaches /v1/chat/completions.
			serviceType := llm.ServiceTypeOpenAICompatible
			if tt.useResponsesAPI {
				serviceType = llm.ServiceTypeOpenAI
			}
			service := llm.ServiceConfig{
				ID:              "svc",
				Type:            serviceType,
				APIKey:          "key",
				APIURL:          server.URL,
				DefaultModel:    "gpt-test",
				UseResponsesAPI: tt.useResponsesAPI,
			}
			bot := llm.BotConfig{ID: "bot-1", ServiceID: service.ID, DisableTools: true}

			llmInstance, err := NewFromServiceConfig(service, bot, nil)
			require.NoError(t, err)
			defer llmInstance.Shutdown()

			_, err = llmInstance.ChatCompletionNoStream(
				context.Background(),
				llm.CompletionRequest{Posts: []llm.Post{{Role: llm.PostRoleUser, Message: "hi"}}},
				llm.WithToolsDisabled(),
			)
			require.Error(t, err)
			for _, want := range tt.wantSubstrings {
				require.Contains(t, err.Error(), want)
			}
			for _, absent := range tt.wantAbsent {
				require.NotContains(t, err.Error(), absent)
			}
		})
	}
}

// TestExhaustedPrimaryKeepsItsOwnErrorAfterFallbackFails checks that when
// every hop fails, the caller sees the primary's own provider error first plus
// only sanitized error classes/codes for failed fallbacks (keeping raw upstream
// fallback messages out of returned errors and spans), while detailed
// key-redacted fallback messages are written to the server-side error logger.
func TestExhaustedPrimaryKeepsItsOwnErrorAfterFallbackFails(t *testing.T) {
	const quotaMessage = "You exceeded your current quota, please check your plan and billing details."
	const fallbackSecret = "sk-fallback-secret-9876543210"

	tests := []struct {
		name              string
		primaryStatus     int
		primaryBody       string
		fallbackStatus    int
		fallbackBody      string
		wantErrSubstrings []string
		wantErrAbsent     []string
		wantLogSubstrings []string
		wantLogAbsent     []string
	}{
		{
			name:           "rate-limited primary keeps its error, sanitizes fallback error in return, logs detail server-side",
			primaryStatus:  http.StatusTooManyRequests,
			primaryBody:    fmt.Sprintf(`{"error":{"message":%q,"type":"insufficient_quota","param":null,"code":"insufficient_quota"}}`, quotaMessage),
			fallbackStatus: http.StatusUnauthorized,
			fallbackBody:   fmt.Sprintf(`{"error":{"message":"The fallback credential %s was revoked.","type":"invalid_request_error","param":null,"code":"invalid_api_key"}}`, fallbackSecret),
			wantErrSubstrings: []string{
				"bifrost error: " + quotaMessage,
				"fallback 1 (",
				"/gpt-fallback): status=401 type=invalid_request_error code=invalid_api_key",
			},
			wantErrAbsent: []string{fallbackSecret, "fallback credential", "upstream_credentials_exhausted"},
			wantLogSubstrings: []string{
				"The fallback credential",
				"status=401",
				"code=invalid_api_key",
			},
			wantLogAbsent: []string{fallbackSecret, "upstream_credentials_exhausted"},
		},
		{
			name:           "rejected primary unwraps its 401, sanitizes fallback 400 in return, logs detail server-side",
			primaryStatus:  http.StatusUnauthorized,
			primaryBody:    `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`,
			fallbackStatus: http.StatusBadRequest,
			fallbackBody:   `{"error":{"message":"Invalid 'tools': array too long.","type":"invalid_request_error"}}`,
			wantErrSubstrings: []string{
				"bifrost error: invalid x-api-key (status=401 type=authentication_error provider=anthropic)",
				"fallback 1 (openai/gpt-fallback): status=400 type=invalid_request_error provider=openai",
			},
			wantErrAbsent: []string{"Invalid 'tools': array too long.", "upstream_credentials_exhausted"},
			wantLogSubstrings: []string{
				"Invalid 'tools': array too long.",
				"status=400",
				"provider=openai",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.primaryStatus)
				fmt.Fprint(w, tt.primaryBody)
			}))
			defer primary.Close()
			fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.fallbackStatus)
				fmt.Fprint(w, tt.fallbackBody)
			}))
			defer fallback.Close()

			primaryType := llm.ServiceTypeOpenAICompatible
			fallbackType := llm.ServiceTypeOpenAICompatible
			if tt.primaryStatus == http.StatusUnauthorized {
				primaryType = llm.ServiceTypeAnthropic
				fallbackType = llm.ServiceTypeOpenAI
			}

			service := llm.ServiceConfig{ID: "svc", Type: primaryType, APIKey: "key", APIURL: primary.URL, DefaultModel: "primary-model", FallbackServiceID: "svc2"}
			fallbackService := llm.ServiceConfig{ID: "svc2", Type: fallbackType, APIKey: fallbackSecret, APIURL: fallback.URL, DefaultModel: "gpt-fallback"}
			bot := llm.BotConfig{ID: "bot-1", ServiceID: service.ID, DisableTools: true}

			var logged []string
			llmInstance, err := NewFromServiceConfig(service, bot, []llm.ServiceConfig{fallbackService}, WithErrorLogger(func(msg string, kv ...any) {
				logged = append(logged, fmt.Sprintf("%s %v", msg, kv))
			}))
			require.NoError(t, err)
			defer llmInstance.Shutdown()

			_, err = llmInstance.ChatCompletionNoStream(
				context.Background(),
				llm.CompletionRequest{Posts: []llm.Post{{Role: llm.PostRoleUser, Message: "hi"}}},
				llm.WithToolsDisabled(),
			)
			require.Error(t, err)
			for _, want := range tt.wantErrSubstrings {
				require.Contains(t, err.Error(), want)
			}
			for _, absent := range tt.wantErrAbsent {
				require.NotContains(t, err.Error(), absent)
			}

			joinedLogs := strings.Join(logged, "\n")
			require.Contains(t, joinedLogs, "Fallback LLM attempt failed")
			for _, want := range tt.wantLogSubstrings {
				require.Contains(t, joinedLogs, want)
			}
			for _, absent := range tt.wantLogAbsent {
				require.NotContains(t, joinedLogs, absent)
			}
		})
	}
}

func TestExhaustedMultiHopFallbackSurfacesAllHopErrorsInOrder(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"type":"error","error":{"type":"authentication_error","message":"primary bad key"}}`)
	}))
	defer primary.Close()
	fb1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"first fallback rejected payload","type":"invalid_request_error"}}`)
	}))
	defer fb1.Close()
	fb2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":{"message":"second fallback model missing","type":"not_found_error"}}`)
	}))
	defer fb2.Close()

	primarySvc := llm.ServiceConfig{ID: "svc-p", Type: llm.ServiceTypeAnthropic, APIKey: "k-p", APIURL: primary.URL, DefaultModel: "claude-opus-5-5", FallbackServiceID: "svc-1"}
	fb1Svc := llm.ServiceConfig{ID: "svc-1", Type: llm.ServiceTypeOpenAI, APIKey: "k-1", APIURL: fb1.URL, DefaultModel: "gpt-first", FallbackServiceID: "svc-2"}
	fb2Svc := llm.ServiceConfig{ID: "svc-2", Type: llm.ServiceTypeOpenAICompatible, APIKey: "k-2", APIURL: fb2.URL, DefaultModel: "local-second"}
	bot := llm.BotConfig{ID: "bot-1", ServiceID: primarySvc.ID, DisableTools: true}

	var logged []string
	llmInstance, err := NewFromServiceConfig(primarySvc, bot, []llm.ServiceConfig{fb1Svc, fb2Svc}, WithErrorLogger(func(msg string, kv ...any) {
		logged = append(logged, fmt.Sprintf("%s %v", msg, kv))
	}))
	require.NoError(t, err)
	defer llmInstance.Shutdown()

	_, err = llmInstance.ChatCompletionNoStream(
		context.Background(),
		llm.CompletionRequest{Posts: []llm.Post{{Role: llm.PostRoleUser, Message: "hi"}}},
		llm.WithToolsDisabled(),
	)
	require.Error(t, err)
	msg := err.Error()
	require.Contains(t, msg, "bifrost error: primary bad key")
	idx1 := strings.Index(msg, "fallback 1 (openai/gpt-first): status=400 type=invalid_request_error provider=openai")
	idx2 := strings.Index(msg, "fallback 2 (openai::svc-2/local-second): status=404 type=not_found_error provider=openai::svc-2")
	require.NotEqual(t, -1, idx1, "msg=%s", msg)
	require.NotEqual(t, -1, idx2, "msg=%s", msg)
	require.Less(t, idx1, idx2, "fallback errors must be ordered by hop index: %s", msg)
	require.NotContains(t, msg, "first fallback rejected payload")
	require.NotContains(t, msg, "second fallback model missing")

	require.Len(t, logged, 2)
	require.Contains(t, logged[0], "first fallback rejected payload")
	require.Contains(t, logged[1], "second fallback model missing")
}
