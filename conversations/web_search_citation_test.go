// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmtools"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
)

// citedSearchResult is a WebSearch tool result as the tool words it.
const citedSearchResult = "Live web search results for \"weather in NYC\":\n" +
	"(Search 1 of 3 - 2 searches remaining)\n" +
	"IMPORTANT: When citing these sources, use the exact format !!CITE1!!, !!CITE2!!, etc. Do NOT write URLs in your response.\n\n" +
	"Sources:\n" +
	"[1] NYC forecast\n" +
	"URL: https://weather.example.com/nyc\n" +
	"Snippet: Sunny and 72F\n\n"

const (
	citedSearchURL    = "https://weather.example.com/nyc"
	laterSearchURL    = "https://weather.example.com/nyc-tomorrow"
	citingAnswer      = "It is sunny !!CITE1!!."
	webSearchCallID   = "ws-1"
	webSearchCallArgs = `{"query":"weather in NYC"}`
)

// webSearchTool stands in for the built-in WebSearch tool: it answers with
// the tool's wording and auto-runs.
func webSearchTool() llm.Tool {
	return llm.Tool{
		Name:        mmtools.WebSearchToolName,
		Description: "Searches the web",
		AutoExecute: true,
		Resolver: func(context.Context, *llm.Context, llm.ToolArgumentGetter) (string, error) {
			return citedSearchResult, nil
		},
	}
}

func webSearchCall() llm.ToolCall {
	return llm.ToolCall{ID: webSearchCallID, Name: mmtools.WebSearchToolName, Arguments: json.RawMessage(webSearchCallArgs)}
}

// savedWebSearch is a WebSearch call of an earlier request of the run, saved
// with its result.
func savedWebSearch(status string, shared bool) ([]conversation.ContentBlock, []conversation.ContentBlock) {
	toolUse := []conversation.ContentBlock{{
		Type:   conversation.BlockTypeToolUse,
		ID:     webSearchCallID,
		Name:   mmtools.WebSearchToolName,
		Input:  json.RawMessage(webSearchCallArgs),
		Status: status,
		Shared: new(shared),
	}}
	if status == conversation.StatusPending {
		return toolUse, nil
	}
	return toolUse, []conversation.ContentBlock{{
		Type:      conversation.BlockTypeToolResult,
		ToolUseID: webSearchCallID,
		Content:   citedSearchResult,
		Status:    status,
		Shared:    new(shared),
	}}
}

// addLaterSearchingReply gives botPost's conversation a later question whose
// reply searched the web too. That run's result is also numbered [1], under
// another URL.
func (env *policyEnv) addLaterSearchingReply(t *testing.T, botPost *model.Post) {
	t.Helper()
	convID, _ := botPost.GetProp(streaming.ConversationIDProp).(string)
	require.NotEmpty(t, convID)
	laterQuestionID, laterReplyID := model.NewId(), model.NewId()
	laterResult := strings.Replace(citedSearchResult, citedSearchURL, laterSearchURL, 1)
	turns := []struct {
		role   string
		postID *string
		blocks []conversation.ContentBlock
	}{
		{"user", &laterQuestionID, []conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: "and tomorrow?"}}},
		{"assistant", nil, []conversation.ContentBlock{{
			Type: conversation.BlockTypeToolUse, ID: "ws-later", Name: mmtools.WebSearchToolName,
			Input: json.RawMessage(webSearchCallArgs), Status: conversation.StatusSuccess, Shared: new(true),
		}}},
		{"tool_result", nil, []conversation.ContentBlock{{
			Type: conversation.BlockTypeToolResult, ToolUseID: "ws-later", Content: laterResult,
			Status: conversation.StatusSuccess, Shared: new(true),
		}}},
		{"assistant", &laterReplyID, []conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: "Rain !!CITE1!!."}}},
	}
	for i, turn := range turns {
		content, err := json.Marshal(turn.blocks)
		require.NoError(t, err)
		require.NoError(t, env.convStore.CreateTurn(&store.Turn{
			ID: model.NewId(), ConversationID: convID, PostID: turn.postID, Role: turn.role, Content: content, Sequence: 10 + i,
		}))
	}
}

func citedURLs(events []llm.TextStreamEvent) []string {
	var urls []string
	for _, event := range events {
		if event.Type != llm.EventTypeAnnotations {
			continue
		}
		payload, _ := event.Value.(map[string]any)
		annotations, _ := payload["annotations"].([]llm.Annotation)
		for _, annotation := range annotations {
			urls = append(urls, annotation.URL)
		}
	}
	return urls
}

