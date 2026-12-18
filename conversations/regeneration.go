// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	stdcontext "context"
	"errors"
	"fmt"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/channels"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/meetings"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"github.com/mattermost/mattermost/server/public/model"
	"go.opentelemetry.io/otel/trace"
)

const postRunReservationKeyPrefix = "post_run_reservation_"

// MeetingSummaryRegenerator builds the request that re-runs a meeting summary
// from the transcript file its conversation references.
type MeetingSummaryRegenerator interface {
	BuildRegenerateRequest(ctx stdcontext.Context, bot *bots.Bot, llmContext *llm.Context, conv *store.Conversation, post *model.Post) (*llm.CompletionRequest, error)
}

// SetMeetingSummaryRegenerator sets the service that regenerates meeting
// summaries. Meeting summaries cannot be regenerated while it is unset.
func (c *Conversations) SetMeetingSummaryRegenerator(r MeetingSummaryRegenerator) {
	c.meetingSummaries = r
}

type regeneratePath int

const (
	regenerateConversation regeneratePath = iota
	regenerateThreadAnalysis
	regenerateChannelSummary
	regenerateMeetingSummary
)

// ErrNotRegenerable is returned when regenerating a post tagged no_regen,
// such as an interval summary. The HTTP layer maps it to 400.
var ErrNotRegenerable = errors.New("this post cannot be regenerated")

// selectRegeneratePath picks how post is regenerated from server-stored state
// and props of the bot-authored post only. Follow-up replies in an
// operation's conversation regenerate as ordinary conversation turns.
func selectRegeneratePath(conv *store.Conversation, post *model.Post) (regeneratePath, error) {
	isOperationRoot := conv.RootPostID != nil && *conv.RootPostID == post.Id
	switch conv.Operation {
	case "", llm.OperationConversation, llm.OperationSearch:
		return regenerateConversation, nil
	case llm.OperationThreadAnalysis:
		if isOperationRoot {
			return regenerateThreadAnalysis, nil
		}
		return regenerateConversation, nil
	case llm.OperationChannelSummary:
		if isOperationRoot {
			return regenerateChannelSummary, nil
		}
		return regenerateConversation, nil
	case llm.OperationChannelInterval:
		if isOperationRoot {
			return 0, ErrNotRegenerable
		}
		return regenerateConversation, nil
	case llm.OperationMeetingSummary:
		// Summary posts reply under the request post, so the conversation
		// root never matches them. The prop only selects the path; the
		// transcript comes from the conversation.
		recording, _ := post.GetProp(meetings.ReferencedRecordingFileID).(string)
		transcript, _ := post.GetProp(meetings.ReferencedTranscriptPostID).(string)
		if recording != "" || transcript != "" {
			return regenerateMeetingSummary, nil
		}
		return regenerateConversation, nil
	}
	return 0, fmt.Errorf("regenerate is not supported for %q conversations", conv.Operation)
}

