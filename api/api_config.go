// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
)

func normalizeAdminConfig(cfg config.Config) config.Config {
	cfg.MCP.Enabled = true
	// The runtime no longer reads embeddedServer.enabled, but older plugin
	// versions do; keep saving true so they stay correct during a rolling
	// upgrade or downgrade.
	cfg.MCP.EmbeddedServer.Enabled = true

	for i := range cfg.Services {
		if cfg.Services[i].Type == llm.ServiceTypeOpenAI {
			cfg.Services[i].UseResponsesAPI = true
		}
	}

	return cfg
}

// configErrorInvalidLinkDomains: the allowedLinkDomains setting has an entry
// that is not a valid hostname.
const configErrorInvalidLinkDomains agentErrorCode = "invalid_allowed_link_domains"

// configErrorUnresolvedCredentials: a credential field holds the mask and no
// stored credential stands behind it.
const configErrorUnresolvedCredentials agentErrorCode = "unresolved_credentials"

// configErrorInvalidDictation: dictation is enabled without a supported
// transcription service or a model.
const configErrorInvalidDictation agentErrorCode = "invalid_dictation"

// configErrorBotsReadOnly: the request sends a legacy configuration bot list
// other than the stored one. Agents are managed through the agent API.
const configErrorBotsReadOnly agentErrorCode = "bots_read_only"

var errConfigBotsReadOnly = errors.New("the bots list can't be changed through the plugin configuration; manage agents on the Agents page or through the agent API")

// legacyBotsUnchanged reports whether requested is the stored legacy bot list
// as GET /admin/config returns it. The stored side has its credentials masked,
// and the request's are not restored first, so a credential sent in plain text
// is a change whether or not it matches the stored one. Empty lists and
// objects count as null, so a list that GET omitted or a client turned from
// empty into null still matches.
func legacyBotsUnchanged(requested, stored []llm.BotConfig) (bool, error) {
	got, err := jsonWithEmptyAsNull(requested)
	if err != nil {
		return false, err
	}
	want, err := jsonWithEmptyAsNull(config.RedactSecrets(config.Config{Bots: stored}).Bots)
	if err != nil {
		return false, err
	}
	return reflect.DeepEqual(got, want), nil
}

// jsonWithEmptyAsNull decodes the JSON form of v with every empty list or
// object replaced by null.
func jsonWithEmptyAsNull(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	return emptyAsNull(decoded), nil
}

func emptyAsNull(v any) any {
	switch t := v.(type) {
	case []any:
		if len(t) == 0 {
			return nil
		}
		for i := range t {
			t[i] = emptyAsNull(t[i])
		}
	case map[string]any:
		if len(t) == 0 {
			return nil
		}
		for k, child := range t {
			t[k] = emptyAsNull(child)
		}
	}
	return v
}

// validateServiceStructuredOutputPolicies rejects a service whose
// structured-output policy is not a value the runtime understands. Persisting a
// typo would take every agent on that service offline (EnsureBots skips an
// invalid service) and 404 every LLM Bridge call to it, while the admin UI
// still renders the unrecognized value as "Auto".
func validateServiceStructuredOutputPolicies(cfg config.Config) error {
	for _, svc := range cfg.Services {
		if llm.IsValidStructuredOutputPolicy(svc.StructuredOutputPolicy) {
			continue
		}
		return fmt.Errorf("service %q has an unrecognized structuredOutputPolicy %q: accepted values are %q, %q, %q, or empty for the default",
			svc.ID, svc.StructuredOutputPolicy,
			llm.StructuredOutputPolicyAuto, llm.StructuredOutputPolicyNative, llm.StructuredOutputPolicyPromptFallback)
	}
	return nil
}

// mintEmptyAdminIDs assigns a stable ID to every service and MCP server
// (external, embedded, plugin) that arrived without one. Empty IDs are
// creates; this runs on write only so GET cannot invent unpersisted identities.
func mintEmptyAdminIDs(cfg config.Config) config.Config {
	for i := range cfg.Services {
		if cfg.Services[i].ID == "" {
			cfg.Services[i].ID = model.NewId()
		}
	}
	for i := range cfg.MCP.Servers {
		if cfg.MCP.Servers[i].ID == "" {
			cfg.MCP.Servers[i].ID = model.NewId()
		}
	}
	if cfg.MCP.EmbeddedServer.ID == "" {
		cfg.MCP.EmbeddedServer.ID = model.NewId()
	}
	for i := range cfg.MCP.PluginServers {
		if cfg.MCP.PluginServers[i].ID == "" {
			cfg.MCP.PluginServers[i].ID = model.NewId()
		}
	}
	return cfg
}

