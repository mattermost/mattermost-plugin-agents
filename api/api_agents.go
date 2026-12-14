// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/bifrost"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

var validUsernameRe = regexp.MustCompile(`^[a-z][a-z0-9._-]*$`)

var errInvalidAgentUsername = errors.New("invalid username: must start with a lowercase letter and contain only lowercase letters, numbers, dots, hyphens, or underscores")

// errNoAgentConfigReferences aborts the config update when no setting references the agent.
var errNoAgentConfigReferences = errors.New("no setting references the agent")

// errServiceAccountAuthRequiresAdmin is returned when a caller who is neither a
// system admin nor a read/write settings delegate (canManageServiceAccounts)
// tries to save an agent with the service account flag on.
var errServiceAccountAuthRequiresAdmin = errors.New("only system administrators and people with read and write access to the Agents settings can save an agent with service account authentication enabled; turn the setting off to make other changes")

var errAgentModified = errors.New("the agent was changed by someone else; reload it and try again")

// WebsocketEventBotsInvalidate is the event name for PublishWebSocketEvent (webapp: custom_mattermost-ai_<name>).
const WebsocketEventBotsInvalidate = "bots_invalidate"

// WebsocketEventMCPConnectionUpdated is the event name for user-scoped MCP OAuth connection updates (webapp: custom_mattermost-ai_<name>).
const WebsocketEventMCPConnectionUpdated = "mcp_connection_updated"

// MaxAgentRequestBodyBytes caps agent create/update JSON bodies. It must comfortably
// exceed the worst-case encoded size of llm.MaxCustomInstructionsRunes plus the
// remaining payload.
const MaxAgentRequestBodyBytes = 2 << 20 // 2 MiB

// maxAvatarRequestBodyBytes caps agent avatar upload bodies: the 10 MB image
// plus room for the multipart framing.
const maxAvatarRequestBodyBytes = 11 << 20

// agentErrorResponse is the JSON body returned for failed agent requests. The
// webapp surfaces Error directly to the user, so the message must be
// human-readable and actionable.
type agentErrorResponse struct {
	Error string `json:"error"`
	// Code, when set, identifies the error so the webapp can show a translated
	// message instead of Error.
	Code agentErrorCode `json:"code,omitempty"`
}

// agentErrorCode identifies an agent request error the webapp localizes.
type agentErrorCode string

const (
	// agentErrorUsernameTaken: another account holds the agent's username (or
	// the email derived from it).
	agentErrorUsernameTaken agentErrorCode = "username_taken"
	// agentErrorUsernameHeldByDeactivatedBot: a deactivated bot holds the
	// username; permanently deleting it frees the name.
	agentErrorUsernameHeldByDeactivatedBot agentErrorCode = "username_held_by_deactivated_bot"
	// agentErrorAgentModified: the agent changed after the request loaded it.
	agentErrorAgentModified agentErrorCode = "agent_modified"
)

