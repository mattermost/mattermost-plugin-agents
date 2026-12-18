// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"context"
	"sync"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/lifecycle"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

const (
	modelLimitFetchTimeout  = 5 * time.Second
	modelLimitRetryCooldown = time.Minute
)

// modelLimitResolver fetches and caches a service's model token limits for
// the lifetime of its ServiceClient. Because a ServiceClient is rebuilt
// whenever its ServiceConfig changes, the resolver never outlives the service
// configuration it was created for.
//
// The model list is fetched in the background, never on a caller's goroutine:
// warm starts it when the client is built, and a lookup starts it when nothing
// has been fetched yet. Only a request lookup ever waits, under the request's
// context, and only for the first fetch; a retry after a failure never holds
// up a request.
type modelLimitResolver struct {
	svc           llm.ServiceConfig
	fetcher       func(ctx context.Context, svc llm.ServiceConfig) ([]llm.ModelInfo, error)
	now           func() time.Time
	retryCooldown time.Duration

	stopCtx context.Context
	stop    context.CancelFunc
	// fetches tracks the background fetch so shutdown can wait for it.
	fetches sync.WaitGroup

	mu          sync.Mutex
	loaded      bool
	models      []llm.ModelInfo
	nextRetryAt time.Time
	inflight    chan struct{}
}

func newModelLimitResolver(svc llm.ServiceConfig) *modelLimitResolver {
	if !SupportsModelLimitAutoDetect(svc) {
		return nil
	}
	stopCtx, stop := context.WithCancel(lifecycle.Context())
	return &modelLimitResolver{
		svc:           svc,
		fetcher:       FetchModelsForService,
		now:           time.Now,
		retryCooldown: modelLimitRetryCooldown,
		stopCtx:       stopCtx,
		stop:          stop,
	}
}

// shutdown stops fetching and waits for a fetch in progress to return.
func (r *modelLimitResolver) shutdown() {
	if r == nil {
		return
	}
	// Stopping under mu means no fetch can start once Wait begins.
	r.mu.Lock()
	r.stop()
	r.mu.Unlock()
	r.fetches.Wait()
}

// warm starts fetching the model list in the background unless the service
// configures both of its limits, or the list is loaded, already being fetched,
// or cooling down after a failed fetch.
func (r *modelLimitResolver) warm() {
	if r == nil || (r.svc.InputTokenLimit > 0 && r.svc.OutputTokenLimit > 0) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.startLocked()
}

// cached returns the limits reported for model without waiting. When the list
// is not loaded it starts a background fetch and returns no limits.
func (r *modelLimitResolver) cached(model string) ModelTokenLimits {
	if r == nil || model == "" {
		return ModelTokenLimits{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.loaded {
		limits, _ := FindModelTokenLimits(r.models, model)
		return limits
	}
	r.startLocked()
	return ModelTokenLimits{}
}

// resolve returns the limits reported for model. Until the first fetch has
// finished it waits for it, giving up when ctx ends; after that it never
// waits, so a fetch retried after a failure runs in the background.
// Concurrent callers share a single fetch.
func (r *modelLimitResolver) resolve(ctx context.Context, model string) ModelTokenLimits {
	if r == nil || model == "" || ctx.Err() != nil {
		return ModelTokenLimits{}
	}
	r.mu.Lock()
	if r.loaded {
		limits, _ := FindModelTokenLimits(r.models, model)
		r.mu.Unlock()
		return limits
	}
	wait := r.startLocked()
	// Nothing is loaded, so without a recorded failure no fetch has finished.
	firstFetch := r.nextRetryAt.IsZero()
	r.mu.Unlock()
	if wait == nil || !firstFetch {
		return ModelTokenLimits{}
	}

	select {
	case <-wait:
	case <-ctx.Done():
		return ModelTokenLimits{}
	case <-r.stopCtx.Done():
		return ModelTokenLimits{}
	}
	return r.cached(model)
}

// startLocked starts a background fetch when one may run and returns the
// channel closed when the current fetch finishes, or nil when none is running.
// r.mu must be held.
func (r *modelLimitResolver) startLocked() <-chan struct{} {
	if r.loaded || r.inflight != nil || r.stopCtx.Err() != nil {
		return r.inflight
	}
	if !r.nextRetryAt.IsZero() && r.now().Before(r.nextRetryAt) {
		return nil
	}
	done := make(chan struct{})
	r.inflight = done
	r.fetches.Go(func() { r.fetch(done) })
	return done
}

// fetch fetches the model list once and records the result. Failed fetches
// back off for retryCooldown so an unreachable endpoint is not asked on every
// request, while still recovering once it becomes available.
func (r *modelLimitResolver) fetch(done chan struct{}) {
	fetchCtx, cancel := context.WithTimeout(r.stopCtx, modelLimitFetchTimeout)
	defer cancel()

	models, err := r.fetcher(fetchCtx, r.svc)
	if err == nil && models == nil {
		models = []llm.ModelInfo{}
	}

	r.mu.Lock()
	if err == nil {
		r.models = models
		r.loaded = true
		r.nextRetryAt = time.Time{}
	} else {
		r.nextRetryAt = r.now().Add(r.retryCooldown)
	}
	r.inflight = nil
	r.mu.Unlock()
	close(done)
}