// handleGetConfig returns the current plugin configuration from the database.
// GET /admin/config
func (a *API) handleGetConfig(c *gin.Context) {
	cfg, err := a.configStore.GetConfig()
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to get config: %w", err))
		return
	}

	if cfg == nil {
		c.JSON(http.StatusOK, normalizeAdminConfig(config.Config{
			Services: []llm.ServiceConfig{},
			Bots:     []llm.BotConfig{},
			MCP: mcp.Config{
				Enabled: true,
				Servers: []mcp.ServerConfig{},
				EmbeddedServer: mcp.EmbeddedServerConfig{
					Enabled: true,
				},
			},
			WebSearch: config.WebSearchConfig{
				DomainDenylist: []string{},
			},
		}))
		return
	}

	// Clone before normalizeAdminConfig: it mutates Services (e.g. UseResponsesAPI); the store
	// pointer may alias the in-memory cached config, and GET must not mutate shared state.
	c.JSON(http.StatusOK, adminConfigResponse(normalizeAdminConfig(*cfg.Clone())))
}

// adminConfigResponse shapes a configuration for the admin console. Credentials
// are masked; the console sends the mask back unchanged for the ones it does not
// edit. Nobody gets the delegation lists, which have their own system admin
// route.
func adminConfigResponse(cfg config.Config) config.Config {
	cfg = config.RedactSecrets(cfg)
	cfg.SettingsAccess = nil
	return cfg
}

