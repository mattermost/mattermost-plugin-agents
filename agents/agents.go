// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/bifrost"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

// WebsocketEventBotsInvalidate is broadcast to clients when agents change.
const WebsocketEventBotsInvalidate = "bots_invalidate"

var (
	validUsernameRe = regexp.MustCompile(`^[a-z][a-z0-9._-]*$`)

	ErrNotFound                        = errors.New("agent not found")
	ErrForbidden                       = errors.New("forbidden")
	ErrValidation                      = errors.New("invalid agent configuration")
	ErrConflict                        = errors.New("conflict")
	ErrAgentModified                   = errors.New("the agent was changed by someone else; reload it and try again")
	ErrInvalidUsername                 = errors.New("invalid username: must start with a lowercase letter and contain only lowercase letters, numbers, dots, hyphens, or underscores")
	ErrUsernameTaken                   = errors.New("username is already taken")
	ErrUsernameHeldByDeactivatedBot    = errors.New("username is held by a deactivated bot")
	ErrServiceAccountAuthRequiresAdmin = errors.New("only system administrators and people with read and write access to the Agents settings can save an agent with service account authentication enabled; turn the setting off to make other changes")
	ErrVersionNotFound                 = errors.New("agent version not found")

	errNoAgentConfigReferences = errors.New("no setting references the agent")
)

// Store provides CRUD and version-history persistence for user-created agents.
type Store interface {
	CreateAgent(cfg *llm.BotConfig, meta store.AgentVersionMeta) error
	GetAgent(id string) (*llm.BotConfig, error)
	ListAgents() ([]*llm.BotConfig, error)
	ListAgentsByCreator(creatorID string) ([]*llm.BotConfig, error)
	CountActiveAgents() (int, error)
	UpdateAgent(cfg *llm.BotConfig, meta store.AgentVersionMeta) error
	DeleteAgent(id string) error
	ListAgentVersions(agentID string, before, limit int) (store.AgentVersionPage, error)
	GetAgentVersion(agentID string, version int) (*store.AgentVersionDetail, error)
	DeleteAgentVersions(agentID string, versions []int) (int64, error)
	DeletePreviousAgentVersions(agentID string) (int64, error)
}

// ConfigStore provides atomic read/write access to plugin configuration.
type ConfigStore interface {
	GetConfig() (*config.Config, error)
	UpdateConfig(transform func(prev *config.Config) (config.Config, error)) (config.Config, error)
}

// ConfigUpdater reloads the in-memory plugin configuration.
type ConfigUpdater interface {
	Update(cfg *config.Config)
}

// ClusterNotifier broadcasts config updates to cluster peers.
type ClusterNotifier interface {
	PublishConfigUpdate() error
}

// ClusterAgentNotifier broadcasts agent updates to cluster peers.
type ClusterAgentNotifier interface {
	PublishAgentUpdate(agentID string) error
}

// Fields are the mutable configuration fields common to agent create and update.
type Fields struct {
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
	MaxToolTurns          int                  `json:"maxToolTurns"`
	Skills                llm.SkillsConfig     `json:"skills"`
}

// ApplyTo overwrites the request-controlled fields on cfg.
func (f Fields) ApplyTo(cfg *llm.BotConfig) {
	cfg.DisplayName = f.DisplayName
	cfg.ServiceID = f.ServiceID
	cfg.CustomInstructions = f.CustomInstructions
	cfg.ChannelAccessLevel = llm.ChannelAccessLevel(f.ChannelAccessLevel)
	cfg.ChannelIDs = f.ChannelIDs
	cfg.UserAccessLevel = llm.UserAccessLevel(f.UserAccessLevel)
	cfg.UserIDs = f.UserIDs
	cfg.TeamIDs = f.TeamIDs
	cfg.AdminUserIDs = f.AdminUserIDs
	cfg.EnabledMCPTools = f.EnabledMCPTools
	cfg.AutoEnableNewMCPTools = f.AutoEnableNewMCPTools
	cfg.MCPDynamicToolLoading = f.MCPDynamicToolLoading
	cfg.UseServiceAccountAuth = f.UseServiceAccountAuth
	cfg.ScopedChannelMode = f.ScopedChannelMode
	cfg.ScopedExtraChannelIDs = f.ScopedExtraChannelIDs
	if !cfg.UseServiceAccountAuth {
		cfg.ScopedChannelMode = false
		cfg.ScopedExtraChannelIDs = nil
	}
	cfg.Model = f.Model
	cfg.EnableVision = f.EnableVision
	cfg.DisableTools = f.DisableTools
	cfg.EnabledNativeTools = f.EnabledNativeTools
	cfg.ReasoningEnabled = f.ReasoningEnabled
	cfg.ReasoningEffort = f.ReasoningEffort
	cfg.ThinkingBudget = f.ThinkingBudget
	// The deprecated flag is not request-controlled: the activation migration
	// reads it to pin a service's structured-output policy. A save clears it
	// once the migration has had its chance at activation.
	cfg.StructuredOutputEnabled = false //nolint:staticcheck // deprecated field is still persisted for older nodes
	cfg.MaxToolTurns = f.MaxToolTurns
	cfg.Skills = f.Skills
}