// statusForAccessErr: policy denials are 403; saving as attribute-based without ABAC is 400.
func statusForAccessErr(err error) int {
	switch {
	case errors.Is(err, accesscontrol.ErrAccessDenied):
		return http.StatusForbidden
	case errors.Is(err, accesscontrol.ErrABACUnavailable):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

// abortAgentRequest writes a JSON error response with the given status code so
// the webapp can surface the message instead of falling back to a generic
// "Failed to save agent. Please try again." The error is also recorded on the
// gin context so ginlogger captures it server-side.
func abortAgentRequest(c *gin.Context, status int, err error) {
	_ = c.Error(err)
	publicMsg := err.Error()
	if status >= http.StatusInternalServerError {
		publicMsg = "internal server error"
	}
	c.AbortWithStatusJSON(status, agentErrorResponse{Error: publicMsg})
}

// abortAgentRequestWithCode is abortAgentRequest for a client error the webapp
// localizes by code.
func abortAgentRequestWithCode(c *gin.Context, status int, code agentErrorCode, err error) {
	_ = c.Error(err)
	c.AbortWithStatusJSON(status, agentErrorResponse{Error: err.Error(), Code: code})
}

// AgentRequestFields are the request fields common to agent create and update.
// Field values are stored as given (no server-side fill-in). MCP tool access is
// controlled by two independent fields:
//   - autoEnableNewMCPTools=true gives the agent every currently configured MCP tool and any added later.
//   - Otherwise, the agent gets only the tools listed in enabledMCPTools (empty/missing = no MCP tools).
type AgentRequestFields struct {
	DisplayName           string               `json:"displayName" binding:"required"`
	ServiceID             string               `json:"serviceID" binding:"required"`
	CustomInstructions    string               `json:"customInstructions"`
	ChannelAccessLevel    int                  `json:"channelAccessLevel"`
	ChannelIDs            []string             `json:"channelIDs"`
	UserAccessLevel       int                  `json:"userAccessLevel"`
	UserIDs               []string             `json:"userIDs"`
	TeamIDs               []string             `json:"teamIDs"`
	AdminUserIDs          []string             `json:"adminUserIDs"`
	EnabledMCPTools       []llm.EnabledMCPTool `json:"enabledMCPTools"`
	AutoEnableNewMCPTools bool                 `json:"autoEnableNewMCPTools"`
	MCPDynamicToolLoading bool                 `json:"mcpDynamicToolLoading"`
	UseServiceAccountAuth bool                 `json:"useServiceAccountAuth"`
	ScopedChannelMode     bool                 `json:"scopedChannelMode"`
	ScopedExtraChannelIDs []string             `json:"scopedExtraChannelIDs"`
	Model                 string               `json:"model"`
	EnableVision          bool                 `json:"enableVision"`
	DisableTools          bool                 `json:"disableTools"`
	EnabledNativeTools    []string             `json:"enabledNativeTools"`
	ReasoningEnabled      bool                 `json:"reasoningEnabled"`
	ReasoningEffort       string               `json:"reasoningEffort"`
	ThinkingBudget        int                  `json:"thinkingBudget"`
	// StructuredOutputEnabled is deprecated: it is accepted and persisted for
	// compatibility with existing callers, but ignored at runtime. Structured
	// output is a per-service policy (ServiceConfig.StructuredOutputPolicy).
	StructuredOutputEnabled bool             `json:"structuredOutputEnabled"`
	MaxToolTurns            int              `json:"maxToolTurns"`
	Skills                  llm.SkillsConfig `json:"skills"`
}

// applyTo overwrites the request-controlled fields on cfg.
func (r AgentRequestFields) applyTo(cfg *llm.BotConfig) {
	cfg.DisplayName = r.DisplayName
	cfg.ServiceID = r.ServiceID
	cfg.CustomInstructions = r.CustomInstructions
	cfg.ChannelAccessLevel = llm.ChannelAccessLevel(r.ChannelAccessLevel)
	cfg.ChannelIDs = r.ChannelIDs
	cfg.UserAccessLevel = llm.UserAccessLevel(r.UserAccessLevel)
	cfg.UserIDs = r.UserIDs
	cfg.TeamIDs = r.TeamIDs
	cfg.AdminUserIDs = r.AdminUserIDs
	cfg.EnabledMCPTools = r.EnabledMCPTools
	cfg.AutoEnableNewMCPTools = r.AutoEnableNewMCPTools
	cfg.MCPDynamicToolLoading = r.MCPDynamicToolLoading
	cfg.UseServiceAccountAuth = r.UseServiceAccountAuth
	cfg.ScopedChannelMode = r.ScopedChannelMode
	cfg.ScopedExtraChannelIDs = r.ScopedExtraChannelIDs
	// Scoped channel mode builds on service account auth. Clearing it with
	// the mode means it cannot be staged while off and activate later.
	if !cfg.UseServiceAccountAuth {
		cfg.ScopedChannelMode = false
		cfg.ScopedExtraChannelIDs = nil
	}
	cfg.Model = r.Model
	cfg.EnableVision = r.EnableVision
	cfg.DisableTools = r.DisableTools
	cfg.EnabledNativeTools = r.EnabledNativeTools
	cfg.ReasoningEnabled = r.ReasoningEnabled
	cfg.ReasoningEffort = r.ReasoningEffort
	cfg.ThinkingBudget = r.ThinkingBudget
	// Persisted verbatim so existing callers keep round-tripping; the runtime
	// reads ServiceConfig.StructuredOutputPolicy instead.
	cfg.StructuredOutputEnabled = r.StructuredOutputEnabled //nolint:staticcheck
	cfg.MaxToolTurns = r.MaxToolTurns
	cfg.Skills = r.Skills
}

// CreateAgentRequest is the JSON body for POST /agents.
type CreateAgentRequest struct {
	AgentRequestFields
	Username string `json:"username" binding:"required"`
}

// UpdateAgentRequest is the JSON body for PUT /agents/:agentid (full document replace, same shape as create).
// Omitting username keeps the current one. When updateAt is non-zero, the save
// succeeds only if the stored agent still has that UpdateAt.
type UpdateAgentRequest struct {
	AgentRequestFields
	Username string `json:"username"`
	UpdateAt int64  `json:"updateAt"`

	usernameProvided bool
}

func (r *UpdateAgentRequest) UnmarshalJSON(data []byte) error {
	type alias UpdateAgentRequest
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	_, usernameProvided := raw["username"]
	*r = UpdateAgentRequest(decoded)
	r.usernameProvided = usernameProvided
	return nil
}

// ServiceInfo is a client-safe view of an AI service (no secrets).
type ServiceInfo struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Type             string `json:"type"`
	DefaultModel     string `json:"defaultModel"`
	OutputTokenLimit int    `json:"outputTokenLimit"`
	UseResponsesAPI  bool   `json:"useResponsesAPI"`
}

// AgentActiveCountHeader is returned on GET /agents when agents are capped so the
// webapp can gate creation against the server-wide combined pool (not the
// access-filtered list).
const AgentActiveCountHeader = "X-Agent-Active-Count"

func (a *API) pluginConfigOrEmpty() *config.Config {
	if a.configStore == nil {
		return &config.Config{}
	}
	cfg, err := a.configStore.GetConfig()
	if err != nil || cfg == nil {
		return &config.Config{}
	}
	return cfg
}

// agentPoolStatus classifies the combined agent pool (stored
// configuration-file bots and dbAgents) at the current license level with the
// same rule the runtime uses to choose which agents run.
func (a *API) agentPoolStatus(dbAgents []*llm.BotConfig) ([]llm.BotConfig, []config.AgentInactiveReason, error) {
	cfg := &config.Config{}
	if a.configStore != nil {
		stored, err := a.configStore.GetConfig()
		if err != nil {
			return nil, nil, err
		}
		if stored != nil {
			cfg = stored
		}
	}
	pool := config.AgentPool(cfg.Bots, dbAgents)
	return pool, config.AgentInactiveReasons(cfg.Services, pool, a.licenseChecker.Level()), nil
}

// licensedAgentPoolCount counts the agents that take a slot in the agent cap:
// active agents plus those waiting for a slot. Agents whose LLM service is
// missing, incomplete or inactive at the current level are not counted, so
// they never block creating one that works.
func licensedAgentPoolCount(reasons []config.AgentInactiveReason) int {
	n := 0
	for _, reason := range reasons {
		if reason == config.AgentActive || reason == config.AgentInactiveAgentLimit {
			n++
		}
	}
	return n
}

// checkAgentCreateQuota allows unlimited creation when agents are uncapped;
// otherwise enforces AgentLimit across the combined pool. It writes the abort
// response and returns false when creation must be blocked.
func (a *API) checkAgentCreateQuota(c *gin.Context) bool {
	limit, capped := a.licenseChecker.AgentLimit()
	if !capped {
		return true
	}
	dbAgents, err := a.agentStore.ListAgents()
	if err != nil {
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to check agent quota: %w", err))
		return false
	}
	_, reasons, err := a.agentPoolStatus(dbAgents)
	if err != nil {
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to check agent quota: %w", err))
		return false
	}
	if licensedAgentPoolCount(reasons) >= limit {
		abortNotLicensed(c, enterprise.AgentLimitError(a.licenseChecker.Level()))
		return false
	}
	return true
}

// checkAgentLicenseGates denies create/update requests that newly enable a
// gated BotConfig field. prev is nil on create (compared against defaults).
func (a *API) checkAgentLicenseGates(c *gin.Context, proposed llm.BotConfig, prev *llm.BotConfig) bool {
	var before llm.BotConfig
	if prev != nil {
		before = *prev
	}
	level := a.licenseChecker.Level()
	if err := config.ValidateAgentTransition(before, proposed, level); err != nil {
		abortNotLicensed(c, err)
		return false
	}
	// Below Enterprise only the active service may be newly selected.
	if !a.licenseChecker.Allows(enterprise.CapMultipleLLMServices) && (prev == nil || prev.ServiceID != proposed.ServiceID) {
		if !slices.Contains(config.ActiveServiceIDs(a.pluginConfigOrEmpty(), level), proposed.ServiceID) {
			abortNotLicensed(c, enterprise.NewLicenseError(enterprise.CapMultipleLLMServices, level))
			return false
		}
	}
	return true
}

// loadPluginConfigForAgents loads plugin config; on failure it aborts with 500.
func (a *API) loadPluginConfigForAgents(c *gin.Context) (*config.Config, bool) {
	cfg, err := a.configStore.GetConfig()
	if err != nil {
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to read config: %w", err))
		return nil, false
	}
	if cfg == nil {
		abortAgentRequest(c, http.StatusInternalServerError, errors.New("no plugin configuration available"))
		return nil, false
	}
	return cfg, true
}

func serviceIDExistsInConfig(cfg *config.Config, serviceID string) bool {
	for _, svc := range cfg.Services {
		if svc.ID == serviceID {
			return true
		}
	}
	return false
}

func (a *API) validateAgentServiceID(c *gin.Context, serviceID string) (*config.Config, bool) {
	cfg, ok := a.loadPluginConfigForAgents(c)
	if !ok {
		return nil, false
	}
	if !serviceIDExistsInConfig(cfg, serviceID) {
		abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("service %q not found in configuration", serviceID))
		return nil, false
	}
	return cfg, true
}

