// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm/llmtest"
)

// adjacentSameRoleMessages returns the index of each message in a chat-style
// body ("messages" array) that repeats the previous message's role. Tool
// results are exempt: OpenAI sends one tool message per result, and Anthropic
// carries them in a user message of tool_result blocks.
func adjacentSameRoleMessages(body map[string]any) []int {
	messages, _ := body["messages"].([]any)
	var repeats []int
	prevRole := ""
	for i, raw := range messages {
		msg, _ := raw.(map[string]any)
		role, _ := msg["role"].(string)
		if blocks, ok := msg["content"].([]any); ok && len(blocks) > 0 {
			onlyToolResults := true
			for _, rawBlock := range blocks {
				block, _ := rawBlock.(map[string]any)
				onlyToolResults = onlyToolResults && block["type"] == "tool_result"
			}
			if onlyToolResults {
				role = "tool"
			}
		}
		if role != "tool" && role == prevRole {
			repeats = append(repeats, i)
		}
		prevRole = role
	}
	return repeats
}

// anthropicToolVersion matches the date suffix of an Anthropic server tool
// type, such as web_search_20260209.
var anthropicToolVersion = regexp.MustCompile(`_\d{8}$`)

// nativeToolsOnWire returns the provider-executed tools of a captured request:
// the tool types of an OpenAI or Anthropic request, without Anthropic's
// version suffix, and the tool keys of a Gemini request. Function tools are
// left out.
func nativeToolsOnWire(body map[string]any) []string {
	tools, _ := body["tools"].([]any)
	var native []string
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		if toolType, ok := tool["type"].(string); ok {
			if toolType != "function" && toolType != "custom" {
				native = append(native, anthropicToolVersion.ReplaceAllString(toolType, ""))
			}
			continue
		}
		if _, isAnthropicFunction := tool["input_schema"]; isAnthropicFunction {
			continue
		}
		for key := range tool {
			if key != "functionDeclarations" {
				native = append(native, key)
			}
		}
	}
	return native
}