// FieldsFromConfig builds Fields reproducing cfg's request-controlled state.
func FieldsFromConfig(cfg *llm.BotConfig) Fields {
	return Fields{
		DisplayName:           cfg.DisplayName,
		ServiceID:             cfg.ServiceID,
		CustomInstructions:    cfg.CustomInstructions,
		ChannelAccessLevel:    int(cfg.ChannelAccessLevel),
		ChannelIDs:            cfg.ChannelIDs,
		UserAccessLevel:       int(cfg.UserAccessLevel),
		UserIDs:               cfg.UserIDs,
		TeamIDs:               cfg.TeamIDs,
		AdminUserIDs:          cfg.AdminUserIDs,
		EnabledMCPTools:       cfg.EnabledMCPTools,
		AutoEnableNewMCPTools: cfg.AutoEnableNewMCPTools,
		MCPDynamicToolLoading: cfg.MCPDynamicToolLoading,
		UseServiceAccountAuth: cfg.UseServiceAccountAuth,
		ScopedChannelMode:     cfg.ScopedChannelMode,
		ScopedExtraChannelIDs: cfg.ScopedExtraChannelIDs,
		Model:                 cfg.Model,
		EnableVision:          cfg.EnableVision,
		DisableTools:          cfg.DisableTools,
		EnabledNativeTools:    cfg.EnabledNativeTools,
		ReasoningEnabled:      cfg.ReasoningEnabled,
		ReasoningEffort:       cfg.ReasoningEffort,
		ThinkingBudget:        cfg.ThinkingBudget,
		MaxToolTurns:          cfg.MaxToolTurns,
		Skills:                cfg.Skills,
	}
}

// CreateInput holds the fields for creating a new AI agent.
type CreateInput struct {
	Fields
	Username string `json:"username" binding:"required"`
}

// UpdateInput holds the full-replace payload for updating an AI agent.
// Omitting username keeps the current username. When updateAt is non-zero,
// the save succeeds only if the stored agent still has that UpdateAt.
type UpdateInput struct {
	Fields
	Username string `json:"username"`
	UpdateAt int64  `json:"updateAt"`

	usernameProvided bool
}

func (u *UpdateInput) UnmarshalJSON(data []byte) error {
	type alias UpdateInput
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	_, usernameProvided := raw["username"]
	*u = UpdateInput(decoded)
	u.usernameProvided = usernameProvided
	return nil
}

// Patch holds optional partial-update fields for an AI agent. Nil fields
// preserve the stored configuration.
type Patch struct {
	Username              *string
	DisplayName           *string
	ServiceID             *string
	Model                 *string
	CustomInstructions    *string
	ChannelAccessLevel    *int
	ChannelIDs            *[]string
	UserAccessLevel       *int
	UserIDs               *[]string
	TeamIDs               *[]string
	AdminUserIDs          *[]string
	AutoEnableNewMCPTools *bool
	MCPDynamicToolLoading *bool
	EnableVision          *bool
	DisableTools          *bool
	ReasoningEnabled      *bool
	ReasoningEffort       *string
	ThinkingBudget        *int
	MaxToolTurns          *int
}

// ListItem pairs an agent config with its inactive reason, unknown-status flag,
// and whether the caller may manage it.
type ListItem struct {
	*llm.BotConfig
	InactiveReason config.AgentInactiveReason `json:"inactiveReason,omitempty"`
	StatusUnknown  bool                       `json:"-"`
	CanManage      bool                       `json:"canManage"`
}

// ListResult holds the access-filtered agent list and server-wide cap metadata.
type ListResult struct {
	Items         []ListItem
	ActiveCount   int
	HasActiveCap  bool
	StatusUnknown bool
}

// ProviderInfo is a client-safe view of a configured LLM provider (no secrets).
type ProviderInfo struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Type             string `json:"type"`
	DefaultModel     string `json:"defaultModel"`
	OutputTokenLimit int    `json:"outputTokenLimit"`
	UseResponsesAPI  bool   `json:"useResponsesAPI"`
}

// Manager owns agent CRUD, patching, version history, and LLM provider
// discovery shared by REST handlers and in-process MCP tools.
type Manager struct {
	ACL                     ACL
	Store                   Store
	ConfigStore             ConfigStore
	ConfigUpdater           ConfigUpdater
	Bots                    *bots.MMBots
	MMClient                mmapi.Client
	LicenseChecker          *enterprise.LicenseChecker
	ClusterNotifier         ClusterNotifier
	ClusterAgentNotifier    ClusterAgentNotifier
	ScopedSessionsSupported func() bool
	FetchModels             func(ctx context.Context, svc llm.ServiceConfig) ([]llm.ModelInfo, error)
}

func (m *Manager) licenseLevel() enterprise.Level {
	if m.LicenseChecker == nil {
		return enterprise.LevelUnlicensed
	}
	return m.LicenseChecker.Level()
}

func (m *Manager) allows(capability enterprise.Capability) bool {
	return m.LicenseChecker != nil && m.LicenseChecker.Allows(capability)
}

func (m *Manager) logWarn(msg string, kv ...any) {
	if m.ACL.PluginAPI != nil {
		m.ACL.PluginAPI.Log.Warn(msg, kv...)
	}
}

func (m *Manager) logError(msg string, kv ...any) {
	if m.ACL.PluginAPI != nil {
		m.ACL.PluginAPI.Log.Error(msg, kv...)
	}
}

// LoadPluginConfig reads the stored plugin configuration. A missing
// configuration is an error.
func (m *Manager) LoadPluginConfig() (*config.Config, error) {
	if m.ConfigStore == nil {
		return nil, errors.New("no plugin configuration available")
	}
	cfg, err := m.ConfigStore.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to read config: %w", err)
	}
	if cfg == nil {
		return nil, errors.New("no plugin configuration available")
	}
	return cfg, nil
}

