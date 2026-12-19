// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package channels

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost-plugin-agents/v2/postrun"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/toolrunner"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// inMemoryStore implements conversation.Store using in-memory maps. It provides
// just enough functionality for testing without a real database.
type inMemoryStore struct {
	conversations map[string]*store.Conversation
	turns         map[string]*store.Turn
	turnsByConv   map[string][]string // conversationID -> []turnID
}

func newInMemoryStore() *inMemoryStore {
	return &inMemoryStore{
		conversations: make(map[string]*store.Conversation),
		turns:         make(map[string]*store.Turn),
		turnsByConv:   make(map[string][]string),
	}
}

func (s *inMemoryStore) CreateConversation(conv *store.Conversation) error {
	if _, exists := s.conversations[conv.ID]; exists {
		return fmt.Errorf("conversation already exists")
	}
	s.conversations[conv.ID] = conv
	return nil
}

func (s *inMemoryStore) GetConversation(id string) (*store.Conversation, error) {
	conv, ok := s.conversations[id]
	if !ok {
		return nil, store.ErrConversationNotFound
	}
	return conv, nil
}

func (s *inMemoryStore) GetConversationIncludingArchived(id string) (*store.Conversation, error) {
	return s.GetConversation(id)
}

func (s *inMemoryStore) GetLatestConversationByThreadBotUser(rootPostID, botID, userID string) (*store.Conversation, error) {
	return s.GetConversationByThreadBotUser(rootPostID, botID, userID)
}

func (*inMemoryStore) RestoreConversation(_ string, _ int64) (*store.Conversation, error) {
	return nil, store.ErrConversationNotFound
}

func (s *inMemoryStore) GetConversationByThreadBotUser(_, _, _ string) (*store.Conversation, error) {
	return nil, store.ErrConversationNotFound
}

func (s *inMemoryStore) RenameConversation(id, title string) (bool, error) {
	conv, ok := s.conversations[id]
	if !ok || conv.DeleteAt != 0 {
		return false, nil
	}
	conv.Title = title
	return true, nil
}

func (s *inMemoryStore) SetConversationTitleIfUnset(id, title string) (bool, error) {
	conv, ok := s.conversations[id]
	if !ok || conv.Title != "" || conv.DeleteAt != 0 {
		return false, nil
	}
	conv.Title = title
	return true, nil
}

func (s *inMemoryStore) UpdateConversationRootPostID(id string, rootPostID string) error {
	conv, ok := s.conversations[id]
	if !ok {
		return store.ErrConversationNotFound
	}
	conv.RootPostID = &rootPostID
	return nil
}

func (s *inMemoryStore) CreateTurn(turn *store.Turn) error {
	s.turns[turn.ID] = turn
	s.turnsByConv[turn.ConversationID] = append(s.turnsByConv[turn.ConversationID], turn.ID)
	return nil
}

func (s *inMemoryStore) CreateTurnAutoSequence(turn *store.Turn) error {
	maxSeq, _ := s.GetMaxSequenceForConversation(turn.ConversationID)
	turn.Sequence = maxSeq + 1
	return s.CreateTurn(turn)
}

func (s *inMemoryStore) GetTurnsForConversation(conversationID string) ([]store.Turn, error) {
	ids := s.turnsByConv[conversationID]
	turns := make([]store.Turn, 0, len(ids))
	for _, id := range ids {
		if t, ok := s.turns[id]; ok {
			turns = append(turns, *t)
		}
	}
	return turns, nil
}

func (s *inMemoryStore) UpdateTurnContent(id string, content json.RawMessage) error {
	turn, ok := s.turns[id]
	if !ok {
		return fmt.Errorf("turn not found")
	}
	turn.Content = content
	return nil
}

func (s *inMemoryStore) CompareAndSwapTurnContent(id string, expected, content json.RawMessage) (bool, error) {
	turn, ok := s.turns[id]
	if !ok || !bytes.Equal(turn.Content, expected) {
		return false, nil
	}
	turn.Content = content
	return true, nil
}

func (s *inMemoryStore) CompareAndSwapTurnContentAndStatus(id string, expectedContent json.RawMessage, expectedStatus string, content json.RawMessage, status string) (bool, error) {
	t, ok := s.turns[id]
	if !ok || t.Status != expectedStatus || !bytes.Equal(t.Content, expectedContent) {
		return false, nil
	}
	t.Content = content
	t.Status = status
	return true, nil
}

func (s *inMemoryStore) TouchStreamingTurn(id string) (bool, error) {
	t, ok := s.turns[id]
	return ok && t.Status == store.TurnStatusStreaming, nil
}

func (s *inMemoryStore) TransitionTurnStatus(id, from, to string) (bool, error) {
	t, ok := s.turns[id]
	if !ok || t.Status != from {
		return false, nil
	}
	t.Status = to
	return true, nil
}

func (s *inMemoryStore) UpdateTurnTokens(id string, tokensIn, tokensOut int64) error {
	turn, ok := s.turns[id]
	if !ok {
		return fmt.Errorf("turn not found")
	}
	turn.TokensIn = tokensIn
	turn.TokensOut = tokensOut
	return nil
}