// TestRepliesCiteTheWebSearchesOfTheirRun covers every route that streams a
// reply after a web search: the answer's citation markers must become
// citations of the search results the run was shown, whichever request of
// the run ran the search.
func TestRepliesCiteTheWebSearchesOfTheirRun(t *testing.T) {
	tests := []struct {
		name      string
		responses []*llm.TextStreamResult
		// start seeds the run and returns the post the reply streams onto and
		// the call that streams it.
		start     func(t *testing.T, env *policyEnv) (*model.Post, func() error)
		wantCited bool
	}{
		{
			name:      "DM message",
			responses: []*llm.TextStreamResult{dmMakeToolCallStream([]llm.ToolCall{webSearchCall()}), dmMakeTextStream(citingAnswer)},
			start: func(_ *testing.T, env *policyEnv) (*model.Post, func() error) {
				return nil, postMessage(env, dmMessage(env, "what is the weather"))
			},
			wantCited: true,
		},
		{
			name:      "channel mention",
			responses: []*llm.TextStreamResult{dmMakeToolCallStream([]llm.ToolCall{webSearchCall()}), dmMakeTextStream(citingAnswer)},
			start: func(_ *testing.T, env *policyEnv) (*model.Post, func() error) {
				return nil, postMessage(env, env.rootPost(autoReplyUserID, "@"+autoReplyBotUsername+" what is the weather"))
			},
			wantCited: true,
		},
		{
			name:      "regenerate in a DM",
			responses: []*llm.TextStreamResult{dmMakeToolCallStream([]llm.ToolCall{webSearchCall()}), dmMakeTextStream(citingAnswer)},
			start: func(t *testing.T, env *policyEnv) (*model.Post, func() error) {
				botPost := env.seedRun(t, env.dm, nil, humanPost("what is the weather"), earlierAnswer(), nil)
				return botPost, func() error {
					return env.conversations.HandleRegenerate(context.Background(), autoReplyUserID, botPost, env.dm)
				}
			},
			wantCited: true,
		},
		{
			name:      "tool approve in a DM",
			responses: []*llm.TextStreamResult{dmMakeTextStream(citingAnswer)},
			start: func(t *testing.T, env *policyEnv) (*model.Post, func() error) {
				toolUse, _ := savedWebSearch(conversation.StatusPending, false)
				botPost := env.seedRun(t, env.dm, nil, humanPost("what is the weather"), toolUse, nil)
				return botPost, func() error {
					return env.conversations.HandleToolCall(context.Background(), autoReplyUserID, botPost, env.dm, []string{webSearchCallID}, nil)
				}
			},
			wantCited: true,
		},
		{
			name:      "share follow-up",
			responses: []*llm.TextStreamResult{dmMakeTextStream(citingAnswer)},
			start: func(t *testing.T, env *policyEnv) (*model.Post, func() error) {
				toolUse, toolResults := savedWebSearch(conversation.StatusSuccess, false)
				botPost := env.seedRun(t, env.channel, nil, humanPost("what is the weather"), toolUse, toolResults)
				return botPost, func() error {
					return env.conversations.HandleToolResult(context.Background(), autoReplyUserID, botPost, env.channel, []string{webSearchCallID})
				}
			},
			wantCited: true,
		},
		{
			// A later reply's search is another run's: its [1] must not
			// replace the source this run's answer cites.
			name:      "share follow-up of an earlier reply",
			responses: []*llm.TextStreamResult{dmMakeTextStream(citingAnswer)},
			start: func(t *testing.T, env *policyEnv) (*model.Post, func() error) {
				toolUse, toolResults := savedWebSearch(conversation.StatusSuccess, false)
				botPost := env.seedRun(t, env.channel, nil, humanPost("what is the weather"), toolUse, toolResults)
				env.addLaterSearchingReply(t, botPost)
				return botPost, func() error {
					return env.conversations.HandleToolResult(context.Background(), autoReplyUserID, botPost, env.channel, []string{webSearchCallID})
				}
			},
			wantCited: true,
		},
		{
			// The model was not shown results the requester kept private, so
			// a citation marker must not reveal them to the channel.
			name:      "follow-up after declining to share",
			responses: []*llm.TextStreamResult{dmMakeTextStream(citingAnswer)},
			start: func(t *testing.T, env *policyEnv) (*model.Post, func() error) {
				toolUse, toolResults := savedWebSearch(conversation.StatusSuccess, false)
				botPost := env.seedRun(t, env.channel, nil, humanPost("what is the weather"), toolUse, toolResults)
				return botPost, func() error {
					return env.conversations.HandleToolResult(context.Background(), autoReplyUserID, botPost, env.channel, []string{})
				}
			},
		},
		{
			name:      "async wake in a DM",
			responses: []*llm.TextStreamResult{dmMakeToolCallStream([]llm.ToolCall{webSearchCall()}), dmMakeTextStream(citingAnswer)},
			start: func(t *testing.T, env *policyEnv) (*model.Post, func() error) {
				botPost := env.seedRun(t, env.dm, nil, humanPost("what is the weather"), earlierAnswer(), nil)
				scheduler := &capturingWakeScheduler{}
				env.conversations.SetWakeScheduler(scheduler, nil)
				require.NoError(t, env.conversations.ScheduleWake(botPost.Id, autoReplyUserID, time.Minute))
				require.Len(t, scheduler.jobs, 1)
				return nil, func() error {
					return env.conversations.ResumeConversation(context.Background(), scheduler.jobs[0])
				}
			},
			wantCited: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := setupPolicyEnv(t, []llm.BotConfig{policyBotConfig()}, tt.responses...)
			env.config.enableChannelMentionToolCalling = true
			env.toolProvider.tools = []llm.Tool{webSearchTool()}

			post, start := tt.start(t, env)
			require.NoError(t, start())
			streamedPostID := env.waitForStreamedPost(t)
			if post != nil {
				require.Equal(t, post.Id, streamedPostID)
			}

			urls := citedURLs(env.streaming.streamedEvents(streamedPostID))
			if !tt.wantCited {
				assert.Empty(t, urls)
				return
			}
			assert.Equal(t, []string{citedSearchURL}, urls)
		})
	}
}

