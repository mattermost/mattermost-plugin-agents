// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/scopedsession"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

// pluginRegistrationsKVKey holds every plugin server that has registered, so a
// restarted Agents plugin knows which source plugins to ask to register again.
// Entries survive unregister and are pruned on restore once their plugin is
// disabled. Only PluginID, Name, Path, and ExposeExternal are authoritative
// here; Enabled and ToolConfigs come from admin config.
const pluginRegistrationsKVKey = "mcp_plugin_registrations_v1"

var ErrOAuthNotConfigured = errors.New("oauth not configured")

// ServerAccessChecker gates per-user visibility of MCP servers by stable ID.
type ServerAccessChecker interface {
	CanUseMCPServer(ctx context.Context, userID, serverID string) error
}

// clientKind is the structural role of a pooled bag. Remote bags cannot
// share sessions across user and service-account authentication modes.
type clientKind int

const (
	clientKindUserRemote clientKind = iota
	clientKindSARemote
	clientKindLocal
)

// clientKey identifies one pooled client bag.
type clientKey struct {
	userID string
	kind   clientKind
}

// ClientManager manages MCP clients for multiple users.
//
// Nested locks are always taken in the order lifecycleMu -> clientsMu ->
// pluginServersMu -> UserClients.clientsMu.
type ClientManager struct {
	// lifecycleMu is held exclusively by ReInit, Close, and the plugin
	// registry mutations, which publish new connection identities and detach
	// the sessions those identities invalidate. It is held shared while a
	// request snapshots the runtime, builds its connect tasks, and plans them,
	// so no plan can straddle an identity change. Client.Close and MCP network
	// work always happen after it is released.
	lifecycleMu    sync.RWMutex
	config         Config
	log            pluginapi.LogService
	pluginAPI      *pluginapi.Client
	clientsMu      sync.RWMutex
	clients        map[clientKey]*UserClients
	activity       map[clientKey]time.Time
	cleanupTicker  *time.Ticker
	closeChan      chan struct{}
	clientTimeout  time.Duration
	oauthManager   *OAuthManager
	httpClient     *http.Client
	embeddedClient *EmbeddedServerClient // Helper for embedded server (nil if disabled)
	toolsCache     *ToolsCache

	// pluginServersMu must not be held across PluginHTTP round trips.
	pluginServersMu sync.RWMutex
	pluginServers   map[string]PluginServerConfig // keyed by PluginID
	// pluginRegistered numbers live entries: the source plugin registered with
	// this process, or answered a probe. The number changes on every
	// registration, so a removal decided from an earlier read can tell that the
	// plugin registered again since. Entries restored from the KV store or
	// unregistered stay in pluginServers as known but not live, and are never
	// connected.
	pluginRegistered map[string]uint64
	registrations    uint64
	// sourcePluginAPI is the agents-plugin mmapi.Client; used by
	// PluginHTTPRoundTripper to dispatch to source plugins.
	sourcePluginAPI mmapi.Client

	// admission caps overlapping remote/plugin connection sequences on this
	// manager instance. It outlives ReInit and is closed only by Close.
	admission *connectionAdmission
	// accessChecker filters servers for the invoking user (nil = no filtering).
	accessChecker ServerAccessChecker
	// remoteAllowed reports whether remote and plugin MCP servers may be
	// connected. Nil fails closed. The embedded Mattermost server is always
	// connected when configured.
	remoteAllowed func() bool
	// closed is set by Close and makes ReInit a no-op so shutdown stays permanent.
	closed bool

	// scopedMu guards the scoped-session fields below. Live runs are tracked
	// so they can be revoked when their agent changes or the plugin stops.
	scopedMu     sync.Mutex
	scopedMinter scopedsession.Minter
	scopedRuns   map[*ScopedRun]struct{}
	scopedClosed bool
}

// RemoteMCPAlwaysAllowed is the remoteAllowed predicate for callers that have
// no license information (tests and standalone tooling); the plugin passes a
// license-backed predicate instead.
var RemoteMCPAlwaysAllowed = func() bool { return true }

// NewClientManager creates a new MCP client manager. embeddedServer may be nil.
// sourcePluginAPI routes PluginHTTP to source plugins; may be nil. remoteAllowed
// reports whether remote and plugin MCP servers may be connected; nil fails
// closed so only the embedded Mattermost server is ever connected.
func NewClientManager(config Config, log pluginapi.LogService, pluginAPI *pluginapi.Client, oauthManager *OAuthManager, embeddedServer EmbeddedMCPServer, httpClient *http.Client, sourcePluginAPI mmapi.Client, remoteAllowed func() bool, accessCheckers ...ServerAccessChecker) *ClientManager {
	var accessChecker ServerAccessChecker
	if len(accessCheckers) > 0 {
		accessChecker = accessCheckers[0]
	}
	manager := &ClientManager{
		log:              log,
		pluginAPI:        pluginAPI,
		oauthManager:     oauthManager,
		httpClient:       httpClient,
		toolsCache:       NewToolsCache(&pluginAPI.KV, &log),
		pluginServers:    make(map[string]PluginServerConfig),
		pluginRegistered: make(map[string]uint64),
		sourcePluginAPI:  sourcePluginAPI,
		admission:        newConnectionAdmission(maxNodeConnections),
		accessChecker:    accessChecker,
		remoteAllowed:    remoteAllowed,
	}
	manager.hydratePluginRegistrations()
	manager.ReInit(config, embeddedServer)
	return manager
}

func (m *ClientManager) remoteMCPAllowed() bool {
	if m == nil || m.remoteAllowed == nil {
		return false
	}
	return m.remoteAllowed()
}

// EnsureMCPSessionID ensures there is a valid MCP session for the user
// This is used by both embedded and HTTP MCP servers to get a dedicated session
// created reports whether a new session was minted rather than reused.
func (m *ClientManager) EnsureMCPSessionID(userID string) (sessionID string, created bool, err error) {
	return m.ensureEmbeddedSessionID(userID)
}

// cleanupInactiveClients closes idle clients. closeChan/ticker are captured at
// launch to avoid racing with Close()/ReInit() reassigning the m.* fields.
func (m *ClientManager) cleanupInactiveClients(closeChan <-chan struct{}, ticker *time.Ticker) {
	for {
		select {
		case <-ticker.C:
			m.clientsMu.Lock()
			now := time.Now()
			idle := make([]*UserClients, 0)
			for key, client := range m.clients {
				if now.Sub(m.activity[key]) > m.clientTimeout {
					m.log.Debug("Closing inactive MCP client", "userID", key.userID, "kind", key.kind)
					idle = append(idle, client)
					delete(m.clients, key)
					delete(m.activity, key)
				}
			}
			m.clientsMu.Unlock()
			for _, client := range idle {
				client.Close()
			}
		case <-closeChan:
			ticker.Stop()
			return
		}
	}
}

