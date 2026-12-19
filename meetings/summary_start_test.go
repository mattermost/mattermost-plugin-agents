// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package meetings

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise/enterprisetest"
	"github.com/mattermost/mattermost-plugin-agents/v2/i18n"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/llmcontext"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// recordingStreams stands in for the post streaming service: it records the
// locale each answer streams in and reads the stream to its end.
type recordingStreams struct {
	mu      sync.Mutex
	locales []string
	done    chan struct{}
}

func (s *recordingStreams) StreamToPost(_ context.Context, stream *llm.TextStreamResult, _ *model.Post, locale, _ string) {
	_, _ = stream.ReadAll()
	s.mu.Lock()
	s.locales = append(s.locales, locale)
	s.mu.Unlock()
	close(s.done)
}

func (s *recordingStreams) StreamContinuationToPost(context.Context, *llm.TextStreamResult, *model.Post, string, string) {
}

func (s *recordingStreams) StopStreaming(string) {}

func (s *recordingStreams) GetStreamingContext(ctx context.Context, _ string) (context.Context, error) {
	return ctx, nil
}

func (s *recordingStreams) FinishStreaming(string) {}

// failingRenameStore fails every conversation title change with err.
type failingRenameStore struct {
	*store.Store
	err error
}

func (s *failingRenameStore) RenameConversation(string, string) (bool, error) {
	return false, s.err
}

