// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"errors"
	"fmt"
	"reflect"

	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/mattermost/mattermost/server/public/pluginapi/cluster"
)

const legacyConfigBotsMigratedKey = "legacy_config_bots_migrated"

// migrateLegacyConfigBotsToUserAgents copies config-defined bots into Agents_UserAgents once,
// then removes them from stored plugin config to avoid duplicate bot registration in EnsureBots.
// Returns true if migration was actually performed (agents were created), false if already done or no-op.
func migrateLegacyConfigBotsToUserAgents(api plugin.API, pluginAPI *pluginapi.Client, st *store.Store, cfg *config.Container) (bool, error) {
	// This runs on every config update on every node, and there is almost
	// never anything to migrate. This node's config mirrors the stored one,
	// so without bots in it skip the cluster mutex and database reads. Bots
	// still to migrate come from a migrated config.json or from a save on an
	// older node in a rolling upgrade, and either way reach this node's config.
	if len(cfg.GetBots()) == 0 {
		return false, nil
	}

	mtx, err := cluster.NewMutex(api, "ai_legacy_bots_migration")
	if err != nil {
		return false, fmt.Errorf("failed to create legacy bot migration mutex: %w", err)
	}
	mtx.Lock()
	defer mtx.Unlock()

	done, err := st.GetSystemValue(legacyConfigBotsMigratedKey)
	if err != nil {
		return false, fmt.Errorf("failed to read migration flag: %w", err)
	}
	if done == "true" {
		return false, nil
	}

	dbCfg, err := st.GetConfig()
	if err != nil {
		return false, fmt.Errorf("failed to load config: %w", err)
	}
	if dbCfg == nil || len(dbCfg.Bots) == 0 {
		// Do not mark migration complete when there are no config bots yet.
		// A save on this version can't add bots, but one on an older node in a
		// rolling upgrade can, and they arrive on a later configuration update.
		return false, nil
	}

	existingAgents, err := st.ListAgents()
	if err != nil {
		return false, fmt.Errorf("failed to list agents: %w", err)
	}
	byUsername := make(map[string]struct{}, len(existingAgents))
	for _, a := range existingAgents {
		byUsername[a.Name] = struct{}{}
	}

	previousMMBots, err := pluginAPI.Bot.List(0, 1000, pluginapi.BotOwner("mattermost-ai"), pluginapi.BotIncludeDeleted())
	if err != nil {
		return false, fmt.Errorf("failed to list mattermost bots: %w", err)
	}
	mmByUsername := make(map[string]string)
	for _, b := range previousMMBots {
		if b.DeleteAt == 0 {
			mmByUsername[b.Username] = b.UserId
		}
	}

	// If any legacy config bot still needs migration but has no Mattermost bot row,
	// defer the entire migration: do not create partial agents, wipe config, or set the flag.
	for _, bc := range dbCfg.Bots {
		if bc.Name == "" {
			continue
		}
		if _, ok := byUsername[bc.Name]; ok {
			continue
		}
		if _, ok := mmByUsername[bc.Name]; !ok {
			// Soft defer (not an error): activation can run before EnsureBots creates MM bot rows,
			// or the bot list may not yet include this owner. We retry on config updates.
			pluginAPI.Log.Warn("Deferring legacy bot migration: Mattermost bot not found", "username", bc.Name)
			return false, nil
		}
	}

	for _, bc := range dbCfg.Bots {
		if bc.Name == "" {
			continue
		}
		if _, ok := byUsername[bc.Name]; ok {
			continue
		}
		ua := legacyBotAsUserAgent(bc, mmByUsername[bc.Name])
		if createErr := st.CreateAgent(&ua, store.SystemAgentVersionMeta()); createErr != nil {
			return false, fmt.Errorf("failed to create user agent for legacy bot %q: %w", bc.Name, createErr)
		}
		byUsername[bc.Name] = struct{}{}
	}

	// Clear Bots atomically against the freshest persisted config: a blind
	// SaveConfig of the dbCfg snapshot read above could overwrite a concurrent
	// writer's changes (e.g. an admin save or the ID migration's remapped IDs).
	// If Bots itself changed since the snapshot the agents were created from,
	// defer instead of clearing a list that was never migrated; the created
	// agents are deduplicated by username on the retry.
	errBotsChanged := errors.New("config bots changed during legacy bot migration")
	saved, err := st.UpdateConfig(func(prev *config.Config) (config.Config, error) {
		if prev == nil {
			return config.Config{}, fmt.Errorf("active config disappeared during legacy bot migration")
		}
		if !reflect.DeepEqual(prev.Bots, dbCfg.Bots) {
			return config.Config{}, errBotsChanged
		}
		next := *prev
		next.Bots = nil
		return next, nil
	})
	if errors.Is(err, errBotsChanged) {
		// Soft defer (not an error): we retry on the next config update.
		pluginAPI.Log.Warn("Deferring legacy bot migration: config bots changed concurrently")
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to save config after legacy bot migration: %w", err)
	}
	// Deliberately without notify: the caller is already servicing a config
	// update listener; notifying here would re-enter it.
	if err := cfg.StorePersistedConfigWithoutNotify(&saved); err != nil {
		return false, fmt.Errorf("failed to store config after legacy bot migration: %w", err)
	}

	if err := st.SetSystemValue(legacyConfigBotsMigratedKey, "true"); err != nil {
		return false, fmt.Errorf("failed to set migration flag: %w", err)
	}

	pluginAPI.Log.Info("Migrated legacy config bots to self-service agents table")
	return true, nil
}

// legacyBotAsUserAgent converts a config-file bot into the user agent that
// replaces it.
func legacyBotAsUserAgent(bc llm.BotConfig, botUserID string) llm.BotConfig {
	ua := bc

	// Reset identity/lifecycle so store.CreateAgent assigns a new ID & timestamps.
	ua.ID = ""
	ua.BotUserID = botUserID
	ua.CreatorID = "" // migrated legacy bot has no owner
	ua.AdminUserIDs = nil
	ua.CreateAt = 0
	ua.UpdateAt = 0
	ua.DeleteAt = 0

	// Config bots predate per-agent MCP tool gating — they had access to every
	// MCP tool. Preserve that by auto-enabling new MCP tools for migrated agents.
	ua.AutoEnableNewMCPTools = true
	ua.EnabledMCPTools = nil

	// Scoped channel mode needs an explicit allowlist, which a migrated agent no
	// longer has; an admin can turn it on again on the agent.
	ua.ScopedChannelMode = false
	ua.ScopedExtraChannelIDs = nil
	return ua
}