// buildAgentConfigForCreate builds a new llm.BotConfig from req and the new bot/user IDs.
func buildAgentConfigForCreate(req CreateAgentRequest, userID, botUserID string) *llm.BotConfig {
	cfg := &llm.BotConfig{
		BotUserID: botUserID,
		CreatorID: userID,
		Name:      req.Username,
	}
	req.applyTo(cfg)
	return cfg
}

// checkScopedChannelMode enforces the scoped channel mode prerequisites a
// config cannot check on its own: turning the mode on needs a server that can
// mint scoped sessions, and every newly added extra channel must be an
// existing public or private channel that the person saving can read, since
// the agent reads it on behalf of everyone who uses the agent. Channels already stored are not
// re-checked, so a later-archived channel does not block unrelated saves; it
// is simply unreadable. It writes the abort response and returns false when a
// check fails.
func (a *API) checkScopedChannelMode(c *gin.Context, userID string, proposed llm.BotConfig, prev *llm.BotConfig) bool {
	var stored llm.BotConfig
	if prev != nil {
		stored = *prev
	}
	if proposed.ScopedChannelMode && !stored.ScopedChannelMode && !a.contextBuilder.ServerSupportsScopedSessions() {
		abortAgentRequest(c, http.StatusBadRequest, errors.New("scoped channel mode requires a Mattermost server that can create scoped sessions"))
		return false
	}
	for _, channelID := range proposed.ScopedExtraChannelIDs {
		if slices.Contains(stored.ScopedExtraChannelIDs, channelID) {
			continue
		}
		channel, err := a.pluginAPI.Channel.Get(channelID)
		if err != nil {
			abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("scoped extra channel %s could not be found", channelID))
			return false
		}
		if channel.DeleteAt != 0 || (channel.Type != model.ChannelTypeOpen && channel.Type != model.ChannelTypePrivate) {
			abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("scoped extra channel %s must be an active public or private channel", channelID))
			return false
		}
		if !a.pluginAPI.User.HasPermissionToChannel(userID, channelID, model.PermissionReadChannel) {
			abortAgentRequest(c, http.StatusForbidden, fmt.Errorf("you can only add scoped extra channels you can read; %s is not one", channelID))
			return false
		}
	}
	return true
}

// applyAgentUpdateRequest overwrites mutable fields on cfg from req; returns whether DisplayName changed.
func applyAgentUpdateRequest(cfg *llm.BotConfig, req UpdateAgentRequest) (displayNameChanged bool) {
	displayNameChanged = cfg.DisplayName != req.DisplayName
	req.applyTo(cfg)
	return displayNameChanged
}

// renameAgentBot renames the agent's Mattermost bot account in place and
// reports whether it changed it; the account may already carry the name when
// a concurrent save renamed it first. It writes the abort response and returns
// ok=false when the rename is rejected.
func (a *API) renameAgentBot(c *gin.Context, userID, botUserID, username string) (renamed, ok bool) {
	existing, err := a.pluginAPI.User.GetByUsername(username)
	switch {
	case err == nil && existing.Id == botUserID:
		return false, true
	case err == nil:
		code := agentErrorUsernameTaken
		if existing.IsBot && existing.DeleteAt != 0 && isSystemAdmin(a.pluginAPI, userID) {
			code = agentErrorUsernameHeldByDeactivatedBot
		}
		abortAgentRequestWithCode(c, http.StatusConflict, code, fmt.Errorf("username %q is already taken", username))
		return false, false
	case !errors.Is(err, pluginapi.ErrNotFound):
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to check username availability: %w", err))
		return false, false
	}

	if _, err := a.pluginAPI.Bot.Patch(botUserID, &model.BotPatch{Username: &username}); err != nil {
		if appErr, ok := errors.AsType[*model.AppError](err); ok && appErr.StatusCode >= 400 && appErr.StatusCode < 500 {
			abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("username %q cannot be used: %s", username, appErr.Message))
			return false, false
		}
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to rename bot account: %w", err))
		return false, false
	}
	return true, true
}

// clearAgentConfigReferences clears the default agent and transcript agent
// settings that select the given agent, by bot user ID or legacy username.
func (a *API) clearAgentConfigReferences(botUserID, username string) error {
	return a.updateAgentConfigReferences(func(prev *config.Config) (config.Config, bool) {
		return prev.ClearAgentReferences(botUserID, username)
	})
}

// bindAgentConfigReferences points the default agent and transcript agent
// settings that still select an agent by the legacy username at its bot user
// ID, so renaming the agent cannot release them to whoever takes the name next.
// Settings that already select agents by ID need no write.
func (a *API) bindAgentConfigReferences(botUserID, username string) error {
	bind := func(prev *config.Config) (config.Config, bool) {
		resolved := map[string]string{}
		for _, name := range prev.LegacyAgentReferences() {
			if strings.EqualFold(name, username) {
				resolved[name] = botUserID
			}
		}
		return prev.MigrateAgentReferences(resolved)
	}
	if a.configStore == nil {
		return nil
	}
	current, err := a.configStore.GetConfig()
	if err != nil {
		return err
	}
	if current == nil {
		return nil
	}
	if _, needed := bind(current); !needed {
		return nil
	}
	return a.updateAgentConfigReferences(bind)
}

