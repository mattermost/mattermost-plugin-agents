// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/lifecycle"

	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/agentsetup"
	"github.com/mattermost/mattermost-plugin-agents/v2/api"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/autoreply"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/channelartifacts"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/customprompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/dictation"
	"github.com/mattermost/mattermost-plugin-agents/v2/embeddings"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/files"
	"github.com/mattermost/mattermost-plugin-agents/v2/i18n"
	"github.com/mattermost/mattermost-plugin-agents/v2/indexer"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/llmcontext"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/meetings"
	"github.com/mattermost/mattermost-plugin-agents/v2/metrics"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmtools"
	"github.com/mattermost/mattermost-plugin-agents/v2/projects"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/search"
	"github.com/mattermost/mattermost-plugin-agents/v2/skills"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/mattermost/mattermost/server/public/pluginapi/cluster"
	"github.com/mattermost/mattermost/server/public/shared/httpservice"
)

func main() {
	plugin.ClientMain(&Plugin{})
}

type Plugin struct {
	plugin.MattermostPlugin

	configuration config.Container

	pluginAPI            *pluginapi.Client
	apiService           *api.API
	agentSetup           *agentsetup.Service
	projects             *projects.Service
	bots                 *bots.MMBots
	indexerService       *indexer.Indexer
	conversationsService *conversations.Conversations
	channelArtifacts     *channelartifacts.Service
	mcpClientManager     *mcp.ClientManager
	mcpHandlers          *mcpserver.PluginMCPHandlers
	mcpLifecycle         *pluginMCPLifecycle
	streamingService     streaming.Service
	streamService        *streaming.MMPostStreamService
	recoveryMu           sync.Mutex
	recoveryTimer        *time.Timer
	telemetryShutdown    telemetry.ShutdownFunc
	telemetryMu          sync.Mutex
	telemetryMode        telemetry.OutputMode
	telemetryOTLP        telemetryOTLPSettings
	store                *store.Store
	autoreplyService     channelAutoReplyRefresher
	configMigrated       bool

	accessChecker    *accesscontrol.Checker
	dictationService *dictation.Service

	// licenseChangeListeners re-apply license-dependent runtime state (active
	// agents, embedding search, MCP connections) when the server license
	// changes.
	licenseChangeListeners []func()
}

type pluginLogger struct {
	service *pluginapi.LogService
}

func (l *pluginLogger) Debug(message string, keyValuePairs ...any) {
	if l == nil || l.service == nil {
		return
	}
	l.service.Debug(message, keyValuePairs...)
}

func (l *pluginLogger) Info(message string, keyValuePairs ...any) {
	if l == nil || l.service == nil {
		return
	}
	l.service.Info(message, keyValuePairs...)
}

func (l *pluginLogger) Warn(message string, keyValuePairs ...any) {
	if l == nil || l.service == nil {
		return
	}
	l.service.Warn(message, keyValuePairs...)
}

func (l *pluginLogger) Error(message string, keyValuePairs ...any) {
	if l == nil || l.service == nil {
		return
	}
	l.service.Error(message, keyValuePairs...)
}

