// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmtools"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func drainTextStreamEvents(t *testing.T, stream *llm.TextStreamResult) []llm.TextStreamEvent {
	t.Helper()
	require.NotNil(t, stream)

	var events []llm.TextStreamEvent
	for event := range stream.Stream {
		events = append(events, event)
	}
	return events
}

func testWebSearchApprovalContext() *llm.Context {
	return &llm.Context{
		Parameters: map[string]any{
			mmtools.WebSearchContextKey: []mmtools.WebSearchContextValue{{
				Query: "typescript tutorial",
				Results: []mmtools.WebSearchResult{{
					Index:   1,
					Title:   "TypeScript Handbook",
					URL:     "https://www.typescriptlang.org/docs/",
					Snippet: "Learn TypeScript",
				}},
			}},
		},
	}
}

func annotationEvents(events []llm.TextStreamEvent) []llm.Annotation {
	var annotations []llm.Annotation
	for _, event := range events {
		if event.Type != llm.EventTypeAnnotations {
			continue
		}
		if payload, ok := event.Value.(map[string]any); ok {
			found, _ := payload["annotations"].([]llm.Annotation)
			annotations = append(annotations, found...)
		}
	}
	return annotations
}

func TestDecorateRunStreamCitesWebSearchResults(t *testing.T) {
	tests := []struct {
		name     string
		answer   string
		contexts []*llm.Context
		wantURL  string
	}{
		{name: "no web search results", answer: "plain !!CITE1!! answer", contexts: []*llm.Context{{Parameters: map[string]any{}}}},
		{name: "no contexts", answer: "plain !!CITE1!! answer"},
		{name: "answer cites nothing", answer: "plain answer", contexts: []*llm.Context{testWebSearchApprovalContext()}},
		{name: "answer cites a live result", answer: "Answer from !!CITE1!! source.", contexts: []*llm.Context{nil, testWebSearchApprovalContext()}, wantURL: "https://www.typescriptlang.org/docs/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Conversations{}
			events := drainTextStreamEvents(t, c.decorateRunStream(context.Background(), llm.NewStreamFromString(tt.answer), runDecoration{post: &model.Post{Id: "post-id"}, contexts: tt.contexts}))
			require.Equal(t, llm.EventTypeEnd, events[len(events)-1].Type)
			annotations := annotationEvents(events)
			if tt.wantURL == "" {
				assert.Empty(t, annotations)
				return
			}
			require.Len(t, annotations, 1)
			assert.Equal(t, llm.AnnotationTypeURLCitation, annotations[0].Type)
			assert.Equal(t, tt.wantURL, annotations[0].URL)
		})
	}
}

func TestDecorateRunStreamStopsWhenItsRunEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	upstream := make(chan llm.TextStreamEvent)
	c := &Conversations{}
	decorated := c.decorateRunStream(ctx, &llm.TextStreamResult{Stream: upstream}, runDecoration{post: &model.Post{Id: "post-id"}})

	upstream <- llm.TextStreamEvent{Type: llm.EventTypeText, Value: "partial"}
	cancel()
	// No one reads the decorated stream any more, as when a stopped run's
	// consumer returns: the stage must close its output instead of blocking.
	select {
	case _, ok := <-decorated.Stream:
		if ok {
			_, ok = <-decorated.Stream
		}
		assert.False(t, ok, "the decorated stream must close once its run ends")
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the decoration stage kept running after its run ended")
	}
}

type citationFollowUpLLM struct {
	response string
}

func (l *citationFollowUpLLM) ChatCompletion(_ context.Context, _ llm.CompletionRequest, _ ...llm.LanguageModelOption) (*llm.TextStreamResult, error) {
	return llm.NewStreamFromString(l.response), nil
}

func (l *citationFollowUpLLM) ChatCompletionNoStream(context.Context, llm.CompletionRequest, ...llm.LanguageModelOption) (string, error) {
	return "title", nil
}

func (l *citationFollowUpLLM) CountTokens(_ context.Context, _ llm.CompletionRequest, _ ...llm.LanguageModelOption) (int, error) {
	return 0, llm.ErrUnsupportedTokenCount
}

func (l *citationFollowUpLLM) InputTokenLimit() int  { return 100000 }
func (l *citationFollowUpLLM) OutputTokenLimit() int { return 8192 }

type streamCaptureStreamingService struct {
	loadedStateStreamingService
	mu     sync.Mutex
	events []llm.TextStreamEvent
}

func (s *streamCaptureStreamingService) StreamContinuationToPost(_ context.Context, stream *llm.TextStreamResult, _ *model.Post, _, _ string) {
	for event := range stream.Stream {
		s.mu.Lock()
		s.events = append(s.events, event)
		s.mu.Unlock()
	}
}

func (s *streamCaptureStreamingService) capturedEvents() []llm.TextStreamEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]llm.TextStreamEvent, len(s.events))
	copy(out, s.events)
	return out
}

func TestStreamToolFollowUpDecoratesWebSearchAnnotations(t *testing.T) {
	convStore, conv := loadedStateConversationStore()
	nextSeq := 1
	seedLoadToolPair(t, convStore, conv.ID, "load-1", "jira__get_issue", &nextSeq)

	lm := &citationFollowUpLLM{response: "Summary with !!CITE1!! citation."}
	bot := loadedStateBot(lm)
	streamingService := &streamCaptureStreamingService{}
	c := &Conversations{
		contextBuilder:   loadedStateBuilder(t),
		bots:             passthroughBotsService(bot),
		convService:      conversation.NewService(convStore, nil, nil, nil),
		streamingService: streamingService,
	}

	post := &model.Post{Id: "root-post-id"}
	policy, err := c.resolveTurnPolicy(context.Background(), turnRequest{
		bot:     bot,
		user:    &model.User{Id: testRequesterID, Username: "user"},
		channel: &model.Channel{Id: "dm-channel", Type: model.ChannelTypeDirect, Name: "bot-id__" + testRequesterID},
		conv:    conv,
		post:    post,
	})
	require.NoError(t, err)

	// The decision's web search ran on the context the follow-up reuses.
	run := acquireTestRun(t, c, post.Id)
	decision, err := policy.buildContext(context.Background(), "")
	require.NoError(t, err)
	run.Defer(decision.ReleaseScopedSession)
	decision.Parameters = testWebSearchApprovalContext().Parameters
	err = c.streamToolFollowUp(run, policy, post, conv, followUpOptions{Context: decision})
	require.NoError(t, err)
	streamingService.waitForStreaming()

	var sawAnnotations bool
	for _, event := range streamingService.capturedEvents() {
		if event.Type == llm.EventTypeAnnotations {
			sawAnnotations = true
			break
		}
	}
	assert.True(t, sawAnnotations, "approval follow-up stream should include citation annotations")
}
