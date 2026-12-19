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
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost/server/public/model"
)

// Operation is an analysis a requester started (a thread or channel
// analysis, an interval or meeting summary), answered by Bot in a new post.
type Operation struct {
	Bot  *bots.Bot
	User *model.User
	// Post is the answer post, carrying the operation's props, created in
	// the requester's DM with Bot (in a thread when RootId is set); its Id is
	// set once it exists.
	Post *model.Post
	// RespondingTo is the post the answer responds to, if any.
	RespondingTo string
	// RootedAtPost roots the operation's conversation at the answer post.
	// When unset, Start roots it itself.
	RootedAtPost bool
	// Title, when set, titles the operation's conversation.
	Title string
	// Start creates the operation's conversation and starts its model call
	// on ctx, the run's context: Stop and a lost reservation cancel it.
	Start func(ctx context.Context) (*StartedOperation, error)
}

// StartedOperation is an operation whose model call has started.
type StartedOperation struct {
	ConversationID string
	Stream         *llm.TextStreamResult
	// Done, when set, closes once the operation's tool runner has exited.
	Done <-chan struct{}
}

// StartOperation creates op's answer post, acquires a run of it, starts op on
// the run's context and streams the answer onto the post in the background;
// the stream ends the run. The post is acquired before its conversation is
// created and linked to it, so no regenerate or tool decision reaches it
// before its run does, and Stop reaches the run from its first model call.
// The run outlives ctx but keeps its values. On error after the post was
// created, the post shows the generic error, while the run still holds it,
// and the run is ended.
func (c *Conversations) StartOperation(ctx context.Context, op Operation) (*model.Post, error) {
	if c.convService == nil {
		return nil, errors.New("conversation service not available")
	}
	post := op.Post
	botID := op.Bot.GetMMBot().UserId
	streaming.ModifyPostForBot(botID, post, op.RespondingTo)
	if err := c.mmClient.DM(botID, op.User.Id, post); err != nil {
		return nil, fmt.Errorf("failed to create the answer post: %w", err)
	}

	locale := c.dmLocale(op.User)
	run, err := c.postRuns().Acquire(context.WithoutCancel(ctx), post.Id)
	if err != nil {
		c.failResponsePlaceholder(post, locale)
		return nil, fmt.Errorf("failed to reserve the answer post: %w", err)
	}
	if err = c.runOperation(run, op, locale); err != nil {
		c.failOnRun(run, post, locale)
		return nil, err
	}
	return post, nil
}

// runOperation starts op on run and streams its answer onto op.Post in the
// background; the stream ends the run. On error the caller still holds run.
func (c *Conversations) runOperation(run *postrun.Run, op Operation, locale string) error {
	post := op.Post
	started, err := op.Start(run.Ctx)
	if err != nil {
		return err
	}
	if started.Done != nil {
		run.Defer(func() { c.awaitToolRunner(started.Done, post.Id) })
	}
	if op.RootedAtPost {
		if err = c.convService.UpdateConversationRootPostID(started.ConversationID, post.Id); err != nil {
			return fmt.Errorf("failed to root the conversation at its answer: %w", err)
		}
	}
	// The title only labels the conversation in the history: the answer
	// streams without it.
	if op.Title != "" {
		if titleErr := c.convService.UpdateConversationTitle(started.ConversationID, op.Title); titleErr != nil {
			c.mmClient.LogError("Failed to title the conversation", "error", titleErr, "conversation_id", started.ConversationID)
		}
	}
	if err = c.linkResponsePost(post, started.ConversationID); err != nil {
		return err
	}

	c.streamOnRun(run, started.Stream, post, op.User.Id, locale, false)
	return nil
}
