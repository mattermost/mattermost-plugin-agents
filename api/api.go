// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime/debug"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/agentconfig"
	"github.com/mattermost/mattermost-plugin-agents/v2/autoreply"
	"github.com/mattermost/mattermost-plugin-agents/v2/bifrost"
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
	"github.com/mattermost/mattermost-plugin-agents/v2/search"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

const (
	ContextPostKey    = "post"
	ContextChannelKey = "channel"
	ContextBotKey     = "bot"
)

type Config interface {
	GetDefaultBotUserID() string
	// GetDefaultBotName is the legacy username reference, used only when no
	// default bot user ID is set.
	GetDefaultBotName() string
	MCP() mcp.Config
	AllowUnsafeLinks() bool
	LinkPolicy() config.LinkPolicy
	EnableHTMLArtifacts() bool
	EnableChannelArtifacts() bool
	ChannelArtifactsMaxPerChannel() int
	ChannelArtifactVersionsToKeep() int
	EmbeddingSearchConfig() embeddings.EmbeddingSearchConfig
	EnableChannelMentionToolCalling() bool
	EnableAmbientAutoReply() bool

	// GetServices returns a snapshot of the stored service configurations, in
	// configuration order. The bridge service endpoints operate on this
	// snapshot directly rather than going through an agent.
	GetServices() []llm.ServiceConfig

	// SettingsAccess returns the users delegated access to the plugin
	// configuration besides system admins.
	SettingsAccess() config.SettingsAccess
}

type MCPClientManager interface {
	GetOAuthManager() *mcp.OAuthManager
	GetToolsCache() *mcp.ToolsCache
	GetHTTPClient() *http.Client
	ProcessOAuthCallback(ctx context.Context, loggedInUserID, state, code, iss string) (*mcp.OAuthSession, error)
	DisconnectUserOAuth(ctx context.Context, userID, serverName string) error
	MarkOAuthNeeded(userID, serverName, authURL string) error
	GetEmbeddedServer() mcp.EmbeddedMCPServer
	EnsureMCPSessionID(userID string) (sessionID string, created bool, err error)
	GetCatalogAccess(ctx context.Context, req mcp.CatalogRequest) mcp.CatalogAccess
	RefreshCatalogAccess(ctx context.Context, req mcp.CatalogRequest) (mcp.CatalogAccess, error)
	GetConfig() mcp.Config

	RegisterPluginServer(cfg mcp.PluginServerConfig)
	UpdatePluginServerAdminFields(pluginID string, enabled bool, toolConfigs []mcp.ToolConfig) (mcp.PluginServerConfig, bool)
	UnregisterPluginServer(pluginID string)
	ListPluginServers() []mcp.PluginServerConfig
	GetPluginServer(pluginID string) (mcp.PluginServerConfig, bool)

	DiscoverPluginServerTools(ctx context.Context, userID string, cfg mcp.PluginServerConfig) ([]mcp.ToolInfo, error)
}

// ConfigStore provides read/write access to the plugin configuration in the database.
type ConfigStore interface {
	GetConfig() (*config.Config, error)
	SaveConfig(cfg config.Config) error
	// UpdateConfig atomically reads the active config, applies transform, and
	// persists the result under the config advisory lock. A transform error
	// aborts the update and is returned as-is.
	UpdateConfig(transform func(prev *config.Config) (config.Config, error)) (config.Config, error)
	// UpdateConfigWithOutcome is UpdateConfig returning the persisted config
	// and any DB-backed agent IDs atomically remapped inside the transaction.
	UpdateConfigWithOutcome(transform func(prev *config.Config) (config.Config, error)) (store.ConfigUpdateOutcome, error)
}

// AgentStore provides CRUD access to user-created agents in the database.
type AgentStore interface {
	// CreateAgent and UpdateAgent record every write as a new agent version.
	CreateAgent(cfg *llm.BotConfig, meta store.AgentVersionMeta) error
	GetAgent(id string) (*llm.BotConfig, error)
	ListAgents() ([]*llm.BotConfig, error)
	ListAgentsByCreator(creatorID string) ([]*llm.BotConfig, error)
	CountActiveAgents() (int, error)
	UpdateAgent(cfg *llm.BotConfig, meta store.AgentVersionMeta) error
	// UpdateAgentIfUnchanged writes only while the agent's UpdateAt is still
	// expectedUpdateAt, and returns store.ErrAgentChanged otherwise.
	UpdateAgentIfUnchanged(cfg *llm.BotConfig, expectedUpdateAt int64, meta store.AgentVersionMeta) error
	DeleteAgent(id string) error

	// ListAgentVersions returns up to limit versions older than before (no
	// upper bound when before is 0), newest first.
	ListAgentVersions(agentID string, before, limit int) (store.AgentVersionPage, error)
	// GetAgentVersion returns nil, nil when the version does not exist.
	GetAgentVersion(agentID string, version int) (*store.AgentVersionDetail, error)
	// DeleteAgentVersions deletes the given versions; it returns
	// store.ErrCurrentAgentVersion, deleting nothing, when they include the current one.
	DeleteAgentVersions(agentID string, versions []int) (int64, error)
	// DeletePreviousAgentVersions deletes every version but the current one.
	DeletePreviousAgentVersions(agentID string) (int64, error)
}

// ConfigUpdater updates the in-memory plugin configuration.
type ConfigUpdater interface {
	Update(cfg *config.Config)
}

// ClusterNotifier broadcasts config update events to other cluster nodes.
type ClusterNotifier interface {
	PublishConfigUpdate() error
}

// ConversationStore provides read/write access to conversation and turn data.
type ConversationStore interface {
	GetConversation(id string) (*store.Conversation, error)
	GetTurnsForConversation(conversationID string) ([]store.Turn, error)
	GetTurnByPostID(postID string) (*store.Turn, error)
	UpdateTurnContent(id string, content json.RawMessage) error
	GetConversationIncludingArchived(id string) (*store.Conversation, error)
	GetBotDMConversationSummariesForUser(userID string, limit, offset int) ([]store.ConversationSummary, error)
	GetBotDMBotIDsForUser(userID string) ([]string, error)
	RenameConversation(id, title string) (bool, error)
	ArchiveConversation(id string, archivedAt int64) error
}

