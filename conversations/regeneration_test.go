// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise/enterprisetest"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost-plugin-agents/v2/postrun"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// regenRecordingStreaming records the posts streamed into.
type regenRecordingStreaming struct {
	loadedStateStreamingService
	streamed []*model.Post
	// busy reports the post as streaming on this node.
	busy bool
}

func (s *regenRecordingStreaming) StreamToPost(_ context.Context, result *llm.TextStreamResult, post *model.Post, _ string, _ string) {
	_, _ = result.ReadAll()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.streamed = append(s.streamed, post)
}

func (s *regenRecordingStreaming) GetStreamingContext(ctx context.Context, postID string) (context.Context, error) {
	if s.busy {
		return nil, streaming.ErrAlreadyStreamingToPost
	}
	return s.loadedStateStreamingService.GetStreamingContext(ctx, postID)
}

// allowPostRunReservation backs the post run reservation with an in-memory
// compare-and-set, for tests that drive regenerate or tool decisions through
// a MockClient. It also allows the postupdate events a run publishes to its
// post's clients (heartbeats, and the end of an approval run).
func allowPostRunReservation(mm *mocks.MockClient) {
	mm.On("PublishWebSocketEvent", "postupdate", mock.Anything, mock.Anything).Maybe().Return()
	var mu sync.Mutex
	held := map[string]any{}
	isReservation := mock.MatchedBy(func(key string) bool { return strings.HasPrefix(key, postrun.KeyPrefix) })
	mm.On("KVCompareAndSetWithExpiry", isReservation, mock.Anything, mock.Anything, mock.Anything).
		Return(func(key string, oldValue, newValue any, _ time.Duration) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			if current, ok := held[key]; (oldValue == nil && ok) || (oldValue != nil && current != oldValue) {
				return false, nil
			}
			held[key] = newValue
			return true, nil
		}).Maybe()
	mm.On("KVCompareAndSet", isReservation, mock.Anything, nil).
		Return(func(key string, oldValue, _ any) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			if held[key] != oldValue {
				return false, nil
			}
			delete(held, key)
			return true, nil
		}).Maybe()
}

// fakeMeetingRegenerator records meeting summary regenerations.
type fakeMeetingRegenerator struct {
	postIDs []string
	during  func(ctx context.Context)
	err     error
}

// fakeMeetingSummaryProp marks a meeting summary post for
// fakeMeetingRegenerator, as the meetings service's transcript and recording
// props do.
const fakeMeetingSummaryProp = "fake_meeting_summary"

func (f *fakeMeetingRegenerator) IsSummaryPost(post *model.Post) bool {
	return post.GetProp(fakeMeetingSummaryProp) != nil
}

func (f *fakeMeetingRegenerator) BuildRegenerateRequest(ctx context.Context, _ *bots.Bot, llmContext *llm.Context, _ *store.Conversation, post *model.Post) (*llm.CompletionRequest, error) {
	f.postIDs = append(f.postIDs, post.Id)
	if f.during != nil {
		f.during(ctx)
	}
	if f.err != nil {
		return nil, f.err
	}
	return &llm.CompletionRequest{
		Posts: []llm.Post{
			{Role: llm.PostRoleSystem, Message: "summarize the meeting"},
			{Role: llm.PostRoleUser, Message: "the transcript"},
		},
		Context:          llmContext,
		Operation:        llm.OperationMeetingSummary,
		OperationSubType: llm.SubTypeRegenerate,
	}, nil
}

// regenerateConversation prepares, scrubs and runs a conversation regenerate
// of post as HandleRegenerate does, returning its stream and the release of
// what the run holds.
func (c *Conversations) regenerateConversation(ctx context.Context, policy *turnPolicy, post *model.Post) (*llm.TextStreamResult, func(), error) {
	prepared, err := c.prepareConversationRegenerate(ctx, policy, post)
	if err != nil {
		return nil, nil, err
	}
	if err = c.convService.DeleteResponseTurns(policy.conv.ID, post.Id); err != nil {
		prepared.release()
		return nil, nil, err
	}
	stream, _, err := prepared.run(ctx)
	if err != nil {
		prepared.release()
		return nil, nil, err
	}
	return stream, prepared.release, nil
}

// regenChannelTool is an embedded channel tool that records the channel_id it
// resolves with.
func regenChannelTool(name string, captured *string) llm.Tool {
	return llm.Tool{
		Name:         name,
		Description:  "channel tool",
		ServerOrigin: mcp.EmbeddedClientKey,
		Schema:       map[string]any{"type": "object"},
		Resolver: func(_ context.Context, _ *llm.Context, args llm.ToolArgumentGetter) (string, error) {
			var parsed struct {
				ChannelID string `json:"channel_id"`
			}
			if err := args(&parsed); err != nil {
				return "", err
			}
			*captured = parsed.ChannelID
			return "ok", nil
		},
	}
}

