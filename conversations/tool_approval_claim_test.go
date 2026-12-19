// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise/enterprisetest"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmtools"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// Each decision request reads the turns twice before acting: once to
// correlate the trace and once for the decision itself.
const decisionReadsPerRequest = 2

func newClaimTestConversations(t *testing.T, convStore *loadedStateFlowStore, lm *loadedStateLLM, streamingService *loadedStateStreamingService, resolver llm.ToolResolver) *Conversations {
	t.Helper()

	mockAPI := &plugintest.API{}
	pluginAPI := pluginapi.NewClient(mockAPI, nil)
	botsService := bots.New(mockAPI, pluginAPI, enterprise.NewLicenseChecker(pluginAPI), nil, nil, newPassthroughAccessChecker(), nil)
	botsService.SetBotsForTesting([]*bots.Bot{loadedStateBot(lm)})

	mmClient := mocks.NewMockClient(t)
	allowPostRunReservation(mmClient)
	seedRequesterInitiator(t, convStore, "conv-id", mmClient)
	mmClient.On("LogDebug", mock.Anything, mock.Anything).Maybe().Return()
	mmClient.On("GetUser", testRequesterID).Maybe().Return(&model.User{Id: testRequesterID, Username: "user"}, nil)
	mmClient.On("KVGet", mock.Anything, mock.Anything).Maybe().Return(nil)
	mmClient.On("GetConfig").Maybe().Return(&model.Config{})

	tool := loadedStateTool()
	if resolver != nil {
		tool.Resolver = resolver
	}
	return &Conversations{
		configProvider:   &channelFollowUpTestConfig{enableChannelMentionToolCalling: true},
		mmClient:         mmClient,
		contextBuilder:   newChannelFollowUpTestBuilder(t, []llm.Tool{tool}, &channelFollowUpTestConfig{}),
		bots:             botsService,
		licenseChecker:   enterprisetest.CheckerAt(enterprise.LevelProfessional),
		convService:      conversation.NewService(convStore, nil, nil, nil),
		streamingService: streamingService,
	}
}

func seedClaimTestTurns(t *testing.T, convStore *loadedStateFlowStore, convID, postID string, assistant []conversation.ContentBlock, results []conversation.ContentBlock) {
	t.Helper()
	nextSeq := 1
	seedLoadToolPair(t, convStore, convID, "load-1", "jira__get_issue", &nextSeq)

	content, err := json.Marshal(assistant)
	require.NoError(t, err)
	require.NoError(t, convStore.CreateTurn(&store.Turn{
		ID: "assistant-turn", ConversationID: convID, PostID: &postID, Role: "assistant", Content: content, Sequence: nextSeq,
	}))
	if results == nil {
		return
	}
	content, err = json.Marshal(results)
	require.NoError(t, err)
	require.NoError(t, convStore.CreateTurn(&store.Turn{
		ID: "result-turn", ConversationID: convID, Role: "tool_result", Content: content, Sequence: nextSeq + 1,
	}))
}

func countToolResultTurns(t *testing.T, convStore *loadedStateFlowStore, convID string) int {
	t.Helper()
	turns, err := convStore.GetTurnsForConversation(convID)
	require.NoError(t, err)
	count := 0
	for _, turn := range turns {
		if turn.Role == "tool_result" && turn.ID != "load-result-load-1" {
			count++
		}
	}
	return count
}

