// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package meetings

import (
	stdcontext "context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/lifecycle"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/chunking"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/i18n"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost-plugin-agents/v2/subtitles"
	"github.com/mattermost/mattermost/server/public/model"
)

const (
	ContextTokenMargin = 1000
	WhisperAPILimit    = 25 * 1000 * 1000 // 25 MB

)

func GetCaptionsFileIDFromProps(post *model.Post) (fileID string, err error) {
	if post == nil {
		return "", errors.New("post is nil")
	}

	defer func() {
		if r := recover(); r != nil {
			err = errors.New("unable to parse captions on post")
		}
	}()

	captions, ok := post.GetProp("captions").([]any)
	if !ok || len(captions) == 0 {
		return "", errors.New("no captions on post")
	}

	// Calls will only ever have one for now.
	return captions[0].(map[string]any)["file_id"].(string), nil
}

func (s *Service) createTranscription(mm mmapi.Client, recordingFileID string) (*subtitles.Subtitles, error) {
	if s.ffmpegPath == "" {
		return nil, errors.New("ffmpeg not installed")
	}

	recordingFileInfo, err := mm.GetFileInfo(recordingFileID)
	if err != nil {
		return nil, fmt.Errorf("unable to get calls file info: %w", err)
	}

	fileReader, err := mm.GetFile(recordingFileID)
	if err != nil {
		return nil, fmt.Errorf("unable to read calls file: %w", err)
	}

	inputArgs := []string{
		"-protocol_whitelist", "pipe",
		"-format_whitelist", "mov,matroska,ogg,mp3,wav,flac,aac",
		"-i", "pipe:0",
	}

	var cmd *exec.Cmd
	if recordingFileInfo.Size > WhisperAPILimit {
		args := append(append([]string{}, inputArgs...), "-ac", "1", "-map", "0:a:0", "-b:a", "32k", "-ar", "16000", "-f", "mp3", "pipe:1")
		cmd = exec.Command(s.ffmpegPath, args...) //nolint:gosec
	} else {
		args := append(append([]string{}, inputArgs...), "-f", "mp3", "pipe:1")
		cmd = exec.Command(s.ffmpegPath, args...) //nolint:gosec
	}

	cmd.Stdin = fileReader

	audioReader, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("couldn't create stdout pipe: %w", err)
	}

	errorReader, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("couldn't create stderr pipe: %w", err)
	}

	if err = cmd.Start(); err != nil {
		return nil, fmt.Errorf("couldn't run ffmpeg: %w", err)
	}

	transcriber := s.bots.GetTranscribe()
	// Limit reader should probably error out instead of just silently failing
	transcription, err := transcriber.Transcribe(io.LimitReader(audioReader, WhisperAPILimit))
	if err != nil {
		return nil, fmt.Errorf("unable to transcribe: %w", err)
	}

	errout, err := io.ReadAll(errorReader)
	if err != nil {
		return nil, fmt.Errorf("unable to read stderr from ffmpeg: %w", err)
	}

	if err := cmd.Wait(); err != nil {
		s.pluginAPI.Log.Debug("ffmpeg stderr: " + string(errout))
		return nil, fmt.Errorf("error while waiting for ffmpeg: %w", err)
	}

	return transcription, nil
}

func (s *Service) newCallRecordingThread(bot *bots.Bot, requestingUser *model.User, recordingPost *model.Post, channel *model.Channel, fileID string, mm mmapi.Client, sessionID string) (*model.Post, error) {
	siteURL := s.pluginAPI.Configuration.GetConfig().ServiceSettings.SiteURL
	T := i18n.LocalizerFunc(s.i18n, requestingUser.Locale)
	surePost := &model.Post{
		Message: T("agents.summarize_recording", "Sure, I will summarize this recording: %s/_redirect/pl/%s\n", *siteURL, recordingPost.Id),
	}
	surePost.AddProp(streaming.NoRegen, "true")
	if err := s.botDMNonResponse(bot.GetMMBot().UserId, requestingUser.Id, surePost); err != nil {
		return nil, err
	}

	if err := s.summarizeCallRecording(bot, surePost.Id, requestingUser, fileID, channel, mm, sessionID); err != nil {
		return nil, err
	}

	return surePost, nil
}