// HandleRegenerate handles post regeneration requests
func (c *Conversations) HandleRegenerate(ctx stdcontext.Context, userID string, post *model.Post, channel *model.Channel) error {
	// Resume into the originating run's trace so the regenerated work shows
	// up alongside the original invocation.
	ctx = c.rehydrateRunTrace(ctx, post)
	ctx, span := telemetry.Tracer().Start(ctx, "handle regenerate",
		trace.WithNewRoot(),
		trace.WithAttributes(telemetry.PostID.String(post.Id)),
	)
	defer span.End()

	bot := c.bots.GetBotByID(post.UserId)
	if bot == nil {
		return fmt.Errorf("unable to get bot")
	}

	// Fail closed: all regeneration ownership checks must pass.
	if c.convService == nil {
		return errors.New("conversation service not available for regeneration ownership check")
	}
	convIDProp, _ := post.GetProp(streaming.ConversationIDProp).(string)
	if convIDProp == "" {
		return errors.New("post missing conversation_id for ownership check")
	}
	// Archiving keeps the posts, so a post of an archived conversation can
	// still be regenerated; the conversation is restored below once the turn
	// passes its gates.
	conv, err := c.convService.GetConversationIncludingArchived(convIDProp)
	if err != nil {
		return fmt.Errorf("failed to get conversation for ownership check: %w", err)
	}
	if conv.UserID != userID {
		return ErrNotRequester
	}
	if err = conversation.CheckRootPost(c.mmClient, conv); err != nil {
		return err
	}
	// Props select the regenerate path and its sources, so they are only
	// trusted on a post the conversation's own bot authored.
	if post.UserId != conv.BotID {
		return errors.New("post was not authored by the conversation's bot")
	}

	if post.GetProp(streaming.NoRegen) != nil {
		return ErrNotRegenerable
	}

	// Read-only gates run before anything below claims or edits the post.
	if err = c.checkRegenerateLicense(conv.Operation); err != nil {
		return err
	}

	path, err := selectRegeneratePath(conv, post)
	if err != nil {
		return err
	}
	if path == regenerateConversation {
		if err = c.convService.CheckInitiatingPostLive(conv, post.Id); err != nil {
			return err
		}
	}

	user, err := c.mmClient.GetUser(userID)
	if err != nil {
		return fmt.Errorf("unable to get user to regen post: %w", err)
	}

	policy, err := c.resolveTurnPolicy(ctx, turnRequest{bot: bot, user: user, channel: channel, conv: conv, post: post})
	if err != nil {
		return err
	}

	ctx, release, err := c.reservePostRun(ctx, post.Id)
	if err != nil {
		return err
	}
	defer release()

	// Taken before settling: the node still running this post's stream
	// refuses here, before it could claim that live run's turn.
	ctx, err = c.streamingService.GetStreamingContext(ctx, post.Id)
	if err != nil {
		return fmt.Errorf("unable to get post streaming context: %w", err)
	}
	// Finishing cancels the run; its tool runner must exit before the
	// deferred release hands the post to another run.
	var runDone <-chan struct{}
	var releaseRun func()
	defer func() {
		c.streamingService.FinishStreaming(post.Id)
		c.awaitToolRunner(runDone, post.Id)
		if releaseRun != nil {
			releaseRun()
		}
	}()

	// The local stream map only covers this node. A fresh heartbeat on the
	// post's turn means a stream (and possibly its tool loop) is still running
	// on some node, so refuse rather than start a second run. An abandoned one
	// is settled first so the scrub below covers its saved tool rounds.
	live, abandoned, err := c.convService.SettleAbandonedStreamingTurn(post.Id, streaming.StaleStreamThreshold)
	if err != nil {
		return fmt.Errorf("failed to check for a live stream before regeneration: %w", err)
	}
	if live {
		return fmt.Errorf("unable to regenerate post: %w", streaming.ErrAlreadyStreamingToPost)
	}
	if abandoned != nil {
		if err = c.markAbandonedPostInterrupted(post, *abandoned); err != nil {
			return err
		}
	}

	var prepared *preparedRegenerate
	switch path {
	case regenerateThreadAnalysis:
		prepared, err = c.prepareThreadAnalysisRegenerate(ctx, bot, user, channel, conv, post)

	case regenerateMeetingSummary:
		prepared, err = c.prepareMeetingSummaryRegenerate(ctx, bot, user, channel, conv, post)

	case regenerateChannelSummary:
		prepared, err = c.prepareChannelAnalysisRegenerate(ctx, bot, user, conv, post)

	default:
		if _, ok := post.GetProp(streaming.RespondingToProp).(string); !ok {
			return errors.New("post missing responding to prop")
		}
		prepared, err = c.prepareConversationRegenerate(ctx, policy, post)
	}
	if err != nil {
		return fmt.Errorf("could not regenerate %s post: %w", conv.Operation, err)
	}
	releaseRun = prepared.release

	// The request is built, so nothing below refuses the regenerate. Restore
	// an archived conversation before scrubbing the old response, so a
	// refused restore leaves that response in place, then start the run.
	if err = c.activateTurnConversation(policy); err != nil {
		return err
	}
	if err = c.convService.DeleteResponseTurns(conv.ID, post.Id); err != nil {
		return fmt.Errorf("failed to scrub prior response turns on regen: %w", err)
	}
	var result *llm.TextStreamResult
	result, runDone, err = prepared.run(ctx)
	if err != nil {
		return fmt.Errorf("could not regenerate %s post: %w", conv.Operation, err)
	}

	post.Message = ""

	if mmapi.IsDMWith(bot.GetMMBot().UserId, channel) {
		if channel.Name == bot.GetMMBot().UserId+"__"+user.Id || channel.Name == user.Id+"__"+bot.GetMMBot().UserId {
			c.streamingService.StreamToPost(ctx, result, post, user.Locale, user.Id)
			return nil
		}
	}

	config := c.mmClient.GetConfig()
	c.streamingService.StreamToPost(ctx, result, post, *config.LocalizationSettings.DefaultServerLocale, user.Id)

	return nil
}