// updateAgentConfigReferences saves the config transform returns when it
// reports a change, then loads it here and tells peers to reload.
func (a *API) updateAgentConfigReferences(transform func(prev *config.Config) (config.Config, bool)) error {
	if a.configStore == nil {
		return nil
	}
	saved, err := a.configStore.UpdateConfig(func(prev *config.Config) (config.Config, error) {
		if prev == nil {
			return config.Config{}, errNoAgentConfigReferences
		}
		next, changed := transform(prev)
		if !changed {
			return config.Config{}, errNoAgentConfigReferences
		}
		return next, nil
	})
	if errors.Is(err, errNoAgentConfigReferences) {
		return nil
	}
	if err != nil {
		return err
	}
	if a.configUpdater != nil {
		a.configUpdater.Update(&saved)
	}
	if a.clusterNotifier != nil {
		if notifyErr := a.clusterNotifier.PublishConfigUpdate(); notifyErr != nil {
			a.pluginAPI.Log.Warn("Failed to notify cluster of agent setting update", "error", notifyErr.Error())
		}
	}
	return nil
}

// refreshBotsAndNotify applies a change to agentID on this node, notifies the cluster, and broadcasts so clients
// refresh bot lists. The agent is refreshed on its own before every bot is reloaded, here and on peers, because the
// full reload keeps the whole previous registry when any agent fails to build.
// It returns the error from EnsureBots when a.bots is non-nil, or nil when a.bots is nil; cluster and websocket
// steps always run regardless.
func (a *API) refreshBotsAndNotify(agentID string) error {
	var ensureErr error
	if a.bots != nil {
		if err := a.bots.RefreshAgent(agentID); err != nil {
			a.pluginAPI.Log.Error("Failed to refresh changed agent", "agent_id", agentID, "error", err.Error())
		}
		a.bots.ForceRefreshOnNextEnsure()
		ensureErr = a.bots.EnsureBots()
		if ensureErr != nil {
			a.pluginAPI.Log.Error("Failed to refresh bots after agent change", "error", ensureErr.Error())
		}
	}
	if a.clusterAgentNotifier != nil {
		if err := a.clusterAgentNotifier.PublishAgentUpdate(agentID); err != nil {
			a.pluginAPI.Log.Error("Failed to publish agent update cluster event", "error", err.Error())
		}
	}
	if a.mmClient != nil {
		// PublishWebSocketEvent requires a non-nil broadcast (server dereferences it).
		a.mmClient.PublishWebSocketEvent(WebsocketEventBotsInvalidate, map[string]any{}, &model.WebsocketBroadcast{})
	}
	return ensureErr
}

// requestFieldsFromConfig returns the request fields that reproduce cfg's
// request-controlled configuration when applied.
func requestFieldsFromConfig(cfg *llm.BotConfig) AgentRequestFields {
	return AgentRequestFields{
		DisplayName:             cfg.DisplayName,
		ServiceID:               cfg.ServiceID,
		CustomInstructions:      cfg.CustomInstructions,
		ChannelAccessLevel:      int(cfg.ChannelAccessLevel),
		ChannelIDs:              cfg.ChannelIDs,
		UserAccessLevel:         int(cfg.UserAccessLevel),
		UserIDs:                 cfg.UserIDs,
		TeamIDs:                 cfg.TeamIDs,
		AdminUserIDs:            cfg.AdminUserIDs,
		EnabledMCPTools:         cfg.EnabledMCPTools,
		AutoEnableNewMCPTools:   cfg.AutoEnableNewMCPTools,
		MCPDynamicToolLoading:   cfg.MCPDynamicToolLoading,
		UseServiceAccountAuth:   cfg.UseServiceAccountAuth,
		ScopedChannelMode:       cfg.ScopedChannelMode,
		ScopedExtraChannelIDs:   cfg.ScopedExtraChannelIDs,
		Model:                   cfg.Model,
		EnableVision:            cfg.EnableVision,
		DisableTools:            cfg.DisableTools,
		EnabledNativeTools:      cfg.EnabledNativeTools,
		ReasoningEnabled:        cfg.ReasoningEnabled,
		ReasoningEffort:         cfg.ReasoningEffort,
		ThinkingBudget:          cfg.ThinkingBudget,
		StructuredOutputEnabled: cfg.StructuredOutputEnabled, //nolint:staticcheck // deprecated field is still persisted verbatim
		MaxToolTurns:            cfg.MaxToolTurns,
		Skills:                  cfg.Skills,
	}
}

// bindAgentRequestJSON binds the JSON body, capped at MaxAgentRequestBodyBytes,
// into dst. It writes the abort response (413 or 400) and returns false on failure.
func bindAgentRequestJSON(c *gin.Context, dst any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, MaxAgentRequestBodyBytes)
	if err := c.ShouldBindJSON(dst); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			abortAgentRequest(c, http.StatusRequestEntityTooLarge, fmt.Errorf("request body too large: %w", err))
			return false
		}
		abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return false
	}
	return true
}

