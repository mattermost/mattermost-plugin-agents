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

// modelLimitResolver lazily fetches and caches a service's model token limits
// for the lifetime of its ServiceClient. Because a ServiceClient is rebuilt
// whenever its ServiceConfig changes, the resolver never outlives the service
// configuration it was created for.
type modelLimitResolver struct {
	svc           llm.ServiceConfig
	fetcher       func(ctx context.Context, svc llm.ServiceConfig) ([]llm.ModelInfo, error)
	now           func() time.Time
	retryCooldown time.Duration

	stopCtx context.Context
	stop    context.CancelFunc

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

func (r *modelLimitResolver) shutdown() {
	if r != nil && r.stop != nil {
		r.stop()
	}
}

// resolve returns the provider-reported token limits for model, fetching the
// service's model list lazily on first use. Concurrent callers share a single
// in-flight fetch without holding any mutex across network I/O. Failed fetches
// back off for retryCooldown so an unreachable endpoint does not stall every
// request while still recovering once the endpoint becomes available.
func (r *modelLimitResolver) resolve(ctx context.Context, model string) ModelTokenLimits {
	if r == nil || model == "" || ctx.Err() != nil || r.stopCtx.Err() != nil {
		return ModelTokenLimits{}
	}

	for {
		r.mu.Lock()
		if r.loaded {
			models := r.models
			r.mu.Unlock()
			limits, _ := FindModelTokenLimits(models, model)
			return limits
		}
		if !r.nextRetryAt.IsZero() && r.now().Before(r.nextRetryAt) {
			r.mu.Unlock()
			return ModelTokenLimits{}
		}
		if wait := r.inflight; wait != nil {
			r.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return ModelTokenLimits{}
			case <-r.stopCtx.Done():
				return ModelTokenLimits{}
			}
		}

		done := make(chan struct{})
		r.inflight = done
		r.mu.Unlock()

		models, err := r.fetchOnce(done)
		if err != nil {
			return ModelTokenLimits{}
		}
		limits, _ := FindModelTokenLimits(models, model)
		return limits
	}
}

func (r *modelLimitResolver) fetchOnce(done chan struct{}) ([]llm.ModelInfo, error) {
	var (
		models []llm.ModelInfo
		err    error
	)
	defer func() {
		r.mu.Lock()
		if err == nil && models != nil {
			r.models = models
			r.loaded = true
			r.nextRetryAt = time.Time{}
		} else {
			r.nextRetryAt = r.now().Add(r.retryCooldown)
		}
		r.inflight = nil
		r.mu.Unlock()
		close(done)
	}()

	fetchCtx, cancel := context.WithTimeout(r.stopCtx, modelLimitFetchTimeout)
	defer cancel()

	models, err = r.fetcher(fetchCtx, r.svc)
	if err == nil && models == nil {
		models = []llm.ModelInfo{}
	}
	return models, err
}
