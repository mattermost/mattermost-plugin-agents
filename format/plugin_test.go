// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package format

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDetailedAgentList(t *testing.T) {
	t.Run("empty list", func(t *testing.T) {
		assert.Equal(t, "No agents are currently configured.", DetailedAgentList(nil, ""))
	})

	t.Run("formats status, can_manage, and current bot marker", func(t *testing.T) {
		out := DetailedAgentList([]AgentListEntry{
			{
				ID:          "agent1",
				BotUserID:   "bot1",
				DisplayName: "Otto",
				Username:    "otto",
				CanManage:   true,
			},
			{
				ID:             "agent2",
				BotUserID:      "bot2",
				DisplayName:    "Paused",
				Username:       "paused",
				InactiveReason: "agent_limit",
				CanManage:      false,
			},
		}, "bot1")

		assert.Contains(t, out, "Found 2 agent(s):")
		assert.Contains(t, out, "ID: agent1")
		assert.Contains(t, out, "Bot User ID: bot1")
		assert.Contains(t, out, "Username: @otto")
		assert.Contains(t, out, "Status: active")
		assert.Contains(t, out, "Can Manage: true")
		assert.Contains(t, out, "** This is YOU (the current agent) **")
		assert.Contains(t, out, "Status: inactive (agent_limit)")
		assert.Contains(t, out, "Can Manage: false")
	})
}

func TestAgentDetail(t *testing.T) {
	out := AgentDetail(AgentDetailEntry{
		ID:                    "agent1",
		BotUserID:             "bot1",
		CreatorID:             "user1",
		DisplayName:           "Helper",
		Username:              "helper",
		ServiceID:             "svc1",
		Model:                 "gpt-5",
		CustomInstructions:    "Be concise.",
		ChannelAccessLevel:    1,
		ChannelIDs:            []string{"ch1"},
		UserAccessLevel:       4,
		AdminUserIDs:          []string{"admin1"},
		AutoEnableNewMCPTools: true,
		MCPDynamicToolLoading: true,
		UseServiceAccountAuth: true,
		ScopedChannelMode:     true,
		ScopedExtraChannelIDs: []string{"ch2"},
		EnableVision:          true,
		ReasoningEnabled:      true,
		ReasoningEffort:       "high",
		ThinkingBudget:        2048,
		MaxToolTurns:          15,
		CreateAt:              1700000000000,
	})

	assert.Contains(t, out, "Display Name: Helper")
	assert.Contains(t, out, "Model: gpt-5")
	assert.Contains(t, out, "Channel Access: allowlist")
	assert.Contains(t, out, "User Access: attribute_based")
	assert.Contains(t, out, "Scoped Extra Channel IDs: ch2")
	assert.Contains(t, out, "Reasoning Effort: high")
	assert.Contains(t, out, "Thinking Budget: 2048")
	assert.Contains(t, out, "Max Tool Turns: 15")
	assert.Contains(t, out, "Custom Instructions:\nBe concise.")
}

func TestServiceAndModelLists(t *testing.T) {
	assert.Equal(t, "No AI services are available.", ServiceList(nil))

	svcOut := ServiceList([]ServiceEntry{
		{ID: "svc1", Name: "Primary OpenAI", Type: "openai", DefaultModel: "gpt-5", OutputTokenLimit: 4096, UseResponsesAPI: true},
	})
	assert.Contains(t, svcOut, "Primary OpenAI")
	assert.Contains(t, svcOut, "Type: openai")
	assert.Contains(t, svcOut, "Output Token Limit: 4096")
	assert.Contains(t, svcOut, "Uses Responses API: true")

	assert.Contains(t, ModelList("svc1", nil), "No models returned for service svc1")

	ctxLen := 128000
	outLimit := 8192
	modelOut := ModelList("svc1", []ModelEntry{
		{ID: "gpt-5", DisplayName: "GPT-5", ContextLength: &ctxLen, OutputTokenLimit: &outLimit},
	})
	assert.Contains(t, modelOut, "gpt-5 (GPT-5) [context=128000, out=8192]")
}

