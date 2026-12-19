// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/lifecycle"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost-plugin-agents/v2/postrun"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const toolRunPostID = "approval-post-id"

// toolRunFixture is an approval post whose anchor turn has pending tool calls,
// wired through HandleToolCall with a resolver the test controls.
type toolRunFixture struct {
	c         *Conversations
	convStore *loadedStateFlowStore
	conv      *store.Conversation
	mmClient  *mocks.MockClient
	streaming *followUpStatusStreamingService
	lm        *loadedStateLLM
	post      *model.Post
	channel   *model.Channel

	cancelRoot context.CancelCauseFunc

	executions atomic.Int32
	running    chan struct{}
	release    chan struct{}

	// failUpdates makes UpdatePost fail, as when the post cannot be marked.
	failUpdates atomic.Bool

	mu         sync.Mutex
	heartbeats int
	// controls are the post's streaming controls clients were sent, in order.
	controls []string
	updates  []*model.Post
	// toolCtx is the context the latest execution ran with.
	toolCtx context.Context
}

// newToolRunFixture seeds toolIDs as pending calls. Each execution signals
// running and then waits for release or, when honorCancel is set, for its
// context to be canceled.
func newToolRunFixture(t *testing.T, dm bool, honorCancel bool, toolIDs ...string) *toolRunFixture {
	t.Helper()
	f := &toolRunFixture{
		running: make(chan struct{}, len(toolIDs)),
		release: make(chan struct{}),
		lm:      &loadedStateLLM{},
	}
	f.convStore, f.conv = loadedStateConversationStore()

	blocks := make([]conversation.ContentBlock, 0, len(toolIDs)+1)
	blocks = append(blocks, conversation.ContentBlock{Type: conversation.BlockTypeText, Text: "Let me look that up."})
	for _, id := range toolIDs {
		blocks = append(blocks, conversation.ContentBlock{
			Type: conversation.BlockTypeToolUse, ID: id, Name: "jira__get_issue",
			Input: json.RawMessage(`{}`), Status: conversation.StatusPending, Shared: new(false),
		})
	}
	seedClaimTestTurns(t, f.convStore, f.conv.ID, toolRunPostID, blocks, nil)

	f.post = &model.Post{Id: toolRunPostID, UserId: "bot-id", ChannelId: "channel-id", Message: "Let me look that up."}
	f.post.AddProp(streaming.ConversationIDProp, f.conv.ID)
	f.channel = &model.Channel{Id: "channel-id", TeamId: "team-id", Type: model.ChannelTypeOpen}
	if dm {
		f.post.ChannelId = "dm-channel"
		f.channel = &model.Channel{Id: "dm-channel", Type: model.ChannelTypeDirect, Name: "bot-id__" + testRequesterID}
	}

	f.streaming = &followUpStatusStreamingService{convStore: f.convStore, postID: toolRunPostID}
	f.c = newClaimTestConversations(t, f.convStore, f.lm, &f.streaming.loadedStateStreamingService,
		func(ctx context.Context, _ *llm.Context, _ llm.ToolArgumentGetter) (string, error) {
			f.executions.Add(1)
			f.mu.Lock()
			f.toolCtx = ctx
			f.mu.Unlock()
			f.running <- struct{}{}
			if honorCancel {
				select {
				case <-ctx.Done():
					return "", context.Cause(ctx)
				case <-f.release:
				}
			} else {
				<-f.release
			}
			return "result", nil
		})
	f.c.streamingService = f.streaming

	root, cancelRoot := context.WithCancelCause(context.Background())
	t.Cleanup(func() { cancelRoot(nil) })
	f.cancelRoot = cancelRoot
	f.c.SetRootContext(root)

	f.mmClient = f.c.mmClient.(*mocks.MockClient)
	for _, method := range []string{"LogWarn", "LogError"} {
		f.mmClient.On(method, mock.Anything).Maybe().Return()
		for args := []any{mock.Anything}; len(args) <= 9; args = append(args, mock.Anything) {
			f.mmClient.On(method, args...).Maybe().Return()
		}
	}
	f.mmClient.On("GetChannel", mock.Anything).Maybe().Return(f.channel, nil)
	// Replace the catch-all allowPostRunReservation registers, so the run's
	// controls are recorded.
	f.mmClient.ExpectedCalls = slices.DeleteFunc(f.mmClient.ExpectedCalls, func(call *mock.Call) bool {
		return call.Method == "PublishWebSocketEvent"
	})
	f.mmClient.On("PublishWebSocketEvent", "postupdate", mock.Anything, mock.Anything).Maybe().Run(func(args mock.Arguments) {
		payload := args.Get(1).(map[string]any)
		if payload["post_id"] != toolRunPostID {
			return
		}
		control, _ := payload["control"].(string)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.controls = append(f.controls, control)
		if control == streaming.PostStreamingControlHeartbeat {
			f.heartbeats++
		}
	}).Return()
	f.mmClient.EXPECT().GetPost(toolRunPostID).RunAndReturn(func(string) (*model.Post, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.updates) > 0 {
			return f.updates[len(f.updates)-1].Clone(), nil
		}
		return f.post.Clone(), nil
	}).Maybe()
	f.mmClient.EXPECT().UpdatePost(mock.Anything).RunAndReturn(func(post *model.Post) error {
		if f.failUpdates.Load() {
			return errors.New("update failed")
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.updates = append(f.updates, post.Clone())
		return nil
	}).Maybe()
	return f
}