// ChannelAutoReplyStore provides read/write access to per-channel auto-reply settings.
// Implemented by *autoreply.Service (Phase 1). Get reads the database so API reads are
// read-your-writes across cluster nodes; Set/Delete validate, persist, and handle
// cluster cache invalidation internally.
type ChannelAutoReplyStore interface {
	Get(channelID string) (*autoreply.Setting, error)
	Set(setting autoreply.Setting) (*autoreply.Setting, error)
	Delete(channelID string) error
}

// ClusterAgentNotifier broadcasts agent update events to other cluster nodes.
// agentID names a renamed agent that peers refresh individually first; it is
// empty when no single agent needs that.
type ClusterAgentNotifier interface {
	PublishAgentUpdate(agentID string) error
}

// MCPOAuthClusterNotifier broadcasts MCP OAuth updates to other cluster nodes.
type MCPOAuthClusterNotifier interface {
	PublishMCPOAuthUpdate(userID string) error
}

// StreamStopClusterNotifier broadcasts a stop-streaming request to peer nodes
// so HA deployments without sticky sessions can cancel an in-flight LLM
// stream no matter which node handles the /stop request.
type StreamStopClusterNotifier interface {
	PublishStreamStop(postID string) error
}

// API represents the HTTP API functionality for the plugin
type API struct {
	bots                  *bots.MMBots
	conversationsService  *conversations.Conversations
	meetingsService       *meetings.Service
	indexerService        *indexer.Indexer
	searchService         *search.Search
	fileService           *files.Service
	pluginAPI             *pluginapi.Client
	metricsService        metrics.Metrics
	metricsHandler        http.Handler
	contextBuilder        *llmcontext.Builder
	prompts               *llm.Prompts
	config                Config
	mmClient              mmapi.Client
	dbClient              *mmapi.DBClient
	licenseChecker        *enterprise.LicenseChecker
	streamingService      streaming.Service
	i18nBundle            *i18n.Bundle
	mcpClientManager      MCPClientManager
	mcpHandlers           *mcpserver.PluginMCPHandlers
	llmUpstreamHTTPClient *http.Client
	configStore           ConfigStore
	agentStore            AgentStore
	configUpdater         ConfigUpdater
	clusterNotifier       ClusterNotifier
	clusterAgentNotifier  ClusterAgentNotifier
	mcpOAuthNotifier      MCPOAuthClusterNotifier
	streamStopNotifier    StreamStopClusterNotifier
	conversationStore     ConversationStore
	convService           *conversation.Service
	getSearchInitError    func() string
	customPromptsStore    *customprompts.Store
	autoReplyStore        ChannelAutoReplyStore
	accessChecker         *accesscontrol.Checker
	mcpRequestLimiter     *mcpRequestLimiter
	channelLibrary        channelartifacts.Manager
	agentConfig           *agentconfig.Service
	agentSetup            AgentSetup
	projects              Projects
	dictationService      *dictation.Service

	// artifactSecretCache caches the HTML artifact bridge secret after
	// its first load from the KV store.
	artifactSecretMu    sync.Mutex
	artifactSecretCache []byte

	// auditEvents maps gin handler names to audit event names for routes
	// that emit server audit records. Built once in New; read-only after.
	auditEvents map[string]string

	// externalRebuilderForTest must be nil in production; SetExternalRebuilderForTest
	// is the only supported entry point for tests.
	externalRebuilderForTest externalServerRebuilder
}

// SetExternalRebuilderForTest installs a test-only externalServerRebuilder.
func (a *API) SetExternalRebuilderForTest(rb externalServerRebuilder) {
	a.externalRebuilderForTest = rb
}

// New creates a new API instance
func New(
	bots *bots.MMBots,
	conversationsService *conversations.Conversations,
	meetingsService *meetings.Service,
	indexerService *indexer.Indexer,
	searchService *search.Search,
	pluginAPI *pluginapi.Client,
	metricsService metrics.Metrics,
	llmContextBuilder *llmcontext.Builder,
	config Config,
	prompts *llm.Prompts,
	mmClient mmapi.Client,
	dbClient *mmapi.DBClient,
	licenseChecker *enterprise.LicenseChecker,
	streamingService streaming.Service,
	i18nBundle *i18n.Bundle,
	mcpClientManager MCPClientManager,
	mcpHandlers *mcpserver.PluginMCPHandlers,
	llmUpstreamHTTPClient *http.Client,
	configStore ConfigStore,
	agentStore AgentStore,
	configUpdater ConfigUpdater,
	clusterNotifier ClusterNotifier,
	clusterAgentNotifier ClusterAgentNotifier,
	mcpOAuthNotifier MCPOAuthClusterNotifier,
	streamStopNotifier StreamStopClusterNotifier,
	conversationStore ConversationStore,
	getSearchInitError func() string,
	customPromptsStore *customprompts.Store,
	autoReplyStore ChannelAutoReplyStore,
	accessChecker *accesscontrol.Checker,
) *API {
	// A nil checker would silently disable authorization gates (e.g. MCP listing).
	if accessChecker == nil {
		panic("api: New requires a non-nil access checker")
	}
	a := &API{
		mcpRequestLimiter:     newMCPRequestLimiter(),
		bots:                  bots,
		conversationsService:  conversationsService,
		meetingsService:       meetingsService,
		indexerService:        indexerService,
		searchService:         searchService,
		fileService:           files.New(mmClient),
		pluginAPI:             pluginAPI,
		metricsService:        metricsService,
		metricsHandler:        metrics.NewMetricsHandler(metricsService),
		contextBuilder:        llmContextBuilder,
		prompts:               prompts,
		config:                config,
		mmClient:              mmClient,
		dbClient:              dbClient,
		licenseChecker:        licenseChecker,
		streamingService:      streamingService,
		i18nBundle:            i18nBundle,
		mcpClientManager:      mcpClientManager,
		mcpHandlers:           mcpHandlers,
		llmUpstreamHTTPClient: llmUpstreamHTTPClient,
		configStore:           configStore,
		agentStore:            agentStore,
		configUpdater:         configUpdater,
		clusterNotifier:       clusterNotifier,
		clusterAgentNotifier:  clusterAgentNotifier,
		mcpOAuthNotifier:      mcpOAuthNotifier,
		streamStopNotifier:    streamStopNotifier,
		conversationStore:     conversationStore,
		getSearchInitError:    getSearchInitError,
		customPromptsStore:    customPromptsStore,
		autoReplyStore:        autoReplyStore,
		accessChecker:         accessChecker,
	}
	a.agentConfig = newAgentConfigService(a)
	a.auditEvents = buildAuditEventRegistry(a)
	return a
}