// ReInit applies a new configuration and embedded server without discarding
// sessions whose connection identity is unchanged. Close is the only path that
// tears down every user client.
func (m *ClientManager) ReInit(config Config, embeddedServer EmbeddedMCPServer) {
	if config.IdleTimeoutMinutes <= 0 {
		config.IdleTimeoutMinutes = 30
	}

	var newEmbedded *EmbeddedServerClient
	if embeddedServer != nil {
		newEmbedded = NewEmbeddedServerClientWithCache(embeddedServer, m.log, m.pluginAPI, m.toolsCache)
	}

	m.lifecycleMu.Lock()
	m.clientsMu.Lock()
	if m.closed {
		m.clientsMu.Unlock()
		m.lifecycleMu.Unlock()
		return
	}

	m.config = config
	m.embeddedClient = newEmbedded
	m.clientTimeout = time.Duration(config.IdleTimeoutMinutes) * time.Minute

	if m.clients == nil {
		m.clients = make(map[clientKey]*UserClients)
	}
	if m.activity == nil {
		m.activity = make(map[clientKey]time.Time)
	}

	if m.closeChan == nil {
		m.closeChan = make(chan struct{})
		m.cleanupTicker = time.NewTicker(5 * time.Minute)
		go m.cleanupInactiveClients(m.closeChan, m.cleanupTicker)
	}
	m.clientsMu.Unlock()

	m.syncPluginServersFromConfig(config)

	if !m.remoteMCPAllowed() && mcpConfigHasRemoteOrPlugin(config) {
		m.log.Info("Remote and plugin MCP servers are available at Enterprise and above; only the embedded Mattermost MCP server is connected")
	}

	var discarded []*Client
	for _, userClients := range m.snapshotUserClients() {
		valid := m.liveOriginIdentities(config, newEmbedded, userClients.serviceAccount())
		discarded = append(discarded, userClients.detachInvalidIdentities(valid)...)
	}
	m.lifecycleMu.Unlock()
	closeDetachedClients(m.log, discarded)
}

func mcpConfigHasRemoteOrPlugin(cfg Config) bool {
	if len(cfg.Servers) > 0 || len(cfg.PluginServers) > 0 {
		return true
	}
	return false
}

// Close closes the client manager and all managed clients.
// The client manager should not be used after Close is called.
func (m *ClientManager) Close() {
	if m == nil {
		return
	}

	m.lifecycleMu.Lock()
	m.clientsMu.Lock()
	if m.closed {
		m.clientsMu.Unlock()
		m.lifecycleMu.Unlock()
		return
	}
	m.closed = true
	closeChan := m.closeChan
	ticker := m.cleanupTicker
	clients := m.clients
	m.closeChan = nil
	m.clients = make(map[clientKey]*UserClients)
	m.activity = make(map[clientKey]time.Time)
	m.clientsMu.Unlock()

	if closeChan != nil {
		close(closeChan)
	}
	if ticker != nil {
		ticker.Stop()
	}
	m.admission.close()
	m.lifecycleMu.Unlock()

	for _, client := range clients {
		client.Close()
	}

	m.scopedMu.Lock()
	m.scopedClosed = true
	m.scopedMu.Unlock()
	m.closeAllScopedRuns()
}

// getOrCreateUserClients returns the cached per-user client, creating and
// registering an empty one when this is the user's first request. Registration
// happens before any dialing so concurrent cold requests share one instance and
// therefore one session per server.
func (m *ClientManager) getOrCreateClient(key clientKey) *UserClients {
	m.clientsMu.Lock()
	defer m.clientsMu.Unlock()

	if m.closed {
		return nil
	}

	if m.clients == nil {
		m.clients = make(map[clientKey]*UserClients)
	}
	if m.activity == nil {
		m.activity = make(map[clientKey]time.Time)
	}

	userClients, exists := m.clients[key]
	if !exists {
		switch key.kind {
		case clientKindLocal:
			userClients = newLocalClients(key.userID, m.log, m.httpClient, m.toolsCache)
		default:
			userClients = newRemoteClients(key.userID, key.kind, m.log, m.oauthManager, m.httpClient, m.toolsCache)
		}
		userClients.admission = m.admission
		m.clients[key] = userClients
	}
	m.activity[key] = time.Now()

	return userClients
}

func (m *ClientManager) getOrCreateUserClients(userID string) *UserClients {
	return m.getOrCreateClient(clientKey{userID: userID, kind: clientKindUserRemote})
}

// eligibleServers is the per-request view of which MCP servers a user's tool
// construction may reach: admin-enabled servers intersected with the caller's
// selection, minus configuration conflicts that make a server ambiguous.
type eligibleServers struct {
	remote   []ServerConfig
	plugins  []PluginServerConfig
	embedded bool
	// dmOnly holds remote servers left out only because the selection
	// excludes DM-only servers.
	dmOnly []ServerConfig
	// origins holds every eligible origin, so discovered tools from a server
	// that is cached but no longer eligible are never handed to the LLM.
	origins map[string]bool
}

// snapshotRuntime returns the published config and embedded client. The Config
// is a shallow copy: its slices and maps belong to the configuration store and
// must be treated as read-only.
func (m *ClientManager) snapshotRuntime() (Config, *EmbeddedServerClient) {
	m.lifecycleMu.RLock()
	defer m.lifecycleMu.RUnlock()
	return m.config, m.embeddedClient
}