// click runs the approval asynchronously and returns its result channel.
func (f *toolRunFixture) click(toolIDs ...string) <-chan error {
	errCh := make(chan error, 1)
	go func() {
		errCh <- f.c.HandleToolCall(context.Background(), testRequesterID, f.post, f.channel, toolIDs, nil)
	}()
	return errCh
}

func (f *toolRunFixture) waitRunning(t *testing.T) {
	t.Helper()
	select {
	case <-f.running:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "approved tool never started")
	}
}

func (f *toolRunFixture) waitResult(t *testing.T, errCh <-chan error) error {
	t.Helper()
	select {
	case err := <-errCh:
		return err
	case <-time.After(5 * time.Second):
		require.FailNow(t, "HandleToolCall did not return")
		return nil
	}
}

func (f *toolRunFixture) anchor(t *testing.T) store.Turn {
	t.Helper()
	turn, err := f.convStore.GetTurnByPostID(toolRunPostID)
	require.NoError(t, err)
	require.NotNil(t, turn)
	return *turn
}

func (f *toolRunFixture) anchorStatuses(t *testing.T) []string {
	t.Helper()
	blocks, err := conversation.UnmarshalBlocks(f.anchor(t).Content)
	require.NoError(t, err)
	var statuses []string
	for _, b := range blocks {
		if b.Type == conversation.BlockTypeToolUse {
			statuses = append(statuses, b.Status)
		}
	}
	return statuses
}

func (f *toolRunFixture) heartbeatCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.heartbeats
}

// postControls returns the post's streaming controls clients were sent,
// heartbeats left out.
func (f *toolRunFixture) postControls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var controls []string
	for _, control := range f.controls {
		if control != streaming.PostStreamingControlHeartbeat {
			controls = append(controls, control)
		}
	}
	return controls
}

// lastControl returns the last streaming control, heartbeats included, that
// clients were sent for the post.
func (f *toolRunFixture) lastControl() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.controls) == 0 {
		return ""
	}
	return f.controls[len(f.controls)-1]
}

func (f *toolRunFixture) postUpdates() []*model.Post {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*model.Post(nil), f.updates...)
}

// followUpStatusStreamingService records the anchor turn's status when the
// follow-up stream starts, and how often the post's streaming context was held.
type followUpStatusStreamingService struct {
	loadedStateStreamingService
	convStore *loadedStateFlowStore
	postID    string

	mu              sync.Mutex
	statusAtStream  string
	streamStarted   bool
	contextAcquired int
}

func (s *followUpStatusStreamingService) GetStreamingContext(ctx context.Context, postID string) (context.Context, error) {
	if postID == s.postID {
		s.mu.Lock()
		s.contextAcquired++
		s.mu.Unlock()
	}
	return s.loadedStateStreamingService.GetStreamingContext(ctx, postID)
}

func (s *followUpStatusStreamingService) StreamContinuationToPost(ctx context.Context, stream *llm.TextStreamResult, post *model.Post, locale, userID string) {
	if post.Id == s.postID {
		if turn, err := s.convStore.GetTurnByPostID(post.Id); err == nil && turn != nil {
			s.mu.Lock()
			s.statusAtStream = turn.Status
			s.streamStarted = true
			s.mu.Unlock()
		}
	}
	s.loadedStateStreamingService.StreamContinuationToPost(ctx, stream, post, locale, userID)
}

