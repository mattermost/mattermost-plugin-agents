// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"errors"
	"fmt"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/postrun"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"github.com/mattermost/mattermost/server/public/model"
)

// reply is the agent's response placeholder for a new reply and the progress
// it reports until its run streams.
type reply struct {
	post     *model.Post
	progress *responseProgressReporter
	// run is the run of a turn that failed holding the post. endReply ends
	// it once the post shows why, so a run that takes the post next never
	// gets the error.
	run *postrun.Run
}

// startReply creates bot's response placeholder answering respondingToID in
// the thread rooted at rootID, and starts reporting progress on it. The caller
// ends it with endReply.
func (c *Conversations) startReply(ctx context.Context, bot *bots.Bot, channelID, rootID, respondingToID string) (*reply, error) {
	post := &model.Post{ChannelId: channelID, RootId: rootID}
	if err := c.createResponsePlaceholder(bot.GetMMBot().UserId, post, respondingToID); err != nil {
		return nil, fmt.Errorf("unable to create response placeholder: %w", err)
	}
	progress := newResponseProgressReporter(ctx, c.mmClient, post)
	progress.Advance(responseProgressCheckingMCP)
	return &reply{post: post, progress: progress}, nil
}

// endReply shows the generic error on the reply's placeholder when err is set
// and the caller has not explained it there, ends the reply's failed run,
// then flushes its progress.
func (c *Conversations) endReply(r *reply, err error, explained bool, locale string) {
	if err != nil && !explained && !r.lostPost() {
		c.failResponsePlaceholder(r.post, locale)
	}
	if r.run != nil {
		r.run.Close()
	}
	r.progress.Flush()
}

// lostPost reports whether the reply's failed run lost its post: another
// run may own it now, so nothing more is written to it.
func (r *reply) lostPost() bool {
	return r.run != nil && runLostPost(r.run)
}

// runLostPost reports whether run was canceled because it lost its post.
func runLostPost(run *postrun.Run) bool {
	return errors.Is(context.Cause(run.Ctx), streaming.ErrRunOwnershipLost)
}

// failOnRun shows the generic error on post while run still holds it, then
// ends run. A run that lost the post writes nothing to it.
func (c *Conversations) failOnRun(run *postrun.Run, post *model.Post, locale string) {
	if !runLostPost(run) {
		c.failResponsePlaceholder(post, locale)
	}
	run.Close()
}

// turnConversation is the conversation a new turn continues or starts.
type turnConversation struct {
	conv       *store.Conversation
	userTurnID string
	isNew      bool
}

// newTurn is a turn that answers a user's post with a new reply.
type newTurn struct {
	policy *turnPolicy
	// trigger is the user's post the turn answers.
	trigger *model.Post
	reply   *reply
	// prefsLogMessage and contextOpts configure the turn's context (see
	// turnPolicy.buildContext).
	prefsLogMessage string
	contextOpts     []llm.ContextOption
	// conversation checks what the built context offers and creates or
	// continues the turn's conversation.
	conversation func(ctx context.Context, llmContext *llm.Context) (*turnConversation, error)
	// build builds the turn's completion request from its conversation.
	build func(ctx context.Context, conv *store.Conversation, llmContext *llm.Context) (*llm.CompletionRequest, error)
}

// answer runs t on a run of its reply post and streams the answer onto it in
// the background. The run owns the turn's scoped session, its span and its
// tool runner, and the stream ends it; on error it is left to the reply, and
// the caller's endReply ends it once the post shows the error. The post is
// acquired before its conversation is linked to it, so no regenerate or tool
// decision, which reach a post through that link, can start on it meanwhile,
// while Stop reaches the run from the start.
func (c *Conversations) answer(ctx context.Context, t newTurn) (err error) {
	run, err := c.postRuns().Acquire(ctx, t.reply.post.Id)
	if err != nil {
		return fmt.Errorf("failed to reserve response post: %w", err)
	}
	defer func() {
		if err != nil {
			t.reply.run = run
		}
	}()

	llmContext, err := t.policy.buildContext(run.Ctx, t.prefsLogMessage, t.contextOpts...)
	if err != nil {
		return err
	}
	run.Defer(llmContext.ReleaseScopedSession)
	if t.policy.isDM {
		ensureDMWebSearchTracking(llmContext)
	}
	t.reply.progress.Advance(responseProgressLoadingConversation)

	conv, err := t.conversation(run.Ctx, llmContext)
	if err != nil {
		return err
	}
	if err = c.linkResponsePost(t.reply.post, conv.conv.ID); err != nil {
		return err
	}
	llmContext.ResponsePostID = t.reply.post.Id
	llmContext.SetScopedTurnConversation(conv.conv.ID)

	ctx, span := c.startAgentRunSpan(run.Ctx, agentRunInfo{
		convID:     conv.conv.ID,
		userTurnID: conv.userTurnID,
		bot:        t.policy.bot,
		post:       t.trigger,
		response:   t.reply.post,
	}, t.reply.progress)
	run.Defer(func() { span.End() })

	t.reply.progress.Advance(responseProgressPreparingRequest)
	req, err := t.build(ctx, conv.conv, llmContext)
	if err != nil {
		return fmt.Errorf("failed to build completion request: %w", err)
	}

	t.reply.progress.Advance(responseProgressConnectingProvider)
	if err = c.streamTurn(ctx, run, turnStream{
		policy:       t.policy,
		llmContext:   llmContext,
		convID:       conv.conv.ID,
		request:      req,
		post:         t.reply.post,
		writeFailMsg: "Failed to write tool turns",
	}); err != nil {
		return err
	}

	if conv.isNew {
		c.generateTitle(ctx, conv.conv.ID, t.policy.bot, t.trigger.Message, llmContext)
	}
	return nil
}