// waitForStreamedPost waits for a reply's run to end and returns its post.
func (env *policyEnv) waitForStreamedPost(t *testing.T) string {
	t.Helper()
	select {
	case postID := <-env.streaming.finished:
		return postID
	case <-time.After(5 * time.Second):
		require.FailNow(t, "response stream never finished")
		return ""
	}
}

// A follow-up's own search is numbered from [1] again, like the earlier
// request's. Its answer cites the results it was just shown, so a citation
// of [1] must link its own source even when its search was not saved.
func TestFollowUpCitesItsOwnSearchOverAnEarlierRequests(t *testing.T) {
	const liveCallID = "ws-live"
	env := setupPolicyEnv(t, []llm.BotConfig{policyBotConfig()},
		dmMakeToolCallStream([]llm.ToolCall{{ID: liveCallID, Name: mmtools.WebSearchToolName, Arguments: json.RawMessage(webSearchCallArgs)}}),
		dmMakeTextStream(citingAnswer),
	)
	env.config.enableChannelMentionToolCalling = true
	liveSearch := webSearchTool()
	liveSearch.Resolver = func(_ context.Context, llmContext *llm.Context, _ llm.ToolArgumentGetter) (string, error) {
		// Like the WebSearch tool, keep the results in the request's context.
		if llmContext.Parameters == nil {
			llmContext.Parameters = map[string]any{}
		}
		llmContext.Parameters[mmtools.WebSearchContextKey] = []mmtools.WebSearchContextValue{{
			Query:   "weather tomorrow",
			Results: []mmtools.WebSearchResult{{Index: 1, Title: "NYC tomorrow", URL: laterSearchURL}},
		}}
		return strings.Replace(citedSearchResult, citedSearchURL, laterSearchURL, 1), nil
	}
	env.toolProvider.tools = []llm.Tool{liveSearch}
	env.convStore.failAutoSequence = func(turn *store.Turn) bool {
		return strings.Contains(string(turn.Content), liveCallID)
	}

	toolUse, toolResults := savedWebSearch(conversation.StatusSuccess, false)
	botPost := env.seedRun(t, env.channel, nil, humanPost("what is the weather"), toolUse, toolResults)
	require.NoError(t, env.conversations.HandleToolResult(context.Background(), autoReplyUserID, botPost, env.channel, []string{webSearchCallID}))
	require.Equal(t, botPost.Id, env.waitForStreamedPost(t))

	assert.Equal(t, []string{laterSearchURL}, citedURLs(env.streaming.streamedEvents(botPost.Id)))
}