// handleCreateAgent handles POST /agents: creates the bot user and persisted agent config.
func (a *API) handleCreateAgent(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")

	if !canCreateAgent(a.pluginAPI, userID) {
		abortAgentRequest(c, http.StatusForbidden, errors.New("user does not have permission to create agents"))
		return
	}

	if !a.checkAgentCreateQuota(c) {
		return
	}

	var req CreateAgentRequest
	if !bindAgentRequestJSON(c, &req) {
		return
	}

	if req.UseServiceAccountAuth && !a.canManageServiceAccounts(userID) {
		abortAgentRequest(c, http.StatusForbidden, errServiceAccountAuthRequiresAdmin)
		return
	}

	// Identify the requested agent as soon as the body is bound so
	// validation and persistence fail paths carry it too. Both values are
	// unvalidated request text at this point, so they are length-clamped.
	audit.AddParam(auditRec(c), audit.KeyAgentName, audit.TruncateID(req.Username))
	audit.AddParam(auditRec(c), "service_id", audit.TruncateID(req.ServiceID))

	if !validUsernameRe.MatchString(req.Username) {
		abortAgentRequest(c, http.StatusBadRequest, errInvalidAgentUsername)
		return
	}

	if _, ok := a.validateAgentServiceID(c, req.ServiceID); !ok {
		return
	}

	proposed := buildAgentConfigForCreate(req, userID, "")
	if !a.checkAgentLicenseGates(c, *proposed, nil) {
		return
	}
	if !a.checkScopedChannelMode(c, userID, *proposed, nil) {
		return
	}

	// Validate the built config before creating the Mattermost bot account so an
	// invalid request does not leave an orphan bot user behind.
	if err := proposed.Validate(); err != nil {
		abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("invalid agent configuration: %w", err))
		return
	}

	if err := a.accessChecker.ValidateAgentWrite(c.Request.Context(), userID, proposed, nil); err != nil {
		abortAgentRequest(c, statusForAccessErr(err), err)
		return
	}

	mmBot := &model.Bot{
		Username:    req.Username,
		DisplayName: req.DisplayName,
		Description: "User-created AI agent",
	}
	if err := a.pluginAPI.Bot.Create(mmBot); err != nil {
		if appErr, ok := errors.AsType[*model.AppError](err); ok && (appErr.Id == "app.user.save.username_exists.app_error" || appErr.Id == "app.user.save.email_exists.app_error") {
			abortAgentRequestWithCode(c, http.StatusConflict, a.agentUsernameConflictCode(userID, req.Username), fmt.Errorf("username %q is already taken", req.Username))
			return
		}
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to create bot account: %w", err))
		return
	}

	agent := buildAgentConfigForCreate(req, userID, mmBot.UserId)

	if err := a.agentStore.CreateAgent(agent, store.AgentVersionMeta{ActorID: userID, Source: store.AgentVersionSourceCreate}); err != nil {
		a.discardUnusedBot(mmBot.UserId)
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to persist agent: %w", err))
		return
	}

	// Both IDs exist only after the bot account and agent config are persisted.
	audit.AddParam(auditRec(c), audit.KeyAgentID, agent.ID)
	audit.AddParam(auditRec(c), "bot_user_id", mmBot.UserId)

	_ = a.refreshBotsAndNotify(agent.ID)
	c.JSON(http.StatusCreated, agent)
}

// agentUsernameConflictCode reports whether a deactivated bot holds username, in
// which case permanently deleting it makes the name available again. The lookup
// bypasses the caller's user-visibility restrictions, so only system admins are
// told what holds the name.
func (a *API) agentUsernameConflictCode(userID, username string) agentErrorCode {
	if !isSystemAdmin(a.pluginAPI, userID) {
		return agentErrorUsernameTaken
	}
	holder, err := a.pluginAPI.User.GetByUsername(username)
	if err == nil && holder.IsBot && holder.DeleteAt != 0 {
		return agentErrorUsernameHeldByDeactivatedBot
	}
	return agentErrorUsernameTaken
}

// discardUnusedBot removes a bot created for an agent that failed to persist. The
// bot has no history yet, so it is deleted rather than deactivated: a deactivated
// bot would keep blocking the username on retry.
func (a *API) discardUnusedBot(botUserID string) {
	deleteErr := a.pluginAPI.Bot.DeletePermanently(botUserID)
	if deleteErr == nil {
		return
	}
	a.pluginAPI.Log.Error("Failed to delete bot after agent persist failure", "bot_user_id", botUserID, "error", deleteErr.Error())
	if _, err := a.pluginAPI.Bot.UpdateActive(botUserID, false); err != nil {
		a.pluginAPI.Log.Error("Failed to deactivate bot after agent persist failure", "bot_user_id", botUserID, "error", err.Error())
	}
}

// agentListItem is an agent as listed on GET /agents, with the reason it is
// not running when it is inactive, and whether the caller may manage it
// (canManageAgent), so the webapp gates editing without re-deriving the rule.
type agentListItem struct {
	*llm.BotConfig
	InactiveReason config.AgentInactiveReason `json:"inactiveReason,omitempty"`
	CanManage      bool                       `json:"canManage"`
}

// handleListAgents handles GET /agents: agents the caller may access.
func (a *API) handleListAgents(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")

	agents, err := a.agentStore.ListAgents()
	if err != nil {
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to list agents: %w", err))
		return
	}

	// Status enrichment is best-effort: a failure here must not fail the list
	// request, so agents are listed without a status and without the header,
	// and the create API still enforces the limit.
	inactive := make(map[string]config.AgentInactiveReason)
	pool, reasons, err := a.agentPoolStatus(agents)
	if err != nil {
		a.pluginAPI.Log.Warn("Failed to determine which agents are active", "error", err.Error())
	} else {
		for i, bot := range pool {
			if bot.ID != "" {
				inactive[bot.ID] = reasons[i]
			}
		}
		// The server-wide pool count lets the webapp gate creation against the
		// real quota, not the access-filtered list.
		if _, capped := a.licenseChecker.AgentLimit(); capped {
			c.Header(AgentActiveCountHeader, strconv.Itoa(licensedAgentPoolCount(reasons)))
		}
	}

	accessible := make([]agentListItem, 0, len(agents))
	for _, cfg := range agents {
		if a.canUserAccessAgent(c.Request.Context(), cfg, userID) {
			canManage := a.canManageAgent(cfg, userID)
			accessible = append(accessible, agentListItem{
				BotConfig:      redactUnmanageableAgent(cfg, canManage),
				InactiveReason: inactive[cfg.ID],
				CanManage:      canManage,
			})
		}
	}

	c.JSON(http.StatusOK, accessible)
}

// handleGetAgent handles GET /agents/:agentid.
func (a *API) handleGetAgent(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	agentID := c.Param("agentid")

	cfg, err := a.agentStore.GetAgent(agentID)
	if err != nil {
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to get agent: %w", err))
		return
	}
	if cfg == nil {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}

	if !a.canUserAccessAgent(c.Request.Context(), cfg, userID) {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}

	c.JSON(http.StatusOK, a.sanitizeAgentForUser(cfg, userID))
}

// loadManageableAgent loads agentID and verifies userID may manage it, aborting
// with 500/404/403 as appropriate. The agent name (plus any params added by
// enrichAudit, which may be nil) is recorded before the authorization check so
// 403 fail records identify the target.
func (a *API) loadManageableAgent(c *gin.Context, agentID, userID, forbiddenMsg string, enrichAudit func(*llm.BotConfig)) (*llm.BotConfig, bool) {
	cfg, err := a.agentStore.GetAgent(agentID)
	if err != nil {
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to get agent: %w", err))
		return nil, false
	}
	if cfg == nil {
		c.AbortWithStatus(http.StatusNotFound)
		return nil, false
	}

	audit.AddParam(auditRec(c), audit.KeyAgentName, cfg.Name)
	if enrichAudit != nil {
		enrichAudit(cfg)
	}

	if !a.canManageAgent(cfg, userID) {
		abortAgentRequest(c, http.StatusForbidden, errors.New(forbiddenMsg))
		return nil, false
	}
	return cfg, true
}

