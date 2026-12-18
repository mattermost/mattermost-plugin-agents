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
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

func TestParseProviderToolIndex(t *testing.T) {
	tests := []struct {
		name             string
		message          string
		wantIndex        int
		wantFunctionOnly bool
		wantOK           bool
	}{
		{
			name:      "Anthropic tools.N error",
			message:   "tools.146.custom.input_schema.properties: Property keys should match pattern '^[a-zA-Z0-9_.-]{1,64}$'",
			wantIndex: 146,
			wantOK:    true,
		},
		{
			name:      "Bedrock Claude tools.N error",
			message:   "ValidationException: The model returned the following errors: tools.14.custom.input_schema.properties: invalid",
			wantIndex: 14,
			wantOK:    true,
		},
		{
			name:      "OpenAI tools[N] error",
			message:   "Invalid schema for function: 'tools[3].function.parameters' is invalid",
			wantIndex: 3,
			wantOK:    true,
		},
		{
			name:             "Gemini function_declarations[N] takes precedence over outer tools[0]",
			message:          `Invalid JSON payload received. Unknown name "additionalProperties" at 'tools[0].function_declarations[5].parameters': Cannot find field.`,
			wantIndex:        5,
			wantFunctionOnly: true,
			wantOK:           true,
		},
		{
			name:    "non-tool provider error",
			message: "You exceeded your current quota, please check your plan and billing details.",
			wantOK:  false,
		},
		{
			name:    "non-numeric tools segment",
			message: "tools.custom.input_schema: bad schema",
			wantOK:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			idx, functionOnly, ok := parseProviderToolIndex(tt.message)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantIndex, idx)
			assert.Equal(t, tt.wantFunctionOnly, functionOnly)
		})
	}
}

type diagnosticLogEntry struct {
	msg string
	kv  map[string]any
}

type diagnosticLogRecorder struct {
	mu      sync.Mutex
	entries []diagnosticLogEntry
}

func (r *diagnosticLogRecorder) log(msg string, keyValuePairs ...any) {
	kv := make(map[string]any, len(keyValuePairs)/2)
	for i := 0; i+1 < len(keyValuePairs); i += 2 {
		if k, ok := keyValuePairs[i].(string); ok {
			kv[k] = keyValuePairs[i+1]
		}
	}
	r.mu.Lock()
	r.entries = append(r.entries, diagnosticLogEntry{msg: msg, kv: kv})
	r.mu.Unlock()
}

func (r *diagnosticLogRecorder) snapshot() []diagnosticLogEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]diagnosticLogEntry(nil), r.entries...)
}

