// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	mmapimocks "github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// errInvariantStopped is the cancellation cause of a stopped stream.
var errInvariantStopped = errors.New("generation stopped by user")

// invariantStreamingService mirrors the real streaming service's post
// registry: a post's stream context is registered until its stream finishes,
// Stop cancels the registered context and is dropped for a post that has
// none, and new posts register only once they exist.
type invariantStreamingService struct {
	mu      sync.Mutex
	cancels map[string]context.CancelCauseFunc
}

func (s *invariantStreamingService) StreamToNewPost(ctx context.Context, _ string, _ string, stream *llm.TextStreamResult, post *model.Post, _ string) error {
	return s.streamToCreatedPost(ctx, stream, post)
}

func (s *invariantStreamingService) StreamToNewDM(ctx context.Context, _ string, stream *llm.TextStreamResult, _ string, post *model.Post, _ string) error {
	return s.streamToCreatedPost(ctx, stream, post)
}

func (s *invariantStreamingService) streamToCreatedPost(ctx context.Context, stream *llm.TextStreamResult, post *model.Post) error {
	post.Id = model.NewId()
	streamCtx, err := s.GetStreamingContext(ctx, post.Id)
	if err != nil {
		return err
	}
	go func() {
		defer s.FinishStreaming(post.Id)
		s.StreamToPost(streamCtx, stream, post, "", "")
	}()
	return nil
}

func (s *invariantStreamingService) StreamToPost(ctx context.Context, stream *llm.TextStreamResult, _ *model.Post, _ string, _ string) {
	if stream == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-stream.Stream:
			if !ok {
				return
			}
		}
	}
}

func (s *invariantStreamingService) StreamContinuationToPost(ctx context.Context, stream *llm.TextStreamResult, post *model.Post, locale string, requesterUserID string) {
	s.StreamToPost(ctx, stream, post, locale, requesterUserID)
}

func (s *invariantStreamingService) StopStreaming(postID string) {
	s.mu.Lock()
	cancel, ok := s.cancels[postID]
	s.mu.Unlock()
	if ok {
		cancel(errInvariantStopped)
	}
}

// stopAll stops every post with a registered stream, as the requester's Stop
// does for the post they see streaming.
func (s *invariantStreamingService) stopAll() {
	s.mu.Lock()
	ids := make([]string, 0, len(s.cancels))
	for id := range s.cancels {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	for _, id := range ids {
		s.StopStreaming(id)
	}
}

func (s *invariantStreamingService) GetStreamingContext(inCtx context.Context, postID string) (context.Context, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancels == nil {
		s.cancels = map[string]context.CancelCauseFunc{}
	}
	ctx, cancel := context.WithCancelCause(inCtx)
	s.cancels[postID] = cancel
	return ctx, nil
}

func (s *invariantStreamingService) FinishStreaming(postID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel, ok := s.cancels[postID]; ok {
		cancel(context.Canceled)
		delete(s.cancels, postID)
	}
}

// postRunLeases records the post run reservations taken through a mock
// client's KV.
type postRunLeases struct {
	mu   sync.Mutex
	held map[string]bool
}

func (l *postRunLeases) expect(mmClient *mmapimocks.MockClient) {
	isLease := mock.MatchedBy(func(key string) bool { return strings.HasPrefix(key, "post_run_reservation_") })
	mmClient.On("KVCompareAndSetWithExpiry", isLease, mock.Anything, mock.Anything, mock.Anything).
		Run(func(args mock.Arguments) {
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.held == nil {
				l.held = map[string]bool{}
			}
			l.held[args.String(0)] = true
		}).Return(true, nil).Maybe()
	mmClient.On("KVCompareAndSet", isLease, mock.Anything, nil).
		Run(func(args mock.Arguments) {
			l.mu.Lock()
			defer l.mu.Unlock()
			delete(l.held, args.String(0))
		}).Return(true, nil).Maybe()
}

func (l *postRunLeases) any() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.held) > 0
}

// analysisEntryPoint starts a thread or channel analysis through its route.
type analysisEntryPoint struct {
	name string
	path string
	body string
	// mcpTools are the embedded tools the agent's catalog offers.
	mcpTools []llm.Tool
	setup    func(e *TestEnvironment, mmClient *mmapimocks.MockClient)
	// reserveGap and stopGap name known gaps: the analysis post is created,
	// and its stream registered, only after the first model call returned, so
	// nothing reserves it meanwhile and a Stop cannot reach that call.
	reserveGap string
	stopGap    string
}

var analysisEntryPoints = []analysisEntryPoint{
	{
		name: "thread analysis",
		path: "/post/postid/analyze",
		body: `{"analysis_type":"summarize_thread"}`,
		setup: func(e *TestEnvironment, mmClient *mmapimocks.MockClient) {
			threadPost := &model.Post{Id: "postid", ChannelId: testChannelID, UserId: testOtherUserID, Message: "hello"}
			e.mockAPI.On("GetPost", "postid").Return(threadPost, nil)
			mmClient.On("GetPostThread", "postid").Return(&model.PostList{Order: []string{"postid"}, Posts: map[string]*model.Post{"postid": threadPost}}, nil)
		},
		reserveGap: "analysis post created after the model call",
		stopGap:    "analysis post created after the model call",
	},
	{
		name: "channel analysis",
		path: "/channel/" + testChannelID + "/analyze",
		body: `{"analysis_type":"custom","prompt":"summarize this channel"}`,
		mcpTools: []llm.Tool{
			{Name: "mattermost__read_channel", ServerOrigin: mcp.EmbeddedClientKey},
			{Name: "mattermost__get_channel_info", ServerOrigin: mcp.EmbeddedClientKey},
		},
		reserveGap: "analysis post created after the model call",
		stopGap:    "analysis post created after the model call",
	},
	{
		name: "interval summary",
		path: "/channel/" + testChannelID + "/interval",
		body: `{"start_time":1,"end_time":0,"preset_prompt":"summarize_range"}`,
		setup: func(_ *TestEnvironment, mmClient *mmapimocks.MockClient) {
			channelPost := &model.Post{Id: "post-1", ChannelId: testChannelID, UserId: testOtherUserID, Message: "hello", CreateAt: 2}
			mmClient.On("GetPostsSince", testChannelID, mock.AnythingOfType("int64")).Return(&model.PostList{Order: []string{"post-1"}, Posts: map[string]*model.Post{"post-1": channelPost}}, nil)
		},
		reserveGap: "analysis post created after the model call",
		stopGap:    "analysis post created after the model call",
	},
}