func (m *ClientManager) resolveEligibleServers(cfg Config, embeddedClient *EmbeddedServerClient, plugins []PluginServerConfig, selection ToolSelection, deniedOrigins map[string]bool, serviceAccount bool) eligibleServers {
	resolved := eligibleServers{origins: make(map[string]bool)}

	// A duplicated name or endpoint makes every member of the group ambiguous:
	// they share a client-map key or a tools-cache entry, so none of them can
	// be safely picked. They stay out of the runtime until an admin fixes the
	// configuration; admin discovery reports the conflict.
	conflicting := make(map[int]bool)
	for _, conflict := range cfg.ServerConflicts() {
		conflicting[conflict.Index] = true
	}

	remoteAllowed := m.remoteMCPAllowed()

	for i, server := range cfg.Servers {
		switch {
		case !remoteAllowed:
			continue
		case !server.Enabled || server.BaseURL == "":
			continue
		case conflicting[i]:
			m.log.Warn("Skipping MCP server with a duplicate name or URL; fix the MCP configuration to enable it",
				"serverID", server.Name, "serverOrigin", server.BaseURL)
			continue
		case serviceAccount && !server.HasServiceAccountAuth():
			m.log.Debug("Skipping MCP server without service account headers in service account mode",
				"serverID", server.Name, "serverOrigin", server.BaseURL)
			continue
		case deniedOrigins[llm.NormalizeMCPServerOrigin(server.BaseURL)]:
			continue
		case !selection.Allows(server.BaseURL):
			continue
		case selection.ExcludeDMOnlyServers && server.DMOnly:
			resolved.dmOnly = append(resolved.dmOnly, server)
			continue
		}
		resolved.remote = append(resolved.remote, server)
		resolved.origins[llm.NormalizeMCPServerOrigin(server.BaseURL)] = true
	}

	if embeddedClient != nil && !deniedOrigins[EmbeddedClientKey] && selection.Allows(EmbeddedClientKey) {
		resolved.embedded = true
		resolved.origins[EmbeddedClientKey] = true
	}

	for _, pluginCfg := range plugins {
		if !remoteAllowed {
			continue
		}
		origin := config.PluginServerOrigin(pluginCfg.PluginID)
		if deniedOrigins[origin] || !selection.Allows(origin) {
			continue
		}
		resolved.plugins = append(resolved.plugins, pluginCfg)
		resolved.origins[origin] = true
	}

	return resolved
}

// buildConnectTasks assembles one flat task list covering remote, embedded, and
// plugin servers. Keeping them in a single batch is the point: they dial
// concurrently instead of one category waiting on the previous one.
func (m *ClientManager) buildConnectTasks(ctx context.Context, userClients *UserClients, servers eligibleServers, embeddedClient *EmbeddedServerClient, forceRefresh bool, session *model.Session, sessionErr error) []connectTask {
	tasks := make([]connectTask, 0, len(servers.remote)+len(servers.plugins)+1)

	// Remote dials outlive the request that starts them because they warm a
	// shared session cache; embedded and plugin dials keep the request context.
	for _, server := range servers.remote {
		tasks = append(tasks, userClients.remoteConnectTask(ctx, server, RemoteConnectTimeout, forceRefresh))
	}

	if servers.embedded {
		switch {
		case sessionErr != nil:
			m.log.Debug("Failed to ensure embedded session for user - embedded MCP tools will not be available",
				"userID", userClients.userID, "error", sessionErr)
		case userClients.needsEmbeddedReconnect(session.Id):
			tasks = append(tasks, userClients.embeddedConnectTask(ctx, session.Id, session, embeddedClient))
		}
	}

	for _, cfg := range servers.plugins {
		tasks = append(tasks, userClients.pluginConnectTask(ctx, cfg, pluginConnectTimeout, m.sourcePluginAPI))
	}

	return tasks
}

// GetTools returns the MCP tools available to a user or service-account agent,
// narrowed by the request's selection before any server is contacted.
//
// Eligible servers this user has not connected yet are dialed now, in one
// concurrent batch, so a cold request costs roughly the slowest server rather
// than the sum of all of them. Servers outside the selection are never
// contacted and never contribute tools, even if an earlier request cached a
// session for one.
func (m *ClientManager) GetTools(ctx context.Context, req CatalogRequest) ([]llm.Tool, *Errors) {
	access := m.GetCatalogAccess(ctx, req)
	return access.Tools, access.Errors
}

// GetToolsWithSelection is GetTools with request-scoped server eligibility.
// Callers that enforce licensing or agent-specific origin selection must use
// this entry point so excluded servers are never contacted.
func (m *ClientManager) GetToolsWithSelection(ctx context.Context, req CatalogRequest, selection ToolSelection) ([]llm.Tool, *Errors) {
	access := m.GetCatalogAccessWithSelection(ctx, req, selection)
	return access.Tools, access.Errors
}

// GetCatalogAccess returns the catalog and the policy/plugin snapshots used to
// build it in one atomic result.
func (m *ClientManager) GetCatalogAccess(ctx context.Context, req CatalogRequest) CatalogAccess {
	return m.getCatalogAccess(ctx, req, ToolSelection{}, false)
}

// GetCatalogAccessWithSelection is GetCatalogAccess with request-scoped server
// eligibility.
func (m *ClientManager) GetCatalogAccessWithSelection(ctx context.Context, req CatalogRequest, selection ToolSelection) CatalogAccess {
	return m.getCatalogAccess(ctx, req, selection, false)
}

func (m *ClientManager) getCatalogAccess(ctx context.Context, req CatalogRequest, selection ToolSelection, forceRefresh bool) CatalogAccess {
	if err := req.validate(); err != nil {
		return unavailableAccess(err)
	}

	// getOrCreateClient returns nil only once the manager is closed.
	remoteClients := m.getOrCreateClient(req.remoteKey())
	if remoteClients == nil {
		return unavailableAccess(ErrClientManagerClosed)
	}

	m.lifecycleMu.RLock()
	if m.closed {
		m.lifecycleMu.RUnlock()
		return unavailableAccess(ErrClientManagerClosed)
	}
	cfg := m.config
	embeddedClient := m.embeddedClient
	plugins := m.snapshotEnabledPluginServers()
	if req.Scoped != nil {
		plugins = nil
	}
	// Service-account remotes are pooled by the bot identity, but authorization
	// and local MCP connections belong to the human invoking this request.
	var deniedOrigins map[string]bool
	if !req.IgnoreAccessPolicy {
		deniedOrigins = m.deniedMCPServerOrigins(ctx, req.InvokingUserID, cfg, embeddedClient, plugins)
	}
	servers := m.resolveEligibleServers(cfg, embeddedClient, plugins, selection, deniedOrigins, req.ServiceAccount)

	var localClients *UserClients
	switch {
	case req.Scoped != nil:
		localClients = req.Scoped.clients
	case servers.embedded || len(servers.plugins) > 0:
		localClients = m.getOrCreateClient(clientKey{userID: req.InvokingUserID, kind: clientKindLocal})
	}

	var session *model.Session
	var sessionErr error
	switch {
	case !servers.embedded:
	case req.Scoped != nil:
		session = req.Scoped.session
	default:
		// Mattermost session lookup, not an MCP dial. Kept inside the
		// lifecycle read lock so task construction stays atomic with plan.
		session, _, sessionErr = m.ensureEmbeddedSession(req.InvokingUserID)
	}

	remoteOnly := servers
	remoteOnly.plugins = nil
	remoteOnly.embedded = false
	remotePlans, discarded := remoteClients.planConnections(
		m.buildConnectTasks(ctx, remoteClients, remoteOnly, embeddedClient, forceRefresh, nil, nil),
	)

	var localPlans []connectPlan
	if localClients != nil {
		localOnly := servers
		localOnly.remote = nil
		var localDiscarded []*Client
		localPlans, localDiscarded = localClients.planConnections(
			m.buildConnectTasks(ctx, localClients, localOnly, embeddedClient, false, session, sessionErr),
		)
		discarded = append(discarded, localDiscarded...)
	}
	m.lifecycleMu.RUnlock()

	closeDetachedClients(m.log, discarded)

	slots := make(chan struct{}, maxConcurrentConnections)
	var remoteErrors, localErrors *Errors
	var wg sync.WaitGroup
	wg.Go(func() {
		remoteErrors = remoteClients.executeConnectionsWithSlots(ctx, remotePlans, slots)
	})
	if localClients != nil {
		wg.Go(func() {
			localErrors = localClients.executeConnectionsWithSlots(ctx, localPlans, slots)
		})
	}
	wg.Wait()

	var localSnapshot []userClientSnapshot
	if localClients != nil {
		localSnapshot = localClients.snapshotClients()
	}
	rawTools := collectToolsFromSnapshots(req.InvokingUserID, m.log, remoteClients.snapshotClients(), localSnapshot)
	filtered := filterToolsByConfigWithOptions(rawTools, cfg, embeddedClient, plugins, req.IncludeDisabledTools)
	if req.Scoped != nil {
		filtered = slices.DeleteFunc(filtered, func(tool llm.Tool) bool { return !ScopedCatalogAllows(tool) })
	}
	return CatalogAccess{
		Tools:         retainToolsFromOrigins(filtered, servers.origins),
		Errors:        joinMCPErrors(remoteErrors, localErrors),
		DeniedOrigins: deniedOrigins,
		PluginServers: plugins,
	}
}

