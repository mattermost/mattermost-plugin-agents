// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

// Package postrun holds the one run that may write to an agent post: a lease
// on the post across the cluster and this node's cancel handle for it, taken
// and released together. A new reply, a regenerate, a tool decision or an
// analysis acquires the post before its first model call and closes the run
// once its stream ends, so no second run can start on the post meanwhile and
// a Stop reaches the run from the moment it holds the post.
package postrun

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost/server/public/model"
)

// KeyPrefix namespaces post leases in the plugin KV store. Every node of a
// cluster, old or new, must use the same key for a post.
const KeyPrefix = "post_run_reservation_"

// DefaultTTL is how long a lease outlives its last renewal, so a post is
// freed if the node running it dies.
const DefaultTTL = streaming.StaleStreamThreshold

// pollInterval is how often AcquireWhenReleased retries.
const pollInterval = 50 * time.Millisecond

var (
	// ErrLeaseHeld is returned when another run, possibly on another node,
	// holds the post.
	ErrLeaseHeld = fmt.Errorf("post already has a run in progress: %w", streaming.ErrAlreadyStreamingToPost)

	// ErrStreamingHere is returned when this node streams to the post outside
	// a run.
	ErrStreamingHere = fmt.Errorf("post is already streaming on this node: %w", streaming.ErrAlreadyStreamingToPost)
)

// KV is the cluster-wide store the lease lives in.
type KV interface {
	KVCompareAndSetWithExpiry(key string, oldValue, newValue any, ttl time.Duration) (bool, error)
	KVCompareAndSet(key string, oldValue, newValue any) (bool, error)
	LogWarn(msg string, keyValuePairs ...any)
}

// Streams is this node's registry of the posts being streamed to, which Stop
// cancels through.
type Streams interface {
	GetStreamingContext(ctx context.Context, postID string) (context.Context, error)
	FinishStreaming(postID string)
}

// Leases acquires posts for runs.
type Leases struct {
	kv         KV
	streams    Streams
	ttl        time.Duration
	renewEvery time.Duration
}

// New returns the leases of posts kept in kv and streamed through streams.
func New(kv KV, streams Streams) *Leases {
	return &Leases{kv: kv, streams: streams, ttl: DefaultTTL, renewEvery: DefaultTTL / 3}
}

// WithTiming returns l with a lease TTL of ttl, renewed every renewEvery.
func (l *Leases) WithTiming(ttl, renewEvery time.Duration) *Leases {
	timed := *l
	timed.ttl, timed.renewEvery = ttl, renewEvery
	return &timed
}

// Run is one run's hold on a post. Ctx is canceled when the requester stops
// the run, when the lease is lost or cannot be renewed for half its TTL, on
// plugin shutdown, and when the run closes.
type Run struct {
	Ctx context.Context

	leases    *Leases
	postID    string
	token     string
	cancel    context.CancelCauseFunc
	stopRenew chan struct{}
	renewDone chan struct{}
	closeOnce sync.Once
	lost      atomic.Bool

	mu       sync.Mutex
	deferred []func()
}

// Acquire acquires postID for a run: first its lease across the cluster, then
// this node's cancel handle. Ctx derives from ctx.
func (l *Leases) Acquire(ctx context.Context, postID string) (*Run, error) {
	key := KeyPrefix + postID
	token := model.NewId()
	attempt := time.Now()
	claimed, err := l.kv.KVCompareAndSetWithExpiry(key, nil, token, l.ttl)
	if err != nil {
		return nil, fmt.Errorf("failed to reserve post for a run: %w", err)
	}
	if !claimed {
		return nil, ErrLeaseHeld
	}

	leaseCtx, cancel := context.WithCancelCause(ctx)
	runCtx, err := l.streams.GetStreamingContext(leaseCtx, postID)
	if err != nil {
		cancel(nil)
		l.releaseLease(key, token, postID)
		if errors.Is(err, streaming.ErrAlreadyStreamingToPost) {
			return nil, ErrStreamingHere
		}
		return nil, fmt.Errorf("failed to register the run's stream: %w", err)
	}

	r := &Run{
		leases:    l,
		postID:    postID,
		token:     token,
		cancel:    cancel,
		stopRenew: make(chan struct{}),
		renewDone: make(chan struct{}),
	}
	r.Ctx = context.WithValue(runCtx, runKey{}, r)
	go r.renew(key, attempt, l.ttl, l.renewEvery)
	return r, nil
}