func (s *inMemoryStore) GetTurnByPostID(postID string) (*store.Turn, error) {
	for _, t := range s.turns {
		if t.PostID != nil && *t.PostID == postID {
			c := *t
			return &c, nil
		}
	}
	return nil, nil
}

func (s *inMemoryStore) UpdateTurnPostID(id string, postID *string) error {
	turn, ok := s.turns[id]
	if !ok {
		return fmt.Errorf("turn not found")
	}
	turn.PostID = postID
	return nil
}

func (s *inMemoryStore) DeleteResponseTurns(conversationID, postID string) error {
	anchorSeq := -1
	for _, id := range s.turnsByConv[conversationID] {
		t, ok := s.turns[id]
		if !ok {
			continue
		}
		if t.Role == "assistant" && t.PostID != nil && *t.PostID == postID {
			anchorSeq = t.Sequence
			break
		}
	}
	if anchorSeq < 0 {
		return nil
	}
	userSeq := 0
	for _, id := range s.turnsByConv[conversationID] {
		t, ok := s.turns[id]
		if !ok {
			continue
		}
		if t.Role == "user" && t.Sequence < anchorSeq && t.Sequence > userSeq {
			userSeq = t.Sequence
		}
	}
	keep := s.turnsByConv[conversationID][:0]
	for _, id := range s.turnsByConv[conversationID] {
		t, ok := s.turns[id]
		if !ok {
			continue
		}
		if t.Sequence > userSeq && t.Sequence <= anchorSeq {
			delete(s.turns, id)
			continue
		}
		keep = append(keep, id)
	}
	s.turnsByConv[conversationID] = keep
	return nil
}

func (s *inMemoryStore) GetMaxSequenceForConversation(conversationID string) (int, error) {
	maxSeq := 0
	for _, id := range s.turnsByConv[conversationID] {
		if t, ok := s.turns[id]; ok && t.Sequence > maxSeq {
			maxSeq = t.Sequence
		}
	}
	return maxSeq, nil
}

// testBotLookup implements conversation.BotLookup for tests.
type testBotLookup struct {
	botUserIDs map[string]bool
}

func (b *testBotLookup) IsAnyBot(userID string) bool {
	return b.botUserIDs[userID]
}

func (b *testBotLookup) GetBotConfigByID(string) (bool, int64, bool) {
	return false, 0, false
}

// fakeLLM implements llm.LanguageModel for tests. It returns a sequence of
// pre-configured streams, one per call to ChatCompletion.
type fakeLLM struct {
	calls    [][]llm.TextStreamEvent // events to return per call
	requests []llm.CompletionRequest
	callIdx  int
}

func (f *fakeLLM) ChatCompletion(_ context.Context, request llm.CompletionRequest, _ ...llm.LanguageModelOption) (*llm.TextStreamResult, error) {
	if f.callIdx >= len(f.calls) {
		return nil, fmt.Errorf("unexpected call #%d to ChatCompletion", f.callIdx)
	}
	f.requests = append(f.requests, request)
	events := f.calls[f.callIdx]
	f.callIdx++
	ch := make(chan llm.TextStreamEvent, len(events))
	for _, e := range events {
		ch <- e
	}
	close(ch)
	return &llm.TextStreamResult{Stream: ch}, nil
}

func (f *fakeLLM) ChatCompletionNoStream(_ context.Context, _ llm.CompletionRequest, _ ...llm.LanguageModelOption) (string, error) {
	return "", fmt.Errorf("not implemented")
}

func (f *fakeLLM) CountTokens(_ context.Context, _ llm.CompletionRequest, _ ...llm.LanguageModelOption) (int, error) {
	return 0, llm.ErrUnsupportedTokenCount
}
func (f *fakeLLM) InputTokenLimit() int  { return 100000 }
func (f *fakeLLM) OutputTokenLimit() int { return 8192 }

// leaseKV is an in-memory plugin KV store for post leases.
type leaseKV struct {
	mu   sync.Mutex
	data map[string]any
}

func (k *leaseKV) KVCompareAndSetWithExpiry(key string, oldValue, newValue any, _ time.Duration) (bool, error) {
	return k.KVCompareAndSet(key, oldValue, newValue)
}

func (k *leaseKV) KVCompareAndSet(key string, oldValue, newValue any) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.data == nil {
		k.data = map[string]any{}
	}
	current, held := k.data[key]
	switch {
	case oldValue == nil && held, oldValue != nil && current != oldValue:
		return false, nil
	case newValue == nil:
		delete(k.data, key)
	default:
		k.data[key] = newValue
	}
	return true, nil
}

// set stores value under key, as another run taking the lease does.
func (k *leaseKV) set(key string, value any) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.data[key] = value
}

func (k *leaseKV) LogWarn(string, ...any) {}

// localStreams is a node with no other stream on the post.
type localStreams struct{}

func (localStreams) GetStreamingContext(ctx context.Context, _ string) (context.Context, error) {
	return ctx, nil
}

