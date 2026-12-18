// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"errors"
	"slices"

	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

var (
	ErrCatalogRemoteOwnerRequired = errors.New("catalog request remote pool owner is required")
	ErrCatalogInvokerRequired     = errors.New("catalog request invoking user ID is required")
	ErrClientManagerClosed        = errors.New("MCP client manager is closed")
	ErrCatalogScopedRunInvalid    = errors.New("scoped catalog request needs a live run for its service-account bot")
)

const (
	ServerKindRemote   = "remote"
	ServerKindEmbedded = "embedded"
	ServerKindPlugin   = "plugin"
	ServerKindBuiltin  = "builtin"
)

// CatalogRequest identifies whose MCP tool catalog to build. GetTools
// validates it fail-closed, so a zero value never yields tools.
type CatalogRequest struct {
	// RemoteOwnerID keys the pooled remote-server connections: the user in
	// user mode, the agent's bot in service-account mode.
	RemoteOwnerID string
	// InvokingUserID is who embedded and plugin servers connect as, in both modes.
	InvokingUserID string
	// ServiceAccount selects admin SA headers (and fail-closed exclusion of
	// remotes without them) instead of per-user OAuth for remote servers.
	ServiceAccount bool
	// Scoped, when set, connects the embedded server through this run's
	// scoped session instead of InvokingUserID's session, and limits the
	// catalog to ScopedCatalogAllows. InvokingUserID is still the subject of
	// access policy.
	Scoped *ScopedRun
	// IgnoreAccessPolicy lists servers the invoker's access policy denies. Only
	// for a system admin configuring an agent; never for a runtime catalog.
	IgnoreAccessPolicy bool
	// IncludeDisabledTools keeps admin-disabled tools on enabled servers in the
	// returned catalog so agent configuration UIs can show why they are unavailable.
	// Never set for runtime tool execution.
	IncludeDisabledTools bool
}

// CatalogAccess is one request-scoped catalog result. PluginServers and
// DeniedOrigins are the exact snapshots used to evaluate policy, plan
// connections, and filter Tools. Catalog renderers must reuse them instead of
// sampling the live plugin registry or evaluating policy again.
type CatalogAccess struct {
	Tools         []llm.Tool
	Errors        *Errors
	DeniedOrigins map[string]bool
	PluginServers []PluginServerConfig
}

// unavailableAccess is returned when access policy could not be evaluated.
func unavailableAccess(err error) CatalogAccess {
	return CatalogAccess{Errors: &Errors{Errors: []error{err}}}
}

// Unavailable reports whether access policy could not be evaluated (an
// invalid request, or the manager is closed). DeniedOrigins is then empty
// rather than complete, so callers must treat every server as denied.
func (a CatalogAccess) Unavailable() bool {
	if a.Errors == nil {
		return false
	}
	return slices.ContainsFunc(a.Errors.Errors, func(err error) bool {
		return errors.Is(err, ErrCatalogRemoteOwnerRequired) || errors.Is(err, ErrCatalogInvokerRequired) || errors.Is(err, ErrCatalogScopedRunInvalid) || errors.Is(err, ErrClientManagerClosed)
	})
}

// UserCatalogRequest is the per-user catalog: remotes and embedded/plugin all
// authenticate as userID.
func UserCatalogRequest(userID string) CatalogRequest {
	return CatalogRequest{RemoteOwnerID: userID, InvokingUserID: userID}
}

// ServiceAccountCatalogRequest is the service-account catalog: remotes pooled
// by remoteOwnerID with admin SA headers, embedded/plugin connected as
// invokingUserID.
func ServiceAccountCatalogRequest(remoteOwnerID, invokingUserID string) CatalogRequest {
	return CatalogRequest{RemoteOwnerID: remoteOwnerID, InvokingUserID: invokingUserID, ServiceAccount: true}
}

// ScopedCatalogRequest is a scoped run's catalog: remotes pooled by the run's
// bot with service-account headers, the embedded server reached through the
// run's scoped session, and no plugin MCP servers. Access policy is evaluated
// for requesterID.
func ScopedCatalogRequest(run *ScopedRun, requesterID string) CatalogRequest {
	return CatalogRequest{RemoteOwnerID: run.BotUserID(), InvokingUserID: requesterID, ServiceAccount: true, Scoped: run}
}

func (r CatalogRequest) validate() error {
	if r.RemoteOwnerID == "" {
		return ErrCatalogRemoteOwnerRequired
	}
	if r.InvokingUserID == "" {
		return ErrCatalogInvokerRequired
	}
	if r.Scoped != nil && (!r.ServiceAccount || r.Scoped.Session() == nil || r.Scoped.Closed() || r.Scoped.BotUserID() != r.RemoteOwnerID) {
		return ErrCatalogScopedRunInvalid
	}
	return nil
}

func (r CatalogRequest) remoteKey() clientKey {
	kind := clientKindUserRemote
	if r.ServiceAccount {
		kind = clientKindSARemote
	}
	return clientKey{userID: r.RemoteOwnerID, kind: kind}
}

// ServerKind reports the wire kind for an MCP server origin: remote, embedded,
// plugin, or builtin for the allowlist origin of the plugin's own tools. An
// empty origin maps to remote.
func ServerKind(origin string) string {
	origin = llm.NormalizeMCPServerOrigin(origin)
	switch {
	case origin == EmbeddedClientKey:
		return ServerKindEmbedded
	case origin == llm.BuiltinToolsOrigin:
		return ServerKindBuiltin
	case isPluginOrigin(origin):
		return ServerKindPlugin
	default:
		return ServerKindRemote
	}
}

func isPluginOrigin(origin string) bool {
	_, ok := config.PluginIDFromOrigin(origin)
	return ok
}