// postRunReservationTTL is how long a run's post reservation outlives its
// last renewal, so the post is freed if this node dies.
var postRunReservationTTL = streaming.StaleStreamThreshold

// postRunReservationRenewInterval is how often a run extends its reservation;
// a run (model calls and tool rounds included) can outlast the TTL.
var postRunReservationRenewInterval = postRunReservationTTL / 3

// markAbandonedPostInterrupted repairs the post of a turn claimed from a dead
// run, as the recovery sweep would, so it shows the interrupted notice if this
// regenerate fails later. The sweep only revisits streaming turns, so the claim
// is released when the post can't be updated.
func (c *Conversations) markAbandonedPostInterrupted(post *model.Post, turn store.Turn) error {
	if partial := streaming.PartialTextFromTurn(turn); len(partial) > len(post.Message) {
		post.Message = partial
	}
	streaming.MarkInterrupted(post, streaming.InterruptedReasonLost, model.GetMillis())
	if err := c.mmClient.UpdatePost(post); err != nil {
		if relErr := c.convService.ReleaseStreamingTurnClaim(turn.ID); relErr != nil {
			c.mmClient.LogWarn("Failed to release abandoned streaming turn claim", "error", relErr, "turn_id", turn.ID)
		}
		return fmt.Errorf("failed to mark abandoned post interrupted: %w", err)
	}
	return nil
}

// toolRunnerExitWait bounds how long an ended run keeps its post reserved
// while a canceled tool that ignores cancellation is still running.
var toolRunnerExitWait = 2 * time.Minute

// awaitToolRunner waits, after a run was canceled, for its tool runner to
// exit, so no tool the run started is still running when the post goes to
// another run. A nil done means the run had no tool runner.
func (c *Conversations) awaitToolRunner(done <-chan struct{}, postID string) {
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(toolRunnerExitWait):
		c.mmClient.LogWarn("Tool runner still running after its run ended; releasing the post", "post_id", postID)
	}
}

// reservePostRun atomically claims postID, across all nodes, for the one run
// that writes to it: a new reply (see claimResponsePost), a regenerate, or a
// tool decision. It is held from before the run's first model call until its
// stream ends, so no second run can start on the post meanwhile. The claim is
// renewed until released, and its TTL frees it if this node dies. The returned
// context is canceled if the claim is lost, or could not be renewed for half
// its TTL, so the run stops before another node's can overlap it.
func (c *Conversations) reservePostRun(ctx stdcontext.Context, postID string) (stdcontext.Context, func(), error) {
	key := postRunReservationKeyPrefix + postID
	token := model.NewId()
	// A run keeps going without renewing for at most half the TTL, which
	// leaves it time to stop before the key can expire and another node can
	// take the post.
	ttl, renewEvery := postRunReservationTTL, postRunReservationRenewInterval
	maxAge := ttl / 2
	claimed, err := c.mmClient.KVCompareAndSetWithExpiry(key, nil, token, ttl)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to reserve post for a run: %w", err)
	}
	if !claimed {
		return nil, nil, fmt.Errorf("post already has a run in progress: %w", streaming.ErrAlreadyStreamingToPost)
	}

	ctx, cancelCause := stdcontext.WithCancelCause(ctx)
	cancel := func() { cancelCause(nil) }
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(renewEvery)
		defer ticker.Stop()
		lastRenewed := time.Now()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				renewed, renewErr := c.mmClient.KVCompareAndSetWithExpiry(key, token, token, ttl)
				if renewErr != nil {
					c.mmClient.LogWarn("Failed to renew post run reservation", "error", renewErr, "post_id", postID)
					if time.Since(lastRenewed) < maxAge {
						continue
					}
				} else if renewed {
					lastRenewed = time.Now()
					continue
				}
				c.mmClient.LogWarn("Post run reservation was lost; stopping the run", "post_id", postID)
				cancelCause(streaming.ErrRunOwnershipLost)
				return
			}
		}
	}()

	return ctx, func() {
		close(stop)
		<-done
		cancel()
		if _, err := c.mmClient.KVCompareAndSet(key, token, nil); err != nil {
			c.mmClient.LogWarn("Failed to release post run reservation", "error", err, "post_id", postID)
		}
	}, nil
}