func TestHandleToolCallKeepsClaimedTurnStreamingWhileToolsRun(t *testing.T) {
	f := newToolRunFixture(t, true, false, "tool-use-1")
	f.c.SetToolRunHeartbeatInterval(5 * time.Millisecond)

	errCh := f.click("tool-use-1")
	f.waitRunning(t)

	running := f.anchor(t)
	assert.Equal(t, store.TurnStatusStreaming, running.Status, "a claimed turn is streaming while its tools run")
	assert.Equal(t, []string{conversation.StatusAccepted}, f.anchorStatuses(t))
	assert.Equal(t, int64(1), f.c.ActiveToolRuns())
	firstBeat := running.UpdatedAt
	require.Eventually(t, func() bool {
		return f.anchor(t).UpdatedAt > firstBeat && f.heartbeatCount() >= 2
	}, 5*time.Second, 5*time.Millisecond, "the run must heartbeat its turn and its post")

	close(f.release)
	require.NoError(t, f.waitResult(t, errCh))
	f.streaming.waitForStreaming()

	assert.Equal(t, store.TurnStatusComplete, f.anchor(t).Status)
	assert.Equal(t, []string{conversation.StatusSuccess}, f.anchorStatuses(t))
	f.streaming.mu.Lock()
	assert.True(t, f.streaming.streamStarted, "a DM approval streams the follow-up")
	assert.Equal(t, store.TurnStatusComplete, f.streaming.statusAtStream, "the run ends before the follow-up stream takes the post")
	f.streaming.mu.Unlock()
	assert.Equal(t, int64(0), f.c.ActiveToolRuns())
	assert.Empty(t, f.postUpdates(), "a finished run does not mark the post")
}

// TestHandleToolCallStopsWhenItsTurnCannotBeKeptFresh pins that an approved
// tool run whose turn heartbeats keep failing stops itself well before a
// recovery sweep could treat the turn as abandoned and hand the post to
// another run.
func TestHandleToolCallStopsWhenItsTurnCannotBeKeptFresh(t *testing.T) {
	prevMaxAge := toolRunHeartbeatMaxAge
	toolRunHeartbeatMaxAge = 50 * time.Millisecond
	t.Cleanup(func() { toolRunHeartbeatMaxAge = prevMaxAge })

	f := newToolRunFixture(t, true, true, "tool-use-1")
	f.c.SetToolRunHeartbeatInterval(5 * time.Millisecond)
	f.convStore.mu.Lock()
	f.convStore.touchErr = errors.New("database unavailable")
	f.convStore.mu.Unlock()

	errCh := f.click("tool-use-1")
	f.waitRunning(t)

	select {
	case err := <-errCh:
		require.ErrorIs(t, err, ErrToolRunInterrupted)
	case <-time.After(2 * time.Second):
		close(f.release)
		require.Fail(t, "a run that cannot heartbeat its turn must stop")
	}
	assert.Zero(t, f.c.ActiveToolRuns())
}