// TestMessageShapingIsBuiltPerFallbackHop drives real failovers through
// Bifrost and checks the message body every tried hop receives. Bifrost
// replays the primary's built body to each fallback, so each fallback's body
// is rebuilt for its own provider: a hop gets the strict message rules, image
// limit and prompt caching of its own provider, never those of another hop in
// the chain.
func TestMessageShapingIsBuiltPerFallbackHop(t *testing.T) {
	failingHop := func(serviceType, model string) captureHop {
		return captureHop{svc: llm.ServiceConfig{Type: serviceType, DefaultModel: model}}
	}
	openAI := failingHop(llm.ServiceTypeOpenAI, "gpt-4o")
	openAICompatible := failingHop(llm.ServiceTypeOpenAICompatible, "gpt-4o")
	anthropicHop := failingHop(llm.ServiceTypeAnthropic, "claude-sonnet-4-6")
	gemini := failingHop(llm.ServiceTypeGemini, "gemini-2.5-flash")
	mistral := failingHop(llm.ServiceTypeMistral, "mistral-large-latest")
	azureClaude := failingHop(llm.ServiceTypeAzure, "claude-sonnet-4-6")
	local := localHop
	localResponses := captureHop{
		svc:     llm.ServiceConfig{Type: llm.ServiceTypeOpenAICompatible, DefaultModel: "gpt-oss", UseResponsesAPI: true},
		succeed: true,
	}
	webSearch := []string{llm.NativeToolWebSearch}
	allNativeTools := []string{llm.NativeToolWebSearch, llm.NativeToolWebFetch, llm.NativeToolCodeInterpreter}

	oversized := encodeTestImage(t, "image/png", anthropicMaxImageDimension+1000, 1)
	oversizedBase64 := base64.StdEncoding.EncodeToString(oversized)
	mislabeled := encodeTestImage(t, "image/png", 4, 4)
	const unsignedReasoning = "partial thinking captured before the stream failed"

	posts := []llm.Post{
		{Role: llm.PostRoleSystem, Message: "You are helpful."},
		{Role: llm.PostRoleSystem, Message: " \n"},
		{Role: llm.PostRoleUser, Message: "look at these", Files: []llm.File{
			{MimeType: "image/png", Data: oversized},
			{MimeType: "image/jpeg", Data: mislabeled},
		}},
		{Role: llm.PostRoleBot, Message: "Let me check.", Reasoning: unsignedReasoning},
		{Role: llm.PostRoleBot, Message: "  ", ToolUse: []llm.ToolCall{
			{ID: "call_empty", Name: "search", Arguments: json.RawMessage(`{"q":"x"}`), Result: " \n"},
			{ID: "call_missing", Name: "lookup", Arguments: json.RawMessage(`{}`)},
			{ID: "orphan", Result: "stray result for a tool_use that lives elsewhere"},
		}},
		{Role: llm.PostRoleBot, Message: "Here is what I found.", AssistantSegments: []llm.TurnSegment{
			{Kind: llm.TurnSegmentText, Text: " "},
			{Kind: llm.TurnSegmentText, Text: "Here is what I found."},
		}},
		{Role: llm.PostRoleBot},
		{Role: llm.PostRoleUser, Message: " \t"},
		{Role: llm.PostRoleUser, Message: "thanks"},
		{Role: llm.PostRoleUser, Message: "one more question"},
	}

	tests := []struct {
		name        string
		hops        []captureHop
		nativeTools []string
		// allowed restricts the fallbacks to these hop indexes; nil leaves the
		// chain unrestricted.
		allowed []int
		// wantReached is how many hops, in order, receive the request.
		wantReached int
		chatPath    bool
		// wantNativeTools is, per reached hop, the native tools its body
		// carries; nil skips the check.
		wantNativeTools [][]string
	}{
		{
			name:        "OpenAI Responses primary with an Anthropic fallback (#1042)",
			hops:        []captureHop{openAI, anthropicHop, local},
			wantReached: 3,
		},
		{
			name:        "OpenAI-compatible chat primary with an Anthropic fallback",
			hops:        []captureHop{openAICompatible, anthropicHop, local},
			wantReached: 3, chatPath: true,
		},
		{
			name:        "Gemini chat primary with an Anthropic fallback",
			hops:        []captureHop{gemini, anthropicHop, local},
			wantReached: 3, chatPath: true,
		},
		{
			name:        "Gemini Responses primary with an Anthropic fallback",
			hops:        []captureHop{gemini, anthropicHop, local},
			wantReached: 3, nativeTools: webSearch,
		},
		{
			name:        "Anthropic chat primary with a chat-only OpenAI-compatible fallback",
			hops:        []captureHop{anthropicHop, openAICompatible, local},
			wantReached: 3, chatPath: true,
		},
		{
			name:        "Anthropic primary with an OpenAI fallback routes through Responses",
			hops:        []captureHop{anthropicHop, openAI, localResponses},
			wantReached: 3,
		},
		{
			name:        "Anthropic primary with OpenAI and a chat-only fallback stays on chat",
			hops:        []captureHop{anthropicHop, openAI, local},
			wantReached: 3, chatPath: true,
		},
		{
			name:        "Anthropic Responses primary with an OpenAI fallback",
			hops:        []captureHop{anthropicHop, openAI, local},
			wantReached: 3, nativeTools: webSearch,
		},
		{
			name:        "OpenAI-compatible chat primary with a Claude-on-Azure fallback",
			hops:        []captureHop{openAICompatible, azureClaude, local},
			wantReached: 3, chatPath: true,
		},
		{
			name:        "OpenAI Responses primary with a Claude-on-Azure fallback",
			hops:        []captureHop{openAI, azureClaude, local},
			wantReached: 3,
		},
		{
			// Anthropic adds code_execution itself when web search or fetch
			// is present, so Bifrost leaves it out of the request.
			name:        "Anthropic primary's native tools reach each fallback only as that hop supports them",
			hops:        []captureHop{anthropicHop, openAI, gemini, openAICompatible, mistral, local},
			nativeTools: allNativeTools,
			wantReached: 6,
			wantNativeTools: [][]string{
				{"web_search", "web_fetch"},
				{"web_search", "code_interpreter"},
				{"googleSearch", "codeExecution"},
				{}, {}, {},
			},
		},
		{
			name:        "OpenAI primary's native tools reach each fallback only as that hop supports them",
			hops:        []captureHop{openAI, anthropicHop, gemini, azureClaude, local},
			nativeTools: allNativeTools,
			wantReached: 5,
			wantNativeTools: [][]string{
				{"web_search", "code_interpreter"},
				{"web_search"},
				{"googleSearch", "codeExecution"},
				{"web_search"},
				{},
			},
		},
		{
			name:        "hops behind the serving hop are not tried",
			hops:        []captureHop{openAICompatible, local, anthropicHop},
			wantReached: 2, chatPath: true,
		},
		{
			name:        "Anthropic hop trimmed by access is not tried on the chat path",
			hops:        []captureHop{openAICompatible, local, anthropicHop},
			allowed:     []int{1},
			wantReached: 2, chatPath: true,
		},
		{
			name:        "Anthropic hop trimmed by access is not tried on the Responses path",
			hops:        []captureHop{openAI, local, anthropicHop},
			allowed:     []int{1},
			wantReached: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bot := llm.BotConfig{EnabledNativeTools: tt.nativeTools}
			request := llm.CompletionRequest{Posts: posts}
			if tt.allowed != nil {
				request.RestrictFallbacks = true
				for _, i := range tt.allowed {
					request.AllowedFallbackServiceIDs = append(request.AllowedFallbackServiceIDs, hopServiceID(i))
				}
			}

			llmInstance, bodies := captureFailover(t, tt.hops, bot, request)
			require.Equal(t, !tt.chatPath, llmInstance.shouldUseResponsesAPI(llmInstance.GetDefaultConfig()), "row must exercise the intended API path")

			for i, h := range tt.hops {
				label := fmt.Sprintf("hop %d (%s)", i, h.svc.Type)
				parsed := bodies[i]
				reached := parsed != nil
				if i >= tt.wantReached {
					assert.False(t, reached, "%s must not be tried", label)
					continue
				}
				require.True(t, reached, "%s must be tried", label)
				raw, err := json.Marshal(parsed)
				require.NoError(t, err)
				body := string(raw)

				// An Anthropic hop, including Claude on Azure, follows
				// Anthropic's message rules; no other hop in these chains does.
				messagesAPI := h.svc.Type == llm.ServiceTypeAnthropic || strings.HasPrefix(h.svc.DefaultModel, "claude")
				assert.Equal(t, messagesAPI, strings.Contains(body, "Image omitted"), "%s oversized image placeholder", label)
				assert.Equal(t, !messagesAPI, strings.Contains(body, oversizedBase64), "%s oversized image bytes", label)
				assert.NotContains(t, body, "image/jpeg", "%s must label the PNG with its sniffed type (#1100)", label)
				assert.Contains(t, body, base64.StdEncoding.EncodeToString(mislabeled), "%s must still send the mislabeled image", label)
				assert.Contains(t, body, emptyToolResultPlaceholder, "%s blank tool results get the placeholder (#995)", label)
				assert.NotContains(t, body, "stray result", "%s nameless orphan results are dropped", label)
				if messagesAPI {
					assert.NotContains(t, body, unsignedReasoning, "%s must not receive unsigned reasoning", label)
					if _, isChat := parsed["messages"]; isChat && tt.chatPath {
						assert.Empty(t, adjacentSameRoleMessages(parsed), "%s must not repeat a role: %s", label, body)
					}
					assert.Empty(t, llmtest.AnthropicRequestViolations(raw), "%s would be rejected by Anthropic: %s", label, body)
				}
				assert.Equal(t, h.svc.Type == llm.ServiceTypeAnthropic, strings.Contains(body, "cache_control"), "%s prompt caching marker", label)
				if tt.wantNativeTools != nil {
					assert.ElementsMatch(t, tt.wantNativeTools[i], nativeToolsOnWire(parsed), "%s native tools", label)
				}
			}
		})
	}
}

