// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/i18n"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/llmcontext"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
)

type incidentRecordingLLM struct {
	mu       sync.Mutex
	requests []llm.CompletionRequest
	replies  [][]llm.TextStreamEvent
}

func (m *incidentRecordingLLM) ChatCompletion(_ context.Context, request llm.CompletionRequest, _ ...llm.LanguageModelOption) (*llm.TextStreamResult, error) {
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

func (m *incidentRecordingLLM) ChatCompletionNoStream(_ context.Context, request llm.CompletionRequest, _ ...llm.LanguageModelOption) (string, error) {
	if request.Operation == llm.OperationTitleGeneration {
		return "Intake thread", nil
	}
	return "", nil
}

func (m *incidentRecordingLLM) CountTokens(_ context.Context, _ llm.CompletionRequest, _ ...llm.LanguageModelOption) (int, error) {
	return 0, llm.ErrUnsupportedTokenCount
}

func (m *incidentRecordingLLM) InputTokenLimit() int  { return 100000 }
func (m *incidentRecordingLLM) OutputTokenLimit() int { return 8192 }

func (m *incidentRecordingLLM) captured() []llm.CompletionRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]llm.CompletionRequest, len(m.requests))
	copy(out, m.requests)
	return out
}

// TestInProgressReplyAwareness_ProductionIncident reproduces the channel-thread
// incident through production wiring:
//  1. User A mentions the intake agent; the reply pauses on a pending
//     createJiraIssue approval card (leaving an empty bot post in the thread).
//  2. User B posts in the same thread nudging A; B's LLM request must inline-
//     attribute A's empty bot post to the agent in a separate conversation with
//     A, and include a <thread_activity> system post right after B's user post
//     naming A and createJiraIssue.
//  3. User A later approves and shares createJiraIssue; A's follow-up request
//     must attribute B's bot post to the agent (in a separate conversation with
//     B) rather than to a user.
func TestInProgressReplyAwareness_ProductionIncident(t *testing.T) {
	s := newPostgresTestStore(t)

	botID := model.NewId()
	aliceID := model.NewId()
	bobID := model.NewId()
	channelID := model.NewId()
	teamID := model.NewId()
	rootID := model.NewId()
	bobPostID := model.NewId()
	const jiraToolCallID = "call_jira_1"

	channel := &model.Channel{Id: channelID, TeamId: teamID, Type: model.ChannelTypeOpen, Name: "intake"}
	users := map[string]*model.User{
		botID:   {Id: botID, Username: "intake-agent", FirstName: "Intake", IsBot: true, Locale: "en"},
		aliceID: {Id: aliceID, Username: "alice", Locale: "en"},
		bobID:   {Id: bobID, Username: "bob", Locale: "en"},
	}

	const bobReplyText = "My reply to @alice is waiting for @alice to approve createJiraIssue."
	const aliceFinalText = "Done! Created ENG-123."
	lm := &incidentRecordingLLM{
		replies: [][]llm.TextStreamEvent{
			// 1. Alice's turn pauses on createJiraIssue approval with no text body.
			{
				{Type: llm.EventTypeToolCalls, Value: []llm.ToolCall{{
					ID:           jiraToolCallID,
					Name:         "jira__createJiraIssue",
					ServerOrigin: "https://jira.example.com",
					Arguments:    json.RawMessage(`{"summary":"Customer feature request"}`),
				}}},
			},
			// 2. Bob's turn answers based on thread activity.
			{
				{Type: llm.EventTypeText, Value: bobReplyText},
				{Type: llm.EventTypeEnd},
			},
			// 3. Alice's approval follow-up finishes.
			{
				{Type: llm.EventTypeText, Value: aliceFinalText},
				{Type: llm.EventTypeEnd},
			},
		},
	}

	jiraTool := channelFollowUpTestMCPTool("jira__createJiraIssue", "https://jira.example.com", "create a Jira issue")
	jiraTool.Resolver = func(context.Context, *llm.Context, llm.ToolArgumentGetter) (string, error) {
		return "ENG-123", nil
	}

	var threadMu sync.Mutex
	threadPosts := &model.PostList{Posts: map[string]*model.Post{}}
	nextCreateAt := int64(1000)
	addPost := func(p *model.Post) {
		threadMu.Lock()
		defer threadMu.Unlock()
		if p.Id == "" {
			p.Id = model.NewId()
		}
		if p.CreateAt == 0 {
			p.CreateAt = nextCreateAt
			nextCreateAt += 1000
		}
		threadPosts.AddPost(p.Clone())
		threadPosts.AddOrder(p.Id)
	}
	updatePost := func(p *model.Post) {
		threadMu.Lock()
		defer threadMu.Unlock()
		if existing, ok := threadPosts.Posts[p.Id]; ok {
			p.CreateAt = existing.CreateAt
		}
		threadPosts.Posts[p.Id] = p.Clone()
	}
	botPostsInThread := func() []*model.Post {
		threadMu.Lock()
		defer threadMu.Unlock()
		var out []*model.Post
		for _, id := range threadPosts.Order {
			if p := threadPosts.Posts[id]; p != nil && p.UserId == botID {
				out = append(out, p.Clone())
			}
		}
		return out
	}

	mmClient := mocks.NewMockClient(t)
	allowPostRunReservation(mmClient)
	for _, method := range []string{"LogDebug", "LogWarn", "LogError"} {
		for args := []any{mock.Anything}; len(args) <= 9; args = append(args, mock.Anything) {
			mmClient.On(method, args...).Maybe().Return()
		}
	}
	mmClient.On("GetConfig").Maybe().Return(&model.Config{})
	mmClient.On("GetChannel", channelID).Maybe().Return(channel, nil)
	mmClient.On("HasPermissionToChannel", mock.Anything, channelID, mock.Anything).Maybe().Return(true)
	mmClient.On("KVGet", mock.Anything, mock.Anything).Maybe().Return(nil)
	mmClient.On("KVSet", mock.Anything, mock.Anything).Maybe().Return(nil)
	mmClient.On("PublishWebSocketEvent", mock.Anything, mock.Anything, mock.Anything).Maybe().Return()
	mmClient.EXPECT().GetUser(mock.Anything).RunAndReturn(func(id string) (*model.User, error) {
		if u, ok := users[id]; ok {
			return u, nil
		}
		return nil, model.NewAppError("GetUser", "app.user.get.app_error", nil, "", http.StatusNotFound)
	}).Maybe()
	mmClient.EXPECT().CreatePost(mock.Anything).RunAndReturn(func(p *model.Post) error {
		addPost(p)
		return nil
	}).Maybe()
	mmClient.EXPECT().UpdatePost(mock.Anything).RunAndReturn(func(p *model.Post) error {
		updatePost(p)
		return nil
	}).Maybe()
	mmClient.EXPECT().GetPost(mock.Anything).RunAndReturn(func(id string) (*model.Post, error) {
		threadMu.Lock()
		defer threadMu.Unlock()
		if p, ok := threadPosts.Posts[id]; ok {
			return p.Clone(), nil
		}
		return nil, model.NewAppError("GetPost", "app.post.get.app_error", nil, "", http.StatusNotFound)
	}).Maybe()
	mmClient.EXPECT().GetPostThread(rootID).RunAndReturn(func(string) (*model.PostList, error) {
		threadMu.Lock()
		defer threadMu.Unlock()
		list := model.NewPostList()
		for _, id := range threadPosts.Order {
			list.AddPost(threadPosts.Posts[id].Clone())
			list.AddOrder(id)
		}
		return list, nil
	}).Maybe()

	promptsManager, err := llm.NewPrompts(prompts.PromptsFolder)
	require.NoError(t, err)

	streamingService := streaming.NewMMPostStreamService(mmClient, i18n.Init())
	streamingService.SetTurnStore(s)

	mockAPI := &plugintest.API{}
	mockLicenseState(mockAPI, true)
	mockAPI.On("GetTeam", teamID).Maybe().Return(&model.Team{Id: teamID, Name: "eng", DisplayName: "Engineering"}, nil)
	mockAPI.On("GetUser", botID).Maybe().Return(users[botID], nil)
	for _, method := range []string{"LogDebug", "LogWarn", "LogError"} {
		for args := []any{mock.Anything}; len(args) <= 11; args = append(args, mock.Anything) {
			mockAPI.On(method, args...).Maybe().Return()
		}
	}
	pluginAPI := pluginapi.NewClient(mockAPI, nil)
	licenseChecker := toolLicenseChecker(t, true)
	botsService := bots.New(mockAPI, pluginAPI, licenseChecker, nil, nil, newPassthroughAccessChecker(), &http.Client{}, nil)
	botsService.SetBotsForTesting([]*bots.Bot{bots.NewBot(
		llm.BotConfig{
			ID:                    botID,
			Name:                  "intake-agent",
			DisplayName:           "Intake Agent",
			AutoEnableNewMCPTools: true,
			UserAccessLevel:       llm.UserAccessLevelAll,
			ChannelAccessLevel:    llm.ChannelAccessLevelAll,
		},
		llm.ServiceConfig{DefaultModel: "claude-opus-4-8", Type: llm.ServiceTypeAnthropic},
		&model.Bot{UserId: botID, Username: "intake-agent", DisplayName: "Intake Agent"},
		lm,
	)})

	contextBuilder := llmcontext.NewLLMContextBuilder(
		pluginAPI,
		&channelFollowUpTestToolProvider{},
		&channelFollowUpTestMCPToolProvider{tools: []llm.Tool{jiraTool}},
		&channelFollowUpTestConfig{},
	)

	convService := conversation.NewService(s, promptsManager, mmClient, botsService)
	convs := New(
		promptsManager,
		mmClient,
		streamingService,
		contextBuilder,
		botsService,
		nil,
		licenseChecker,
		i18n.Init(),
		&channelFollowUpTestConfig{enableChannelMentionToolCalling: true},
		mapPolicyChecker{},
	)
	convs.SetConversationService(convService)

	// Step 1: Alice mentions the intake agent; the reply pauses on createJiraIssue approval.
	alicePost := &model.Post{
		Id:        rootID,
		UserId:    aliceID,
		ChannelId: channelID,
		Message:   "@intake-agent Here is the reason the customer wants this feature",
	}
	addPost(alicePost)
	convs.MessageHasBeenPosted(&plugin.Context{SessionId: "alice-session"}, alicePost)

	var postA *model.Post
	require.Eventually(t, func() bool {
		bps := botPostsInThread()
		if len(bps) < 1 {
			return false
		}
		convID, _ := bps[0].GetProp(streaming.ConversationIDProp).(string)
		if convID == "" {
			return false
		}
		turns, tErr := s.GetTurnsForConversation(convID)
		if tErr != nil {
			return false
		}
		if conversation.ComputePostApprovalState(turns, bps[0].Id) == conversation.ApprovalStageCall {
			postA = bps[0]
			return true
		}
		return false
	}, 10*time.Second, 20*time.Millisecond, "Alice's reply must settle into pending tool approval")
	require.Empty(t, strings.TrimSpace(postA.Message), "paused approval post is empty in the thread")

	// Step 2: Bob posts in the thread while Alice's reply is still paused.
	bobPost := &model.Post{
		Id:        bobPostID,
		UserId:    bobID,
		ChannelId: channelID,
		RootId:    rootID,
		Message:   "@intake-agent @alice the agent is still waiting on a response from you",
	}
	addPost(bobPost)
	convs.MessageHasBeenPosted(&plugin.Context{SessionId: "bob-session"}, bobPost)

	var postB *model.Post
	require.Eventually(t, func() bool {
		bps := botPostsInThread()
		if len(bps) < 2 {
			return false
		}
		if bps[1].Message == bobReplyText {
			postB = bps[1]
			return true
		}
		return false
	}, 10*time.Second, 20*time.Millisecond, "Bob's reply must complete")
	require.NotNil(t, postB)

	// Inspect Bob's built LLM request (captured index 1).
	reqs := lm.captured()
	require.Len(t, reqs, 2)
	reqB := reqs[1]

	foundAliceAttribution := false
	for _, p := range reqB.Posts {
		if p.Role == llm.PostRoleUser && p.Message == "@intake-agent (you, in a separate conversation with @alice): (no text yet)" {
			foundAliceAttribution = true
		}
		assert.NotEqual(t, "@intake-agent: ", p.Message, "Alice's empty bot post must not render as an unattributed user message")
	}
	assert.True(t, foundAliceAttribution, "Bob's request must inline-attribute Alice's paused bot post; got posts: %+v", reqB.Posts)

	activityIdx := -1
	for i := 1; i < len(reqB.Posts); i++ {
		if reqB.Posts[i].Role == llm.PostRoleSystem && strings.Contains(reqB.Posts[i].Message, "<thread_activity>") {
			activityIdx = i
			break
		}
	}
	require.NotEqual(t, -1, activityIdx, "Bob's request must include a <thread_activity> system post")
	assert.Equal(t, llm.PostRoleUser, reqB.Posts[activityIdx-1].Role, "<thread_activity> must immediately follow Bob's user post")
	assert.Equal(t, len(reqB.Posts)-1, activityIdx, "<thread_activity> must sit right after the last user post")
	activityMsg := reqB.Posts[activityIdx].Message
	assert.Contains(t, activityMsg, "@alice")
	assert.Contains(t, activityMsg, "jira__createJiraIssue")
	assert.Contains(t, activityMsg, "Here is the reason the customer wants this feature")
	assert.Contains(t, activityMsg, "Only @alice can do that")
	assert.Contains(t, activityMsg, "separate conversation with @alice")
	assert.NotContains(t, activityMsg, "Customer feature request", "tool arguments must never appear in the activity note")

	// Step 3: Alice finally approves and shares createJiraIssue.
	ctx := context.Background()
	require.NoError(t, convs.HandleToolCall(ctx, aliceID, postA, channel, []string{jiraToolCallID}, nil))
	require.NoError(t, convs.HandleToolResult(ctx, aliceID, postA, channel, []string{jiraToolCallID}))

	require.Eventually(t, func() bool {
		return len(lm.captured()) >= 3
	}, 10*time.Second, 20*time.Millisecond, "Alice's follow-up request must reach the LLM")

	// Wait for Alice's follow-up stream to settle before test cleanup drops the schema.
	require.Eventually(t, func() bool {
		bps := botPostsInThread()
		return len(bps) >= 1 && bps[0].Message == aliceFinalText
	}, 10*time.Second, 20*time.Millisecond, "Alice's follow-up reply must finalize")

	reqAFollowUp := lm.captured()[2]
	foundBobAttribution := false
	for i, p := range reqAFollowUp.Posts {
		if p.Role == llm.PostRoleUser && p.Message == "@intake-agent (you, in a separate conversation with @bob): "+bobReplyText {
			foundBobAttribution = true
		}
		assert.NotEqual(t, "@intake-agent: "+bobReplyText, p.Message, "Bob's bot post must not be misattributed as a plain user message")
		if i > 0 {
			assert.NotContains(t, p.Message, "<thread_activity>", "neither postA (being continued) nor postB (completed) is in progress")
		}
	}
	assert.True(t, foundBobAttribution, "Alice's follow-up request must attribute Bob's bot post to the agent in a separate conversation with @bob; got posts: %+v", reqAFollowUp.Posts)
}