func (s *Service) newCallTranscriptionSummaryThread(bot *bots.Bot, requestingUser *model.User, transcriptionPost *model.Post, channel *model.Channel, mm mmapi.Client, sessionID string) (*model.Post, error) {
	if len(transcriptionPost.FileIds) != 1 {
		return nil, errors.New("unexpected number of files in calls post")
	}

	siteURL := s.pluginAPI.Configuration.GetConfig().ServiceSettings.SiteURL
	T := i18n.LocalizerFunc(s.i18n, requestingUser.Locale)
	surePost := &model.Post{
		Message: T("agents.summarize_transcription", "Sure, I will summarize this transcription: %s/_redirect/pl/%s\n", *siteURL, transcriptionPost.Id),
	}
	surePost.AddProp(streaming.NoRegen, "true")
	surePost.AddProp(ReferencedTranscriptPostID, transcriptionPost.Id)
	if err := s.botDMNonResponse(bot.GetMMBot().UserId, requestingUser.Id, surePost); err != nil {
		return nil, err
	}

	// The caller reads surePost after we return, while the worker below rewrites
	// its post (pluginapi's UpdatePost copies the server's response into it), so
	// the worker gets its own copy.
	workerPost := surePost.Clone()

	go func() (reterr error) {
		// Update to an error if we return one.
		defer func() {
			if reterr != nil {
				workerPost.Message = T("agents.summairize_subscription_error", "Sorry! Something went wrong. Check the server logs for details.")
				if err := s.pluginAPI.Post.UpdatePost(workerPost); err != nil {
					s.pluginAPI.Log.Error("Failed to update post in error handling newCallTranscriptionSummaryThread", "error", err)
				}
				s.pluginAPI.Log.Error("Error in call recording post", "error", reterr)
			}
		}()
		defer func() {
			if r := recover(); r != nil {
				reterr = fmt.Errorf("panic summarizing transcription: %v", r)
			}
		}()

		transcriptionFileID, err := GetCaptionsFileIDFromProps(transcriptionPost)
		if err != nil {
			return fmt.Errorf("unable to get transcription file id: %w", err)
		}
		text, transcriptionFilePost, err := readTranscript(mm, transcriptionFileID)
		if err != nil {
			return err
		}
		if transcriptionFilePost.ChannelId != channel.Id {
			return errors.New("strange configuration of calls transcription file")
		}

		requestContext := s.contextBuilder.BuildLLMContextUserRequest(
			bot,
			requestingUser,
			channel,
			s.contextBuilder.WithLLMContextNoTools(),
		)
		params := SummaryParams{
			UserID:           requestingUser.Id,
			RootPostID:       surePost.Id,
			TranscriptFileID: transcriptionFileID,
			SessionID:        sessionID,
		}
		// A long transcript is summarized in chunks before the answer post
		// exists, so the post appears once its summary starts streaming.
		request, err := s.prepareSummary(lifecycle.Context(), bot, text, requestContext, params)
		if err != nil {
			return fmt.Errorf("unable to summarize transcription: %w", err)
		}

		summaryPost := &model.Post{RootId: workerPost.Id}
		summaryPost.AddProp(ReferencedTranscriptPostID, transcriptionPost.Id)
		_, err = s.operations.StartOperation(lifecycle.Context(), conversations.Operation{
			Bot:          bot,
			User:         requestingUser,
			Post:         summaryPost,
			RespondingTo: transcriptionPost.Id,
			Start: func(ctx stdcontext.Context) (*conversations.StartedOperation, error) {
				summary, summaryErr := s.startSummary(ctx, bot, request, params)
				if summaryErr != nil {
					return nil, fmt.Errorf("unable to summarize transcription: %w", summaryErr)
				}
				return &conversations.StartedOperation{ConversationID: summary.ConversationID, Stream: summary.Stream}, nil
			},
		})
		if err != nil && summaryPost.Id != "" {
			// The summary post shows the error; the request post stays as is.
			s.pluginAPI.Log.Error("Failed to start meeting summary", "error", err)
			return nil
		}
		return err
	}() //nolint:errcheck

	return surePost, nil
}