// turnStream is a turn whose request is built, ready to run on its post.
type turnStream struct {
	policy     *turnPolicy
	llmContext *llm.Context
	convID     string
	request    *llm.CompletionRequest
	post       *model.Post
	// continuation streams a follow-up round onto a post that already has
	// an answer (see streamingService.StreamContinuationToPost).
	continuation bool
	// extraFileIDs are files created earlier in the run, recovered from its
	// saved turns, to attach to the post.
	extraFileIDs []string
	writeFailMsg string
}

// streamTurn runs t's tool loop on run and streams its answer onto t.post in
// the background; the stream ends the run. The tool loop runs on the run's
// context, so however the run ends (Stop, a lost lease, shutdown) no tool
// keeps running after it, and the run waits for its tool runner to exit
// before it gives up the post.
func (c *Conversations) streamTurn(ctx context.Context, run *postrun.Run, t turnStream) error {
	stream, done, err := c.runTurn(ctx, t)
	if err != nil {
		return err
	}
	run.Defer(func() { c.awaitToolRunner(done, t.post.Id) })
	c.streamOnRun(run, stream, t.post, t.policy.user.Id, c.responseLocale(t.policy.user, t.policy.channel), t.continuation)
	return nil
}

// runTurn runs t's tool loop on ctx and returns its decorated answer stream
// and a channel that closes once its tool runner has exited.
func (c *Conversations) runTurn(ctx context.Context, t turnStream) (*llm.TextStreamResult, <-chan struct{}, error) {
	result, err := t.policy.runToolLoop(ctx, t.llmContext, t.convID, *t.request, t.writeFailMsg)
	if err != nil {
		return nil, nil, fmt.Errorf("tool runner failed: %w", err)
	}
	stream := c.decorateRunStream(ctx, result.Stream, runDecoration{
		bot:          t.policy.bot,
		post:         t.post,
		llmContext:   t.llmContext,
		extraFileIDs: t.extraFileIDs,
		convID:       t.convID,
		unshared:     t.policy.isDM,
	})
	return stream, result.Done, nil
}

// streamOnRun streams stream onto post in the background on run's context,
// for userID in locale, and closes the run when the stream ends.
func (c *Conversations) streamOnRun(run *postrun.Run, stream *llm.TextStreamResult, post *model.Post, userID, locale string, continuation bool) {
	go func() {
		defer run.Close()
		if continuation {
			c.streamingService.StreamContinuationToPost(run.Ctx, stream, post, locale, userID)
		} else {
			c.streamingService.StreamToPost(run.Ctx, stream, post, locale, userID)
		}
	}()
}

// closeOnError closes run when *err is set: a run that never started its
// stream is ended by the function that acquired it.
func closeOnError(run *postrun.Run, err *error) {
	if *err != nil {
		run.Close()
	}
}

// linkResponsePost links a response post the run already holds to its
// conversation. Regenerate and tool decisions reach a post only through this
// link.
func (c *Conversations) linkResponsePost(post *model.Post, conversationID string) error {
	post.AddProp(streaming.ConversationIDProp, conversationID)
	if err := c.mmClient.UpdatePost(post); err != nil {
		return fmt.Errorf("failed to attach conversation to response placeholder: %w", err)
	}
	return nil
}

// generateTitle titles a new conversation in the background, in the trace of
// the turn that started it.
func (c *Conversations) generateTitle(ctx context.Context, conversationID string, bot *bots.Bot, message string, llmContext *llm.Context) {
	titleCtx := telemetry.DetachContext(ctx)
	go func() {
		if err := c.convService.GenerateTitle(titleCtx, conversationID, LicensedModel(bot.LLM(), c.licenseChecker), message, llmContext); err != nil {
			c.mmClient.LogError("Failed to generate title", "error", err.Error())
		}
	}()
}