// abortAgentWriteConflict answers a save rejected because the agent changed
// after the request loaded it. The request is not reapplied: the caller is
// re-checked against the current agent and, if still allowed, asked to reload.
func (a *API) abortAgentWriteConflict(c *gin.Context, agentID, userID string) {
	current, err := a.agentStore.GetAgent(agentID)
	switch {
	case err != nil:
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to get agent: %w", err))
	case current == nil:
		c.AbortWithStatus(http.StatusNotFound)
	case !a.canManageAgent(current, userID):
		abortAgentRequest(c, http.StatusForbidden, errors.New("not authorized to modify this agent"))
	default:
		abortAgentRequestWithCode(c, http.StatusConflict, agentErrorAgentModified, errAgentModified)
	}
}

// handleUpdateAgent handles PUT /agents/:agentid (full replace).
func (a *API) handleUpdateAgent(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	agentID := c.Param("agentid")

	// Identify the target early so 404/403 fail records carry it.
	audit.AddParam(auditRec(c), audit.KeyAgentID, audit.TruncateID(agentID))

	cfg, ok := a.loadManageableAgent(c, agentID, userID, "not authorized to modify this agent", nil)
	if !ok {
		return
	}

	var req UpdateAgentRequest
	if !bindAgentRequestJSON(c, &req) {
		return
	}

	updated, ok := a.updateAgent(c, userID, cfg, req, store.AgentVersionMeta{ActorID: userID, Source: store.AgentVersionSourceUpdate})
	if !ok {
		return
	}
	c.JSON(http.StatusOK, updated)
}

// updateAgent validates req against the stored agent cfg (already loaded
// through loadManageableAgent) and persists the update as a new version
// recorded with meta. It writes the abort response and returns false on
// failure; on success bots are refreshed and the caller writes the response.
func (a *API) updateAgent(c *gin.Context, userID string, cfg *llm.BotConfig, req UpdateAgentRequest, meta store.AgentVersionMeta) (*llm.BotConfig, bool) {
	if req.UpdateAt != 0 && req.UpdateAt != cfg.UpdateAt {
		abortAgentRequestWithCode(c, http.StatusConflict, agentErrorAgentModified, errAgentModified)
		return nil, false
	}

	// Shallow copy is safe: applyAgentUpdateRequest replaces slice headers rather than mutating elements.
	proposed := *cfg
	displayNameChanged := applyAgentUpdateRequest(&proposed, req)
	usernameChanged := req.usernameProvided && req.Username != cfg.Name
	if usernameChanged {
		proposed.Name = req.Username
	}

	if serviceAccountChangeNeedsAdmin(*cfg, proposed) && !a.canManageServiceAccounts(userID) {
		abortAgentRequest(c, http.StatusForbidden, errServiceAccountAuthRequiresAdmin)
		return nil, false
	}

	if usernameChanged {
		audit.AddParam(auditRec(c), "new_agent_name", audit.TruncateID(req.Username))
		if !validUsernameRe.MatchString(req.Username) {
			abortAgentRequest(c, http.StatusBadRequest, errInvalidAgentUsername)
			return nil, false
		}
		if cfg.BotUserID == "" {
			abortAgentRequest(c, http.StatusBadRequest, errors.New("this agent has no bot account to rename"))
			return nil, false
		}
	}
	if _, ok := a.validateAgentServiceID(c, req.ServiceID); !ok {
		return nil, false
	}

	if !a.checkAgentLicenseGates(c, proposed, cfg) {
		return nil, false
	}
	if !a.checkScopedChannelMode(c, userID, proposed, cfg) {
		return nil, false
	}

	// Snapshot the stored config for the audit field diff, then adopt the
	// already-applied proposed update (apply-then-compare ACL above).
	prev := *cfg
	cfg = &proposed

	// Audit which fields the update changed — never their values, since
	// customInstructions carries prompt content.
	// Field names only — the agent config carries prompt content
	// (customInstructions), so the record never says what values changed to.
	audit.AddParam(auditRec(c), "changed_fields", audit.ChangedJSONKeys(&prev, cfg))

	if err := cfg.Validate(); err != nil {
		abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("invalid agent configuration: %w", err))
		return nil, false
	}

	if err := a.accessChecker.ValidateAgentWrite(c.Request.Context(), userID, cfg, &prev); err != nil {
		abortAgentRequest(c, statusForAccessErr(err), err)
		return nil, false
	}

	// The bot account is renamed first so a taken username fails the request
	// before anything is persisted. It keeps its user ID, so DMs, channel
	// memberships, and history stay with the agent.
	revertRename := func() {}
	renameReverted := false
	if usernameChanged {
		if err := a.bindAgentConfigReferences(cfg.BotUserID, prev.Name); err != nil {
			abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to point settings at the agent before renaming it: %w", err))
			return nil, false
		}
		renamed, ok := a.renameAgentBot(c, userID, cfg.BotUserID, cfg.Name)
		if !ok {
			return nil, false
		}
		// From here a failure can leave the bot account, the stored agent, and
		// the registries disagreeing on the name (a rollback or the revert can
		// fail too), with the previous username already released. Bring all of
		// them to the stored agent before the error is returned, unless the
		// rename was fully reverted and they already agree.
		defer func() {
			if !c.IsAborted() || renameReverted {
				return
			}
			ensureErr := a.refreshBotsAndNotify(cfg.ID)
			if ensureErr != nil || a.bots == nil {
				if current, err := a.agentStore.GetAgent(cfg.ID); err == nil && current != nil && current.Name != cfg.Name {
					if _, err := a.pluginAPI.Bot.Patch(cfg.BotUserID, &model.BotPatch{Username: &current.Name}); err != nil {
						a.pluginAPI.Log.Error("Failed to reconcile bot username after agent update failure", "agent_id", cfg.ID, "error", err.Error())
					}
				}
			}
		}()
		if renamed {
			revertRename = func() {
				if _, err := a.pluginAPI.Bot.Patch(cfg.BotUserID, &model.BotPatch{Username: &prev.Name}); err != nil {
					a.pluginAPI.Log.Error("Failed to revert bot username after agent update failure", "agent_id", cfg.ID, "error", err.Error())
					return
				}
				renameReverted = true
			}
		}
	}

	if err := a.agentStore.UpdateAgent(cfg, meta); err != nil {
		// After a conflict the stored name may belong to a concurrent save, so
		// the deferred refresh reconciles the bot with it instead.
		if errors.Is(err, store.ErrAgentConflict) {
			a.abortAgentWriteConflict(c, cfg.ID, userID)
			return nil, false
		}
		revertRename()
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to update agent: %w", err))
		return nil, false
	}

	// Switching away from attribute-based access: delete the agent policy.
	// If policy deletion fails with an unexpected error, rollback the agent
	// store to prev so the agent is not left in an inconsistent state where
	// legacy access claims everyone is allowed but a dangling policy continues
	// to deny users.
	if prev.UserAccessLevel == llm.UserAccessLevelAttributeBased &&
		cfg.UserAccessLevel != llm.UserAccessLevelAttributeBased {
		auditPolicyMutation(c, accesscontrol.ResourceTypeAgent, cfg.ID)

		if err := a.accessChecker.DeletePolicy(c.Request.Context(), userID, accesscontrol.ResourceTypeAgent, cfg.ID); err != nil && !errors.Is(err, accesscontrol.ErrPolicyNotFound) {
			// Conditional on this request's own write, so the rollback never
			// overwrites a save that landed after it.
			prev.UpdateAt = cfg.UpdateAt
			if rollbackErr := a.agentStore.UpdateAgent(&prev, store.SystemAgentVersionMeta()); rollbackErr != nil {
				a.pluginAPI.Log.Error("Failed to rollback agent after access policy deletion failure", "agent_id", cfg.ID, "rollback_error", rollbackErr.Error(), "delete_error", err.Error())
			} else {
				revertRename()
			}
			abortPolicyRequest(c, fmt.Errorf("failed to delete access policy: %w", err))
			return nil, false
		}
	}

	ensureErr := a.refreshBotsAndNotify(cfg.ID)

	// EnsureBots patches display name on success; when it did not run (no bot registry) or failed, sync explicitly.
	if displayNameChanged && (ensureErr != nil || a.bots == nil) {
		if _, err := a.pluginAPI.Bot.Patch(cfg.BotUserID, &model.BotPatch{
			DisplayName: &cfg.DisplayName,
		}); err != nil {
			_ = c.Error(fmt.Errorf("failed to patch bot display name: %w", err))
		}
	}

	return cfg, true
}