// TestFileReadersAreSentToEveryFallbackHop checks that an image delivered
// through a one-shot Reader reaches every hop. Each fallback rebuilds its own
// messages, so the file must be read once, before the first hop is built.
func TestFileReadersAreSentToEveryFallbackHop(t *testing.T) {
	tests := []struct {
		name string
		hops []captureHop
	}{
		{
			name: "chat path",
			hops: []captureHop{
				{svc: llm.ServiceConfig{Type: llm.ServiceTypeOpenAICompatible, DefaultModel: "gpt-4o"}},
				{svc: llm.ServiceConfig{Type: llm.ServiceTypeAnthropic, DefaultModel: "claude-sonnet-4-6"}},
				localHop,
			},
		},
		{
			name: "Responses path",
			hops: []captureHop{
				{svc: llm.ServiceConfig{Type: llm.ServiceTypeOpenAI, DefaultModel: "gpt-4o"}},
				{svc: llm.ServiceConfig{Type: llm.ServiceTypeAnthropic, DefaultModel: "claude-sonnet-4-6"}},
				localHop,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			imageData := encodeTestImage(t, "image/png", 4, 4)
			posts := []llm.Post{{
				Role:    llm.PostRoleUser,
				Message: "what is this",
				Files:   []llm.File{{MimeType: "image/png", Reader: bytes.NewReader(imageData)}},
			}}

			_, bodies := captureFailover(t, tt.hops, llm.BotConfig{}, llm.CompletionRequest{Posts: posts})

			for i, parsed := range bodies {
				require.NotNil(t, parsed, "hop %d must be tried", i)
				raw, err := json.Marshal(parsed)
				require.NoError(t, err)
				assert.Contains(t, string(raw), base64.StdEncoding.EncodeToString(imageData), "hop %d must receive the image", i)
				assert.NotContains(t, string(raw), "Error reading image data", "hop %d", i)
			}
			assert.Nil(t, posts[0].Files[0].Data, "the caller's request must not be modified")
		})
	}
}

