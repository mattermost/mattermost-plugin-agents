// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/llmcontext"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	mmapimocks "github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type noToolsTestToolProvider struct{}

func (p *noToolsTestToolProvider) GetTools(*bots.Bot, *llm.Context) []llm.Tool {
	return nil
}

type noToolsTestMCPProvider struct {
	calls int
	tools []llm.Tool
}

func (p *noToolsTestMCPProvider) GetToolsWithSelection(context.Context, mcp.CatalogRequest, mcp.ToolSelection) ([]llm.Tool, *mcp.Errors) {
	p.calls++
	return p.tools, nil
}

type noToolsTestContextConfigProvider struct{}

func (p *noToolsTestContextConfigProvider) GetServiceByID(string) (llm.ServiceConfig, bool) {
	return llm.ServiceConfig{}, false
}

// noToolsStreamingService records the posts streamed to.
type noToolsStreamingService struct {
	mu       sync.Mutex
	streamed []*model.Post
	ended    chan struct{}
}

func newNoToolsStreamingService() *noToolsStreamingService {
	return &noToolsStreamingService{ended: make(chan struct{}, 8)}
}

func (s *noToolsStreamingService) StreamToPost(_ context.Context, stream *llm.TextStreamResult, post *model.Post, _ string, _ string) {
	if stream != nil {
		_, _ = stream.ReadAll()
	}
	s.mu.Lock()
	s.streamed = append(s.streamed, post)
	s.mu.Unlock()
	s.ended <- struct{}{}
}