func (localStreams) FinishStreaming(string) {}

// makeTool creates a minimal llm.Tool with a simple resolver for testing.
func makeTool(name, result string) llm.Tool {
	return llm.Tool{
		Name:        name,
		Description: "test tool",
		Resolver: func(_ context.Context, _ *llm.Context, argsGetter llm.ToolArgumentGetter) (string, error) {
			return result, nil
		},
	}
}

// makeToolWithError creates a tool whose resolver always returns an error.
func makeToolWithError(name, errMsg string) llm.Tool {
	return llm.Tool{
		Name:        name,
		Description: "test tool that errors",
		Resolver: func(_ context.Context, _ *llm.Context, _ llm.ToolArgumentGetter) (string, error) {
			return "", fmt.Errorf("%s", errMsg)
		},
	}
}

func makeChannelIDCaptureTool(name, result string, captured *string) llm.Tool {
	return llm.Tool{
		Name:         name,
		Description:  "test channel tool",
		ServerOrigin: mcp.EmbeddedClientKey,
		Resolver: func(_ context.Context, _ *llm.Context, argsGetter llm.ToolArgumentGetter) (string, error) {
			var args struct {
				ChannelID string `json:"channel_id"`
			}
			if err := argsGetter(&args); err != nil {
				return "", err
			}
			*captured = args.ChannelID
			return result, nil
		},
	}
}