func (p *Plugin) OnActivate() error {
	p.licenseChangeListeners = nil
	lifecycle.Start()
	pluginAPI := pluginapi.NewClient(p.API, p.Driver)
	p.pluginAPI = pluginAPI
	mmClient := mmapi.NewClient(pluginAPI, p.API)
	licenseChecker := enterprise.NewLicenseChecker(pluginAPI)
	dbClient := mmapi.NewDBClient(pluginAPI)

	// Initialize store and run database migrations
	p.store = store.New(dbClient.DB)
	mtx, err := cluster.NewMutex(p.API, "ai_db_migrations")
	if err != nil {
		return fmt.Errorf("failed to create cluster mutex: %w", err)
	}
	mtx.Lock()
	if migrateErr := func() error {
		defer mtx.Unlock()
		return p.store.RunMigrations()
	}(); migrateErr != nil {
		return fmt.Errorf("failed to run database migrations: %w", migrateErr)
	}

	i18nBundle := i18n.Init()

	llmUpstreamHTTPClient := httpservice.MakeHTTPServicePlugin(p.API).MakeClient(true)
	llmUpstreamHTTPClient.Timeout = time.Minute * 10 // LLM requests can be slow

	// Tune connection pool for LLM streaming: shorter idle timeout to avoid
	// reusing stale connections after SSE streams close during tool calling,
	// and more idle connections per host for concurrent LLM requests.
	if mmTransport, ok := llmUpstreamHTTPClient.Transport.(*httpservice.MattermostTransport); ok {
		if transport, ok := mmTransport.Transport.(*http.Transport); ok {
			transport.IdleConnTimeout = 30 * time.Second
			transport.MaxIdleConnsPerHost = 10
		}
	}

	untrustedHTTPClient := httpservice.MakeHTTPServicePlugin(p.API).MakeClient(false)

	metricsService := metrics.NewMetrics(metrics.InstanceInfo{
		InstallationID: os.Getenv("MM_CLOUD_INSTALLATION_ID"),
		PluginVersion:  manifest.Version, // Manifest imported from manifest.go which is generated by the build process
	})

	// One-time config data migration (config.json -> DB).
	// This uses a separate cluster mutex from schema migrations above,
	// ensuring only one node performs config migration at a time.
	mtx2, err := cluster.NewMutex(p.API, "ai_config_migration")
	if err != nil {
		return fmt.Errorf("failed to create config migration mutex: %w", err)
	}
	mtx2.Lock()

	migrated, err := p.store.IsConfigMigrated()
	if err != nil {
		mtx2.Unlock()
		return fmt.Errorf("failed to check config migration status: %w", err)
	}
	if !migrated {
		// Load from config.json
		var cfgWrap configuration
		if loadErr := p.API.LoadPluginConfiguration(&cfgWrap); loadErr != nil {
			mtx2.Unlock()
			return fmt.Errorf("failed to load plugin configuration for migration: %w", loadErr)
		}

		// Apply legacy config transforms
		loadLegacyConfig := func() (config.LegacyServiceConfig, error) {
			var legacy config.LegacyServiceConfig
			if legacyErr := p.API.LoadPluginConfiguration(&legacy); legacyErr != nil {
				return legacy, fmt.Errorf("failed to load legacy config: %w", legacyErr)
			}
			return legacy, nil
		}

		finalCfg, _, migrationErr := config.RunAllLegacyMigrations(cfgWrap.Config, loadLegacyConfig)
		if migrationErr != nil {
			mtx2.Unlock()
			return fmt.Errorf("failed to run legacy config migrations: %w", migrationErr)
		}

		// Write to DB (first entry in config history)
		if saveErr := p.store.SaveConfig(finalCfg); saveErr != nil {
			mtx2.Unlock()
			return fmt.Errorf("failed to save migrated config to database: %w", saveErr)
		}

		pluginAPI.Log.Info("Config migrated from config.json to database")
	}

	clearMigratedPluginSettings(pluginAPI)
	mtx2.Unlock()

	// ABAC ID migrations must run after the config.json->DB migration and
	// before runtime config is loaded. A follower that waited on the cluster
	// lock must reload the winner's remapped IDs even when Migrated is false.
	idsMigrated, err := runABACIDMigrations(p.API, pluginAPI, p.store)
	if err != nil {
		return fmt.Errorf("failed to run ABAC ID migrations: %w", err)
	}

	// Runs after the ID migration so agent versions record the remapped
	// service IDs. Not fatal: the next update of an agent records its prior
	// state first anyway.
	backfilled, backfillErr := p.store.BackfillAgentVersions()
	if backfilled > 0 {
		pluginAPI.Log.Info("Backfilled agent versions", "count", backfilled)
	}
	if backfillErr != nil {
		pluginAPI.Log.Error("Failed to backfill versions of some agents", "error", backfillErr.Error())
	}

	// Runs before agents are first loaded, so this node loads the result
	// whether it or a peer wrote it.
	projectToolsBackfilled, projectToolsErr := projects.BackfillAgentTools(p.store)
	if projectToolsErr != nil {
		pluginAPI.Log.Error("Failed to give project agents their tools", "error", projectToolsErr.Error())
	}

	// Runs after the ID migration (it matches agents to services by ID) and
	// before runtime config is loaded, so every node — including a follower
	// that found nothing left to migrate — loads the migrated policies and
	// builds its first language model from them.
	_, structuredOutputMigrated, err := migrateAgentStructuredOutputToServicePolicy(p.API, pluginAPI, p.store)
	if err != nil {
		pluginAPI.Log.Error("failed to migrate deprecated agent structured output to service policies", "error", err)
	}

	// Load the fully migrated config from DB into memory and set migrated flag.
	dbConfig, err := p.store.GetConfig()
	if err != nil {
		return fmt.Errorf("failed to load config from database: %w", err)
	}
	if dbConfig != nil {
		p.configuration.Update(dbConfig)
	}
	p.configMigrated = true

	p.applyAgentVersionRetention()
	p.configuration.RegisterUpdateListener(p.applyAgentVersionRetention)

	if idsMigrated || structuredOutputMigrated {
		if pubErr := p.PublishConfigUpdate(); pubErr != nil {
			pluginAPI.Log.Error("Failed to publish config update after migration", "error", pubErr.Error())
		}
	}
	if idsMigrated {
		if pubErr := p.PublishAgentUpdate(""); pubErr != nil {
			pluginAPI.Log.Error("Failed to publish agent update after ID migration", "error", pubErr.Error())
		}
	}

	// ABAC checker, built before bots.New so the composite usage gate always
	// has one. License/enablement is probed later via IsAvailable.
	mcpServerIDsByOrigin := func() map[string]string {
		mcpConfig := p.configuration.MCP()
		return mcpConfig.ServerIDByOrigin()
	}
	accessChecker := accesscontrol.New(accesscontrol.NewPluginAPIClient(p.API), p.API, mcpServerIDsByOrigin, &pluginAPI.Log)
	p.accessChecker = accessChecker

	bots := bots.New(p.API, pluginAPI, licenseChecker, &p.configuration, p.store, accessChecker, llmUpstreamHTTPClient, metricsService)

	// migrateAndRefresh runs the one-time legacy bot migration, then forces
	// a bot refresh only if the migration actually created new agents.
	migrateAndRefresh := func(context string) {
		migrated, migErr := migrateLegacyConfigBotsToUserAgents(p.API, pluginAPI, p.store, &p.configuration)
		if migErr != nil {
			pluginAPI.Log.Error("failed to migrate legacy config bots to user agents", "context", context, "error", migErr)
		}
		if !migrated {
			return
		}

		// Legacy bots that arrived after activation were not seen by the
		// activation-time structured output migration; their copies in the
		// agents table still carry the deprecated toggle, so pick it up now,
		// before any UI save can clear it. Stored without notify because this
		// may already be running inside a config update listener.
		saved, policiesMigrated, policyErr := migrateAgentStructuredOutputToServicePolicy(p.API, pluginAPI, p.store)
		if policyErr != nil {
			pluginAPI.Log.Error("failed to migrate deprecated agent structured output to service policies", "context", context, "error", policyErr)
		} else if policiesMigrated {
			if storeErr := p.configuration.StorePersistedConfigWithoutNotify(&saved); storeErr != nil {
				pluginAPI.Log.Error("failed to store config after structured output migration", "context", context, "error", storeErr)
			}
			bots.ReconcileServiceLLMs(p.configuration.GetServices())
			if pubErr := p.PublishConfigUpdate(); pubErr != nil {
				pluginAPI.Log.Error("Failed to publish config update after structured output migration", "error", pubErr.Error())
			}
		}

		bots.ForceRefreshOnNextEnsure()
		if ensureErr := bots.EnsureBots(); ensureErr != nil {
			pluginAPI.Log.Error("failed to ensure bots after legacy bot migration", "context", context, "error", ensureErr)
		} else if pubErr := p.PublishAgentUpdate(""); pubErr != nil {
			pluginAPI.Log.Error("Failed to publish agent update cluster event", "error", pubErr.Error())
		}
	}

	p.configuration.RegisterUpdateListener(func() {
		if ensureErr := bots.EnsureBots(); ensureErr != nil {
			pluginAPI.Log.Error("failed to ensure bots on configuration update", "error", ensureErr)
		}
		// Drop cached service-backed LLMs whose configuration changed. Local
		// saves and HA updates both flow through config.Container.Update, so
		// this listener covers every node.
		bots.ReconcileServiceLLMs(p.configuration.GetServices())
		migrateAndRefresh("config_update")
	})

	p.licenseChangeListeners = append(p.licenseChangeListeners, func() {
		bots.ForceRefreshOnNextEnsure()
		if ensureErr := bots.EnsureBots(); ensureErr != nil {
			pluginAPI.Log.Error("failed to ensure bots on license change", "error", ensureErr)
		}
	})

	if ensureBotsErr := bots.EnsureBots(); ensureBotsErr != nil {
		// If we fail to ensure bots, we log the error but do not return
		// as it would leave the plugin in a state where it can't be configured from the system console.
		pluginAPI.Log.Error("failed to ensure bots", "error", ensureBotsErr)
	} else if projectToolsBackfilled > 0 {
		if pubErr := p.PublishAgentUpdate(""); pubErr != nil {
			pluginAPI.Log.Error("Failed to publish agent update cluster event", "error", pubErr.Error())
		}
	}
	migrateAndRefresh("activation")

	p.migrateAgentReferences(pluginAPI, p.store, bots)

	autoreplyStore := autoreply.NewStore(dbClient)
	autoreplyService := autoreply.NewService(autoreplyStore, bots, mmClient, p)
	if loadCacheErr := autoreplyService.LoadCache(); loadCacheErr != nil {
		return fmt.Errorf("failed to load channel auto-reply settings: %w", loadCacheErr)
	}
	p.autoreplyService = autoreplyService

	prompts, promptManagerErr := llm.NewPrompts(prompts.PromptsFolder)
	if promptManagerErr != nil {
		pluginAPI.Log.Error("failed to initialize prompts", "error", promptManagerErr)
		return promptManagerErr
	}

	streamingService := streaming.NewMMPostStreamService(mmClient, i18nBundle)

	// Availability is the single source of truth for the embedding search.
	// Indexing stays available whenever search is initialized so a reindex can
	// always be started; query-time search is additionally gated on model
	// compatibility (wired below).
	searchAvailability := search.NewAvailability()
	var lastSearchInitError atomic.Value // stores string

	// Config getter for saving model info after reindexing
	configGetter := func() embeddings.EmbeddingSearchConfig {
		return p.configuration.EmbeddingSearchConfig()
	}

	// Getter for the last search initialization error
	getSearchInitError := func() string {
		val := lastSearchInitError.Load()
		if val == nil {
			return ""
		}
		return val.(string)
	}

	// Skip constructor CREATE while a deferred reindex owns the ANN index.
	embeddingsSearch, err := search.InitEmbeddingsSearch(
		dbClient.DB,
		p.configuration.EmbeddingSearchConfig(),
		licenseChecker,
		indexer.DeferredIndexRebuildActive(mmClient),
	)
	if err != nil {
		pluginAPI.Log.Warn("failed to initialize search infrastructure", "error", err)
		lastSearchInitError.Store(err.Error())
		// Continue without search functionality
	}

	// Create indexer service. IndexSearch stays available whenever search is
	// initialized, so a full reindex can run during model incompatibility.
	indexerService := indexer.New(searchAvailability.IndexSearch, configGetter, mmClient, bots, dbClient.DB, p.API)

	// Query-time search is only allowed when the configured embedding model is
	// compatible with the existing index.
	searchAvailability.SetQueryAllowedFunc(func() bool {
		cfg := p.configuration.EmbeddingSearchConfig()
		return indexerService.CheckModelCompatibility(indexer.ModelInfo{
			ProviderType:       cfg.GetProviderType(),
			Dimensions:         cfg.Dimensions,
			ModelName:          cfg.GetModelName(),
			HNSWM:              cfg.GetHNSWM(),
			VectorElementType:  cfg.GetVectorElementType(),
			IndexRetentionDays: new(cfg.GetIndexRetentionDays()),
		}).Compatible
	})

	// Mark any orphaned reindex jobs as failed (any node, staleness-based).
	// Handles wedge cases where the plugin/server crashed while a job was
	// running; works in containerized deploys where the hostname changes
	// on restart and clustered deploys where the original node may be gone.
	if orphanErr := indexerService.MarkOrphanedJobAsFailed(); orphanErr != nil {
		pluginAPI.Log.Warn("Failed to check for orphaned reindex job", "error", orphanErr)
	}

	// Store the initialized search; QuerySearch handles compatibility gating.
	searchAvailability.Set(embeddingsSearch)
	if embeddingsSearch != nil {
		lastSearchInitError.Store("") // Clear any previous error
	}

	// Reconcile leftover deferred-index state (never auto-build on activate).
	if reconcileErr := indexerService.ReconcileVectorIndexState(context.Background()); reconcileErr != nil {
		pluginAPI.Log.Warn("Failed to reconcile vector index state", "error", reconcileErr)
	}

	// Create search service. It uses QuerySearch, which returns nil when the
	// configured model and existing index are incompatible.
	searchService := search.New(
		searchAvailability.QuerySearch,
		mmClient,
		licenseChecker,
	)

	// Reinitialize embedding search on config changes and license changes.
	reinitEmbeddingSearch := func(trigger string) {
		newEmbeddingsSearch, initErr := search.InitEmbeddingsSearch(
			dbClient.DB,
			p.configuration.EmbeddingSearchConfig(),
			licenseChecker,
			indexer.DeferredIndexRebuildActive(mmClient),
		)
		if initErr != nil {
			pluginAPI.Log.Error("Failed to reinitialize embedding search", "trigger", trigger, "error", initErr)
			// Disable search on failure
			searchAvailability.Set(nil)
			lastSearchInitError.Store(initErr.Error())
			return
		}

		// Store the reinitialized search. QuerySearch blocks incompatible model
		// queries while IndexSearch allows reindexing.
		searchAvailability.Set(newEmbeddingsSearch)
		lastSearchInitError.Store("")
		pluginAPI.Log.Info("Embedding search reinitialized", "trigger", trigger)
	}
	p.configuration.RegisterUpdateListener(func() { reinitEmbeddingSearch("config_change") })
	p.licenseChangeListeners = append(p.licenseChangeListeners, func() { reinitEmbeddingSearch("license_change") })

	webSearchService := mmtools.NewWebSearchService(func() *config.Config {
		return p.configuration.Config()
	}, &pluginLogger{service: &pluginAPI.Log}, untrustedHTTPClient, licenseChecker)

	toolProvider := mmtools.NewMMToolProvider(
		mmClient,
		webSearchService,
		p.configuration.EnableHTMLArtifacts,
	)

	// Build redirect URI
	siteURL := pluginAPI.Configuration.GetConfig().ServiceSettings.SiteURL
	if siteURL == nil || *siteURL == "" {
		return fmt.Errorf("site URL not configured")
	}
	manifestID := manifest.Id
	oauthCallbackURL := fmt.Sprintf("%s/plugins/%s/oauth/callback", *siteURL, manifestID)

	// Embedded MCP is always available after PR #617, even if older configs still
	// have the legacy toggle stored as false.
	fileContentService := files.New(mmClient)
	channelArtifactsService := channelartifacts.NewService(channelartifacts.NewStore(dbClient.DB), mmClient, bots)
	channelLibrary := channelartifacts.NewLibrary(channelArtifactsService, func() channelartifacts.Limits {
		return channelartifacts.Limits{
			MaxSize:        api.ArtifactRenderLimit(mmClient.GetConfig()),
			MaxPerChannel:  p.configuration.ChannelArtifactsMaxPerChannel(),
			VersionsToKeep: p.configuration.ChannelArtifactVersionsToKeep(),
		}
	})
	mcpChannelArtifacts := api.NewMCPChannelArtifacts(channelLibrary, &p.configuration, mmClient)
	var projectsService *projects.Service
	toolProvider.SetChannelArtifactTools(&mmtools.ChannelArtifactTools{
		Library: channelLibrary,
		Enabled: p.configuration.EnableChannelArtifacts,
		Audit:   p.auditChannelArtifactTool,
		ActorFor: func(ctx context.Context, llmCtx *llm.Context) (channelartifacts.Actor, bool) {
			if llmCtx.RequestingUser != nil {
				return channelartifacts.Actor{UserID: llmCtx.RequestingUser.Id, BotUserID: llmCtx.BotUserID, SessionID: auth.SessionIDFromContext(ctx)}, true
			}
			if projectsService == nil || llmCtx.Channel == nil {
				return channelartifacts.Actor{}, false
			}
			project, liveErr := projectsService.LiveProject(bots.GetBotByID(llmCtx.BotUserID))
			if liveErr != nil || project.ChannelID != llmCtx.Channel.Id {
				return channelartifacts.Actor{}, false
			}
			return projectsService.ArtifactActor(project), true
		},
		AutoExecuteFor: func(llmCtx *llm.Context, _ string) bool {
			return projectsService != nil && projectsService.ArtifactAutoExecute(bots.GetBotByID(llmCtx.BotUserID), llmCtx)
		},
	})
	var (
		embeddedMu     sync.Mutex
		embeddedServer *EmbeddedMCPServer
	)
	// ensureEmbeddedMCPServer builds the embedded server once and reuses it.
	// The constructor reads Mattermost server config and injected services, not
	// plugin MCP config, so a plugin-config update must not force every
	// embedded session to reconnect; only a construction failure is retried.
	// The result is a nil interface, not a typed nil pointer, when the server
	// is unavailable, so callers skip embedded sessions entirely.
	ensureEmbeddedMCPServer := func() mcp.EmbeddedMCPServer {
		embeddedMu.Lock()
		defer embeddedMu.Unlock()

		if embeddedServer == nil {
			created, embeddedErr := NewEmbeddedMCPServer(pluginAPI, pluginAPI.Log, searchService, fileContentService, mcpChannelArtifacts, func() bool {
				return licenseChecker.Allows(enterprise.CapStateChangingTools)
			})
			if embeddedErr != nil {
				pluginAPI.Log.Error("Failed to create embedded MCP server", "error", embeddedErr)
				return nil
			}
			embeddedServer = created
			pluginAPI.Log.Info("Embedded MCP server created successfully")
		}
		return embeddedServer
	}

	serverConfigLookup := func(serverID string) (mcp.ServerConfig, bool) {
		for _, s := range p.configuration.MCP().Servers {
			if s.Name == serverID {
				return s, true
			}
		}
		return mcp.ServerConfig{}, false
	}
	// Remote and plugin MCP servers are available at Enterprise and above; the
	// embedded Mattermost server is connected at every level.
	remoteMCPAllowed := func() bool { return licenseChecker.Allows(enterprise.CapRemoteMCP) }
	mcpClientManager := mcp.NewClientManager(p.configuration.MCP(), pluginAPI.Log, pluginAPI, mcp.NewOAuthManager(mmClient, oauthCallbackURL, untrustedHTTPClient, serverConfigLookup), ensureEmbeddedMCPServer(), untrustedHTTPClient, mmClient, remoteMCPAllowed, accessChecker)
	mcpClientManager.SetScopedSessions(newScopedSessionMinter(p.API, &pluginAPI.Log))
	reinitMCP := func() {
		mcpClientManager.ReInit(p.configuration.MCP(), ensureEmbeddedMCPServer())
	}
	p.configuration.RegisterUpdateListener(reinitMCP)
	p.licenseChangeListeners = append(p.licenseChangeListeners, reinitMCP)

	contextBuilder := llmcontext.NewLLMContextBuilder(
		pluginAPI,
		toolProvider,
		mcpClientManager,
		&p.configuration,
	)
	contextBuilder.SetMCPDynamicToolTelemetry(metricsService)

	policyChecker := mcp.NewConfigToolPolicyChecker(p.configuration.MCP, func() bool {
		return licenseChecker.Allows(enterprise.CapToolApprovalPolicies)
	})

	// End live scoped runs as soon as their agent can no longer run scoped
	// (the setting was turned off, the bot went away, or a prerequisite
	// lapsed) or no longer lists an extra channel the run can read.
	// Every node reloads its registry and config, so this runs on each one.
	revokeLapsedScopedRuns := func() {
		mcpClientManager.RevokeScopedSessionsWhere(func(run *mcp.ScopedRun) bool {
			return contextBuilder.ScopedRunLapsed(bots.GetBotByID(run.BotUserID()), run)
		})
	}
	bots.AddRegistryListener(revokeLapsedScopedRuns)
	p.configuration.RegisterUpdateListener(revokeLapsedScopedRuns)
	p.licenseChangeListeners = append(p.licenseChangeListeners, revokeLapsedScopedRuns)

	conversationsService := conversations.New(
		prompts,
		mmClient,
		streamingService,
		contextBuilder,
		bots,
		dbClient,
		licenseChecker,
		i18nBundle,
		&p.configuration,
		policyChecker,
	)

	convService := conversation.NewService(p.store, prompts, mmClient, bots)
	convService.SetPostBatchGetter(dbClient)
	conversationsService.SetConversationService(convService)
	conversationsService.SetAutoReplySettings(autoreplyService)

	meetingsService := meetings.NewService(
		pluginAPI,
		mmClient,
		streamingService,
		prompts,
		bots,
		i18nBundle,
		metricsService,
		contextBuilder,
		convService,
		licenseChecker,
	)
	conversationsService.SetMeetingSummaryRegenerator(meetingsService)

	streamingService.SetTurnStore(p.store)

	// wait_for_async_work wakes ride on the cluster JobOnce scheduler: jobs
	// persist in KV, survive restarts, and fire exactly once cluster-wide.
	wakeJobs := cluster.GetJobOnceScheduler(p.API)
	if wakeErr := wakeJobs.SetCallback(conversationsService.HandleWakeJob); wakeErr != nil {
		pluginAPI.Log.Error("Failed to set wait_for_async_work wake callback", "error", wakeErr)
	} else {
		// The scheduler is a process-wide singleton: on OnActivate re-runs
		// Start errors with "already been started" while the refreshed
		// callback above keeps working, so a Start error must not disable
		// scheduling. ScheduleOnce self-guards if Start genuinely failed.
		if wakeErr := wakeJobs.Start(); wakeErr != nil {
			pluginAPI.Log.Warn("wait_for_async_work wake scheduler did not (re)start", "error", wakeErr)
		}
		conversationsService.SetWakeScheduler(wakeJobs, p.API)
		toolProvider.SetScheduleWake(conversationsService.ScheduleWake)
	}

	// Initialize embedded MCP server handlers for plugin endpoints
	var mcpHandlers *mcpserver.PluginMCPHandlers
	// Create logger adapter to route MCP handler logs through plugin logging
	mcpHandlerLogger := NewPluginAPILoggerAdapter(pluginAPI.Log)
	internalServerURL := deriveInternalServerURL(pluginAPI, *siteURL)
	pluginServers := licensedPluginServers{registry: mcpClientManager, allowed: remoteMCPAllowed}
	handlers, err := mcpserver.NewPluginMCPHandlers(*siteURL, internalServerURL, mcpHandlerLogger, pluginServers, mmClient, searchService, fileContentService, mcpChannelArtifacts, func() bool {
		return licenseChecker.Allows(enterprise.CapStateChangingTools)
	}, accessChecker, func() string {
		return p.configuration.MCP().EmbeddedServer.ID
	})
	if err != nil {
		pluginAPI.Log.Error("Failed to create MCP handlers", "error", err)
	} else {
		mcpHandlers = handlers
		pluginAPI.Log.Info("Embedded MCP server handlers initialized successfully")
		p.licenseChangeListeners = append(p.licenseChangeListeners, handlers.RequestRebuild)
	}

	customPromptsStore := customprompts.NewStore(dbClient)
	contextBuilder.SetSkillProvider(skills.NewProvider(customPromptsStore, prompts, func() bool {
		return licenseChecker.Allows(enterprise.CapSharedPrompts)
	}))

	apiService := api.New(
		bots,
		conversationsService,
		meetingsService,
		indexerService,
		searchService,
		pluginAPI,
		metricsService,
		contextBuilder,
		&p.configuration,
		prompts,
		mmClient,
		dbClient,
		licenseChecker,
		streamingService,
		i18nBundle,
		mcpClientManager,
		mcpHandlers,
		llmUpstreamHTTPClient,
		p.store,
		p.store,
		&p.configuration,
		p,
		p,
		p,
		p,
		p.store,
		getSearchInitError,
		customPromptsStore,
		autoreplyService,
		accessChecker,
	)

	apiService.SetConversationService(convService)
	apiService.SetChannelArtifacts(channelLibrary)

	agentSetupService := agentsetup.New(agentsetup.Deps{
		Configs: apiService.AgentConfigService(),
		Threads: conversationsService,
		Bots:    bots,
		Store:   p.store,
		Config:  &p.configuration,
		License: licenseChecker,
		Prompts: prompts,
		I18n:    i18nBundle,
		Audit:   &pluginAPI.Audit,
	})
	conversationsService.RegisterOperation(llm.OperationAgentSetup, agentSetupService)
	apiService.SetAgentSetup(agentSetupService)

	projectsService = projects.New(projects.Deps{
		Store:     p.store,
		Platform:  projectPlatform{api: p.API, client: pluginAPI},
		Bots:      bots,
		Threads:   conversationsService,
		Config:    &p.configuration,
		AutoReply: projectAutoReply{service: autoreplyService},
		WrapUps:   projectWrapUps{client: pluginAPI, projects: func() *projects.Service { return projectsService }},
		Artifacts: projectArtifacts{library: channelLibrary},
		Playbooks: projectPlaybooks{api: p.API},
		License:   licenseChecker,
		SetupSystemPrompt: func(llmCtx *llm.Context) (string, error) {
			return prompts.Format(projectSetupSystemPrompt, llmCtx)
		},
		SiteURL: func() string {
			if siteURL := pluginAPI.Configuration.GetConfig().ServiceSettings.SiteURL; siteURL != nil {
				return *siteURL
			}
			return ""
		},
		I18n: i18nBundle,
	})
	contextBuilder.SetProjectRuntime(projectsService)
	conversationsService.SetProjectGate(projectsService)
	for _, operation := range []string{llm.OperationProjectSetup, llm.OperationProjectCheckin, llm.OperationProjectRun} {
		conversationsService.RegisterOperation(operation, projectsService)
	}
	convService.SetSystemPromptSuffix(func(conv *store.Conversation) string {
		if conv == nil {
			return ""
		}
		return conversationsService.ProjectSystemPromptSuffix(context.Background(), conv.BotID, conv.Operation)
	})
	toolProvider.AddToolSource(projectsService.ToolsForRequest)
	agentSetupService.RegisterExtension(projectsService)
	apiService.AgentConfigService().SetAuthorizer(projectsService.Authorizer(apiService.AgentConfigService().Authorizer()))
	apiService.SetProjects(projectsService)
	p.projects = projectsService
	projectsService.StartCheckinTicker()

	p.dictationService = p.newDictationService(pluginAPI, licenseChecker, accessChecker, mmClient)
	apiService.SetDictationService(p.dictationService)

	// Apply OpenTelemetry config now and re-apply on every config change so
	// admins don't need to restart the plugin to switch modes.
	p.applyTelemetryConfig()
	p.configuration.RegisterUpdateListener(p.applyTelemetryConfig)

	// Keep only what we need
	p.apiService = apiService
	p.agentSetup = agentSetupService
	p.bots = bots
	p.indexerService = indexerService
	p.conversationsService = conversationsService
	p.channelArtifacts = channelArtifactsService
	if removed, sweepErr := channelArtifactsService.SweepDeletedChannels(); sweepErr != nil {
		pluginAPI.Log.Error("Failed to sweep channel artifact rows of deleted channels", "error", sweepErr)
	} else if removed > 0 {
		pluginAPI.Log.Info("Removed channel artifact rows of deleted channels", "artifacts", removed)
	}
	p.mcpClientManager = mcpClientManager
	p.mcpHandlers = mcpHandlers
	p.streamingService = streamingService
	p.streamService = streamingService

	p.startStreamRecovery()

	var rebuilder externalMCPRebuilder
	if mcpHandlers != nil {
		rebuilder = mcpHandlers
	}
	p.mcpLifecycle = newPluginMCPLifecycle(mcpClientManager, rebuilder, &pluginAPI.Log)
	p.licenseChangeListeners = append(p.licenseChangeListeners, p.mcpLifecycle.reconcileKnown)
	p.mcpLifecycle.reconcileKnown()
	p.mcpLifecycle.watchStoppedPlugins(stoppedPluginCheckInterval)

	return nil
}