// waitForStreams waits for n streams to end and returns the posts streamed
// to.
func (s *noToolsStreamingService) waitForStreams(t *testing.T, n int) []*model.Post {
	t.Helper()
	for range n {
		select {
		case <-s.ended:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the answer was never streamed")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*model.Post(nil), s.streamed...)
}

func (s *noToolsStreamingService) StreamContinuationToPost(context.Context, *llm.TextStreamResult, *model.Post, string, string) {
}

func (s *noToolsStreamingService) StopStreaming(string) {}

func (s *noToolsStreamingService) GetStreamingContext(ctx context.Context, _ string) (context.Context, error) {
	return ctx, nil
}

func (s *noToolsStreamingService) FinishStreaming(string) {}

// mockConvServiceStore is a simple in-memory implementation of conversation.Store
// for API-layer tests that exercise the thread analysis path.
type mockConvServiceStore struct {
	conversations map[string]*store.Conversation
	turns         map[string][]store.Turn
	// renameErr, when set, fails every title change.
	renameErr error
}

func newMockConvServiceStore() *mockConvServiceStore {
	return &mockConvServiceStore{
		conversations: make(map[string]*store.Conversation),
		turns:         make(map[string][]store.Turn),
	}
}

func (m *mockConvServiceStore) CreateConversation(conv *store.Conversation) error {
	m.conversations[conv.ID] = conv
	return nil
}

func (m *mockConvServiceStore) GetConversation(id string) (*store.Conversation, error) {
	conv, ok := m.conversations[id]
	if !ok {
		return nil, store.ErrConversationNotFound
	}
	return conv, nil
}

func (m *mockConvServiceStore) GetConversationIncludingArchived(id string) (*store.Conversation, error) {
	return m.GetConversation(id)
}

func (m *mockConvServiceStore) GetLatestConversationByThreadBotUser(rootPostID, botID, userID string) (*store.Conversation, error) {
	return m.GetConversationByThreadBotUser(rootPostID, botID, userID)
}

func (*mockConvServiceStore) RestoreConversation(_ string, _ int64) (*store.Conversation, error) {
	return nil, store.ErrConversationNotFound
}

func (m *mockConvServiceStore) GetConversationByThreadBotUser(_, _, _ string) (*store.Conversation, error) {
	return nil, store.ErrConversationNotFound
}

func (m *mockConvServiceStore) RenameConversation(id, title string) (bool, error) {
	if m.renameErr != nil {
		return false, m.renameErr
	}
	conv, ok := m.conversations[id]
	if !ok || conv.DeleteAt != 0 {
		return false, nil
	}
	conv.Title = title
	return true, nil
}

func (m *mockConvServiceStore) SetConversationTitleIfUnset(id, title string) (bool, error) {
	conv, ok := m.conversations[id]
	if !ok || conv.Title != "" || conv.DeleteAt != 0 {
		return false, nil
	}
	conv.Title = title
	return true, nil
}

func (m *mockConvServiceStore) UpdateConversationRootPostID(id string, rootPostID string) error {
	if conv, ok := m.conversations[id]; ok {
		conv.RootPostID = &rootPostID
	}
	return nil
}

func (m *mockConvServiceStore) CreateTurn(turn *store.Turn) error {
	m.turns[turn.ConversationID] = append(m.turns[turn.ConversationID], *turn)
	return nil
}

func (m *mockConvServiceStore) CreateTurnAutoSequence(turn *store.Turn) error {
	turn.Sequence = len(m.turns[turn.ConversationID]) + 1
	return m.CreateTurn(turn)
}

func (m *mockConvServiceStore) GetTurnsForConversation(conversationID string) ([]store.Turn, error) {
	return m.turns[conversationID], nil
}

func (m *mockConvServiceStore) UpdateTurnContent(id string, content json.RawMessage) error {
	return nil
}

func (m *mockConvServiceStore) CompareAndSwapTurnContent(id string, expected, content json.RawMessage) (bool, error) {
	for convID, turns := range m.turns {
		for i := range turns {
			if turns[i].ID != id {
				continue
			}
			if !bytes.Equal(turns[i].Content, expected) {
				return false, nil
			}
			m.turns[convID][i].Content = content
			return true, nil
		}
	}
	return false, nil
}

func (m *mockConvServiceStore) CompareAndSwapTurnContentAndStatus(_ string, _ json.RawMessage, _ string, _ json.RawMessage, _ string) (bool, error) {
	return true, nil
}

func (m *mockConvServiceStore) TouchStreamingTurn(_ string) (bool, error) {
	return true, nil
}

func (m *mockConvServiceStore) TransitionTurnStatus(_, _, _ string) (bool, error) {
	return true, nil
}

func (m *mockConvServiceStore) HeartbeatStreamingTurn(id string, content json.RawMessage) (bool, error) {
	for _, turns := range m.turns {
		for i := range turns {
			if turns[i].ID == id && turns[i].Status == store.TurnStatusStreaming {
				turns[i].Content = content
				return true, nil
			}
		}
	}
	return false, nil
}

func (m *mockConvServiceStore) FinalizeStreamingTurn(id string, content json.RawMessage, tokensIn, tokensOut int64, status string) (bool, error) {
	for _, turns := range m.turns {
		for i := range turns {
			if turns[i].ID == id && turns[i].Status == store.TurnStatusStreaming {
				turns[i].Content = content
				turns[i].TokensIn = tokensIn
				turns[i].TokensOut = tokensOut
				turns[i].Status = status
				return true, nil
			}
		}
	}
	return false, nil
}

func (m *mockConvServiceStore) UpdateTurnTokens(_ string, _, _ int64) error {
	return nil
}

func (m *mockConvServiceStore) GetTurnByPostID(postID string) (*store.Turn, error) {
	for _, turns := range m.turns {
		for i := range turns {
			if turns[i].PostID != nil && *turns[i].PostID == postID {
				turn := turns[i]
				return &turn, nil
			}
		}
	}
	return nil, nil
}

func (m *mockConvServiceStore) UpdateTurnPostID(id string, postID *string) error {
	for convID, turns := range m.turns {
		for i := range turns {
			if turns[i].ID == id {
				m.turns[convID][i].PostID = postID
			}
		}
	}
	return nil
}

func (m *mockConvServiceStore) DeleteResponseTurns(_ string, _ string) error {
	return nil
}

func (m *mockConvServiceStore) GetMaxSequenceForConversation(conversationID string) (int, error) {
	return len(m.turns[conversationID]), nil
}

// expectConversationTitleEvents allows the conversation_updated event that
// setting an analysis conversation's fixed title sends to its owner.
func expectConversationTitleEvents(mmClient *mmapimocks.MockClient) {
	mmClient.On("PublishWebSocketEvent", conversation.WebsocketEventConversationUpdated, mock.Anything, mock.Anything).Return().Maybe()
}

// expectAnswerPosts lets the agent create its answer posts in the
// requester's DM and update them.
func expectAnswerPosts(mmClient *mmapimocks.MockClient) {
	mmClient.On("DM", testBotUserID, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		post := args.Get(2).(*model.Post)
		post.Id = "response-post-id"
		post.ChannelId = model.GetDMNameFromIds(args.String(1), testBotUserID)
	}).Return(nil).Maybe()
	mmClient.On("UpdatePost", mock.Anything).Return(nil).Maybe()
}

func setupNoToolsAPI(t *testing.T, mcpProvider *noToolsTestMCPProvider, mmClient *mmapimocks.MockClient) (*TestEnvironment, *noToolsStreamingService, *mockConvServiceStore) {
	t.Helper()

	e := SetupTestEnvironment(t)
	promptsObj, err := llm.NewPrompts(prompts.PromptsFolder)
	require.NoError(t, err)

	e.api.licenseChecker = enterprise.NewLicenseChecker(e.client)
	e.OverrideLicense(&model.License{SkuShortName: "advanced"})
	siteName := "Mattermost"
	siteURL := "https://example.com"
	e.OverrideConfig(&model.Config{
		TeamSettings:    model.TeamSettings{SiteName: &siteName},
		ServiceSettings: model.ServiceSettings{SiteURL: &siteURL},
	})

	e.api.prompts = promptsObj
	e.api.mmClient = mmClient
	e.api.contextBuilder = llmcontext.NewLLMContextBuilder(
		e.client,
		&noToolsTestToolProvider{},
		mcpProvider,
		&noToolsTestContextConfigProvider{},
	)

	streamingService := newNoToolsStreamingService()
	e.api.streamingService = streamingService

	// Wire up a conversation service with an in-memory store so that
	// thread analysis can create conversation entities.
	convStore := newMockConvServiceStore()
	convService := conversation.NewService(convStore, promptsObj, mmClient, e.bots)
	e.api.SetConversationService(convService)
	expectConversationTitleEvents(mmClient)
	expectAnswerPosts(mmClient)
	e.leases = &postRunLeases{}
	e.leases.expect(mmClient)
	e.useConversationsWith(mmClient, streamingService, convService)

	fakeLLM := NewFakeLLM("summary response")
	bot := bots.NewBot(
		llm.BotConfig{ID: testBotUserID, Name: "matty", DisplayName: "Matty"},
		llm.ServiceConfig{DefaultModel: "test-model", Type: llm.ServiceTypeOpenAI},
		&model.Bot{UserId: testBotUserID, Username: "matty", DisplayName: "Matty"},
		fakeLLM,
	)
	e.setBots(bot)

	return e, streamingService, convStore
}

func TestHandleThreadAnalysisDoesNotLoadToolsWhenToolsAreDisabled(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	mcpProvider := &noToolsTestMCPProvider{}
	mmClient := mmapimocks.NewMockClient(t)
	e, streamingService, _ := setupNoToolsAPI(t, mcpProvider, mmClient)
	defer e.Cleanup(t)

	requestingUser := &model.User{Id: testUserID, Username: "requester", Locale: "en"}
	threadPost := &model.Post{Id: "postid", ChannelId: testChannelID, UserId: testOtherUserID, Message: "hello"}
	channel := &model.Channel{Id: testChannelID, Type: model.ChannelTypeOpen, TeamId: "teamid"}

	e.mockAPI.On("GetPost", "postid").Return(threadPost, nil)
	e.mockAPI.On("GetChannel", testChannelID).Return(channel, nil)
	e.mockAPI.On("GetTeam", "teamid").Return(&model.Team{Id: "teamid", Name: "team"}, nil)
	e.mockAPI.On("HasPermissionToChannel", testUserID, testChannelID, model.PermissionReadChannelContent).Return(true)
	e.mockAPI.On("GetUser", testUserID).Return(requestingUser, nil)
	e.mockAPI.On("LogError", "failed to get provider from bot's LLM").Maybe()
	e.mockAPI.On("LogError", testUserID).Maybe()
	e.mockAPI.On("LogError", testChannelID).Maybe()

	postList := &model.PostList{
		Order: []string{"postid"},
		Posts: map[string]*model.Post{"postid": threadPost},
	}
	mmClient.On("GetPostThread", "postid").Return(postList, nil)
	mmClient.On("GetUser", testOtherUserID).Return(&model.User{Id: testOtherUserID, Username: "author"}, nil)

	request := httptest.NewRequest(http.MethodPost, "/post/postid/analyze", strings.NewReader(`{"analysis_type":"summarize_thread"}`))
	request.Header.Add("Mattermost-User-ID", testUserID)

	recorder := httptest.NewRecorder()
	e.api.ServeHTTP(&plugin.Context{}, recorder, request)

	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)
	require.Len(t, streamingService.waitForStreams(t, 1), 1)
	require.Equal(t, 0, mcpProvider.calls, "thread analysis should not build MCP tools when the LLM call disables tools")
}