func serviceIDExistsInConfig(cfg *config.Config, serviceID string) bool {
	for _, svc := range cfg.Services {
		if svc.ID == serviceID {
			return true
		}
	}
	return false
}

func validateServiceID(pluginCfg *config.Config, serviceID string) error {
	if !serviceIDExistsInConfig(pluginCfg, serviceID) {
		return fmt.Errorf("%w: service %q not found in configuration", ErrValidation, serviceID)
	}
	return nil
}

func (m *Manager) agentPoolStatus(dbAgents []*llm.BotConfig) ([]llm.BotConfig, []config.AgentInactiveReason, error) {
	cfg := &config.Config{}
	if m.ConfigStore != nil {
		stored, err := m.ConfigStore.GetConfig()
		if err != nil {
			return nil, nil, err
		}
		if stored != nil {
			cfg = stored
		}
	}
	pool := config.AgentPool(cfg.Bots, dbAgents)
	return pool, config.AgentInactiveReasons(cfg.Services, pool, m.licenseLevel()), nil
}

// LicensedPoolCount counts agents occupying a slot under the license cap.
func LicensedPoolCount(reasons []config.AgentInactiveReason) int {
	n := 0
	for _, reason := range reasons {
		if reason == config.AgentActive || reason == config.AgentInactiveAgentLimit {
			n++
		}
	}
	return n
}

// CheckCreateAllowed verifies userID may create an agent and that the license
// cap has capacity. Fails closed when LicenseChecker is nil (Free-tier cap).
func (m *Manager) CheckCreateAllowed(userID string) error {
	if !m.ACL.CanCreate(userID) {
		return fmt.Errorf("%w: user does not have permission to create agents", ErrForbidden)
	}
	if m.Store == nil {
		return errors.New("agent store unavailable")
	}
	limit, capped := m.LicenseChecker.AgentLimit()
	if !capped {
		return nil
	}
	dbAgents, err := m.Store.ListAgents()
	if err != nil {
		return fmt.Errorf("failed to check agent quota: %w", err)
	}
	_, reasons, err := m.agentPoolStatus(dbAgents)
	if err != nil {
		return fmt.Errorf("failed to check agent quota: %w", err)
	}
	if LicensedPoolCount(reasons) >= limit {
		return enterprise.AgentLimitError(m.licenseLevel())
	}
	return nil
}

func (m *Manager) checkLicenseGates(pluginCfg *config.Config, proposed llm.BotConfig, prev *llm.BotConfig) error {
	var before llm.BotConfig
	if prev != nil {
		before = *prev
	}
	level := m.licenseLevel()
	if err := config.ValidateAgentTransition(before, proposed, level); err != nil {
		return err
	}
	if !m.allows(enterprise.CapMultipleLLMServices) && (prev == nil || prev.ServiceID != proposed.ServiceID) {
		if !slices.Contains(config.ActiveServiceIDs(pluginCfg, level), proposed.ServiceID) {
			return enterprise.NewLicenseError(enterprise.CapMultipleLLMServices, level)
		}
	}
	return nil
}

func (m *Manager) checkScopedChannelMode(userID string, proposed llm.BotConfig, prev *llm.BotConfig) error {
	var stored llm.BotConfig
	if prev != nil {
		stored = *prev
	}
	if proposed.ScopedChannelMode && !stored.ScopedChannelMode && (m.ScopedSessionsSupported == nil || !m.ScopedSessionsSupported()) {
		return fmt.Errorf("%w: scoped channel mode requires a Mattermost server that can create scoped sessions", ErrValidation)
	}
	for _, channelID := range proposed.ScopedExtraChannelIDs {
		if slices.Contains(stored.ScopedExtraChannelIDs, channelID) {
			continue
		}
		channel, err := m.ACL.PluginAPI.Channel.Get(channelID)
		if err != nil {
			return fmt.Errorf("%w: scoped extra channel %s could not be found", ErrValidation, channelID)
		}
		if channel.DeleteAt != 0 || (channel.Type != model.ChannelTypeOpen && channel.Type != model.ChannelTypePrivate) {
			return fmt.Errorf("%w: scoped extra channel %s must be an active public or private channel", ErrValidation, channelID)
		}
		if !mmapi.CanReadChannelContent(mmapi.NewClient(m.ACL.PluginAPI), userID, channel) {
			return fmt.Errorf("%w: you can only add scoped extra channels you can read; %s is not one", ErrForbidden, channelID)
		}
	}
	return nil
}

func (m *Manager) renameBot(userID, botUserID, username string) (bool, error) {
	existing, err := m.ACL.PluginAPI.User.GetByUsername(username)
	switch {
	case err == nil && existing.Id == botUserID:
		return false, nil
	case err == nil:
		if existing.IsBot && existing.DeleteAt != 0 && m.ACL.IsSystemAdmin(userID) {
			return false, fmt.Errorf("%w: username %q is already taken", ErrUsernameHeldByDeactivatedBot, username)
		}
		return false, fmt.Errorf("%w: username %q is already taken", ErrUsernameTaken, username)
	case !errors.Is(err, pluginapi.ErrNotFound):
		return false, fmt.Errorf("failed to check username availability: %w", err)
	}

	if _, err := m.ACL.PluginAPI.Bot.Patch(botUserID, &model.BotPatch{Username: &username}); err != nil {
		if appErr, ok := errors.AsType[*model.AppError](err); ok && appErr.StatusCode >= 400 && appErr.StatusCode < 500 {
			return false, fmt.Errorf("%w: username %q cannot be used: %s", ErrValidation, username, appErr.Message)
		}
		return false, fmt.Errorf("failed to rename bot account: %w", err)
	}
	return true, nil
}