type regenPath string

const (
	pathSingleShot   regenPath = "single shot"
	pathConversation regenPath = "conversation"
	pathChannel      regenPath = "channel summary"
	pathMeeting      regenPath = "meeting summary"
)

// TestHandleRegenerate drives HandleRegenerate and checks which path it takes
// for each kind of post, and that it fails closed before any LLM call when a
// check does not pass.
func TestHandleRegenerate(t *testing.T) {
	const (
		userID          = testRequesterID
		botID           = "bot-id"
		otherBotID      = "other-bot-id"
		regenPostID     = "regen-post-id"
		threadID        = "thread-root-id"
		threadChannel   = "thread-channel"
		analyzedChannel = "analyzed-channel"
		sessionID       = "session-id"
		systemText      = "stored system prompt"
		userText        = "stored user turn"
		keptFileID      = "transcript-file"
	)

	allowThread := func(mm *mocks.MockClient) {
		mm.On("GetPost", threadID).Return(&model.Post{Id: threadID, ChannelId: threadChannel}, nil)
		mm.On("HasPermissionToChannel", userID, threadChannel, model.PermissionReadChannelContent).Return(true)
	}
	analyzed := func(readable bool) func(mm *mocks.MockClient) {
		return func(mm *mocks.MockClient) {
			mm.On("HasPermissionToChannel", userID, analyzedChannel, model.PermissionReadChannelContent).Return(readable)
			mm.On("GetChannel", analyzedChannel).Return(&model.Channel{Id: analyzedChannel, Type: model.ChannelTypeOpen, TeamId: "team-id"}, nil).Maybe()
			mm.On("HasPermissionToTeam", userID, "team-id", model.PermissionReadPublicChannel).Return(readable).Maybe()
		}
	}
	threadProps := map[string]any{ThreadIDProp: threadID, AnalysisTypeProp: "summarize_thread"}
	followUpProps := map[string]any{streaming.RespondingToProp: "user-post-id"}

	tests := []struct {
		name         string
		operation    string
		rootIsPost   bool
		postAuthor   string
		postProps    map[string]any
		licenseLevel enterprise.Level
		botConfig    func(*llm.BotConfig)
		meetingErr   error
		setupMM      func(mm *mocks.MockClient)
		wantPath     regenPath
		wantErr      string
		wantErrIs    error
		wantLicense  enterprise.Capability
		// anchorStreamingAge, when set, leaves the post's turn streaming with a
		// heartbeat that many milliseconds old.
		anchorStreamingAge int64
		reservedElsewhere  bool
		waitForRenewal     bool
		stolenMidRun       bool
		// savedToolRounds leaves tool rounds the dead run saved after its anchor.
		savedToolRounds bool
		// wantPostInterrupted expects the post repaired as the recovery sweep would.
		wantPostInterrupted bool
		streamingHere       bool
	}{
		{
			name:       "thread analysis post regenerates from its stored turn",
			operation:  llm.OperationThreadAnalysis,
			rootIsPost: true,
			postProps:  threadProps,
			setupMM:    allowThread,
			wantPath:   pathSingleShot,
		},
		{
			name:      "thread analysis follow-up regenerates as a conversation",
			operation: llm.OperationThreadAnalysis,
			postProps: followUpProps,
			wantPath:  pathConversation,
		},
		{
			name:       "thread analysis post without its thread fails",
			operation:  llm.OperationThreadAnalysis,
			rootIsPost: true,
			postProps:  map[string]any{AnalysisTypeProp: "summarize_thread"},
			wantErrIs:  ErrAnalysisSourceUnavailable,
		},
		{
			name:       "thread analysis without thread channel access fails",
			operation:  llm.OperationThreadAnalysis,
			rootIsPost: true,
			postProps:  threadProps,
			setupMM: func(mm *mocks.MockClient) {
				mm.On("GetPost", threadID).Return(&model.Post{Id: threadID, ChannelId: threadChannel}, nil)
				mm.On("HasPermissionToChannel", userID, threadChannel, model.PermissionReadChannelContent).Return(false)
				mm.On("GetChannel", threadChannel).Return(&model.Channel{Id: threadChannel, Type: model.ChannelTypePrivate}, nil)
			},
			wantErrIs: ErrAnalysisSourceUnavailable,
		},
		{
			name:       "channel summary rebinds tools to the analyzed channel",
			operation:  llm.OperationChannelSummary,
			rootIsPost: true,
			postProps:  map[string]any{AnalyzedChannelIDProp: analyzedChannel},
			setupMM:    analyzed(true),
			wantPath:   pathChannel,
		},
		{
			name:       "channel summary fails when the bot is blocked in the analyzed channel",
			operation:  llm.OperationChannelSummary,
			rootIsPost: true,
			postProps:  map[string]any{AnalyzedChannelIDProp: analyzedChannel},
			botConfig: func(cfg *llm.BotConfig) {
				cfg.ChannelAccessLevel = llm.ChannelAccessLevelBlock
				cfg.ChannelIDs = []string{analyzedChannel}
			},
			setupMM:   analyzed(true),
			wantErrIs: bots.ErrUsageRestriction,
		},
		{
			name:       "channel summary fails without analyzed channel access",
			operation:  llm.OperationChannelSummary,
			rootIsPost: true,
			postProps:  map[string]any{AnalyzedChannelIDProp: analyzedChannel},
			setupMM:    analyzed(false),
			wantErrIs:  ErrAnalysisSourceUnavailable,
		},
		{
			name:      "channel summary follow-up regenerates as a conversation",
			operation: llm.OperationChannelSummary,
			postProps: followUpProps,
			wantPath:  pathConversation,
		},
		{
			name:      "meeting summary from captions regenerates through meetings",
			operation: llm.OperationMeetingSummary,
			postProps: map[string]any{fakeMeetingSummaryProp: "transcript-post"},
			wantPath:  pathMeeting,
		},
		{
			name:      "meeting summary from a recording regenerates through meetings",
			operation: llm.OperationMeetingSummary,
			postProps: map[string]any{fakeMeetingSummaryProp: "recording-file"},
			wantPath:  pathMeeting,
		},
		{
			name:       "meeting summary denied by the transcript file policy",
			operation:  llm.OperationMeetingSummary,
			postProps:  map[string]any{fakeMeetingSummaryProp: "recording-file"},
			meetingErr: mmapi.ErrFileActionForbidden,
			wantErrIs:  mmapi.ErrFileActionForbidden,
		},
		{
			name:      "meeting follow-up regenerates as a conversation",
			operation: llm.OperationMeetingSummary,
			postProps: followUpProps,
			wantPath:  pathConversation,
		},
		{
			name:      "plain conversation post",
			operation: llm.OperationConversation,
			postProps: followUpProps,
			wantPath:  pathConversation,
		},
		{
			name:       "post by another bot than the conversation's is rejected",
			operation:  llm.OperationThreadAnalysis,
			rootIsPost: true,
			postAuthor: otherBotID,
			postProps:  threadProps,
			wantErr:    "not authored by the conversation's bot",
		},
		{
			name:      "interval summary follow-up regenerates as a conversation",
			operation: llm.OperationChannelInterval,
			postProps: followUpProps,
			wantPath:  pathConversation,
		},
		{
			name:       "interval summary post tagged no-regen is rejected",
			operation:  llm.OperationChannelInterval,
			rootIsPost: true,
			postProps:  map[string]any{streaming.NoRegen: "true"},
			wantErrIs:  ErrNotRegenerable,
		},
		{
			name:       "interval summary post without its no-regen tag still fails closed",
			operation:  llm.OperationChannelInterval,
			rootIsPost: true,
			wantErr:    "cannot be regenerated",
		},
		{
			name:      "unknown operation fails closed",
			operation: "something_new",
			postProps: followUpProps,
			wantErr:   "not supported",
		},
		{
			name:               "post still streaming on another node is refused",
			operation:          llm.OperationConversation,
			postProps:          followUpProps,
			anchorStreamingAge: 1_000,
			wantErrIs:          streaming.ErrAlreadyStreamingToPost,
		},
		{
			name:               "stale streaming turn from a dead node does not block",
			operation:          llm.OperationConversation,
			postProps:          followUpProps,
			anchorStreamingAge: 2 * streaming.StaleStreamThreshold.Milliseconds(),
			wantPath:           pathConversation,
		},
		{
			name:           "a regenerate outlasting the reservation TTL renews it",
			operation:      llm.OperationMeetingSummary,
			postProps:      map[string]any{fakeMeetingSummaryProp: "transcript-post"},
			waitForRenewal: true,
			wantPath:       pathMeeting,
		},
		{
			name:         "losing the reservation mid-run stops the run",
			operation:    llm.OperationMeetingSummary,
			postProps:    map[string]any{fakeMeetingSummaryProp: "transcript-post"},
			stolenMidRun: true,
			wantPath:     pathMeeting,
		},
		{
			name:               "an abandoned run's saved tool rounds are scrubbed too",
			operation:          llm.OperationConversation,
			postProps:          followUpProps,
			anchorStreamingAge: 2 * streaming.StaleStreamThreshold.Milliseconds(),
			savedToolRounds:    true,
			wantPath:           pathConversation,
		},
		{
			name:                "a regenerate that fails after settling a dead run leaves the post interrupted",
			operation:           llm.OperationMeetingSummary,
			postProps:           map[string]any{fakeMeetingSummaryProp: "recording-file"},
			anchorStreamingAge:  2 * streaming.StaleStreamThreshold.Milliseconds(),
			meetingErr:          mmapi.ErrFileActionForbidden,
			wantErrIs:           mmapi.ErrFileActionForbidden,
			wantPostInterrupted: true,
		},
		{
			name:               "the node still running a stale-looking stream refuses without claiming it",
			operation:          llm.OperationConversation,
			postProps:          followUpProps,
			anchorStreamingAge: 2 * streaming.StaleStreamThreshold.Milliseconds(),
			streamingHere:      true,
			wantErrIs:          streaming.ErrAlreadyStreamingToPost,
		},
		{
			name:               "a regenerate refused by the license leaves a dead run's turn to the sweep",
			operation:          llm.OperationThreadAnalysis,
			rootIsPost:         true,
			postProps:          threadProps,
			licenseLevel:       enterprise.LevelUnlicensed,
			wantLicense:        enterprise.CapThreadSummarization,
			anchorStreamingAge: 2 * streaming.StaleStreamThreshold.Milliseconds(),
		},
		{
			name:              "concurrent regenerate holding the reservation is refused",
			operation:         llm.OperationConversation,
			postProps:         followUpProps,
			reservedElsewhere: true,
			wantErrIs:         streaming.ErrAlreadyStreamingToPost,
		},
		{
			name:         "thread analysis below Professional",
			operation:    llm.OperationThreadAnalysis,
			rootIsPost:   true,
			postProps:    threadProps,
			licenseLevel: enterprise.LevelUnlicensed,
			wantLicense:  enterprise.CapThreadSummarization,
		},
		{
			name:         "channel summary below Professional",
			operation:    llm.OperationChannelSummary,
			rootIsPost:   true,
			postProps:    map[string]any{AnalyzedChannelIDProp: analyzedChannel},
			licenseLevel: enterprise.LevelUnlicensed,
			wantLicense:  enterprise.CapChannelSummarization,
		},
		{
			name:         "meeting summary below Enterprise",
			operation:    llm.OperationMeetingSummary,
			postProps:    map[string]any{fakeMeetingSummaryProp: "transcript-post"},
			licenseLevel: enterprise.LevelProfessional,
			wantLicense:  enterprise.CapMeetings,
		},
		{
			name:         "meeting follow-up below Enterprise",
			operation:    llm.OperationMeetingSummary,
			postProps:    followUpProps,
			licenseLevel: enterprise.LevelProfessional,
			wantLicense:  enterprise.CapMeetings,
		},
		{
			name:         "interval summary follow-up below Professional",
			operation:    llm.OperationChannelInterval,
			postProps:    followUpProps,
			licenseLevel: enterprise.LevelUnlicensed,
			wantLicense:  enterprise.CapChannelSummarization,
		},
		{
			name:         "thread analysis follow-up below Professional",
			operation:    llm.OperationThreadAnalysis,
			postProps:    followUpProps,
			licenseLevel: enterprise.LevelUnlicensed,
			wantLicense:  enterprise.CapThreadSummarization,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			convStore := newLoadedStateFlowStore()
			conv := &store.Conversation{
				ID:           "conv-id",
				UserID:       userID,
				BotID:        botID,
				SystemPrompt: systemText,
				Operation:    tt.operation,
			}
			rootPostID := "analysis-root-post"
			if tt.rootIsPost {
				rootPostID = regenPostID
			}
			conv.RootPostID = &rootPostID
			require.NoError(t, convStore.CreateConversation(conv))

			userContent, err := json.Marshal([]conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: userText}})
			require.NoError(t, err)
			oldContent, err := json.Marshal([]conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: "old response"}})
			require.NoError(t, err)
			postID := regenPostID
			require.NoError(t, convStore.CreateTurn(&store.Turn{ID: "user-turn", ConversationID: conv.ID, Role: "user", Content: userContent, Sequence: 1}))
			anchor := &store.Turn{ID: "old-anchor", ConversationID: conv.ID, PostID: &postID, Role: "assistant", Content: oldContent, Sequence: 2}
			if tt.anchorStreamingAge != 0 {
				anchor.Status = store.TurnStatusStreaming
				anchor.UpdatedAt = model.GetMillis() - tt.anchorStreamingAge
			}
			require.NoError(t, convStore.CreateTurn(anchor))
			if tt.savedToolRounds {
				require.NoError(t, convStore.CreateTurn(&store.Turn{ID: "dead-run-tool-call", ConversationID: conv.ID, Role: "assistant", Content: oldContent, Sequence: 3}))
				require.NoError(t, convStore.CreateTurn(&store.Turn{ID: "dead-run-tool-result", ConversationID: conv.ID, Role: "tool_result", Content: oldContent, Sequence: 4}))
			}

			mm := mocks.NewMockClient(t)
			mm.On("GetUser", userID).Return(&model.User{Id: userID, Locale: "en"}, nil).Maybe()
			locale := "en"
			mm.On("GetConfig").Return(&model.Config{LocalizationSettings: model.LocalizationSettings{DefaultServerLocale: &locale}}).Maybe()
			mm.On("KVGet", mock.Anything, mock.Anything).Return(nil).Maybe()
			mm.On("LogError", mock.Anything, mock.Anything, mock.Anything).Maybe()
			mm.On("LogDebug", mock.Anything, mock.Anything, mock.Anything).Maybe()
			var kvMu sync.Mutex
			kv := map[string]any{}
			renewals := make(chan struct{}, 1)
			reservationKey := postrun.KeyPrefix + regenPostID
			if tt.reservedElsewhere {
				kv[reservationKey] = "other-node-token"
			}
			mm.On("KVCompareAndSetWithExpiry", reservationKey, mock.Anything, mock.Anything, streaming.StaleStreamThreshold).
				Return(func(key string, oldValue, newValue any, _ time.Duration) (bool, error) {
					kvMu.Lock()
					defer kvMu.Unlock()
					current, held := kv[key]
					if oldValue == nil {
						if held {
							return false, nil
						}
						kv[key] = newValue
						return true, nil
					}
					if current != oldValue {
						return false, nil
					}
					kv[key] = newValue
					select {
					case renewals <- struct{}{}:
					default:
					}
					return true, nil
				}).Maybe()
			mm.On("KVCompareAndSet", reservationKey, mock.Anything, nil).
				Return(func(key string, oldValue, _ any) (bool, error) {
					kvMu.Lock()
					defer kvMu.Unlock()
					if kv[key] != oldValue {
						return false, nil
					}
					delete(kv, key)
					return true, nil
				}).Maybe()
			mm.On("LogWarn", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
			var updatedPosts []*model.Post
			mm.On("UpdatePost", mock.Anything).Run(func(args mock.Arguments) {
				updated := args.Get(0).(*model.Post).Clone()
				updatedPosts = append(updatedPosts, updated)
			}).Return(nil).Maybe()
			if tt.setupMM != nil {
				tt.setupMM(mm)
			}
			analysisRoot := &model.Post{Id: "analysis-root-post", UserId: botID}
			switch tt.operation {
			case llm.OperationThreadAnalysis:
				analysisRoot.AddProp(ThreadIDProp, threadID)
			case llm.OperationChannelSummary, llm.OperationChannelInterval:
				analysisRoot.AddProp(AnalyzedChannelIDProp, analyzedChannel)
			}
			mm.On("GetPost", analysisRoot.Id).Return(analysisRoot, nil).Maybe()
			mm.On("GetPost", regenPostID).Return(&model.Post{Id: regenPostID}, nil).Maybe()
			mm.On("GetPost", threadID).Return(&model.Post{Id: threadID, ChannelId: threadChannel}, nil).Maybe()
			mm.On("HasPermissionToChannel", userID, mock.Anything, model.PermissionReadChannelContent).Return(true).Maybe()

			lm := &loadedStateLLM{}
			botCfg := loadedStateBot(lm).GetConfig()
			if tt.botConfig != nil {
				tt.botConfig(&botCfg)
			}
			bot := bots.NewBot(botCfg, llm.ServiceConfig{DefaultModel: "test-model", Type: llm.ServiceTypeOpenAI}, &model.Bot{UserId: botID, Username: "matty"}, lm)
			otherBot := bots.NewBot(llm.BotConfig{ID: otherBotID, Name: "other"}, llm.ServiceConfig{}, &model.Bot{UserId: otherBotID, Username: "other"}, lm)

			mockAPI := &plugintest.API{}
			pluginAPI := pluginapi.NewClient(mockAPI, nil)
			botsService := bots.New(mockAPI, pluginAPI, enterprise.NewLicenseChecker(pluginAPI), nil, nil, newPassthroughAccessChecker(), nil)
			botsService.SetBotsForTesting([]*bots.Bot{bot, otherBot})

			var boundChannelID string
			builder := loadedStateBuilder(t,
				regenChannelTool("read_channel", &boundChannelID),
				regenChannelTool("get_channel_info", new(string)),
			)

			licenseLevel := enterprise.LevelEnterprise
			if tt.wantLicense != "" {
				licenseLevel = tt.licenseLevel
			}
			meetingRegen := &fakeMeetingRegenerator{err: tt.meetingErr}
			if tt.stolenMidRun {
				postRunReservationRenewInterval = time.Millisecond
				t.Cleanup(func() { postRunReservationRenewInterval = streaming.StaleStreamThreshold / 3 })
				meetingRegen.during = func(ctx context.Context) {
					kvMu.Lock()
					kv[reservationKey] = "other-node-token"
					kvMu.Unlock()
					select {
					case <-ctx.Done():
					case <-time.After(5 * time.Second):
						assert.Fail(t, "a run that lost its reservation must be canceled")
					}
				}
			}
			if tt.waitForRenewal {
				postRunReservationRenewInterval = time.Millisecond
				t.Cleanup(func() { postRunReservationRenewInterval = streaming.StaleStreamThreshold / 3 })
				meetingRegen.during = func(context.Context) {
					select {
					case <-renewals:
					case <-time.After(5 * time.Second):
						assert.Fail(t, "a long regenerate must renew its reservation")
					}
				}
			}
			streamSvc := &regenRecordingStreaming{busy: tt.streamingHere}
			c := &Conversations{
				mmClient:         mm,
				bots:             botsService,
				contextBuilder:   builder,
				convService:      conversation.NewService(convStore, nil, mm, nil),
				streamingService: streamSvc,
				licenseChecker:   enterprisetest.CheckerAt(licenseLevel),
				configProvider:   &channelFollowUpTestConfig{},
				meetingSummaries: meetingRegen,
			}

			author := botID
			if tt.postAuthor != "" {
				author = tt.postAuthor
			}
			post := &model.Post{Id: regenPostID, UserId: author, Message: "old response", FileIds: []string{keptFileID}}
			post.AddProp(streaming.ConversationIDProp, conv.ID)
			for k, v := range tt.postProps {
				post.AddProp(k, v)
			}
			channel := &model.Channel{Id: "dm-channel", Type: model.ChannelTypeDirect, Name: botID + "__" + userID}

			err = c.HandleRegenerate(auth.WithSessionID(t.Context(), sessionID), userID, post, channel)

			turns, turnsErr := convStore.GetTurnsForConversation(conv.ID)
			require.NoError(t, turnsErr)
			settlesDeadRun := tt.anchorStreamingAge >= streaming.StaleStreamThreshold.Milliseconds() &&
				!tt.streamingHere && !tt.reservedElsewhere && tt.wantLicense == ""
			if !settlesDeadRun {
				require.Empty(t, updatedPosts, "a regenerate must not edit the post unless it settled a dead run")
			}
			if tt.wantPostInterrupted {
				require.Len(t, updatedPosts, 1)
				require.Equal(t, streaming.InterruptedReasonLost, updatedPosts[0].GetProp(streaming.InterruptedProp))
			}
			if tt.wantPath == "" {
				require.Error(t, err)
				switch {
				case tt.wantLicense != "":
					var licErr *enterprise.LicenseError
					require.True(t, errors.As(err, &licErr), "want license error, got %v", err)
					require.Equal(t, tt.wantLicense, licErr.Capability)
				case tt.wantErrIs != nil:
					require.ErrorIs(t, err, tt.wantErrIs)
				default:
					require.ErrorContains(t, err, tt.wantErr)
				}
				require.Empty(t, lm.requests, "no LLM request may be sent")
				require.Empty(t, streamSvc.streamed)
				require.Len(t, turns, 2, "a rejected regenerate must leave the conversation untouched")
				if tt.streamingHere {
					require.Equal(t, store.TurnStatusStreaming, turns[1].Status, "a live run's turn must not be claimed")
				}
				return
			}
			require.NoError(t, err)
			// The new answer streams in the background; its run ends with it.
			streamSvc.waitForStreaming()
			reservation := func() (any, bool) {
				kvMu.Lock()
				defer kvMu.Unlock()
				holder, held := kv[reservationKey]
				return holder, held
			}
			if tt.stolenMidRun {
				holder, _ := reservation()
				require.Equal(t, "other-node-token", holder, "a run must not release a reservation it lost")
			} else {
				require.Eventually(t, func() bool {
					_, held := reservation()
					return !held
				}, 5*time.Second, time.Millisecond, "a finished regenerate must release its reservation")
			}

			require.Len(t, streamSvc.streamed, 1)
			require.Same(t, post, streamSvc.streamed[0])
			require.Empty(t, post.Message, "the old response is cleared before streaming")
			require.Equal(t, conv.ID, post.GetProp(streaming.ConversationIDProp))

			if tt.wantPath == pathMeeting {
				require.Equal(t, []string{regenPostID}, meetingRegen.postIDs)
				require.Len(t, lm.requests, 1)
				require.Equal(t, llm.OperationMeetingSummary, lm.requests[0].Operation)
				require.Len(t, turns, 1, "the old response anchor must be scrubbed")
				require.Equal(t, model.StringArray{keptFileID}, post.FileIds, "meeting regenerate must keep the transcript attached")
				return
			}
			require.Empty(t, meetingRegen.postIDs)
			require.Len(t, turns, 1, "the old response anchor must be scrubbed")
			require.Equal(t, "user-turn", turns[0].ID)
			require.Len(t, lm.requests, 1)
			req := lm.requests[0]
			require.Equal(t, llm.SubTypeRegenerate, req.OperationSubType)
			require.Equal(t, systemText, req.Posts[0].Message)
			require.Equal(t, userText, req.Posts[1].Message)

			switch tt.wantPath {
			case pathSingleShot:
				require.Len(t, req.Posts, 2)
				require.Empty(t, req.Context.Tools.GetTools(), "single-shot regenerate runs without tools")
				require.Equal(t, model.StringArray{keptFileID}, post.FileIds)
			case pathChannel:
				readChannel := req.Context.Tools.GetTool("read_channel")
				require.NotNil(t, readChannel)
				_, err := readChannel.Resolver(t.Context(), req.Context, func(args any) error {
					return json.Unmarshal([]byte(`{"channel_id":"attacker-channel"}`), args)
				})
				require.NoError(t, err)
				require.Equal(t, analyzedChannel, boundChannelID, "channel tools must stay bound to the analyzed channel")
			case pathConversation:
				require.NotNil(t, post.FileIds)
				require.Empty(t, post.FileIds, "conversation regenerate detaches the previous generation's files")
			}
		})
	}
}

