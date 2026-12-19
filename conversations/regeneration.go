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
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/postrun"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"github.com/mattermost/mattermost/server/public/model"
	"go.opentelemetry.io/otel/trace"
)

// MeetingSummaryRegenerator regenerates meeting summaries.
type MeetingSummaryRegenerator interface {
	// IsSummaryPost reports whether post is a meeting summary rather than a
	// follow-up answer in its conversation. Only post props it reads, so the
	// caller must only ask about a post the conversation's bot authored.
	IsSummaryPost(post *model.Post) bool
	// BuildRegenerateRequest builds the request that re-runs the summary
	// answered by post from the transcript its conversation references.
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
func (c *Conversations) selectRegeneratePath(conv *store.Conversation, post *model.Post) (regeneratePath, error) {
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
		// root never matches them. Their props only select the path; the
		// transcript comes from the conversation.
		if c.meetingSummaries == nil {
			return 0, errors.New("meeting summary regeneration not available")
		}
		if c.meetingSummaries.IsSummaryPost(post) {
			return regenerateMeetingSummary, nil
		}
		return regenerateConversation, nil
	}
	return 0, fmt.Errorf("regenerate is not supported for %q conversations", conv.Operation)
}

// HandleRegenerate re-runs the turn answered by post and streams the new
// answer onto it in the background; the stream ends the run.
func (c *Conversations) HandleRegenerate(ctx stdcontext.Context, userID string, post *model.Post, channel *model.Channel) (err error) {
	// Resume into the originating run's trace so the regenerated work shows
	// up alongside the original invocation.
	ctx = c.rehydrateRunTrace(ctx, post)
	ctx, span := telemetry.Tracer().Start(ctx, "handle regenerate",
		trace.WithNewRoot(),
		trace.WithAttributes(telemetry.PostID.String(post.Id)),
	)
	// Once the post's run is acquired, the run ends the span when its
	// background stream does.
	spanHandedOff := false
	defer func() {
		if !spanHandedOff {
			span.End()
		}
	}()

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

	path, err := c.selectRegeneratePath(conv, post)
	if err != nil {
		return err
	}
	if path == regenerateConversation {
		// Replies are regenerated only in the requester's DM with the agent,
		// the only place the webapp offers it; a channel reply is answered
		// again by mentioning the agent.
		if !mmapi.IsDMWith(bot.GetMMBot().UserId, channel) {
			return ErrNotRegenerable
		}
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

	// A run that was just stopped still holds the post while it releases;
	// wait for it. A stream that is still running on some node refuses here,
	// before this run could claim that live run's turn.
	run, err := c.acquireWhenReleased(ctx, post.Id, func() (bool, error) {
		return c.convService.HasLiveStreamingTurn(post.Id, streaming.StaleStreamThreshold)
	})
	if err != nil {
		return fmt.Errorf("unable to regenerate post: %w", err)
	}
	run.Defer(func() { span.End() })
	spanHandedOff = true
	// Closing cancels the run; its tool runner must exit before the post goes
	// to another run. The stream closes the run once it started.
	defer closeOnError(run, &err)
	ctx = run.Ctx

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

	// The request builders above take no context, so a run that was stopped
	// or lost the post while they ran is only caught here. Its scrub could
	// delete turns of the run that holds the post now, so it changes nothing.
	// A live context leaves at least half the lease's TTL before another run
	// can take the post (see postrun), ample for the two writes below.
	if err = stdcontext.Cause(ctx); err != nil {
		return fmt.Errorf("regenerate ended before it replaced the response: %w", err)
	}

	// The request is built, so nothing below refuses the regenerate. Restore
	// an archived conversation before scrubbing the old response, so a
	// refused restore leaves that response in place, then start the run.
	if err = c.activateTurnConversation(policy); err != nil {
		return err
	}
	if err = c.convService.DeleteResponseTurns(conv.ID, post.Id); err != nil {
		return fmt.Errorf("failed to scrub prior response turns on regen: %w", err)
	}
	result, runDone, err := prepared.run(ctx)
	if err != nil {
		return fmt.Errorf("could not regenerate %s post: %w", conv.Operation, err)
	}
	run.Defer(func() { c.awaitToolRunner(runDone, post.Id) })

	post.Message = ""
	c.streamOnRun(run, result, post, user.Id, c.responseLocale(user, channel), false)
	return nil
}

// postRunReservationTTL is how long a run's post reservation outlives its
// last renewal, so the post is freed if this node dies.
var postRunReservationTTL = postrun.DefaultTTL

// postRunReservationRenewInterval is how often a run extends its reservation;
// a run (model calls and tool rounds included) can outlast the TTL.
var postRunReservationRenewInterval = postRunReservationTTL / 3

// runReleaseWait bounds how long a regenerate or tool decision waits for an
// ended run that still holds the post to release it.
var runReleaseWait = 10 * time.Second

// postRuns returns the leases that give one run at a time a post.
func (c *Conversations) postRuns() *postrun.Leases {
	return postrun.New(c.mmClient, c.streamingService).WithTiming(postRunReservationTTL, postRunReservationRenewInterval)
}

// acquireWhenReleased acquires postID for a run, waiting up to runReleaseWait
// for an ended run that still holds it. live reports a holder that is still
// running, which is refused at once.
func (c *Conversations) acquireWhenReleased(ctx stdcontext.Context, postID string, live func() (bool, error)) (*postrun.Run, error) {
	return c.postRuns().AcquireWhenReleased(ctx, postID, runReleaseWait, live)
}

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
// not started: run starts it once the old response was scrubbed.
type preparedRegenerate struct {
	run func(ctx stdcontext.Context) (*llm.TextStreamResult, <-chan struct{}, error)
}

// toolLessRegenerate runs request on bot's licensed model without tools.
func (c *Conversations) toolLessRegenerate(bot *bots.Bot, request *llm.CompletionRequest) *preparedRegenerate {
	return &preparedRegenerate{run: func(ctx stdcontext.Context) (*llm.TextStreamResult, <-chan struct{}, error) {
		stream, err := LicensedModel(bot.LLM(), c.licenseChecker).ChatCompletion(ctx, *request, llm.WithToolsDisabled())
		return stream, nil, err
	}}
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

	return c.toolLessRegenerate(bot, completionReq), nil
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
	return c.toolLessRegenerate(bot, completionReq), nil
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

	analyzer := channels.New(LicensedModel(bot.LLM(), c.licenseChecker), AgentToolLimits(bot), c.prompts, c.mmClient, c.convService)
	completionReq, err := analyzer.BuildRegenerateRequest(llmContext, conv, analyzedChannelID, post.Id, auth.SessionIDFromContext(ctx))
	if err != nil {
		return nil, err
	}
	return &preparedRegenerate{run: func(ctx stdcontext.Context) (*llm.TextStreamResult, <-chan struct{}, error) {
		return analyzer.RunAnalysis(ctx, *completionReq, conv.ID, post.Id)
	}}, nil
}

// prepareConversationRegenerate builds the regenerated request of a reply in
// the requester's DM from the conversation entity; its run goes through the
// turn's tool loop. A DM turn mints no scoped session, so there is nothing to
// release.
func (c *Conversations) prepareConversationRegenerate(ctx stdcontext.Context, policy *turnPolicy, post *model.Post) (*preparedRegenerate, error) {
	conv := policy.conv
	llmContext, err := policy.buildContext(ctx, "Failed to load user tool preferences on regen, proceeding without filtering")
	if err != nil {
		return nil, err
	}
	llmContext.ResponsePostID = post.Id

	// A DM's tool results are the requester's own.
	completionReq, err := c.convService.BuildRegenerateRequest(conv, llmContext, post.Id, conversation.BuildOptions{
		AllowUnsharedToolContent: true,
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

		return c.runTurn(ctx, turnStream{
			policy:       policy,
			llmContext:   llmContext,
			convID:       conv.ID,
			request:      completionReq,
			post:         post,
			writeFailMsg: "Failed to write tool turns on regen",
		})
	}
	return &preparedRegenerate{run: run}, nil
}