func (m *Manager) clearConfigReferences(botUserID, username string) error {
	return m.updateConfigReferences(func(prev *config.Config) (config.Config, bool) {
		return prev.ClearAgentReferences(botUserID, username)
	})
}

func (m *Manager) bindConfigReferences(botUserID, username string) error {
	bind := func(prev *config.Config) (config.Config, bool) {
		resolved := map[string]string{}
		for _, name := range prev.LegacyAgentReferences() {
			if strings.EqualFold(name, username) {
				resolved[name] = botUserID
			}
		}
		return prev.MigrateAgentReferences(resolved)
	}
	if m.ConfigStore == nil {
		return nil
	}
	current, err := m.ConfigStore.GetConfig()
	if err != nil {
		return err
	}
	if current == nil {
		return nil
	}
	if _, needed := bind(current); !needed {
		return nil
	}
	return m.updateConfigReferences(bind)
}

func (m *Manager) updateConfigReferences(transform func(prev *config.Config) (config.Config, bool)) error {
	if m.ConfigStore == nil {
		return nil
	}
	saved, err := m.ConfigStore.UpdateConfig(func(prev *config.Config) (config.Config, error) {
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
	if m.ConfigUpdater != nil {
		m.ConfigUpdater.Update(&saved)
	}
	if m.ClusterNotifier != nil {
		if notifyErr := m.ClusterNotifier.PublishConfigUpdate(); notifyErr != nil {
			m.logWarn("Failed to notify cluster of agent setting update", "error", notifyErr.Error())
		}
	}
	return nil
}

func (m *Manager) refreshBotsAndNotify(agentID string) error {
	var ensureErr error
	if m.Bots != nil {
		if err := m.Bots.RefreshAgent(agentID); err != nil {
			m.logError("Failed to refresh changed agent", "agent_id", agentID, "error", err.Error())
		}
		m.Bots.ForceRefreshOnNextEnsure()
		ensureErr = m.Bots.EnsureBots()
		if ensureErr != nil {
			m.logError("Failed to refresh bots after agent change", "error", ensureErr.Error())
		}
	}
	if m.ClusterAgentNotifier != nil {
		if err := m.ClusterAgentNotifier.PublishAgentUpdate(agentID); err != nil {
			m.logError("Failed to publish agent update cluster event", "error", err.Error())
		}
	}
	if m.MMClient != nil {
		m.MMClient.PublishWebSocketEvent(WebsocketEventBotsInvalidate, map[string]any{}, &model.WebsocketBroadcast{})
	}
	return ensureErr
}

func (m *Manager) usernameConflictError(userID, username string) error {
	if m.ACL.IsSystemAdmin(userID) {
		holder, err := m.ACL.PluginAPI.User.GetByUsername(username)
		if err == nil && holder.IsBot && holder.DeleteAt != 0 {
			return fmt.Errorf("%w: username %q is already taken", ErrUsernameHeldByDeactivatedBot, username)
		}
	}
	return fmt.Errorf("%w: username %q is already taken", ErrUsernameTaken, username)
}

func (m *Manager) discardUnusedBot(botUserID string) {
	deleteErr := m.ACL.PluginAPI.Bot.DeletePermanently(botUserID)
	if deleteErr == nil {
		return
	}
	m.logError("Failed to delete bot after agent persist failure", "bot_user_id", botUserID, "error", deleteErr.Error())
	if _, err := m.ACL.PluginAPI.Bot.UpdateActive(botUserID, false); err != nil {
		m.logError("Failed to deactivate bot after agent persist failure", "bot_user_id", botUserID, "error", err.Error())
	}
}

// LoadManageable loads agentID, enriches the ambient audit record with its
// name, and verifies userID may manage it.
func (m *Manager) LoadManageable(ctx context.Context, agentID, userID, forbiddenMsg string, enrichAudit func(*llm.BotConfig)) (*llm.BotConfig, error) {
	cfg, err := m.Store.GetAgent(agentID)
	if err != nil {
		return nil, fmt.Errorf("failed to get agent: %w", err)
	}
	if cfg == nil {
		return nil, ErrNotFound
	}
	rec := audit.RecordFromContext(ctx)
	audit.AddParam(rec, audit.KeyAgentName, cfg.Name)
	if enrichAudit != nil {
		enrichAudit(cfg)
	}
	if !m.ACL.CanManage(cfg, userID) {
		return nil, fmt.Errorf("%w: %s", ErrForbidden, forbiddenMsg)
	}
	return cfg, nil
}

// List returns agents visible to userID with status and management metadata.
func (m *Manager) List(ctx context.Context, userID string) (ListResult, error) {
	if m.Store == nil {
		return ListResult{}, errors.New("agent store unavailable")
	}
	all, err := m.Store.ListAgents()
	if err != nil {
		return ListResult{}, fmt.Errorf("failed to list agents: %w", err)
	}

	var result ListResult
	inactive := make(map[string]config.AgentInactiveReason)
	pool, reasons, poolErr := m.agentPoolStatus(all)
	if poolErr != nil {
		m.logWarn("Failed to determine which agents are active", "error", poolErr.Error())
		result.StatusUnknown = true
	} else {
		for i, bot := range pool {
			if bot.ID != "" {
				inactive[bot.ID] = reasons[i]
			}
		}
		if _, capped := m.LicenseChecker.AgentLimit(); capped {
			result.ActiveCount = LicensedPoolCount(reasons)
			result.HasActiveCap = true
		}
	}

	accessible := make([]ListItem, 0, len(all))
	for _, cfg := range all {
		if m.ACL.CanAccess(ctx, cfg, userID) {
			canManage := m.ACL.CanManage(cfg, userID)
			accessible = append(accessible, ListItem{
				BotConfig:      RedactUnmanageable(cfg, canManage),
				InactiveReason: inactive[cfg.ID],
				StatusUnknown:  result.StatusUnknown,
				CanManage:      canManage,
			})
		}
	}
	result.Items = accessible
	return result, nil
}

// Get returns a single agent visible to userID, redacting manager-only fields
// for non-managers.
func (m *Manager) Get(ctx context.Context, userID, agentID string) (*llm.BotConfig, error) {
	if m.Store == nil {
		return nil, errors.New("agent store unavailable")
	}
	cfg, err := m.Store.GetAgent(agentID)
	if err != nil {
		return nil, fmt.Errorf("failed to get agent: %w", err)
	}
	if cfg == nil || !m.ACL.CanAccess(ctx, cfg, userID) {
		return nil, ErrNotFound
	}
	return m.ACL.SanitizeForUser(cfg, userID), nil
}

// Create checks permissions/quota, creates the Mattermost bot account, and
// persists a new agent.
func (m *Manager) Create(ctx context.Context, userID string, input CreateInput) (*llm.BotConfig, error) {
	if err := m.CheckCreateAllowed(userID); err != nil {
		return nil, err
	}
	return m.CreatePrechecked(ctx, userID, input)
}

// CreatePrechecked creates an agent after the caller has already run
// CheckCreateAllowed (used by REST handlers to fail fast before binding JSON).
func (m *Manager) CreatePrechecked(ctx context.Context, userID string, input CreateInput) (*llm.BotConfig, error) {
	if input.UseServiceAccountAuth && !m.ACL.CanManageServiceAccounts(userID) {
		return nil, fmt.Errorf("%w: %w", ErrForbidden, ErrServiceAccountAuthRequiresAdmin)
	}

	rec := audit.RecordFromContext(ctx)
	audit.AddParam(rec, audit.KeyAgentName, audit.TruncateID(input.Username))
	audit.AddParam(rec, "service_id", audit.TruncateID(input.ServiceID))

	if !validUsernameRe.MatchString(input.Username) {
		return nil, fmt.Errorf("%w: %w", ErrValidation, ErrInvalidUsername)
	}
	pluginCfg, err := m.LoadPluginConfig()
	if err != nil {
		return nil, err
	}
	if err := validateServiceID(pluginCfg, input.ServiceID); err != nil {
		return nil, err
	}

	proposed := buildConfigForCreate(input, userID, "")
	if err := m.checkLicenseGates(pluginCfg, *proposed, nil); err != nil {
		return nil, err
	}
	if err := m.checkScopedChannelMode(userID, *proposed, nil); err != nil {
		return nil, err
	}
	if err := proposed.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrValidation, err)
	}
	if m.ACL.AccessChecker == nil {
		return nil, errors.New("access checker unavailable")
	}
	if err := m.ACL.AccessChecker.ValidateAgentWrite(ctx, userID, proposed, nil); err != nil {
		return nil, err
	}

	mmBot := &model.Bot{
		Username:    input.Username,
		DisplayName: input.DisplayName,
		Description: "User-created AI agent",
	}
	if err := m.ACL.PluginAPI.Bot.Create(mmBot); err != nil {
		if appErr, ok := errors.AsType[*model.AppError](err); ok && (appErr.Id == "app.user.save.username_exists.app_error" || appErr.Id == "app.user.save.email_exists.app_error") {
			return nil, m.usernameConflictError(userID, input.Username)
		}
		return nil, fmt.Errorf("failed to create bot account: %w", err)
	}

	agent := buildConfigForCreate(input, userID, mmBot.UserId)
	if err := m.Store.CreateAgent(agent, store.AgentVersionMeta{ActorID: userID, Source: store.AgentVersionSourceCreate}); err != nil {
		m.discardUnusedBot(mmBot.UserId)
		return nil, fmt.Errorf("failed to persist agent: %w", err)
	}

	audit.AddParam(rec, audit.KeyAgentID, agent.ID)
	audit.AddParam(rec, "bot_user_id", mmBot.UserId)

	_ = m.refreshBotsAndNotify(agent.ID)
	return agent, nil
}

