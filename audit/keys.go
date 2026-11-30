// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package audit

import (
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
)

// Parameter keys for object identifiers in audit records. They reuse the
// attribute key strings from telemetry/attributes.go so audit records and
// traces share one vocabulary and join without a translation table.
//
// Values must be identifiers only — never prompt content, conversation or
// channel content, tool arguments/results, tokens, or configuration values.
var (
	KeyUserID           = string(telemetry.UserID)
	KeyChannelID        = string(telemetry.ChannelID)
	KeyPostID           = string(telemetry.PostID)
	KeyThreadRootPostID = string(telemetry.ThreadRootPostID)
	KeyConversationID   = string(telemetry.ConversationID)
	KeyAgentID          = string(telemetry.AgentID)
	KeyAgentName        = string(telemetry.AgentName)
	KeyServiceID        = string(telemetry.ServiceID)
	KeyToolName         = string(telemetry.ToolName)
	KeyToolID           = string(telemetry.ToolID)
	KeyMCPServer        = string(telemetry.MCPServer)
	KeyMCPTool          = string(telemetry.MCPTool)
	KeyABACResourceType = string(telemetry.ABACResourceType)
	KeyABACResourceID   = string(telemetry.ABACResourceID)
)

const (
	// KeyChannelArtifactID identifies a channel-artifact library entry.
	KeyChannelArtifactID = "agents.channel_artifact.id"

	// KeyChannelArtifactVersion is the version a rollback targets or a delete removes.
	KeyChannelArtifactVersion = "agents.channel_artifact.version"

	// KeyCallerPluginID identifies the calling plugin on inter-plugin bridge
	// routes. It must not be named "plugin_id": the server unconditionally
	// stamps that parameter with this plugin's own ID when the record is
	// logged (see PluginAPI.LogAuditRecWithLevel), which would overwrite it.
	KeyCallerPluginID = "agents.caller_plugin.id"

	// KeyMCPPluginID identifies the target plugin of an admin operation on a
	// plugin-backed MCP server. Distinct from KeyCallerPluginID (the actor).
	KeyMCPPluginID = "agents.mcp_plugin.id"

	// KeyScopeExtraChannelCount is how many admin-picked extra channels a
	// scoped session covers; KeyScopeOpenTeamPublicChannels is whether it
	// covers every public channel on open teams.
	KeyScopeExtraChannelCount      = "agents.scope.extra_channel_count"
	KeyScopeOpenTeamPublicChannels = "agents.scope.open_team_public_channels"

	// KeyScopeTriggeringTeamPublicChannels is whether a scoped session covers
	// every public channel on the team of the channel that triggered it.
	KeyScopeTriggeringTeamPublicChannels = "agents.scope.triggering_team_public_channels"

	// KeyMCPServerKind is where a tool ran: builtin, embedded, plugin, or remote.
	KeyMCPServerKind = "agents.mcp.server_kind"

	// KeyMCPSignInsClearedServerIDs lists the remote MCP servers whose users'
	// saved sign-ins a configuration change removed.
	KeyMCPSignInsClearedServerIDs = "agents.mcp_server.signins_cleared.ids"

	// KeyMCPSignInsClearFailed marks a configuration change whose removal of
	// saved MCP sign-ins did not complete.
	KeyMCPSignInsClearFailed = "agents.mcp_server.signins_clear_failed"

	// KeyMCPURLRemappedServerIDs lists the remote MCP servers whose same-origin
	// URL change triggered remapping of agent tool grants and user preferences.
	KeyMCPURLRemappedServerIDs = "agents.mcp_server.url_remapped.ids"

	// KeyMCPURLRemappedAgentIDs lists the DB-backed agents whose EnabledMCPTools
	// were rewritten to follow a remote MCP server's same-origin URL change.
	KeyMCPURLRemappedAgentIDs = "agents.mcp_server.url_remapped_agents.ids"

	// KeyMCPPrefsRemapFailed marks a configuration change whose remapping of
	// per-user MCP provider preferences did not complete.
	KeyMCPPrefsRemapFailed = "agents.mcp_server.prefs_remap_failed"

	// KeyDictationSessionID identifies a dictation session.
	KeyDictationSessionID = "agents.dictation.session.id"

	// MetaTraceID is the meta key carrying the OpenTelemetry trace ID of the
	// request, letting an auditor pivot from an audit record to the full
	// trace of what happened.
	MetaTraceID = "trace_id"
)