func TestAgentVersionFormatting(t *testing.T) {
	listOut := AgentVersionList("agent1", 3, []AgentVersionEntry{
		{Version: 3, Source: "restore", RestoredFromVersion: 1, CreatedBy: "u1", CreateAt: 1700000000000, ChangedFields: []string{"model"}},
		{Version: 2, Source: "update", CreatedBy: "u1", ChangedFields: []string{"displayName"}},
	}, true)
	assert.Contains(t, listOut, "v3 (current) [restore from v1]")
	assert.Contains(t, listOut, "Changed fields: model")
	assert.Contains(t, listOut, "pass before=2")

	detailOut := AgentVersionDetail(AgentVersionDetailEntry{
		AgentID: "agent1",
		Version: 2,
		Source:  "update",
		Config:  AgentDetailEntry{DisplayName: "Helper", Username: "helper", ServiceID: "svc1"},
	})
	assert.Contains(t, detailOut, "Agent agent1 — Version v2")
	assert.Contains(t, detailOut, "Display Name: Helper")
}

func TestChannelAutoReplyFormatting(t *testing.T) {
	out := ChannelAutoReply(AutoReplyEntry{
		ChannelID:    "ch1",
		Mode:         "ambient",
		BotID:        "bot1",
		UpdatedBy:    "user1",
		UpdateAt:     1700000000000,
		Instructions: "Reply to incidents.",
	})
	assert.Contains(t, out, "Channel ID: ch1")
	assert.Contains(t, out, "Mode: ambient")
	assert.Contains(t, out, "Bot ID: bot1")
	assert.Contains(t, out, "Instructions:\nReply to incidents.")
}

func TestConversationFormatting(t *testing.T) {
	assert.Equal(t, "No AI conversations found.", ConversationSummaryList(nil))

	listOut := ConversationSummaryList([]ConversationSummaryEntry{
		{ID: "conv1", Title: "Debug run", BotID: "bot1", ChannelID: "ch1", TurnCount: 4, UpdatedAt: 1700000000000},
	})
	assert.Contains(t, listOut, "Debug run")
	assert.Contains(t, listOut, "Turns: 4")

	detailOut := ConversationDetail(ConversationDetailEntry{
		ID:       "conv1",
		Title:    "Debug run",
		UserID:   "u1",
		BotID:    "bot1",
		Archived: true,
		Turns: []ConversationTurnEntry{
			{Sequence: 1, Role: "user", PostID: "p1", Lines: []string{"Hello"}},
			{Sequence: 2, Role: "assistant", Status: "complete", TokensIn: 10, TokensOut: 20, Lines: []string{"Hi there"}},
		},
	})
	assert.Contains(t, detailOut, "Archived: true")
	assert.Contains(t, detailOut, "### Turn 1 (user) Post ID: p1")
	assert.Contains(t, detailOut, "### Turn 2 (assistant) (tokens in=10, out=20)")
	assert.Contains(t, detailOut, "Hi there")
}

func TestSkillFormatting(t *testing.T) {
	assert.Equal(t, "No skills found.", SkillList(nil, "u1"))

	listOut := SkillList([]SkillEntry{
		{ID: "sk1", CreatorID: "u1", Name: "Incident Triage", Description: "Triage outages", Pinned: true},
		{ID: "sk2", CreatorID: "u2", Name: "Code Review", IsShared: true},
	}, "u1")
	assert.Contains(t, listOut, "Incident Triage (ID: sk1)")
	assert.Contains(t, listOut, "Visibility: personal | Pinned: true")
	assert.Contains(t, listOut, "Creator: u1 (you)")
	assert.Contains(t, listOut, "Visibility: shared")

	detailOut := SkillDetail(SkillEntry{
		ID:          "sk1",
		CreatorID:   "u1",
		Name:        "Incident Triage",
		Description: "Triage outages",
		Template:    "Triage #{{.ChannelName}}",
		IsShared:    true,
		Pinned:      true,
		CreatedAt:   1700000000000,
		UpdatedAt:   1700000001000,
	})
	assert.Contains(t, detailOut, "Visibility: shared")
	assert.Contains(t, detailOut, "Pinned: true")
	assert.Contains(t, detailOut, "Template:\nTriage #{{.ChannelName}}")
}

func TestDetailedAgentListStatusUnknown(t *testing.T) {
	out := DetailedAgentList([]AgentListEntry{
		{ID: "ag1", BotUserID: "bot1", DisplayName: "Helper", Username: "helper", StatusUnknown: true, CanManage: true},
	}, "")
	assert.Contains(t, out, "Status: unknown")
	assert.NotContains(t, out, "Status: active")
}