// checkRegenerateLicense gates regenerating any post of a conversation by the
// capability of the operation that started it. Thread and channel summaries
// are available at Professional and above, meeting summaries at Enterprise
// and above. Other conversations are not gated.
func (c *Conversations) checkRegenerateLicense(operation string) error {
	switch operation {
	case llm.OperationMeetingSummary:
		return c.licenseChecker.Check(enterprise.CapMeetings)
	case llm.OperationThreadAnalysis:
		return c.licenseChecker.Check(enterprise.CapThreadSummarization)
	case llm.OperationChannelSummary, llm.OperationChannelInterval:
		return c.licenseChecker.Check(enterprise.CapChannelSummarization)
	}
	return nil
}

// preparedRegenerate is a regenerate whose request is built but whose run has
// not started: run starts it once the old response was scrubbed. release,
// when set, frees what preparing it acquired; the caller calls it once the
// run has ended, or when it never starts.
type preparedRegenerate struct {
	run     func(ctx stdcontext.Context) (*llm.TextStreamResult, <-chan struct{}, error)
	release func()
}

// prepareThreadAnalysisRegenerate builds the re-run of a tool-less thread
// analysis from its stored system prompt and user turn.
func (c *Conversations) prepareThreadAnalysisRegenerate(
	ctx stdcontext.Context,
	bot *bots.Bot,
	user *model.User,
	channel *model.Channel,
	conv *store.Conversation,
	post *model.Post,
) (*preparedRegenerate, error) {
	llmContext := c.contextBuilder.BuildLLMContextUserRequest(
		bot,
		user,
		channel,
		c.contextBuilder.WithLLMContextNoTools(),
	)

	completionReq, err := c.convService.BuildRegenerateRequest(conv, llmContext, post.Id, conversation.BuildOptions{
		SessionID: auth.SessionIDFromContext(ctx),
	})
	if err != nil {
		return nil, err
	}

	return &preparedRegenerate{run: func(ctx stdcontext.Context) (*llm.TextStreamResult, <-chan struct{}, error) {
		stream, err := LicensedModel(bot.LLM(), c.licenseChecker).ChatCompletion(ctx, *completionReq, llm.WithToolsDisabled())
		return stream, nil, err
	}}, nil
}

// prepareMeetingSummaryRegenerate builds the re-run of a meeting summary from
// the transcript its conversation references.
func (c *Conversations) prepareMeetingSummaryRegenerate(
	ctx stdcontext.Context,
	bot *bots.Bot,
	user *model.User,
	channel *model.Channel,
	conv *store.Conversation,
	post *model.Post,
) (*preparedRegenerate, error) {
	if c.meetingSummaries == nil {
		return nil, errors.New("meeting summary regeneration not available")
	}
	llmContext := c.contextBuilder.BuildLLMContextUserRequest(bot, user, channel, c.contextBuilder.WithLLMContextNoTools())
	completionReq, err := c.meetingSummaries.BuildRegenerateRequest(ctx, bot, llmContext, conv, post)
	if err != nil {
		return nil, err
	}
	return &preparedRegenerate{run: func(ctx stdcontext.Context) (*llm.TextStreamResult, <-chan struct{}, error) {
		stream, err := LicensedModel(bot.LLM(), c.licenseChecker).ChatCompletion(ctx, *completionReq, llm.WithToolsDisabled())
		return stream, nil, err
	}}, nil
}