// TestCountTokensFallbackIsBuiltForItsOwnHop drives a real count-tokens
// failover through Bifrost. The fallback must get messages shaped for its own
// provider, not the primary's, and the image must survive being read once from
// a one-shot Reader.
func TestCountTokensFallbackIsBuiltForItsOwnHop(t *testing.T) {
	oversized := encodeTestImage(t, "image/png", anthropicMaxImageDimension+1000, 1)
	oversizedBase64 := base64.StdEncoding.EncodeToString(oversized)
	request := llm.CompletionRequest{Posts: []llm.Post{
		{Role: llm.PostRoleUser, Message: "look at this", Files: []llm.File{
			{MimeType: "image/png", Reader: bytes.NewReader(oversized)},
		}},
	}}

	hops := []captureHop{
		{svc: llm.ServiceConfig{Type: llm.ServiceTypeOpenAI, DefaultModel: "gpt-4o"}},
		{svc: llm.ServiceConfig{Type: llm.ServiceTypeAnthropic, DefaultModel: "claude-sonnet-4-6"}},
	}
	llmInstance, captures := newCaptureChain(t, hops, llm.BotConfig{})

	_, err := llmInstance.CountTokens(context.Background(), request)
	require.Error(t, err, "both capture servers reject the request")

	bodies := loadCaptures(captures)
	require.NotNil(t, bodies[0], "primary must have been called")
	require.NotNil(t, bodies[1], "fallback must have been called")
	primary, err := json.Marshal(bodies[0])
	require.NoError(t, err)
	fallback, err := json.Marshal(bodies[1])
	require.NoError(t, err)

	assert.Equal(t, "claude-sonnet-4-6", bodies[1]["model"])
	assert.Contains(t, bodies[1], "messages", "the fallback must be sent an Anthropic count_tokens body")
	assert.Contains(t, string(primary), oversizedBase64, "the OpenAI hop accepts the image")
	assert.Contains(t, string(fallback), "Image omitted", "the Anthropic hop gets its own image limit")
	assert.NotContains(t, string(fallback), oversizedBase64)
}

func unescapedJSON(t *testing.T, v any) string {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	require.NoError(t, enc.Encode(v))
	return buf.String()
}