// HandleSummarizeTranscription summarizes a long transcript in chunks before
// the summary post exists, then streams the summary in the requester's
// language, with provider web search only while the server is licensed for
// it. A summary that fails leaves exactly one error post.
func TestHandleSummarizeTranscriptionStartsTheSummary(t *testing.T) {
	convStore := newSummaryStore(t)

	const (
		callsID       = "calls-user-id"
		dmID          = "dm-channel-id"
		requestPostID = "request-post-id"
		summaryPostID = "summary-post-id"
		teamID        = "team-id"
	)
	tests := []struct {
		name string
		// lapse drops the license while chunks are summarized.
		lapse     bool
		chunkErr  error
		streamErr error
		// titleErr fails titling the summary's conversation.
		titleErr error
		// wantSummaryPost is set when the summary post is created.
		wantSummaryPost   bool
		wantSkipWebSearch bool
		// wantErrorOn is the post that shows the error: "request",
		// "summary", or none.
		wantErrorOn string
	}{
		{name: "the summary streams in the requester's language", wantSummaryPost: true},
		{name: "the license lapses while chunks are summarized", lapse: true, wantSummaryPost: true, wantSkipWebSearch: true},
		{name: "chunk summarization fails", chunkErr: errors.New("provider unavailable"), wantErrorOn: "request"},
		{name: "the summary fails to start", streamErr: errors.New("provider unavailable"), wantSummaryPost: true, wantErrorOn: "summary"},
		{name: "the summary's conversation cannot be titled", titleErr: errors.New("database unavailable"), wantSummaryPost: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var level atomic.Int64
			level.Store(int64(enterprise.LevelEnterprise))
			licenseAPI := &plugintest.API{}
			licenseAPI.On("GetLicense").Return(func() *model.License { return enterprisetest.LicenseFor(enterprise.Level(level.Load())) }).Maybe()
			licenseAPI.On("GetConfig").Return(&model.Config{}).Maybe()
			checker := enterprise.NewLicenseChecker(pluginapi.NewClient(licenseAPI, nil))

			lm := &summaryLLM{inputLimit: 1, chunkErr: tt.chunkErr, streamErr: tt.streamErr}
			if tt.lapse {
				lm.onChunk = func() { level.Store(int64(enterprise.LevelUnlicensed)) }
			}

			var mu sync.Mutex
			var requestUpdates, summaryUpdates []string
			// runReleased is set once the summary's run releases its post;
			// heldUpdates records, per summary update, whether it was made
			// before that.
			runReleased := false
			var heldUpdates []bool
			chunksAtSummaryPost := -1
			var summaryRootID string
			workerDone := make(chan struct{})
			var workerDoneOnce sync.Once
			endWorker := func(mock.Arguments) { workerDoneOnce.Do(func() { close(workerDone) }) }

			siteURL := "http://localhost"
			cfg := &model.Config{}
			cfg.SetDefaults()
			cfg.ServiceSettings.SiteURL = &siteURL
			mockAPI := &plugintest.API{}
			mockAPI.On("GetConfig").Return(cfg).Maybe()
			mockAPI.On("GetLicense").Return(enterprisetest.LicenseFor(enterprise.LevelEnterprise)).Maybe()
			mockAPI.On("GetUser", summaryUserID).Return(&model.User{Id: summaryUserID, Locale: "es"}, nil)
			mockAPI.On("GetUser", callsID).Return(&model.User{Id: callsID, Username: "calls", IsBot: true}, nil)
			mockAPI.On("GetDirectChannel", summaryBotID, summaryUserID).Return(&model.Channel{Id: dmID, Type: model.ChannelTypeDirect}, nil)
			mockAPI.On("CreatePost", mock.Anything).Return(func(post *model.Post) (*model.Post, *model.AppError) {
				created := post.Clone()
				created.Id, created.ChannelId = requestPostID, dmID
				return created, nil
			})
			mockAPI.On("UpdatePost", mock.Anything).Return(func(post *model.Post) (*model.Post, *model.AppError) {
				mu.Lock()
				defer mu.Unlock()
				requestUpdates = append(requestUpdates, post.Message)
				return post.Clone(), nil
			}).Maybe()
			mockAPI.On("GetTeam", teamID).Return(&model.Team{Id: teamID}, nil).Maybe()
			for args := []any{mock.Anything}; len(args) <= 7; args = append(args, mock.Anything) {
				mockAPI.On("LogDebug", args...).Maybe()
			}
			mockAPI.On("LogError", "Error in call recording post", mock.Anything, mock.Anything).Run(endWorker).Maybe()
			mockAPI.On("LogError", "Failed to start meeting summary", mock.Anything, mock.Anything).Run(endWorker).Maybe()
			mockAPI.On("LogError", mock.Anything, mock.Anything, mock.Anything).Maybe()
			mockAPI.On("LogError", "Failed to set meeting summary conversation title", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Maybe()
			pluginAPI := pluginapi.NewClient(mockAPI, nil)

			file := &transcriptFile{id: model.NewId(), content: longVTT(), allowed: map[string]bool{initialSession: true}}
			mm := mocks.NewMockClient(t)
			file.register(mm)
			mm.EXPECT().DM(summaryBotID, summaryUserID, mock.Anything).RunAndReturn(func(_, _ string, post *model.Post) error {
				mu.Lock()
				defer mu.Unlock()
				summaryRootID = post.RootId
				post.Id, post.ChannelId = summaryPostID, dmID
				chunksAtSummaryPost = lm.chunks()
				return nil
			}).Maybe()
			mm.EXPECT().UpdatePost(mock.Anything).RunAndReturn(func(post *model.Post) error {
				mu.Lock()
				defer mu.Unlock()
				summaryUpdates = append(summaryUpdates, post.Message)
				heldUpdates = append(heldUpdates, !runReleased)
				return nil
			}).Maybe()
			mm.EXPECT().GetConfig().Return(&model.Config{}).Maybe()
			mm.On("KVCompareAndSetWithExpiry", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(true, nil).Maybe()
			mm.On("KVCompareAndSet", mock.Anything, mock.Anything, nil).Run(func(mock.Arguments) {
				mu.Lock()
				defer mu.Unlock()
				runReleased = true
			}).Return(true, nil).Maybe()
			mm.On("PublishWebSocketEvent", conversation.WebsocketEventConversationUpdated, mock.Anything, mock.Anything).Return().Maybe()
			for args := []any{mock.Anything}; len(args) <= 7; args = append(args, mock.Anything) {
				mm.On("LogError", args...).Maybe()
			}

			p, err := llm.NewPrompts(prompts.PromptsFolder)
			require.NoError(t, err)
			var turnStore conversation.Store = convStore
			if tt.titleErr != nil {
				turnStore = &failingRenameStore{Store: convStore, err: tt.titleErr}
			}
			convService := conversation.NewService(turnStore, p, mm, summaryBotLookup{})
			streams := &recordingStreams{done: make(chan struct{})}
			operations := conversations.New(p, mm, streams, nil, nil, nil, checker, i18n.Init(), nil, nil)
			operations.SetConversationService(convService)
			s := &Service{
				pluginAPI:      pluginAPI,
				mmClient:       mm,
				prompts:        p,
				i18n:           i18n.Init(),
				contextBuilder: llmcontext.NewLLMContextBuilder(pluginAPI, nil, nil, nil),
				convService:    convService,
				licenseChecker: checker,
				operations:     operations,
			}

			transcriptPost := &model.Post{Id: "transcript-post-id", UserId: callsID, FileIds: []string{file.id}}
			transcriptPost.AddProp("captions", []any{map[string]any{"file_id": file.id}})
			channel := &model.Channel{Id: summaryChannelID, TeamId: teamID, Type: model.ChannelTypePrivate}
			_, err = s.HandleSummarizeTranscription(summaryUserID, summaryBot(lm), transcriptPost, channel, initialSession)
			require.NoError(t, err)

			finished := workerDone
			if tt.wantErrorOn == "" {
				finished = streams.done
			}
			select {
			case <-finished:
			case <-time.After(30 * time.Second):
				require.FailNow(t, "the summary never finished")
			}

			mu.Lock()
			defer mu.Unlock()
			require.Positive(t, lm.chunks(), "the transcript is summarized in chunks")
			if !tt.wantSummaryPost {
				assert.Equal(t, -1, chunksAtSummaryPost, "no summary post is created")
			} else {
				assert.Equal(t, lm.chunks(), chunksAtSummaryPost, "the summary post appears once its chunks are summarized")
				assert.Equal(t, requestPostID, summaryRootID, "the summary answers in the request's thread")
				require.Len(t, lm.streamedConfigs, 1)
				assert.Equal(t, tt.wantSkipWebSearch, lm.streamedConfigs[0].SkipNativeWebSearch)
			}

			es := i18n.LocalizerFunc(i18n.Init(), "es")
			switch tt.wantErrorOn {
			case "request":
				assert.Equal(t, []string{es("agents.summairize_subscription_error", "")}, requestUpdates)
			case "summary":
				assert.Empty(t, requestUpdates, "the request post is left as is")
				require.NotEmpty(t, summaryUpdates)
				assert.Equal(t, es("agents.stream_to_post_access_llm_error", ""), summaryUpdates[len(summaryUpdates)-1])
				assert.True(t, heldUpdates[len(heldUpdates)-1], "the error is shown while the summary's run holds its post")
			default:
				assert.Empty(t, requestUpdates)
				assert.Equal(t, []string{"es"}, streams.locales, "the summary is in the requester's language")
			}
		})
	}
}