// handleSaveConfig saves a new plugin configuration to the database,
// updates the in-memory configuration, and notifies other cluster nodes.
// It responds with the normalized saved config, credentials masked as in GET,
// so clients can adopt server-minted service/MCP server IDs without a refetch.
// PUT /admin/config
func (a *API) handleSaveConfig(c *gin.Context) {
	var cfg config.Config
	if err := c.BindJSON(&cfg); err != nil {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}

	// Names key per-user clients and OAuth grants, while URLs key the shared
	// tools cache, so duplicate names or endpoints cannot be persisted.
	if err := cfg.MCP.Validate(); err != nil {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid MCP configuration: %w", err))
		return
	}

	if err := validateServiceStructuredOutputPolicies(cfg); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	// Invalid entries would silently match nothing at runtime, so reject them
	// with a code the System Console can show to the admin. The allowlist is
	// ignored (and its field hidden) while links are disabled, so it is only
	// validated when it can take effect.
	if cfg.AllowUnsafeLinks {
		if _, invalid := config.ParseLinkDomains(cfg.AllowedLinkDomains); len(invalid) > 0 {
			abortAgentRequestWithCode(c, http.StatusBadRequest, configErrorInvalidLinkDomains,
				fmt.Errorf("allowedLinkDomains has entries that are not valid hostnames: %q", invalid))
			return
		}
	}

	if err := cfg.ValidateAgentReferences(); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	if cfg.AgentVersionsToKeep < 0 {
		c.AbortWithError(http.StatusBadRequest, errors.New("agentVersionsToKeep must be 0 (keep every version) or more"))
		return
	}
	resolvedAgentNames := a.resolveAgentReferenceUsernames(cfg)

	// Read-previous → identity checks → mint empty IDs → save runs atomically
	// under the config advisory lock. Duplicate IDs and embedded ID mismatch
	// abort with 409. Empty list-item IDs represent creates and receive fresh
	// IDs; they never reclaim an existing identity by name or origin.
	var changedKeys []string
	var prevServers []config.MCPServerConfig
	outcome, err := a.configStore.UpdateConfigWithOutcome(func(prev *config.Config) (config.Config, error) {
		var prevBots []llm.BotConfig
		if prev != nil {
			prevBots = prev.Bots
		}
		// Legacy file bots are live agents that the activation migration moves
		// to the agents table. A save may omit the list, send it empty or send
		// it back unchanged, and always keeps the stored one: a bot written here
		// would skip the agent API's checks. This runs before the request's
		// credentials are restored, so the answer never confirms a credential.
		if len(cfg.Bots) > 0 {
			unchanged, err := legacyBotsUnchanged(cfg.Bots, prevBots)
			if err != nil {
				return config.Config{}, fmt.Errorf("failed to compare the bots list: %w", err)
			}
			if !unchanged {
				return config.Config{}, errConfigBotsReadOnly
			}
		}

		// A masked credential means "keep the stored one"; any other value is what
		// the admin typed, including an empty one that clears it.
		restored := config.RestoreSecrets(cfg, prev)
		if fields := config.MaskedCredentialFields(restored); len(fields) > 0 {
			return config.Config{}, fmt.Errorf("%w: %s", config.ErrUnresolvedSecret, strings.Join(fields, ", "))
		}
		next := config.ReconcileAgentReferences(prev, restored)
		next, _ = next.MigrateAgentReferences(resolvedAgentNames)
		if err := config.ValidateServiceIDUniqueness(next.Services); err != nil {
			return config.Config{}, err
		}
		var prevMCP config.MCPConfig
		if prev != nil {
			prevMCP = prev.MCP
		}
		prevServers = append([]config.MCPServerConfig(nil), prevMCP.Servers...)
		reconciledMCP, reconcileErr := config.ReconcileMCPConfigIDs(next.MCP, prevMCP)
		if reconcileErr != nil {
			return config.Config{}, reconcileErr
		}
		next.MCP = reconciledMCP
		normalized := mintEmptyAdminIDs(normalizeAdminConfig(next))
		// The delegation lists change only through their own route.
		normalized.SettingsAccess = nil
		if prev != nil {
			normalized.SettingsAccess = prev.SettingsAccess
		}
		normalized.Bots = slices.Clone(prevBots)
		if remaps := mcp.ServerURLRemaps(prevServers, normalized.MCP.Servers); len(remaps) > 0 {
			for i := range normalized.Bots {
				if remapped, changed := llm.RemapEnabledMCPTools(normalized.Bots[i].EnabledMCPTools, remaps); changed {
					normalized.Bots[i].EnabledMCPTools = remapped
				}
			}
		}
		if err := normalized.ValidateDictation(); err != nil {
			return config.Config{}, err
		}
		if err := config.ValidateLicenseTransition(prev, normalized, a.licenseChecker, vettedDefaultToolPolicy); err != nil {
			return config.Config{}, err
		}
		changedKeys = audit.ChangedJSONKeys(prev, normalized)
		return normalized, nil
	})
	switch {
	case errors.Is(err, enterprise.ErrNotLicensed):
		abortNotLicensed(c, err)
		return
	case errors.Is(err, config.ErrUnresolvedSecret):
		// The mask is not a credential and has nothing stored to stand for, e.g. a
		// System Console page left open across an upgrade or another admin's change.
		abortAgentRequestWithCode(c, http.StatusBadRequest, configErrorUnresolvedCredentials,
			fmt.Errorf("the configuration was not saved because these credentials hold a mask with no stored value to restore: %s. Reload the System Console to load the current configuration, then re-enter them", strings.TrimPrefix(err.Error(), config.ErrUnresolvedSecret.Error()+": ")))
		return
	case errors.Is(err, config.ErrServiceIDConflict), errors.Is(err, config.ErrMCPServerIDConflict):
		// Duplicate payload IDs, or an embedded server ID that does not match storage.
		c.AbortWithError(http.StatusConflict, fmt.Errorf("configuration payload has duplicate service or MCP server IDs, or an embedded server ID that does not match the stored identity: %w", err))
		return
	case errors.Is(err, errConfigBotsReadOnly):
		abortAgentRequestWithCode(c, http.StatusBadRequest, configErrorBotsReadOnly, err)
		return
	case errors.Is(err, config.ErrInvalidDictationConfig):
		abortAgentRequestWithCode(c, http.StatusBadRequest, configErrorInvalidDictation, err)
		return
	case errors.Is(err, store.ErrLegacyUUIDServiceID):
		// After the ABAC ID migration, a dashed UUID is an invalid service ID format.
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid service ID format: %w", err))
		return
	case err != nil:
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to save config: %w", err))
		return
	}

	saved := outcome.Config
	remappedAgentIDs := outcome.RemappedAgentIDs

	// From here on the config HAS changed in the database. If a later step
	// fails (cluster notify), the audit record's fail status would otherwise
	// hide a real mutation — mark it explicitly.
	audit.AddParam(auditRec(c), "changed_keys", changedKeys)
	audit.AddParam(auditRec(c), "persisted", true)

	if a.bots != nil {
		for _, username := range saved.LegacyAgentReferences() {
			a.pluginAPI.Log.Warn("Saved agent setting selects an agent by username: no agent account holds it", "username", username)
		}
	}

	// DB-backed agents whose EnabledMCPTools referenced an edited server's old
	// URL were remapped atomically inside UpdateConfigWithOutcome under the
	// config save advisory lock. Record the affected server and agent IDs in
	// the audit trail, update local runtime config, notify peers, and refresh
	// each remapped agent individually.
	urlRemaps := config.MCPServerURLRemaps(prevServers, saved.MCP.Servers)
	recordMCPURLRemapAudit(c, urlRemaps, remappedAgentIDs)

	a.configUpdater.Update(&saved)

	notifyErr := a.clusterNotifier.PublishConfigUpdate()

	a.refreshRemappedMCPAgents(remappedAgentIDs, notifyErr == nil)

	// Remove saved sign-ins the change orphaned or that were issued for a
	// server's old origin. Grants are only used by the server they were
	// issued for (its origin and configuration ID; see
	// mcp.OAuthManager.loadGrantForServer), so this removes what the change
	// made unusable rather than guarding against misuse. It runs after the
	// change is applied so a slow sweep never delays that.
	a.clearMCPServerOAuthState(c, prevServers, saved.MCP.Servers)
	a.remapMCPUserPreferences(c, urlRemaps)

	if notifyErr != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to notify cluster of config update: %w", notifyErr))
		return
	}

	c.JSON(http.StatusOK, adminConfigResponse(saved))
}