// SetConversationService sets the conversation entity service for channel analysis.
func (a *API) SetConversationService(svc *conversation.Service) {
	a.convService = svc
}

// clientContextKey holds the server's request context, which ends when the
// client goes away, under the uncancelled context handlers run with.
type clientContextKey struct{}

// clientGone reports whether the client of c's request disconnected.
func clientGone(c *gin.Context) bool {
	ctx, ok := c.Request.Context().Value(clientContextKey{}).(context.Context)
	return ok && ctx.Err() != nil
}

// ServeHTTP handles HTTP requests to the plugin
func (a *API) ServeHTTP(c *plugin.Context, w http.ResponseWriter, r *http.Request) {
	// Servers with context-aware plugin HTTP cancel the request context when
	// the request ends, but handlers hand LLM streams and tool loops that
	// outlive the request to goroutines on this context.
	serverCtx := r.Context()
	r = r.WithContext(context.WithValue(context.WithoutCancel(serverCtx), clientContextKey{}, serverCtx))
	if c != nil {
		r = r.WithContext(auth.WithSessionID(r.Context(), c.SessionId))
	}

	router := a.newRouter(serverCtx, c)
	router.ServeHTTP(w, r)
}

func (a *API) newRouter(serverCtx context.Context, c *plugin.Context) *gin.Engine {
	// Use gin.New() instead of gin.Default(): gin.Recovery dumps full request
	// headers (including cookies) in debug mode, and gin.Logger writes raw
	// query strings and client IPs to stdout (plugin_stdout at INFO) while
	// a.ginlogger, metricsMiddleware, otelgin, and auditMiddleware cover
	// plugin-side observability.
	router := gin.New()
	router.Use(a.recovery(serverCtx))
	router.Use(httpTracingMiddleware())
	router.Use(a.ginlogger)
	router.Use(a.metricsMiddleware)
	router.Use(a.auditMiddleware(c))

	// LLM Bridge API v1 routes - inter-plugin only
	llmBridgeRoute := router.Group("/bridge/v1")
	llmBridgeRoute.Use(a.interPluginAuthorizationRequired)

	// Discovery endpoints
	llmBridgeRoute.GET("/agents", a.validateUserIDQuery, a.handleGetAgents)
	llmBridgeRoute.GET("/agents/:agent/tools", a.validateAgentParam, a.validateUserIDQuery, a.handleGetAgentTools)
	llmBridgeRoute.GET("/services", a.validateUserIDQuery, a.handleGetServices)

	// Completion endpoints
	completionRoute := llmBridgeRoute.Group("/completion")
	completionRoute.POST("/agent/:agent", a.validateAgentParam, a.handleAgentCompletionStreaming)
	completionRoute.POST("/agent/:agent/nostream", a.validateAgentParam, a.handleAgentCompletionNoStream)
	completionRoute.POST("/service/:service", a.handleServiceCompletionStreaming)
	completionRoute.POST("/service/:service/nostream", a.handleServiceCompletionNoStream)

	llmBridgeRoute.POST("/mcp/register", a.handleMCPRegister)
	llmBridgeRoute.POST("/mcp/unregister", a.handleMCPUnregister)

	// MCP server endpoints - grouped under /mcp-server/
	if a.mcpHandlers != nil && a.config.MCP().EnablePluginServer {
		mcpServerGroup := router.Group("/mcp-server")

		// Store plugin.Context in gin.Context for MCP endpoints
		mcpServerGroup.Use(func(gc *gin.Context) {
			gc.Set(pluginContextGinKey, c)
			gc.Next()
		})

		// MCP requests do their work within the request, and a client that
		// disconnects from a long-lived stream must release its slot.
		mcpServerGroup.Use(func(gc *gin.Context) {
			ctx, cancel := context.WithCancelCause(gc.Request.Context())
			stop := context.AfterFunc(serverCtx, func() { cancel(context.Cause(serverCtx)) })
			defer func() {
				stop()
				cancel(nil)
			}()
			gc.Request = gc.Request.WithContext(ctx)
			gc.Next()
		})

		mcpServerGroup.GET("/.well-known/oauth-protected-resource", func(gc *gin.Context) {
			a.mcpHandlers.OAuthMetadataHandler(gc.Writer, gc.Request)
		})

		// MCP endpoint with authentication
		mcpServerGroup.Use(a.mcpAuthMiddleware)
		mcpServerGroup.Any("/mcp", func(gc *gin.Context) {
			a.delegateToMCPHandler(gc, a.mcpHandlers.MCPHandler)
		})
	}

	router.Use(a.MattermostAuthorizationRequired)

	router.GET("/conversations/:conversationid", a.handleGetConversation)
	router.GET("/conversations/:conversationid/context", a.handleGetConversationContext)
	router.PUT("/conversations/:conversationid/title", a.handleRenameConversation)
	router.POST("/conversations/:conversationid/archive", a.handleArchiveConversation)

	router.GET("/oauth/callback", a.handleOAuthCallback)
	router.GET("/ai_threads", a.handleGetAIThreads)
	router.GET("/ai_bots", a.handleGetAIBots)
	router.GET("/artifacts/:fileid", a.handleGetArtifact)
	router.GET("/artifacts/:fileid/token", a.handleGetArtifactToken)
	router.GET("/channel-artifacts", a.handleListChannelArtifacts)
	router.POST("/channel-artifacts", a.handleCreateChannelArtifact)
	// MCP callbacks must be registered before /channel-artifacts/:id so "mcp" is not captured as an id.
	router.POST("/channel-artifacts/mcp/list", a.handleMCPListChannelArtifacts)
	router.POST("/channel-artifacts/mcp/get", a.handleMCPGetChannelArtifact)
	router.PATCH("/channel-artifacts/:id", a.handlePatchChannelArtifact)
	router.POST("/channel-artifacts/:id/rollback", a.handleRollbackChannelArtifact)
	router.DELETE("/channel-artifacts/:id", a.handleDeleteChannelArtifact)
	router.DELETE("/channel-artifacts/:id/versions/:version", a.handleDeleteChannelArtifactVersion)
	router.GET("/channel-artifacts/:id", a.handleGetChannelArtifact)
	router.GET("/channel-artifacts/:id/info", a.handleGetChannelArtifactInfo)
	router.GET("/channel-artifacts/:id/versions", a.handleListChannelArtifactVersions)
	router.GET("/channel-artifacts/:id/token", a.handleGetChannelArtifactToken)
	router.GET("/channel-artifacts/:id/content", a.handleGetChannelArtifactContent)
	router.GET("/channel-artifacts/:id/download", a.handleDownloadChannelArtifact)
	router.GET("/mcp/tools", a.handleGetUserMCPTools)
	router.POST("/mcp/tools/refresh", a.handleRefreshUserMCPTools)
	router.GET("/mcp/oauth/:serverName/start", a.handleOAuthStart)
	router.GET("/mcp/user-preferences", a.handleGetUserPreferences)
	router.PUT("/mcp/user-preferences", a.handlePutUserPreferences)
	router.DELETE("/mcp/oauth/:serverName", a.handleDeleteUserMCPOAuth)

	// Agent routes — authenticated. Free-tier instances (no multi-LLM license)
	// can CRUD up to one self-service agent; the quota is enforced inside
	// handleCreateAgent so reads, updates, deletes, and avatar uploads remain
	// available even after a license downgrade.
	agentRouter := router.Group("/agents")
	agentRouter.POST("", a.handleCreateAgent)
	agentRouter.GET("", a.handleListAgents)
	// Register /models/fetch before /:agentid routes so "models" is never captured as :agentid.
	agentRouter.POST("/models/fetch", a.handleFetchModelsForService)
	agentRouter.GET("/:agentid", a.handleGetAgent)
	agentRouter.PUT("/:agentid", a.handleUpdateAgent)
	agentRouter.DELETE("/:agentid", a.handleDeleteAgent)
	agentRouter.POST("/:agentid/avatar", a.handleUploadAgentAvatar)
	agentRouter.POST("/:agentid/setup", a.handleStartAgentSetup)
	agentRouter.GET("/:agentid/versions", a.handleListAgentVersions)
	agentRouter.GET("/:agentid/versions/:version", a.handleGetAgentVersion)
	agentRouter.POST("/:agentid/versions/:version/restore", a.handleRestoreAgentVersion)
	agentRouter.DELETE("/:agentid/versions", a.handleDeleteAgentVersions)
	// Access policy authoring: agent managers.
	agentRouter.GET("/:agentid/access_policy", a.handleGetAgentPolicy)
	agentRouter.PUT("/:agentid/access_policy", a.handlePutAgentPolicy)
	agentRouter.DELETE("/:agentid/access_policy", a.handleDeleteAgentPolicy)

	router.GET("/services", a.handleListServices)

	projectRouter := router.Group("/projects")
	projectRouter.POST("", a.handleCreateProject)
	projectRouter.GET("", a.handleListProjects)
	projectRouter.GET("/:channelid", a.handleGetProject)
	projectRouter.POST("/:channelid/end", a.handleEndProject)
	projectRouter.POST("/:channelid/transfer-lead", a.handleTransferProjectLead)
	projectRouter.PUT("/:channelid/schedule", a.handleUpdateProjectSchedule)
	projectRouter.GET("/:channelid/checklist", a.handleGetProjectChecklist)
	// Dictation involves no agent, so a server with none can still dictate.
	router.GET("/dictation/availability", a.handleGetDictationAvailability)
	router.POST("/dictation/session", a.capabilityRequired(enterprise.CapDictation), a.handleCreateDictationSession)
	// Not license-gated: a user can always end their own session.
	router.DELETE("/dictation/session/:sessionid", a.handleEndDictationSession)

	// Raw search endpoint returns enriched semantic search results without LLM processing.
	// Used by the MCP server for external search callbacks. Semantic search is
	// available at Enterprise and above.
	router.POST("/search/raw", a.capabilityRequired(enterprise.CapSemanticSearch), a.handleRawSearch)

	// Raw file content endpoint returns a ranged slice of a file's text after
	// checking the requesting user's channel permission. Used by the MCP server
	// for external read_file callbacks.
	router.POST("/files/content", a.handleRawFileContent)

	// Custom prompts routes — available to all authenticated users
	promptsRouter := router.Group("/custom-prompts")
	promptsRouter.POST("", a.handleCreateCustomPrompt)
	promptsRouter.GET("", a.handleListCustomPrompts)
	promptsRouter.PUT("/:id", a.handleUpdateCustomPrompt)
	promptsRouter.DELETE("/:id", a.handleDeleteCustomPrompt)
	promptsRouter.GET("/pins", a.handleGetPromptPins)
	promptsRouter.PUT("/pins", a.handleSetPromptPin)
	promptsRouter.POST("/:id/render", a.handleRenderCustomPrompt)

	botRequiredRouter := router.Group("")
	botRequiredRouter.Use(a.aiBotRequired)

	postRouter := botRequiredRouter.Group("/post/:postid")
	postRouter.Use(a.postAuthorizationRequired)
	postRouter.POST("/react", a.handleReact)
	postRouter.POST("/analyze", a.handleThreadAnalysis)
	postRouter.POST("/transcribe/file/:fileid", a.capabilityRequired(enterprise.CapMeetings), a.handleTranscribeFile)
	postRouter.POST("/summarize_transcription", a.capabilityRequired(enterprise.CapMeetings), a.handleSummarizeTranscription)
	postRouter.POST("/postback_summary", a.handlePostbackSummary)
	postRouter.POST("/loop_in_agent", a.handleLoopInAgent)

	// Resuming a run acts as the agent that wrote the post, so these routes
	// authorize against that agent rather than the default one.
	agentPostRouter := router.Group("/post/:postid")
	agentPostRouter.Use(a.agentPostAuthorizationRequired)
	agentPostRouter.POST("/stop", a.handleStop)
	agentPostRouter.POST("/regenerate", a.handleRegenerate)
	agentPostRouter.POST("/tool_call", a.handleToolCall)
	agentPostRouter.POST("/tool_result", a.handleToolResult)
	agentPostRouter.POST("/wait/check_now", a.handleWaitCheckNow)
	agentPostRouter.POST("/wait/cancel", a.handleWaitCancel)

	channelRouter := botRequiredRouter.Group("/channel/:channelid")
	channelRouter.Use(a.channelAuthorizationRequired)
	channelRouter.POST("/analyze", a.capabilityRequired(enterprise.CapChannelSummarization), a.handleChannelAnalysis)
	channelRouter.POST("/interval", a.capabilityRequired(enterprise.CapChannelSummarization), a.handleInterval)

	// Auto-reply settings are channel configuration, not a bot invocation:
	// they must not depend on the default agent (restricted default agents and
	// zero-agent installs must not block reading or clearing a setting), so
	// they are registered outside the aiBotRequired group. The PUT handler and
	// the autoreply service validate the selected bot themselves.
	autoReplyRouter := router.Group("/channel/:channelid")
	autoReplyRouter.Use(a.channelReadAuthorizationRequired)
	autoReplyRouter.GET("/autoreply", a.handleGetChannelAutoReply)
	autoReplyRouter.PUT("/autoreply", a.handlePutChannelAutoReply)

	// The plugin configuration and the actions behind it. System admins and
	// the users they delegate read/write access to on the System Console reach
	// them. The delegation lists themselves are system admin only.
	router.GET("/settings/access", a.handleGetMySettingsAccess)

	adminRouter := router.Group("/admin")
	adminRouter.Use(a.settingsWriteAuthorizationRequired)
	adminRouter.POST("/reindex", a.capabilityRequired(enterprise.CapSemanticSearch), a.handleReindexPosts)
	adminRouter.GET("/reindex/status", a.handleGetJobStatus)
	adminRouter.POST("/reindex/cancel", a.handleCancelJob)
	adminRouter.POST("/reindex/catchup", a.capabilityRequired(enterprise.CapSemanticSearch), a.handleCatchUpIndex)
	adminRouter.POST("/reindex/rebuild-vector-index", a.capabilityRequired(enterprise.CapSemanticSearch), a.handleRebuildVectorIndex)
	adminRouter.GET("/reindex/health-check", a.handleIndexHealthCheck)
	adminRouter.GET("/agents/:agentid/scoped_access", a.handleGetAgentScopedAccess)
	adminRouter.GET("/mcp/tools", a.handleGetMCPTools)
	adminRouter.GET("/mcp/vetted-tool-seed", a.handleGetVettedToolSeed)
	adminRouter.POST("/mcp/tools/cache/clear", a.handleClearMCPToolsCache)
	adminRouter.PUT("/mcp/plugin-servers/:pluginID", a.handleUpdatePluginServer)
	adminRouter.POST("/models/fetch", a.handleFetchModels)
	adminRouter.GET("/config", a.handleGetConfig)
	adminRouter.PUT("/config", a.handleSaveConfig)
	// Service / MCP-server access policy authoring. The :serverid wildcard
	// coexists with the static /admin/mcp/* routes above (pinned by a route test).
	adminRouter.GET("/services/:serviceid/access_policy", a.handleGetServicePolicy)
	adminRouter.PUT("/services/:serviceid/access_policy", a.handlePutServicePolicy)
	adminRouter.DELETE("/services/:serviceid/access_policy", a.handleDeleteServicePolicy)
	// Connects to the server as the requesting user to draft a description
	// for the edit form.
	adminRouter.GET("/mcp/:serverid/suggested-description", a.handleGetMCPSuggestedDescription)
	// Connects to a saved server as the requesting user for the add-server
	// review flow.
	adminRouter.GET("/mcp/:serverid/tools", a.handleGetMCPServerTools)
	adminRouter.GET("/mcp/:serverid/access_policy", a.handleGetMCPPolicy)
	adminRouter.PUT("/mcp/:serverid/access_policy", a.handlePutMCPPolicy)
	adminRouter.DELETE("/mcp/:serverid/access_policy", a.handleDeleteMCPPolicy)

	settingsAccessRouter := router.Group("/admin/settings-access")
	settingsAccessRouter.Use(a.mattermostAdminAuthorizationRequired)
	settingsAccessRouter.GET("", a.handleGetSettingsAccess)
	settingsAccessRouter.PUT("", a.handlePutSettingsAccess)

	// ABAC availability + CEL editor proxies.
	acRouter := router.Group("/access_control")
	acRouter.GET("/status", a.handleABACStatus) // any authenticated user
	celRouter := acRouter.Group("/cel")
	// /test is resource-type gated (and self-inclusion for non-sysadmins)
	// inside the handler: agent authors may test, service/MCP is manage_system.
	celRouter.POST("/test", a.handleCELTest)
	celRouter.Use(a.celRouteAuthzRequired)
	celRouter.POST("/check", a.handleCELCheck)
	celRouter.GET("/autocomplete/fields", a.handleCELAutocompleteFields)
	celRouter.POST("/visual_ast", a.handleCELVisualAST)

	searchRouter := botRequiredRouter.Group("/search")
	searchRouter.Use(a.capabilityRequired(enterprise.CapSemanticSearch))
	// Starts a search conversation with the selected bot in the user's DM
	searchRouter.POST("/run", a.handleRunSearch)

	return router
}