func TestHandleToolCallInterruptedByShutdown(t *testing.T) {
	tests := []struct {
		name        string
		honorCancel bool
		// pluginLifecycle runs against the plugin's own root context,
		// canceled by lifecycle.Shutdown as OnDeactivate does.
		pluginLifecycle bool
	}{
		{name: "running tool stops on cancellation", honorCancel: true},
		{name: "running tool ignores cancellation and finishes", honorCancel: false},
		{name: "plugin lifecycle shutdown", honorCancel: true, pluginLifecycle: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newToolRunFixture(t, true, tt.honorCancel, "tool-use-1", "tool-use-2")
			shutdown := func() { f.cancelRoot(lifecycle.ErrShutdown) }
			if tt.pluginLifecycle {
				lifecycle.Start()
				// Later tests run on the default root; leave it live.
				t.Cleanup(lifecycle.Start)
				f.c.rootCtx = nil
				shutdown = lifecycle.Shutdown
			}

			errCh := f.click("tool-use-1", "tool-use-2")
			f.waitRunning(t)

			// What OnDeactivate does: cancel the root, then wait (bounded)
			// for runs to finish.
			shutdown()
			if !tt.honorCancel {
				close(f.release)
			}
			require.True(t, f.c.WaitForToolRuns(5*time.Second), "the shutdown wait must cover the run")

			// The interruption is recorded before the run stops counting.
			assert.Equal(t, store.TurnStatusInterrupted, f.anchor(t).Status)
			updates := f.postUpdates()
			require.Len(t, updates, 1)
			assert.Equal(t, streaming.InterruptedReasonShutdown, updates[0].GetProp(streaming.InterruptedProp))
			assert.Equal(t, "Let me look that up.", updates[0].Message, "the post message is kept")

			err := f.waitResult(t, errCh)
			require.ErrorIs(t, err, ErrToolRunInterrupted)
			assert.Equal(t, int32(1), f.executions.Load(), "no further approved tool starts after shutdown")
			assert.Equal(t, []string{conversation.StatusInterrupted, conversation.StatusInterrupted}, f.anchorStatuses(t),
				"interrupted calls are never offered for approval again")
			assert.Equal(t, 0, countToolResultTurns(t, f.convStore, f.conv.ID))
			assert.False(t, f.streaming.streamStarted, "no follow-up is streamed")

			turns, err := f.convStore.GetTurnsForConversation(f.conv.ID)
			require.NoError(t, err)
			assert.Equal(t, conversation.ApprovalStageDone, conversation.ComputePostApprovalState(turns, toolRunPostID))

			retryErr := f.c.HandleToolCall(context.Background(), testRequesterID, f.post, f.channel, []string{"tool-use-1", "tool-use-2"}, nil)
			require.ErrorIs(t, retryErr, ErrStaleToolClick)
			assert.Equal(t, int32(1), f.executions.Load(), "a retry must not re-run the calls")
		})
	}
}

// A recovery sweep that declared the run lost has the final word: results
// that arrive afterwards are not written as if nothing happened.
func TestHandleToolCallKeepsSweepVerdict(t *testing.T) {
	tests := []struct {
		name      string
		heartbeat time.Duration
		toolIDs   []string
		// finish lets the running tool return after the sweep.
		finish func(f *toolRunFixture)
	}{
		{
			name:      "tool finishes after the sweep",
			heartbeat: time.Hour,
			toolIDs:   []string{"tool-use-1"},
			finish:    func(f *toolRunFixture) { close(f.release) },
		},
		{
			name:      "heartbeat notices the sweep and halts the remaining tools",
			heartbeat: 5 * time.Millisecond,
			toolIDs:   []string{"tool-use-1", "tool-use-2"},
			finish:    func(*toolRunFixture) {},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newToolRunFixture(t, true, true, tt.toolIDs...)
			f.c.SetToolRunHeartbeatInterval(tt.heartbeat)

			errCh := f.click(tt.toolIDs...)
			f.waitRunning(t)

			// What streaming.RecoverAbandonedStreams does to a stale turn.
			claimed, err := f.convStore.TransitionTurnStatus(f.anchor(t).ID, store.TurnStatusStreaming, store.TurnStatusInterrupted)
			require.NoError(t, err)
			require.True(t, claimed)
			tt.finish(f)

			require.ErrorIs(t, f.waitResult(t, errCh), ErrToolRunInterrupted)
			assert.Equal(t, store.TurnStatusInterrupted, f.anchor(t).Status)
			for _, status := range f.anchorStatuses(t) {
				assert.Equal(t, conversation.StatusInterrupted, status, "results are not written over the sweep's verdict")
			}
			assert.Equal(t, int32(1), f.executions.Load())
			assert.Equal(t, 0, countToolResultTurns(t, f.convStore, f.conv.ID))
			assert.False(t, f.streaming.streamStarted)
			assert.Empty(t, f.postUpdates(), "the sweep already marked the post")
			assert.Equal(t, int64(0), f.c.ActiveToolRuns())
		})
	}
}

