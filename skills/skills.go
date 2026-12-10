// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

// Package skills lists the skills an agent may load for a request and
// provides the load_skill and refresh_skills tools that load them.
package skills

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"go.opentelemetry.io/otel/trace"
)

const (
	LoadSkillToolName     = "load_skill"
	RefreshSkillsToolName = "refresh_skills"
)

// builtinSkill is a skill shipped with the plugin. Its ID is namespaced so no
// user skill ID can match it, and it is listed only when the embedded
// Mattermost tool it needs is in the request's catalog, loaded or not.
type builtinSkill struct {
	id           string
	name         string
	description  string
	template     string
	requiresTool string
}

var builtinSkills = []builtinSkill{
	{
		id:           "mattermost/summarize-conversations",
		name:         "Summarize channels and threads",
		description:  "Use when the user asks to summarize, recap, or catch up on a Mattermost channel, thread, or time range.",
		template:     prompts.PromptSkillSummarizeConversations,
		requiresTool: "read_channel",
	},
}

// SkillStore lists the user-created skills visible to a user.
type SkillStore interface {
	ListForUser(userID string, includeShared bool) ([]Skill, error)
}

type Provider struct {
	store         SkillStore
	prompts       *llm.Prompts
	sharedAllowed func() bool
}

// NewProvider returns a skill provider. sharedAllowed reports whether the
// license allows shared skills; it is read on every request.
func NewProvider(store SkillStore, prompts *llm.Prompts, sharedAllowed func() bool) *Provider {
	return &Provider{store: store, prompts: prompts, sharedAllowed: sharedAllowed}
}

type resolvedSkill struct {
	info llm.SkillInfo
	// publicDescription is the skill's own description. info may carry an
	// agent manager's override, which only the system prompt may show.
	publicDescription string
	render            func(*llm.Context) (string, error)
}

// Tools returns the skill tools and the catalog they serve for a request to
// bot, or nothing when no skill is available.
func (p *Provider) Tools(bot llm.BotConfig, c *llm.Context) ([]llm.Tool, []llm.SkillInfo, error) {
	available, err := p.available(bot, c)
	if err != nil || len(available) == 0 {
		return nil, nil, err
	}
	return []llm.Tool{p.loadSkillTool(bot), p.refreshSkillsTool(bot)}, catalog(available), nil
}

// available lists the skills bot may load for c's requester, from current
// settings and access. Personal skills are listed only in the requester's DM
// with the agent, where the requester is the only human reader.
func (p *Provider) available(bot llm.BotConfig, c *llm.Context) ([]resolvedSkill, error) {
	if bot.Skills.Disabled || c == nil || c.RequestingUser == nil {
		return nil, nil
	}

	var out []resolvedSkill
	for _, b := range builtinSkills {
		if !hasEmbeddedTool(c.Tools, b.requiresTool) {
			continue
		}
		out = append(out, resolvedSkill{
			info:              llm.SkillInfo{ID: b.id, Name: b.name, Description: b.description},
			publicDescription: b.description,
			render: func(c *llm.Context) (string, error) {
				return p.prompts.Format(b.template, c)
			},
		})
	}

	userID := c.RequestingUser.Id
	personal := bot.Skills.AllowPersonal && mmapi.IsDMWith(c.BotUserID, c.Channel)
	shared := len(bot.Skills.EnabledSharedIDs) > 0 && p.sharedAllowed != nil && p.sharedAllowed()
	if p.store == nil || (!personal && !shared) {
		return out, nil
	}

	userSkills, err := p.store.ListForUser(userID, shared)
	if err != nil {
		return nil, fmt.Errorf("failed to list skills: %w", err)
	}
	for _, userSkill := range userSkills {
		isPersonal := personal && userSkill.CreatorID == userID
		isShared := shared && userSkill.IsShared && slices.Contains(bot.Skills.EnabledSharedIDs, userSkill.ID)
		if !isPersonal && !isShared {
			continue
		}
		publicDescription := promptSafeText(userSkill.Description, llm.MaxSkillDescriptionRunes)
		description := publicDescription
		if override := strings.TrimSpace(bot.Skills.DescriptionOverrides[userSkill.ID]); override != "" {
			description = promptSafeText(override, llm.MaxSkillDescriptionRunes)
		}
		if description == "" {
			continue
		}
		template := userSkill.Template
		out = append(out, resolvedSkill{
			info: llm.SkillInfo{
				ID:          userSkill.ID,
				Name:        promptSafeText(userSkill.Name, MaxSkillNameLength),
				Description: description,
			},
			publicDescription: publicDescription,
			render: func(c *llm.Context) (string, error) {
				return p.prompts.FormatString(template, c.SkillVars())
			},
		})
	}
	return out, nil
}