// ServeMetrics serves the metrics endpoint
func (a *API) ServeMetrics(c *plugin.Context, w http.ResponseWriter, r *http.Request) {
	a.metricsHandler.ServeHTTP(w, r)
}

func (a *API) metricsMiddleware(c *gin.Context) {
	a.metricsService.IncrementHTTPRequests()
	now := time.Now()

	c.Next()

	elapsed := float64(time.Since(now)) / float64(time.Second)

	status := c.Writer.Status()

	if status < 200 || status > 299 {
		a.metricsService.IncrementHTTPErrors()
	}

	endpoint := c.HandlerName()
	a.metricsService.ObserveAPIEndpointDuration(endpoint, c.Request.Method, strconv.Itoa(status), elapsed)
}

// aiBotRequired selects the agent a request runs with: the one named by the
// botId query parameter, else by the deprecated botUsername one, else the
// configured default. The first agent is used only when no default is
// configured; a requested or configured agent that is not available is a 404.
func (a *API) aiBotRequired(c *gin.Context) {
	var bot *bots.Bot
	switch botID, botUsername := c.Query("botId"), c.Query("botUsername"); {
	case botID != "":
		if !model.IsValidId(botID) {
			c.AbortWithError(http.StatusBadRequest, errors.New("invalid botId: must be a bot user ID"))
			return
		}
		bot = a.bots.GetBotByID(botID)
		if bot == nil {
			c.AbortWithError(http.StatusNotFound, fmt.Errorf("agent not available: %s", botID))
			return
		}
	case botUsername != "":
		bot = a.bots.GetBotByUsername(botUsername)
		if bot == nil {
			c.AbortWithError(http.StatusNotFound, fmt.Errorf("agent not available: %s", botUsername))
			return
		}
	default:
		var configured bool
		bot, configured = a.defaultBot()
		if !configured {
			bot = a.bots.GetBotByUsernameOrFirst("")
		}
		if bot == nil {
			c.AbortWithError(http.StatusNotFound, errors.New("default agent not available"))
			return
		}
	}
	c.Set(ContextBotKey, bot)
}

