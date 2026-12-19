// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package postrun_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/postrun"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// kv is an in-memory plugin KV store that records the order of lease events.
type kv struct {
	mu       sync.Mutex
	data     map[string]any
	renewErr error
	// renewHang, when set, blocks renewals until it is closed.
	renewHang chan struct{}
	log       *eventLog
}

func (k *kv) KVCompareAndSetWithExpiry(key string, oldValue, newValue any, _ time.Duration) (bool, error) {
	k.mu.Lock()
	renewErr, renewHang := k.renewErr, k.renewHang
	k.mu.Unlock()
	if oldValue != nil && renewHang != nil {
		<-renewHang
	}
	if oldValue != nil && renewErr != nil {
		return false, renewErr
	}
	return k.KVCompareAndSet(key, oldValue, newValue)
}

func (k *kv) KVCompareAndSet(key string, oldValue, newValue any) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.data == nil {
		k.data = map[string]any{}
	}
	current, held := k.data[key]
	switch {
	case oldValue == nil && held, oldValue != nil && current != oldValue:
		return false, nil
	case newValue == nil:
		delete(k.data, key)
		k.log.add("lease released")
	default:
		k.data[key] = newValue
	}
	return true, nil
}

func (k *kv) LogWarn(string, ...any) {}

func (k *kv) set(key string, value any) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.data == nil {
		k.data = map[string]any{}
	}
	k.data[key] = value
}

func (k *kv) held(key string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	_, ok := k.data[key]
	return ok
}

// streams mirrors the streaming service's post registry.
type streams struct {
	mu      sync.Mutex
	cancels map[string]context.CancelFunc
	log     *eventLog
}

func (s *streams) GetStreamingContext(ctx context.Context, postID string) (context.Context, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.cancels[postID]; ok {
		return nil, streaming.ErrAlreadyStreamingToPost
	}
	if s.cancels == nil {
		s.cancels = map[string]context.CancelFunc{}
	}
	ctx, cancel := context.WithCancel(ctx)
	s.cancels[postID] = cancel
	return ctx, nil
}

func (s *streams) FinishStreaming(postID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel, ok := s.cancels[postID]; ok {
		cancel()
		delete(s.cancels, postID)
		s.log.add("stream finished")
	}
}

func (s *streams) stop(postID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel, ok := s.cancels[postID]; ok {
		cancel()
	}
}

type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) add(event string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
}

func (l *eventLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.events...)
}

const postID = "post-id"

func newLeases() (*postrun.Leases, *kv, *streams, *eventLog) {
	log := &eventLog{}
	store := &kv{log: log}
	registry := &streams{log: log}
	return postrun.New(store, registry), store, registry, log
}

func TestRunHoldsThePostUntilItCloses(t *testing.T) {
	leases, store, registry, log := newLeases()

	run, err := leases.Acquire(context.Background(), postID)
	require.NoError(t, err)
	_, err = leases.Acquire(context.Background(), postID)
	require.ErrorIs(t, err, postrun.ErrLeaseHeld, "a second run is refused while the first holds the post")

	run.Defer(func() { log.add("first deferred") })
	run.Defer(func() {
		assert.Error(t, run.Ctx.Err(), "the run is canceled before its cleanup runs")
		log.add("last deferred")
	})
	run.Close()
	run.Close()

	assert.Equal(t, []string{"last deferred", "first deferred", "stream finished", "lease released"}, log.all(),
		"cleanup runs last-registered first, then the post is released on this node and then across the cluster")
	assert.False(t, store.held(postrun.KeyPrefix+postID))
	_, err = registry.GetStreamingContext(context.Background(), postID)
	assert.NoError(t, err, "the node's handle is released")
}

func TestAcquireRefusesAPostStreamingOnThisNode(t *testing.T) {
	leases, store, registry, _ := newLeases()
	_, err := registry.GetStreamingContext(context.Background(), postID)
	require.NoError(t, err)

	_, err = leases.Acquire(context.Background(), postID)

	require.ErrorIs(t, err, postrun.ErrStreamingHere)
	require.ErrorIs(t, err, streaming.ErrAlreadyStreamingToPost)
	assert.False(t, store.held(postrun.KeyPrefix+postID), "the lease is given back")
}