// deniedMCPServerOrigins evaluates each configured stable identity once before
// connection planning. ID-less resources remain available until migration
// assigns their durable IDs.
func (m *ClientManager) deniedMCPServerOrigins(ctx context.Context, userID string, cfg Config, embeddedClient *EmbeddedServerClient, plugins []PluginServerConfig) map[string]bool {
	if m.accessChecker == nil {
		return nil
	}

	var denied map[string]bool
	check := func(origin, serverID, name string) {
		if m.canUseServer(ctx, userID, serverID, name) {
			return
		}
		if denied == nil {
			denied = make(map[string]bool)
		}
		denied[llm.NormalizeMCPServerOrigin(origin)] = true
	}

	for _, server := range cfg.Servers {
		if server.Enabled && server.BaseURL != "" {
			check(server.BaseURL, server.ID, server.Name)
		}
	}
	if embeddedClient != nil {
		check(EmbeddedClientKey, cfg.EmbeddedServer.ID, EmbeddedClientKey)
	}
	for _, server := range plugins {
		check(config.PluginServerOrigin(server.PluginID), server.ID, server.Name)
	}
	return denied
}

// canUseServer reports whether the access policy for serverID lets userID
// use it. ID-less servers remain available until migration assigns their
// durable IDs.
func (m *ClientManager) canUseServer(ctx context.Context, userID, serverID, name string) bool {
	if ServerAccessDenied(ctx, m.accessChecker, userID, serverID, name) {
		m.log.Debug("Omitting MCP server for user by access policy", "userID", userID, "serverID", serverID)
		return false
	}
	return true
}

// ServerAccessDenied is the access policy decision for one MCP server, shared by
// agent catalogs and the external MCP endpoint: whether checker denies userID
// the server with serverID, which policy evaluation names name. A server
// without an ID has no policy; an evaluation error denies.
func ServerAccessDenied(ctx context.Context, checker ServerAccessChecker, userID, serverID, name string) bool {
	if checker == nil || serverID == "" {
		return false
	}
	return checker.CanUseMCPServer(accesscontrol.WithResourceName(ctx, name), userID, serverID) != nil
}

func joinMCPErrors(groups ...*Errors) *Errors {
	var joined *Errors
	for _, group := range groups {
		if group == nil {
			continue
		}
		if joined == nil {
			joined = &Errors{}
		}
		joined.ToolAuthErrors = append(joined.ToolAuthErrors, group.ToolAuthErrors...)
		joined.Errors = append(joined.Errors, group.Errors...)
	}
	return joined
}

// retainToolsFromOrigins drops tools whose server is not part of this
// operation's selection. A user client is a long-lived cache, so it can hold
// sessions for servers an agent switch has since made ineligible.
func retainToolsFromOrigins(tools []llm.Tool, origins map[string]bool) []llm.Tool {
	if len(tools) == 0 {
		return tools
	}

	retained := make([]llm.Tool, 0, len(tools))
	for _, tool := range tools {
		if origins[llm.NormalizeMCPServerOrigin(tool.ServerOrigin)] {
			retained = append(retained, tool)
		}
	}
	return retained
}

// RefreshToolsForUser drops the cached user client and shared server tool
// lists, then rediscovers every eligible server from scratch.
func (m *ClientManager) RefreshToolsForUser(ctx context.Context, userID string) ([]llm.Tool, *Errors, error) {
	access, err := m.RefreshCatalogAccess(ctx, UserCatalogRequest(userID))
	if err != nil {
		return nil, nil, err
	}
	return access.Tools, access.Errors, nil
}

// RefreshCatalogAccess drops the request's cached client bags and shared
// server tool lists, then returns the refreshed atomic catalog result.
func (m *ClientManager) RefreshCatalogAccess(ctx context.Context, req CatalogRequest) (CatalogAccess, error) {
	if err := req.validate(); err != nil {
		return CatalogAccess{}, err
	}
	if refreshErr := m.invalidateSharedToolsCacheForRefresh(); refreshErr != nil {
		m.log.Warn("Failed to invalidate shared MCP tools cache during catalog refresh; bypassing cache for rediscovery",
			"remoteOwnerID", req.RemoteOwnerID, "invokingUserID", req.InvokingUserID, "error", refreshErr)
	}
	m.invalidateCatalogClients(req)

	return m.getCatalogAccess(ctx, req, ToolSelection{}, true), nil
}

// ErrToolsCacheUnavailable means the manager has no shared tools cache.
var ErrToolsCacheUnavailable = errors.New("MCP tools cache not available")

// ClearToolsCache removes every shared tool list from the KV store and closes
// every pooled session on this node, so the next request rediscovers each
// server's tools. It reports how many shared tool lists it removed. The KV
// store is shared, but sessions are per node: callers broadcast the change so
// peers call DetachAllSessions.
func (m *ClientManager) ClearToolsCache() (int, error) {
	if m.toolsCache == nil {
		return 0, ErrToolsCacheUnavailable
	}
	// Clear the shared lists first so a session dialed after the detach
	// cannot pick up a stale list.
	cleared, err := m.toolsCache.ClearAll()
	m.DetachAllSessions()
	return cleared, err
}

