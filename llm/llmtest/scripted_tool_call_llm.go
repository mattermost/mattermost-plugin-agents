// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package llmtest

import (
	"context"
	"sync"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// ScriptedToolCallLLM answers each request with the next scripted tool call
// batch, then with plain text once the script runs out.
type ScriptedToolCallLLM struct {
	mu       sync.Mutex
	script   [][]llm.ToolCall
	requests []llm.CompletionRequest
}

// SetScript replaces the remaining tool call batches.
func (l *ScriptedToolCallLLM) SetScript(script [][]llm.ToolCall) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.script = script
}

func (l *ScriptedToolCallLLM) ChatCompletion(_ context.Context, request llm.CompletionRequest, _ ...llm.LanguageModelOption) (*llm.TextStreamResult, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requests = append(l.requests, request)
	if len(l.script) == 0 {
		return streamOf(llm.TextStreamEvent{Type: llm.EventTypeText, Value: "Opened the pull request."}), nil
	}
	calls := l.script[0]
	l.script = l.script[1:]
	return streamOf(llm.TextStreamEvent{Type: llm.EventTypeToolCalls, Value: calls}), nil
}

func (l *ScriptedToolCallLLM) ChatCompletionNoStream(context.Context, llm.CompletionRequest, ...llm.LanguageModelOption) (string, error) {
	return "title", nil
}

func (l *ScriptedToolCallLLM) CountTokens(context.Context, llm.CompletionRequest, ...llm.LanguageModelOption) (int, error) {
	return 0, llm.ErrUnsupportedTokenCount
}

func (l *ScriptedToolCallLLM) InputTokenLimit() int  { return 100000 }
func (l *ScriptedToolCallLLM) OutputTokenLimit() int { return 8192 }

// Recorded returns the completion requests received so far.
func (l *ScriptedToolCallLLM) Recorded() []llm.CompletionRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]llm.CompletionRequest(nil), l.requests...)
}

func streamOf(events ...llm.TextStreamEvent) *llm.TextStreamResult {
	stream := make(chan llm.TextStreamEvent, len(events)+1)
	for _, event := range events {
		stream <- event
	}
	stream <- llm.TextStreamEvent{Type: llm.EventTypeEnd}
	close(stream)
	return &llm.TextStreamResult{Stream: stream}
}

// ScriptedEventLLM replays a pre-configured sequence of TextStreamEvent slices
// across successive ChatCompletion calls while recording each CompletionRequest.
type ScriptedEventLLM struct {
	mu       sync.Mutex
	requests []llm.CompletionRequest
	replies  [][]llm.TextStreamEvent
}

// NewScriptedEventLLM returns a ScriptedEventLLM configured with replies.
func NewScriptedEventLLM(replies [][]llm.TextStreamEvent) *ScriptedEventLLM {
	return &ScriptedEventLLM{replies: replies}
}

func (m *ScriptedEventLLM) ChatCompletion(_ context.Context, request llm.CompletionRequest, _ ...llm.LanguageModelOption) (*llm.TextStreamResult, error) {
	m.mu.Lock()
	idx := len(m.requests)
	reqCopy := request
	reqCopy.Posts = append([]llm.Post(nil), request.Posts...)
	m.requests = append(m.requests, reqCopy)
	var events []llm.TextStreamEvent
	if idx < len(m.replies) {
		events = m.replies[idx]
	} else {
		events = []llm.TextStreamEvent{{Type: llm.EventTypeEnd}}
	}
	m.mu.Unlock()

	ch := make(chan llm.TextStreamEvent, len(events)+1)
	for _, ev := range events {
		ch <- ev
	}
	close(ch)
	return &llm.TextStreamResult{Stream: ch}, nil
}

func (m *ScriptedEventLLM) ChatCompletionNoStream(_ context.Context, request llm.CompletionRequest, _ ...llm.LanguageModelOption) (string, error) {
	if request.Operation == llm.OperationTitleGeneration {
		return "Test conversation", nil
	}
	return "", nil
}

func (m *ScriptedEventLLM) CountTokens(_ context.Context, _ llm.CompletionRequest, _ ...llm.LanguageModelOption) (int, error) {
	return 0, llm.ErrUnsupportedTokenCount
}

func (m *ScriptedEventLLM) InputTokenLimit() int  { return 100000 }
func (m *ScriptedEventLLM) OutputTokenLimit() int { return 8192 }

// Recorded returns a snapshot of the CompletionRequests received so far.
func (m *ScriptedEventLLM) Recorded() []llm.CompletionRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]llm.CompletionRequest, len(m.requests))
	copy(out, m.requests)
	return out
}