// A double click, a client retry, or an HA peer handling the same approval
// must execute the approved calls once, whichever way the requests interleave.
func TestHandleToolCallExecutesApprovedCallsOnceUnderConcurrentClicks(t *testing.T) {
	tests := []struct {
		name string
		// interleave arranges for secondClick to run inside the first
		// request; onExecute runs on every tool execution.
		interleave func(convStore *loadedStateFlowStore, secondClick func()) (onExecute func())
	}{
		{
			name: "second click arrives while the first is executing",
			interleave: func(_ *loadedStateFlowStore, secondClick func()) func() {
				fired := false
				return func() {
					if !fired {
						fired = true
						secondClick()
					}
				}
			},
		},
		{
			name: "second click reads the turn before the first records its decision",
			interleave: func(convStore *loadedStateFlowStore, secondClick func()) func() {
				convStore.afterTurnsRead = func(reads int) {
					if reads == decisionReadsPerRequest {
						secondClick()
					}
				}
				return func() {}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			convStore, conv := loadedStateConversationStore()
			postID := "approval-post-id"
			seedClaimTestTurns(t, convStore, conv.ID, postID, []conversation.ContentBlock{{
				Type: conversation.BlockTypeToolUse, ID: "tool-use-1", Name: "jira__get_issue",
				Input: json.RawMessage(`{}`), Status: conversation.StatusPending, Shared: new(false),
			}}, nil)

			post := &model.Post{Id: postID, UserId: "bot-id"}
			post.AddProp(streaming.ConversationIDProp, conv.ID)
			channel := &model.Channel{Id: "channel-id", TeamId: "team-id", Type: model.ChannelTypeOpen}

			var c *Conversations
			var errs []error
			click := func() {
				errs = append(errs, c.HandleToolCall(context.Background(), testRequesterID, post, channel, []string{"tool-use-1"}, nil))
			}

			executions := 0
			var onExecute func()
			c = newClaimTestConversations(t, convStore, &loadedStateLLM{}, &loadedStateStreamingService{},
				func(context.Context, *llm.Context, llm.ToolArgumentGetter) (string, error) {
					executions++
					onExecute()
					return "result", nil
				})
			onExecute = tt.interleave(convStore, click)

			click()

			assert.Equal(t, 1, executions, "the approved call must run exactly once")
			require.Len(t, errs, 2)
			succeeded, stale := 0, 0
			for _, err := range errs {
				switch {
				case err == nil:
					succeeded++
				case assert.ErrorIs(t, err, ErrStaleToolClick):
					stale++
				}
			}
			assert.Equal(t, 1, succeeded)
			assert.Equal(t, 1, stale)
			assert.Equal(t, 1, countToolResultTurns(t, convStore, conv.ID), "exactly one tool_result turn is recorded")
		})
	}
}

// failingCASStore fails the failAt-th compare-and-swap with a store error.
type failingCASStore struct {
	*loadedStateFlowStore
	calls  int
	failAt int
}

func (s *failingCASStore) CompareAndSwapTurnContent(id string, expected, content json.RawMessage) (bool, error) {
	s.calls++
	if s.calls == s.failAt {
		return false, errors.New("database unavailable")
	}
	return s.loadedStateFlowStore.CompareAndSwapTurnContent(id, expected, content)
}

// failFirstCallsLLM fails its first failures model calls, as an unavailable
// provider does, then answers like loadedStateLLM.
type failFirstCallsLLM struct {
	*loadedStateLLM
	failures int
}

func (l *failFirstCallsLLM) ChatCompletion(ctx context.Context, request llm.CompletionRequest, opts ...llm.LanguageModelOption) (*llm.TextStreamResult, error) {
	if l.failures > 0 {
		l.failures--
		return nil, errors.New("provider unavailable")
	}
	return l.loadedStateLLM.ChatCompletion(ctx, request, opts...)
}