func (a *API) recovery(serverCtx context.Context) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			// Check the server request context rather than c.Request.Context():
			// ServeHTTP detaches c.Request.Context() with context.WithoutCancel
			// for background streams, while inner middleware (such as /mcp-server)
			// cancels its derived context in a defer during panic unwinding.
			clientCtx := serverCtx
			if clientCtx == nil {
				clientCtx = c.Request.Context()
			}
			if clientCtx.Err() != nil {
				a.pluginAPI.Log.Debug("client disconnected before response",
					"method", c.Request.Method,
					"path", c.FullPath(),
				)
				c.Abort()
				return
			}
			a.pluginAPI.Log.Error("Panic recovered in HTTP handler",
				"panic", fmt.Sprint(rec),
				"method", c.Request.Method,
				"path", c.FullPath(),
				"stack", string(debug.Stack()),
			)
			if !c.Writer.Written() {
				c.AbortWithStatus(http.StatusInternalServerError)
			} else {
				c.Abort()
			}
		}()
		c.Next()
	}
}

func (a *API) ginlogger(c *gin.Context) {
	c.Next()

	if len(c.Errors) == 0 {
		return
	}

	path := c.FullPath()
	if path == "" {
		path = c.Request.URL.Path
	}
	status := c.Writer.Status()

	for _, ginErr := range c.Errors {
		fields := []any{"method", c.Request.Method, "path", path, "status", status, "error", ginErr.Error()}
		switch {
		case isClientDisconnect(ginErr.Err):
			a.pluginAPI.Log.Debug("Client disconnected during request", fields...)
		case status >= http.StatusBadRequest && status < http.StatusInternalServerError:
			// 4xx responses are expected outcomes (missing resources,
			// permission checks, bad input), not server faults.
			a.pluginAPI.Log.Debug("Request rejected", fields...)
		default:
			// 5xx, or a success response that still recorded an error
			// (a best-effort step failed and the client won't see it).
			a.pluginAPI.Log.Error("Request failed", fields...)
		}
	}
}