func (p *Plugin) OnDeactivate() error {
	if p.projects != nil {
		p.projects.StopCheckinTicker()
	}
	// Must run before bifrost/MCP shutdown so in-flight streams can finalize.
	p.stopStreamsForShutdown()

	// Flush pending telemetry spans
	p.telemetryMu.Lock()
	if p.telemetryShutdown != nil {
		if err := p.telemetryShutdown(context.Background()); err != nil {
			p.pluginAPI.Log.Error("Failed to shutdown OpenTelemetry", "error", err)
		}
		p.telemetryShutdown = nil
	}
	p.telemetryMu.Unlock()

	// Release Bifrost worker pools held by service-backed LLMs. OnActivate can
	// fail before bots is assigned, so guard against a nil registry.
	if p.bots != nil {
		p.bots.ShutdownServiceLLMs()
	}
	if p.dictationService != nil {
		p.dictationService.Shutdown()
	}

	p.mcpLifecycle.close()
	if p.mcpHandlers != nil {
		p.mcpHandlers.Close()
	}
	p.mcpClientManager.Close()

	return nil
}

// telemetryOTLPSettings is the OTLP part of the config that, when changed,
// requires re-initializing the TracerProvider.
type telemetryOTLPSettings struct {
	endpoint string
	tls      bool
	headers  string
}