// A share that fails after recording its decision must stay retryable: the
// retry applies the share and streams the follow-up.
func TestHandleToolResultStaysRetryableAfterAFailedShare(t *testing.T) {
	tests := []struct {
		name string
		// fail makes the first click fail once it has recorded the decision.
		fail func(c *Conversations, convStore *loadedStateFlowStore, lm *loadedStateLLM)
	}{
		{
			name: "a share write fails",
			fail: func(c *Conversations, convStore *loadedStateFlowStore, _ *loadedStateLLM) {
				c.convService = conversation.NewService(&failingCASStore{loadedStateFlowStore: convStore, failAt: 2}, nil, nil, nil)
			},
		},
		{
			name: "the follow-up fails to start",
			fail: func(c *Conversations, _ *loadedStateFlowStore, lm *loadedStateLLM) {
				c.bots.SetBotsForTesting([]*bots.Bot{loadedStateBot(&failFirstCallsLLM{loadedStateLLM: lm, failures: 1})})
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			convStore, conv := loadedStateConversationStore()
			postID := "approval-post-id"
			seedClaimTestTurns(t, convStore, conv.ID, postID,
				[]conversation.ContentBlock{{
					Type: conversation.BlockTypeToolUse, ID: "tool-use-1", Name: "jira__get_issue",
					Input: json.RawMessage(`{}`), Status: conversation.StatusSuccess, Shared: new(false),
				}},
				[]conversation.ContentBlock{{
					Type: conversation.BlockTypeToolResult, ToolUseID: "tool-use-1",
					Content: "result", Status: conversation.StatusSuccess, Shared: new(false),
				}},
			)

			post := &model.Post{Id: postID, UserId: "bot-id"}
			post.AddProp(streaming.ConversationIDProp, conv.ID)
			channel := &model.Channel{Id: "channel-id", TeamId: "team-id", Type: model.ChannelTypeOpen}

			lm := &loadedStateLLM{}
			streamingService := &loadedStateStreamingService{}
			c := newClaimTestConversations(t, convStore, lm, streamingService, nil)
			tt.fail(c, convStore, lm)

			require.Error(t, c.HandleToolResult(context.Background(), testRequesterID, post, channel, []string{"tool-use-1"}))
			require.NoError(t, c.HandleToolResult(context.Background(), testRequesterID, post, channel, []string{"tool-use-1"}))
			streamingService.waitForStreaming()

			assert.Len(t, lm.requests, 1, "the retry must stream the follow-up")
			turns, err := convStore.GetTurnsForConversation(conv.ID)
			require.NoError(t, err)
			for _, turn := range turns {
				if turn.ID != "assistant-turn" && turn.ID != "result-turn" {
					continue
				}
				blocks, err := conversation.UnmarshalBlocks(turn.Content)
				require.NoError(t, err)
				require.NotNil(t, blocks[0].Shared)
				assert.True(t, *blocks[0].Shared, "turn %s must carry the share", turn.ID)
			}
		})
	}
}