// TestMidConversationSystemShapingPerFallbackHop verifies that a mid-conversation
// system post is sent natively on hops whose upstream supports it (OpenAI,
// Anthropic Opus 4.8+) and inlined as <system-reminder> into the preceding user
// message on hops where native mid-conversation system roles are unsafe
// (OpenAI-compatible, North, Mistral, Cohere), including across mixed failover
// chains.
func TestMidConversationSystemShapingPerFallbackHop(t *testing.T) {
	const activityNote = "<thread_activity>\nYour reply to @alice is paused waiting for approval.\n</thread_activity>"

	posts := []llm.Post{
		{Role: llm.PostRoleSystem, Message: "You are a helpful agent."},
		{Role: llm.PostRoleUser, Message: "Can you check the ticket?"},
		{Role: llm.PostRoleSystem, Message: activityNote},
	}

	t.Run("chat failover chain mixing non-native and native hops", func(t *testing.T) {
		hops := []captureHop{
			{svc: llm.ServiceConfig{Type: llm.ServiceTypeOpenAICompatible, DefaultModel: "llama-3.3"}},
			{svc: llm.ServiceConfig{Type: llm.ServiceTypeAnthropic, DefaultModel: "claude-opus-4-8"}},
			{svc: llm.ServiceConfig{Type: llm.ServiceTypeMistral, DefaultModel: "mistral-large-latest"}},
			{svc: llm.ServiceConfig{Type: llm.ServiceTypeCohere, DefaultModel: "command-r-plus"}},
			localHop,
		}

		_, bodies := captureFailover(t, hops, llm.BotConfig{}, llm.CompletionRequest{Posts: posts})
		for i, h := range hops {
			require.NotNil(t, bodies[i], "hop %d (%s) must be tried", i, h.svc.Type)
		}

		// OpenAI-compatible, Mistral, and Cohere must inline into the preceding user message.
		for _, idx := range []int{0, 2, 3, 4} {
			parsed := bodies[idx]
			label := hops[idx].svc.Type
			assert.Empty(t, adjacentSameRoleMessages(parsed), "%s must not repeat user role", label)

			msgs, _ := parsed["messages"].([]any)
			require.Len(t, msgs, 2, "%s must have only leading system + merged user message: %v", label, parsed)
			sysMsg, _ := msgs[0].(map[string]any)
			userMsg, _ := msgs[1].(map[string]any)
			assert.Equal(t, "system", sysMsg["role"], label)
			assert.Equal(t, "user", userMsg["role"], label)
			userText := unescapedJSON(t, userMsg["content"])
			assert.Contains(t, userText, "Can you check the ticket?", label)
			assert.Contains(t, userText, "<system-reminder>", label)
			assert.Contains(t, userText, "<thread_activity>", label)
		}

		// Anthropic Opus 4.8 receives a native mid-conversation role:"system" message.
		anthBody, err := json.Marshal(bodies[1])
		require.NoError(t, err)
		assert.Empty(t, llmtest.AnthropicRequestViolations(anthBody), "Anthropic hop must be valid: %s", anthBody)
		anthMsgs, _ := bodies[1]["messages"].([]any)
		require.Len(t, anthMsgs, 2, "Anthropic Opus 4.8 must have [user, system]: %s", anthBody)
		secondMsg, _ := anthMsgs[1].(map[string]any)
		assert.Equal(t, "system", secondMsg["role"], "Anthropic Opus 4.8 must keep native mid-conversation system role")
		secondText := unescapedJSON(t, secondMsg["content"])
		assert.Contains(t, secondText, "<thread_activity>")
		assert.NotContains(t, secondText, "<system-reminder>")
	})

	t.Run("responses failover chain mixing native OpenAI, North, and Anthropic Opus", func(t *testing.T) {
		hops := []captureHop{
			{svc: llm.ServiceConfig{Type: llm.ServiceTypeOpenAI, DefaultModel: "gpt-4o"}},
			{svc: llm.ServiceConfig{Type: llm.ServiceTypeNorth, DefaultModel: "command-a"}},
			{svc: llm.ServiceConfig{Type: llm.ServiceTypeAnthropic, DefaultModel: "claude-opus-4-8"}},
			localHop,
		}

		_, bodies := captureFailover(t, hops, llm.BotConfig{}, llm.CompletionRequest{Posts: posts})
		for i, h := range hops {
			require.NotNil(t, bodies[i], "hop %d (%s) must be tried", i, h.svc.Type)
		}

		// OpenAI Responses keeps native mid-conversation system message.
		openAIInput, _ := bodies[0]["input"].([]any)
		require.Len(t, openAIInput, 3, "OpenAI Responses must keep [system, user, system]: %v", bodies[0])
		lastOpenAI, _ := openAIInput[2].(map[string]any)
		assert.Equal(t, "system", lastOpenAI["role"])
		lastOpenAIText := unescapedJSON(t, lastOpenAI["content"])
		assert.Contains(t, lastOpenAIText, "<thread_activity>")
		assert.NotContains(t, lastOpenAIText, "<system-reminder>")

		// North inlines into the preceding user message on Responses.
		northInput, _ := bodies[1]["input"].([]any)
		require.Len(t, northInput, 2, "North Responses must merge mid-conv system into preceding user: %v", bodies[1])
		northUser, _ := northInput[1].(map[string]any)
		assert.Equal(t, "user", northUser["role"])
		northUserText := unescapedJSON(t, northUser["content"])
		assert.Contains(t, northUserText, "Can you check the ticket?")
		assert.Contains(t, northUserText, "<system-reminder>")
		assert.Contains(t, northUserText, "<thread_activity>")

		// Anthropic Opus 4.8 fallback still receives native role:"system".
		anthBody, err := json.Marshal(bodies[2])
		require.NoError(t, err)
		assert.Empty(t, llmtest.AnthropicRequestViolations(anthBody), "Anthropic hop must be valid: %s", anthBody)
		anthMsgs, _ := bodies[2]["messages"].([]any)
		require.Len(t, anthMsgs, 2)
		secondMsg, _ := anthMsgs[1].(map[string]any)
		assert.Equal(t, "system", secondMsg["role"])
	})
}