// isClientDisconnect reports whether err came from the client going away
// mid-request rather than from a server fault.
func isClientDisconnect(err error) bool {
	return errors.Is(err, context.Canceled) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET)
}

func (a *API) MattermostAuthorizationRequired(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	if userID == "" {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
}

func (a *API) interPluginAuthorizationRequired(c *gin.Context) {
	pluginID := c.GetHeader("Mattermost-Plugin-ID")
	if pluginID != "" {
		// Identify the caller on the bridge request's span. The header is
		// set by the server for inter-plugin requests, never by clients.
		attrs := []attribute.KeyValue{telemetry.BridgePluginID.String(pluginID)}
		if agent := c.Param("agent"); agent != "" {
			attrs = append(attrs, telemetry.AgentID.String(agent))
		}
		if service := c.Param("service"); service != "" {
			attrs = append(attrs, telemetry.ServiceID.String(service))
		}
		trace.SpanFromContext(c.Request.Context()).SetAttributes(attrs...)
		return
	}
	c.AbortWithStatus(http.StatusUnauthorized)
}

// mcpServerStreamPath is the MCP Streamable HTTP endpoint. A GET on it holds
// a server-to-client event stream open for as long as the client stays
// connected.
const mcpServerStreamPath = "/mcp-server/mcp"

// httpTracingMiddleware starts an HTTP span per traced request.
func httpTracingMiddleware() gin.HandlerFunc {
	return otelgin.Middleware("mattermost-ai-agents",
		otelgin.WithGinFilter(traceHTTPRequest),
		otelgin.WithSpanNameFormatter(httpSpanName),
	)
}

// traceHTTPRequest decides which requests get an HTTP span. Requests that
// match no route are 404 noise, and the MCP stream GET would produce a span
// lasting the whole connection; the MCP POSTs that carry tool calls are kept.
func traceHTTPRequest(c *gin.Context) bool {
	route := c.FullPath()
	if route == "" {
		return false
	}
	return route != mcpServerStreamPath || c.Request.Method != http.MethodGet
}

// httpSpanName names an HTTP span by method and route template, so requests
// to the same handler group together without embedding IDs.
func httpSpanName(c *gin.Context) string {
	return c.Request.Method + " " + c.FullPath()
}

// enforceEmptyBody checks if the request body is empty returning an error if not
func (a *API) enforceEmptyBody(c *gin.Context) error {
	// Check the body is empty
	if _, err := c.Request.Body.Read(make([]byte, 1)); err != io.EOF {
		return fmt.Errorf("request body must be empty")
	}
	return nil
}

// aiThreadResponse is the JSON shape for items in the GET /ai_threads response.
// This is a history DTO — only navigable, summary-level fields. No message
// preview is included because the 2.0 conversation model stores assistant
// content in typed blocks rather than a single message string.
type aiThreadResponse struct {
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	ChannelID  *string `json:"channel_id"`
	BotID      string  `json:"bot_id"`
	RootPostID *string `json:"root_post_id"`
	TurnCount  int     `json:"turn_count"`
	UpdateAt   int64   `json:"update_at"`
}

func (a *API) handleGetAIThreads(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")

	summaries, err := a.conversationStore.GetBotDMConversationSummariesForUser(userID, 60, 0)
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to get conversation summaries: %w", err))
		return
	}

	threads := make([]aiThreadResponse, len(summaries))
	for i, s := range summaries {
		threads[i] = aiThreadResponse{
			ID:         s.ID,
			Title:      s.Title,
			ChannelID:  s.ChannelID,
			BotID:      s.BotID,
			RootPostID: s.RootPostID,
			TurnCount:  s.TurnCount,
			UpdateAt:   s.UpdatedAt,
		}
	}

	c.JSON(http.StatusOK, threads)
}

