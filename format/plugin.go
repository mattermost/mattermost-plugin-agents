// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package format

import (
	"fmt"
	"strings"
)

// AgentListEntry holds display fields for an AI agent in an access-filtered list.
type AgentListEntry struct {
	ID             string
	BotUserID      string
	DisplayName    string
	Username       string
	InactiveReason string
	StatusUnknown  bool
	CanManage      bool
}

// DetailedAgentList formats AI agents with IDs, bot user IDs, status, and
// management permissions for LLM consumption.
func DetailedAgentList(agents []AgentListEntry, currentBotUserID string) string {
	if len(agents) == 0 {
		return "No agents are currently configured."
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Found %d agent(s):\n\n", len(agents))
	for i, a := range agents {
		fmt.Fprintf(&b, "%d. %s\n", i+1, a.DisplayName)
		if a.ID != "" {
			fmt.Fprintf(&b, "   ID: %s\n", a.ID)
		}
		if a.BotUserID != "" {
			fmt.Fprintf(&b, "   Bot User ID: %s\n", a.BotUserID)
		}
		fmt.Fprintf(&b, "   Username: @%s\n", a.Username)
		switch {
		case a.StatusUnknown:
			b.WriteString("   Status: unknown\n")
		case a.InactiveReason != "":
			fmt.Fprintf(&b, "   Status: inactive (%s)\n", a.InactiveReason)
		default:
			b.WriteString("   Status: active\n")
		}
		fmt.Fprintf(&b, "   Can Manage: %t\n", a.CanManage)
		if currentBotUserID != "" && (a.BotUserID == currentBotUserID || a.ID == currentBotUserID) {
			b.WriteString("   ** This is YOU (the current agent) **\n")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// AgentDetailEntry holds the fields of an AI agent configuration for display.
type AgentDetailEntry struct {
	ID                    string
	BotUserID             string
	CreatorID             string
	DisplayName           string
	Username              string
	ServiceID             string
	Model                 string
	CustomInstructions    string
	ChannelAccessLevel    int
	ChannelIDs            []string
	UserAccessLevel       int
	UserIDs               []string
	TeamIDs               []string
	AdminUserIDs          []string
	AutoEnableNewMCPTools bool
	MCPDynamicToolLoading bool
	UseServiceAccountAuth bool
	ScopedChannelMode     bool
	ScopedExtraChannelIDs []string
	EnableVision          bool
	DisableTools          bool
	ReasoningEnabled      bool
	ReasoningEffort       string
	ThinkingBudget        int
	MaxToolTurns          int
	CreateAt              int64
	UpdateAt              int64
}

func channelAccessLabel(level int) string {
	switch level {
	case 0:
		return "all"
	case 1:
		return "allowlist"
	case 2:
		return "blocklist"
	case 3:
		return "none"
	default:
		return fmt.Sprintf("unknown (%d)", level)
	}
}

func userAccessLabel(level int) string {
	switch level {
	case 0:
		return "all"
	case 1:
		return "allowlist"
	case 2:
		return "blocklist"
	case 3:
		return "none"
	case 4:
		return "attribute_based"
	default:
		return fmt.Sprintf("unknown (%d)", level)
	}
}

// AgentDetail formats an AI agent's configuration for LLM consumption.
func AgentDetail(a AgentDetailEntry) string {
	var b strings.Builder
	b.WriteString("Agent Configuration:\n")
	if a.ID != "" {
		fmt.Fprintf(&b, "ID: %s\n", a.ID)
	}
	if a.BotUserID != "" {
		fmt.Fprintf(&b, "Bot User ID: %s\n", a.BotUserID)
	}
	fmt.Fprintf(&b, "Display Name: %s\n", a.DisplayName)
	fmt.Fprintf(&b, "Username: @%s\n", a.Username)
	fmt.Fprintf(&b, "Service ID: %s\n", a.ServiceID)
	if a.Model != "" {
		fmt.Fprintf(&b, "Model: %s\n", a.Model)
	} else {
		b.WriteString("Model: (service default)\n")
	}
	if a.CreatorID != "" {
		fmt.Fprintf(&b, "Creator ID: %s\n", a.CreatorID)
	}
	if len(a.AdminUserIDs) > 0 {
		fmt.Fprintf(&b, "Admin User IDs: %s\n", strings.Join(a.AdminUserIDs, ", "))
	}

	fmt.Fprintf(&b, "Channel Access: %s\n", channelAccessLabel(a.ChannelAccessLevel))
	if len(a.ChannelIDs) > 0 {
		fmt.Fprintf(&b, "Channel IDs: %s\n", strings.Join(a.ChannelIDs, ", "))
	}
	fmt.Fprintf(&b, "User Access: %s\n", userAccessLabel(a.UserAccessLevel))
	if len(a.UserIDs) > 0 {
		fmt.Fprintf(&b, "User IDs: %s\n", strings.Join(a.UserIDs, ", "))
	}
	if len(a.TeamIDs) > 0 {
		fmt.Fprintf(&b, "Team IDs: %s\n", strings.Join(a.TeamIDs, ", "))
	}

	fmt.Fprintf(&b, "Vision Enabled: %t\n", a.EnableVision)
	fmt.Fprintf(&b, "Tools Disabled: %t\n", a.DisableTools)
	fmt.Fprintf(&b, "Auto-Enable New MCP Tools: %t\n", a.AutoEnableNewMCPTools)
	fmt.Fprintf(&b, "MCP Dynamic Tool Loading: %t\n", a.MCPDynamicToolLoading)
	if a.UseServiceAccountAuth {
		b.WriteString("Service Account Auth: true\n")
	}
	if a.ScopedChannelMode {
		b.WriteString("Scoped Channel Mode: true\n")
		if len(a.ScopedExtraChannelIDs) > 0 {
			fmt.Fprintf(&b, "Scoped Extra Channel IDs: %s\n", strings.Join(a.ScopedExtraChannelIDs, ", "))
		}
	}
	if a.ReasoningEnabled {
		b.WriteString("Reasoning Enabled: true\n")
		if a.ReasoningEffort != "" {
			fmt.Fprintf(&b, "Reasoning Effort: %s\n", a.ReasoningEffort)
		}
		if a.ThinkingBudget > 0 {
			fmt.Fprintf(&b, "Thinking Budget: %d\n", a.ThinkingBudget)
		}
	}
	if a.MaxToolTurns > 0 {
		fmt.Fprintf(&b, "Max Tool Turns: %d\n", a.MaxToolTurns)
	}
	if a.CreateAt > 0 {
		fmt.Fprintf(&b, "Created: %s\n", TimeFromMillis(a.CreateAt))
	}
	if a.UpdateAt > 0 {
		fmt.Fprintf(&b, "Updated: %s\n", TimeFromMillis(a.UpdateAt))
	}
	if a.CustomInstructions != "" {
		fmt.Fprintf(&b, "Custom Instructions:\n%s\n", a.CustomInstructions)
	}
	return b.String()
}

// ServiceEntry holds client-safe metadata for a configured LLM service.
type ServiceEntry struct {
	ID               string
	Name             string
	Type             string
	DefaultModel     string
	OutputTokenLimit int
	UseResponsesAPI  bool
}

// ServiceList formats configured LLM services for LLM consumption.
func ServiceList(services []ServiceEntry) string {
	if len(services) == 0 {
		return "No AI services are available."
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Found %d AI service(s):\n\n", len(services))
	for i, s := range services {
		name := s.Name
		if name == "" {
			name = s.ID
		}
		fmt.Fprintf(&b, "%d. %s\n", i+1, name)
		fmt.Fprintf(&b, "   ID: %s\n", s.ID)
		fmt.Fprintf(&b, "   Type: %s\n", s.Type)
		if s.DefaultModel != "" {
			fmt.Fprintf(&b, "   Default Model: %s\n", s.DefaultModel)
		}
		if s.OutputTokenLimit > 0 {
			fmt.Fprintf(&b, "   Output Token Limit: %d\n", s.OutputTokenLimit)
		}
		if s.UseResponsesAPI {
			b.WriteString("   Uses Responses API: true\n")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// ModelEntry holds metadata for a single model reported by an LLM service.
type ModelEntry struct {
	ID               string
	DisplayName      string
	InputTokenLimit  *int
	OutputTokenLimit *int
	ContextLength    *int
}

// ModelList formats models available on a service for LLM consumption.
func ModelList(serviceID string, models []ModelEntry) string {
	if len(models) == 0 {
		return fmt.Sprintf("No models returned for service %s.", serviceID)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Found %d model(s) for service %s:\n\n", len(models), serviceID)
	for i, m := range models {
		fmt.Fprintf(&b, "%d. %s", i+1, m.ID)
		if m.DisplayName != "" && m.DisplayName != m.ID {
			fmt.Fprintf(&b, " (%s)", m.DisplayName)
		}
		var limits []string
		if m.ContextLength != nil && *m.ContextLength > 0 {
			limits = append(limits, fmt.Sprintf("context=%d", *m.ContextLength))
		}
		if m.InputTokenLimit != nil && *m.InputTokenLimit > 0 {
			limits = append(limits, fmt.Sprintf("in=%d", *m.InputTokenLimit))
		}
		if m.OutputTokenLimit != nil && *m.OutputTokenLimit > 0 {
			limits = append(limits, fmt.Sprintf("out=%d", *m.OutputTokenLimit))
		}
		if len(limits) > 0 {
			fmt.Fprintf(&b, " [%s]", strings.Join(limits, ", "))
		}
		b.WriteString("\n")
	}
	return b.String()
}

// AgentVersionEntry holds metadata for a single saved agent version.
type AgentVersionEntry struct {
	Version             int
	CreatedBy           string
	CreateAt            int64
	Source              string
	RestoredFromVersion int
	ChangedFields       []string
}

// AgentVersionList formats a page of agent version history for LLM consumption.
func AgentVersionList(agentID string, currentVersion int, versions []AgentVersionEntry, hasMore bool) string {
	if len(versions) == 0 {
		return fmt.Sprintf("No versions found for agent %s (current version: %d).", agentID, currentVersion)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Version history for agent %s (current version: v%d):\n\n", agentID, currentVersion)
	for _, v := range versions {
		fmt.Fprintf(&b, "- v%d", v.Version)
		if v.Version == currentVersion {
			b.WriteString(" (current)")
		}
		if v.Source != "" {
			fmt.Fprintf(&b, " [%s", v.Source)
			if v.RestoredFromVersion > 0 {
				fmt.Fprintf(&b, " from v%d", v.RestoredFromVersion)
			}
			b.WriteString("]")
		}
		if v.CreateAt > 0 {
			fmt.Fprintf(&b, " at %s", TimeFromMillis(v.CreateAt))
		}
		if v.CreatedBy != "" {
			fmt.Fprintf(&b, " by %s", v.CreatedBy)
		}
		b.WriteString("\n")
		if len(v.ChangedFields) > 0 {
			fmt.Fprintf(&b, "  Changed fields: %s\n", strings.Join(v.ChangedFields, ", "))
		}
	}
	if hasMore {
		oldest := versions[len(versions)-1].Version
		fmt.Fprintf(&b, "\nMore versions exist; pass before=%d to fetch older entries.\n", oldest)
	}
	return b.String()
}

// AgentVersionDetailEntry holds a version's metadata and configuration snapshot.
type AgentVersionDetailEntry struct {
	AgentVersionEntry
	AgentID string
	Config  AgentDetailEntry
}

// AgentVersionDetail formats a specific historical version snapshot of an agent.
func AgentVersionDetail(entry AgentVersionDetailEntry) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Agent %s — Version v%d\n", entry.AgentID, entry.Version)
	if entry.Source != "" {
		fmt.Fprintf(&b, "Source: %s", entry.Source)
		if entry.RestoredFromVersion > 0 {
			fmt.Fprintf(&b, " (from v%d)", entry.RestoredFromVersion)
		}
		b.WriteString("\n")
	}
	if entry.CreatedBy != "" {
		fmt.Fprintf(&b, "Created By: %s\n", entry.CreatedBy)
	}
	if entry.CreateAt > 0 {
		fmt.Fprintf(&b, "Created At: %s\n", TimeFromMillis(entry.CreateAt))
	}
	if len(entry.ChangedFields) > 0 {
		fmt.Fprintf(&b, "Changed Fields: %s\n", strings.Join(entry.ChangedFields, ", "))
	}
	b.WriteString("\n")
	b.WriteString(AgentDetail(entry.Config))
	return b.String()
}

// AutoReplyEntry holds display fields for a channel's auto-reply configuration.
type AutoReplyEntry struct {
	ChannelID    string
	Mode         string
	BotID        string
	UpdatedBy    string
	UpdateAt     int64
	Instructions string
}

// ChannelAutoReply formats a channel's auto-reply configuration for LLM consumption.
func ChannelAutoReply(entry AutoReplyEntry) string {
	mode := entry.Mode
	if mode == "" {
		mode = "off"
	}

	var b strings.Builder
	b.WriteString("Channel Auto-Reply Configuration:\n")
	fmt.Fprintf(&b, "Channel ID: %s\n", entry.ChannelID)
	fmt.Fprintf(&b, "Mode: %s\n", mode)
	if entry.BotID != "" {
		fmt.Fprintf(&b, "Bot ID: %s\n", entry.BotID)
	}
	if entry.UpdatedBy != "" {
		fmt.Fprintf(&b, "Updated By: %s\n", entry.UpdatedBy)
	}
	if entry.UpdateAt > 0 {
		fmt.Fprintf(&b, "Updated At: %s\n", TimeFromMillis(entry.UpdateAt))
	}
	if entry.Instructions != "" {
		fmt.Fprintf(&b, "Instructions:\n%s\n", entry.Instructions)
	}
	return b.String()
}

// ConversationSummaryEntry holds display fields for an AI conversation summary.
type ConversationSummaryEntry struct {
	ID         string
	Title      string
	BotID      string
	ChannelID  string
	RootPostID string
	TurnCount  int
	UpdatedAt  int64
}

// ConversationSummaryList formats a user's AI conversations for LLM consumption.
func ConversationSummaryList(items []ConversationSummaryEntry) string {
	if len(items) == 0 {
		return "No AI conversations found."
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Found %d AI conversation(s):\n\n", len(items))
	for i, c := range items {
		title := c.Title
		if title == "" {
			title = "(untitled)"
		}
		fmt.Fprintf(&b, "%d. %s\n", i+1, title)
		fmt.Fprintf(&b, "   ID: %s\n", c.ID)
		fmt.Fprintf(&b, "   Bot ID: %s\n", c.BotID)
		if c.ChannelID != "" {
			fmt.Fprintf(&b, "   Channel ID: %s\n", c.ChannelID)
		}
		if c.RootPostID != "" {
			fmt.Fprintf(&b, "   Root Post ID: %s\n", c.RootPostID)
		}
		fmt.Fprintf(&b, "   Turns: %d\n", c.TurnCount)
		if c.UpdatedAt > 0 {
			fmt.Fprintf(&b, "   Updated: %s\n", TimeFromMillis(c.UpdatedAt))
		}
		b.WriteString("\n")
	}
	return b.String()
}

// ConversationTurnEntry holds formatted display fields for a single turn.
type ConversationTurnEntry struct {
	Sequence  int
	Role      string
	Status    string
	PostID    string
	TokensIn  int64
	TokensOut int64
	Lines     []string
}

// ConversationDetailEntry holds metadata and turns for an AI conversation.
type ConversationDetailEntry struct {
	ID         string
	Title      string
	UserID     string
	BotID      string
	ChannelID  string
	RootPostID string
	Operation  string
	Archived   bool
	CreatedAt  int64
	UpdatedAt  int64
	Turns      []ConversationTurnEntry
}

// ConversationDetail formats an AI conversation's metadata and turn history.
func ConversationDetail(entry ConversationDetailEntry) string {
	var b strings.Builder
	b.WriteString("AI Conversation:\n")
	fmt.Fprintf(&b, "ID: %s\n", entry.ID)
	title := entry.Title
	if title == "" {
		title = "(untitled)"
	}
	fmt.Fprintf(&b, "Title: %s\n", title)
	fmt.Fprintf(&b, "Owner User ID: %s\n", entry.UserID)
	fmt.Fprintf(&b, "Bot ID: %s\n", entry.BotID)
	if entry.ChannelID != "" {
		fmt.Fprintf(&b, "Channel ID: %s\n", entry.ChannelID)
	}
	if entry.RootPostID != "" {
		fmt.Fprintf(&b, "Root Post ID: %s\n", entry.RootPostID)
	}
	if entry.Operation != "" {
		fmt.Fprintf(&b, "Operation: %s\n", entry.Operation)
	}
	if entry.Archived {
		b.WriteString("Archived: true\n")
	}
	if entry.CreatedAt > 0 {
		fmt.Fprintf(&b, "Created: %s\n", TimeFromMillis(entry.CreatedAt))
	}
	if entry.UpdatedAt > 0 {
		fmt.Fprintf(&b, "Updated: %s\n", TimeFromMillis(entry.UpdatedAt))
	}

	if len(entry.Turns) == 0 {
		b.WriteString("\n(no turns)\n")
		return b.String()
	}

	fmt.Fprintf(&b, "\nTurns (%d):\n\n", len(entry.Turns))
	for _, t := range entry.Turns {
		fmt.Fprintf(&b, "### Turn %d (%s)", t.Sequence, t.Role)
		if t.Status != "" && t.Status != "complete" {
			fmt.Fprintf(&b, " [%s]", t.Status)
		}
		if t.PostID != "" {
			fmt.Fprintf(&b, " Post ID: %s", t.PostID)
		}
		if t.TokensIn > 0 || t.TokensOut > 0 {
			fmt.Fprintf(&b, " (tokens in=%d, out=%d)", t.TokensIn, t.TokensOut)
		}
		b.WriteString("\n")
		if len(t.Lines) == 0 {
			b.WriteString("(empty)\n\n")
			continue
		}
		for _, line := range t.Lines {
			b.WriteString(line)
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// SkillEntry holds display fields for a skill.
type SkillEntry struct {
	ID          string
	CreatorID   string
	Name        string
	Description string
	Template    string
	IsShared    bool
	Pinned      bool
	CreatedAt   int64
	UpdatedAt   int64
}

// SkillList formats visible skills for LLM consumption.
func SkillList(items []SkillEntry, currentUserID string) string {
	if len(items) == 0 {
		return "No skills found."
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Found %d skill(s):\n\n", len(items))
	for i, s := range items {
		visibility := "personal"
		if s.IsShared {
			visibility = "shared"
		}
		fmt.Fprintf(&b, "%d. %s (ID: %s)\n", i+1, s.Name, s.ID)
		if s.Pinned {
			fmt.Fprintf(&b, "   Visibility: %s | Pinned: true\n", visibility)
		} else {
			fmt.Fprintf(&b, "   Visibility: %s\n", visibility)
		}
		if s.CreatorID != "" {
			if currentUserID != "" && s.CreatorID == currentUserID {
				fmt.Fprintf(&b, "   Creator: %s (you)\n", s.CreatorID)
			} else {
				fmt.Fprintf(&b, "   Creator: %s\n", s.CreatorID)
			}
		}
		if s.Description != "" {
			fmt.Fprintf(&b, "   Description: %s\n", s.Description)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// SkillDetail formats a single skill including its instructions template.
func SkillDetail(s SkillEntry) string {
	visibility := "personal"
	if s.IsShared {
		visibility = "shared"
	}
	var b strings.Builder
	b.WriteString("Skill:\n")
	fmt.Fprintf(&b, "ID: %s\n", s.ID)
	fmt.Fprintf(&b, "Name: %s\n", s.Name)
	fmt.Fprintf(&b, "Visibility: %s\n", visibility)
	fmt.Fprintf(&b, "Pinned: %t\n", s.Pinned)
	if s.CreatorID != "" {
		fmt.Fprintf(&b, "Creator ID: %s\n", s.CreatorID)
	}
	if s.Description != "" {
		fmt.Fprintf(&b, "Description: %s\n", s.Description)
	}
	if s.CreatedAt > 0 {
		fmt.Fprintf(&b, "Created: %s\n", TimeFromMillis(s.CreatedAt))
	}
	if s.UpdatedAt > 0 {
		fmt.Fprintf(&b, "Updated: %s (%d)\n", TimeFromMillis(s.UpdatedAt), s.UpdatedAt)
	}
	fmt.Fprintf(&b, "\nTemplate:\n%s\n", s.Template)
	return b.String()
}