// applyAgentVersionRetention applies the configured number of agent versions
// to keep and deletes the versions beyond it. Config updates reach every
// node, and the delete is idempotent, so each node may run it.
func (p *Plugin) applyAgentVersionRetention() {
	p.store.SetAgentVersionsToKeep(p.configuration.Config().AgentVersionsToKeep)
	pruned, err := p.store.PruneAgentVersions()
	if err != nil {
		p.pluginAPI.Log.Error("Failed to delete agent versions beyond the retention limit", "error", err.Error())
		return
	}
	if pruned > 0 {
		p.pluginAPI.Log.Info("Deleted agent versions beyond the retention limit", "count", pruned)
	}
}

// applyTelemetryConfig (re)initializes the global OpenTelemetry TracerProvider
// from the current plugin configuration. It is safe to call repeatedly: when
// the mode and endpoint match what's already running, it is a no-op. When the
// settings change it shuts the previous provider down and installs a new one.
func (p *Plugin) applyTelemetryConfig() {
	cfg := p.configuration.Config()
	mode := telemetry.OutputMode(cfg.TelemetryOutput)
	if mode == "" {
		mode = telemetry.OutputModeOff
	}
	otlp := telemetryOTLPSettings{
		endpoint: cfg.OpenTelemetryEndpoint,
		tls:      cfg.OpenTelemetryTLS,
		headers:  cfg.OpenTelemetryHeaders,
	}

	p.telemetryMu.Lock()
	defer p.telemetryMu.Unlock()

	if mode == p.telemetryMode && otlp == p.telemetryOTLP {
		return
	}

	// Headers only matter for OTLP; a malformed value must not block
	// switching to another mode.
	var headers map[string]string
	if mode == telemetry.OutputModeOTLP {
		var parseErr error
		headers, parseErr = telemetry.ParseHeaders(otlp.headers)
		if parseErr != nil {
			// The error names the bad pair's position only, never its value.
			p.pluginAPI.Log.Error("Failed to initialize OpenTelemetry: invalid OTLP headers", "error", parseErr)
			return
		}
	}

	if p.telemetryShutdown != nil {
		if err := p.telemetryShutdown(context.Background()); err != nil {
			p.pluginAPI.Log.Error("Failed to shutdown previous OpenTelemetry provider", "error", err)
		}
		p.telemetryShutdown = nil
	}

	shutdown, err := telemetry.Init(context.Background(), telemetry.Options{
		ServiceName:    "mattermost-ai-agents",
		ServiceVersion: manifest.Version,
		Mode:           mode,
		OTLP: telemetry.OTLPOptions{
			Endpoint: otlp.endpoint,
			TLS:      otlp.tls,
			Headers:  headers,
		},
		Log: &p.pluginAPI.Log,
	})
	if err != nil {
		p.pluginAPI.Log.Error("Failed to initialize OpenTelemetry", "error", err, "mode", string(mode))
		// Leave previous mode tracked so the next change still triggers a re-init.
		return
	}
	p.telemetryShutdown = shutdown
	p.telemetryMode = mode
	p.telemetryOTLP = otlp
	if mode == telemetry.OutputModeOff {
		p.pluginAPI.Log.Info("OpenTelemetry tracing disabled")
	} else {
		p.pluginAPI.Log.Info("OpenTelemetry tracing initialized", "mode", string(mode))
	}
}