// DetachAllSessions closes every pooled MCP session on this node, keeping the
// pools, so each server is dialed and its tools listed again on the next
// request. Scoped runs keep their own short-lived sessions until they end.
func (m *ClientManager) DetachAllSessions() {
	m.lifecycleMu.Lock()
	if m.closed {
		m.lifecycleMu.Unlock()
		return
	}
	var discarded []*Client
	for _, userClients := range m.snapshotUserClients() {
		discarded = append(discarded, userClients.detachEveryOrigin()...)
	}
	m.lifecycleMu.Unlock()
	closeDetachedClients(m.log, discarded)
}

func (m *ClientManager) invalidateSharedToolsCacheForRefresh() error {
	if m.toolsCache == nil {
		return nil
	}

	cfg, _ := m.snapshotRuntime()
	var refreshErr error
	invalidate := func(cacheID string) {
		if err := m.toolsCache.InvalidateServer(cacheID); err != nil {
			refreshErr = errors.Join(refreshErr, fmt.Errorf("failed to invalidate tools cache for server %s: %w", cacheID, err))
		}
	}

	for _, serverConfig := range cfg.Servers {
		if !serverConfig.Enabled || serverConfig.BaseURL == "" {
			continue
		}
		if sharedToolsCacheAllowedForServer(serverConfig) {
			invalidate(serverConfig.Name)
		}
		// Service-account entries are always shared-cached, even for static-OAuth servers.
		if serverConfig.HasServiceAccountAuth() {
			invalidate(serviceAccountToolsCacheID(serverConfig.Name))
		}
	}
	return refreshErr
}

func (m *ClientManager) GetToolRetrievalOverrides() map[string]ToolRetrievalOverride {
	if m == nil {
		return nil
	}

	var overrides map[string]ToolRetrievalOverride
	addOverride := func(serverOrigin string, toolConfig ToolConfig) {
		summary := strings.TrimSpace(toolConfig.RetrievalDescriptionOverride)
		if summary == "" {
			return
		}
		if overrides == nil {
			overrides = make(map[string]ToolRetrievalOverride)
		}
		overrides[ToolRetrievalOverrideKey(serverOrigin, toolConfig.Name)] = ToolRetrievalOverride{
			Summary: summary,
		}
	}

	cfg, _ := m.snapshotRuntime()
	for _, server := range cfg.Servers {
		if !server.Enabled {
			continue
		}
		for _, toolConfig := range server.ToolConfigs {
			addOverride(server.BaseURL, toolConfig)
		}
	}

	for _, toolConfig := range cfg.EmbeddedServer.ToolConfigs {
		addOverride(EmbeddedClientKey, toolConfig)
	}

	for _, server := range cfg.PluginServers {
		if !server.Enabled || server.PluginID == "" {
			continue
		}
		for _, toolConfig := range server.ToolConfigs {
			addOverride(config.PluginServerOrigin(server.PluginID), toolConfig)
		}
	}
	for _, server := range m.ListPluginServers() {
		if !m.IsPluginRegistered(server.PluginID) || !server.Enabled {
			continue
		}
		for _, toolConfig := range server.ToolConfigs {
			addOverride(config.PluginServerOrigin(server.PluginID), toolConfig)
		}
	}

	return overrides
}

func (m *ClientManager) snapshotEnabledPluginServers() []PluginServerConfig {
	m.pluginServersMu.RLock()
	defer m.pluginServersMu.RUnlock()

	enabled := make([]PluginServerConfig, 0, len(m.pluginServers))
	for _, cfg := range m.pluginServers {
		if cfg.Enabled && m.pluginRegistered[cfg.PluginID] != 0 {
			enabled = append(enabled, cfg)
		}
	}
	slices.SortFunc(enabled, func(a, b PluginServerConfig) int {
		return cmp.Compare(a.PluginID, b.PluginID)
	})
	return enabled
}

// invalidateCatalogClients removes only the remote pool and invoking-user
// local pool used by req. In service-account mode this preserves the bot-owned
// remote pool's separation from the human invoker's local connections.
func (m *ClientManager) invalidateCatalogClients(req CatalogRequest) {
	keys := []clientKey{
		req.remoteKey(),
		{userID: req.InvokingUserID, kind: clientKindLocal},
	}

	m.clientsMu.Lock()
	discarded := make([]*UserClients, 0, len(keys))
	seen := make(map[*UserClients]bool, len(keys))
	for _, key := range keys {
		if userClients := m.clients[key]; userClients != nil && !seen[userClients] {
			discarded = append(discarded, userClients)
			seen[userClients] = true
		}
		delete(m.clients, key)
		delete(m.activity, key)
	}
	m.clientsMu.Unlock()

	for _, userClients := range discarded {
		userClients.Close()
	}
}

// InvalidateUserClients closes and removes cached MCP clients for a user, in both auth modes.
func (m *ClientManager) InvalidateUserClients(userID string) {
	if userID == "" {
		return
	}

	m.clientsMu.Lock()
	var discarded []*UserClients
	for _, kind := range []clientKind{clientKindUserRemote, clientKindSARemote, clientKindLocal} {
		key := clientKey{userID: userID, kind: kind}
		if uc := m.clients[key]; uc != nil {
			discarded = append(discarded, uc)
			delete(m.clients, key)
		}
		delete(m.activity, key)
	}
	m.clientsMu.Unlock()

	for _, uc := range discarded {
		uc.Close()
	}
}

// ProcessOAuthCallback processes the OAuth callback for a user. iss is the
// RFC 9207 issuer identifier from the authorization response, if any.
func (m *ClientManager) ProcessOAuthCallback(ctx context.Context, userID, state, code, iss string) (*OAuthSession, error) {
	if m.oauthManager == nil {
		return nil, ErrOAuthNotConfigured
	}

	session, err := m.oauthManager.ProcessCallback(ctx, userID, state, code, iss)
	if err != nil {
		return nil, err
	}

	// Delete the client to force a re-creation (close first, like DisconnectUserOAuth).
	m.InvalidateUserClients(userID)

	return session, nil
}

// DisconnectUserOAuth removes the stored OAuth token for a user and server,
// and invalidates the cached MCP client so a fresh connection is established
// on the next request. The stored grant is also best-effort revoked at the
// authorization server (RFC 7009) before deletion.
func (m *ClientManager) DisconnectUserOAuth(ctx context.Context, userID, serverName string) error {
	if m.oauthManager == nil {
		return ErrOAuthNotConfigured
	}

	if err := m.oauthManager.DeleteUserToken(ctx, userID, serverName); err != nil {
		return err
	}

	m.InvalidateUserClients(userID)

	return nil
}

