// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// toolsDisabledLLMOptions returns the language-model options for a run whose
// tools are disabled: tools off, plus native web search when both the config
// and the bot allow it in channels. Nil when tools are enabled.
func (c *Conversations) toolsDisabledLLMOptions(bot *bots.Bot, toolsDisabled bool) []llm.LanguageModelOption {
	if !toolsDisabled {
		return nil
	}
	opts := []llm.LanguageModelOption{llm.WithToolsDisabled()}
	if c.configProvider != nil && c.configProvider.AllowNativeWebSearchInChannels() && bot.HasNativeWebSearchEnabled() && c.licenseChecker.Allows(enterprise.CapProviderWebSearch) {
		opts = append(opts, llm.WithNativeWebSearchAllowed())
	}
	return opts
}