func TestHandleIntervalDoesNotLoadToolsWhenToolsAreDisabled(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	mcpProvider := &noToolsTestMCPProvider{}
	mmClient := mmapimocks.NewMockClient(t)
	e, streamingService, _ := setupNoToolsAPI(t, mcpProvider, mmClient)
	defer e.Cleanup(t)

	requestingUser := &model.User{Id: testUserID, Username: "requester", Locale: "en"}
	channel := &model.Channel{Id: testChannelID, Type: model.ChannelTypeOpen, TeamId: "teamid"}
	channelPost := &model.Post{Id: "post-1", ChannelId: testChannelID, UserId: testOtherUserID, Message: "hello", CreateAt: model.GetMillis()}

	e.mockAPI.On("GetChannel", testChannelID).Return(channel, nil)
	e.mockAPI.On("GetTeam", "teamid").Return(&model.Team{Id: "teamid", Name: "team"}, nil)
	e.mockAPI.On("HasPermissionToChannel", testUserID, testChannelID, model.PermissionReadChannelContent).Return(true)
	e.mockAPI.On("GetUser", testUserID).Return(requestingUser, nil)

	postList := &model.PostList{
		Order: []string{"post-1"},
		Posts: map[string]*model.Post{"post-1": channelPost},
	}
	mmClient.On("GetPostsForChannel", testChannelID, 0, mock.AnythingOfType("int")).Return(postList, nil)
	mmClient.On("GetUser", testOtherUserID).Return(&model.User{Id: testOtherUserID, Username: "author"}, nil)

	request := httptest.NewRequest(http.MethodPost, "/channel/"+testChannelID+"/interval", strings.NewReader(`{"start_time":1,"end_time":0,"preset_prompt":"summarize_range"}`))
	request.Header.Add("Mattermost-User-ID", testUserID)

	recorder := httptest.NewRecorder()
	e.api.ServeHTTP(&plugin.Context{}, recorder, request)

	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)
	require.Len(t, streamingService.waitForStreams(t, 1), 1)
	require.Equal(t, 0, mcpProvider.calls, "channel interval should not build MCP tools when the LLM call disables tools")
}