func recordMCPURLRemapAudit(c *gin.Context, remaps []config.MCPServerURLRemap, remappedAgentIDs []string) {
	if len(remaps) > 0 {
		serverIDs := make([]string, 0, len(remaps))
		for _, r := range remaps {
			if r.ServerID != "" && !slices.Contains(serverIDs, r.ServerID) {
				serverIDs = append(serverIDs, r.ServerID)
			}
		}
		if len(serverIDs) > 0 {
			audit.AddParam(auditRec(c), audit.KeyMCPURLRemappedServerIDs, audit.TruncateIDs(serverIDs))
		}
	}
	if len(remappedAgentIDs) > 0 {
		audit.AddParam(auditRec(c), audit.KeyMCPURLRemappedAgentIDs, audit.TruncateIDs(remappedAgentIDs))
	}
}

// refreshRemappedMCPAgents refreshes each DB-backed agent whose EnabledMCPTools
// was atomically remapped inside UpdateConfigWithOutcome, locally via
// RefreshAgent and (when publishPeers is true) across HA peers via
// PublishAgentUpdate(agentID), so a failing unrelated agent in EnsureBots
// cannot leave remapped allowlists stale. Peer notification is skipped when
// PublishConfigUpdate failed so peers do not reload remapped allowlists
// against a stale in-memory MCP config.
func (a *API) refreshRemappedMCPAgents(agentIDs []string, publishPeers bool) {
	if len(agentIDs) == 0 {
		return
	}

	if a.bots != nil {
		for _, id := range agentIDs {
			if err := a.bots.RefreshAgent(id); err != nil && a.pluginAPI != nil {
				a.pluginAPI.Log.Warn("Failed to refresh agent after MCP server URL remap", "agent_id", id, "error", err)
			}
		}
	}

	if publishPeers && a.clusterAgentNotifier != nil {
		for _, id := range agentIDs {
			if err := a.clusterAgentNotifier.PublishAgentUpdate(id); err != nil && a.pluginAPI != nil {
				a.pluginAPI.Log.Warn("Failed to publish agent update after MCP server URL remap", "agent_id", id, "error", err)
			}
		}
	}

	if a.mmClient != nil {
		a.mmClient.PublishWebSocketEvent(WebsocketEventBotsInvalidate, map[string]any{}, &model.WebsocketBroadcast{})
	}
}

