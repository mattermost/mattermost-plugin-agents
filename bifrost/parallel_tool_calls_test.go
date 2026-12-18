// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// chatTwoToolCallsOneChunkSSE streams two complete parallel tool calls in a
// single chunk, as Mistral and Ollama do.
func chatTwoToolCallsOneChunkSSE(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprint(w, `data: {"id":"x","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"lookup","arguments":"{}"}},{"index":1,"id":"call_b","type":"function","function":{"name":"search","arguments":"{\"q\":\"x\"}"}}]},"finish_reason":null}]}`+"\n\n")
	fmt.Fprint(w, `data: {"id":"x","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`+"\n\n")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// chatTwoToolCallsAcrossChunksSSE streams two parallel tool calls one chunk
// each, with arguments split across chunks, as OpenAI does.
func chatTwoToolCallsAcrossChunksSSE(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprint(w, `data: {"id":"x","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"lookup","arguments":""}}]},"finish_reason":null}]}`+"\n\n")
	fmt.Fprint(w, `data: {"id":"x","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]},"finish_reason":null}]}`+"\n\n")
	fmt.Fprint(w, `data: {"id":"x","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"search","arguments":"{\"q\""}}]},"finish_reason":null}]}`+"\n\n")
	fmt.Fprint(w, `data: {"id":"x","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":":\"x\"}"}}]},"finish_reason":null}]}`+"\n\n")
	fmt.Fprint(w, `data: {"id":"x","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`+"\n\n")
	fmt.Fprint(w, `data: {"id":"x","object":"chat.completion.chunk","model":"m","choices":[],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`+"\n\n")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// responsesTwoToolCallsSSE streams a Responses API turn with two parallel
// function calls.
func responsesTwoToolCallsSSE(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprint(w, "event: response.output_item.added\ndata: "+`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"call_a","name":"lookup","arguments":"","status":"in_progress"}}`+"\n\n")
	fmt.Fprint(w, "event: response.function_call_arguments.delta\ndata: "+`{"type":"response.function_call_arguments.delta","sequence_number":2,"output_index":0,"item_id":"fc_a","delta":"{}"}`+"\n\n")
	fmt.Fprint(w, "event: response.output_item.added\ndata: "+`{"type":"response.output_item.added","sequence_number":3,"output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"call_b","name":"search","arguments":"","status":"in_progress"}}`+"\n\n")
	fmt.Fprint(w, "event: response.function_call_arguments.delta\ndata: "+`{"type":"response.function_call_arguments.delta","sequence_number":4,"output_index":1,"item_id":"fc_b","delta":"{\"q\":\"x\"}"}`+"\n\n")
	fmt.Fprint(w, "event: response.completed\ndata: "+`{"type":"response.completed","sequence_number":5,"response":{"id":"resp_1","object":"response","status":"completed","output":[{"id":"fc_a","type":"function_call","call_id":"call_a","name":"lookup","arguments":"{}","status":"completed"},{"id":"fc_b","type":"function_call","call_id":"call_b","name":"search","arguments":"{\"q\":\"x\"}","status":"completed"}],"usage":{"input_tokens":7,"output_tokens":3,"total_tokens":10}}}`+"\n\n")
}

// anthropicTwoToolCallsSSE streams an Anthropic message with two tool_use
// blocks.
func anthropicTwoToolCallsSSE(w http.ResponseWriter) {
	writeAnthropicSSE(w, []string{
		`{"type":"message_start","message":{"model":"claude-sonnet-4-6","id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":7,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_a","name":"lookup","input":{}}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_b","name":"search","input":{}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"x\"}"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":3}}`,
		`{"type":"message_stop"}`,
	})
}

// geminiTwoToolCallsSSE streams a Gemini candidate with two function calls.
func geminiTwoToolCallsSSE(w http.ResponseWriter) {
	geminiSSE(w, `{"candidates":[{"index":0,"content":{"role":"model","parts":[`+
		`{"functionCall":{"name":"lookup","args":{}}},`+
		`{"functionCall":{"name":"search","args":{"q":"x"}}}`+
		`]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":3,"totalTokenCount":10}}`)
}

// unauthorized fails every request so the chain moves on to its next hop.
func unauthorized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	fmt.Fprint(w, `{"error":{"type":"authentication_error","message":"invalid key"}}`)
}

// parallelToolCallHop is one service in a chain under test and how its fake
// provider answers.
type parallelToolCallHop struct {
	svc     llm.ServiceConfig
	respond func(http.ResponseWriter)
}

// runParallelToolCallChain sends one request through primary and fallbacks,
// each backed by its own fake provider, and returns the streamed tool calls
// and usage.
func runParallelToolCallChain(t *testing.T, hops []parallelToolCallHop, bot llm.BotConfig) ([]llm.ToolCall, *llm.TokenUsage) {
	t.Helper()
	services := make([]llm.ServiceConfig, len(hops))
	for i, hop := range hops {
		respond := hop.respond
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			respond(w)
		}))
		t.Cleanup(server.Close)
		svc := hop.svc
		svc.APIURL = server.URL
		if i+1 < len(hops) {
			svc.FallbackServiceID = hops[i+1].svc.ID
		}
		services[i] = svc
	}
	bot.ServiceID = services[0].ID

	agent, err := NewFromServiceConfig(services[0], bot, services[1:])
	require.NoError(t, err)
	t.Cleanup(agent.Shutdown)

	result, err := agent.ChatCompletion(context.Background(), llm.CompletionRequest{
		Posts:   []llm.Post{{Role: llm.PostRoleUser, Message: "look it up"}},
		Context: &llm.Context{Tools: lookupAndSearchToolStore()},
	})
	require.NoError(t, err)

	var toolCalls []llm.ToolCall
	var usage *llm.TokenUsage
	for _, event := range readStream(t, result) {
		switch event.Type {
		case llm.EventTypeToolCalls:
			toolCalls = event.Value.([]llm.ToolCall)
		case llm.EventTypeUsage:
			u := event.Value.(llm.TokenUsage)
			usage = &u
		}
	}
	return toolCalls, usage
}