// prepareChannelAnalysisRegenerate builds the re-run of a channel summary in
// its conversation, re-binding the analysis tools to the channel recorded on
// the post.
func (c *Conversations) prepareChannelAnalysisRegenerate(
	ctx stdcontext.Context,
	bot *bots.Bot,
	user *model.User,
	conv *store.Conversation,
	post *model.Post,
) (*preparedRegenerate, error) {
	analyzedChannelID, _ := post.GetProp(AnalyzedChannelIDProp).(string)
	if analyzedChannelID == "" {
		return nil, errors.New("post missing analyzed channel")
	}
	analyzedChannel, err := c.mmClient.GetChannel(analyzedChannelID)
	if err != nil {
		return nil, fmt.Errorf("could not get analyzed channel: %w", err)
	}
	if !mmapi.CanReadChannelContent(c.mmClient, user.Id, analyzedChannel) {
		return nil, errors.New("user doesn't have permission to read the analyzed channel")
	}
	if err = c.bots.CheckUsageRestrictionsForChannel(bot, analyzedChannel); err != nil {
		return nil, err
	}

	toolBot := channels.ToolBot(bot)
	llmContext := c.contextBuilder.BuildLLMContextUserRequest(
		bot,
		user,
		analyzedChannel,
		c.contextBuilder.WithLLMContextPreloadedMCPTools(channels.RequiredMCPTools),
		c.contextBuilder.WithLLMContextTools(ctx, toolBot),
	)

	analyzer := channels.New(LicensedModel(bot.LLM(), c.licenseChecker), bot.GetConfig().EffectiveMaxToolTurns(), c.prompts, c.mmClient, c.convService)
	completionReq, err := analyzer.BuildRegenerateRequest(llmContext, conv, analyzedChannelID, post.Id, auth.SessionIDFromContext(ctx))
	if err != nil {
		return nil, err
	}
	return &preparedRegenerate{run: func(ctx stdcontext.Context) (*llm.TextStreamResult, <-chan struct{}, error) {
		return analyzer.RunAnalysis(ctx, *completionReq, conv.ID, post.Id)
	}}, nil
}

// prepareConversationRegenerate builds the regenerated request from the
// conversation entity; its run goes through the turn's tool loop.
func (c *Conversations) prepareConversationRegenerate(ctx stdcontext.Context, policy *turnPolicy, post *model.Post) (_ *preparedRegenerate, err error) {
	conv := policy.conv
	if conv == nil {
		return nil, errors.New("post missing conversation_id for regeneration")
	}

	llmContext, err := policy.buildContext(ctx, "Failed to load user tool preferences on regen, proceeding without filtering")
	if err != nil {
		return nil, err
	}
	llmContext.ResponsePostID = post.Id
	defer func() {
		if err != nil {
			llmContext.ReleaseScopedSession()
		}
	}()

	// AllowUnsharedToolContent on DMs is a no-op (DM tool_results are shared)
	// but documents intent.
	completionReq, err := c.convService.BuildRegenerateRequest(conv, llmContext, post.Id, conversation.BuildOptions{
		AllowUnsharedToolContent: policy.isDM,
		SessionID:                auth.SessionIDFromContext(ctx),
	})
	if err != nil {
		return nil, err
	}

	run := func(ctx stdcontext.Context) (*llm.TextStreamResult, <-chan struct{}, error) {
		// Regen truncates the request at the originating user message, so a
		// steering note would never reach the model: cancel without one.
		c.cancelThreadWake(responsePostMarkerKey(post), post.ChannelId)

		// Clear prior attachments so the regenerated response starts clean.
		// Safe: conversation-flow bot posts only ever carry CreateFile
		// attachments (meeting summaries regenerate through their own path).
		// An explicit empty list — not nil — tells the server's UpdatePost
		// file-change processing to detach the previous generation's
		// attachments even if the new run creates none; nil could be treated
		// as "no change".
		post.FileIds = []string{}

		runResult, runErr := policy.runToolLoop(ctx, llmContext, conv.ID, *completionReq, "Failed to write tool turns on regen")
		if runErr != nil {
			return nil, nil, fmt.Errorf("tool runner failed on regen: %w", runErr)
		}
		return c.decorateStreamWithCreatedFiles(ctx, policy.bot, runResult.Stream, post, nil, llmContext, llmContext), runResult.Done, nil
	}
	return &preparedRegenerate{run: run, release: llmContext.ReleaseScopedSession}, nil
}