// A share decides only the clicked round. Tool call IDs repeat across rounds,
// so an earlier round holding a result for the clicked call's ID, on another
// post or on the clicked one, keeps its own decision, and its private output
// never reaches the channel-visible follow-up.
func TestHandleToolResultSharesOnlyTheClickedRound(t *testing.T) {
	const (
		clickedPostID  = "approval-post-id"
		earlierPostID  = "earlier-post-id"
		questionPostID = "second-question-post-id"
		earlierOutput  = "earlier private output"
		clickedOutput  = "clicked round output"
	)
	keptPrivateAt := int64(1000)
	tests := []struct {
		name string
		// earlierAnchor is the post the earlier round is anchored to; nil
		// when it was an earlier round of the clicked post, since demoted.
		earlierAnchor *string
		// earlierRun and clickedRun are the RunPostID of each round's
		// results; nil for rows written before runs were recorded.
		earlierRun        *string
		clickedRun        *string
		earlierDecidedAt  *int64
		questionInBetween bool
	}{
		{
			name:              "a result kept private on an earlier post",
			earlierAnchor:     new(earlierPostID),
			earlierRun:        new(earlierPostID),
			clickedRun:        new(clickedPostID),
			earlierDecidedAt:  &keptPrivateAt,
			questionInBetween: true,
		},
		{
			name:              "an undecided result on an earlier post",
			earlierAnchor:     new(earlierPostID),
			earlierRun:        new(earlierPostID),
			clickedRun:        new(clickedPostID),
			questionInBetween: true,
		},
		{
			name:             "a result kept private in an earlier round of the clicked post",
			earlierRun:       new(clickedPostID),
			clickedRun:       new(clickedPostID),
			earlierDecidedAt: &keptPrivateAt,
		},
		{
			name:              "an undecided result on an earlier post written before runs were recorded",
			earlierAnchor:     new(earlierPostID),
			questionInBetween: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			convStore, conv := loadedStateConversationStore()
			callContent, err := json.Marshal([]conversation.ContentBlock{{
				Type: conversation.BlockTypeToolUse, ID: "tool-use-1", Name: "jira__get_issue",
				Input: json.RawMessage(`{}`), Status: conversation.StatusSuccess, Shared: new(false),
			}})
			require.NoError(t, err)
			result := func(output string, decidedAt *int64) json.RawMessage {
				content, marshalErr := json.Marshal([]conversation.ContentBlock{{
					Type: conversation.BlockTypeToolResult, ToolUseID: "tool-use-1", Content: output,
					Status: conversation.StatusSuccess, Shared: new(false), DecidedAt: decidedAt,
				}})
				require.NoError(t, marshalErr)
				return content
			}

			earlierAnchor := store.Turn{ID: "earlier-anchor", ConversationID: conv.ID, Role: "assistant", Content: callContent, Sequence: 1, PostID: tt.earlierAnchor}
			if tt.earlierAnchor == nil {
				earlierAnchor.RunPostID = new(clickedPostID)
			}
			turns := []store.Turn{
				earlierAnchor,
				{ID: "earlier-result", ConversationID: conv.ID, Role: "tool_result", Content: result(earlierOutput, tt.earlierDecidedAt), Sequence: 2, RunPostID: tt.earlierRun},
				{ID: "assistant-turn", ConversationID: conv.ID, Role: "assistant", Content: callContent, Sequence: 4, PostID: new(clickedPostID)},
				{ID: "result-turn", ConversationID: conv.ID, Role: "tool_result", Content: result(clickedOutput, nil), Sequence: 5, RunPostID: tt.clickedRun},
			}
			if tt.questionInBetween {
				turns = append(turns, store.Turn{ID: "question-turn", ConversationID: conv.ID, Role: "user", Content: json.RawMessage(`[]`), Sequence: 3, PostID: new(questionPostID)})
			}
			for _, turn := range turns {
				require.NoError(t, convStore.CreateTurn(&turn))
			}

			post := &model.Post{Id: clickedPostID, UserId: "bot-id", ChannelId: "channel-id"}
			post.AddProp(streaming.ConversationIDProp, conv.ID)
			channel := &model.Channel{Id: "channel-id", TeamId: "team-id", Type: model.ChannelTypeOpen}
			lm := &loadedStateLLM{}
			streamingService := &loadedStateStreamingService{}
			c := newClaimTestConversations(t, convStore, lm, streamingService, nil)
			c.mmClient.(*mocks.MockClient).On("GetPost", questionPostID).Maybe().Return(&model.Post{Id: questionPostID, UserId: testRequesterID}, nil)

			require.NoError(t, c.HandleToolResult(t.Context(), testRequesterID, post, channel, []string{"tool-use-1"}))
			streamingService.waitForStreaming()

			saved, err := convStore.GetTurnsForConversation(conv.ID)
			require.NoError(t, err)
			blockOf := func(id string) conversation.ContentBlock {
				for _, turn := range saved {
					if turn.ID != id {
						continue
					}
					blocks, unmarshalErr := conversation.UnmarshalBlocks(turn.Content)
					require.NoError(t, unmarshalErr)
					require.Len(t, blocks, 1)
					return blocks[0]
				}
				require.Failf(t, "turn not found", "turn %s", id)
				return conversation.ContentBlock{}
			}
			for _, id := range []string{"assistant-turn", "result-turn"} {
				shared := blockOf(id).Shared
				assert.True(t, shared != nil && *shared, "the clicked round's %s is shared", id)
			}
			assert.NotNil(t, blockOf("result-turn").DecidedAt, "the clicked round's decision is recorded")
			for _, id := range []string{"earlier-anchor", "earlier-result"} {
				shared := blockOf(id).Shared
				assert.True(t, shared != nil && !*shared, "the earlier round's %s stays private", id)
			}
			assert.Equal(t, tt.earlierDecidedAt, blockOf("earlier-result").DecidedAt, "the earlier round keeps its own decision")

			require.Len(t, lm.requests, 1, "the share streams the follow-up")
			request, err := json.Marshal(lm.requests[0].Posts)
			require.NoError(t, err)
			assert.Contains(t, string(request), clickedOutput)
			assert.NotContains(t, string(request), earlierOutput, "the earlier round's private output must not reach the channel follow-up")
		})
	}
}

