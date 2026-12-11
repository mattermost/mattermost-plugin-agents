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

func turnRunID(turn store.Turn) string {
	if turn.RunPostID != nil && *turn.RunPostID != "" {
		return *turn.RunPostID
	}
	if turn.PostID != nil && *turn.PostID != "" {
		return *turn.PostID
	}
	return ""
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

	var prevRemoteToolUseIDs map[string]struct{}
	remoteToolUseByRun := make(map[string]map[string]struct{})
	seen := make(map[string]struct{})
	var hosts []string

	for _, turn := range turns {
		blocks, err := UnmarshalBlocks(turn.Content)
		if err != nil {
			prevRemoteToolUseIDs = nil
			continue
		}

		// Match tool_result blocks to their issuing assistant turn (scoped by
		// RunPostID/PostID when present, falling back to the immediately
		// preceding assistant turn) so out-of-order approvals still restore
		// hosts while a reused tool-call ID in a later embedded turn cannot
		// promote an embedded result into a remote MCP result.
		var turnRemoteToolUseIDs map[string]struct{}
		for _, block := range blocks {
			if block.Type == BlockTypeToolUse && block.ID != "" && isExternalHTTPRemoteOrigin(block.ServerOrigin) {
				if turnRemoteToolUseIDs == nil {
					turnRemoteToolUseIDs = make(map[string]struct{})
				}
				turnRemoteToolUseIDs[block.ID] = struct{}{}
			}
		}

		runID := turnRunID(turn)
		if turn.Role == "assistant" && runID != "" {
			remoteToolUseByRun[runID] = turnRemoteToolUseIDs
		}

		for _, block := range blocks {
			if block.Type != BlockTypeToolResult || block.ToolUseID == "" || block.Status != StatusSuccess {
				continue
			}
			if !includeUnshared && (block.Shared == nil || !*block.Shared) {
				continue
			}
			_, inCurrent := turnRemoteToolUseIDs[block.ToolUseID]
			inIssuing := false
			if runID != "" {
				_, inIssuing = remoteToolUseByRun[runID][block.ToolUseID]
			} else {
				_, inIssuing = prevRemoteToolUseIDs[block.ToolUseID]
			}
			if !inCurrent && !inIssuing {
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

		if turn.Role == "assistant" {
			prevRemoteToolUseIDs = turnRemoteToolUseIDs
		} else if turn.Role != "tool_result" {
			prevRemoteToolUseIDs = nil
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