// handleDeleteAgent handles DELETE /agents/:agentid (soft-delete and deactivate bot).
func (a *API) handleDeleteAgent(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	agentID := c.Param("agentid")

	// Identify the target early so 404/403 fail records carry it.
	audit.AddParam(auditRec(c), audit.KeyAgentID, audit.TruncateID(agentID))

	cfg, ok := a.loadManageableAgent(c, agentID, userID, "not authorized to delete this agent", func(cfg *llm.BotConfig) {
		audit.AddParam(auditRec(c), "bot_user_id", cfg.BotUserID)
	})
	if !ok {
		return
	}

	if err := a.agentStore.DeleteAgent(agentID); err != nil {
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to delete agent: %w", err))
		return
	}

	// A default that selects a missing agent fails requests instead of falling
	// back to the first agent, so the deleted agent must not stay the default.
	if err := a.clearAgentConfigReferences(cfg.BotUserID, cfg.Name); err != nil {
		a.pluginAPI.Log.Error("Failed to clear settings that referenced the deleted agent", "agent_id", cfg.ID, "error", err.Error())
	}

	// Best-effort policy cleanup: agent deletion must not fail on it. A stale
	// policy on a deleted agent gates nothing.
	if err := a.accessChecker.DeletePolicy(c.Request.Context(), userID, accesscontrol.ResourceTypeAgent, cfg.ID); err != nil && !errors.Is(err, accesscontrol.ErrPolicyNotFound) {
		a.pluginAPI.Log.Error("Failed to delete access policy for deleted agent", "agent_id", cfg.ID, "error", err.Error())
	}

	ensureErr := a.refreshBotsAndNotify(cfg.ID)

	// EnsureBots deactivates removed bots on success; when it did not run or failed, deactivate explicitly.
	if ensureErr != nil || a.bots == nil {
		if _, err := a.pluginAPI.Bot.UpdateActive(cfg.BotUserID, false); err != nil {
			_ = c.Error(fmt.Errorf("failed to deactivate bot: %w", err))
		}
	}

	c.Status(http.StatusOK)
}

// handleUploadAgentAvatar handles POST /agents/:agentid/avatar.
func (a *API) handleUploadAgentAvatar(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	agentID := c.Param("agentid")

	// Identify the target early so 404/403 fail records carry it. Nothing
	// about the image itself is ever recorded.
	audit.AddParam(auditRec(c), audit.KeyAgentID, audit.TruncateID(agentID))

	cfg, ok := a.loadManageableAgent(c, agentID, userID, "not authorized to modify this agent", nil)
	if !ok {
		return
	}

	const maxAvatarSize = 10 << 20 // 10 MB
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxAvatarRequestBodyBytes)
	file, header, err := c.Request.FormFile("image")
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			abortAgentRequest(c, http.StatusRequestEntityTooLarge, errors.New("image file too large (max 10MB)"))
			return
		}
		abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("missing or invalid image file: %w", err))
		return
	}
	defer file.Close()

	if header.Size > maxAvatarSize {
		abortAgentRequest(c, http.StatusRequestEntityTooLarge, errors.New("image file too large (max 10MB)"))
		return
	}

	limitedReader := io.LimitReader(file, maxAvatarSize+1)
	imageBytes, err := io.ReadAll(limitedReader)
	if err != nil {
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to read image: %w", err))
		return
	}
	if len(imageBytes) > maxAvatarSize {
		abortAgentRequest(c, http.StatusRequestEntityTooLarge, errors.New("image file too large (max 10MB)"))
		return
	}

	if err := a.pluginAPI.User.SetProfileImage(cfg.BotUserID, bytes.NewReader(imageBytes)); err != nil {
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to set profile image: %w", err))
		return
	}

	c.Status(http.StatusOK)
}