type loadSkillArgs struct {
	ID string `json:"id" jsonschema:"The id of the skill to load, exactly as listed,minLength=1"`
}

func (p *Provider) loadSkillTool(bot llm.BotConfig) llm.Tool {
	return llm.Tool{
		Name:        LoadSkillToolName,
		Description: "Load a skill's instructions by id. Call it before working on a request that matches a listed skill's description, then follow the instructions it returns.",
		Schema:      llm.NewJSONSchemaFromStruct[loadSkillArgs](),
		AutoExecute: true,
		Resolver: func(ctx context.Context, llmContext *llm.Context, argsGetter llm.ToolArgumentGetter) (string, error) {
			var args loadSkillArgs
			if err := argsGetter(&args); err != nil {
				return "", err
			}
			available, err := p.available(bot, llmContext)
			if err != nil {
				return "", err
			}
			id := strings.TrimSpace(args.ID)
			idx := slices.IndexFunc(available, func(s resolvedSkill) bool { return s.info.ID == id })
			if idx < 0 {
				return "No skill with that id is available. " + describeCatalog(available), nil
			}
			found := available[idx]
			body, err := found.render(llmContext)
			if err != nil {
				return fmt.Sprintf("The %q skill could not be loaded because its instructions failed to render.", found.info.Name), nil
			}
			trace.SpanFromContext(ctx).SetAttributes(telemetry.SkillID.String(found.info.ID))
			return fmt.Sprintf("Instructions for the %q skill follow. Apply them to the user's request.\n\n%s", found.info.Name, body), nil
		},
	}
}

func (p *Provider) refreshSkillsTool(bot llm.BotConfig) llm.Tool {
	return llm.Tool{
		Name:        RefreshSkillsToolName,
		Description: "List the skills currently available. Call it when the user mentions a skill that is not listed, or says they added or changed one.",
		Schema:      llm.NewJSONSchemaFromStruct[struct{}](),
		AutoExecute: true,
		Resolver: func(_ context.Context, llmContext *llm.Context, _ llm.ToolArgumentGetter) (string, error) {
			available, err := p.available(bot, llmContext)
			if err != nil {
				return "", err
			}
			return describeCatalog(available), nil
		},
	}
}

func describeCatalog(available []resolvedSkill) string {
	if len(available) == 0 {
		return "No skills are currently available."
	}
	infos := make([]llm.SkillInfo, len(available))
	for i, s := range available {
		infos[i] = llm.SkillInfo{ID: s.info.ID, Name: s.info.Name, Description: s.publicDescription}
	}
	return "The skills currently available are:\n" + llm.FormatSkillCatalog(infos)
}

func catalog(available []resolvedSkill) []llm.SkillInfo {
	infos := make([]llm.SkillInfo, len(available))
	for i, s := range available {
		infos[i] = s.info
	}
	return infos
}

func hasEmbeddedTool(store *llm.ToolStore, name string) bool {
	return store.HasMCPToolFromOrigin(mcp.EmbeddedClientKey, func(tool llm.Tool) bool {
		return llm.BareMCPToolName(tool.Name) == name
	})
}

// promptSafeText flattens user-authored text onto one line and caps it, so it
// cannot break out of its catalog entry.
func promptSafeText(s string, maxRunes int) string {
	s = llm.EscapePromptContent(strings.Join(strings.Fields(llm.SanitizeNonPrintableChars(s)), " "))
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}