// OnLicenseChanged re-applies license-dependent runtime state. Request-time
// gates read the license on every call; this covers state built ahead of time.
func (p *Plugin) OnLicenseChanged(_, _ *model.License) {
	for _, listener := range p.licenseChangeListeners {
		listener()
	}
}

func (p *Plugin) MessageHasBeenPosted(c *plugin.Context, post *model.Post) {
	p.conversationsService.MessageHasBeenPosted(c, post)

	// Index the new message in the vector database
	if p.indexerService != nil {
		// Get channel to retrieve team ID
		channel, appErr := p.API.GetChannel(post.ChannelId)
		if appErr != nil {
			p.pluginAPI.Log.Error("Failed to get channel for post indexing", "error", appErr)
		} else {
			if err := p.indexerService.IndexPost(context.Background(), post, channel); err != nil {
				p.pluginAPI.Log.Error("Failed to index post in vector database", "error", err)
			}
		}
	}
}

func (p *Plugin) MessageHasBeenUpdated(c *plugin.Context, newPost, oldPost *model.Post) {
	if p.indexerService != nil {
		channel, appErr := p.API.GetChannel(newPost.ChannelId)
		if appErr != nil {
			p.pluginAPI.Log.Error("Failed to get channel for post indexing", "error", appErr)
		} else {
			if err := p.indexerService.IndexPost(context.Background(), newPost, channel); err != nil {
				p.pluginAPI.Log.Error("Failed to index updated post in vector database", "error", err)
			}
		}
	}
}