// MarkOAuthNeeded stores the latest upstream OAuth-needed state for a user/server
// and drops any cached client so subsequent tool discovery reflects the reconnectable state.
func (m *ClientManager) MarkOAuthNeeded(userID, serverName, authURL string) error {
	var storeErr error
	if m.oauthManager != nil {
		storeErr = m.oauthManager.StoreAuthNeededState(userID, serverName, authURL)
	}

	m.InvalidateUserClients(userID)

	return storeErr
}

// GetOAuthManager returns the OAuth manager instance
func (m *ClientManager) GetOAuthManager() *OAuthManager {
	return m.oauthManager
}

// GetToolsCache returns the tools cache instance
func (m *ClientManager) GetToolsCache() *ToolsCache {
	return m.toolsCache
}

// GetEmbeddedServer returns the embedded MCP server instance (may be nil)
// This method is kept for API compatibility
func (m *ClientManager) GetEmbeddedServer() EmbeddedMCPServer {
	_, embeddedClient := m.snapshotRuntime()
	if embeddedClient == nil {
		return nil
	}
	return embeddedClient.server
}

// GetHTTPClient returns the HTTP client for upstream requests
func (m *ClientManager) GetHTTPClient() *http.Client {
	return m.httpClient
}

// GetConfig returns a snapshot of the current MCP configuration.
func (m *ClientManager) GetConfig() Config {
	cfg, _ := m.snapshotRuntime()
	return cfg
}

// liveOriginIdentities is the connection-identity map ReInit uses to decide
// which cached sessions remain valid. Tool policies are not part of identity.
func (m *ClientManager) liveOriginIdentities(cfg Config, embeddedClient *EmbeddedServerClient, serviceAccount bool) map[string]originIdentity {
	identities := make(map[string]originIdentity)
	if m.remoteMCPAllowed() {
		identities = remoteOriginIdentities(cfg)
		if serviceAccount {
			for _, server := range cfg.Servers {
				if !server.HasServiceAccountAuth() {
					delete(identities, server.BaseURL)
					continue
				}
				base := identities[server.BaseURL]
				identities[server.BaseURL] = remoteOriginIdentityForMode(server, !base.usable, true)
			}
		}
	}

	var embeddedServer EmbeddedMCPServer
	if embeddedClient != nil {
		embeddedServer = embeddedClient.server
	}
	identities[EmbeddedClientKey] = embeddedOriginIdentity(embeddedServer)

	if !m.remoteMCPAllowed() {
		return identities
	}

	m.pluginServersMu.RLock()
	defer m.pluginServersMu.RUnlock()
	for pluginID := range m.pluginServers {
		if pluginID == "" {
			continue
		}
		identities[config.PluginServerOrigin(pluginID)] = m.pluginIdentityLocked(pluginID)
	}
	return identities
}

// pluginIdentityLocked reports the live identity of one plugin origin. A
// config-only row is never contacted, so it has the same zero identity as an
// absent one: no cached session can match it. Callers hold pluginServersMu.
func (m *ClientManager) pluginIdentityLocked(pluginID string) originIdentity {
	if m.pluginRegistered[pluginID] == 0 {
		return originIdentity{}
	}
	return pluginOriginIdentity(m.pluginServers[pluginID])
}

// MCPServerIDByOrigin is config.MCPConfig.ServerIDByOrigin over the current config.
func (m *ClientManager) MCPServerIDByOrigin() map[string]string {
	cfg, _ := m.snapshotRuntime()
	return cfg.ServerIDByOrigin()
}

func clonePluginServerConfig(cfg PluginServerConfig) PluginServerConfig {
	cfg.DefaultToolPolicies = maps.Clone(cfg.DefaultToolPolicies)
	cfg.ToolConfigs = slices.Clone(cfg.ToolConfigs)
	return cfg
}

// RegisterPluginServer stores or overwrites a plugin-server registration.
// Callers must ensure cfg.PluginID is non-empty. Identity-affecting changes
// (name, path, enabled, registration) invalidate that origin immediately;
// ToolConfigs, DefaultToolPolicies, and ExposeExternal alone do not.
func (m *ClientManager) RegisterPluginServer(cfg PluginServerConfig) {
	cloned := clonePluginServerConfig(cfg)
	m.updatePluginRegistry(cloned.PluginID, func() {
		m.pluginServers[cloned.PluginID] = cloned
		m.markPluginRegisteredLocked(cloned.PluginID)
		m.mutatePersistedPluginRegistrations(func(registrations map[string]PluginServerConfig) {
			registrations[cloned.PluginID] = cloned
		})
	})
}

// UpdatePluginServerAdminFields applies admin-owned fields without replacing
// plugin-owned registration identity. It reports false for a non-live entry.
func (m *ClientManager) UpdatePluginServerAdminFields(pluginID string, enabled bool, toolConfigs []ToolConfig) (PluginServerConfig, bool) {
	var (
		updated PluginServerConfig
		found   bool
	)
	m.updatePluginRegistry(pluginID, func() {
		updated, found = m.pluginServers[pluginID]
		if !found || m.pluginRegistered[pluginID] == 0 {
			found = false
			return
		}
		updated.Enabled = enabled
		updated.ToolConfigs = slices.Clone(toolConfigs)
		m.pluginServers[pluginID] = updated
	})
	return clonePluginServerConfig(updated), found
}

// UpdatePluginServer replaces a live registration and preserves the
// identity-change invalidation used by existing registry callers.
func (m *ClientManager) UpdatePluginServer(cfg PluginServerConfig) {
	cloned := clonePluginServerConfig(cfg)
	m.updatePluginRegistry(cloned.PluginID, func() {
		m.pluginServers[cloned.PluginID] = cloned
	})
}

// UnregisterPluginServer takes a plugin server out of service. The entry is
// kept as known, in memory and in the KV store, so the source plugin can be
// asked to register again: plugins also unregister when the server shuts down.
func (m *ClientManager) UnregisterPluginServer(pluginID string) {
	m.updatePluginRegistry(pluginID, func() {
		delete(m.pluginRegistered, pluginID)
	})
}

// markPluginRegisteredLocked makes pluginID live under a new registration
// number. Callers hold pluginServersMu.
func (m *ClientManager) markPluginRegisteredLocked(pluginID string) {
	m.registrations++
	m.pluginRegistered[pluginID] = m.registrations
}