func TestHandleChannelAnalysisAcceptsNamespacedEmbeddedTools(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	mcpProvider := &noToolsTestMCPProvider{
		tools: []llm.Tool{
			{Name: "mattermost__read_channel", ServerOrigin: mcp.EmbeddedClientKey},
			{Name: "mattermost__get_channel_info", ServerOrigin: mcp.EmbeddedClientKey},
		},
	}
	mmClient := mmapimocks.NewMockClient(t)
	e, streamingService, _ := setupNoToolsAPI(t, mcpProvider, mmClient)
	defer e.Cleanup(t)

	requestingUser := &model.User{Id: testUserID, Username: "requester", Locale: "en"}
	channel := &model.Channel{Id: testChannelID, Type: model.ChannelTypeOpen, TeamId: "teamid"}

	e.mockAPI.On("GetChannel", testChannelID).Return(channel, nil)
	e.mockAPI.On("GetTeam", "teamid").Return(&model.Team{Id: "teamid", Name: "team"}, nil)
	e.mockAPI.On("HasPermissionToChannel", testUserID, testChannelID, model.PermissionReadChannelContent).Return(true)
	e.mockAPI.On("GetUser", testUserID).Return(requestingUser, nil)

	request := httptest.NewRequest(http.MethodPost, "/channel/"+testChannelID+"/analyze", strings.NewReader(`{"analysis_type":"custom","prompt":"summarize this channel"}`))
	request.Header.Add("Mattermost-User-ID", testUserID)

	recorder := httptest.NewRecorder()
	e.api.ServeHTTP(&plugin.Context{}, recorder, request)

	require.Equal(t, http.StatusOK, recorder.Result().StatusCode, recorder.Body.String())
	require.Len(t, streamingService.waitForStreams(t, 1), 1)
	require.Equal(t, 1, mcpProvider.calls)
}

