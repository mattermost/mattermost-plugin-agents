// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package pluginmcp

import (
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolOption configures optional Agents-specific metadata when registering a
// tool via AddTool.
type ToolOption func(*toolOptions)

type toolOptions struct {
	defaultPolicy string
}

// WithDefaultPolicy declares the default approval policy for the tool inside
// Mattermost Agents (ToolPolicyAsk, ToolPolicyAutoRunInDM, or
// ToolPolicyAutoRunEverywhere). Admin-saved policies always take precedence.
// Avoid ToolPolicyAutoRunEverywhere without good reason: it skips call
// approval, skips the channel Share/Keep-private prompt, and allows unattended
// bot runs to invoke the tool.
func WithDefaultPolicy(policy string) ToolOption {
	return func(o *toolOptions) {
		o.defaultPolicy = policy
	}
}

// AddTool registers a typed tool, prepending the sanitized plugin-ID namespace
// to tool.Name when not already present.
func AddTool[In, Out any](s *Server, tool *mcp.Tool, handler mcp.ToolHandlerFor[In, Out], opts ...ToolOption) {
	prefix := sanitizeForToolName(s.config.PluginID) + "__"
	if !strings.HasPrefix(tool.Name, prefix) {
		tool.Name = prefix + tool.Name
	}
	var cfg toolOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.defaultPolicy != "" {
		s.setDefaultToolPolicy(tool.Name, cfg.defaultPolicy)
	}
	mcp.AddTool[In, Out](s.server, tool, handler)
}

// sanitizeForToolName replaces characters outside [A-Za-z0-9_-] with '_'.
// Applies only to the LLM-facing tool-name prefix; routing and registry keys
// keep the raw plugin ID. Stricter than go-sdk because Bifrost / Anthropic
// enforce ^[a-zA-Z0-9_-]{1,128}$ on tool names.
func sanitizeForToolName(pluginID string) string {
	var b strings.Builder
	b.Grow(len(pluginID))
	for _, r := range pluginID {
		if (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	return b.String()
}
