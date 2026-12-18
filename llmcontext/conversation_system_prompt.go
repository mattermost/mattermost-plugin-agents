// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package llmcontext

import (
	"time"

	"github.com/mattermost/mattermost/server/public/model"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
)

// ConversationSystemPrompt renders the system prompt of an ordinary
// conversation from llmContext, dated at in the requesting user's time zone,
// or in UTC when that zone cannot be loaded. It never uses the current time,
// so every turn of a conversation renders the same date.
func ConversationSystemPrompt(p *llm.Prompts, llmContext *llm.Context, at time.Time) (string, error) {
	dated := *llmContext
	formatted, ok := promptTime(dated.RequestingUser, at)
	if !ok {
		formatted = at.UTC().Format(time.RFC1123)
	}
	dated.Time = formatted
	return p.Format(prompts.PromptDirectMessageQuestionSystem, &dated)
}

// SetConversationSystemPrompt lets request assembly render an ordinary
// conversation's system prompt from llmContext once it is fully built, so a
// later turn describes its current tools, skills and scope rather than those
// the conversation was created with. Every entry point that assembles a
// conversation's request sets it. A nil p keeps the stored prompt.
func SetConversationSystemPrompt(p *llm.Prompts, llmContext *llm.Context) {
	if p == nil {
		return
	}
	llmContext.ConversationSystemPrompt = func(startedAt time.Time) (string, error) {
		return ConversationSystemPrompt(p, llmContext, startedAt)
	}
}

// promptTime formats at as the date and time prompts show user, in the user's
// preferred time zone. ok is false when that zone cannot be loaded.
func promptTime(user *model.User, at time.Time) (string, bool) {
	if user == nil {
		return "", false
	}
	loc, err := time.LoadLocation(user.GetPreferredTimezone())
	if err != nil || loc == nil {
		return "", false
	}
	return at.In(loc).Format(time.RFC1123), true
}
