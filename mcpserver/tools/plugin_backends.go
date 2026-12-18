// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"context"

	"github.com/mattermost/mattermost-plugin-agents/v2/agents"
	"github.com/mattermost/mattermost-plugin-agents/v2/autoreply"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/skills"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
)

// PluginBackends bundles optional in-process domain backends for plugin-owned
// MCP tools. Embedded and plugin-hosted MCP servers wire these directly;
// standalone dev servers omit them and do not advertise plugin-backed tools.
type PluginBackends struct {
	Agents        AgentBackend
	AutoReply     AutoReplyBackend
	Conversations ConversationBackend
	Skills        SkillBackend
}

// AgentBackend provides agent CRUD, provider discovery, and version history.
type AgentBackend interface {
	ListAgents(ctx context.Context, userID string) ([]agents.ListItem, error)
	GetAgent(ctx context.Context, userID, agentID string) (*llm.BotConfig, error)
	CreateAgent(ctx context.Context, userID string, input agents.CreateInput) (*llm.BotConfig, error)
	PatchAgent(ctx context.Context, userID, agentID string, patch agents.Patch) (*llm.BotConfig, error)
	DeleteAgent(ctx context.Context, userID, agentID string) error
	ListProviders(ctx context.Context, userID string) ([]agents.ProviderInfo, error)
	ListProviderModels(ctx context.Context, userID, serviceID string) ([]llm.ModelInfo, error)
	ListVersions(ctx context.Context, userID, agentID string, before, limit int) (store.AgentVersionPage, error)
	GetVersion(ctx context.Context, userID, agentID string, version int) (*store.AgentVersionDetail, error)
	RestoreVersion(ctx context.Context, userID, agentID string, version int) (*llm.BotConfig, error)
	DeleteVersions(ctx context.Context, userID, agentID string, versions []int, all bool) (int64, error)
}

// AutoReplyBackend manages per-channel AI auto-reply settings.
type AutoReplyBackend interface {
	GetForUser(ctx context.Context, userID, channelID string) (*autoreply.Setting, error)
	SetForUser(ctx context.Context, userID, channelID string, mode autoreply.Mode, botID, instructions string) (*autoreply.Setting, error)
}

// ConversationBackend manages a user's AI conversation history.
type ConversationBackend interface {
	ListForUser(ctx context.Context, userID string, limit, offset int) ([]store.ConversationSummary, error)
	GetForUser(ctx context.Context, userID, conversationID string) (*conversation.View, error)
	RenameForUser(ctx context.Context, userID, conversationID, title string) error
	ArchiveForUser(ctx context.Context, userID, conversationID string) error
}

// SkillBackend manages skills, pins, and template rendering.
type SkillBackend interface {
	List(ctx context.Context, userID string) ([]skills.Skill, []string, error)
	Get(ctx context.Context, userID, skillID string) (skills.Skill, bool, error)
	Create(ctx context.Context, userID string, input skills.CreateInput) (skills.Skill, error)
	Patch(ctx context.Context, userID, skillID string, patch skills.Patch) (skills.Skill, error)
	Delete(ctx context.Context, userID, skillID string) error
	SetPin(ctx context.Context, userID, skillID string, pinned bool) error
	// Render renders skillID for channelID, for the agent with bot user ID botID.
	Render(ctx context.Context, userID, skillID, channelID, botID string) (string, error)
}