// An approved tool run's heartbeats tell clients its post is being worked on
// (the composer and the sidebar show it as generating), so every way the run
// ends without handing the post to a follow-up stream must tell them it ended.
func TestHandleToolCallTellsClientsWhenTheRunEnds(t *testing.T) {
	tests := []struct {
		name string
		dm   bool
		// end ends the run once its tool is running.
		end     func(t *testing.T, f *toolRunFixture)
		wantErr error
		// wantFollowUp is set when a follow-up stream takes over the post,
		// which then tells clients itself.
		wantFollowUp bool
	}{
		{
			name: "channel results wait for a share decision",
			end:  func(_ *testing.T, f *toolRunFixture) { close(f.release) },
		},
		{
			name:         "a DM follow-up takes over the post",
			dm:           true,
			end:          func(_ *testing.T, f *toolRunFixture) { close(f.release) },
			wantFollowUp: true,
		},
		{
			name: "recovery marked the run interrupted",
			dm:   true,
			end: func(t *testing.T, f *toolRunFixture) {
				claimed, err := f.convStore.TransitionTurnStatus(f.anchor(t).ID, store.TurnStatusStreaming, store.TurnStatusInterrupted)
				require.NoError(t, err)
				require.True(t, claimed)
				close(f.release)
			},
			wantErr: ErrToolRunInterrupted,
		},
		{
			name: "the run's turn could not be kept fresh",
			dm:   true,
			end: func(_ *testing.T, f *toolRunFixture) {
				f.convStore.mu.Lock()
				f.convStore.touchErr = errors.New("database unavailable")
				f.convStore.mu.Unlock()
			},
			wantErr: ErrToolRunInterrupted,
		},
		{
			name:    "plugin shutdown",
			dm:      true,
			end:     func(_ *testing.T, f *toolRunFixture) { f.cancelRoot(lifecycle.ErrShutdown) },
			wantErr: ErrToolRunInterrupted,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prevMaxAge := toolRunHeartbeatMaxAge
			toolRunHeartbeatMaxAge = 50 * time.Millisecond
			t.Cleanup(func() { toolRunHeartbeatMaxAge = prevMaxAge })

			f := newToolRunFixture(t, tt.dm, true, "tool-use-1")
			f.c.SetToolRunHeartbeatInterval(5 * time.Millisecond)

			errCh := f.click("tool-use-1")
			f.waitRunning(t)
			require.Eventually(t, func() bool { return f.heartbeatCount() > 0 }, 5*time.Second, 5*time.Millisecond,
				"clients learn of the run from its heartbeats")
			tt.end(t, f)

			err := f.waitResult(t, errCh)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			f.streaming.waitForStreaming()

			f.streaming.mu.Lock()
			followUp := f.streaming.streamStarted
			f.streaming.mu.Unlock()
			require.Equal(t, tt.wantFollowUp, followUp)
			if tt.wantFollowUp {
				assert.Empty(t, f.postControls(), "the follow-up stream tells clients when it ends")
				return
			}
			assert.Equal(t, []string{streaming.PostStreamingControlEnd}, f.postControls())
			assert.Equal(t, streaming.PostStreamingControlEnd, f.lastControl(), "no heartbeat may follow the end")
		})
	}
}

// stoppableStreamingService holds runs' cancel handles in a real post stream
// service, so StopStreaming stops a run as the Stop route does.
type stoppableStreamingService struct {
	*followUpStatusStreamingService
	posts *streaming.MMPostStreamService
}

func (s *stoppableStreamingService) GetStreamingContext(ctx context.Context, postID string) (context.Context, error) {
	return s.posts.GetStreamingContext(ctx, postID)
}

func (s *stoppableStreamingService) StopStreaming(postID string) {
	s.posts.StopStreaming(postID)
}

func (s *stoppableStreamingService) FinishStreaming(postID string) {
	s.posts.FinishStreaming(postID)
}