func TestProviderToolRejectionDiagnostics(t *testing.T) {
	// ToolStore.GetTools sorts tools alphabetically by Name, so the deterministic
	// function tool order is: alpha_tool, atlassian__listJiraAlignItems, zeta_tool.
	makeToolStore := func() *llm.ToolStore {
		store := llm.NewToolStore()
		store.AddTools([]llm.Tool{
			{Name: "zeta_tool", Description: "Zeta", Schema: map[string]any{"type": "object"}},
			{Name: "atlassian__listJiraAlignItems", Description: "List Jira Align items", Schema: map[string]any{"type": "object"}},
			{Name: "alpha_tool", Description: "Alpha", Schema: map[string]any{"type": "object"}},
		})
		return store
	}

	tests := []struct {
		name               string
		serviceType        string
		model              string
		useResponsesAPI    bool
		enabledNativeTools []string
		primaryHandler     http.HandlerFunc
		fallbackService    *llm.ServiceConfig
		fallbackHandler    http.HandlerFunc
		wantProvider       string
		wantToolIndex      int
		wantToolName       string
		wantToolCount      int
		assertWireTool     bool
	}{
		{
			name:            "Chat Completions tools[N] resolves exact tool after convertTools",
			serviceType:     llm.ServiceTypeOpenAICompatible,
			model:           "gpt-test",
			useResponsesAPI: false,
			primaryHandler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"message":"Invalid 'tools[1].function.parameters': invalid property key","type":"invalid_request_error"}}`)
			},
			wantProvider:   "openai",
			wantToolIndex:  1,
			wantToolName:   "atlassian__listJiraAlignItems",
			wantToolCount:  3,
			assertWireTool: true,
		},
		{
			name:               "Anthropic Responses API accounts for prepended native web_search tool",
			serviceType:        llm.ServiceTypeAnthropic,
			model:              "claude-sonnet-4-5",
			useResponsesAPI:    true,
			enabledNativeTools: []string{llm.NativeToolWebSearch},
			primaryHandler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				// Index 0 is web_search; index 1 is alpha_tool; index 2 is atlassian__listJiraAlignItems.
				fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"tools.2.custom.input_schema.properties: Property keys should match pattern '^[a-zA-Z0-9_.-]{1,64}$'"}}`)
			},
			wantProvider:   "anthropic",
			wantToolIndex:  2,
			wantToolName:   "atlassian__listJiraAlignItems",
			wantToolCount:  4,
			assertWireTool: true,
		},
		{
			name:               "Anthropic Responses API with web_search and code_interpreter matches wire array when Bifrost drops code_interpreter on 4.6+",
			serviceType:        llm.ServiceTypeAnthropic,
			model:              "claude-sonnet-4-6",
			useResponsesAPI:    true,
			enabledNativeTools: []string{llm.NativeToolWebSearch, llm.NativeToolCodeInterpreter},
			primaryHandler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				// On 4.6+ models, web_search_20260209 auto-injects code_execution so Bifrost drops explicit code_interpreter; index 2 is atlassian__listJiraAlignItems.
				fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"tools.2.custom.input_schema.properties: Property keys should match pattern '^[a-zA-Z0-9_.-]{1,64}$'"}}`)
			},
			wantProvider:   "anthropic",
			wantToolIndex:  2,
			wantToolName:   "atlassian__listJiraAlignItems",
			wantToolCount:  4,
			assertWireTool: true,
		},
		{
			name:               "Anthropic Responses API with web_search and code_interpreter matches wire array when Bifrost keeps code_execution on 4.5",
			serviceType:        llm.ServiceTypeAnthropic,
			model:              "claude-sonnet-4-5",
			useResponsesAPI:    true,
			enabledNativeTools: []string{llm.NativeToolWebSearch, llm.NativeToolCodeInterpreter},
			primaryHandler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				// On 4.5 models, web_search_20250305 does not auto-inject code_execution so Bifrost sends both native tools; index 3 is atlassian__listJiraAlignItems.
				fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"tools.3.custom.input_schema.properties: Property keys should match pattern '^[a-zA-Z0-9_.-]{1,64}$'"}}`)
			},
			wantProvider:   "anthropic",
			wantToolIndex:  3,
			wantToolName:   "atlassian__listJiraAlignItems",
			wantToolCount:  5,
			assertWireTool: true,
		},
		{
			name:               "Gemini function_declarations[N] indexes function tools only, ignoring native googleSearch",
			serviceType:        llm.ServiceTypeGemini,
			model:              "gemini-3-pro",
			useResponsesAPI:    true,
			enabledNativeTools: []string{llm.NativeToolWebSearch},
			primaryHandler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"code":400,"message":"Invalid JSON payload received. Unknown name \"bad\" at 'tools[0].function_declarations[1].parameters': Cannot find field.","status":"INVALID_ARGUMENT"}}`)
			},
			wantProvider:  "gemini",
			wantToolIndex: 1,
			wantToolName:  "atlassian__listJiraAlignItems",
			wantToolCount: 3,
		},
		{
			name:               "Fallback hop rejection maps index against the fallback hop's sent tool array",
			serviceType:        llm.ServiceTypeOpenAI,
			model:              "gpt-test",
			useResponsesAPI:    true,
			enabledNativeTools: []string{llm.NativeToolWebSearch},
			primaryHandler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprint(w, `{"error":{"message":"service temporarily unavailable","type":"server_error"}}`)
			},
			fallbackService: &llm.ServiceConfig{
				ID:           "svc-anthropic-fallback",
				Type:         llm.ServiceTypeAnthropic,
				APIKey:       "fallback-key",
				DefaultModel: "claude-sonnet-4-5",
			},
			fallbackHandler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"tools.2.custom.input_schema.properties: Property keys should match pattern '^[a-zA-Z0-9_.-]{1,64}$'"}}`)
			},
			wantProvider:   "anthropic",
			wantToolIndex:  2,
			wantToolName:   "atlassian__listJiraAlignItems",
			wantToolCount:  4,
			assertWireTool: true,
		},
		{
			name:            "Out-of-range tool index logs safely without panicking",
			serviceType:     llm.ServiceTypeAnthropic,
			model:           "claude-sonnet-4-5",
			useResponsesAPI: true,
			primaryHandler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"tools.99.custom.input_schema.properties: invalid"}}`)
			},
			wantProvider:  "anthropic",
			wantToolIndex: 99,
			wantToolName:  "<out_of_range>",
			wantToolCount: 3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			previousTP := otel.GetTracerProvider()
			exporter := tracetest.NewInMemoryExporter()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
			otel.SetTracerProvider(tp)
			t.Cleanup(func() {
				_ = tp.Shutdown(context.Background())
				otel.SetTracerProvider(previousTP)
			})

			var (
				wireMu          sync.Mutex
				capturedReqBody []byte
			)
			captureBody := func(next http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost && !strings.HasSuffix(r.URL.Path, "/models") {
						body, _ := io.ReadAll(r.Body)
						wireMu.Lock()
						capturedReqBody = body
						wireMu.Unlock()
					}
					next(w, r)
				}
			}

			primaryServer := httptest.NewServer(captureBody(tt.primaryHandler))
			t.Cleanup(primaryServer.Close)

			service := llm.ServiceConfig{
				ID:              "svc-primary",
				Type:            tt.serviceType,
				APIKey:          "primary-key",
				APIURL:          primaryServer.URL,
				DefaultModel:    tt.model,
				UseResponsesAPI: tt.useResponsesAPI,
			}

			var fallbacks []llm.ServiceConfig
			if tt.fallbackService != nil {
				fbServer := httptest.NewServer(captureBody(tt.fallbackHandler))
				t.Cleanup(fbServer.Close)
				fb := *tt.fallbackService
				fb.APIURL = fbServer.URL
				service.FallbackServiceID = fb.ID
				fallbacks = append(fallbacks, fb)
			}

			recorder := &diagnosticLogRecorder{}
			sc, err := NewServiceClient(service, fallbacks, WithErrorLogger(recorder.log))
			require.NoError(t, err)
			t.Cleanup(sc.Shutdown)

			botCfg := llm.BotConfig{
				ID:                 "bot-1",
				ServiceID:          service.ID,
				EnabledNativeTools: tt.enabledNativeTools,
			}
			agentLLM, err := sc.ForAgent(botCfg)
			require.NoError(t, err)

			req := llm.CompletionRequest{
				Posts: []llm.Post{{Role: llm.PostRoleUser, Message: "hello"}},
				Context: &llm.Context{
					Tools: makeToolStore(),
				},
			}

			_, err = agentLLM.ChatCompletionNoStream(context.Background(), req)
			require.Error(t, err)

			// Verify our resolved tool matches the actual wire payload received by the provider.
			if tt.assertWireTool {
				wireMu.Lock()
				raw := capturedReqBody
				wireMu.Unlock()
				var payload struct {
					Tools []struct {
						Name     string `json:"name"`
						Function *struct {
							Name string `json:"name"`
						} `json:"function"`
					} `json:"tools"`
				}
				require.NoError(t, json.Unmarshal(raw, &payload))
				require.Len(t, payload.Tools, tt.wantToolCount)
				wireName := payload.Tools[tt.wantToolIndex].Name
				if wireName == "" && payload.Tools[tt.wantToolIndex].Function != nil {
					wireName = payload.Tools[tt.wantToolIndex].Function.Name
				}
				assert.Equal(t, tt.wantToolName, wireName)
			}

			// The error returned from Bifrost and recorded on OTel spans must never carry the resolved tool name.
			assert.NotContains(t, err.Error(), tt.wantToolName)
			for _, sp := range exporter.GetSpans() {
				assert.NotContains(t, sp.Status.Description, tt.wantToolName)
				for _, ev := range sp.Events {
					for _, attr := range ev.Attributes {
						assert.NotContains(t, attr.Value.String(), tt.wantToolName)
					}
				}
			}

			// Server-side log line receives the resolved tool diagnostics.
			entries := recorder.snapshot()
			require.NotEmpty(t, entries, "expected server-side diagnostic log for rejected tool")
			var matched *diagnosticLogEntry
			for i := range entries {
				if entries[i].msg == "Provider rejected tool definition" {
					matched = &entries[i]
					break
				}
			}
			require.NotNil(t, matched)
			assert.Equal(t, tt.wantProvider, matched.kv["provider"])
			assert.Equal(t, tt.wantToolIndex, matched.kv["tool_index"])
			assert.Equal(t, tt.wantToolName, matched.kv["tool_name"])
			assert.Equal(t, tt.wantToolCount, matched.kv["tool_count"])
		})
	}
}

func TestCountTokensToolRejectionDiagnostics(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"tools.1.custom.input_schema.properties: Property keys should match pattern '^[a-zA-Z0-9_.-]{1,64}$'"}}`)
	}))
	t.Cleanup(server.Close)

	recorder := &diagnosticLogRecorder{}
	sc, err := NewServiceClient(llm.ServiceConfig{
		ID:           "svc-anthropic",
		Type:         llm.ServiceTypeAnthropic,
		APIKey:       "test-key",
		APIURL:       server.URL,
		DefaultModel: "claude-sonnet-4-5",
	}, nil, WithErrorLogger(recorder.log))
	require.NoError(t, err)
	t.Cleanup(sc.Shutdown)

	agentLLM, err := sc.ForAgent(llm.BotConfig{
		ID:                 "bot-1",
		ServiceID:          "svc-anthropic",
		EnabledNativeTools: []string{llm.NativeToolWebSearch},
	})
	require.NoError(t, err)

	store := llm.NewToolStore()
	store.AddTools([]llm.Tool{
		{Name: "alpha_tool", Description: "Alpha", Schema: map[string]any{"type": "object"}},
		{Name: "atlassian__listJiraAlignItems", Description: "List Jira Align items", Schema: map[string]any{"type": "object"}},
	})

	_, err = agentLLM.CountTokens(context.Background(), llm.CompletionRequest{
		Posts:   []llm.Post{{Role: llm.PostRoleUser, Message: "hello"}},
		Context: &llm.Context{Tools: store},
	})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "atlassian__listJiraAlignItems")

	entries := recorder.snapshot()
	var matched *diagnosticLogEntry
	for i := range entries {
		if entries[i].msg == "Provider rejected tool definition" {
			matched = &entries[i]
			break
		}
	}
	require.NotNil(t, matched)
	assert.Equal(t, "anthropic", matched.kv["provider"])
	assert.Equal(t, 1, matched.kv["tool_index"])
	assert.Equal(t, "atlassian__listJiraAlignItems", matched.kv["tool_name"])
	assert.Equal(t, 2, matched.kv["tool_count"])
}
