// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package audit

// Events emitted outside the gin audit middleware. They are declared here so
// every package that emits them shares one name.
const (
	// EventAgentScopedSessionGrant: an agent's bot was granted a scoped
	// session for one channel-triggered run. The actor is the requester.
	EventAgentScopedSessionGrant = "agentScopedSessionGrant"

	// EventAgentScopedToolCall: a scoped run auto-ran a tool without asking
	// the requester. The actor is the requester.
	EventAgentScopedToolCall = "agentScopedToolCall"

	// Shared domain mutations emitted by both HTTP routes and in-process MCP.
	EventCreateAgent            = "createAgent"
	EventUpdateAgent            = "updateAgent"
	EventDeleteAgent            = "deleteAgent"
	EventRestoreAgentVersion    = "restoreAgentVersion"
	EventDeleteAgentVersions    = "deleteAgentVersions"
	EventCreateSkill            = "createSkill"
	EventUpdateSkill            = "updateSkill"
	EventDeleteSkill            = "deleteSkill"
	EventCreateRoutine          = "createRoutine"
	EventUpdateRoutine          = "updateRoutine"
	EventDeleteRoutine          = "deleteRoutine"
	EventSetRoutineEnabled      = "setRoutineEnabled"
	EventRunRoutine             = "runRoutine"
	EventCancelRoutineRun       = "cancelRoutineRun"
	EventUpdateChannelAutoReply = "updateChannelAutoReply"
	EventRenameConversation     = "renameConversation"
	EventArchiveConversation    = "archiveConversation"
)
