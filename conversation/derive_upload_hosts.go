// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversation

import (
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
)

// isExternalHTTPRemoteOrigin reports whether serverOrigin identifies an
// external HTTP/HTTPS remote MCP server (excluding built-in, embedded
// Mattermost, and internal plugin MCP servers).
func isExternalHTTPRemoteOrigin(serverOrigin string) bool {
	if !mcp.IsRemoteServerOrigin(serverOrigin) {
		return false
	}
	normalized := llm.NormalizeMCPServerOrigin(serverOrigin)
	return strings.HasPrefix(normalized, "https://") || strings.HasPrefix(normalized, "http://")
}

// DeriveAllowedUploadHosts returns the deduplicated HTTPS hostnames that
// appeared in successful tool results from external remote MCP servers in the
// conversation history. Embedded Mattermost tool results (e.g. read_channel)
// are excluded so untrusted channel posts cannot inject upload destinations.
// When includeUnshared is false, results that have not been shared with the
// channel are skipped.
func DeriveAllowedUploadHosts(turns []store.Turn, includeUnshared bool) []string {
	if len(turns) == 0 {
		return nil
	}

	remoteToolUseIDs := make(map[string]struct{})
	seen := make(map[string]struct{})
	var hosts []string

	for _, turn := range turns {
		blocks, err := UnmarshalBlocks(turn.Content)
		if err != nil {
			continue
		}
		for _, block := range blocks {
			switch block.Type {
			case BlockTypeToolUse:
				if block.ID != "" && isExternalHTTPRemoteOrigin(block.ServerOrigin) {
					remoteToolUseIDs[block.ID] = struct{}{}
				}
			case BlockTypeToolResult:
				if block.ToolUseID == "" || block.Status != StatusSuccess {
					continue
				}
				if !includeUnshared && (block.Shared == nil || !*block.Shared) {
					continue
				}
				if _, ok := remoteToolUseIDs[block.ToolUseID]; !ok {
					continue
				}
				for _, host := range llm.ExtractHTTPSHostsFromText(block.Content) {
					if _, dup := seen[host]; dup {
						continue
					}
					seen[host] = struct{}{}
					hosts = append(hosts, host)
				}
			}
		}
	}

	return hosts
}

// RestoreAllowedUploadHostsFromTurns seeds llmCtx's upload-host allowlist from
// retained remote MCP tool results in conversation history.
func RestoreAllowedUploadHostsFromTurns(llmCtx *llm.Context, turns []store.Turn, includeUnshared bool) {
	if llmCtx == nil {
		return
	}
	llmCtx.AddAllowedUploadHosts(DeriveAllowedUploadHosts(turns, includeUnshared)...)
}