func buildConfigForCreate(input CreateInput, userID, botUserID string) *llm.BotConfig {
	cfg := &llm.BotConfig{
		BotUserID: botUserID,
		CreatorID: userID,
		Name:      input.Username,
	}
	input.ApplyTo(cfg)
	return cfg
}

func (m *Manager) staleUpdateError(agentID, userID string) error {
	current, err := m.Store.GetAgent(agentID)
	switch {
	case err != nil:
		return fmt.Errorf("failed to get agent: %w", err)
	case current == nil:
		return ErrNotFound
	case !m.ACL.CanManage(current, userID):
		return fmt.Errorf("%w: not authorized to modify this agent", ErrForbidden)
	default:
		return fmt.Errorf("%w: %w", ErrConflict, ErrAgentModified)
	}
}

// UpdateLoaded updates an already-loaded manageable agent (avoiding a second
// store lookup when the caller authorized before reading the request body).
func (m *Manager) UpdateLoaded(ctx context.Context, userID string, cfg *llm.BotConfig, input UpdateInput, meta store.AgentVersionMeta) (*llm.BotConfig, error) {
	pluginCfg, err := m.LoadPluginConfig()
	if err != nil {
		return nil, err
	}
	return m.updateLoaded(ctx, userID, cfg, pluginCfg, input, meta)
}

