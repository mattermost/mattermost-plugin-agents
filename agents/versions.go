// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package agents

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"

	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
)

const (
	DefaultVersionPageSize = 50
	MaxVersionPageSize     = 200
	MaxDeleteVersions      = 1000
)

// ListVersions returns one page of versions for an agent userID manages.
func (m *Manager) ListVersions(ctx context.Context, userID, agentID string, before, limit int) (store.AgentVersionPage, error) {
	if _, err := m.LoadManageable(ctx, agentID, userID, "not authorized to view this agent's history", nil); err != nil {
		return store.AgentVersionPage{}, err
	}
	if before < 0 || before > math.MaxInt32 {
		return store.AgentVersionPage{}, fmt.Errorf("%w: invalid before %d: must be between 0 and %d", ErrValidation, before, math.MaxInt32)
	}
	if limit <= 0 {
		limit = DefaultVersionPageSize
	}
	page, err := m.Store.ListAgentVersions(agentID, before, min(limit, MaxVersionPageSize))
	if err != nil {
		return store.AgentVersionPage{}, fmt.Errorf("failed to list agent versions: %w", err)
	}
	return page, nil
}

// GetVersion returns one version snapshot for an agent userID manages.
func (m *Manager) GetVersion(ctx context.Context, userID, agentID string, version int) (*store.AgentVersionDetail, error) {
	if _, err := m.LoadManageable(ctx, agentID, userID, "not authorized to view this agent's history", nil); err != nil {
		return nil, err
	}
	if version < 1 || version > math.MaxInt32 {
		return nil, fmt.Errorf("%w: invalid version %d: must be a positive integer", ErrValidation, version)
	}
	detail, err := m.Store.GetAgentVersion(agentID, version)
	if err != nil {
		return nil, fmt.Errorf("failed to get agent version: %w", err)
	}
	if detail == nil {
		return nil, fmt.Errorf("%w: version %d of this agent does not exist", ErrVersionNotFound, version)
	}
	return detail, nil
}

// RestoreVersion restores agentID to version, saving it as a new latest version.
func (m *Manager) RestoreVersion(ctx context.Context, userID, agentID string, version int) (*llm.BotConfig, error) {
	rec := audit.RecordFromContext(ctx)
	audit.AddParam(rec, audit.KeyAgentID, audit.TruncateID(agentID))

	cfg, err := m.LoadManageable(ctx, agentID, userID, "not authorized to modify this agent", nil)
	if err != nil {
		return nil, err
	}
	if version < 1 || version > math.MaxInt32 {
		return nil, fmt.Errorf("%w: invalid version %d: must be a positive integer", ErrValidation, version)
	}
	audit.AddParam(rec, "version", version)

	detail, err := m.Store.GetAgentVersion(agentID, version)
	if err != nil {
		return nil, fmt.Errorf("failed to get agent version: %w", err)
	}
	if detail == nil {
		return nil, fmt.Errorf("%w: version %d of this agent does not exist", ErrVersionNotFound, version)
	}

	pluginCfg, err := m.LoadPluginConfig()
	if err != nil {
		return nil, err
	}
	if !serviceIDExistsInConfig(pluginCfg, detail.Config.ServiceID) {
		return nil, fmt.Errorf("%w: this version uses an AI service that no longer exists; restore a different version or edit the agent to choose a service", ErrValidation)
	}
	if cfg.UserAccessLevel == llm.UserAccessLevelAttributeBased &&
		detail.Config.UserAccessLevel != llm.UserAccessLevelAttributeBased {
		return nil, fmt.Errorf("%w: this version uses a different user access level; change user access on the Access tab before restoring", ErrValidation)
	}

	input := UpdateInput{Fields: FieldsFromConfig(&detail.Config)}
	return m.updateLoaded(ctx, userID, cfg, pluginCfg, input, store.AgentVersionMeta{
		ActorID:             userID,
		Source:              store.AgentVersionSourceRestore,
		RestoredFromVersion: version,
	})
}

// DeleteVersions permanently deletes specific historical versions or all
// previous versions of an agent userID manages.
func (m *Manager) DeleteVersions(ctx context.Context, userID, agentID string, versions []int, all bool) (int64, error) {
	audit.AddParam(audit.RecordFromContext(ctx), audit.KeyAgentID, audit.TruncateID(agentID))

	if _, err := m.LoadManageable(ctx, agentID, userID, "not authorized to modify this agent", nil); err != nil {
		return 0, err
	}
	return m.DeleteVersionsPrechecked(ctx, agentID, versions, all)
}

// DeleteVersionsPrechecked deletes versions after the caller has already run
// LoadManageable (used by REST handlers to authorize before decoding JSON).
func (m *Manager) DeleteVersionsPrechecked(ctx context.Context, agentID string, versions []int, all bool) (int64, error) {
	rec := audit.RecordFromContext(ctx)
	audit.AddParam(rec, "all", all)

	var deleted int64
	var err error
	switch {
	case all && len(versions) > 0:
		return 0, fmt.Errorf("%w: send either versions or all, not both", ErrValidation)
	case all:
		deleted, err = m.Store.DeletePreviousAgentVersions(agentID)
	case len(versions) == 0:
		return 0, fmt.Errorf("%w: versions must list at least one version, or set all", ErrValidation)
	case len(versions) > MaxDeleteVersions:
		return 0, fmt.Errorf("%w: at most %d versions can be deleted at once", ErrValidation, MaxDeleteVersions)
	default:
		versionStrs := make([]string, 0, len(versions))
		for _, v := range versions {
			if v < 1 || v > math.MaxInt32 {
				return 0, fmt.Errorf("%w: invalid version %d: must be a positive integer", ErrValidation, v)
			}
			versionStrs = append(versionStrs, strconv.Itoa(v))
		}
		audit.AddParam(rec, "versions", versionStrs)
		deleted, err = m.Store.DeleteAgentVersions(agentID, versions)
	}
	if errors.Is(err, store.ErrCurrentAgentVersion) {
		return 0, fmt.Errorf("%w: %w", ErrValidation, err)
	}
	if err != nil {
		return 0, fmt.Errorf("failed to delete agent versions: %w", err)
	}
	audit.AddParam(rec, "deleted", deleted)
	return deleted, nil
}