func (s *Service) summarizeCallRecording(bot *bots.Bot, rootID string, requestingUser *model.User, recordingFileID string, channel *model.Channel, mm mmapi.Client, sessionID string) error {
	if err := s.checkMeetingsLicense(); err != nil {
		return err
	}

	T := i18n.LocalizerFunc(s.i18n, requestingUser.Locale)

	transcriptPost := &model.Post{
		RootId:  rootID,
		Message: T("agents.summarize_call_recording_processing", "Processing audio into transcription. This will take some time..."),
	}
	transcriptPost.AddProp(ReferencedRecordingFileID, recordingFileID)
	if err := s.botDMNonResponse(bot.GetMMBot().UserId, requestingUser.Id, transcriptPost); err != nil {
		return err
	}

	go func() (reterr error) {
		// Update to an error if we return one.
		defer func() {
			if reterr != nil {
				transcriptPost.Message = T("agents.summarize_call_recording_processing_error", "Sorry! Something went wrong. Check the server logs for details.")
				if err := s.pluginAPI.Post.UpdatePost(transcriptPost); err != nil {
					s.pluginAPI.Log.Error("Failed to update post in error handling handleCallRecordingPost", "error", err)
				}
				s.pluginAPI.Log.Error("Error in call recording post", "error", reterr)
			}
		}()
		defer func() {
			if r := recover(); r != nil {
				reterr = fmt.Errorf("panic summarizing call recording: %v", r)
			}
		}()

		transcription, err := s.createTranscription(mm, recordingFileID)
		if err != nil {
			return fmt.Errorf("failed to create transcription: %w", err)
		}

		transcriptFileInfo, err := s.pluginAPI.File.Upload(strings.NewReader(transcription.FormatVTT()), "transcript.txt", channel.Id)
		if err != nil {
			return fmt.Errorf("unable to upload transcript: %w", err)
		}

		// The summary conversation references the transcript file, which
		// must be attached to its post before it can be stored and re-read.
		if err = s.attachFile(transcriptPost, transcriptFileInfo); err != nil {
			return fmt.Errorf("unable to attach transcript: %w", err)
		}

		llmContext := s.contextBuilder.BuildLLMContextUserRequest(
			bot,
			requestingUser,
			channel,
			s.contextBuilder.WithLLMContextNoTools(),
		)
		summary, err := s.SummarizeTranscription(lifecycle.Context(), bot, transcription, llmContext, SummaryParams{
			UserID:           requestingUser.Id,
			RootPostID:       rootID,
			TranscriptFileID: transcriptFileInfo.Id,
			SessionID:        sessionID,
		})
		if err != nil {
			return fmt.Errorf("unable to summarize transcription: %w", err)
		}

		// Persist the conversation before streaming so the error path also
		// leaves a conversation-backed post.
		transcriptPost.AddProp(streaming.ConversationIDProp, summary.ConversationID)
		transcriptPost.Message = ""
		if err = s.pluginAPI.Post.UpdatePost(transcriptPost); err != nil {
			return fmt.Errorf("unable to update transcript post: %w", err)
		}

		ctx, err := s.streamingService.GetStreamingContext(lifecycle.Context(), transcriptPost.Id)
		if err != nil {
			return fmt.Errorf("unable to get post streaming context: %w", err)
		}
		defer s.streamingService.FinishStreaming(transcriptPost.Id)

		s.streamingService.StreamToPost(ctx, summary.Stream, transcriptPost, requestingUser.Locale, requestingUser.Id)

		return nil
	}() //nolint:errcheck

	return nil
}