// A Stop while the first of two approved tools runs ends the run: the second
// never starts and is recorded as not run, nothing is left awaiting a share
// decision, no follow-up streams, and the post is marked stopped and ended for
// clients as a stopped stream is.
func TestHandleToolCallStopEndsTheRun(t *testing.T) {
	tests := []struct {
		name string
		dm   bool
		// honorCancel makes the running tool return when stopped; otherwise
		// it finishes regardless.
		honorCancel bool
		// wantStatuses are the anchor's tool_use statuses after the run.
		wantStatuses []string
		// wantResults are the recorded results by tool_use ID, and whether
		// each is shared.
		wantResults map[string]string
		wantShared  map[string]bool
	}{
		{
			name:         "DM, the running tool stops",
			dm:           true,
			honorCancel:  true,
			wantStatuses: []string{conversation.StatusInterrupted, conversation.StatusRejected},
			wantResults:  map[string]string{"tool-use-2": conversation.NotExecutedToolResult},
			wantShared:   map[string]bool{"tool-use-2": true},
		},
		{
			name:         "DM, the running tool finishes",
			dm:           true,
			wantStatuses: []string{conversation.StatusSuccess, conversation.StatusRejected},
			wantResults:  map[string]string{"tool-use-1": "result", "tool-use-2": conversation.NotExecutedToolResult},
			wantShared:   map[string]bool{"tool-use-1": true, "tool-use-2": true},
		},
		{
			name:         "channel, the running tool stops",
			honorCancel:  true,
			wantStatuses: []string{conversation.StatusInterrupted, conversation.StatusRejected},
			wantResults:  map[string]string{"tool-use-2": conversation.NotExecutedToolResult},
			wantShared:   map[string]bool{"tool-use-2": true},
		},
		{
			name:         "channel, the running tool finishes and its result is kept private",
			wantStatuses: []string{conversation.StatusSuccess, conversation.StatusRejected},
			wantResults:  map[string]string{"tool-use-1": "result", "tool-use-2": conversation.NotExecutedToolResult},
			wantShared:   map[string]bool{"tool-use-1": false, "tool-use-2": true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newToolRunFixture(t, tt.dm, tt.honorCancel, "tool-use-1", "tool-use-2")
			posts := streaming.NewMMPostStreamService(f.mmClient, nil)
			f.c.streamingService = &stoppableStreamingService{followUpStatusStreamingService: f.streaming, posts: posts}

			errCh := f.click("tool-use-1", "tool-use-2")
			f.waitRunning(t)
			f.mu.Lock()
			toolCtx := f.toolCtx
			f.mu.Unlock()

			// Stop waits for the run to end, as the Stop route does.
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				posts.StopStreaming(toolRunPostID)
			}()
			<-toolCtx.Done()
			if !tt.honorCancel {
				close(f.release)
			}

			require.NoError(t, f.waitResult(t, errCh))
			<-stopped
			assert.EqualValues(t, 1, f.executions.Load(), "no tool starts after Stop")
			assert.Equal(t, tt.wantStatuses, f.anchorStatuses(t))
			assert.Equal(t, store.TurnStatusComplete, f.anchor(t).Status)

			turns, err := f.convStore.GetTurnsForConversation(f.conv.ID)
			require.NoError(t, err)
			results := map[string]string{}
			shared := map[string]bool{}
			for _, turn := range turns {
				if turn.Role != "tool_result" {
					continue
				}
				blocks, unmarshalErr := conversation.UnmarshalBlocks(turn.Content)
				require.NoError(t, unmarshalErr)
				for _, b := range blocks {
					if !strings.HasPrefix(b.ToolUseID, "tool-use-") {
						continue // the seeded earlier round
					}
					results[b.ToolUseID] = b.Content
					shared[b.ToolUseID] = b.Shared != nil && *b.Shared
					assert.NotNil(t, b.DecidedAt, "result for %s awaits a share decision after Stop", b.ToolUseID)
				}
			}
			assert.Equal(t, tt.wantResults, results)
			assert.Equal(t, tt.wantShared, shared)

			f.streaming.mu.Lock()
			followUp := f.streaming.streamStarted
			f.streaming.mu.Unlock()
			assert.False(t, followUp, "a stopped run streams no follow-up")
			markedStopped := slices.ContainsFunc(f.postUpdates(), func(p *model.Post) bool {
				return p.GetProp(streaming.GenerationStoppedProp) == true
			})
			assert.True(t, markedStopped, "the post is marked stopped")
			assert.Equal(t, []string{streaming.PostStreamingControlCancel, streaming.PostStreamingControlEnd}, f.postControls())
		})
	}
}

