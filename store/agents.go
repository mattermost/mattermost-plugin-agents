// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jmoiron/sqlx"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/model"
)

// agentSelectColumns is the column list shared by all agent queries.
const agentSelectColumns = `ID, BotUserID, CreatorID, DisplayName, Username, ServiceID,
	CustomInstructions, ChannelAccessLevel, ChannelIDs,
	UserAccessLevel, UserIDs, TeamIDs, AdminUserIDs,
	EnabledTools, AutoEnableNewMCPTools, mcp_dynamic_tool_loading,
	Model, EnableVision, DisableTools, EnabledNativeTools,
	ReasoningEnabled, ReasoningEffort, ThinkingBudget, StructuredOutputEnabled,
	MaxToolTurns, UseServiceAccountAuth, ScopedChannelMode, ScopedExtraChannelIDs, Skills,
	CreateAt, UpdateAt, DeleteAt, SetupCompletedAt, ProjectChannelID`

// marshalJSONSlice serializes a slice for a JSON TEXT column.
// nil and [] both encode as "[]", as does a marshal error.
func marshalJSONSlice[T any](s []T) string {
	if len(s) == 0 {
		return "[]"
	}
	b, err := json.Marshal(s)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// unmarshalJSONSlice parses a JSON TEXT column into target. "" or "[]" → nil.
func unmarshalJSONSlice[T any](raw string, target *[]T) error {
	if raw == "" || raw == "[]" {
		*target = nil
		return nil
	}
	return json.Unmarshal([]byte(raw), target)
}

// normalizeSkills drops empty collections so equal settings round-trip and
// snapshot identically.
func normalizeSkills(s llm.SkillsConfig) llm.SkillsConfig {
	s.EnabledSharedIDs = emptyToNil(s.EnabledSharedIDs)
	if len(s.DescriptionOverrides) == 0 {
		s.DescriptionOverrides = nil
	}
	return s
}

func marshalSkills(s llm.SkillsConfig) string {
	b, err := json.Marshal(normalizeSkills(s))
	if err != nil {
		return "{}"
	}
	return string(b)
}

// agentRow is the DB-level representation of a UserAgent row.
// All JSON slice fields are stored as TEXT and scanned as strings.
// Note: db tags must be lowercase because PostgreSQL folds unquoted identifiers to lowercase.
type agentRow struct {
	ID                      string `db:"id"`
	BotUserID               string `db:"botuserid"`
	CreatorID               string `db:"creatorid"`
	DisplayName             string `db:"displayname"`
	Username                string `db:"username"`
	ServiceID               string `db:"serviceid"`
	CustomInstructions      string `db:"custominstructions"`
	ChannelAccessLevel      int    `db:"channelaccesslevel"`
	ChannelIDs              string `db:"channelids"`
	UserAccessLevel         int    `db:"useraccesslevel"`
	UserIDs                 string `db:"userids"`
	TeamIDs                 string `db:"teamids"`
	AdminUserIDs            string `db:"adminuserids"`
	EnabledTools            string `db:"enabledtools"`
	AutoEnableNewMCPTools   bool   `db:"autoenablenewmcptools"`
	MCPDynamicToolLoading   bool   `db:"mcp_dynamic_tool_loading"`
	Model                   string `db:"model"`
	EnableVision            bool   `db:"enablevision"`
	DisableTools            bool   `db:"disabletools"`
	EnabledNativeTools      string `db:"enablednativetools"`
	ReasoningEnabled        bool   `db:"reasoningenabled"`
	ReasoningEffort         string `db:"reasoningeffort"`
	ThinkingBudget          int    `db:"thinkingbudget"`
	StructuredOutputEnabled bool   `db:"structuredoutputenabled"`
	MaxToolTurns            int    `db:"maxtoolturns"`
	UseServiceAccountAuth   bool   `db:"useserviceaccountauth"`
	ScopedChannelMode       bool   `db:"scopedchannelmode"`
	ScopedExtraChannelIDs   string `db:"scopedextrachannelids"`
	Skills                  string `db:"skills"`
	CreateAt                int64  `db:"createat"`
	UpdateAt                int64  `db:"updateat"`
	DeleteAt                int64  `db:"deleteat"`
	SetupCompletedAt        int64  `db:"setupcompletedat"`
	ProjectChannelID        string `db:"projectchannelid"`
}

// toBotConfig converts an agentRow (DB scan result) to an *llm.BotConfig.
func (r *agentRow) toBotConfig() (*llm.BotConfig, error) {
	cfg := &llm.BotConfig{
		ID:                      r.ID,
		BotUserID:               r.BotUserID,
		CreatorID:               r.CreatorID,
		DisplayName:             r.DisplayName,
		Name:                    r.Username,
		ServiceID:               r.ServiceID,
		CustomInstructions:      r.CustomInstructions,
		ChannelAccessLevel:      llm.ChannelAccessLevel(r.ChannelAccessLevel),
		UserAccessLevel:         llm.UserAccessLevel(r.UserAccessLevel),
		AutoEnableNewMCPTools:   r.AutoEnableNewMCPTools,
		MCPDynamicToolLoading:   r.MCPDynamicToolLoading,
		Model:                   r.Model,
		EnableVision:            r.EnableVision,
		DisableTools:            r.DisableTools,
		ReasoningEnabled:        r.ReasoningEnabled,
		ReasoningEffort:         r.ReasoningEffort,
		ThinkingBudget:          r.ThinkingBudget,
		StructuredOutputEnabled: r.StructuredOutputEnabled, //nolint:staticcheck // deprecated field persisted verbatim for compatibility
		MaxToolTurns:            r.MaxToolTurns,
		UseServiceAccountAuth:   r.UseServiceAccountAuth,
		ScopedChannelMode:       r.ScopedChannelMode,
		CreateAt:                r.CreateAt,
		UpdateAt:                r.UpdateAt,
		DeleteAt:                r.DeleteAt,
		SetupCompletedAt:        r.SetupCompletedAt,
		ProjectChannelID:        r.ProjectChannelID,
	}

	if err := unmarshalJSONSlice(r.ChannelIDs, &cfg.ChannelIDs); err != nil {
		return nil, fmt.Errorf("failed to parse ChannelIDs: %w", err)
	}
	if err := unmarshalJSONSlice(r.UserIDs, &cfg.UserIDs); err != nil {
		return nil, fmt.Errorf("failed to parse UserIDs: %w", err)
	}
	if err := unmarshalJSONSlice(r.TeamIDs, &cfg.TeamIDs); err != nil {
		return nil, fmt.Errorf("failed to parse TeamIDs: %w", err)
	}
	if err := unmarshalJSONSlice(r.AdminUserIDs, &cfg.AdminUserIDs); err != nil {
		return nil, fmt.Errorf("failed to parse AdminUserIDs: %w", err)
	}
	if err := unmarshalJSONSlice(r.EnabledTools, &cfg.EnabledMCPTools); err != nil {
		return nil, fmt.Errorf("failed to parse EnabledTools: %w", err)
	}
	if err := unmarshalJSONSlice(r.EnabledNativeTools, &cfg.EnabledNativeTools); err != nil {
		return nil, fmt.Errorf("failed to parse EnabledNativeTools: %w", err)
	}
	if err := unmarshalJSONSlice(r.ScopedExtraChannelIDs, &cfg.ScopedExtraChannelIDs); err != nil {
		return nil, fmt.Errorf("failed to parse ScopedExtraChannelIDs: %w", err)
	}
	if r.Skills != "" {
		if err := json.Unmarshal([]byte(r.Skills), &cfg.Skills); err != nil {
			return nil, fmt.Errorf("failed to parse Skills: %w", err)
		}
	}
	cfg.Skills = normalizeSkills(cfg.Skills)

	return cfg, nil
}

// CreateAgent inserts a new user agent into the database together with its
// version 1, recorded with meta, in one transaction.
// It generates the ID and sets CreateAt/UpdateAt timestamps automatically.
func (s *Store) CreateAgent(cfg *llm.BotConfig, meta AgentVersionMeta) (err error) {
	if err = validateAgentVersionMeta(meta); err != nil {
		return err
	}

	cfg.ID = model.NewId()
	now := model.GetMillis()
	cfg.CreateAt = now
	cfg.UpdateAt = now
	cfg.DeleteAt = 0

	tx, err := s.db.Beginx()
	if err != nil {
		return fmt.Errorf("failed to begin agent create transaction: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	// Share-lock against exclusive config-save transactions (UpdateConfig) so
	// concurrent agent writes never block each other, while a config save that
	// remaps MCP server origins never misses a newly created agent.
	if _, err = tx.Exec("SELECT pg_advisory_xact_lock_shared($1, $2)", configSaveLockNamespace, configSaveLockKey); err != nil {
		return fmt.Errorf("failed to lock agent create transaction: %w", err)
	}

	_, err = tx.Exec(
		`INSERT INTO Agents_UserAgents (
			ID, BotUserID, CreatorID, DisplayName, Username, ServiceID,
			CustomInstructions, ChannelAccessLevel, ChannelIDs,
			UserAccessLevel, UserIDs, TeamIDs, AdminUserIDs,
			EnabledTools, AutoEnableNewMCPTools, mcp_dynamic_tool_loading,
			Model, EnableVision, DisableTools, EnabledNativeTools,
			ReasoningEnabled, ReasoningEffort, ThinkingBudget, StructuredOutputEnabled,
			MaxToolTurns, UseServiceAccountAuth, ScopedChannelMode, ScopedExtraChannelIDs, Skills,
			CreateAt, UpdateAt, DeleteAt, ProjectChannelID
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30,$31,$32,$33)`,
		cfg.ID,
		cfg.BotUserID,
		cfg.CreatorID,
		cfg.DisplayName,
		cfg.Name,
		cfg.ServiceID,
		cfg.CustomInstructions,
		int(cfg.ChannelAccessLevel),
		marshalJSONSlice(cfg.ChannelIDs),
		int(cfg.UserAccessLevel),
		marshalJSONSlice(cfg.UserIDs),
		marshalJSONSlice(cfg.TeamIDs),
		marshalJSONSlice(cfg.AdminUserIDs),
		marshalJSONSlice(cfg.EnabledMCPTools),
		cfg.AutoEnableNewMCPTools,
		cfg.MCPDynamicToolLoading,
		cfg.Model,
		cfg.EnableVision,
		cfg.DisableTools,
		marshalJSONSlice(cfg.EnabledNativeTools),
		cfg.ReasoningEnabled,
		cfg.ReasoningEffort,
		cfg.ThinkingBudget,
		cfg.StructuredOutputEnabled, //nolint:staticcheck // deprecated field persisted verbatim for compatibility
		cfg.MaxToolTurns,
		cfg.UseServiceAccountAuth,
		cfg.ScopedChannelMode,
		marshalJSONSlice(cfg.ScopedExtraChannelIDs),
		marshalSkills(cfg.Skills),
		cfg.CreateAt,
		cfg.UpdateAt,
		cfg.DeleteAt,
		cfg.ProjectChannelID,
	)
	if err != nil {
		return fmt.Errorf("failed to create agent: %w", err)
	}

	if _, err = insertAgentVersionTx(tx, cfg.ID, 1, agentVersionSnapshot(cfg), meta, nil, now); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit agent create: %w", err)
	}

	return nil
}

// GetAgent retrieves a single active (non-deleted) agent by ID.
// Returns nil, nil if the agent does not exist or is soft-deleted.
func (s *Store) GetAgent(id string) (*llm.BotConfig, error) {
	var row agentRow
	err := s.db.Get(&row,
		`SELECT `+agentSelectColumns+`
		FROM Agents_UserAgents
		WHERE ID = $1 AND DeleteAt = 0`,
		id,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get agent %q: %w", id, err)
	}

	return row.toBotConfig()
}

// MarkAgentSetupCompleted records that agentID finished its auto-setup
// conversation at completedAt, unless it already had. It reports whether this
// call recorded it, and records no version: completion is lifecycle metadata,
// not configuration.
func (s *Store) MarkAgentSetupCompleted(agentID string, completedAt int64) (bool, error) {
	result, err := s.db.Exec(
		`UPDATE Agents_UserAgents SET SetupCompletedAt = $1
		WHERE ID = $2 AND DeleteAt = 0 AND SetupCompletedAt = 0`,
		completedAt, agentID,
	)
	if err != nil {
		return false, fmt.Errorf("failed to mark agent %q set up: %w", agentID, err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to mark agent %q set up: %w", agentID, err)
	}
	return rows > 0, nil
}

// ListAgents returns all active (non-deleted) agents, ordered by creation time descending.
func (s *Store) ListAgents() ([]*llm.BotConfig, error) {
	var rows []agentRow
	err := s.db.Select(&rows,
		`SELECT `+agentSelectColumns+`
		FROM Agents_UserAgents
		WHERE DeleteAt = 0
		ORDER BY CreateAt DESC`,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list agents: %w", err)
	}

	agents := make([]*llm.BotConfig, 0, len(rows))
	for i := range rows {
		cfg, parseErr := rows[i].toBotConfig()
		if parseErr != nil {
			return nil, parseErr
		}
		agents = append(agents, cfg)
	}

	return agents, nil
}

// CountActiveAgents returns the number of non-deleted agents.
func (s *Store) CountActiveAgents() (int, error) {
	var count int
	if err := s.db.Get(&count, `SELECT COUNT(*) FROM Agents_UserAgents WHERE DeleteAt = 0 AND ProjectChannelID = ''`); err != nil {
		return 0, fmt.Errorf("failed to count active agents: %w", err)
	}
	return count, nil
}

// ListAgentsByCreator returns all active agents created by the specified user.
func (s *Store) ListAgentsByCreator(creatorID string) ([]*llm.BotConfig, error) {
	var rows []agentRow
	err := s.db.Select(&rows,
		`SELECT `+agentSelectColumns+`
		FROM Agents_UserAgents
		WHERE CreatorID = $1 AND DeleteAt = 0
		ORDER BY CreateAt DESC`,
		creatorID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list agents by creator %q: %w", creatorID, err)
	}

	agents := make([]*llm.BotConfig, 0, len(rows))
	for i := range rows {
		cfg, parseErr := rows[i].toBotConfig()
		if parseErr != nil {
			return nil, parseErr
		}
		agents = append(agents, cfg)
	}

	return agents, nil
}

// UpdateAgent updates an existing agent's mutable fields and records the
// result as its next version, with meta, in one transaction. An agent that
// has no versions yet first gets its pre-update state recorded as version 1,
// and one whose pre-update state differs from its latest version gets that
// state recorded as a "system" version first. It sets UpdateAt automatically. The caller must supply the full agent struct
// (read-modify-write pattern). Does NOT update ID, CreatorID, BotUserID, CreateAt, or DeleteAt.
func (s *Store) UpdateAgent(cfg *llm.BotConfig, meta AgentVersionMeta) error {
	return s.updateAgent(cfg, meta, nil)
}

// ErrAgentChanged is returned by UpdateAgentIfUnchanged when the agent was
// saved since the caller read it.
var ErrAgentChanged = errors.New("the agent was changed since it was read")

// UpdateAgentIfUnchanged is UpdateAgent for a read-modify-write that must not
// overwrite a concurrent save: it writes only while the agent's UpdateAt is
// still expectedUpdateAt, and returns ErrAgentChanged otherwise.
func (s *Store) UpdateAgentIfUnchanged(cfg *llm.BotConfig, expectedUpdateAt int64, meta AgentVersionMeta) error {
	return s.updateAgent(cfg, meta, &expectedUpdateAt)
}

func (s *Store) updateAgent(cfg *llm.BotConfig, meta AgentVersionMeta, expectedUpdateAt *int64) (err error) {
	if err = validateAgentVersionMeta(meta); err != nil {
		return err
	}

	tx, err := s.db.Beginx()
	if err != nil {
		return fmt.Errorf("failed to begin agent update transaction: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	// Share-lock before acquiring the agent row lock (same lock order as
	// UpdateConfig) so concurrent agent updates run in parallel while a
	// config save remapping MCP server origins cannot miss an edit.
	if _, err = tx.Exec("SELECT pg_advisory_xact_lock_shared($1, $2)", configSaveLockNamespace, configSaveLockKey); err != nil {
		return fmt.Errorf("failed to lock agent update transaction: %w", err)
	}

	current, err := lockActiveAgentTx(tx, cfg.ID)
	if err != nil {
		return err
	}
	if current == nil {
		return fmt.Errorf("agent %q not found or already deleted", cfg.ID)
	}
	if expectedUpdateAt != nil && current.UpdateAt != *expectedUpdateAt {
		return ErrAgentChanged
	}

	latest, latestConfig, _, err := ensureCurrentAgentVersionTx(tx, current)
	if err != nil {
		return err
	}

	// Millisecond timestamps can collide when create and update run in the same ms; ensure UpdateAt advances.
	now := model.GetMillis()
	if floor := max(cfg.UpdateAt, current.UpdateAt); now <= floor {
		now = floor + 1
	}
	cfg.UpdateAt = now

	result, err := tx.Exec(
		`UPDATE Agents_UserAgents SET
			DisplayName = $1,
			Username = $2,
			ServiceID = $3,
			CustomInstructions = $4,
			ChannelAccessLevel = $5,
			ChannelIDs = $6,
			UserAccessLevel = $7,
			UserIDs = $8,
			TeamIDs = $9,
			AdminUserIDs = $10,
			EnabledTools = $11,
			AutoEnableNewMCPTools = $12,
			mcp_dynamic_tool_loading = $13,
			Model = $14,
			EnableVision = $15,
			DisableTools = $16,
			EnabledNativeTools = $17,
			ReasoningEnabled = $18,
			ReasoningEffort = $19,
			ThinkingBudget = $20,
			StructuredOutputEnabled = $21,
			MaxToolTurns = $22,
			UseServiceAccountAuth = $23,
			ScopedChannelMode = $24,
			ScopedExtraChannelIDs = $25,
			Skills = $26,
			UpdateAt = $27
		WHERE ID = $28 AND DeleteAt = 0`,
		cfg.DisplayName,
		cfg.Name,
		cfg.ServiceID,
		cfg.CustomInstructions,
		int(cfg.ChannelAccessLevel),
		marshalJSONSlice(cfg.ChannelIDs),
		int(cfg.UserAccessLevel),
		marshalJSONSlice(cfg.UserIDs),
		marshalJSONSlice(cfg.TeamIDs),
		marshalJSONSlice(cfg.AdminUserIDs),
		marshalJSONSlice(cfg.EnabledMCPTools),
		cfg.AutoEnableNewMCPTools,
		cfg.MCPDynamicToolLoading,
		cfg.Model,
		cfg.EnableVision,
		cfg.DisableTools,
		marshalJSONSlice(cfg.EnabledNativeTools),
		cfg.ReasoningEnabled,
		cfg.ReasoningEffort,
		cfg.ThinkingBudget,
		cfg.StructuredOutputEnabled, //nolint:staticcheck // deprecated field persisted verbatim for compatibility
		cfg.MaxToolTurns,
		cfg.UseServiceAccountAuth,
		cfg.ScopedChannelMode,
		marshalJSONSlice(cfg.ScopedExtraChannelIDs),
		marshalSkills(cfg.Skills),
		cfg.UpdateAt,
		cfg.ID,
	)
	if err != nil {
		return fmt.Errorf("failed to update agent %q: %w", cfg.ID, err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected for agent %q: %w", cfg.ID, err)
	}
	if rowsAffected == 0 {
		return fmt.Errorf("agent %q not found or already deleted", cfg.ID)
	}

	snapshot := agentVersionSnapshot(cfg)
	if _, err = insertAgentVersionTx(tx, cfg.ID, latest+1, snapshot, meta, changedVersionFields(latestConfig, snapshot), now); err != nil {
		return err
	}
	if err = s.pruneAgentVersionsTx(tx, cfg.ID, latest+1); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit agent update: %w", err)
	}

	return nil
}

// DeleteAgent performs a soft delete by setting DeleteAt to the current
// timestamp, and permanently deletes every version of the agent.
func (s *Store) DeleteAgent(id string) (err error) {
	tx, err := s.db.Beginx()
	if err != nil {
		return fmt.Errorf("failed to begin agent delete transaction: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	result, err := tx.Exec(
		`UPDATE Agents_UserAgents SET DeleteAt = $1 WHERE ID = $2 AND DeleteAt = 0`,
		model.GetMillis(),
		id,
	)
	if err != nil {
		return fmt.Errorf("failed to delete agent %q: %w", id, err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected for agent %q: %w", id, err)
	}
	if rowsAffected == 0 {
		return fmt.Errorf("agent %q not found or already deleted", id)
	}

	if _, err = tx.Exec(`DELETE FROM Agents_AgentVersions WHERE AgentID = $1`, id); err != nil {
		return fmt.Errorf("failed to delete versions of agent %q: %w", id, err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit agent delete: %w", err)
	}
	return nil
}

// RemapAgentMCPServerOrigins rewrites EnabledMCPTools entries on active agents
// whose normalized ServerOrigin appears in remaps (old normalized origin ->
// new origin) inside one transaction. Returns the IDs of agents that were
// updated.
func (s *Store) RemapAgentMCPServerOrigins(remaps map[string]string) ([]string, error) {
	if len(remaps) == 0 {
		return nil, nil
	}

	tx, err := s.db.Beginx()
	if err != nil {
		return nil, fmt.Errorf("failed to begin agent MCP origin remap transaction: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if _, err = tx.Exec("SELECT pg_advisory_xact_lock($1, $2)", configSaveLockNamespace, configSaveLockKey); err != nil {
		return nil, fmt.Errorf("failed to lock agent MCP origin remap transaction: %w", err)
	}

	updatedIDs, err := s.remapAgentMCPServerOriginsInTx(tx, remaps, s.agentVersionsToKeep.Load())
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("failed to commit agent MCP origin remap: %w", err)
	}
	return updatedIDs, nil
}

// remapAgentMCPServerOriginsInTx locks and updates every active agent matching
// remaps inside the caller's transaction (ascending ID order with FOR UPDATE
// under the exclusive config save advisory lock), pruning history against
// versionsToKeep. Any error fails the caller's transaction so config and agent
// state never diverge.
func (s *Store) remapAgentMCPServerOriginsInTx(tx *sqlx.Tx, remaps map[string]string, versionsToKeep int64) ([]string, error) {
	if len(remaps) == 0 {
		return nil, nil
	}

	var rows []agentRow
	if err := tx.Select(&rows,
		`SELECT `+agentSelectColumns+`
		FROM Agents_UserAgents
		WHERE DeleteAt = 0
		ORDER BY ID ASC
		FOR UPDATE`,
	); err != nil {
		return nil, fmt.Errorf("failed to list agents for MCP origin remap: %w", err)
	}

	var updatedIDs []string
	for i := range rows {
		current, parseErr := rows[i].toBotConfig()
		if parseErr != nil {
			return nil, parseErr
		}

		remapped, changed := llm.RemapEnabledMCPTools(current.EnabledMCPTools, remaps)
		if !changed {
			continue
		}

		latest, latestConfig, _, err := ensureCurrentAgentVersionTx(tx, current)
		if err != nil {
			return nil, err
		}

		now := model.GetMillis()
		if now <= current.UpdateAt {
			now = current.UpdateAt + 1
		}
		current.EnabledMCPTools = remapped
		current.UpdateAt = now

		if _, err = tx.Exec(
			`UPDATE Agents_UserAgents SET EnabledTools = $1, UpdateAt = $2 WHERE ID = $3 AND DeleteAt = 0`,
			marshalJSONSlice(current.EnabledMCPTools),
			current.UpdateAt,
			current.ID,
		); err != nil {
			return nil, fmt.Errorf("failed to remap MCP server origins on agent %q: %w", current.ID, err)
		}

		snapshot := agentVersionSnapshot(current)
		if _, err = insertAgentVersionTx(tx, current.ID, latest+1, snapshot, SystemAgentVersionMeta(), changedVersionFields(latestConfig, snapshot), now); err != nil {
			return nil, err
		}
		if err = pruneAgentVersionsWithLimitTx(tx, current.ID, latest+1, versionsToKeep); err != nil {
			return nil, err
		}
		updatedIDs = append(updatedIDs, current.ID)
	}
	return updatedIDs, nil
}