func testToolNames(store *llm.ToolStore) []string {
	if store == nil {
		return nil
	}
	tools := store.GetTools()
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestRequiredEmbeddedToolByExactOrBareNameIgnoresSameNameNonEmbedded(t *testing.T) {
	tools := llm.NewToolStore()
	tools.AddTools([]llm.Tool{
		makeTool("read_channel", "remote posts"),
		makeChannelIDCaptureTool("mattermost__read_channel", "embedded posts", new(string)),
	})

	tool, ok := requiredEmbeddedToolByExactOrBareName(tools, "read_channel")
	require.True(t, ok)
	require.Equal(t, "read_channel", tool.Name)
	require.Equal(t, mcp.EmbeddedClientKey, tool.ServerOrigin)

	remoteOnly := llm.NewToolStore()
	remoteOnly.AddTools([]llm.Tool{makeTool("read_channel", "remote posts")})
	_, ok = requiredEmbeddedToolByExactOrBareName(remoteOnly, "read_channel")
	require.False(t, ok)
}

// textStreamEvents creates a simple text+end event sequence.
func textStreamEvents(text string) []llm.TextStreamEvent {
	return []llm.TextStreamEvent{
		{Type: llm.EventTypeText, Value: text},
		{Type: llm.EventTypeUsage, Value: llm.TokenUsage{InputTokens: 100, OutputTokens: 50}},
		{Type: llm.EventTypeEnd},
	}
}

// toolCallStreamEvents creates events that include a tool call, usage, then end.
func toolCallStreamEvents(toolCallID, toolName string, args json.RawMessage) []llm.TextStreamEvent {
	return []llm.TextStreamEvent{
		{Type: llm.EventTypeToolCalls, Value: []llm.ToolCall{
			{ID: toolCallID, Name: toolName, Arguments: args},
		}},
		{Type: llm.EventTypeUsage, Value: llm.TokenUsage{InputTokens: 200, OutputTokens: 80}},
		{Type: llm.EventTypeEnd},
	}
}

func setupConvSvc(s *inMemoryStore) *conversation.Service {
	bots := &testBotLookup{botUserIDs: map[string]bool{}}
	return conversation.NewService(s, nil, nil, bots)
}

func TestAnalyzeChannelBindsNamespacedToolsAsBareAliases(t *testing.T) {
	promptsObj, err := llm.NewPrompts(prompts.PromptsFolder)
	require.NoError(t, err)

	memStore := newInMemoryStore()
	convSvc := setupConvSvc(memStore)
	fakeLM := &fakeLLM{
		calls: [][]llm.TextStreamEvent{
			toolCallStreamEvents("tc1", "read_channel", json.RawMessage(`{"channel_id":"attacker-controlled"}`)),
			textStreamEvents("Bound summary."),
		},
	}

	var readChannelID string
	var getChannelInfoID string
	tools := llm.NewToolStore()
	tools.AddTools([]llm.Tool{
		makeChannelIDCaptureTool("mattermost__read_channel", "posts", &readChannelID),
		makeChannelIDCaptureTool("mattermost__get_channel_info", "info", &getChannelInfoID),
		makeTool("unrelated", "should not be exposed"),
	})

	ctx := llm.NewContext()
	ctx.Channel = &model.Channel{Id: "chanBound", DisplayName: "Bound Channel", Type: model.ChannelTypeOpen}
	ctx.RequestingUser = &model.User{Id: "user-bound"}
	ctx.Tools = tools

	ch := New(fakeLM, toolrunner.Limits{}, promptsObj, nil, convSvc)
	result, err := ch.AnalyzeChannel(context.Background(), ctx, "chanBound", "user-bound", "bot-bound", map[string]any{"AnalysisType": "summary"})
	require.NoError(t, err)
	require.NotNil(t, result)

	text, err := result.Stream.ReadAll()
	require.NoError(t, err)
	require.Equal(t, "Bound summary.", text)
	require.Equal(t, "chanBound", readChannelID)
	require.Empty(t, getChannelInfoID)
	require.NotEmpty(t, fakeLM.requests)
	require.NotEmpty(t, fakeLM.requests[0].Posts)
	require.Equal(t, llm.PostRoleSystem, fakeLM.requests[0].Posts[0].Role)
	assert.Contains(t, fakeLM.requests[0].Posts[0].Message, "read_channel tool")
	assert.NotContains(t, fakeLM.requests[0].Posts[0].Message, "search_tools(query)")
	assert.NotContains(t, fakeLM.requests[0].Posts[0].Message, "load_tool(name)")
	require.ElementsMatch(t, []string{"read_channel", "get_channel_info"}, testToolNames(fakeLM.requests[0].Context.Tools))
	for _, tool := range fakeLM.requests[0].Context.Tools.GetTools() {
		require.Equal(t, mcp.EmbeddedClientKey, tool.ServerOrigin)
	}
}

func TestAnalyzeChannelAndInterval(t *testing.T) {
	tests := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "AnalyzeChannel creates conversation with tool turns and returns result",
			run: func(t *testing.T) {
				memStore := newInMemoryStore()
				convSvc := setupConvSvc(memStore)

				// LLM: first call returns tool call, second call returns text.
				fakeLM := &fakeLLM{
					calls: [][]llm.TextStreamEvent{
						toolCallStreamEvents("tc1", "read_channel", json.RawMessage(`{}`)),
						textStreamEvents("Here is the summary."),
					},
				}

				tools := llm.NewToolStore()
				tools.AddTools([]llm.Tool{
					makeTool("read_channel", "channel posts here"),
					makeTool("get_channel_info", "channel info here"),
				})

				ctx := llm.NewContext()
				ctx.Channel = &model.Channel{Id: "chan123", DisplayName: "Test Channel"}
				ctx.RequestingUser = &model.User{Id: "user1"}
				ctx.Tools = tools

				ch := New(fakeLM, toolrunner.Limits{}, nil, nil, convSvc)
				result, err := ch.AnalyzeChannelWithRequest(context.Background(), ctx, "user1", "bot1", "test system prompt", "test user prompt", "summary")
				require.NoError(t, err)
				require.NotNil(t, result)
				assert.NotEmpty(t, result.ConversationID)

				// Read stream to completion.
				text, err := result.Stream.ReadAll()
				require.NoError(t, err)
				assert.Equal(t, "Here is the summary.", text)

				// Verify conversation was created.
				conv, err := memStore.GetConversation(result.ConversationID)
				require.NoError(t, err)
				assert.Equal(t, llm.OperationChannelSummary, conv.Operation)
				assert.Equal(t, "user1", conv.UserID)
				assert.Equal(t, "bot1", conv.BotID)
				// Channel analysis is DM-delivered and personal, so the
				// conversation must be owner-only (no ChannelID). This
				// gates GET /conversations/{id} into the threadless
				// (owner-only) branch rather than channel-membership.
				assert.Nil(t, conv.ChannelID, "channel analysis conversation must be owner-only")

				// Verify turns: user(1) + assistant-tool(2) + tool-result(3) = 3 turns.
				turns, err := memStore.GetTurnsForConversation(result.ConversationID)
				require.NoError(t, err)
				require.Len(t, turns, 3)

				assert.Equal(t, "user", turns[0].Role)
				assert.Equal(t, 1, turns[0].Sequence)

				assert.Equal(t, "assistant", turns[1].Role)
				assert.Equal(t, 2, turns[1].Sequence)
				// Verify token counts on assistant tool turn.
				assert.Equal(t, int64(200), turns[1].TokensIn)
				assert.Equal(t, int64(80), turns[1].TokensOut)

				assert.Equal(t, "tool_result", turns[2].Role)
				assert.Equal(t, 3, turns[2].Sequence)

				// Verify tool result content is shared.
				var resultBlocks []conversation.ContentBlock
				err = json.Unmarshal(turns[2].Content, &resultBlocks)
				require.NoError(t, err)
				require.Len(t, resultBlocks, 1)
				assert.Equal(t, conversation.BlockTypeToolResult, resultBlocks[0].Type)
				require.NotNil(t, resultBlocks[0].Shared)
				assert.True(t, *resultBlocks[0].Shared)
			},
		},
		{
			name: "Interval creates conversation without tools",
			run: func(t *testing.T) {
				memStore := newInMemoryStore()
				convSvc := setupConvSvc(memStore)

				fakeLM := &fakeLLM{
					calls: [][]llm.TextStreamEvent{
						textStreamEvents("Here is the interval summary."),
					},
				}

				// Interval needs prompts and a client for post fetching.
				// Use a minimal setup that bypasses prompt formatting by
				// pre-populating the context parameters.
				ctx := llm.NewContext()
				ctx.Channel = &model.Channel{Id: "chan456", DisplayName: "Interval Channel"}
				ctx.RequestingUser = &model.User{Id: "user2"}

				ch := New(fakeLM, toolrunner.Limits{}, nil, nil, convSvc)

				// Call IntervalWithRequest directly to avoid needing real
				// post-fetching infrastructure.
				result, err := ch.IntervalWithRequest(
					context.Background(),
					ctx,
					"user2",
					"bot2",
					"formatted system prompt",
					"formatted user prompt",
					"summarize_channel_range_system",
				)
				require.NoError(t, err)
				require.NotNil(t, result)
				assert.NotEmpty(t, result.ConversationID)

				text, err := result.Stream.ReadAll()
				require.NoError(t, err)
				assert.Equal(t, "Here is the interval summary.", text)

				conv, err := memStore.GetConversation(result.ConversationID)
				require.NoError(t, err)
				assert.Equal(t, llm.OperationChannelInterval, conv.Operation)
				assert.Equal(t, "user2", conv.UserID)
				assert.Equal(t, "bot2", conv.BotID)
				assert.Nil(t, conv.ChannelID, "interval conversation must be owner-only")

				// Verify turns: just user(1). No tool turns.
				turns, err := memStore.GetTurnsForConversation(result.ConversationID)
				require.NoError(t, err)
				require.Len(t, turns, 1)
				assert.Equal(t, "user", turns[0].Role)
			},
		},
		{
			name: "AnalyzeChannel with multiple tool rounds writes sequential turns",
			run: func(t *testing.T) {
				memStore := newInMemoryStore()
				convSvc := setupConvSvc(memStore)

				// LLM: tool call -> tool call -> text.
				fakeLM := &fakeLLM{
					calls: [][]llm.TextStreamEvent{
						toolCallStreamEvents("tc1", "read_channel", json.RawMessage(`{}`)),
						toolCallStreamEvents("tc2", "get_channel_info", json.RawMessage(`{}`)),
						textStreamEvents("Final analysis."),
					},
				}

				tools := llm.NewToolStore()
				tools.AddTools([]llm.Tool{
					makeTool("read_channel", "posts data"),
					makeTool("get_channel_info", "info data"),
				})

				ctx := llm.NewContext()
				ctx.Channel = &model.Channel{Id: "chan789", DisplayName: "Multi-tool Channel"}
				ctx.RequestingUser = &model.User{Id: "user3"}
				ctx.Tools = tools

				ch := New(fakeLM, toolrunner.Limits{}, nil, nil, convSvc)
				result, err := ch.AnalyzeChannelWithRequest(context.Background(), ctx, "user3", "bot3", "test system prompt", "test user prompt", "deep_analysis")
				require.NoError(t, err)

				text, err := result.Stream.ReadAll()
				require.NoError(t, err)
				assert.Equal(t, "Final analysis.", text)

				// Turns: user(1) + 2*(assistant+tool_result) = 5 turns.
				turns, err := memStore.GetTurnsForConversation(result.ConversationID)
				require.NoError(t, err)
				require.Len(t, turns, 5)

				// Verify sequential sequence numbers.
				assert.Equal(t, 1, turns[0].Sequence) // user
				assert.Equal(t, 2, turns[1].Sequence) // assistant tool round 1
				assert.Equal(t, 3, turns[2].Sequence) // tool_result round 1
				assert.Equal(t, 4, turns[3].Sequence) // assistant tool round 2
				assert.Equal(t, 5, turns[4].Sequence) // tool_result round 2
			},
		},
		{
			name: "AnalyzeChannel whose run lost its post saves no tool rounds",
			run: func(t *testing.T) {
				memStore := newInMemoryStore()
				convSvc := setupConvSvc(memStore)
				fakeLM := &fakeLLM{
					calls: [][]llm.TextStreamEvent{
						toolCallStreamEvents("tc1", "read_channel", json.RawMessage(`{}`)),
						toolCallStreamEvents("tc2", "get_channel_info", json.RawMessage(`{}`)),
					},
				}
				// The second round's tool ignores cancellation, so the loop
				// ends after the run lost its post.
				secondTool := make(chan struct{})
				finishTool := make(chan struct{})
				slowTool := makeTool("get_channel_info", "info data")
				slowTool.Resolver = func(context.Context, *llm.Context, llm.ToolArgumentGetter) (string, error) {
					close(secondTool)
					<-finishTool
					return "info data", nil
				}
				tools := llm.NewToolStore()
				tools.AddTools([]llm.Tool{makeTool("read_channel", "posts data"), slowTool})
				ctx := llm.NewContext()
				ctx.Channel = &model.Channel{Id: "chan-lost", DisplayName: "Lost Channel"}
				ctx.RequestingUser = &model.User{Id: "user5"}
				ctx.Tools = tools

				kv := &leaseKV{}
				run, err := postrun.New(kv, localStreams{}).WithTiming(5*time.Second, time.Millisecond).Acquire(context.Background(), "analysis-post")
				require.NoError(t, err)
				defer run.Close()
				client := mocks.NewMockClient(t)
				client.On("LogWarn", mock.Anything, mock.Anything, mock.Anything).Maybe().Return()

				ch := New(fakeLM, toolrunner.Limits{}, nil, client, convSvc)
				result, err := ch.AnalyzeChannelWithRequest(run.Ctx, ctx, "user5", "bot5", "test system prompt", "test user prompt", "summary")
				require.NoError(t, err)
				// The loop runs as its stream is read.
				go func() { _, _ = result.Stream.ReadAll() }()
				select {
				case <-secondTool:
				case <-time.After(5 * time.Second):
					close(finishTool)
					require.FailNow(t, "the second tool round never started")
				}
				kv.set(postrun.KeyPrefix+"analysis-post", "other-run")
				require.Eventually(t, run.Lost, 5*time.Second, time.Millisecond, "the run never found its reservation taken")
				close(finishTool)
				<-result.Done

				turns, err := memStore.GetTurnsForConversation(result.ConversationID)
				require.NoError(t, err)
				require.Len(t, turns, 1, "only the request is saved")
				assert.Equal(t, "user", turns[0].Role)
			},
		},
		{
			name: "AnalyzeChannel tool execution error records error in tool result",
			run: func(t *testing.T) {
				memStore := newInMemoryStore()
				convSvc := setupConvSvc(memStore)

				// LLM: tool call that will error -> then text response.
				fakeLM := &fakeLLM{
					calls: [][]llm.TextStreamEvent{
						toolCallStreamEvents("tc1", "read_channel", json.RawMessage(`{}`)),
						textStreamEvents("Summary despite error."),
					},
				}

				tools := llm.NewToolStore()
				tools.AddTools([]llm.Tool{
					makeToolWithError("read_channel", "connection refused"),
					makeTool("get_channel_info", "info"),
				})

				ctx := llm.NewContext()
				ctx.Channel = &model.Channel{Id: "chanErr", DisplayName: "Error Channel"}
				ctx.RequestingUser = &model.User{Id: "user4"}
				ctx.Tools = tools

				ch := New(fakeLM, toolrunner.Limits{}, nil, nil, convSvc)
				result, err := ch.AnalyzeChannelWithRequest(context.Background(), ctx, "user4", "bot4", "test system prompt", "test user prompt", "summary")
				require.NoError(t, err)

				text, err := result.Stream.ReadAll()
				require.NoError(t, err)
				assert.Equal(t, "Summary despite error.", text)

				// Verify tool result turn has error status.
				turns, err := memStore.GetTurnsForConversation(result.ConversationID)
				require.NoError(t, err)
				require.Len(t, turns, 3) // user + assistant-tool + tool-result

				var resultBlocks []conversation.ContentBlock
				err = json.Unmarshal(turns[2].Content, &resultBlocks)
				require.NoError(t, err)
				require.Len(t, resultBlocks, 1)
				assert.Equal(t, conversation.StatusError, resultBlocks[0].Status)
				assert.Contains(t, resultBlocks[0].Content, "connection refused")
			},
		},
		{
			name: "AnalyzeChannel no tool calls returns result directly",
			run: func(t *testing.T) {
				memStore := newInMemoryStore()
				convSvc := setupConvSvc(memStore)

				// LLM returns text without tool calls.
				fakeLM := &fakeLLM{
					calls: [][]llm.TextStreamEvent{
						textStreamEvents("Direct answer."),
					},
				}

				tools := llm.NewToolStore()
				tools.AddTools([]llm.Tool{
					makeTool("read_channel", "posts"),
					makeTool("get_channel_info", "info"),
				})

				ctx := llm.NewContext()
				ctx.Channel = &model.Channel{Id: "chanDirect", DisplayName: "Direct Channel"}
				ctx.RequestingUser = &model.User{Id: "user5"}
				ctx.Tools = tools

				ch := New(fakeLM, toolrunner.Limits{}, nil, nil, convSvc)
				result, err := ch.AnalyzeChannelWithRequest(context.Background(), ctx, "user5", "bot5", "test system prompt", "test user prompt", "summary")
				require.NoError(t, err)

				text, err := result.Stream.ReadAll()
				require.NoError(t, err)
				assert.Equal(t, "Direct answer.", text)

				// Only user turn, no tool turns.
				turns, err := memStore.GetTurnsForConversation(result.ConversationID)
				require.NoError(t, err)
				require.Len(t, turns, 1)
				assert.Equal(t, "user", turns[0].Role)
			},
		},
		{
			name: "AnalyzeChannel token tracking through tool rounds",
			run: func(t *testing.T) {
				memStore := newInMemoryStore()
				convSvc := setupConvSvc(memStore)

				fakeLM := &fakeLLM{
					calls: [][]llm.TextStreamEvent{
						// Tool round with specific usage.
						{
							{Type: llm.EventTypeToolCalls, Value: []llm.ToolCall{
								{ID: "tc1", Name: "read_channel", Arguments: json.RawMessage(`{}`)},
							}},
							{Type: llm.EventTypeUsage, Value: llm.TokenUsage{InputTokens: 500, OutputTokens: 150}},
							{Type: llm.EventTypeEnd},
						},
						// Final response with different usage.
						{
							{Type: llm.EventTypeText, Value: "Token tracked summary."},
							{Type: llm.EventTypeUsage, Value: llm.TokenUsage{InputTokens: 800, OutputTokens: 300}},
							{Type: llm.EventTypeEnd},
						},
					},
				}

				tools := llm.NewToolStore()
				tools.AddTools([]llm.Tool{makeTool("read_channel", "data")})

				ctx := llm.NewContext()
				ctx.Channel = &model.Channel{Id: "chanTokens", DisplayName: "Token Channel"}
				ctx.RequestingUser = &model.User{Id: "user6"}
				ctx.Tools = tools

				ch := New(fakeLM, toolrunner.Limits{}, nil, nil, convSvc)
				result, err := ch.AnalyzeChannelWithRequest(context.Background(), ctx, "user6", "bot6", "test system prompt", "test user prompt", "summary")
				require.NoError(t, err)
				_, err = result.Stream.ReadAll()
				require.NoError(t, err)

				turns, err := memStore.GetTurnsForConversation(result.ConversationID)
				require.NoError(t, err)
				require.Len(t, turns, 3) // user + assistant-tool + tool_result

				// Verify tool round assistant turn has the tool round's token counts.
				assert.Equal(t, int64(500), turns[1].TokensIn)
				assert.Equal(t, int64(150), turns[1].TokensOut)
			},
		},
		{
			name: "AnalyzeChannel tool turn blocks are marked shared",
			run: func(t *testing.T) {
				memStore := newInMemoryStore()
				convSvc := setupConvSvc(memStore)

				fakeLM := &fakeLLM{
					calls: [][]llm.TextStreamEvent{
						toolCallStreamEvents("tc1", "read_channel", json.RawMessage(`{}`)),
						textStreamEvents("Done."),
					},
				}

				tools := llm.NewToolStore()
				tools.AddTools([]llm.Tool{makeTool("read_channel", "data")})

				ctx := llm.NewContext()
				ctx.Channel = &model.Channel{Id: "chanShared", DisplayName: "Shared Channel"}
				ctx.RequestingUser = &model.User{Id: "user7"}
				ctx.Tools = tools

				ch := New(fakeLM, toolrunner.Limits{}, nil, nil, convSvc)
				result, err := ch.AnalyzeChannelWithRequest(context.Background(), ctx, "user7", "bot7", "test system prompt", "test user prompt", "summary")
				require.NoError(t, err)
				_, err = result.Stream.ReadAll()
				require.NoError(t, err)

				turns, err := memStore.GetTurnsForConversation(result.ConversationID)
				require.NoError(t, err)
				require.Len(t, turns, 3)

				// Check assistant tool_use blocks are shared.
				var assistantBlocks []conversation.ContentBlock
				err = json.Unmarshal(turns[1].Content, &assistantBlocks)
				require.NoError(t, err)
				for _, block := range assistantBlocks {
					if block.Type == conversation.BlockTypeToolUse {
						require.NotNil(t, block.Shared)
						assert.True(t, *block.Shared, "tool_use block should be shared=true")
					}
				}

				// Check tool_result blocks are shared.
				var resultBlocks []conversation.ContentBlock
				err = json.Unmarshal(turns[2].Content, &resultBlocks)
				require.NoError(t, err)
				for _, block := range resultBlocks {
					if block.Type == conversation.BlockTypeToolResult {
						require.NotNil(t, block.Shared)
						assert.True(t, *block.Shared, "tool_result block should be shared=true")
					}
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.run(t)
		})
	}
}

