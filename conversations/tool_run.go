// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/lifecycle"
	"github.com/mattermost/mattermost-plugin-agents/v2/postrun"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost/server/public/model"
)

// ErrToolRunInterrupted is returned when approved tool calls did not finish
// because the plugin shut down, because stream recovery declared the run lost,
// or because the run lost its post while they ran. The post carries the interruption notice instead of
// results; the HTTP layer maps this to 503 Service Unavailable.
var ErrToolRunInterrupted = errors.New("approved tool calls were interrupted")

// errToolRunTakenOver cancels a run whose claimed turn left the streaming
// state while its tools ran (a recovery sweep marked it interrupted).
var errToolRunTakenOver = errors.New("approval tool run was marked interrupted by stream recovery")

// errToolRunHeartbeatLost cancels a run that could not heartbeat its claimed
// turn for toolRunHeartbeatMaxAge: a recovery sweep would soon treat it as
// abandoned, so it must not keep running tools.
var errToolRunHeartbeatLost = errors.New("approval tool run could not heartbeat its turn")

// toolRunHeartbeatMaxAge is how long an approved tool run goes on without a
// successful heartbeat, half the age at which a sweep treats its turn as
// abandoned.
var toolRunHeartbeatMaxAge = streaming.StaleStreamThreshold / 2

// toolRun covers approved tool calls from the claim until their results are
// saved. The claimed turn stays in the streaming state and heartbeats, so a
// recovery sweep treats a run whose node died like any abandoned stream, and
// plugin shutdown cancels ctx with lifecycle.ErrShutdown.
type toolRun struct {
	ctx           context.Context
	root          context.Context
	cancel        context.CancelCauseFunc
	stopRootWatch func() bool
	stop          chan struct{}
	done          chan struct{}
	stopOnce      sync.Once
	endOnce       sync.Once
}

// SetRootContext overrides lifecycle.Context() as the context whose
// cancellation interrupts approved tool runs. Tests only.
func (c *Conversations) SetRootContext(ctx context.Context) {
	c.rootCtx = ctx
}

// SetToolRunHeartbeatInterval overrides streaming.DefaultHeartbeatInterval
// for approved tool runs. Tests only.
func (c *Conversations) SetToolRunHeartbeatInterval(d time.Duration) {
	c.toolRunHeartbeatInterval = d
}

func (c *Conversations) root() context.Context {
	if c.rootCtx != nil {
		return c.rootCtx
	}
	return lifecycle.Context()
}

// ActiveToolRuns returns the number of approved tool runs on this node.
func (c *Conversations) ActiveToolRuns() int64 {
	return c.activeToolRuns.Load()
}

