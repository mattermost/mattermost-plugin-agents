// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"context"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/model"
)

// agentIdentity names the agent run a plugin MCP tool call belongs to. It is
// derived from server-side turn state only and travels to the source plugin
// as the pluginmcp agent identity headers.
type agentIdentity struct {
	// userID is the requester the identity was derived for. The transport
	// sends the identity only on a connection that acts for the same user.
	userID string
	// botUserID is the acting agent's bot user ID. The identity is empty
	// without it.
	botUserID string
	// conversationID is the Agents conversation, when the run has one.
	conversationID string
	// postID is the agent's response post for the run, when it has one.
	postID string
}

type agentIdentityKey struct{}

// agentIdentityFromLLMContext derives the identity of the run llmContext
// belongs to. It returns the zero identity unless the requester and the bot
// are valid IDs; a malformed conversation or post ID is left out.
func agentIdentityFromLLMContext(llmContext *llm.Context) agentIdentity {
	if llmContext == nil || llmContext.RequestingUser == nil {
		return agentIdentity{}
	}
	if !model.IsValidId(llmContext.RequestingUser.Id) || !model.IsValidId(llmContext.BotUserID) {
		return agentIdentity{}
	}
	identity := agentIdentity{
		userID:    llmContext.RequestingUser.Id,
		botUserID: llmContext.BotUserID,
	}
	if model.IsValidId(llmContext.ConversationID) {
		identity.conversationID = llmContext.ConversationID
	}
	if model.IsValidId(llmContext.ResponsePostID) {
		identity.postID = llmContext.ResponsePostID
	}
	return identity
}

func withAgentIdentity(ctx context.Context, identity agentIdentity) context.Context {
	return context.WithValue(ctx, agentIdentityKey{}, identity)
}

// agentIdentityFor returns the identity attached to ctx when it was derived
// for userID, and the zero identity otherwise, so an identity can never be
// sent on another user's connection.
func agentIdentityFor(ctx context.Context, userID string) agentIdentity {
	identity, ok := ctx.Value(agentIdentityKey{}).(agentIdentity)
	if !ok || userID == "" || identity.userID != userID || identity.botUserID == "" {
		return agentIdentity{}
	}
	return identity
}
