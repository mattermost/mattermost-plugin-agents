// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/bifrost"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/lifecycle"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

const (
	defaultTokenLimitBackfillTimeout = 5 * time.Second
	maxRuntimeApplyRetries           = 3
)

var errNoTokenLimitChanges = errors.New("no token limit changes to apply")

// conditionalConfigUpdater is implemented by *config.Container so delayed
// background writes apply conditionally and never revert a newer runtime
// configuration committed concurrently.
type conditionalConfigUpdater interface {
	Generation() uint64
	UpdateIfGeneration(expectedGen uint64, newConfig *config.Config) bool
}

// ModelFetcher lists models and their reported token limits for a service.
type ModelFetcher func(ctx context.Context, svc llm.ServiceConfig) ([]llm.ModelInfo, error)

// TokenLimitBackfiller detects input and output token limits from provider
// model listings and writes them back to stored service configurations when
// those fields were left unset (0).
type TokenLimitBackfiller struct {
	fetcher           ModelFetcher
	configStore       ConfigStore
	configUpdater     ConfigUpdater
	clusterNotifier   ClusterNotifier
	log               *pluginapi.LogService
	perServiceTimeout time.Duration
	wg                sync.WaitGroup
}

// NewTokenLimitBackfiller constructs a backfiller backed by bifrost.FetchModelsForService.
func NewTokenLimitBackfiller(
	configStore ConfigStore,
	configUpdater ConfigUpdater,
	clusterNotifier ClusterNotifier,
	log *pluginapi.LogService,
) *TokenLimitBackfiller {
	return &TokenLimitBackfiller{
		fetcher:           bifrost.FetchModelsForService,
		configStore:       configStore,
		configUpdater:     configUpdater,
		clusterNotifier:   clusterNotifier,
		log:               log,
		perServiceTimeout: defaultTokenLimitBackfillTimeout,
	}
}

// SetFetcherForTest overrides the model fetcher for deterministic tests.
func (b *TokenLimitBackfiller) SetFetcherForTest(fn ModelFetcher) {
	b.fetcher = fn
}

// Wait blocks until all scheduled async backfill goroutines complete.
func (b *TokenLimitBackfiller) Wait() {
	b.wg.Wait()
}

// HasServicesNeedingTokenLimitBackfill reports whether any service in services
// is eligible for automatic token-limit detection.
func HasServicesNeedingTokenLimitBackfill(services []llm.ServiceConfig) bool {
	return slices.ContainsFunc(services, needsTokenLimitBackfill)
}

func needsTokenLimitBackfill(svc llm.ServiceConfig) bool {
	if svc.ID == "" || svc.DefaultModel == "" {
		return false
	}
	if svc.InputTokenLimit > 0 && svc.OutputTokenLimit > 0 {
		return false
	}
	return bifrost.SupportsModelLimitAutoDetect(svc)
}

// Schedule kicks off an asynchronous best-effort backfill for any eligible
// services with unset (0) input or output token limits.
func (b *TokenLimitBackfiller) Schedule(services []llm.ServiceConfig) {
	if b == nil || b.configStore == nil || b.fetcher == nil {
		return
	}
	var candidates []llm.ServiceConfig
	for _, svc := range services {
		if needsTokenLimitBackfill(svc) {
			candidates = append(candidates, svc)
		}
	}
	if len(candidates) == 0 {
		return
	}

	ctx := lifecycle.Context()
	b.wg.Go(func() {
		b.Backfill(ctx, candidates)
	})
}

type tokenLimitUpdate struct {
	identity     bifrost.ModelListingIdentity
	defaultModel string
	limits       bifrost.ModelTokenLimits
}