// TestAnalysisResultConversationID verifies that the AnalysisResult.ConversationID
// matches the conversation stored in the store -- a critical property for
// the streaming layer to link the post to the conversation.
func TestAnalysisResultConversationID(t *testing.T) {
	memStore := newInMemoryStore()
	convSvc := setupConvSvc(memStore)

	fakeLM := &fakeLLM{
		calls: [][]llm.TextStreamEvent{
			textStreamEvents("Quick answer."),
		},
	}

	tools := llm.NewToolStore()
	tools.AddTools([]llm.Tool{
		makeTool("read_channel", "posts"),
		makeTool("get_channel_info", "info"),
	})

	ctx := llm.NewContext()
	ctx.Channel = &model.Channel{Id: "chanMatch", DisplayName: "Match Channel"}
	ctx.RequestingUser = &model.User{Id: "user8"}
	ctx.Tools = tools

	ch := New(fakeLM, toolrunner.Limits{}, nil, nil, convSvc)
	result, err := ch.AnalyzeChannelWithRequest(context.Background(), ctx, "user8", "bot8", "test system prompt", "test user prompt", "summary")
	require.NoError(t, err)
	_, _ = result.Stream.ReadAll()

	// The conversation ID on the result must correspond to an actual conversation.
	conv, err := memStore.GetConversation(result.ConversationID)
	require.NoError(t, err)
	assert.Equal(t, result.ConversationID, conv.ID)
}