// updateLoaded is UpdateLoaded with the plugin configuration already read,
// so a caller that checks it first does not read it twice.
func (m *Manager) updateLoaded(ctx context.Context, userID string, cfg *llm.BotConfig, pluginCfg *config.Config, input UpdateInput, meta store.AgentVersionMeta) (*llm.BotConfig, error) {
	if input.UpdateAt != 0 && input.UpdateAt != cfg.UpdateAt {
		return nil, fmt.Errorf("%w: %w", ErrConflict, ErrAgentModified)
	}

	rec := audit.RecordFromContext(ctx)
	proposed := *cfg
	displayNameChanged := proposed.DisplayName != input.DisplayName
	input.ApplyTo(&proposed)
	usernameChanged := input.usernameProvided && input.Username != cfg.Name
	if usernameChanged {
		proposed.Name = input.Username
	}

	if ServiceAccountChangeNeedsAdmin(*cfg, proposed) && !m.ACL.CanManageServiceAccounts(userID) {
		return nil, fmt.Errorf("%w: %w", ErrForbidden, ErrServiceAccountAuthRequiresAdmin)
	}

	if usernameChanged {
		audit.AddParam(rec, "new_agent_name", audit.TruncateID(input.Username))
		if !validUsernameRe.MatchString(input.Username) {
			return nil, fmt.Errorf("%w: %w", ErrValidation, ErrInvalidUsername)
		}
		if cfg.BotUserID == "" {
			return nil, fmt.Errorf("%w: this agent has no bot account to rename", ErrValidation)
		}
	}
	if err := validateServiceID(pluginCfg, input.ServiceID); err != nil {
		return nil, err
	}
	if err := m.checkLicenseGates(pluginCfg, proposed, cfg); err != nil {
		return nil, err
	}
	if err := m.checkScopedChannelMode(userID, proposed, cfg); err != nil {
		return nil, err
	}

	prev := *cfg
	cfg = &proposed

	// Field names only — customInstructions carries prompt content.
	audit.AddParam(rec, "changed_fields", audit.ChangedJSONKeys(&prev, cfg))

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrValidation, err)
	}
	if m.ACL.AccessChecker == nil {
		return nil, errors.New("access checker unavailable")
	}
	if err := m.ACL.AccessChecker.ValidateAgentWrite(ctx, userID, cfg, &prev); err != nil {
		return nil, err
	}

	revertRename := func() {}
	reconcileStaleRename := func() {}
	renameReverted := false
	failed := false
	if usernameChanged {
		if err := m.bindConfigReferences(cfg.BotUserID, prev.Name); err != nil {
			return nil, fmt.Errorf("failed to point settings at the agent before renaming it: %w", err)
		}
		renamed, renameErr := m.renameBot(userID, cfg.BotUserID, cfg.Name)
		if renameErr != nil {
			return nil, renameErr
		}
		defer func() {
			if failed && !renameReverted {
				_ = m.refreshBotsAndNotify(cfg.ID)
			}
		}()
		if renamed {
			revertRename = func() {
				if _, patchErr := m.ACL.PluginAPI.Bot.Patch(cfg.BotUserID, &model.BotPatch{Username: &prev.Name}); patchErr != nil {
					m.logError("Failed to revert bot username after agent update failure", "agent_id", cfg.ID, "error", patchErr.Error())
					return
				}
				renameReverted = true
			}
			reconcileStaleRename = func() {
				// Re-read the committed agent so a stale rename restores the
				// winning writer's username instead of overwriting it with
				// prev.Name. Leave renameReverted false so the deferred
				// refreshBotsAndNotify reconciles bot caches across nodes.
				current, getErr := m.Store.GetAgent(cfg.ID)
				if getErr != nil {
					m.logError("Failed to reload agent to reconcile bot username after stale update", "agent_id", cfg.ID, "error", getErr.Error())
					return
				}
				if current == nil || current.Name == "" || current.Name == cfg.Name {
					return
				}
				if _, patchErr := m.ACL.PluginAPI.Bot.Patch(cfg.BotUserID, &model.BotPatch{Username: &current.Name}); patchErr != nil {
					m.logError("Failed to reconcile bot username after stale agent update", "agent_id", cfg.ID, "target_username", current.Name, "error", patchErr.Error())
				}
			}
		}
	}

	if err := m.Store.UpdateAgent(cfg, meta); err != nil {
		failed = true
		if errors.Is(err, store.ErrAgentStaleUpdate) {
			reconcileStaleRename()
			return nil, m.staleUpdateError(cfg.ID, userID)
		}
		revertRename()
		return nil, fmt.Errorf("failed to update agent: %w", err)
	}

	if prev.UserAccessLevel == llm.UserAccessLevelAttributeBased &&
		cfg.UserAccessLevel != llm.UserAccessLevelAttributeBased {
		audit.AddParam(rec, audit.KeyABACResourceType, accesscontrol.ResourceTypeAgent)
		audit.AddParam(rec, audit.KeyABACResourceID, audit.TruncateID(cfg.ID))

		if err := m.ACL.AccessChecker.DeletePolicy(ctx, userID, accesscontrol.ResourceTypeAgent, cfg.ID); err != nil && !errors.Is(err, accesscontrol.ErrPolicyNotFound) {
			failed = true
			prev.UpdateAt = cfg.UpdateAt
			if rollbackErr := m.Store.UpdateAgent(&prev, store.SystemAgentVersionMeta()); rollbackErr != nil {
				m.logError("Failed to rollback agent after access policy deletion failure", "agent_id", cfg.ID, "rollback_error", rollbackErr.Error(), "delete_error", err.Error())
				if !usernameChanged {
					_ = m.refreshBotsAndNotify(cfg.ID)
				}
			} else {
				revertRename()
			}
			return nil, fmt.Errorf("failed to delete access policy: %w", err)
		}
	}

	ensureErr := m.refreshBotsAndNotify(cfg.ID)
	if displayNameChanged && (ensureErr != nil || m.Bots == nil) {
		if _, err := m.ACL.PluginAPI.Bot.Patch(cfg.BotUserID, &model.BotPatch{
			DisplayName: &cfg.DisplayName,
		}); err != nil {
			m.logError("Failed to patch bot display name", "agent_id", cfg.ID, "error", err.Error())
		}
	}

	return cfg, nil
}

