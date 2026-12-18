// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
)

// toolArgsToJSON ensures tool arguments are valid JSON.
// Tools with no parameters produce an empty string which is not valid JSON,
// so we default to "{}".
func toolArgsToJSON(s string) json.RawMessage {
	if s == "" {
		return json.RawMessage("{}")
	}
	return json.RawMessage(s)
}

// setTokenUsageSpanAttributes is the converted-TokenUsage counterpart of
// setUsageAttributes in tracer.go.
func setTokenUsageSpanAttributes(span trace.Span, usage llm.TokenUsage) {
	attrs := []attribute.KeyValue{
		telemetry.LLMInputTokens.Int64(usage.InputTokens),
		telemetry.LLMOutputTokens.Int64(usage.OutputTokens),
	}
	if usage.CachedReadTokens > 0 {
		attrs = append(attrs, telemetry.LLMCachedReadTokens.Int64(usage.CachedReadTokens))
	}
	if usage.CachedWriteTokens > 0 {
		attrs = append(attrs, telemetry.LLMCachedWriteTokens.Int64(usage.CachedWriteTokens))
	}
	if usage.ReasoningTokens > 0 {
		attrs = append(attrs, telemetry.LLMReasoningTokens.Int64(usage.ReasoningTokens))
	}
	if usage.Cost > 0 {
		attrs = append(attrs, telemetry.LLMCost.Float64(usage.Cost))
	}
	span.SetAttributes(attrs...)
}

// setCompositionSpanAttributes attaches per-source token attribution to the
// span, derived from the request's posts and tools and scaled to the
// provider's input-token total. One attribute per source.
func setCompositionSpanAttributes(span trace.Span, request llm.CompletionRequest, usage llm.TokenUsage) {
	if usage.InputTokens <= 0 {
		return
	}
	inputs := request.Composition()
	if len(inputs) == 0 {
		return
	}
	composition := llm.ComputeComposition(inputs, int(usage.InputTokens), llm.CompositionTotalProvider)
	attrs := composition.SpanAttributes()
	if len(attrs) == 0 {
		return
	}
	span.SetAttributes(attrs...)
}

// convertUsage converts Bifrost's usage, on either API path, to llm.TokenUsage.
// Responses API usage goes through Bifrost's own conversion to the chat shape,
// so both paths report the same fields the same way.
func convertUsage(u *schemas.BifrostLLMUsage) llm.TokenUsage {
	if u == nil {
		return llm.TokenUsage{}
	}
	usage := llm.TokenUsage{
		InputTokens:  int64(u.PromptTokens),
		OutputTokens: int64(u.CompletionTokens),
	}
	if u.PromptTokensDetails != nil {
		usage.CachedReadTokens = int64(u.PromptTokensDetails.CachedReadTokens)
		usage.CachedWriteTokens = int64(u.PromptTokensDetails.CachedWriteTokens)
	}
	if u.CompletionTokensDetails != nil {
		usage.ReasoningTokens = int64(u.CompletionTokensDetails.ReasoningTokens)
	}
	if u.Cost != nil {
		usage.Cost = u.Cost.TotalCost
	}
	return usage
}

// sendEvent sends event downstream unless ctx ends first.
func sendEvent(ctx context.Context, output chan<- llm.TextStreamEvent, event llm.TextStreamEvent) {
	select {
	case output <- event:
	case <-ctx.Done():
	}
}

// emitUsage records a round's usage on the span and sends it downstream,
// unless the provider reported no tokens.
func emitUsage(ctx context.Context, span trace.Span, request llm.CompletionRequest, u *schemas.BifrostLLMUsage, output chan<- llm.TextStreamEvent) {
	usage := convertUsage(u)
	if usage.InputTokens <= 0 && usage.OutputTokens <= 0 {
		return
	}
	setTokenUsageSpanAttributes(span, usage)
	setCompositionSpanAttributes(span, request, usage)
	sendEvent(ctx, output, llm.TextStreamEvent{Type: llm.EventTypeUsage, Value: usage})
}