// DropStoppedPluginServers takes live plugin servers out of service when the
// server reports that their source plugin is neither running nor starting,
// which covers plugins that stopped without unregistering. An entry that
// registered again after its status was read is kept, and a failed status
// lookup leaves the entry alone. It returns the plugin IDs taken out of
// service.
func (m *ClientManager) DropStoppedPluginServers() []string {
	if m.sourcePluginAPI == nil {
		return nil
	}

	m.pluginServersMu.RLock()
	live := maps.Clone(m.pluginRegistered)
	m.pluginServersMu.RUnlock()

	var dropped []string
	for pluginID, registration := range live {
		status, err := m.sourcePluginAPI.GetPluginStatus(pluginID)
		if err != nil {
			m.log.Debug("Unable to check plugin MCP server status", "plugin_id", pluginID, "error", err.Error())
			continue
		}
		if status != nil && (status.State == model.PluginStateRunning || status.State == model.PluginStateStarting) {
			continue
		}
		m.updatePluginRegistry(pluginID, func() {
			if m.pluginRegistered[pluginID] == registration {
				delete(m.pluginRegistered, pluginID)
				dropped = append(dropped, pluginID)
			}
		})
	}
	slices.Sort(dropped)
	return dropped
}

// PromoteKnownPluginServer makes a known plugin server live again without a
// new registration, applying the admin-owned fields from the current config.
// It is for source plugins built before they could be asked to register
// again, after they answered a probe. It reports false when pluginID is not a
// known, non-live entry.
func (m *ClientManager) PromoteKnownPluginServer(pluginID string) bool {
	promoted := false
	m.updatePluginRegistry(pluginID, func() {
		known, ok := m.pluginServers[pluginID]
		if !ok || m.pluginRegistered[pluginID] != 0 {
			return
		}
		for _, persisted := range m.config.PluginServers {
			if persisted.PluginID == pluginID {
				known = ApplyPersistedPluginServerFields(known, persisted)
				break
			}
		}
		m.pluginServers[pluginID] = known
		m.markPluginRegisteredLocked(pluginID)
		promoted = true
	})
	return promoted
}

// KnownPluginServers returns the known plugin servers that are not live,
// sorted by plugin ID.
func (m *ClientManager) KnownPluginServers() []PluginServerConfig {
	m.pluginServersMu.RLock()
	defer m.pluginServersMu.RUnlock()

	out := make([]PluginServerConfig, 0, len(m.pluginServers))
	for pluginID, cfg := range m.pluginServers {
		if m.pluginRegistered[pluginID] == 0 {
			out = append(out, clonePluginServerConfig(cfg))
		}
	}
	slices.SortFunc(out, func(a, b PluginServerConfig) int {
		return cmp.Compare(a.PluginID, b.PluginID)
	})
	return out
}

// updatePluginRegistry applies mutate to the plugin registry and drops every
// cached session for that origin when the change altered its connection
// identity. mutate runs under pluginServersMu and must not do network work;
// the detached sessions are closed after every lock is released.
func (m *ClientManager) updatePluginRegistry(pluginID string, mutate func()) {
	if m == nil || pluginID == "" {
		return
	}

	m.lifecycleMu.Lock()
	if m.closed {
		m.lifecycleMu.Unlock()
		return
	}

	m.pluginServersMu.Lock()
	if m.pluginServers == nil {
		m.pluginServers = make(map[string]PluginServerConfig)
	}
	if m.pluginRegistered == nil {
		m.pluginRegistered = make(map[string]uint64)
	}
	before := m.pluginIdentityLocked(pluginID)
	mutate()
	after := m.pluginIdentityLocked(pluginID)
	m.pluginServersMu.Unlock()

	var discarded []*Client
	if before != after {
		origin := config.PluginServerOrigin(pluginID)
		for _, userClients := range m.snapshotUserClients() {
			discarded = append(discarded, userClients.detachOrigins(origin)...)
		}
	}
	m.lifecycleMu.Unlock()
	closeDetachedClients(m.log, discarded)
}

func (m *ClientManager) snapshotUserClients() []*UserClients {
	m.clientsMu.RLock()
	defer m.clientsMu.RUnlock()
	if len(m.clients) == 0 {
		return nil
	}
	users := make([]*UserClients, 0, len(m.clients))
	for _, userClients := range m.clients {
		users = append(users, userClients)
	}
	return users
}

// ListPluginServers returns a stable snapshot of live-registered plugin MCP
// servers without holding the registry lock during caller work.
func (m *ClientManager) ListPluginServers() []PluginServerConfig {
	m.pluginServersMu.RLock()
	defer m.pluginServersMu.RUnlock()

	out := make([]PluginServerConfig, 0, len(m.pluginServers))
	for _, cfg := range m.pluginServers {
		if m.pluginRegistered[cfg.PluginID] == 0 {
			continue
		}
		out = append(out, clonePluginServerConfig(cfg))
	}
	slices.SortFunc(out, func(a, b PluginServerConfig) int {
		return cmp.Compare(a.PluginID, b.PluginID)
	})
	return out
}

// GetPluginServer returns a value-copy of the stored config for pluginID.
func (m *ClientManager) GetPluginServer(pluginID string) (PluginServerConfig, bool) {
	m.pluginServersMu.RLock()
	defer m.pluginServersMu.RUnlock()
	cfg, ok := m.pluginServers[pluginID]
	if !ok {
		return PluginServerConfig{}, false
	}
	return clonePluginServerConfig(cfg), true
}

// IsPluginRegistered reports whether an entry is live: the source plugin
// registered with this process or answered a probe.
func (m *ClientManager) IsPluginRegistered(pluginID string) bool {
	m.pluginServersMu.RLock()
	defer m.pluginServersMu.RUnlock()
	return m.pluginRegistered[pluginID] != 0
}

func (m *ClientManager) hydratePluginRegistrations() {
	m.pluginServersMu.Lock()
	defer m.pluginServersMu.Unlock()

	registrations, ok := m.loadPersistedPluginRegistrationsLocked()
	if !ok {
		return
	}

	verifyPluginStates := len(registrations) > 0
	var pluginStates map[string]*model.PluginState
	if verifyPluginStates {
		serverConfig := m.pluginAPI.Configuration.GetConfig()
		if serverConfig == nil {
			m.log.Warn("Unable to verify plugin states while restoring MCP registrations; keeping all registrations")
			verifyPluginStates = false
		} else {
			pluginStates = serverConfig.PluginSettings.PluginStates
		}
	}

	prunedPluginIDs := make([]string, 0)
	restored := 0
	for pluginID, cfg := range registrations {
		if verifyPluginStates {
			state := pluginStates[pluginID]
			if state == nil || !state.Enable {
				prunedPluginIDs = append(prunedPluginIDs, pluginID)
				continue
			}
		}

		// Known, not live: the source plugin may not be running yet, so it
		// must register again (or answer a probe) before it is connected.
		m.pluginServers[pluginID] = cfg
		restored++
	}

	if len(prunedPluginIDs) > 0 {
		m.mutatePersistedPluginRegistrations(func(registrations map[string]PluginServerConfig) {
			for _, pluginID := range prunedPluginIDs {
				delete(registrations, pluginID)
			}
		})
	}
	m.log.Debug("Restored known plugin MCP servers from KV store", "count", restored, "pruned", len(prunedPluginIDs))
}