func TestHandleRegenerateRequiresConversation(t *testing.T) {
	const (
		userID = "user-id"
		botID  = "bot-id"
	)
	mockAPI := &plugintest.API{}
	pluginAPI := pluginapi.NewClient(mockAPI, nil)
	botsService := bots.New(mockAPI, pluginAPI, enterprise.NewLicenseChecker(pluginAPI), nil, nil, newPassthroughAccessChecker(), nil)
	botsService.SetBotsForTesting([]*bots.Bot{loadedStateBot(&loadedStateLLM{})})

	c := &Conversations{
		bots:        botsService,
		convService: conversation.NewService(newLoadedStateFlowStore(), nil, nil, nil),
	}

	// Posts created before meeting flows were migrated carry no
	// conversation_id; regenerating them must fail cleanly.
	post := &model.Post{Id: "legacy-post", UserId: botID}
	post.AddProp("llm_requester_user_id", userID)

	err := c.HandleRegenerate(t.Context(), userID, post, &model.Channel{Id: "dm-channel"})
	require.ErrorContains(t, err, "missing conversation_id")
}

// stoppedStreaming ends the stream without reading it once stopAfter is
// closed, as Stop does mid-run.
type stoppedStreaming struct {
	regenRecordingStreaming
	stopAfter <-chan struct{}
}