// startStream prepares a streaming request on either API path: it labels the
// span, bounds the request, buffers file contents so every fallback hop can
// read them, and attaches the per-hop request rebuilder and attempt tracking.
// The caller must call cancel.
func (b *LLM) startStream(ctx context.Context, path string, request llm.CompletionRequest, fallbackCfg llm.LanguageModelConfig) (trace.Span, *schemas.BifrostContext, context.CancelFunc, llm.CompletionRequest) {
	span := telemetry.SpanFromContext(ctx)
	span.SetAttributes(
		telemetry.LLMPath.String(path),
		telemetry.LLMUseResponsesAPI.Bool(b.apiMode == apiResponses),
	)
	bifrostCtx, cancel := schemas.NewBifrostContextWithTimeout(ctx, b.streamingTimeout*10)
	request = bufferFiles(request)
	b.withHopRequest(bifrostCtx, request, fallbackCfg)
	trackAttemptErrors(bifrostCtx)
	return span, bifrostCtx, cancel, request
}

// finishStream ends a stream with its tool calls, when the turn made any, or
// with an end event.
func finishStream(ctx context.Context, output chan<- llm.TextStreamEvent, toolCalls []llm.ToolCall) {
	if len(toolCalls) > 0 {
		sendEvent(ctx, output, llm.TextStreamEvent{Type: llm.EventTypeToolCalls, Value: toolCalls})
		return
	}
	sendEvent(ctx, output, llm.TextStreamEvent{Type: llm.EventTypeEnd})
}

// startStreamWatchdog starts a timer goroutine that calls cancel when no chunk
// arrives within the streaming timeout. The returned ping resets the timer and
// never blocks; the goroutine exits when done closes or the timer fires.
func (b *LLM) startStreamWatchdog(done <-chan struct{}, cancel func()) (ping func()) {
	watchdog := make(chan struct{})

	go func() {
		timer := time.NewTimer(b.streamingTimeout)
		defer timer.Stop()
		for {
			select {
			case <-timer.C:
				cancel()
				return
			case <-done:
				return
			case <-watchdog:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(b.streamingTimeout)
			}
		}
	}()

	return func() {
		select {
		case watchdog <- struct{}{}:
		default:
		}
	}
}

// toolCallBuffer accumulates a streamed tool call's fields across delta chunks.
type toolCallBuffer struct {
	id        string
	name      string
	arguments strings.Builder
}

// flushToolCallBuffers converts buffered tool calls into llm.ToolCall values in
// sorted key order. When requireName is set, entries that never received a
// name are dropped.
func flushToolCallBuffers[K cmp.Ordered](buffers map[K]*toolCallBuffer, requireName bool) []llm.ToolCall {
	var toolCalls []llm.ToolCall
	for _, k := range slices.Sorted(maps.Keys(buffers)) {
		buf := buffers[k]
		if requireName && buf.name == "" {
			continue
		}
		// Some OpenAI-compatible servers stream tool calls without an ID.
		// Approvals and results are keyed by ID, and replay drops ID-less
		// calls, so a named call needs one to be paired with its result.
		id := buf.id
		if id == "" && buf.name != "" {
			id = "call_" + rand.Text()
		}
		toolCalls = append(toolCalls, llm.ToolCall{
			ID:        id,
			Name:      buf.name,
			Arguments: toolArgsToJSON(buf.arguments.String()),
		})
	}
	return toolCalls
}

// reasoningAccumulator collects streamed reasoning text and its signature so a
// single EventTypeReasoningEnd carrying the full reasoning can be emitted.
type reasoningAccumulator struct {
	buffer    strings.Builder
	signature string
	complete  bool
}

// emitEnd emits an EventTypeReasoningEnd carrying the accumulated reasoning,
// unless nothing accumulated or the end event was already sent.
func (r *reasoningAccumulator) emitEnd(output chan<- llm.TextStreamEvent) {
	if r.complete || r.buffer.Len() == 0 {
		return
	}
	output <- llm.TextStreamEvent{
		Type: llm.EventTypeReasoningEnd,
		Value: llm.ReasoningData{
			Text:      r.buffer.String(),
			Signature: r.signature,
		},
	}
	r.complete = true
}