type AIBotInfo struct {
	ID                    string                 `json:"id"`
	DisplayName           string                 `json:"displayName"`
	Username              string                 `json:"username"`
	LastIconUpdate        int64                  `json:"lastIconUpdate"`
	DMChannelID           string                 `json:"dmChannelID"`
	ChannelAccessLevel    llm.ChannelAccessLevel `json:"channelAccessLevel"`
	ChannelIDs            []string               `json:"channelIDs"`
	UserAccessLevel       llm.UserAccessLevel    `json:"userAccessLevel"`
	UserIDs               []string               `json:"userIDs"`
	EnabledMCPTools       []llm.EnabledMCPTool   `json:"enabledMCPTools"`
	AutoEnableNewMCPTools bool                   `json:"autoEnableNewMCPTools"`
	// UseServiceAccountAuth is the effective mode, not the raw agent flag: it is
	// false when the server is not licensed for remote MCP.
	UseServiceAccountAuth bool `json:"useServiceAccountAuth"`
	IsDefault             bool `json:"isDefault,omitempty"`
	// IsCreator reports whether the requesting user created the agent.
	IsCreator bool `json:"isCreator"`
	// HasChats reports whether the requesting user has a chat with the agent
	// in their DM, regardless of how many other chats they have.
	HasChats bool `json:"hasChats"`
}

type AIBotsResponse struct {
	Bots             []AIBotInfo `json:"bots"`
	SearchEnabled    bool        `json:"searchEnabled"`
	AllowUnsafeLinks bool        `json:"allowUnsafeLinks"`
	// LinkPolicy is what the webapp enforces; AllowUnsafeLinks is kept for
	// API compatibility.
	LinkPolicy              config.LinkPolicy `json:"linkPolicy"`
	HTMLArtifactsEnabled    bool              `json:"htmlArtifactsEnabled"`
	ChannelArtifactsEnabled bool              `json:"channelArtifactsEnabled"`
	// ScopedSessionsSupported reports whether this server can create the
	// scoped sessions scoped channel mode runs on.
	ScopedSessionsSupported bool `json:"scopedSessionsSupported"`
	// ProjectChannelsEnabled reports whether users can create project channels.
	ProjectChannelsEnabled bool `json:"projectChannelsEnabled"`
	// ProjectAgents are the hidden agents of the project channels the user
	// can read, so their posts render as agent posts. Never listed in pickers.
	ProjectAgents []AIBotInfo `json:"projectAgents"`
}

// usesServiceAccountAuth reports the effective service account mode for a bot:
// on an unlicensed server a service account agent runs in per-user mode, and the
// webapp keys its per-user MCP UI off this value.
func (a *API) usesServiceAccountAuth(bot *bots.Bot) bool {
	if a.contextBuilder == nil {
		return bot.GetConfig().UseServiceAccountAuth
	}
	return a.contextBuilder.UsesServiceAccountCatalog(bot)
}

// defaultBot returns the configured default agent, nil when it is not
// available, and whether a default is configured at all.
func (a *API) defaultBot() (*bots.Bot, bool) {
	botUserID, legacyName := a.config.GetDefaultBotUserID(), a.config.GetDefaultBotName()
	if botUserID == "" && legacyName == "" {
		return nil, false
	}
	return a.bots.GetBotByIDOrUsername(botUserID, legacyName), true
}

// defaultBotUserID returns the bot user ID of the default agent, or "" when
// it is not available. Registry usernames can lag a rename, so callers match
// the default by user ID rather than by username.
func (a *API) defaultBotUserID() string {
	if bot, _ := a.defaultBot(); bot != nil {
		return bot.BotUserID()
	}
	return ""
}

// getAIBotsForUser returns the AI bots available to a user, and separately
// the hidden project agents of the project channels the user can read.
func (a *API) getAIBotsForUser(ctx context.Context, userID string) ([]AIBotInfo, []AIBotInfo, error) {
	allBots := a.bots.GetAllBots()

	chattedBotIDs, err := a.conversationStore.GetBotDMBotIDsForUser(userID)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get the agents the user has chats with: %w", err)
	}
	chatted := make(map[string]bool, len(chattedBotIDs))
	for _, id := range chattedBotIDs {
		chatted[id] = true
	}

	// Get the info from all the bots.
	// Put the default bot first.
	bots := make([]AIBotInfo, 0, len(allBots))
	projectAgents := []AIBotInfo{}
	defaultBotID := a.defaultBotUserID()
	for _, bot := range allBots {
		if bot.IsProjectAgent() {
			if a.projects != nil && a.projects.Available() &&
				a.pluginAPI.User.HasPermissionToChannel(userID, bot.GetConfig().ProjectChannelID, model.PermissionReadChannelContent) {
				projectAgents = append(projectAgents, AIBotInfo{
					ID:             bot.GetMMBot().UserId,
					DisplayName:    bot.GetMMBot().DisplayName,
					Username:       bot.GetMMBot().Username,
					LastIconUpdate: bot.GetMMBot().LastIconUpdate,
				})
			}
			continue
		}
		// Don't return bots the user is excluded from using.
		if a.bots.CheckUsageRestrictionsForUser(ctx, bot, userID) != nil {
			continue
		}

		// Get the bot DM channel ID. To avoid creating the channel unless nessary
		/// we return "" if the channel doesn't exist.
		dmChannelID := ""
		channelName := model.GetDMNameFromIds(userID, bot.GetMMBot().UserId)
		botDMChannel, err := a.pluginAPI.Channel.GetByName("", channelName, false)
		if err == nil {
			dmChannelID = botDMChannel.Id
		}

		isDefault := defaultBotID != "" && bot.BotUserID() == defaultBotID
		botConfig := bot.GetConfig()
		bots = append(bots, AIBotInfo{
			ID:                    bot.GetMMBot().UserId,
			DisplayName:           bot.GetMMBot().DisplayName,
			Username:              bot.GetMMBot().Username,
			LastIconUpdate:        bot.GetMMBot().LastIconUpdate,
			DMChannelID:           dmChannelID,
			ChannelAccessLevel:    botConfig.ChannelAccessLevel,
			ChannelIDs:            botConfig.ChannelIDs,
			UserAccessLevel:       botConfig.UserAccessLevel,
			UserIDs:               botConfig.UserIDs,
			EnabledMCPTools:       botConfig.EnabledMCPTools,
			AutoEnableNewMCPTools: botConfig.AutoEnableNewMCPTools,
			UseServiceAccountAuth: a.usesServiceAccountAuth(bot),
			IsDefault:             isDefault,
			IsCreator:             botConfig.IsCreator(userID),
			HasChats:              chatted[bot.GetMMBot().UserId],
		})
		if isDefault {
			last := len(bots) - 1
			bots[0], bots[last] = bots[last], bots[0]
		}
	}

	return bots, projectAgents, nil
}