// readTranscript reads and parses a transcript file through mm, returning the
// post it is attached to. Zoom chat exports are parsed by their post type;
// everything else is WebVTT.
func readTranscript(mm mmapi.Client, fileID string) (*subtitles.Subtitles, *model.Post, error) {
	fileInfo, err := mm.GetFileInfo(fileID)
	if err != nil {
		return nil, nil, fmt.Errorf("unable to get transcription file info: %w", err)
	}
	filePost, err := mm.GetPost(fileInfo.PostId)
	if err != nil {
		return nil, nil, fmt.Errorf("unable to get transcription file post: %w", err)
	}
	reader, err := mm.GetFile(fileID)
	if err != nil {
		return nil, nil, fmt.Errorf("unable to read transcription file: %w", err)
	}
	defer reader.Close()

	var text *subtitles.Subtitles
	if filePost.Type == "custom_zoom_chat" {
		text, err = subtitles.NewSubtitlesFromZoomChat(reader)
	} else {
		text, err = subtitles.NewSubtitlesFromVTT(reader)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("unable to parse transcription file: %w", err)
	}
	return text, filePost, nil
}

// SummaryResult is the result of starting a meeting summary.
type SummaryResult struct {
	Stream         *llm.TextStreamResult
	ConversationID string
}

// SummaryParams identifies the owner, thread and transcript file of a meeting
// summary conversation.
type SummaryParams struct {
	UserID     string
	RootPostID string
	// TranscriptFileID is the transcript file the conversation references;
	// it is re-read on regenerate.
	TranscriptFileID string
	// SessionID is the requester's session, used to store the file reference.
	SessionID string
}

// summaryUserMessage is the stored first user turn of a meeting summary
// conversation; the transcript itself is attached as a file.
const summaryUserMessage = "Summarize the attached meeting transcript."

// SummarizeTranscription prepares the summary of transcription and starts
// streaming it.
func (s *Service) SummarizeTranscription(ctx stdcontext.Context, bot *bots.Bot, transcription *subtitles.Subtitles, context *llm.Context, params SummaryParams) (*SummaryResult, error) {
	request, err := s.prepareSummary(ctx, bot, transcription, context, params)
	if err != nil {
		return nil, err
	}
	return s.startSummary(ctx, bot, request, params)
}

// prepareSummary checks that params.SessionID may summarize the transcript
// file and builds the request that summarizes transcription, summarizing a
// long transcript in chunks first.
func (s *Service) prepareSummary(ctx stdcontext.Context, bot *bots.Bot, transcription *subtitles.Subtitles, context *llm.Context, params SummaryParams) (*llm.CompletionRequest, error) {
	if err := s.checkMeetingsLicense(); err != nil {
		return nil, err
	}

	// The stored turn silently drops attachments it cannot read, which
	// would leave a summary that can never be regenerated.
	if _, err := mmapi.WithFilePolicy(s.mmClient, params.SessionID).GetFileInfo(params.TranscriptFileID); err != nil {
		return nil, fmt.Errorf("unable to access transcript file: %w", err)
	}

	return s.buildSummaryRequest(ctx, bot, transcription, context)
}

// startSummary creates a meeting summary conversation owned by params.UserID,
// rooted at params.RootPostID, whose user turn references the transcript
// file, and starts streaming the summary request prepareSummary built.
func (s *Service) startSummary(ctx stdcontext.Context, bot *bots.Bot, request *llm.CompletionRequest, params SummaryParams) (*SummaryResult, error) {
	convParams := conversation.CreateConversationParams{
		UserID:       params.UserID,
		SessionID:    params.SessionID,
		BotID:        bot.GetMMBot().UserId,
		RootPostID:   &params.RootPostID,
		Operation:    llm.OperationMeetingSummary,
		SystemPrompt: request.Posts[0].Message,
		UserMessage:  summaryUserMessage,
		FileIDs:      []string{params.TranscriptFileID},
	}
	convResult, err := s.convService.CreateConversation(convParams)
	if errors.Is(err, store.ErrConversationConflict) {
		// The user replied in the thread while the transcript was being
		// processed, which created a regular conversation for it first.
		// Keep the summary in its own unthreaded conversation rather than failing.
		convParams.RootPostID = nil
		convResult, err = s.convService.CreateConversation(convParams)
	}
	if err != nil {
		return nil, fmt.Errorf("unable to create meeting summary conversation: %w", err)
	}
	if err = s.convService.UpdateConversationTitle(convResult.ConversationID, TitleMeetingSummary); err != nil {
		return nil, fmt.Errorf("unable to title meeting summary conversation: %w", err)
	}

	summaryStream, err := conversations.LicensedModel(bot.LLM(), s.licenseChecker).ChatCompletion(ctx, *request, llm.WithToolsDisabled())
	if err != nil {
		return nil, fmt.Errorf("unable to get meeting summary: %w", err)
	}

	return &SummaryResult{
		Stream:         summaryStream,
		ConversationID: convResult.ConversationID,
	}, nil
}