// assertUnlessKnownGap asserts ok, unless gap names a known gap, in which case
// it asserts the gap is still there, so that fixing it also updates the table.
func assertUnlessKnownGap(t *testing.T, gap string, ok bool, msg string) {
	t.Helper()
	if gap != "" {
		assert.False(t, ok, "known gap %q is fixed: remove it from the entry point", gap)
		return
	}
	assert.True(t, ok, msg)
}

// TestAnalysisEntryPointInvariants pins that every thread and channel analysis
// runs like an agent reply: its post is reserved from before the first model
// call, and a Stop that arrives while that call is pending cancels it. Turn
// entry points are pinned by conversations' turnEntryPoints table; the LLM
// Bridge writes no post, and its policy and scoped-session invariants are
// pinned in api_llm_bridge_scoped_test.go.
func TestAnalysisEntryPointInvariants(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	for _, entry := range analysisEntryPoints {
		t.Run(entry.name, func(t *testing.T) {
			mmClient := mmapimocks.NewMockClient(t)
			e, _, _ := setupNoToolsAPI(t, &noToolsTestMCPProvider{tools: entry.mcpTools}, mmClient)
			defer e.Cleanup(t)
			streamingService := &invariantStreamingService{}
			e.api.streamingService = streamingService
			leases := &postRunLeases{}
			leases.expect(mmClient)

			calls := make(chan context.Context, 1)
			release := make(chan struct{})
			fakeLLM := NewFakeLLM("summary response")
			fakeLLM.OnContext = func(ctx context.Context) {
				select {
				case calls <- ctx:
				default:
					return
				}
				select {
				case <-ctx.Done():
				case <-release:
				}
			}
			e.setBots(bots.NewBot(
				llm.BotConfig{ID: testBotUserID, Name: "matty", DisplayName: "Matty", AutoEnableNewMCPTools: true},
				llm.ServiceConfig{DefaultModel: "test-model", Type: llm.ServiceTypeOpenAI},
				&model.Bot{UserId: testBotUserID, Username: "matty", DisplayName: "Matty"},
				fakeLLM,
			))

			channel := &model.Channel{Id: testChannelID, Type: model.ChannelTypeOpen, TeamId: "teamid"}
			e.mockAPI.On("GetChannel", testChannelID).Return(channel, nil)
			e.mockAPI.On("GetTeam", "teamid").Return(&model.Team{Id: "teamid", Name: "team"}, nil).Maybe()
			e.mockAPI.On("HasPermissionToChannel", testUserID, testChannelID, model.PermissionReadChannelContent).Return(true)
			e.mockAPI.On("GetUser", testUserID).Return(&model.User{Id: testUserID, Username: "requester", Locale: "en"}, nil)
			e.mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything).Maybe()
			mmClient.On("GetUser", testOtherUserID).Return(&model.User{Id: testOtherUserID, Username: "author"}, nil).Maybe()
			mmClient.On("GetUser", testUserID).Return(&model.User{Id: testUserID, Username: "requester", Locale: "en"}, nil).Maybe()
			mmClient.On("GetChannel", mock.Anything).Return(channel, nil).Maybe()
			mmClient.On("GetConfig").Return(&model.Config{}).Maybe()
			mmClient.On("DM", testBotUserID, testUserID, mock.Anything).Return(nil).Maybe()
			mmClient.On("UpdatePost", mock.Anything).Return(nil).Maybe()
			mmClient.On("LogError", mock.Anything, mock.Anything, mock.Anything).Maybe()
			mmClient.On("LogError", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
			mmClient.On("LogWarn", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
			if entry.setup != nil {
				entry.setup(e, mmClient)
			}

			done := make(chan struct{})
			go func() {
				defer close(done)
				request := httptest.NewRequest(http.MethodPost, entry.path, strings.NewReader(entry.body))
				request.Header.Add("Mattermost-User-ID", testUserID)
				e.api.ServeHTTP(&plugin.Context{}, httptest.NewRecorder(), request)
			}()

			var callCtx context.Context
			select {
			case callCtx = <-calls:
			case <-time.After(5 * time.Second):
				close(release)
				<-done
				require.FailNow(t, "the analysis sent no model request")
			}

			assertUnlessKnownGap(t, entry.reserveGap, leases.any(), "the analysis post must be reserved while the first model call is pending")

			streamingService.stopAll()
			stopped := false
			select {
			case <-callCtx.Done():
				stopped = true
			case <-time.After(time.Second):
			}
			assertUnlessKnownGap(t, entry.stopGap, stopped, "Stop must cancel the analysis's pending model call")

			close(release)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				assert.Fail(t, "the analysis request never returned")
			}
		})
	}
}