// An approval run that loses its post while a tool that ignores cancellation
// runs writes nothing once the tool returns, whether a Stop or a shutdown also
// ended it: another run may own the post by then. Its turn stays streaming
// for the recovery sweep.
func TestToolRunThatLostItsPostWritesNothing(t *testing.T) {
	tests := []struct {
		name string
		// stop stops the run before it loses its post; shutdown shuts the
		// plugin down after.
		stop, shutdown bool
	}{
		{name: "stopped first", stop: true},
		{name: "shut down after", shutdown: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			postRunReservationRenewInterval = time.Millisecond
			t.Cleanup(func() { postRunReservationRenewInterval = streaming.StaleStreamThreshold / 3 })
			f := newToolRunFixture(t, true, false, "tool-use-1")
			posts := streaming.NewMMPostStreamService(f.mmClient, nil)
			f.c.streamingService = &stoppableStreamingService{followUpStatusStreamingService: f.streaming, posts: posts}
			// Once taken, the reservation is another run's: renewals find it
			// gone.
			var taken atomic.Bool
			isTaken := mock.MatchedBy(func(key string) bool { return taken.Load() && strings.HasPrefix(key, postrun.KeyPrefix) })
			lost := make(chan struct{})
			var lostOnce sync.Once
			f.mmClient.On("KVCompareAndSetWithExpiry", isTaken, mock.Anything, mock.Anything, mock.Anything).Return(false, nil).Maybe()
			f.mmClient.On("LogWarn", "Post run reservation was lost; stopping the run", mock.Anything, mock.Anything).
				Run(func(mock.Arguments) { lostOnce.Do(func() { close(lost) }) }).Maybe()
			// The first matching expectation wins, so these go ahead of the
			// fixture's catch-alls.
			calls := f.mmClient.ExpectedCalls
			f.mmClient.ExpectedCalls = slices.Concat(calls[len(calls)-2:], calls[:len(calls)-2])

			errCh := f.click("tool-use-1")
			f.waitRunning(t)
			stopped := make(chan struct{})
			if tt.stop {
				go func() {
					defer close(stopped)
					posts.StopStreaming(toolRunPostID)
				}()
				f.mu.Lock()
				toolCtx := f.toolCtx
				f.mu.Unlock()
				<-toolCtx.Done()
			} else {
				close(stopped)
			}
			taken.Store(true)
			select {
			case <-lost:
			case <-time.After(5 * time.Second):
				close(f.release)
				require.FailNow(t, "the run never found its reservation taken")
			}
			if tt.shutdown {
				f.cancelRoot(lifecycle.ErrShutdown)
			}
			close(f.release)

			require.ErrorIs(t, f.waitResult(t, errCh), ErrToolRunInterrupted)
			<-stopped
			assert.Empty(t, f.postControls(), "a run that lost its post must not tell clients how it ended")
			for _, update := range f.postUpdates() {
				assert.Nil(t, update.GetProp(streaming.GenerationStoppedProp), "a run that lost its post must not mark it stopped")
				assert.Nil(t, update.GetProp(streaming.InterruptedProp), "a run that lost its post must not mark it interrupted")
			}
			assert.Equal(t, store.TurnStatusStreaming, f.anchor(t).Status, "the turn is left to the recovery sweep")
			turns, err := f.convStore.GetTurnsForConversation(f.conv.ID)
			require.NoError(t, err)
			for _, turn := range turns {
				blocks, unmarshalErr := conversation.UnmarshalBlocks(turn.Content)
				require.NoError(t, unmarshalErr)
				for _, b := range blocks {
					assert.NotEqual(t, "tool-use-1", b.ToolUseID, "a run that lost its post must not save its results")
				}
			}
		})
	}
}

// Regenerate must not start a second run over a live approval run, and must be
// available once the run was interrupted.
func TestHandleRegenerateDuringApprovalRun(t *testing.T) {
	f := newToolRunFixture(t, true, true, "tool-use-1")
	f.c.SetToolRunHeartbeatInterval(5 * time.Millisecond)

	errCh := f.click("tool-use-1")
	f.waitRunning(t)

	err := f.c.HandleRegenerate(context.Background(), testRequesterID, f.post, f.channel)
	require.ErrorIs(t, err, streaming.ErrAlreadyStreamingToPost)

	f.cancelRoot(lifecycle.ErrShutdown)
	require.ErrorIs(t, f.waitResult(t, errCh), ErrToolRunInterrupted)

	require.False(t, f.streaming.streamStarted)
	f.streaming.mu.Lock()
	acquiredBefore := f.streaming.contextAcquired
	f.streaming.mu.Unlock()

	// The fixture post has no regenerate source, so regenerate fails after it
	// took over the post; only getting that far matters here.
	err = f.c.HandleRegenerate(context.Background(), testRequesterID, f.post, f.channel)
	assert.NotErrorIs(t, err, streaming.ErrAlreadyStreamingToPost)
	f.streaming.mu.Lock()
	assert.Greater(t, f.streaming.contextAcquired, acquiredBefore, "regenerate takes over an interrupted approval post")
	f.streaming.mu.Unlock()
}