func TestStopReachesTheRun(t *testing.T) {
	leases, _, registry, _ := newLeases()
	run, err := leases.Acquire(context.Background(), postID)
	require.NoError(t, err)
	defer run.Close()

	registry.stop(postID)

	assert.Error(t, run.Ctx.Err(), "a Stop cancels the run as soon as it holds the post")
	assert.False(t, run.Lost(), "a stopped run still holds its post")
	assert.False(t, postrun.LostPost(run.Ctx))
}

func TestRunStopsWhenItsLeaseIsLost(t *testing.T) {
	tests := []struct {
		name string
		lose func(t *testing.T, store *kv)
	}{
		{name: "another run took the lease", lose: func(_ *testing.T, store *kv) { store.set(postrun.KeyPrefix+postID, "other-run") }},
		{name: "the lease cannot be renewed", lose: func(_ *testing.T, store *kv) {
			store.mu.Lock()
			store.renewErr = errors.New("KV store unavailable")
			store.mu.Unlock()
		}},
		{name: "a renewal call hangs", lose: func(t *testing.T, store *kv) {
			hang := make(chan struct{})
			store.mu.Lock()
			store.renewHang = hang
			store.mu.Unlock()
			// The run waits for its renewal to return before it releases
			// the post.
			t.Cleanup(func() { close(hang) })
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The bubble's clock only moves when every goroutine waits, so the
			// time the run took to stop is exact.
			synctest.Test(t, func(t *testing.T) {
				leases, store, _, _ := newLeases()
				leases = leases.WithTiming(200*time.Millisecond, 20*time.Millisecond)
				acquiredAt := time.Now()
				run, err := leases.Acquire(t.Context(), postID)
				require.NoError(t, err)
				t.Cleanup(run.Close)

				tt.lose(t, store)

				select {
				case <-run.Ctx.Done():
				case <-time.After(2 * time.Second):
					require.FailNow(t, "a run that lost its lease must stop")
				}
				// The lease holds for its TTL from its last renewal; a run
				// stopped by half of it leaves a write it checked its context
				// for the other half to finish before a peer can take the post.
				assert.LessOrEqual(t, time.Since(acquiredAt), 100*time.Millisecond, "the run stops by half its lease TTL")
				assert.ErrorIs(t, context.Cause(run.Ctx), streaming.ErrRunOwnershipLost)
				assert.True(t, run.Lost())
				assert.True(t, postrun.LostPost(run.Ctx), "the loss is read from the run's context too")
			})
		})
	}
}

func TestAcquireWhenReleased(t *testing.T) {
	tests := []struct {
		name        string
		refuse      bool
		releaseHeld bool
		wantErr     error
	}{
		{name: "waits for a run that is releasing", releaseHeld: true},
		{name: "refuses a run that is still running at once", refuse: true, wantErr: postrun.ErrLeaseHeld},
		{name: "gives up when the holder never releases", wantErr: postrun.ErrLeaseHeld},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The bubble's clock only moves while every goroutine waits, so a
			// refusal that does not wait takes no time at all.
			synctest.Test(t, func(t *testing.T) {
				leases, _, _, _ := newLeases()
				held, err := leases.Acquire(t.Context(), postID)
				require.NoError(t, err)
				defer held.Close()
				checks := 0
				refuse := func() (bool, error) {
					checks++
					if tt.releaseHeld && checks == 2 {
						held.Close()
					}
					return tt.refuse, nil
				}

				start := time.Now()
				run, err := leases.AcquireWhenReleased(t.Context(), postID, 500*time.Millisecond, refuse)

				if tt.wantErr != nil {
					require.ErrorIs(t, err, tt.wantErr)
					if tt.refuse {
						assert.Equal(t, 1, checks)
						assert.Zero(t, time.Since(start), "a running holder is refused without waiting")
					} else {
						assert.Equal(t, 500*time.Millisecond, time.Since(start).Round(50*time.Millisecond), "the wait is bounded")
					}
					return
				}
				require.NoError(t, err)
				run.Close()
			})
		})
	}
}

// Nodes running different plugin versions during a rolling upgrade must
// contend for the same lease key.
func TestKeyIsSharedAcrossVersions(t *testing.T) {
	assert.Equal(t, "post_run_reservation_", postrun.KeyPrefix)
}