func (p *Plugin) MessageHasBeenDeleted(c *plugin.Context, post *model.Post) {
	if post == nil {
		return
	}
	if p.indexerService != nil {
		if err := p.indexerService.DeletePost(context.Background(), post.Id); err != nil {
			p.pluginAPI.Log.Error("Failed to delete post from vector database", "error", err)
		}
	}
	// Conversations of a deleted root post are left as they are: DeleteAt on
	// LLM_Conversations means "archived by its owner", and every read, restore
	// and list path hides a conversation whose root post is deleted
	// (conversation.CheckRootPost). Keeping the rows mirrors Mattermost's own
	// soft delete of posts, which keeps their content for compliance export
	// and data retention to remove.
}

func (p *Plugin) RunDataRetention(nowTime, batchSize int64) (int64, error) {
	var count int64
	if p.indexerService != nil {
		n, err := p.indexerService.RunDataRetention(context.Background(), nowTime, batchSize)
		if err != nil {
			p.pluginAPI.Log.Error("Failed to run data retention for embeddings", "error", err)
			return 0, err
		}
		count = n
		if count > 0 {
			p.pluginAPI.Log.Info("Data retention cleaned up orphaned embeddings", "deleted", count)
		}
	}

	if p.channelArtifacts != nil {
		removed, err := p.channelArtifacts.SweepDeletedChannels()
		if err != nil {
			p.pluginAPI.Log.Error("Failed to sweep channel artifact rows of deleted channels", "error", err)
			return count + removed, err
		}
		if removed > 0 {
			p.pluginAPI.Log.Info("Data retention removed channel artifact rows of deleted channels", "artifacts", removed)
			count += removed
		}
	}

	return count, nil
}