// TestHandleIntervalSetsConversationRootPostID verifies that after an
// interval summary completes, the conversation's RootPostID is set to the
// newly-created response post. Without this, interval summaries appear as
// conversation entities with root_post_id == nil and the RHS threads list
// filters them out — so they disappear from history entirely.
func TestHandleIntervalSetsConversationRootPostID(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	mcpProvider := &noToolsTestMCPProvider{}
	mmClient := mmapimocks.NewMockClient(t)
	e, streamingService, convStore := setupNoToolsAPI(t, mcpProvider, mmClient)
	defer e.Cleanup(t)

	requestingUser := &model.User{Id: testUserID, Username: "requester", Locale: "en"}
	channel := &model.Channel{Id: testChannelID, Type: model.ChannelTypeOpen, TeamId: "teamid"}
	channelPost := &model.Post{Id: "post-1", ChannelId: testChannelID, UserId: testOtherUserID, Message: "hello", CreateAt: model.GetMillis()}

	e.mockAPI.On("GetChannel", testChannelID).Return(channel, nil)
	e.mockAPI.On("GetTeam", "teamid").Return(&model.Team{Id: "teamid", Name: "team"}, nil)
	e.mockAPI.On("HasPermissionToChannel", testUserID, testChannelID, model.PermissionReadChannelContent).Return(true)
	e.mockAPI.On("GetUser", testUserID).Return(requestingUser, nil)

	postList := &model.PostList{
		Order: []string{"post-1"},
		Posts: map[string]*model.Post{"post-1": channelPost},
	}
	mmClient.On("GetPostsForChannel", testChannelID, 0, mock.AnythingOfType("int")).Return(postList, nil)
	mmClient.On("GetUser", testOtherUserID).Return(&model.User{Id: testOtherUserID, Username: "author"}, nil)

	request := httptest.NewRequest(http.MethodPost, "/channel/"+testChannelID+"/interval", strings.NewReader(`{"start_time":1,"end_time":0,"preset_prompt":"summarize_range"}`))
	request.Header.Add("Mattermost-User-ID", testUserID)

	recorder := httptest.NewRecorder()
	e.api.ServeHTTP(&plugin.Context{}, recorder, request)

	require.Equal(t, http.StatusOK, recorder.Result().StatusCode)
	require.Len(t, streamingService.waitForStreams(t, 1), 1, "interval summary should have streamed a response post")

	// Locate the conversation that was created by the interval summary and
	// assert its RootPostID points at the streamed response post.
	require.Len(t, convStore.conversations, 1, "interval summary should create exactly one conversation")
	var conv *store.Conversation
	for _, c := range convStore.conversations {
		conv = c
	}
	require.NotNil(t, conv)
	require.NotNil(t, conv.RootPostID,
		"interval summary must set RootPostID so the RHS history can navigate to it; without this, the RHS filter drops the entry")
	assert.Equal(t, "response-post-id", *conv.RootPostID,
		"RootPostID should match the answer post's ID")
}