// When shutdown cannot stamp the post, the run's turn goes back to streaming
// for the recovery sweep, which must find it stale at once rather than after
// a fresh heartbeat timeout.
func TestHandleToolCallShutdownWithUnmarkablePostLeavesTurnForRecovery(t *testing.T) {
	f := newToolRunFixture(t, true, true, "tool-use-1")
	f.failUpdates.Store(true)

	errCh := f.click("tool-use-1")
	f.waitRunning(t)
	f.cancelRoot(lifecycle.ErrShutdown)
	require.True(t, f.c.WaitForToolRuns(5*time.Second))

	require.ErrorIs(t, f.waitResult(t, errCh), ErrToolRunInterrupted)
	assert.Equal(t, store.TurnStatusStreaming, f.anchor(t).Status, "the unmarked turn stays streaming for the sweep")
	live, err := f.convStore.HasLiveStreamingTurn(toolRunPostID, streaming.StaleStreamThreshold.Milliseconds())
	require.NoError(t, err)
	assert.False(t, live, "recovery must see the turn as abandoned immediately")
}

// A call the user rejected is decided when the decision is claimed, so a run
// interrupted while the approved calls execute leaves it rejected (it never
// started) and the approved one interrupted (its outcome is unknown).
func TestHandleToolCallInterruptedRunKeepsRejectedCallsRejected(t *testing.T) {
	f := newToolRunFixture(t, true, true, "tool-use-1", "tool-use-2")

	errCh := f.click("tool-use-1")
	f.waitRunning(t)
	assert.Equal(t, []string{conversation.StatusAccepted, conversation.StatusRejected}, f.anchorStatuses(t), "the claim records each call's decision")

	f.cancelRoot(lifecycle.ErrShutdown)
	require.True(t, f.c.WaitForToolRuns(5*time.Second))
	require.ErrorIs(t, f.waitResult(t, errCh), ErrToolRunInterrupted)

	assert.Equal(t, store.TurnStatusInterrupted, f.anchor(t).Status)
	assert.Equal(t, []string{conversation.StatusInterrupted, conversation.StatusRejected}, f.anchorStatuses(t))

	req, err := f.c.convService.BuildCompletionRequest(f.conv, &llm.Context{}, conversation.BuildOptions{AllowUnsharedToolContent: true})
	require.NoError(t, err)
	results := map[string]string{}
	for _, post := range req.Posts {
		for _, call := range post.ToolUse {
			results[call.ID] = call.Result
		}
	}
	assert.Equal(t, conversation.InterruptedToolResult, results["tool-use-1"])
	assert.Equal(t, conversation.MissingToolResultContent, results["tool-use-2"], "a rejected call is never replayed as possibly run")
}

// A click whose archived conversation cannot be restored fails after its
// decision was claimed but before any tool starts, and the claim is undone so
// the turn is decidable again.
func TestHandleToolCallRestoreFailureUndoesTheClaim(t *testing.T) {
	f := newToolRunFixture(t, true, true, "tool-use-1")
	f.c.convService = conversation.NewService(f.convStore, nil, f.mmClient, nil)
	before := f.anchor(t)
	rootID := "root-post"
	archivedAt := model.GetMillis()
	f.convStore.mu.Lock()
	f.convStore.conversations[f.conv.ID].RootPostID = &rootID
	f.convStore.conversations[f.conv.ID].DeleteAt = archivedAt
	f.convStore.mu.Unlock()
	var rootLookups atomic.Int32
	f.mmClient.EXPECT().GetPost(rootID).RunAndReturn(func(string) (*model.Post, error) {
		// The second lookup is the restore's: someone else re-archives the
		// conversation meanwhile, so restoring the version we saw fails.
		if rootLookups.Add(1) == 2 {
			f.convStore.mu.Lock()
			f.convStore.conversations[f.conv.ID].DeleteAt = archivedAt + 1
			f.convStore.mu.Unlock()
		}
		return &model.Post{Id: rootID}, nil
	}).Maybe()

	err := f.c.HandleToolCall(context.Background(), testRequesterID, f.post, f.channel, []string{"tool-use-1"}, nil)

	require.ErrorIs(t, err, conversation.ErrConversationArchived)
	assert.Equal(t, int32(0), f.executions.Load(), "no tool starts")
	after := f.anchor(t)
	assert.Equal(t, before.Status, after.Status, "the turn is no longer claimed")
	assert.JSONEq(t, string(before.Content), string(after.Content), "the calls are pending again")
}