func lookupAndSearchToolStore() *llm.ToolStore {
	store := llm.NewToolStore()
	store.AddTools([]llm.Tool{
		{Name: "lookup", Description: "look something up", Schema: map[string]any{"type": "object", "properties": map[string]any{}}},
		{Name: "search", Description: "search", Schema: map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}}},
	})
	return store
}

var (
	ptcCompatChat = llm.ServiceConfig{ID: "compat-chat", Type: llm.ServiceTypeOpenAICompatible, APIKey: "k", DefaultModel: "llama3"}
	ptcMistral    = llm.ServiceConfig{ID: "mistral", Type: llm.ServiceTypeMistral, APIKey: "k", DefaultModel: "mistral-large-latest"}
	ptcOpenAI     = llm.ServiceConfig{ID: "openai", Type: llm.ServiceTypeOpenAI, APIKey: "k", DefaultModel: "gpt-5.2"}
	ptcAnthropic  = llm.ServiceConfig{ID: "anthropic", Type: llm.ServiceTypeAnthropic, APIKey: "k", DefaultModel: "claude-sonnet-4-6"}
	ptcGemini     = llm.ServiceConfig{ID: "gemini", Type: llm.ServiceTypeGemini, APIKey: "k", DefaultModel: "gemini-2.5-flash"}
)