// WaitForToolRuns blocks until no approved tool run is active on this node or
// the timeout elapses. Returns true if all runs ended.
func (c *Conversations) WaitForToolRuns(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for c.activeToolRuns.Load() > 0 {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return true
}

// startToolRun begins the run for turnID, whose claim already moved it to the
// streaming state. The caller must call endToolRun.
func (c *Conversations) startToolRun(ctx context.Context, turnID string, post *model.Post) *toolRun {
	c.activeToolRuns.Add(1)
	root := c.root()
	runCtx, cancel := context.WithCancelCause(ctx)
	r := &toolRun{
		ctx:           runCtx,
		root:          root,
		cancel:        cancel,
		stopRootWatch: context.AfterFunc(root, func() { cancel(context.Cause(root)) }),
		stop:          make(chan struct{}),
		done:          make(chan struct{}),
	}

	interval := c.toolRunHeartbeatInterval
	if interval <= 0 {
		interval = streaming.DefaultHeartbeatInterval
	}
	go c.heartbeatToolRun(r, turnID, post, interval, toolRunHeartbeatMaxAge)
	return r
}

// heartbeatToolRun keeps the claimed turn fresh for the recovery sweep and
// tells clients the post is still being worked on. It stops on shutdown so
// that a run which cannot record its interruption in time is left stale for
// the next activation's sweep.
func (c *Conversations) heartbeatToolRun(r *toolRun, turnID string, post *model.Post, interval, maxAge time.Duration) {
	defer close(r.done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	lastBeat := time.Now()
	for {
		select {
		case <-r.stop:
			return
		case <-r.root.Done():
			return
		case <-ticker.C:
			still, err := c.convService.TouchStreamingTurn(turnID)
			if err != nil {
				c.mmClient.LogWarn("Failed to heartbeat approved tool run", "error", err, "post_id", post.Id, "turn_id", turnID)
				if time.Since(lastBeat) < maxAge {
					continue
				}
				r.cancel(errToolRunHeartbeatLost)
				return
			}
			lastBeat = time.Now()
			if !still {
				r.cancel(errToolRunTakenOver)
				return
			}
			c.publishPostControl(post, streaming.PostStreamingControlHeartbeat)
		}
	}
}

// publishPostControl tells the clients in post's channel that its run reached
// control (one of the streaming.PostStreamingControl values).
func (c *Conversations) publishPostControl(post *model.Post, control string) {
	c.mmClient.PublishWebSocketEvent("postupdate", map[string]any{
		"post_id": post.Id,
		"control": control,
	}, &model.WebsocketBroadcast{ChannelId: post.ChannelId, ReliableClusterSend: true})
}

// stopHeartbeat stops the heartbeat and waits for it to exit.
func (r *toolRun) stopHeartbeat() {
	r.stopOnce.Do(func() {
		close(r.stop)
		<-r.done
	})
}

// shuttingDown reports whether plugin shutdown interrupted the run. The root
// is checked too: ctx learns of the shutdown asynchronously.
func (r *toolRun) shuttingDown() bool {
	return lifecycle.IsShutdown(r.ctx) || lifecycle.IsShutdown(r.root)
}

// halted reports whether no further approved tool may start: the run was
// stopped, shut down, taken over by recovery, or lost its turn or its post.
func (r *toolRun) halted() bool {
	return r.ctx.Err() != nil || r.shuttingDown()
}

// stopped reports whether the requester stopped the run (and the plugin is
// not shutting down, which takes precedence).
func (r *toolRun) stopped() bool {
	return streaming.StoppedByUser(r.ctx) && !r.shuttingDown()
}

// endToolRun releases the run. It runs after the run's final turn and post
// writes so that the shutdown wait covers them, and while the run still holds
// the post. The run's heartbeats told clients the post was being worked on,
// so unless a follow-up stream took the post over (handedOff), every exit
// tells them the run ended. A run that lost its post publishes nothing:
// another run may own the post now.
func (c *Conversations) endToolRun(r *toolRun, post *model.Post, handedOff bool) {
	r.endOnce.Do(func() {
		r.stopHeartbeat()
		if !handedOff && !postrun.LostPost(r.ctx) {
			c.publishPostControl(post, streaming.PostStreamingControlEnd)
		}
		r.stopRootWatch()
		r.cancel(nil)
		c.activeToolRuns.Add(-1)
	})
}

// interruptToolRun records a halted run: on shutdown the turn becomes
// interrupted and its post carries the shutdown notice, so the user is offered
// Regenerate instead of approving calls that may already have had side
// effects. The claimed tool_use blocks stay accepted (never pending again).
// A run that lost its post records nothing, whatever else ended it.
func (c *Conversations) interruptToolRun(r *toolRun, turnID string, post *model.Post) error {
	r.stopHeartbeat()

	switch cause := context.Cause(r.ctx); {
	case postrun.LostPost(r.ctx):
		// Another run may own the post now, so this one writes nothing
		// more; the turn stays streaming without a heartbeat and the
		// recovery sweep marks the post.
		c.mmClient.LogError("Approved tool run lost its post while its tools ran; results discarded", "error", cause, "post_id", post.Id, "turn_id", turnID)
		return fmt.Errorf("run on post %s lost the post while its tool calls ran: %w", post.Id, ErrToolRunInterrupted)
	case r.shuttingDown():
		// Recorded below.
	case errors.Is(cause, errToolRunTakenOver):
		c.mmClient.LogError("Approved tool run was marked interrupted by stream recovery while its tools ran; results discarded", "post_id", post.Id, "turn_id", turnID)
		return fmt.Errorf("turn %s left the streaming state while its tool calls ran: %w", turnID, ErrToolRunInterrupted)
	case errors.Is(cause, errToolRunHeartbeatLost):
		// The turn stays streaming without a heartbeat; the recovery
		// sweep marks the post.
		c.mmClient.LogError("Approved tool run stopped after its turn could not be kept fresh; results discarded", "post_id", post.Id, "turn_id", turnID)
		return fmt.Errorf("turn %s could not be kept fresh while its tool calls ran: %w", turnID, ErrToolRunInterrupted)
	default:
		c.mmClient.LogError("Approved tool run ended while its tools ran; results discarded", "error", cause, "post_id", post.Id, "turn_id", turnID)
		return fmt.Errorf("run on post %s ended while its tool calls ran: %w: %w", post.Id, cause, ErrToolRunInterrupted)
	}

	moved, err := c.convService.TransitionTurnStatus(turnID, store.TurnStatusStreaming, store.TurnStatusInterrupted)
	if err != nil {
		// The turn stays streaming without a heartbeat; the next
		// activation's sweep marks the post.
		c.mmClient.LogError("Failed to mark interrupted approved tool run", "error", err, "post_id", post.Id, "turn_id", turnID)
		return fmt.Errorf("failed to mark turn %s interrupted: %w: %w", turnID, err, ErrToolRunInterrupted)
	}
	if !moved {
		c.mmClient.LogError("Approved tool run was marked interrupted by stream recovery before shutdown recorded it", "post_id", post.Id, "turn_id", turnID)
		return fmt.Errorf("turn %s left the streaming state while its tool calls ran: %w", turnID, ErrToolRunInterrupted)
	}

	if err := c.markPostInterrupted(post.Id, streaming.InterruptedReasonShutdown); err != nil {
		c.mmClient.LogError("Failed to mark post of interrupted approved tool run; leaving it for stream recovery", "error", err, "post_id", post.Id, "turn_id", turnID)
		if releaseErr := c.convService.ReleaseStreamingTurnClaim(turnID); releaseErr != nil {
			c.mmClient.LogError("Failed to release interrupted approved tool run for stream recovery", "error", releaseErr, "post_id", post.Id, "turn_id", turnID)
		}
		return fmt.Errorf("failed to mark post %s interrupted: %w: %w", post.Id, err, ErrToolRunInterrupted)
	}
	return fmt.Errorf("tool calls on post %s were interrupted by plugin shutdown: %w", post.Id, ErrToolRunInterrupted)
}

// markToolRunStopped marks the post of a run the requester stopped, as a
// stopped stream marks its post, and tells clients the run was canceled. It
// re-reads the post so only the stopped prop changes.
func (c *Conversations) markToolRunStopped(post *model.Post) error {
	current, err := c.mmClient.GetPost(post.Id)
	if err != nil {
		return fmt.Errorf("failed to get stopped post: %w", err)
	}
	current.AddProp(streaming.GenerationStoppedProp, true)
	if err := c.mmClient.UpdatePost(current); err != nil {
		return fmt.Errorf("failed to mark post stopped: %w", err)
	}
	c.publishPostControl(post, streaming.PostStreamingControlCancel)
	return nil
}

// markPostInterrupted re-reads the post so only the interruption props change.
func (c *Conversations) markPostInterrupted(postID, reason string) error {
	post, err := c.mmClient.GetPost(postID)
	if err != nil {
		return fmt.Errorf("failed to get post: %w", err)
	}
	streaming.MarkInterrupted(post, reason, model.GetMillis())
	if err := c.mmClient.UpdatePost(post); err != nil {
		return fmt.Errorf("failed to update post: %w", err)
	}
	return nil
}

// isClaimedToolRunTurn reports whether turn is an approval run in progress:
// streaming with tool calls a claim already accepted. Such a turn never
// becomes pending again, so a click on it need not wait for it to settle.
func isClaimedToolRunTurn(turn store.Turn) bool {
	if turn.Status != store.TurnStatusStreaming {
		return false
	}
	blocks, err := conversation.UnmarshalBlocks(turn.Content)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(blocks, func(b conversation.ContentBlock) bool {
		return b.Type == conversation.BlockTypeToolUse && b.Status == conversation.StatusAccepted
	})
}