// Concurrent share clicks must record the decision and stream the
// channel-visible follow-up once.
func TestHandleToolResultStreamsFollowUpOnceUnderConcurrentClicks(t *testing.T) {
	convStore, conv := loadedStateConversationStore()
	postID := "approval-post-id"
	seedClaimTestTurns(t, convStore, conv.ID, postID,
		[]conversation.ContentBlock{{
			Type: conversation.BlockTypeToolUse, ID: "tool-use-1", Name: "jira__get_issue",
			Input: json.RawMessage(`{}`), Status: conversation.StatusSuccess, Shared: new(false),
		}},
		[]conversation.ContentBlock{{
			Type: conversation.BlockTypeToolResult, ToolUseID: "tool-use-1",
			Content: "result", Status: conversation.StatusSuccess, Shared: new(false),
		}},
	)

	post := &model.Post{Id: postID, UserId: "bot-id"}
	post.AddProp(streaming.ConversationIDProp, conv.ID)
	channel := &model.Channel{Id: "channel-id", TeamId: "team-id", Type: model.ChannelTypeOpen}

	lm := &loadedStateLLM{}
	streamingService := &loadedStateStreamingService{}
	c := newClaimTestConversations(t, convStore, lm, streamingService, nil)

	var errs []error
	click := func() {
		errs = append(errs, c.HandleToolResult(context.Background(), testRequesterID, post, channel, []string{"tool-use-1"}))
	}
	convStore.afterTurnsRead = func(reads int) {
		if reads == decisionReadsPerRequest {
			click()
		}
	}

	click()
	streamingService.waitForStreaming()

	require.Len(t, errs, 2)
	assert.NoError(t, errs[0], "the inner click reads first and wins")
	if errs[1] != nil {
		assert.ErrorIs(t, errs[1], ErrStaleToolClick, "the outer click is refused or finds the decision recorded")
	}
	assert.Len(t, lm.requests, 1, "the follow-up must stream once")
}