// IsEmpty reports whether patch specifies no fields to change.
func (p Patch) IsEmpty() bool {
	return p.Username == nil &&
		p.DisplayName == nil &&
		p.ServiceID == nil &&
		p.Model == nil &&
		p.CustomInstructions == nil &&
		p.ChannelAccessLevel == nil &&
		p.ChannelIDs == nil &&
		p.UserAccessLevel == nil &&
		p.UserIDs == nil &&
		p.TeamIDs == nil &&
		p.AdminUserIDs == nil &&
		p.AutoEnableNewMCPTools == nil &&
		p.MCPDynamicToolLoading == nil &&
		p.EnableVision == nil &&
		p.DisableTools == nil &&
		p.ReasoningEnabled == nil &&
		p.ReasoningEffort == nil &&
		p.ThinkingBudget == nil &&
		p.MaxToolTurns == nil
}

// Patch loads agentID, overlays only non-nil fields from patch, and updates it.
func (m *Manager) Patch(ctx context.Context, userID, agentID string, patch Patch) (*llm.BotConfig, error) {
	audit.AddParam(audit.RecordFromContext(ctx), audit.KeyAgentID, audit.TruncateID(agentID))

	if patch.IsEmpty() {
		return nil, fmt.Errorf("%w: provide at least one field to update", ErrValidation)
	}

	cfg, err := m.LoadManageable(ctx, agentID, userID, "not authorized to modify this agent", nil)
	if err != nil {
		return nil, err
	}

	input := UpdateInput{Fields: FieldsFromConfig(cfg)}
	if patch.Username != nil {
		input.Username = *patch.Username
		input.usernameProvided = true
	}
	if patch.DisplayName != nil {
		input.DisplayName = *patch.DisplayName
	}
	if patch.ServiceID != nil {
		input.ServiceID = *patch.ServiceID
	}
	if patch.Model != nil {
		input.Model = *patch.Model
	}
	if patch.CustomInstructions != nil {
		input.CustomInstructions = *patch.CustomInstructions
	}
	if patch.ChannelAccessLevel != nil {
		input.ChannelAccessLevel = *patch.ChannelAccessLevel
	}
	if patch.ChannelIDs != nil {
		input.ChannelIDs = *patch.ChannelIDs
	}
	if patch.UserAccessLevel != nil {
		input.UserAccessLevel = *patch.UserAccessLevel
	}
	if patch.UserIDs != nil {
		input.UserIDs = *patch.UserIDs
	}
	if patch.TeamIDs != nil {
		input.TeamIDs = *patch.TeamIDs
	}
	if patch.AdminUserIDs != nil {
		input.AdminUserIDs = *patch.AdminUserIDs
	}
	if patch.AutoEnableNewMCPTools != nil {
		input.AutoEnableNewMCPTools = *patch.AutoEnableNewMCPTools
	}
	if patch.MCPDynamicToolLoading != nil {
		input.MCPDynamicToolLoading = *patch.MCPDynamicToolLoading
	}
	if patch.EnableVision != nil {
		input.EnableVision = *patch.EnableVision
	}
	if patch.DisableTools != nil {
		input.DisableTools = *patch.DisableTools
	}
	if patch.ReasoningEnabled != nil {
		input.ReasoningEnabled = *patch.ReasoningEnabled
	}
	if patch.ReasoningEffort != nil {
		input.ReasoningEffort = *patch.ReasoningEffort
	}
	if patch.ThinkingBudget != nil {
		input.ThinkingBudget = *patch.ThinkingBudget
	}
	if patch.MaxToolTurns != nil {
		input.MaxToolTurns = *patch.MaxToolTurns
	}

	return m.UpdateLoaded(ctx, userID, cfg, input, store.AgentVersionMeta{
		ActorID: userID,
		Source:  store.AgentVersionSourceUpdate,
	})
}