// AcquireWhenReleased acquires postID like Acquire, but when another run
// holds its lease it waits up to wait for that run to release it: a run keeps
// its post briefly after its stream ends, while its tool runner exits and its
// scoped session is revoked. refuse, checked while waiting, reports a holder
// that is still running, which is refused at once. On timeout or refusal it
// returns ErrLeaseHeld.
func (l *Leases) AcquireWhenReleased(ctx context.Context, postID string, wait time.Duration, refuse func() (bool, error)) (*Run, error) {
	deadline := time.Now().Add(wait)
	for {
		run, err := l.Acquire(ctx, postID)
		if !errors.Is(err, ErrLeaseHeld) || !time.Now().Before(deadline) {
			return run, err
		}
		if refuse != nil {
			refused, refuseErr := refuse()
			if refuseErr != nil {
				return nil, refuseErr
			}
			if refused {
				return nil, err
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// renew extends the lease until the run closes. The lease holds for ttl from
// the start of the call that last set it, so the run is canceled half a TTL
// after that start, by a timer that fires even while a renewal call hangs: a
// live Ctx leaves the run at least half a TTL before another run can take the
// post. A run whose lease was taken over is canceled at once.
func (r *Run) renew(key string, setAt time.Time, ttl, renewEvery time.Duration) {
	defer close(r.renewDone)
	maxAge := ttl / 2
	expire := time.AfterFunc(maxAge-time.Since(setAt), func() {
		r.lose("Post run reservation could not be renewed; stopping the run")
	})
	defer expire.Stop()
	ticker := time.NewTicker(renewEvery)
	defer ticker.Stop()
	for {
		select {
		case <-r.stopRenew:
			return
		case <-ticker.C:
			attempt := time.Now()
			renewed, err := r.leases.kv.KVCompareAndSetWithExpiry(key, r.token, r.token, ttl)
			switch {
			case err != nil:
				r.leases.kv.LogWarn("Failed to renew post run reservation", "error", err, "post_id", r.postID)
			case renewed:
				expire.Reset(maxAge - time.Since(attempt))
			default:
				r.lose("Post run reservation was lost; stopping the run")
				return
			}
		}
	}
}

// lose records that the run lost its post, then logs why and cancels it.
func (r *Run) lose(why string) {
	r.lost.Store(true)
	r.leases.kv.LogWarn(why, "post_id", r.postID)
	r.cancel(streaming.ErrRunOwnershipLost)
}

// Lost reports whether the run lost its post: its lease was taken over, or
// could not be renewed for half its TTL. Another run may own the post then, so
// the run writes nothing more to it. Unlike Ctx's cancellation cause, a Stop
// or shutdown that canceled the run first does not hide the loss.
func (r *Run) Lost() bool {
	return r.lost.Load()
}

// runKey keys a run in its own Ctx.
type runKey struct{}

// LostPost reports whether ctx derives from the Ctx of a run that lost its
// post (see Run.Lost), for code that holds only the run's context, such as a
// tool loop saving its rounds when it ends.
func LostPost(ctx context.Context) bool {
	r, ok := ctx.Value(runKey{}).(*Run)
	return ok && r.Lost()
}

// Defer registers f to run when the run closes, after Ctx is canceled and
// before the post is released. Deferred funcs run last-registered first, so a
// run registers its tool runner's exit last to have it awaited first.
func (r *Run) Defer(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deferred = append(r.deferred, f)
}

// Close ends the run: it cancels Ctx, runs the deferred funcs, then releases
// the post on this node, which lets a Stop waiting on it return, and across
// the cluster. It is idempotent, and releases only this run's own hold: a
// lease lost to another run is left to it.
func (r *Run) Close() {
	r.closeOnce.Do(func() {
		r.cancel(context.Canceled)
		r.mu.Lock()
		deferred := slices.Clone(r.deferred)
		r.mu.Unlock()
		for _, f := range slices.Backward(deferred) {
			f()
		}
		r.leases.streams.FinishStreaming(r.postID)
		close(r.stopRenew)
		<-r.renewDone
		r.leases.releaseLease(KeyPrefix+r.postID, r.token, r.postID)
	})
}

// releaseLease deletes the lease only while it still holds token.
func (l *Leases) releaseLease(key, token, postID string) {
	if _, err := l.kv.KVCompareAndSet(key, token, nil); err != nil {
		l.kv.LogWarn("Failed to release post run reservation", "error", err, "post_id", postID)
	}
}