// TestChannelAnalysisPostsRecordTheAnalyzedChannel pins that the posts
// answering a channel analysis or interval summary record which channel they
// analyzed, so continuing them can re-check the requester's access to it, and
// that only interval summaries are marked non-regenerable.
func TestChannelAnalysisPostsRecordTheAnalyzedChannel(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	tests := []struct {
		name     string
		path     string
		body     string
		mcpTools []llm.Tool
		setup    func(mmClient *mmapimocks.MockClient)
		noRegen  bool
	}{
		{
			name: "channel analysis",
			path: "/channel/" + testChannelID + "/analyze",
			body: `{"analysis_type":"custom","prompt":"summarize this channel"}`,
			mcpTools: []llm.Tool{
				{Name: "mattermost__read_channel", ServerOrigin: mcp.EmbeddedClientKey},
				{Name: "mattermost__get_channel_info", ServerOrigin: mcp.EmbeddedClientKey},
			},
		},
		{
			name:    "interval summary",
			path:    "/channel/" + testChannelID + "/interval",
			noRegen: true,
			body:    `{"start_time":1,"end_time":0,"preset_prompt":"summarize_range"}`,
			setup: func(mmClient *mmapimocks.MockClient) {
				channelPost := &model.Post{Id: "post-1", ChannelId: testChannelID, UserId: testOtherUserID, Message: "hello", CreateAt: model.GetMillis()}
				mmClient.On("GetPostsForChannel", testChannelID, 0, mock.AnythingOfType("int")).Return(&model.PostList{
					Order: []string{"post-1"},
					Posts: map[string]*model.Post{"post-1": channelPost},
				}, nil)
				mmClient.On("GetUser", testOtherUserID).Return(&model.User{Id: testOtherUserID, Username: "author"}, nil)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mmClient := mmapimocks.NewMockClient(t)
			e, streamingService, _ := setupNoToolsAPI(t, &noToolsTestMCPProvider{tools: tc.mcpTools}, mmClient)
			defer e.Cleanup(t)

			e.mockAPI.On("GetChannel", testChannelID).Return(&model.Channel{Id: testChannelID, Type: model.ChannelTypeOpen, TeamId: "teamid"}, nil)
			e.mockAPI.On("GetTeam", "teamid").Return(&model.Team{Id: "teamid", Name: "team"}, nil)
			e.mockAPI.On("HasPermissionToChannel", testUserID, testChannelID, model.PermissionReadChannelContent).Return(true)
			e.mockAPI.On("GetUser", testUserID).Return(&model.User{Id: testUserID, Username: "requester", Locale: "en"}, nil)
			if tc.setup != nil {
				tc.setup(mmClient)
			}

			request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			request.Header.Add("Mattermost-User-ID", testUserID)
			recorder := httptest.NewRecorder()
			e.api.ServeHTTP(&plugin.Context{}, recorder, request)

			require.Equal(t, http.StatusOK, recorder.Result().StatusCode, recorder.Body.String())
			posts := streamingService.waitForStreams(t, 1)
			require.Len(t, posts, 1)
			post := posts[0]
			assert.Equal(t, testChannelID, post.GetProp(conversations.AnalyzedChannelIDProp))
			assert.Nil(t, post.GetProp(conversations.ThreadIDProp), "a channel analysis analyzed no thread")
			assert.Equal(t, tc.noRegen, post.GetProp(streaming.NoRegen) != nil, "only interval summaries are non-regenerable")
		})
	}
}

func (*mockConvServiceStore) HasLiveStreamingTurn(string, int64) (bool, error) {
	return false, nil
}

