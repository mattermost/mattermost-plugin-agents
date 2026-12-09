// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package pluginmcp

import (
	"context"
	"net/http"
)

// Headers the Agents plugin sets on its inter-plugin calls to a plugin MCP
// server. ServeHTTP reads them only after the Mattermost-Plugin-ID check and
// exposes them through the getters below; handlers must not read them from
// the request directly.
const (
	// UserIDHeader carries the Mattermost user the call acts for.
	UserIDHeader = "X-Mattermost-UserID"
	// AgentBotIDHeader carries the user ID of the acting agent's bot account.
	AgentBotIDHeader = "X-Mattermost-Agent-Bot-ID"
	// ConversationIDHeader carries the ID of the Agents conversation the call
	// belongs to.
	ConversationIDHeader = "X-Mattermost-Conversation-ID"
	// PostIDHeader carries the ID of the agent's response post for the run
	// that made the call.
	PostIDHeader = "X-Mattermost-Post-ID"
	// CallSourceHeader names the Agents surface that made the call: one of
	// CallSourceAgent or CallSourceExternal.
	CallSourceHeader = "X-Mattermost-MCP-Source"
)

// Values of CallSourceHeader.
const (
	// CallSourceAgent marks a call made by one of the Agents plugin's own
	// agents, including the connection setup and tool listing it does for
	// them.
	CallSourceAgent = "agent"
	// CallSourceExternal marks a call made for an external MCP client through
	// the Agents plugin's MCP endpoint. No agent is involved.
	CallSourceExternal = "external"
)

// userIDKeyType and sessionIDKeyType are unexported context key types so
// external packages cannot inject fake caller identity under the same keys.
type (
	userIDKeyType    struct{}
	sessionIDKeyType struct{}
)

var (
	userIDKey    = userIDKeyType{}
	sessionIDKey = sessionIDKeyType{}
)

// callIdentityKeyType is the unexported context key for callIdentity, so
// external packages cannot inject an agent identity.
type callIdentityKeyType struct{}

var callIdentityKey = callIdentityKeyType{}

// callIdentity is the validated agent identity of one request.
type callIdentity struct {
	source         string
	agentBotID     string
	conversationID string
	postID         string
}

// GetUserID returns the Mattermost user ID extracted from X-Mattermost-UserID
// by ServeHTTP, or "" if none was set. Tool handlers should call this instead
// of reading headers directly.
func GetUserID(ctx context.Context) string {
	if v, ok := ctx.Value(userIDKey).(string); ok {
		return v
	}
	return ""
}

// GetCallSource returns CallSourceAgent or CallSourceExternal for a request
// from an Agents version that sends X-Mattermost-MCP-Source, or "" otherwise.
func GetCallSource(ctx context.Context) string {
	return identityFromContext(ctx).source
}

// GetAgentBotID returns the user ID of the bot account of the agent that made
// the call, or "" when no agent is involved (external clients, connection
// probes) or the value was missing or malformed. It is set only when the call
// source is CallSourceAgent.
//
// Agents sets this header only on its own inter-plugin calls, but a receiving
// plugin must still verify the ID belongs to a current Agents bot before
// attributing anything to it, and fail closed when it can't; see the README.
func GetAgentBotID(ctx context.Context) string {
	return identityFromContext(ctx).agentBotID
}

// GetConversationID returns the ID of the Agents conversation the call belongs
// to, or "". It is set only together with GetAgentBotID, and only for runs
// that have a conversation. LLM Bridge completions, which another server
// plugin starts for a user it chooses, have none; see the README.
func GetConversationID(ctx context.Context) string {
	return identityFromContext(ctx).conversationID
}

// GetPostID returns the ID of the agent's response post for the run that made
// the call, or "". It is set only together with GetAgentBotID, and only for
// runs that stream a reply into a post.
func GetPostID(ctx context.Context) string {
	return identityFromContext(ctx).postID
}

func withUserID(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, userIDKey, userID)
}

func withCallIdentity(ctx context.Context, identity callIdentity) context.Context {
	return context.WithValue(ctx, callIdentityKey, identity)
}

func identityFromContext(ctx context.Context) callIdentity {
	if v, ok := ctx.Value(callIdentityKey).(callIdentity); ok {
		return v
	}
	return callIdentity{}
}

// callIdentityFromHeaders reads the agent identity headers. Unknown sources
// and malformed IDs are dropped, and the agent fields are kept only for an
// agent call that names its bot, so a partial or inconsistent set never
// reaches a handler.
func callIdentityFromHeaders(h http.Header) callIdentity {
	var identity callIdentity
	switch source := h.Get(CallSourceHeader); source {
	case CallSourceAgent, CallSourceExternal:
		identity.source = source
	default:
		return identity
	}
	if identity.source != CallSourceAgent {
		return identity
	}
	botID := h.Get(AgentBotIDHeader)
	if !isMattermostID(botID) {
		return identity
	}
	identity.agentBotID = botID
	if id := h.Get(ConversationIDHeader); isMattermostID(id) {
		identity.conversationID = id
	}
	if id := h.Get(PostIDHeader); isMattermostID(id) {
		identity.postID = id
	}
	return identity
}

// isMattermostID reports whether s has the shape of a Mattermost ID: 26
// lowercase letters or digits.
func isMattermostID(s string) bool {
	if len(s) != 26 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// GetSessionID returns the Mattermost session ID extracted from
// X-Mattermost-Session-ID by ServeHTTP, or "" if none was set. Tool handlers
// should call this instead of reading headers directly when evaluating
// session-scoped permissions (such as ABAC file-download policies).
func GetSessionID(ctx context.Context) string {
	if v, ok := ctx.Value(sessionIDKey).(string); ok {
		return v
	}
	return ""
}

func withSessionID(ctx context.Context, sessionID string) context.Context {
	return context.WithValue(ctx, sessionIDKey, sessionID)
}