// TestParallelToolCallsReachTheCaller pins that every parallel tool call a
// provider returns reaches the caller, with the round's usage, on every
// request path a service or fallback chain can take.
func TestParallelToolCallsReachTheCaller(t *testing.T) {
	tests := []struct {
		name string
		hops []parallelToolCallHop
	}{
		{
			name: "chat-only OpenAI-compatible, both calls in one chunk",
			hops: []parallelToolCallHop{{svc: ptcCompatChat, respond: chatTwoToolCallsOneChunkSSE}},
		},
		{
			name: "chat-only OpenAI-compatible, calls across chunks",
			hops: []parallelToolCallHop{{svc: ptcCompatChat, respond: chatTwoToolCallsAcrossChunksSSE}},
		},
		{
			name: "Mistral alone",
			hops: []parallelToolCallHop{{svc: ptcMistral, respond: chatTwoToolCallsOneChunkSSE}},
		},
		{
			name: "OpenAI Responses",
			hops: []parallelToolCallHop{{svc: ptcOpenAI, respond: responsesTwoToolCallsSSE}},
		},
		{
			name: "Anthropic alone",
			hops: []parallelToolCallHop{{svc: ptcAnthropic, respond: anthropicTwoToolCallsSSE}},
		},
		{
			name: "Gemini alone",
			hops: []parallelToolCallHop{{svc: ptcGemini, respond: geminiTwoToolCallsSSE}},
		},
		{
			name: "Anthropic failing over to OpenAI",
			hops: []parallelToolCallHop{
				{svc: ptcAnthropic, respond: unauthorized},
				{svc: ptcOpenAI, respond: responsesTwoToolCallsSSE},
			},
		},
		{
			name: "Anthropic failing over to a chat-only OpenAI-compatible server",
			hops: []parallelToolCallHop{
				{svc: ptcAnthropic, respond: unauthorized},
				{svc: ptcCompatChat, respond: chatTwoToolCallsOneChunkSSE},
			},
		},
		{
			name: "Mistral with an OpenAI fallback",
			hops: []parallelToolCallHop{
				{svc: ptcMistral, respond: chatTwoToolCallsOneChunkSSE},
				{svc: ptcOpenAI, respond: responsesTwoToolCallsSSE},
			},
		},
		{
			name: "Anthropic failing over to Mistral, with an OpenAI fallback after it",
			hops: []parallelToolCallHop{
				{svc: ptcAnthropic, respond: unauthorized},
				{svc: ptcMistral, respond: chatTwoToolCallsOneChunkSSE},
				{svc: ptcOpenAI, respond: responsesTwoToolCallsSSE},
			},
		},
		{
			name: "Anthropic failing over to OpenAI, then to a chat-only OpenAI-compatible server",
			hops: []parallelToolCallHop{
				{svc: ptcAnthropic, respond: unauthorized},
				{svc: ptcOpenAI, respond: unauthorized},
				{svc: ptcCompatChat, respond: chatTwoToolCallsOneChunkSSE},
			},
		},
		{
			name: "Anthropic with an OpenAI fallback answering itself",
			hops: []parallelToolCallHop{
				{svc: ptcAnthropic, respond: anthropicTwoToolCallsSSE},
				{svc: ptcOpenAI, respond: responsesTwoToolCallsSSE},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			toolCalls, usage := runParallelToolCallChain(t, tt.hops, llm.BotConfig{ID: "bot"})

			names := make([]string, 0, len(toolCalls))
			for _, call := range toolCalls {
				names = append(names, call.Name)
				assert.NotEmpty(t, call.ID, "tool call %s has no ID", call.Name)
			}
			assert.ElementsMatch(t, []string{"lookup", "search"}, names)
			require.NotNil(t, usage, "a tool-call round must report usage")
			assert.Equal(t, int64(7), usage.InputTokens)
		})
	}
}

// TestAzureChatFallbackReceivesChatCompletions pins that an Azure fallback set
// to Chat Completions is sent chat requests behind a primary that does not use
// the Responses API, for agents with and without provider-native tools.
func TestAzureChatFallbackReceivesChatCompletions(t *testing.T) {
	tests := []struct {
		name        string
		nativeTools []string
	}{
		{name: "agent without native tools"},
		{name: "agent with native web search", nativeTools: []string{llm.NativeToolWebSearch}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var azurePaths []string
			var mu sync.Mutex
			azure := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				azurePaths = append(azurePaths, r.URL.Path)
				mu.Unlock()
				if strings.HasSuffix(r.URL.Path, "/responses") {
					responsesSSE(w, "ok")
					return
				}
				chatCompletionSSE(w, "ok")
			}))
			t.Cleanup(azure.Close)
			anthropic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				unauthorized(w)
			}))
			t.Cleanup(anthropic.Close)

			primary := ptcAnthropic
			primary.APIURL = anthropic.URL
			primary.FallbackServiceID = "azure-chat"
			azureChat := llm.ServiceConfig{ID: "azure-chat", Type: llm.ServiceTypeAzure, APIKey: "k", APIURL: azure.URL, DefaultModel: "my-deployment"}

			agent, err := NewFromServiceConfig(primary, llm.BotConfig{ID: "bot", ServiceID: primary.ID, EnabledNativeTools: tt.nativeTools}, []llm.ServiceConfig{azureChat})
			require.NoError(t, err)
			t.Cleanup(agent.Shutdown)

			out, err := agent.ChatCompletionNoStream(context.Background(), llm.CompletionRequest{
				Posts: []llm.Post{{Role: llm.PostRoleUser, Message: "hi"}},
			})
			require.NoError(t, err)
			assert.Equal(t, "ok", out)

			mu.Lock()
			defer mu.Unlock()
			require.Len(t, azurePaths, 1)
			assert.True(t, strings.HasSuffix(azurePaths[0], "/chat/completions"), "Azure chat fallback got %s", azurePaths[0])
		})
	}
}