func TestAnalysisFixedTitlesAreSentToTheRequester(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	tests := []struct {
		name      string
		path      string
		body      string
		wantTitle string
		setup     func(e *TestEnvironment, mmClient *mmapimocks.MockClient)
	}{
		{
			name:      "thread summary",
			path:      "/post/postid/analyze",
			body:      `{"analysis_type":"summarize_thread"}`,
			wantTitle: TitleThreadSummary,
			setup: func(e *TestEnvironment, mmClient *mmapimocks.MockClient) {
				threadPost := &model.Post{Id: "postid", ChannelId: testChannelID, UserId: testOtherUserID, Message: "hello"}
				e.mockAPI.On("GetPost", "postid").Return(threadPost, nil)
				mmClient.On("GetPostThread", "postid").Return(&model.PostList{Order: []string{"postid"}, Posts: map[string]*model.Post{"postid": threadPost}}, nil)
			},
		},
		{
			name:      "channel summary",
			path:      "/channel/" + testChannelID + "/interval",
			body:      `{"start_time":1,"end_time":0,"preset_prompt":"summarize_range"}`,
			wantTitle: TitleSummarizeChannel,
			setup: func(_ *TestEnvironment, mmClient *mmapimocks.MockClient) {
				channelPost := &model.Post{Id: "post-1", ChannelId: testChannelID, UserId: testOtherUserID, Message: "hello", CreateAt: model.GetMillis()}
				mmClient.On("GetPostsForChannel", testChannelID, 0, mock.AnythingOfType("int")).Return(&model.PostList{Order: []string{"post-1"}, Posts: map[string]*model.Post{"post-1": channelPost}}, nil)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mmClient := mmapimocks.NewMockClient(t)
			e, _, convStore := setupNoToolsAPI(t, &noToolsTestMCPProvider{}, mmClient)
			defer e.Cleanup(t)

			channel := &model.Channel{Id: testChannelID, Type: model.ChannelTypeOpen, TeamId: "teamid"}
			e.mockAPI.On("GetChannel", testChannelID).Return(channel, nil)
			e.mockAPI.On("GetTeam", "teamid").Return(&model.Team{Id: "teamid", Name: "team"}, nil)
			e.mockAPI.On("HasPermissionToChannel", testUserID, testChannelID, model.PermissionReadChannelContent).Return(true)
			e.mockAPI.On("GetUser", testUserID).Return(&model.User{Id: testUserID, Username: "requester", Locale: "en"}, nil)
			e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything).Maybe()
			mmClient.On("GetUser", testOtherUserID).Return(&model.User{Id: testOtherUserID, Username: "author"}, nil)
			tt.setup(e, mmClient)

			mmClient.ExpectedCalls = slices.DeleteFunc(mmClient.ExpectedCalls, func(c *mock.Call) bool {
				return c.Method == "PublishWebSocketEvent"
			})
			var payloads []map[string]any
			var broadcasts []*model.WebsocketBroadcast
			mmClient.On("PublishWebSocketEvent", conversation.WebsocketEventConversationUpdated, mock.Anything, mock.Anything).
				Run(func(args mock.Arguments) {
					payload, _ := args.Get(1).(map[string]any)
					broadcast, _ := args.Get(2).(*model.WebsocketBroadcast)
					payloads = append(payloads, payload)
					broadcasts = append(broadcasts, broadcast)
				}).Return().Maybe()

			request := httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body))
			request.Header.Add("Mattermost-User-ID", testUserID)
			recorder := httptest.NewRecorder()
			e.api.ServeHTTP(&plugin.Context{}, recorder, request)
			require.Equal(t, http.StatusOK, recorder.Code)

			require.Len(t, convStore.conversations, 1)
			var convID string
			for id := range convStore.conversations {
				convID = id
			}
			require.Len(t, payloads, 1)
			assert.Equal(t, map[string]any{"conversation_id": convID, "title": tt.wantTitle}, payloads[0])
			assert.Equal(t, &model.WebsocketBroadcast{UserId: testUserID}, broadcasts[0])
		})
	}
}