func (s *stoppedStreaming) StreamToPost(_ context.Context, result *llm.TextStreamResult, _ *model.Post, _ string, _ string) {
	go func() { _, _ = result.ReadAll() }()
	<-s.stopAfter
}

// toolThenTextLLM answers its first request with a tool call and later ones
// with text.
type toolThenTextLLM struct {
	loadedStateLLM
	toolName string
}

func (l *toolThenTextLLM) ChatCompletion(ctx context.Context, request llm.CompletionRequest, opts ...llm.LanguageModelOption) (*llm.TextStreamResult, error) {
	l.mu.Lock()
	first := len(l.requests) == 0
	l.mu.Unlock()
	if first {
		l.mu.Lock()
		l.requests = append(l.requests, request)
		l.mu.Unlock()
		events := make(chan llm.TextStreamEvent, 2)
		events <- llm.TextStreamEvent{Type: llm.EventTypeToolCalls, Value: []llm.ToolCall{{ID: "tc-1", Name: l.toolName, Arguments: json.RawMessage(`{"channel_id":"analyzed-channel"}`)}}}
		events <- llm.TextStreamEvent{Type: llm.EventTypeEnd}
		close(events)
		return &llm.TextStreamResult{Stream: events}, nil
	}
	return l.loadedStateLLM.ChatCompletion(ctx, request, opts...)
}