// canBypassServicePolicies: system admins author the policies and must see the full catalog.
func (a *API) canBypassServicePolicies(userID string) bool {
	return a.pluginAPI.User.HasPermissionTo(userID, model.PermissionManageSystem)
}

// handleListServices handles GET /services (non-secret fields only).
func (a *API) handleListServices(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	if !a.canConfigureAgentServices(userID) {
		abortAgentRequest(c, http.StatusForbidden, errors.New("user does not have permission to list services"))
		return
	}

	cfg, err := a.configStore.GetConfig()
	if err != nil {
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to read config: %w", err))
		return
	}

	if cfg == nil {
		c.JSON(http.StatusOK, []ServiceInfo{})
		return
	}

	bypassPolicies := a.canBypassServicePolicies(userID)
	services := make([]ServiceInfo, 0, len(cfg.Services))
	for _, svc := range cfg.Services {
		if !bypassPolicies {
			if policyErr := a.accessChecker.CanUseService(c.Request.Context(), userID, svc.ID); policyErr != nil {
				continue
			}
		}
		services = append(services, ServiceInfo{
			ID:               svc.ID,
			Name:             svc.Name,
			Type:             svc.Type,
			DefaultModel:     svc.DefaultModel,
			OutputTokenLimit: svc.OutputTokenLimit,
			UseResponsesAPI:  llm.ServiceUsesResponsesAPI(svc),
		})
	}

	c.JSON(http.StatusOK, services)
}

// FetchModelsForServiceRequest is the JSON body for POST /agents/models/fetch.
type FetchModelsForServiceRequest struct {
	ServiceID string `json:"serviceID" binding:"required"`
}

// handleFetchModelsForService handles POST /agents/models/fetch using stored service credentials.
func (a *API) handleFetchModelsForService(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	if !a.canConfigureAgentServices(userID) {
		abortAgentRequest(c, http.StatusForbidden, errors.New("user does not have permission to fetch models"))
		return
	}

	var req FetchModelsForServiceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}

	cfg, err := a.configStore.GetConfig()
	if err != nil {
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to read config: %w", err))
		return
	}
	if cfg == nil {
		abortAgentRequest(c, http.StatusBadRequest, errors.New("no plugin configuration"))
		return
	}

	var svc *llm.ServiceConfig
	for i := range cfg.Services {
		if cfg.Services[i].ID == req.ServiceID {
			svc = &cfg.Services[i]
			break
		}
	}
	if svc == nil {
		abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("service %q not found in configuration", req.ServiceID))
		return
	}

	// Same gate as GET /services.
	if !a.canBypassServicePolicies(userID) {
		if policyErr := a.accessChecker.CanUseService(c.Request.Context(), userID, svc.ID); policyErr != nil {
			abortAgentRequest(c, http.StatusForbidden, errors.New("you do not have access to the selected service"))
			return
		}
	}

	supportsModelFetching := svc.Type == llm.ServiceTypeAnthropic ||
		svc.Type == llm.ServiceTypeOpenAI ||
		svc.Type == llm.ServiceTypeAzure ||
		svc.Type == llm.ServiceTypeOpenAICompatible ||
		svc.Type == llm.ServiceTypeGemini ||
		svc.Type == llm.ServiceTypeVertex ||
		svc.Type == llm.ServiceTypeNorth
	if !supportsModelFetching {
		abortAgentRequest(c, http.StatusBadRequest, fmt.Errorf("model listing not supported for service type %q", svc.Type))
		return
	}

	hasRequiredCredentials := svc.APIKey != ""
	switch svc.Type {
	case llm.ServiceTypeOpenAICompatible:
		hasRequiredCredentials = svc.APIKey != "" || svc.APIURL != ""
	case llm.ServiceTypeAzure, llm.ServiceTypeNorth:
		hasRequiredCredentials = svc.APIKey != "" && svc.APIURL != ""
	case llm.ServiceTypeVertex:
		// Vertex uses GCP project + region; service-account JSON is optional (ADC).
		hasRequiredCredentials = svc.VertexProjectID != "" && svc.Region != ""
	}
	if !hasRequiredCredentials {
		abortAgentRequest(c, http.StatusBadRequest, errors.New("service is missing credentials required to list models"))
		return
	}

	models, err := bifrost.FetchModelsForService(c.Request.Context(), *svc)
	if err != nil {
		abortAgentRequest(c, http.StatusInternalServerError, fmt.Errorf("failed to fetch models: %w", err))
		return
	}

	c.JSON(http.StatusOK, models)
}

// canUserAccessAgent reports whether userID may see the agent on list/get.
// System admins see agents even when CanUseService would deny (they author
// policies). Everyone else must pass the agent gate and CanUseService for the
// primary service. Denied fallback hops are truncated per request, not here.
func (a *API) canUserAccessAgent(ctx context.Context, cfg *llm.BotConfig, userID string) bool {
	if cfg == nil || a.pluginAPI == nil {
		return false
	}

	agentOK := false
	if cfg.IsAdmin(userID) {
		agentOK = true
	} else {
		// Do not use a.bots here: agent list/get routes are not bot-middleware-gated and a.bots may be nil.
		legacy := func() error { return bots.UsageRestrictionsForUserConfig(a.pluginAPI, *cfg, userID) }
		agentOK = a.accessChecker.CanUseAgent(ctx, userID, cfg, legacy) == nil
	}
	if !agentOK {
		return false
	}

	if a.canBypassServicePolicies(userID) {
		return true
	}
	return a.accessChecker.CanUseService(ctx, userID, cfg.ServiceID) == nil
}

// sanitizeAgentForUser returns cfg unchanged for users who can manage the agent
// (creator / agent admin / canManageOthersAgents / legacy bot ManageSystem).
// For everyone else, it returns a shallow copy with CustomInstructions stripped
// since that field can contain sensitive organizational procedures.
func (a *API) sanitizeAgentForUser(cfg *llm.BotConfig, userID string) *llm.BotConfig {
	if cfg == nil {
		return nil
	}
	return redactUnmanageableAgent(cfg, a.canManageAgent(cfg, userID))
}

// redactUnmanageableAgent drops what only an agent's managers may read.
func redactUnmanageableAgent(cfg *llm.BotConfig, canManage bool) *llm.BotConfig {
	if canManage {
		return cfg
	}
	redacted := *cfg
	redacted.CustomInstructions = ""
	redacted.ScopedExtraChannelIDs = []string{}
	redacted.Skills.DescriptionOverrides = nil
	return &redacted
}