// An analysis whose conversation cannot be titled still answers: the title
// is cosmetic, so its failure is logged and the answer streams, linked to a
// conversation rooted at it.
func TestAnalysisStartsWhenItsTitleCannotBeSet(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	tests := []struct {
		name  string
		path  string
		body  string
		setup func(e *TestEnvironment, mmClient *mmapimocks.MockClient)
	}{
		{
			name: "thread summary",
			path: "/post/postid/analyze",
			body: `{"analysis_type":"summarize_thread"}`,
			setup: func(e *TestEnvironment, mmClient *mmapimocks.MockClient) {
				threadPost := &model.Post{Id: "postid", ChannelId: testChannelID, UserId: testOtherUserID, Message: "hello"}
				e.mockAPI.On("GetPost", "postid").Return(threadPost, nil)
				mmClient.On("GetPostThread", "postid").Return(&model.PostList{Order: []string{"postid"}, Posts: map[string]*model.Post{"postid": threadPost}}, nil)
			},
		},
		{
			name: "channel summary",
			path: "/channel/" + testChannelID + "/interval",
			body: `{"start_time":1,"end_time":0,"preset_prompt":"summarize_range"}`,
			setup: func(_ *TestEnvironment, mmClient *mmapimocks.MockClient) {
				channelPost := &model.Post{Id: "post-1", ChannelId: testChannelID, UserId: testOtherUserID, Message: "hello", CreateAt: model.GetMillis()}
				mmClient.On("GetPostsForChannel", testChannelID, 0, mock.AnythingOfType("int")).Return(&model.PostList{Order: []string{"post-1"}, Posts: map[string]*model.Post{"post-1": channelPost}}, nil)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mmClient := mmapimocks.NewMockClient(t)
			e, streamingService, convStore := setupNoToolsAPI(t, &noToolsTestMCPProvider{}, mmClient)
			defer e.Cleanup(t)
			convStore.renameErr = errors.New("database unavailable")

			channel := &model.Channel{Id: testChannelID, Type: model.ChannelTypeOpen, TeamId: "teamid"}
			e.mockAPI.On("GetChannel", testChannelID).Return(channel, nil)
			e.mockAPI.On("GetTeam", "teamid").Return(&model.Team{Id: "teamid", Name: "team"}, nil)
			e.mockAPI.On("HasPermissionToChannel", testUserID, testChannelID, model.PermissionReadChannelContent).Return(true)
			e.mockAPI.On("GetUser", testUserID).Return(&model.User{Id: testUserID, Username: "requester", Locale: "en"}, nil)
			e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything).Maybe()
			mmClient.On("GetUser", testOtherUserID).Return(&model.User{Id: testOtherUserID, Username: "author"}, nil)
			titleFailureLogged := false
			mmClient.On("LogError", "Failed to title the conversation", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Run(func(mock.Arguments) { titleFailureLogged = true }).Return().Maybe()
			tt.setup(e, mmClient)

			request := httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body))
			request.Header.Add("Mattermost-User-ID", testUserID)
			recorder := httptest.NewRecorder()
			e.api.ServeHTTP(&plugin.Context{}, recorder, request)

			require.Equal(t, http.StatusOK, recorder.Code)
			require.Len(t, streamingService.waitForStreams(t, 1), 1, "the analysis answers")
			require.Len(t, convStore.conversations, 1)
			for _, conv := range convStore.conversations {
				require.NotNil(t, conv.RootPostID)
				assert.Equal(t, "response-post-id", *conv.RootPostID, "the conversation is rooted at its answer")
			}
			assert.True(t, titleFailureLogged, "the title failure is logged")
		})
	}
}

func (*mockConvServiceStore) ClaimStaleStreamingTurn(string, int64) (bool, error) {
	return false, nil
}

func (*mockConvServiceStore) ReleaseStreamingTurnClaim(string) error {
	return nil
}