// auditChannelArtifactTool records a library change the agent made for a user.
func (p *Plugin) auditChannelArtifactTool(event, status, userID, channelID, artifactID string) {
	rec := plugin.MakeAuditRecord(event, status)
	rec.Actor.UserId = userID
	audit.AddParam(rec, audit.KeyChannelID, channelID)
	audit.AddParam(rec, audit.KeyChannelArtifactID, artifactID)
	p.API.LogAuditRec(rec)
}

func (p *Plugin) ServeHTTP(c *plugin.Context, w http.ResponseWriter, r *http.Request) {
	p.apiService.ServeHTTP(c, w, r)
}

func (p *Plugin) ServeMetrics(c *plugin.Context, w http.ResponseWriter, r *http.Request) {
	p.apiService.ServeMetrics(c, w, r)
}

// EmailNotificationWillBeSent blocks redundant AI agent email notifications.
func (p *Plugin) EmailNotificationWillBeSent(emailNotification *model.EmailNotification) (*model.EmailNotificationContent, string) {
	if p.shouldBlockAgentNotification(emailNotification.SenderId, emailNotification.RootId, "", emailNotification.IsDirectMessage) {
		return nil, "notification blocked: AI agent response to user-initiated action"
	}
	return &emailNotification.EmailNotificationContent, ""
}