// The approval card appears once the run that produced it has settled its
// turn, but that run keeps the post reserved until its tool runner exits. A
// click in that window waits for the release instead of failing; a click on a
// post a streaming run owns is refused at once.
func TestHandleToolCallWaitsForTheEarlierRunToRelease(t *testing.T) {
	// Trace correlation and policy resolution each read the turns before the
	// post is reserved.
	const readsBeforeReservation = 2

	tests := []struct {
		name            string
		turnStreaming   bool
		wantStale       bool
		wantExecutions  int
		wantTurnsReads  int
		releaseOnReread bool
	}{
		{name: "earlier run is only releasing", wantExecutions: 1, releaseOnReread: true},
		{name: "a streaming run owns the post", turnStreaming: true, wantStale: true, wantTurnsReads: readsBeforeReservation},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			convStore, conv := loadedStateConversationStore()
			postID := "approval-post-id"
			status := conversation.StatusPending
			if tt.turnStreaming {
				status = conversation.StatusAccepted
			}
			seedClaimTestTurns(t, convStore, conv.ID, postID, []conversation.ContentBlock{{
				Type: conversation.BlockTypeToolUse, ID: "tool-use-1", Name: "jira__get_issue",
				Input: json.RawMessage(`{}`), Status: status, Shared: new(false),
			}}, nil)
			if tt.turnStreaming {
				swapped, err := convStore.TransitionTurnStatus("assistant-turn", "", store.TurnStatusStreaming)
				require.NoError(t, err)
				require.True(t, swapped)
			}

			post := &model.Post{Id: postID, UserId: "bot-id"}
			post.AddProp(streaming.ConversationIDProp, conv.ID)
			channel := &model.Channel{Id: "channel-id", TeamId: "team-id", Type: model.ChannelTypeOpen}

			executions := 0
			c := newClaimTestConversations(t, convStore, &loadedStateLLM{}, &loadedStateStreamingService{},
				func(context.Context, *llm.Context, llm.ToolArgumentGetter) (string, error) {
					executions++
					return "result", nil
				})

			earlierRun, err := c.postRuns().Acquire(context.Background(), postID)
			require.NoError(t, err)
			releaseEarlierRun := earlierRun.Close
			released := false
			totalReads := 0
			convStore.afterTurnsRead = func(reads int) {
				totalReads = reads
				if tt.releaseOnReread && reads > readsBeforeReservation && !released {
					released = true
					releaseEarlierRun()
				}
			}
			t.Cleanup(func() {
				if !released {
					releaseEarlierRun()
				}
			})

			err = c.HandleToolCall(context.Background(), testRequesterID, post, channel, []string{"tool-use-1"}, nil)

			if tt.wantStale {
				require.ErrorIs(t, err, ErrStaleToolClick)
				assert.Equal(t, tt.wantTurnsReads, totalReads, "a click on a post a streaming run owns must not wait")
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.wantExecutions, executions)
		})
	}
}

// anchorNewRound moves the post's anchor from the seeded round to a newer
// one, as a follow-up stream does.
func anchorNewRound(t *testing.T, convStore *loadedStateFlowStore, convID, postID string, assistant, results []conversation.ContentBlock) {
	t.Helper()
	require.NoError(t, convStore.UpdateTurnPostID("assistant-turn", nil))
	content, err := json.Marshal(assistant)
	require.NoError(t, err)
	require.NoError(t, convStore.CreateTurnAutoSequence(&store.Turn{
		ID: "assistant-turn-2", ConversationID: convID, PostID: &postID, Role: "assistant", Content: content,
		Status: store.TurnStatusComplete,
	}))
	if results == nil {
		return
	}
	content, err = json.Marshal(results)
	require.NoError(t, err)
	require.NoError(t, convStore.CreateTurnAutoSequence(&store.Turn{
		ID: "result-turn-2", ConversationID: convID, Role: "tool_result", Content: content, RunPostID: &postID,
	}))
}