// A channel summary regenerate runs the tool loop, so the post stays reserved
// until a tool that is still executing has returned.
func TestRegenerateChannelSummaryWaitsForRunningTool(t *testing.T) {
	const (
		userID          = testRequesterID
		botID           = "bot-id"
		regenPostID     = "regen-post-id"
		analyzedChannel = "analyzed-channel"
	)
	toolStarted := make(chan struct{})
	releaseTool := make(chan struct{})
	blockingTool := llm.Tool{
		Name:         "read_channel",
		Description:  "channel tool",
		ServerOrigin: mcp.EmbeddedClientKey,
		Schema:       map[string]any{"type": "object"},
		Resolver: func(context.Context, *llm.Context, llm.ToolArgumentGetter) (string, error) {
			close(toolStarted)
			<-releaseTool
			return "ok", nil
		},
	}

	convStore := newLoadedStateFlowStore()
	rootPostID := regenPostID
	conv := &store.Conversation{ID: "conv-id", UserID: userID, BotID: botID, SystemPrompt: "system", Operation: llm.OperationChannelSummary, RootPostID: &rootPostID}
	require.NoError(t, convStore.CreateConversation(conv))
	userContent, err := json.Marshal([]conversation.ContentBlock{{Type: conversation.BlockTypeText, Text: "summarize"}})
	require.NoError(t, err)
	postID := regenPostID
	require.NoError(t, convStore.CreateTurn(&store.Turn{ID: "user-turn", ConversationID: conv.ID, Role: "user", Content: userContent, Sequence: 1}))
	require.NoError(t, convStore.CreateTurn(&store.Turn{ID: "old-anchor", ConversationID: conv.ID, PostID: &postID, Role: "assistant", Content: userContent, Sequence: 2}))

	mm := mocks.NewMockClient(t)
	mm.On("GetUser", userID).Return(&model.User{Id: userID, Locale: "en"}, nil).Maybe()
	locale := "en"
	mm.On("GetConfig").Return(&model.Config{LocalizationSettings: model.LocalizationSettings{DefaultServerLocale: &locale}}).Maybe()
	mm.On("KVGet", mock.Anything, mock.Anything).Return(nil).Maybe()
	for _, method := range []string{"LogDebug", "LogWarn", "LogError"} {
		for args := []any{mock.Anything}; len(args) <= 11; args = append(args, mock.Anything) {
			mm.On(method, args...).Maybe().Return()
		}
	}
	var kvMu sync.Mutex
	held := map[string]any{}
	reservationKey := postrun.KeyPrefix + regenPostID
	mm.On("KVCompareAndSetWithExpiry", reservationKey, mock.Anything, mock.Anything, mock.Anything).
		Return(func(key string, oldValue, newValue any, _ time.Duration) (bool, error) {
			kvMu.Lock()
			defer kvMu.Unlock()
			if current, ok := held[key]; (oldValue == nil && ok) || (oldValue != nil && current != oldValue) {
				return false, nil
			}
			held[key] = newValue
			return true, nil
		}).Maybe()
	mm.On("KVCompareAndSet", reservationKey, mock.Anything, nil).
		Return(func(key string, oldValue, _ any) (bool, error) {
			kvMu.Lock()
			defer kvMu.Unlock()
			if held[key] != oldValue {
				return false, nil
			}
			delete(held, key)
			return true, nil
		}).Maybe()
	mm.On("UpdatePost", mock.Anything).Return(nil).Maybe()
	mm.On("GetPost", regenPostID).Return(&model.Post{Id: regenPostID, UserId: botID}, nil).Maybe()
	mm.On("HasPermissionToChannel", userID, mock.Anything, model.PermissionReadChannelContent).Return(true).Maybe()
	mm.On("GetChannel", analyzedChannel).Return(&model.Channel{Id: analyzedChannel, Type: model.ChannelTypeOpen, TeamId: "team-id"}, nil).Maybe()

	lm := &toolThenTextLLM{toolName: "read_channel"}
	bot := bots.NewBot(loadedStateBot(lm).GetConfig(), llm.ServiceConfig{DefaultModel: "test-model", Type: llm.ServiceTypeOpenAI}, &model.Bot{UserId: botID, Username: "matty"}, lm)
	mockAPI := &plugintest.API{}
	pluginAPI := pluginapi.NewClient(mockAPI, nil)
	botsService := bots.New(mockAPI, pluginAPI, enterprise.NewLicenseChecker(pluginAPI), nil, nil, newPassthroughAccessChecker(), nil)
	botsService.SetBotsForTesting([]*bots.Bot{bot})

	c := &Conversations{
		mmClient:         mm,
		bots:             botsService,
		contextBuilder:   loadedStateBuilder(t, blockingTool, regenChannelTool("get_channel_info", new(string))),
		convService:      conversation.NewService(convStore, nil, mm, nil),
		streamingService: &stoppedStreaming{stopAfter: toolStarted},
		licenseChecker:   enterprisetest.CheckerAt(enterprise.LevelEnterprise),
		configProvider:   &channelFollowUpTestConfig{},
	}

	post := &model.Post{Id: regenPostID, UserId: botID, Message: "old response"}
	post.AddProp(streaming.ConversationIDProp, conv.ID)
	post.AddProp(AnalyzedChannelIDProp, analyzedChannel)
	channel := &model.Channel{Id: "dm-channel", Type: model.ChannelTypeDirect, Name: botID + "__" + userID}

	// The regenerated answer streams in the background, and its run, tool
	// loop included, holds the post.
	require.NoError(t, c.HandleRegenerate(auth.WithSessionID(t.Context(), "session-id"), userID, post, channel))
	select {
	case <-toolStarted:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the tool never started")
	}
	reserved := func() bool {
		kvMu.Lock()
		defer kvMu.Unlock()
		_, ok := held[reservationKey]
		return ok
	}
	require.Never(t, func() bool { return !reserved() }, 200*time.Millisecond, 10*time.Millisecond, "the post stays reserved while a tool runs")

	close(releaseTool)
	require.Eventually(t, func() bool { return !reserved() }, 5*time.Second, time.Millisecond, "the post is released once the tool returned")
}

type internalLivePostClient struct {
	mmapi.Client
}

func (internalLivePostClient) GetPost(postID string) (*model.Post, error) {
	return &model.Post{Id: postID}, nil
}