// remapMCPUserPreferences updates per-user disabled MCP server preferences in
// KV so same-origin URL edits (such as adding or removing a query string) keep
// users' existing provider toggles pointing at the edited server. It resolves
// each edited server's latest saved URL from configStore so concurrent edits
// (for example A->B racing with B->C) converge on the final URL.
func (a *API) remapMCPUserPreferences(c *gin.Context, remaps []config.MCPServerURLRemap) {
	if len(remaps) == 0 || a.pluginAPI == nil {
		return
	}
	var loadServers func() ([]mcp.ServerConfig, error)
	if a.configStore != nil {
		loadServers = func() ([]mcp.ServerConfig, error) {
			cfg, err := a.configStore.GetConfig()
			if err != nil {
				return nil, err
			}
			if cfg == nil {
				return nil, nil
			}
			return cfg.MCP.Servers, nil
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), mcpSignInClearTimeout)
	defer cancel()
	updated, err := mcp.RemapUserPreferencesConverging(ctx, &a.pluginAPI.KV, remaps, loadServers)
	if err != nil {
		a.pluginAPI.Log.Warn("Failed to remap per-user MCP provider preferences after server URL change", "updated", updated, "error", err)
		audit.AddParam(auditRec(c), audit.KeyMCPPrefsRemapFailed, true)
		return
	}
	if updated > 0 {
		a.pluginAPI.Log.Info("Remapped per-user MCP provider preferences after server URL change", "updated", updated)
	}
}

// clearMCPServerOAuthState deletes users' stored OAuth state for remote MCP
// servers that a configuration change deleted, renamed, moved to another
// origin, or added under a name an earlier server used (see
// mcp.OAuthStateToClear). The audit record carries the IDs of those servers.
//
// The configuration is already saved, so the sweep is not tied to the request:
// an admin closing the page must not stop it halfway. A failure is logged and
// marked in the audit record. It leaves unusable grants behind rather than
// letting one reach another server: a grant is only used by a server with the
// origin and configuration ID it was issued for. The exception is a grant
// saved before grants recorded a configuration ID: it is bound to the ID of
// whichever server holds its name when it is first used, so deleting a server
// and adding another under the same name at the same origin relies on this
// sweep to remove such grants.
func (a *API) clearMCPServerOAuthState(c *gin.Context, prev, next []config.MCPServerConfig) {
	clears := mcp.OAuthStateToClear(prev, next)
	if len(clears) == 0 {
		return
	}
	names := make([]string, 0, len(clears))
	serverIDs := make([]string, 0, len(clears))
	for _, entry := range clears {
		names = append(names, entry.Name)
		if entry.ServerID != "" && !slices.Contains(serverIDs, entry.ServerID) {
			serverIDs = append(serverIDs, entry.ServerID)
		}
	}
	audit.AddParam(auditRec(c), audit.KeyMCPSignInsClearedServerIDs, audit.TruncateIDs(serverIDs))

	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), mcpSignInClearTimeout)
	defer cancel()
	deleted, err := mcp.ClearServerOAuthState(ctx, &a.pluginAPI.KV, names)
	if err != nil {
		a.pluginAPI.Log.Warn("Failed to remove saved MCP sign-ins after a configuration change; they can no longer be used with the changed servers", "server_ids", serverIDs, "deleted", deleted, "error", err)
		audit.AddParam(auditRec(c), audit.KeyMCPSignInsClearFailed, true)
		return
	}
	if deleted > 0 {
		a.pluginAPI.Log.Info("Removed saved MCP sign-ins after a configuration change", "server_ids", serverIDs, "deleted", deleted)
	}
}

// mcpSignInClearTimeout bounds the sweep of saved MCP sign-ins after a
// configuration change. It is a variable only so tests can shorten it.
var mcpSignInClearTimeout = 2 * time.Minute

// vettedDefaultToolPolicy returns the vetted default policy the System Console
// seeds for a tool on a server, so seeded defaults are not treated as an
// admin-authored tool approval policy by the license gate.
func vettedDefaultToolPolicy(serverBaseURL, toolName string) string {
	baseURL := serverBaseURL
	if baseURL == config.MCPEmbeddedServerOrigin {
		baseURL = mcp.EmbeddedClientKey
	}
	for _, tc := range mcp.SeedVettedToolConfigs(baseURL) {
		if tc.Name == toolName {
			return tc.Policy
		}
	}
	return ""
}

// resolveAgentReferenceUsernames resolves the legacy usernames cfg sets to bot
// user IDs, outside the config transaction. A name set beside an ID is
// resolved too: reconciling with the stored config can keep the name instead.
func (a *API) resolveAgentReferenceUsernames(cfg config.Config) map[string]string {
	if a.bots == nil {
		return nil
	}
	var usernames []string
	for _, username := range []string{cfg.DefaultBotName, cfg.TranscriptGenerator} {
		if username != "" {
			usernames = append(usernames, username)
		}
	}
	resolved, _ := bots.ResolveAgentUsernames(a.bots, usernames)
	return resolved
}