// Delete soft-deletes agentID, clears config references and ABAC policy, and
// deactivates its bot account. Returns (botUserID, deactivateErr, err).
func (m *Manager) Delete(ctx context.Context, userID, agentID string) (string, error, error) {
	audit.AddParam(audit.RecordFromContext(ctx), audit.KeyAgentID, audit.TruncateID(agentID))

	cfg, err := m.LoadManageable(ctx, agentID, userID, "not authorized to delete this agent", func(cfg *llm.BotConfig) {
		audit.AddParam(audit.RecordFromContext(ctx), "bot_user_id", cfg.BotUserID)
	})
	if err != nil {
		return "", nil, err
	}

	if err := m.Store.DeleteAgent(agentID); err != nil {
		return "", nil, fmt.Errorf("failed to delete agent: %w", err)
	}

	if err := m.clearConfigReferences(cfg.BotUserID, cfg.Name); err != nil {
		m.logError("Failed to clear settings that referenced the deleted agent", "agent_id", cfg.ID, "error", err.Error())
	}

	if m.ACL.AccessChecker != nil {
		if err := m.ACL.AccessChecker.DeletePolicy(ctx, userID, accesscontrol.ResourceTypeAgent, cfg.ID); err != nil && !errors.Is(err, accesscontrol.ErrPolicyNotFound) {
			m.logError("Failed to delete access policy for deleted agent", "agent_id", cfg.ID, "error", err.Error())
		}
	}

	ensureErr := m.refreshBotsAndNotify(cfg.ID)
	var deactivateErr error
	if ensureErr != nil || m.Bots == nil {
		if _, err := m.ACL.PluginAPI.Bot.UpdateActive(cfg.BotUserID, false); err != nil {
			deactivateErr = err
		}
	}
	return cfg.BotUserID, deactivateErr, nil
}

// ListProviders returns configured LLM providers accessible to userID (no secrets).
func (m *Manager) ListProviders(ctx context.Context, userID string) ([]ProviderInfo, error) {
	if !m.ACL.CanConfigureServices(userID) {
		return nil, fmt.Errorf("%w: user does not have permission to list services", ErrForbidden)
	}
	cfg, err := m.ConfigStore.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to read config: %w", err)
	}
	if cfg == nil {
		return []ProviderInfo{}, nil
	}

	bypassPolicies := m.ACL.CanBypassServicePolicies(userID)
	out := make([]ProviderInfo, 0, len(cfg.Services))
	for _, svc := range cfg.Services {
		if !bypassPolicies {
			if m.ACL.AccessChecker == nil {
				continue
			}
			if policyErr := m.ACL.AccessChecker.CanUseService(ctx, userID, svc.ID); policyErr != nil {
				continue
			}
		}
		out = append(out, ProviderInfo{
			ID:               svc.ID,
			Name:             svc.Name,
			Type:             svc.Type,
			DefaultModel:     svc.DefaultModel,
			OutputTokenLimit: svc.OutputTokenLimit,
			UseResponsesAPI:  llm.ServiceUsesResponsesAPI(svc),
		})
	}
	return out, nil
}

// ListProviderModels fetches available models for serviceID using stored credentials.
func (m *Manager) ListProviderModels(ctx context.Context, userID, serviceID string) ([]llm.ModelInfo, error) {
	if !m.ACL.CanConfigureServices(userID) {
		return nil, fmt.Errorf("%w: user does not have permission to fetch models", ErrForbidden)
	}
	return m.ListProviderModelsPrechecked(ctx, userID, serviceID)
}

// ListProviderModelsPrechecked fetches available models after the caller has
// already verified CanConfigureServices.
func (m *Manager) ListProviderModelsPrechecked(ctx context.Context, userID, serviceID string) ([]llm.ModelInfo, error) {
	cfg, err := m.ConfigStore.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to read config: %w", err)
	}
	if cfg == nil {
		return nil, fmt.Errorf("%w: no plugin configuration", ErrValidation)
	}

	var svc *llm.ServiceConfig
	for i := range cfg.Services {
		if cfg.Services[i].ID == serviceID {
			svc = &cfg.Services[i]
			break
		}
	}
	if svc == nil {
		return nil, fmt.Errorf("%w: service %q not found in configuration", ErrValidation, serviceID)
	}

	if !m.ACL.CanBypassServicePolicies(userID) {
		if m.ACL.AccessChecker == nil || m.ACL.AccessChecker.CanUseService(ctx, userID, svc.ID) != nil {
			return nil, fmt.Errorf("%w: you do not have access to the selected service", ErrForbidden)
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
		return nil, fmt.Errorf("%w: model listing not supported for service type %q", ErrValidation, svc.Type)
	}

	hasRequiredCredentials := svc.APIKey != ""
	switch svc.Type {
	case llm.ServiceTypeOpenAICompatible:
		hasRequiredCredentials = svc.APIKey != "" || svc.APIURL != ""
	case llm.ServiceTypeAzure, llm.ServiceTypeNorth:
		hasRequiredCredentials = svc.APIKey != "" && svc.APIURL != ""
	case llm.ServiceTypeVertex:
		hasRequiredCredentials = svc.VertexProjectID != "" && svc.Region != ""
	}
	if !hasRequiredCredentials {
		return nil, fmt.Errorf("%w: service is missing credentials required to list models", ErrValidation)
	}

	fetch := m.FetchModels
	if fetch == nil {
		fetch = bifrost.FetchModelsForService
	}
	models, err := fetch(ctx, *svc)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch models: %w", err)
	}
	return models, nil
}
