// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"fmt"
	"strings"
	"time"

	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	cacheKeyPrefix = "mcp_tools_cache_v1_"
	cacheTTL       = 8 * 24 * time.Hour // 8 days

	listKeysPageSize = 1000
)

// CachedTools represents a cached set of tools for a specific MCP server
type CachedTools struct {
	Tools      map[string]*mcp.Tool `json:"tools"`
	Timestamp  time.Time            `json:"timestamp"`
	ServerURL  string               `json:"server_url"`
	ServerName string               `json:"server_name"`
	Shared     bool                 `json:"shared"`
}

// KVStore interface for key-value operations
type KVStore interface {
	Get(key string, o any) error
	Set(key string, value any, options ...pluginapi.KVSetOption) (bool, error)
	Delete(key string) error
	ListKeys(page, count int, options ...pluginapi.ListKeysOption) ([]string, error)
}

// Logger interface for logging operations
type Logger interface {
	Debug(msg string, keyValuePairs ...any)
	Info(msg string, keyValuePairs ...any)
	Warn(msg string, keyValuePairs ...any)
	Error(msg string, keyValuePairs ...any)
}

// ToolsCache manages the global cache of MCP tools across all users
// It uses the KV store directly for HA mode compatibility
type ToolsCache struct {
	kvAPI KVStore
	log   Logger
}

// NewToolsCache creates a new ToolsCache instance
func NewToolsCache(kvAPI KVStore, log Logger) *ToolsCache {
	return &ToolsCache{
		kvAPI: kvAPI,
		log:   log,
	}
}

// GetTools retrieves cached tools for a server, returns nil if missing
func (tc *ToolsCache) GetTools(serverID string) map[string]*mcp.Tool {
	return tc.GetToolsForURL(serverID, "")
}

// GetToolsForURL retrieves cached tools for a server when the cached entry was
// fetched from serverURL (or any URL when serverURL is empty). A URL mismatch
// is treated as a cache miss so query or path edits discover fresh tools across
// every cluster node without waiting for cache expiry.
func (tc *ToolsCache) GetToolsForURL(serverID, serverURL string) map[string]*mcp.Tool {
	key := tc.buildCacheKey(serverID)

	var cached CachedTools
	err := tc.kvAPI.Get(key, &cached)
	if err != nil {
		tc.log.Error("Failed to retrieve tools cache from KV store", "serverID", serverID, "error", err)
		return nil
	}

	// Older entries may contain a personal OAuth catalog, including writes
	// from a peer that hasn't upgraded yet.
	if !cached.Shared || cached.Tools == nil || cached.Timestamp.IsZero() {
		tc.log.Debug("Cache miss for server", "serverID", serverID)
		return nil
	}
	if serverURL != "" && cached.ServerURL != serverURL {
		tc.log.Debug("Cache miss for server due to URL change", "serverID", serverID)
		return nil
	}

	tc.log.Debug("Cache hit for server", "serverID", serverID, "tools", len(cached.Tools))
	return cached.Tools
}

// SetTools updates the cache for a server and persists to KV store
func (tc *ToolsCache) SetTools(serverID string, serverName string, serverURL string, tools map[string]*mcp.Tool, timestamp time.Time) error {
	cached := &CachedTools{
		Tools:      tools,
		Timestamp:  timestamp,
		ServerURL:  serverURL,
		ServerName: serverName,
		Shared:     true,
	}

	// Persist directly to KV store
	// Set returns (false, err) if DB error occurred
	// Set returns (false, nil) if the value was not set
	// Set returns (true, nil) if the value was set
	key := tc.buildCacheKey(serverID)
	success, err := tc.kvAPI.Set(key, cached, pluginapi.SetExpiry(cacheTTL))
	if err != nil {
		tc.log.Error("Failed to persist tools cache to KV store (DB error)", "serverID", serverID, "error", err)
		return fmt.Errorf("failed to persist cache: %w", err)
	}
	if !success {
		tc.log.Warn("Tools cache was not persisted to KV store", "serverID", serverID)
		return fmt.Errorf("cache was not persisted for server %s", serverID)
	}

	tc.log.Debug("Updated tools cache for server", "serverID", serverID, "tools", len(tools))
	return nil
}

// InvalidateServer removes a server's cache entry from KV store
// Delete returns no error for non-existent keys, only errors on actual failures
func (tc *ToolsCache) InvalidateServer(serverID string) error {
	key := tc.buildCacheKey(serverID)
	err := tc.kvAPI.Delete(key)
	if err != nil {
		tc.log.Error("Failed to delete tools cache from KV store", "serverID", serverID, "error", err)
		return fmt.Errorf("failed to delete cache: %w", err)
	}

	tc.log.Debug("Invalidated tools cache for server (deleted if existed)", "serverID", serverID)
	return nil
}

// ClearAll removes all cached tools from KV store.
func (tc *ToolsCache) ClearAll() (int, error) {
	tc.log.Info("Clearing all MCP tools cache entries")

	// The KV store has no server-side prefix filter, so every page is listed.
	// Keys are collected before deleting so deletions do not shift later pages.
	var keys []string
	for page := 0; ; page++ {
		pageKeys, err := tc.kvAPI.ListKeys(page, listKeysPageSize)
		if err != nil {
			tc.log.Error("Failed to list cache keys from KV store", "error", err)
			return 0, fmt.Errorf("failed to list cache keys: %w", err)
		}
		for _, key := range pageKeys {
			if strings.HasPrefix(key, cacheKeyPrefix) {
				keys = append(keys, key)
			}
		}
		if len(pageKeys) < listKeysPageSize {
			break
		}
	}

	clearedCount := 0
	for _, key := range keys {
		if err := tc.kvAPI.Delete(key); err != nil {
			tc.log.Warn("Failed to delete cache key", "key", key, "error", err)
			continue
		}
		clearedCount++
	}

	tc.log.Info("Cleared MCP tools cache", "clearedCount", clearedCount)
	return clearedCount, nil
}

// buildCacheKey constructs the KV store key for a server
func (tc *ToolsCache) buildCacheKey(serverID string) string {
	return cacheKeyPrefix + serverID
}