func (m *ClientManager) mutatePersistedPluginRegistrations(update func(map[string]PluginServerConfig)) {
	if m.pluginAPI == nil {
		return
	}
	err := m.pluginAPI.KV.SetAtomicWithRetries(pluginRegistrationsKVKey, func(oldValue []byte) (any, error) {
		registrations := make(map[string]PluginServerConfig)
		if len(oldValue) > 0 {
			if err := json.Unmarshal(oldValue, &registrations); err != nil {
				return nil, fmt.Errorf("unmarshal plugin MCP registrations: %w", err)
			}
		}
		if registrations == nil {
			registrations = make(map[string]PluginServerConfig)
		}
		update(registrations)
		return registrations, nil
	})
	if err != nil {
		m.log.Error("Failed to persist plugin MCP registrations to KV store", "error", err)
	}
}

func (m *ClientManager) loadPersistedPluginRegistrationsLocked() (map[string]PluginServerConfig, bool) {
	var registrations map[string]PluginServerConfig
	if err := m.pluginAPI.KV.Get(pluginRegistrationsKVKey, &registrations); err != nil {
		m.log.Error("Failed to load plugin MCP registrations from KV store", "error", err)
		return nil, false
	}
	if registrations == nil {
		registrations = make(map[string]PluginServerConfig)
	}
	return registrations, true
}

// ApplyPersistedPluginServerFields overlays admin-owned persisted fields
// (Enabled, ToolConfigs, ID) onto a live registration. Name, Path,
// ExposeExternal, and DefaultToolPolicies remain plugin-owned.
func ApplyPersistedPluginServerFields(live, persisted PluginServerConfig) PluginServerConfig {
	live = clonePluginServerConfig(live)
	live.Enabled = persisted.Enabled
	live.ToolConfigs = slices.Clone(persisted.ToolConfigs)
	if persisted.ID != "" {
		live.ID = persisted.ID
	}
	return live
}

// syncPluginServersFromConfig merges persisted admin-owned plugin-server fields
// onto live-registered entries only. Config-only orphan rows keep their
// identity/policy in config but never become runtime registry members —
// hydratePluginRegistrations (KV) and RegisterPluginServer own membership.
// Callers must not hold pluginServersMu.
func (m *ClientManager) syncPluginServersFromConfig(cfg Config) {
	m.pluginServersMu.Lock()
	defer m.pluginServersMu.Unlock()

	for _, persisted := range cfg.PluginServers {
		if persisted.PluginID == "" {
			continue
		}
		existing, ok := m.pluginServers[persisted.PluginID]
		if !ok || m.pluginRegistered[persisted.PluginID] == 0 {
			continue
		}
		m.pluginServers[persisted.PluginID] = ApplyPersistedPluginServerFields(existing, persisted)
	}
}

func (m *ClientManager) DiscoverPluginServerTools(ctx context.Context, userID string, cfg PluginServerConfig) ([]ToolInfo, error) {
	return DiscoverPluginServerTools(ctx, userID, cfg, m.sourcePluginAPI, m.log)
}

// filterToolsByConfig filters raw discovered tools against admin-configured
// policies. Result is ordered by configured server order, then by tool name.
// The embedded server falls back to the vetted seed when ToolConfigs is empty.
// Plugin-registered servers flow through via synthetic ServerConfig entries
// keyed by "plugin://<pluginID>".
func filterToolsByConfig(rawTools []llm.Tool, cfg Config, embeddedClient *EmbeddedServerClient, pluginServers []PluginServerConfig) []llm.Tool {
	return filterToolsByConfigWithOptions(rawTools, cfg, embeddedClient, pluginServers, false)
}

func filterToolsByConfigWithOptions(rawTools []llm.Tool, cfg Config, embeddedClient *EmbeddedServerClient, pluginServers []PluginServerConfig, includeDisabled bool) []llm.Tool {
	serverByOrigin := make(map[string]*ServerConfig, len(cfg.Servers)+len(pluginServers)+1)
	serverOrder := make([]string, 0, len(cfg.Servers)+len(pluginServers)+1)

	for i := range cfg.Servers {
		s := &cfg.Servers[i]
		if !s.Enabled {
			continue
		}
		serverByOrigin[s.BaseURL] = s
		serverOrder = append(serverOrder, s.BaseURL)
	}

	if embeddedClient != nil {
		embeddedCfg := &ServerConfig{
			Name:    EmbeddedServerName,
			Enabled: true,
			BaseURL: EmbeddedClientKey,
		}
		// Persisted tool configs override the vetted seed.
		if len(cfg.EmbeddedServer.ToolConfigs) > 0 {
			embeddedCfg.ToolConfigs = cfg.EmbeddedServer.ToolConfigs
		} else {
			embeddedCfg.ToolConfigs = SeedVettedToolConfigs(EmbeddedClientKey)
		}
		serverByOrigin[EmbeddedClientKey] = embeddedCfg
		serverOrder = append(serverOrder, EmbeddedClientKey)
	}

	for _, ps := range pluginServers {
		if !ps.Enabled {
			continue
		}
		origin := config.PluginServerOrigin(ps.PluginID)
		serverByOrigin[origin] = &ServerConfig{
			Name:        ps.Name,
			Enabled:     true,
			BaseURL:     origin,
			ToolConfigs: ps.ToolConfigs,
		}
		serverOrder = append(serverOrder, origin)
	}

	toolsByOrigin := make(map[string][]llm.Tool, len(rawTools))
	for _, t := range rawTools {
		toolsByOrigin[t.ServerOrigin] = append(toolsByOrigin[t.ServerOrigin], t)
	}

	var result []llm.Tool
	for _, origin := range serverOrder {
		sc, ok := serverByOrigin[origin]
		if !ok {
			continue
		}

		tools, hasTool := toolsByOrigin[origin]
		if !hasTool {
			continue
		}

		var filtered []llm.Tool
		for _, t := range tools {
			if !includeDisabled {
				_, enabled := sc.GetToolPolicy(ToolPolicyLookupName(sc, t.Name))
				if !enabled {
					continue
				}
			}
			filtered = append(filtered, t)
		}

		// Sort for deterministic output.
		slices.SortFunc(filtered, func(a, b llm.Tool) int {
			return cmp.Compare(a.Name, b.Name)
		})

		result = append(result, filtered...)
	}

	return result
}
