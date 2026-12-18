// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/llmcontext"
	"github.com/mattermost/mattermost-plugin-agents/v2/toolrunner"
)

// AgentToolLimits are the limits of every tool loop an agent runs in a
// Mattermost conversation: the agent's round cap, and MCP tool errors turned
// into reconnect guidance the requester can act on.
func AgentToolLimits(bot *bots.Bot) toolrunner.Limits {
	return toolrunner.Limits{
		MaxRounds:   bot.GetConfig().EffectiveMaxToolTurns(),
		ErrorResult: llmcontext.MCPToolErrorResult,
	}
}