// TestIntervalWithRequestConversationID verifies the same for Interval.
func TestIntervalWithRequestConversationID(t *testing.T) {
	memStore := newInMemoryStore()
	convSvc := setupConvSvc(memStore)

	fakeLM := &fakeLLM{
		calls: [][]llm.TextStreamEvent{
			textStreamEvents("Interval done."),
		},
	}

	ctx := llm.NewContext()
	ctx.Channel = &model.Channel{Id: "chanInt", DisplayName: "Int Channel"}
	ctx.RequestingUser = &model.User{Id: "user9"}

	ch := New(fakeLM, toolrunner.Limits{}, nil, nil, convSvc)
	result, err := ch.IntervalWithRequest(
		context.Background(), ctx, "user9", "bot9",
		"sys prompt", "user prompt", "preset",
	)
	require.NoError(t, err)
	_, _ = result.Stream.ReadAll()

	conv, err := memStore.GetConversation(result.ConversationID)
	require.NoError(t, err)
	assert.Equal(t, result.ConversationID, conv.ID)
	assert.Equal(t, llm.OperationChannelInterval, conv.Operation)
}

func TestRegenerateAnalysisReusesConversation(t *testing.T) {
	promptsObj, err := llm.NewPrompts(prompts.PromptsFolder)
	require.NoError(t, err)

	memStore := newInMemoryStore()
	convSvc := setupConvSvc(memStore)
	fakeLM := &fakeLLM{
		calls: [][]llm.TextStreamEvent{
			toolCallStreamEvents("tc1", "read_channel", json.RawMessage(`{}`)),
			textStreamEvents("First summary."),
			toolCallStreamEvents("tc2", "read_channel", json.RawMessage(`{"channel_id":"attacker-controlled"}`)),
			textStreamEvents("Second summary."),
		},
	}

	var readChannelID string
	newContext := func() *llm.Context {
		tools := llm.NewToolStore()
		tools.AddTools([]llm.Tool{
			makeChannelIDCaptureTool("mattermost__read_channel", "posts", &readChannelID),
			makeChannelIDCaptureTool("mattermost__get_channel_info", "info", new(string)),
		})
		ctx := llm.NewContext()
		ctx.Channel = &model.Channel{Id: "chanBound", DisplayName: "Bound Channel", Type: model.ChannelTypeOpen}
		ctx.RequestingUser = &model.User{Id: "user-bound"}
		ctx.Tools = tools
		return ctx
	}

	ch := New(fakeLM, toolrunner.Limits{}, promptsObj, nil, convSvc)
	result, err := ch.AnalyzeChannel(context.Background(), newContext(), "chanBound", "user-bound", "bot-bound", map[string]any{"AnalysisType": "summary"})
	require.NoError(t, err)
	_, err = result.Stream.ReadAll()
	require.NoError(t, err)

	// Simulate the streaming layer anchoring the response to the post.
	postID := "analysis-post"
	require.NoError(t, memStore.CreateTurnAutoSequence(&store.Turn{
		ID:             "first-anchor",
		ConversationID: result.ConversationID,
		PostID:         &postID,
		Role:           "assistant",
		Content:        json.RawMessage(`[{"type":"text","text":"First summary."}]`),
	}))
	conv, err := convSvc.GetConversation(result.ConversationID)
	require.NoError(t, err)

	readChannelID = ""
	regenReq, err := ch.BuildRegenerateRequest(newContext(), conv, "chanBound", postID, "")
	require.NoError(t, err)
	require.NoError(t, convSvc.DeleteResponseTurns(conv.ID, postID))
	stream, _, err := ch.RunAnalysis(context.Background(), *regenReq, conv.ID, postID)
	require.NoError(t, err)
	text, err := stream.ReadAll()
	require.NoError(t, err)
	require.Equal(t, "Second summary.", text)

	require.Equal(t, "chanBound", readChannelID, "regenerated tools must stay bound to the analyzed channel")
	require.Len(t, memStore.conversations, 1, "regenerate must not create a new conversation")

	// The regenerated request starts from the stored system prompt and user turn only.
	regenReq = &fakeLM.requests[2]
	require.Len(t, regenReq.Posts, 2)
	require.Equal(t, conv.SystemPrompt, regenReq.Posts[0].Message)
	require.Equal(t, llm.SubTypeRegenerate, regenReq.OperationSubType)

	turns, err := convSvc.GetTurns(result.ConversationID)
	require.NoError(t, err)
	for _, turn := range turns {
		require.NotEqual(t, "first-anchor", turn.ID, "the old response anchor must be scrubbed")
	}
	// User turn plus the regenerated tool round (assistant tool_use + tool_result).
	require.Len(t, turns, 3)
	require.Equal(t, "user", turns[0].Role)
}

func (s *inMemoryStore) HasLiveStreamingTurn(string, int64) (bool, error) {
	return false, nil
}

func (*inMemoryStore) ClaimStaleStreamingTurn(string, int64) (bool, error) {
	return false, nil
}

func (*inMemoryStore) ReleaseStreamingTurnClaim(string) error {
	return nil
}