// IsSummaryPost reports whether post, authored by the agent, is a meeting
// summary: summaries carry the transcript post or recording file they were
// made from.
func (s *Service) IsSummaryPost(post *model.Post) bool {
	recording, _ := post.GetProp(ReferencedRecordingFileID).(string)
	transcript, _ := post.GetProp(ReferencedTranscriptPostID).(string)
	return recording != "" || transcript != ""
}

// BuildRegenerateRequest builds the request that re-runs the meeting summary
// answered by post. The transcript is re-read from the file referenced by the
// conversation's first user turn. The requester must still pass the download
// policy and channel read check for the transcript and, for a call recording,
// for the recording it was made from. The conversation is left unchanged; the
// caller scrubs the prior response turns anchored to post before running the
// request with tools disabled.
func (s *Service) BuildRegenerateRequest(ctx stdcontext.Context, bot *bots.Bot, llmContext *llm.Context, conv *store.Conversation, post *model.Post) (*llm.CompletionRequest, error) {
	if err := s.checkMeetingsLicense(); err != nil {
		return nil, err
	}

	fileID, err := s.transcriptFileID(conv.ID)
	if err != nil {
		return nil, err
	}
	sessionID := auth.SessionIDFromContext(ctx)
	sourceFileIDs := []string{fileID}
	if recordingID, _ := post.GetProp(ReferencedRecordingFileID).(string); recordingID != "" {
		sourceFileIDs = append(sourceFileIDs, recordingID)
	}
	for _, sourceFileID := range sourceFileIDs {
		if _, err = mmapi.GetReadableFileInfo(s.mmClient, sessionID, conv.UserID, sourceFileID); err != nil {
			return nil, err
		}
	}

	transcription, _, err := readTranscript(mmapi.WithFilePolicy(s.mmClient, sessionID), fileID)
	if err != nil {
		return nil, err
	}

	request, err := s.buildSummaryRequest(ctx, bot, transcription, llmContext)
	if err != nil {
		return nil, err
	}
	request.OperationSubType = llm.SubTypeRegenerate
	return request, nil
}

// transcriptFileID returns the transcript file referenced by the first user
// turn of the meeting summary conversation.
func (s *Service) transcriptFileID(conversationID string) (string, error) {
	turns, err := s.convService.GetTurns(conversationID)
	if err != nil {
		return "", fmt.Errorf("unable to get meeting summary turns: %w", err)
	}
	for _, turn := range turns {
		if turn.Role != "user" {
			continue
		}
		blocks, err := conversation.UnmarshalBlocks(turn.Content)
		if err != nil {
			return "", fmt.Errorf("unable to read meeting summary turn: %w", err)
		}
		for _, block := range blocks {
			if block.Type == conversation.BlockTypeFile && block.FileID != "" {
				return block.FileID, nil
			}
		}
		break
	}
	return "", errors.New("meeting summary conversation has no transcript file")
}