// Backfill fetches provider model metadata for eligible services with unset (0)
// limits, atomically persists any newly discovered limits back into the active
// configuration (only for fields still at 0 on the same model and upstream
// service identity), and notifies peer nodes. It returns true when the stored
// configuration was updated.
func (b *TokenLimitBackfiller) Backfill(ctx context.Context, services []llm.ServiceConfig) bool {
	if b == nil || b.configStore == nil || b.fetcher == nil {
		return false
	}

	var updates []tokenLimitUpdate
	for _, svc := range services {
		if ctx.Err() != nil {
			return false
		}
		if !needsTokenLimitBackfill(svc) {
			continue
		}

		fetchCtx, cancel := context.WithTimeout(ctx, b.perServiceTimeout)
		models, err := b.fetcher(fetchCtx, svc)
		cancel()
		if err != nil {
			if b.log != nil {
				b.log.Debug("Skipping token limit auto-detection: failed to fetch models",
					"service_id", svc.ID,
					"service_type", svc.Type,
					"model", svc.DefaultModel,
					"error", err.Error(),
				)
			}
			continue
		}

		limits, found := bifrost.FindModelTokenLimits(models, svc.DefaultModel)
		if !found {
			continue
		}

		inputUseful := svc.InputTokenLimit == 0 && limits.InputTokenLimit > 0
		outputUseful := svc.OutputTokenLimit == 0 && limits.OutputTokenLimit > 0
		if !inputUseful && !outputUseful {
			continue
		}

		updates = append(updates, tokenLimitUpdate{
			identity:     bifrost.ServiceModelListingIdentity(svc),
			defaultModel: svc.DefaultModel,
			limits:       limits,
		})
	}

	if len(updates) == 0 {
		return false
	}

	var expectedGen uint64
	condUpdater, hasCondUpdater := b.configUpdater.(conditionalConfigUpdater)
	if hasCondUpdater {
		expectedGen = condUpdater.Generation()
	}

	outcome, err := b.configStore.UpdateConfigWithOutcome(func(prev *config.Config) (config.Config, error) {
		if prev == nil {
			return config.Config{}, errNoTokenLimitChanges
		}
		next := *prev.Clone()
		changed := false
		for _, upd := range updates {
			for i := range next.Services {
				svc := &next.Services[i]
				if bifrost.ServiceModelListingIdentity(*svc) != upd.identity || svc.DefaultModel != upd.defaultModel {
					continue
				}
				if svc.InputTokenLimit == 0 && upd.limits.InputTokenLimit > 0 {
					svc.InputTokenLimit = upd.limits.InputTokenLimit
					changed = true
				}
				if svc.OutputTokenLimit == 0 && upd.limits.OutputTokenLimit > 0 {
					svc.OutputTokenLimit = upd.limits.OutputTokenLimit
					changed = true
				}
			}
		}
		if !changed {
			return config.Config{}, errNoTokenLimitChanges
		}
		return next, nil
	})
	if errors.Is(err, errNoTokenLimitChanges) {
		return false
	}
	if err != nil {
		if b.log != nil {
			b.log.Warn("Failed to persist auto-detected service token limits", "error", err.Error())
		}
		return false
	}

	applied := b.applyRuntimeConfig(expectedGen, &outcome.Config, condUpdater, hasCondUpdater)
	if b.clusterNotifier != nil {
		if pubErr := b.clusterNotifier.PublishConfigUpdate(); pubErr != nil && b.log != nil {
			b.log.Warn("Failed to publish config update after token limit auto-detection", "error", pubErr.Error())
		}
	}
	return applied
}

// applyRuntimeConfig updates the in-memory config without reverting a newer
// save that raced with the backfill commit. When the container's generation
// advanced since expectedGen was captured, it reloads the latest persisted
// config from storage and retries conditionally. Returns true when local
// in-memory state was successfully updated.
func (b *TokenLimitBackfiller) applyRuntimeConfig(
	expectedGen uint64,
	committed *config.Config,
	condUpdater conditionalConfigUpdater,
	hasCondUpdater bool,
) bool {
	if b.configUpdater == nil {
		return true
	}
	if !hasCondUpdater {
		b.configUpdater.Update(committed)
		return true
	}
	if condUpdater.UpdateIfGeneration(expectedGen, committed) {
		return true
	}
	for range maxRuntimeApplyRetries {
		gen := condUpdater.Generation()
		latest, err := b.configStore.GetConfig()
		if err != nil {
			if b.log != nil {
				b.log.Warn("Failed to reload config after token limit backfill generation mismatch", "error", err.Error())
			}
			return false
		}
		if latest == nil {
			return false
		}
		if condUpdater.UpdateIfGeneration(gen, latest) {
			return true
		}
	}
	if b.log != nil {
		b.log.Warn("Exhausted retries applying runtime config after token limit backfill")
	}
	return false
}
