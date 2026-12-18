// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package llmcontext

import (
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
)

// ToolPolicy is how the tools of a conversation turn may run. A turn derives
// it once from its resolved policy, and the turn's unattended catalog filter,
// its tool runner's per-call approval check and its decision to share auto-run
// results all read this one value, so they cannot drift apart. The LLM Bridge
// and the scoped channel mode decision do not use it yet.
type ToolPolicy struct {
	// Enabled reports whether tool calls may run on the turn at all.
	Enabled bool
	// DirectMessage reports whether the turn runs in the requester's direct
	// message with the agent, where the auto_run policy applies and results
	// are shared with the requester only.
	DirectMessage bool
	// UnattendedOnly limits the catalog to tools that may run with nobody
	// present to approve them; see KeepUnattended.
	UnattendedOnly bool
	// License gates remote and plugin MCP tools, checked on every call; nil
	// fails closed.
	License *enterprise.LicenseChecker
	// Checker reads the admin's per-tool MCP policies.
	Checker mcp.ToolPolicyChecker
}

// AutoRunFunc returns the tool runner's approval check for llmCtx: whether
// each call runs without asking the requester.
func (p ToolPolicy) AutoRunFunc(llmCtx *llm.Context) func(llm.ToolCall) bool {
	return func(tc llm.ToolCall) bool {
		return p.autoRuns(llmCtx, tc, true)
	}
}

// SharesResults reports whether the results of calls, which the turn already
// ran without asking, may be written as shared, skipping the result-approval
// step. DM results always are; in a channel every call must be one the policy
// auto-runs there. Scoped session liveness is not re-checked: the calls ran
// while the session was live, and a revocation afterwards must not hide
// results that already executed.
func (p ToolPolicy) SharesResults(llmCtx *llm.Context, calls []llm.ToolCall) bool {
	if p.DirectMessage {
		return true
	}
	if len(calls) == 0 {
		return false
	}
	for _, tc := range calls {
		if !p.autoRuns(llmCtx, tc, false) {
			return false
		}
	}
	return true
}

// KeepUnattended reports whether a run nobody is present to approve may use
// tool: MCP meta-tools and auto-execute built-ins, which never need approval,
// and MCP tools whose enabled policy is auto_run_everywhere.
func (p ToolPolicy) KeepUnattended(tool llm.Tool) bool {
	if mcp.IsMCPMetaTool(tool.Name) || isAutoExecuteBuiltIn(tool) {
		return true
	}
	if tool.ServerOrigin == "" {
		return false
	}
	policy, enabled := p.Checker.GetToolPolicy(tool.ServerOrigin, llm.BareMCPToolName(tool.Name))
	return mcp.IsToolPolicyAutoRunEverywhere(policy) && enabled
}

// RemoteMCPLicensed reports whether a tool from serverOrigin may run, or have
// its output shared, under license: remote and plugin MCP servers need the
// remote MCP license. A nil license fails closed.
func RemoteMCPLicensed(license *enterprise.LicenseChecker, serverOrigin string) bool {
	return !mcp.IsRemoteServerOrigin(serverOrigin) || license.Allows(enterprise.CapRemoteMCP)
}

func (p ToolPolicy) autoRuns(llmCtx *llm.Context, tc llm.ToolCall, checkSessionLive bool) bool {
	if !p.Enabled {
		return false
	}
	if isMCPMetaToolCall(tc, llmCtx) {
		return true
	}
	if llmCtx == nil {
		return false
	}
	lookup, found := llmCtx.Tools.LookupTool(tc.Name, tc.ServerOrigin)
	if !found || !RemoteMCPLicensed(p.License, lookup.ServerOrigin) {
		return false
	}
	// Once a scoped run's session has ended (run finished or agent config
	// lapsed), nothing runs unasked.
	if checkSessionLive && llmCtx.ScopedRunEnded() {
		return false
	}
	// Scoped channel mode skips approval only for tools bounded by the scoped
	// session (read-only embedded Mattermost tools) and explicitly opted-in
	// built-ins. External remote MCP tools still follow their configured tool
	// approval policy below.
	if llmCtx.ToolsScoped && (lookup.ServerOrigin == "" || mcp.ServerKind(lookup.ServerOrigin) == mcp.ServerKindEmbedded) {
		if lookup.Tool.UserInteraction != "" {
			return false
		}
		// A tool the admin has disabled never runs, whatever the catalog
		// holds. Built-ins have no per-tool policy.
		if lookup.ServerOrigin != "" {
			if _, enabled := p.Checker.GetToolPolicy(lookup.ServerOrigin, lookup.BareName); !enabled {
				return false
			}
		}
		return true
	}
	// Only honored for built-ins: an MCP tool carrying the flag must
	// still go through policy.
	if isAutoExecuteBuiltIn(lookup.Tool) {
		return true
	}
	policy, enabled := p.Checker.GetToolPolicy(lookup.ServerOrigin, lookup.BareName)
	if !enabled {
		return false
	}
	// The legacy auto_run policy is DM-only so a channel-visible reply
	// cannot reveal unshared tool output without an explicit Share.
	if p.DirectMessage {
		return mcp.IsToolPolicyAutoRunInDM(policy)
	}
	return mcp.IsToolPolicyAutoRunEverywhere(policy)
}

// isAutoExecuteBuiltIn reports whether the tool is a built-in flagged to run
// without approval. The flag is ignored on MCP tools.
func isAutoExecuteBuiltIn(tool llm.Tool) bool {
	return tool.AutoExecute && tool.ServerOrigin == ""
}

// isMCPMetaToolCall reports whether tc calls the catalog's dynamic-loading
// meta-tools rather than an MCP tool that shares their name.
func isMCPMetaToolCall(tc llm.ToolCall, llmCtx *llm.Context) bool {
	if !mcp.IsMCPMetaTool(tc.Name) || tc.ServerOrigin != "" {
		return false
	}
	if llmCtx == nil || llmCtx.Tools == nil {
		return true
	}
	return llmCtx.Tools.GetServerOrigin(tc.Name) == ""
}