// A click decides the round it was made on. One that arrives once a newer
// round is anchored to the post, even a round that reuses the clicked call's
// ID, or that names a call not awaiting a decision in its round, is refused
// as stale and changes nothing.
func TestToolDecisionRefusesStaleClicks(t *testing.T) {
	// Trace correlation and policy resolution each read the turns before the
	// post is acquired.
	const readsBeforeAcquire = 2
	const postID = "approval-post-id"
	pendingCall := conversation.ContentBlock{
		Type: conversation.BlockTypeToolUse, ID: "tool-use-1", Name: "jira__get_issue",
		Input: json.RawMessage(`{}`), Status: conversation.StatusPending, Shared: new(false),
	}
	ranCall := pendingCall
	ranCall.Status = conversation.StatusSuccess
	undecidedResult := conversation.ContentBlock{
		Type: conversation.BlockTypeToolResult, ToolUseID: "tool-use-1", Content: "round result",
		Status: conversation.StatusSuccess, Shared: new(false),
	}
	approve := func(ids []string, answers map[string]mmtools.UserInteractionAnswer) func(*Conversations, *model.Post, *model.Channel) error {
		return func(c *Conversations, post *model.Post, channel *model.Channel) error {
			return c.HandleToolCall(t.Context(), testRequesterID, post, channel, ids, answers)
		}
	}

	tests := []struct {
		name string
		// round and results are the clicked round.
		round   []conversation.ContentBlock
		results []conversation.ContentBlock
		// newRound, when set, is anchored to the post while the click
		// waits for an earlier run to release it.
		newRound        []conversation.ContentBlock
		newRoundResults []conversation.ContentBlock
		click           func(*Conversations, *model.Post, *model.Channel) error
	}{
		{
			name:     "approval after a newer round reusing the call ID is pending",
			round:    []conversation.ContentBlock{pendingCall},
			newRound: []conversation.ContentBlock{pendingCall},
			click:    approve([]string{"tool-use-1"}, nil),
		},
		{
			name:            "share after a newer round reusing the call ID awaits sharing",
			round:           []conversation.ContentBlock{ranCall},
			results:         []conversation.ContentBlock{undecidedResult},
			newRound:        []conversation.ContentBlock{ranCall},
			newRoundResults: []conversation.ContentBlock{undecidedResult},
			click: func(c *Conversations, post *model.Post, channel *model.Channel) error {
				return c.HandleToolResult(t.Context(), testRequesterID, post, channel, []string{"tool-use-1"})
			},
		},
		{
			name:  "approval naming a call not in the round",
			round: []conversation.ContentBlock{pendingCall},
			click: approve([]string{"tool-use-1", "tool-use-other"}, nil),
		},
		{
			name:  "answer to a call not in the round",
			round: []conversation.ContentBlock{pendingCall},
			click: approve([]string{"tool-use-1"}, map[string]mmtools.UserInteractionAnswer{"tool-use-other": {Selected: []string{"yes"}}}),
		},
		{
			name:  "share naming a call not in the round",
			round: []conversation.ContentBlock{ranCall}, results: []conversation.ContentBlock{undecidedResult},
			click: func(c *Conversations, post *model.Post, channel *model.Channel) error {
				return c.HandleToolResult(t.Context(), testRequesterID, post, channel, []string{"tool-use-1", "tool-use-other"})
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			convStore, conv := loadedStateConversationStore()
			seedClaimTestTurns(t, convStore, conv.ID, postID, tt.round, tt.results)
			post := &model.Post{Id: postID, UserId: "bot-id", ChannelId: "channel-id"}
			post.AddProp(streaming.ConversationIDProp, conv.ID)
			channel := &model.Channel{Id: "channel-id", TeamId: "team-id", Type: model.ChannelTypeOpen}

			executions := 0
			c := newClaimTestConversations(t, convStore, &loadedStateLLM{}, &loadedStateStreamingService{},
				func(context.Context, *llm.Context, llm.ToolArgumentGetter) (string, error) {
					executions++
					return "result", nil
				})

			before, err := convStore.GetTurnsForConversation(conv.ID)
			require.NoError(t, err)
			moved := false
			if tt.newRound != nil {
				earlierRun, acquireErr := c.postRuns().Acquire(t.Context(), postID)
				require.NoError(t, acquireErr)
				t.Cleanup(earlierRun.Close)
				convStore.mu.Lock()
				readsSoFar := convStore.turnsReads
				convStore.mu.Unlock()
				convStore.afterTurnsRead = func(reads int) {
					if reads <= readsSoFar+readsBeforeAcquire || moved {
						return
					}
					moved = true
					anchorNewRound(t, convStore, conv.ID, postID, tt.newRound, tt.newRoundResults)
					var snapshotErr error
					before, snapshotErr = convStore.GetTurnsForConversation(conv.ID)
					assert.NoError(t, snapshotErr)
					earlierRun.Close()
				}
			}

			require.ErrorIs(t, tt.click(c, post, channel), ErrStaleToolClick)
			convStore.afterTurnsRead = nil
			require.Equal(t, tt.newRound != nil, moved, "a newer round is anchored only while the click waits")
			assert.Zero(t, executions)
			after, err := convStore.GetTurnsForConversation(conv.ID)
			require.NoError(t, err)
			assert.Equal(t, before, after)
		})
	}
}