// buildSummaryRequest builds the meeting summary request for transcription,
// summarizing it in chunks first when it exceeds the model's input budget.
func (s *Service) buildSummaryRequest(ctx stdcontext.Context, bot *bots.Bot, transcription *subtitles.Subtitles, context *llm.Context) (*llm.CompletionRequest, error) {
	llmFormattedTranscription := transcription.FormatForLLM()
	tokens := llm.EstimateTokens(llmFormattedTranscription)
	inputLimit := llm.RequestInputTokenLimit(ctx, bot.LLM())
	// Zero means "no client-side truncation" — skip chunking entirely.
	tokenLimitWithMargin := 0
	if inputLimit > 0 {
		tokenLimitWithMargin = int(float64(inputLimit)*0.75) - ContextTokenMargin
		if tokenLimitWithMargin < 0 {
			tokenLimitWithMargin = ContextTokenMargin / 2
		}
	}
	isChunked := false
	if tokenLimitWithMargin > 0 && tokens > tokenLimitWithMargin {
		s.pluginAPI.Log.Debug("Transcription too long, summarizing in chunks.", "tokens", tokens, "limit", tokenLimitWithMargin)
		chunks := chunking.SplitPlaintextOnSentences(llmFormattedTranscription, tokenLimitWithMargin*4)
		summarizedChunks := make([]string, 0, len(chunks))
		s.pluginAPI.Log.Debug("Split into chunks", "chunks", len(chunks))
		for _, chunk := range chunks {
			systemPrompt, err := s.prompts.Format(prompts.PromptSummarizeChunkSystem, context)
			if err != nil {
				return nil, fmt.Errorf("unable to get summarize chunk prompt: %w", err)
			}
			request := llm.CompletionRequest{
				Posts: []llm.Post{
					{
						Role:    llm.PostRoleSystem,
						Message: systemPrompt,
					},
					{
						Role:    llm.PostRoleUser,
						Message: chunk,
					},
				},
				Context:          context,
				Operation:        llm.OperationMeetingChunkSummary,
				OperationSubType: llm.SubTypeTranscriptionChunk,
			}

			summarizedChunk, err := bot.LLM().ChatCompletionNoStream(ctx, request, llm.WithToolsDisabled(), llm.WithSkipNativeWebSearch())
			if err != nil {
				return nil, fmt.Errorf("unable to get summarized chunk: %w", err)
			}

			summarizedChunks = append(summarizedChunks, summarizedChunk)
		}

		llmFormattedTranscription = strings.Join(summarizedChunks, "\n\n")
		isChunked = true
		s.pluginAPI.Log.Debug("Completed chunk summarization", "chunks", len(summarizedChunks), "tokens", llm.EstimateTokens(llmFormattedTranscription))
	}

	context.Parameters = map[string]any{"IsChunked": fmt.Sprintf("%t", isChunked)}
	systemPrompt, err := s.prompts.Format(prompts.PromptMeetingSummarySystem, context)
	if err != nil {
		return nil, fmt.Errorf("unable to get meeting summary prompt: %w", err)
	}

	operationSubType := llm.SubTypeChunkedFalse
	if isChunked {
		operationSubType = llm.SubTypeChunkedTrue
	}

	return &llm.CompletionRequest{
		Posts: []llm.Post{
			{Role: llm.PostRoleSystem, Message: systemPrompt},
			{Role: llm.PostRoleUser, Message: llmFormattedTranscription},
		},
		Context:          context,
		Operation:        llm.OperationMeetingSummary,
		OperationSubType: operationSubType,
	}, nil
}

// attachFile attaches fileinfo to post.
func (s *Service) attachFile(post *model.Post, fileinfo *model.FileInfo) error {
	// The server's UpdatePost attaches the still-unattached file (uploaded
	// via the plugin API, CreatorId "nouser") when it appears in FileIds.
	post.FileIds = []string{fileinfo.Id}
	if err := s.pluginAPI.Post.UpdatePost(post); err != nil {
		return fmt.Errorf("unable to update post: %w", err)
	}

	return nil
}

func (s *Service) botDMNonResponse(botid string, userID string, post *model.Post) error {
	streaming.ModifyPostForBot(botid, post, "")

	if err := s.pluginAPI.Post.DM(botid, userID, post); err != nil {
		return fmt.Errorf("failed to post DM: %w", err)
	}

	return nil
}