func TestNormalizePostsMidConversationSystemEdgeCases(t *testing.T) {
	t.Run("non-native hop merges into image-only user post", func(t *testing.T) {
		img := llm.File{MimeType: "image/png", Data: []byte("png")}
		got := normalizePosts([]llm.Post{
			{Role: llm.PostRoleSystem, Message: "sys"},
			{Role: llm.PostRoleUser, Message: "", Files: []llm.File{img}},
			{Role: llm.PostRoleSystem, Message: "activity"},
		}, messageRules{midConversationSystem: false})
		require.Len(t, got, 2)
		assert.Equal(t, llm.PostRoleSystem, got[0].Role)
		assert.Equal(t, llm.PostRoleUser, got[1].Role)
		assert.Equal(t, "<system-reminder>\nactivity\n</system-reminder>", got[1].Message)
		assert.Len(t, got[1].Files, 1)
	})

	t.Run("non-native hop after bot post emits standalone user reminder", func(t *testing.T) {
		got := normalizePosts([]llm.Post{
			{Role: llm.PostRoleSystem, Message: "sys"},
			{Role: llm.PostRoleUser, Message: "hi"},
			{Role: llm.PostRoleBot, Message: "hello"},
			{Role: llm.PostRoleSystem, Message: "activity"},
		}, messageRules{midConversationSystem: false})
		require.Len(t, got, 4)
		assert.Equal(t, llm.PostRoleUser, got[3].Role)
		assert.Equal(t, "<system-reminder>\nactivity\n</system-reminder>", got[3].Message)
	})

	t.Run("blank mid-conversation system post is dropped", func(t *testing.T) {
		got := normalizePosts([]llm.Post{
			{Role: llm.PostRoleSystem, Message: "sys"},
			{Role: llm.PostRoleUser, Message: "hi"},
			{Role: llm.PostRoleSystem, Message: "  \n "},
		}, messageRules{midConversationSystem: false})
		require.Len(t, got, 2)
		assert.Equal(t, "hi", got[1].Message)
	})
}