// NotificationWillBePushed blocks redundant AI agent push notifications.
func (p *Plugin) NotificationWillBePushed(pushNotification *model.PushNotification, userID string) (*model.PushNotification, string) {
	if pushNotification.PostId == "" {
		return pushNotification, ""
	}

	isDM := pushNotification.ChannelType == model.ChannelTypeDirect
	if p.shouldBlockAgentNotification(pushNotification.SenderId, pushNotification.RootId, pushNotification.PostType, isDM) {
		return nil, "notification blocked: AI agent response to user-initiated action"
	}
	return pushNotification, ""
}

// shouldBlockAgentNotification reports whether an AI agent notification is redundant.
func (p *Plugin) shouldBlockAgentNotification(senderID, rootID, postType string, isDM bool) bool {
	if p.bots == nil {
		return false
	}

	bot := p.bots.GetBotByID(senderID)
	if bot == nil {
		return false
	}

	if rootID != "" {
		return true
	}

	if postType == "custom_llmbot" {
		return true
	}

	if isDM {
		return true
	}

	return false
}

// licensedPluginServers exposes plugin-registered MCP servers on the external
// MCP endpoint only where remote and plugin MCP servers are available
// (Enterprise and above).
type licensedPluginServers struct {
	registry mcpserver.PluginServerRegistry
	allowed  func() bool
}

func (l licensedPluginServers) ListPluginServers() []mcp.PluginServerConfig {
	if l.allowed == nil || !l.allowed() {
		return nil
	}
	return l.registry.ListPluginServers()
}