func (a *API) handleGetAIBots(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	bots, projectAgents, err := a.getAIBotsForUser(c.Request.Context(), userID)
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, err)
		return
	}

	// Check if search is enabled
	searchEnabled := a.searchService.Enabled()

	c.JSON(http.StatusOK, AIBotsResponse{
		Bots:                    bots,
		SearchEnabled:           searchEnabled,
		AllowUnsafeLinks:        a.config.AllowUnsafeLinks(),
		LinkPolicy:              a.config.LinkPolicy(),
		HTMLArtifactsEnabled:    a.config.EnableHTMLArtifacts(),
		ChannelArtifactsEnabled: a.config.EnableChannelArtifacts(),
		ScopedSessionsSupported: a.contextBuilder.ServerSupportsScopedSessions(),
		ProjectChannelsEnabled:  a.projects != nil && a.projects.Available() && a.contextBuilder.ServerSupportsScopedSessions(),
		ProjectAgents:           projectAgents,
	})
}

type FetchModelsRequest struct {
	ServiceType string `json:"serviceType"`
	APIKey      string `json:"apiKey"`
	APIURL      string `json:"apiURL"`
	OrgID       string `json:"orgID"`

	// ServiceID names an already saved service whose credentials are read from
	// the stored configuration. A service the admin is still entering has no
	// stored counterpart and supplies its credentials in this request instead.
	ServiceID string `json:"serviceID"`

	// Region applies to providers that require it for model listing (Vertex AI).
	Region string `json:"region"`

	// Vertex AI credentials. VertexAuthCredentials may be empty to signal ADC.
	VertexProjectID       string `json:"vertexProjectID"`
	VertexProjectNumber   string `json:"vertexProjectNumber"`
	VertexAuthCredentials string `json:"vertexAuthCredentials"`
}

// storedServiceByID returns the saved service with the given ID, or nil when the
// configuration holds no such service.
func (a *API) storedServiceByID(id string) (*llm.ServiceConfig, error) {
	cfg, err := a.configStore.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to get config: %w", err)
	}
	if cfg == nil {
		return nil, nil
	}

	service, ok := cfg.GetServiceByID(id)
	if !ok {
		return nil, nil
	}

	return &service, nil
}

func (a *API) handleFetchModels(c *gin.Context) {
	var req FetchModelsRequest
	if err := c.BindJSON(&req); err != nil {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}

	if req.ServiceType == "" {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("serviceType is required"))
		return
	}

	if req.ServiceID != "" {
		stored, err := a.storedServiceByID(req.ServiceID)
		if err != nil {
			c.AbortWithError(http.StatusInternalServerError, err)
			return
		}
		// Only a mask is replaced by the stored credential: an empty value is a
		// credential the admin cleared and stays empty.
		if stored != nil {
			if config.IsSecretPlaceholder(req.APIKey) {
				req.APIKey = stored.APIKey
			}
			if config.IsSecretPlaceholder(req.VertexAuthCredentials) {
				req.VertexAuthCredentials = stored.VertexAuthCredentials
			}
		}
	}

	// A mask is not a credential: reject it rather than sending it to a provider.
	if config.IsSecretPlaceholder(req.APIKey) || config.IsSecretPlaceholder(req.VertexAuthCredentials) {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("credentials must be supplied as a value or referenced with the serviceID of a saved service"))
		return
	}

	switch req.ServiceType {
	case llm.ServiceTypeOpenAICompatible:
		// openaicompatible accepts API key OR API URL (some endpoints don't require auth).
		if req.APIKey == "" && req.APIURL == "" {
			c.AbortWithError(http.StatusBadRequest, fmt.Errorf("apiURL is required for openaicompatible when apiKey is not provided"))
			return
		}
	case llm.ServiceTypeVertex:
		// Vertex AI authenticates via project + region; service-account JSON is optional (ADC).
		if req.VertexProjectID == "" || req.Region == "" {
			c.AbortWithError(http.StatusBadRequest, fmt.Errorf("vertexProjectID and region are required for Vertex AI"))
			return
		}
	case llm.ServiceTypeNorth:
		if req.APIKey == "" || req.APIURL == "" {
			c.AbortWithError(http.StatusBadRequest, fmt.Errorf("apiKey and apiURL are required for north"))
			return
		}
	default:
		if req.APIKey == "" {
			c.AbortWithError(http.StatusBadRequest, fmt.Errorf("apiKey is required"))
			return
		}
	}

	if !bifrost.IsSupported(req.ServiceType) {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("model fetching not supported for service type: %s", req.ServiceType))
		return
	}

	models, err := bifrost.FetchModelsForService(c.Request.Context(), llm.ServiceConfig{
		Type:                  req.ServiceType,
		APIKey:                req.APIKey,
		APIURL:                req.APIURL,
		OrgID:                 req.OrgID,
		Region:                req.Region,
		VertexProjectID:       req.VertexProjectID,
		VertexProjectNumber:   req.VertexProjectNumber,
		VertexAuthCredentials: req.VertexAuthCredentials,
	})
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to fetch models: %w", err))
		return
	}

	c.JSON(http.StatusOK, models)
}
