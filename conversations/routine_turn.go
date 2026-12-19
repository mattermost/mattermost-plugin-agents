// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/routines"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"github.com/mattermost/mattermost/server/public/model"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// SkillTemplateLoader loads skill templates by ID for Routine fires.
// viewerUserID is the Routine owner (or delivery user fallback) used for
// private-skill visibility.
type SkillTemplateLoader interface {
	GetTemplate(id, viewerUserID string) (name, template string, err error)
}

// ErrRoutineToolsNeedApproval is returned when a Routine turn would hang on ask.
var ErrRoutineToolsNeedApproval = errors.New(routines.SkipReasonToolsNeedAsk)

// ErrRoutineSkillsMissing is returned when a required Routine skill is missing.
var ErrRoutineSkillsMissing = errors.New(routines.SkipReasonSkillsMissing)

// ErrRoutineAgentUnavailable is returned when the Routine's agent is missing.
var ErrRoutineAgentUnavailable = errors.New(routines.SkipReasonAgentUnavailable)

// SetSkillTemplateLoader installs the loader used to expand Routine skill_ids.
func (c *Conversations) SetSkillTemplateLoader(loader SkillTemplateLoader) {
	c.skillTemplates = loader
}

// StartRoutineTurn posts the Routine prompt into the delivery DM and streams
// an unattended agent reply. Tools reuse MCP auto-run policy (DM: auto_run_in_dm
// + everywhere/exempt); ask fails closed via catalog filter + non-interactive policy.
func (c *Conversations) StartRoutineTurn(ctx context.Context, r routines.Routine) (conversationID, postID string, err error) {
	ctx, span := telemetry.Tracer().Start(ctx, "routine.turn",
		trace.WithAttributes(
			telemetry.RoutineID.String(r.ID),
			telemetry.AgentID.String(r.AgentID),
			attribute.String(string(telemetry.LLMOperation), llm.OperationRoutine),
		),
	)
	defer span.End()

	if c.configProvider != nil && !c.configProvider.EnableRoutines() {
		err = routines.ErrDisabled
		span.RecordError(err)
		span.SetStatus(codes.Error, "disabled")
		return "", "", err
	}
	if licErr := c.licenseChecker.Check(enterprise.CapRoutines); licErr != nil {
		span.RecordError(licErr)
		span.SetStatus(codes.Error, "license")
		return "", "", licErr
	}
	if r.DeliveryMode != routines.DeliveryModeDM {
		err = routines.ErrChannelDeferred
		span.RecordError(err)
		span.SetStatus(codes.Error, "channel deferred")
		return "", "", err
	}

	// Routines store the agent config ID (from the agent editor), not the
	// Mattermost bot user ID that GetBotByID expects.
	bot := c.bots.GetBotByAgentID(r.AgentID)
	if bot == nil {
		err = ErrRoutineAgentUnavailable
		span.RecordError(err)
		span.SetStatus(codes.Error, "agent")
		return "", "", err
	}

	if r.DeliveryUserID == "" {
		err = fmt.Errorf("%w: delivery user required", routines.ErrValidation)
		span.RecordError(err)
		return "", "", err
	}

	// Delivery always targets DeliveryUserID. ActingUserID (when set) is only
	// the tool/permission principal and must still be able to use the agent.
	deliveryUser, err := c.mmClient.GetUser(r.DeliveryUserID)
	if err != nil || deliveryUser == nil || deliveryUser.DeleteAt != 0 {
		err = fmt.Errorf("%w: delivery user unavailable", routines.ErrForbidden)
		span.RecordError(err)
		span.SetStatus(codes.Error, "user")
		return "", "", err
	}

	policyUser := deliveryUser
	if r.ActingUserID != "" && r.ActingUserID != r.DeliveryUserID {
		actingUser, actingErr := c.mmClient.GetUser(r.ActingUserID)
		if actingErr != nil || actingUser == nil || actingUser.DeleteAt != 0 {
			err = fmt.Errorf("%w: acting user unavailable", routines.ErrForbidden)
			span.RecordError(err)
			span.SetStatus(codes.Error, "user")
			return "", "", err
		}
		policyUser = actingUser
	}

	if accessErr := c.bots.CheckUsageRestrictionsForUser(ctx, bot, policyUser.Id); accessErr != nil {
		span.RecordError(accessErr)
		span.SetStatus(codes.Error, "access")
		return "", "", fmt.Errorf("%w: %v", routines.ErrForbidden, accessErr)
	}
	if policyUser.Id != deliveryUser.Id {
		if accessErr := c.bots.CheckUsageRestrictionsForUser(ctx, bot, deliveryUser.Id); accessErr != nil {
			span.RecordError(accessErr)
			span.SetStatus(codes.Error, "access")
			return "", "", fmt.Errorf("%w: %v", routines.ErrForbidden, accessErr)
		}
	}

	prompt, err := c.expandRoutinePrompt(r)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "skills")
		return "", "", err
	}

	channel, err := c.mmClient.GetDirectChannel(deliveryUser.Id, bot.GetMMBot().UserId)
	if err != nil {
		span.RecordError(err)
		return "", "", fmt.Errorf("failed to get DM channel: %w", err)
	}

	questionPost := &model.Post{
		UserId:  deliveryUser.Id,
		Message: prompt,
	}
	questionPost.AddProp(FromPluginProp, "true")
	questionPost.AddProp("agents_routine_id", r.ID)

	policy, err := c.resolveTurnPolicy(ctx, turnRequest{bot: bot, user: policyUser, channel: channel, trigger: questionPost})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "policy")
		return "", "", err
	}
	policy.interactive = false
	policy.dmAutoRunOnly = true

	if dmErr := c.mmClient.DM(deliveryUser.Id, bot.GetMMBot().UserId, questionPost); dmErr != nil {
		span.RecordError(dmErr)
		return "", "", fmt.Errorf("failed to create routine prompt post: %w", dmErr)
	}

	responsePost := &model.Post{
		ChannelId: channel.Id,
		RootId:    questionPost.Id,
	}
	if placeholderErr := c.createResponsePlaceholder(bot.GetMMBot().UserId, responsePost, questionPost.Id); placeholderErr != nil {
		return "", "", fmt.Errorf("unable to create response placeholder: %w", placeholderErr)
	}
	progress := newResponseProgressReporter(ctx, c.mmClient, responsePost)
	defer progress.Flush()
	progress.Advance(responseProgressCheckingMCP)
	defer func() {
		if err != nil {
			c.failResponsePlaceholder(responsePost, deliveryUser.Locale)
		}
	}()

	llmContext, err := policy.buildContext(ctx, "Failed to load user tool preferences for routine")
	if err != nil {
		span.RecordError(err)
		return "", "", err
	}
	progress.Advance(responseProgressLoadingConversation)

	systemPrompt := ""
	if c.prompts != nil {
		sp, fmtErr := c.prompts.Format(prompts.PromptDirectMessageQuestionSystem, llmContext)
		if fmtErr != nil {
			span.RecordError(fmtErr)
			return "", "", fmt.Errorf("failed to format routine system prompt: %w", fmtErr)
		}
		systemPrompt = sp
	}
	systemPrompt = strings.TrimSpace(systemPrompt + "\n\nScheduled Routine run. No human is present to approve tools. Use only tools that auto-run in DMs.")

	channelID := channel.Id
	questionPostID := questionPost.Id
	created, err := c.convService.CreateConversation(conversation.CreateConversationParams{
		UserID:       deliveryUser.Id,
		SessionID:    auth.SessionIDFromContext(ctx),
		BotID:        bot.GetMMBot().UserId,
		ChannelID:    &channelID,
		RootPostID:   &questionPostID,
		Operation:    llm.OperationRoutine,
		SystemPrompt: systemPrompt,
		UserMessage:  questionPost.Message,
		UserPostID:   &questionPostID,
	})
	if err != nil {
		span.RecordError(err)
		return "", "", fmt.Errorf("failed to create routine conversation: %w", err)
	}

	convResult := &DMConversationResult{
		ConversationID: created.ConversationID,
		IsNew:          true,
		UserTurnID:     created.UserTurnID,
	}

	if streamErr := c.streamDMConversation(ctx, policy, questionPost, responsePost, progress, llmContext, convResult); streamErr != nil {
		err = streamErr
		span.RecordError(streamErr)
		span.SetStatus(codes.Error, "stream")
		return created.ConversationID, responsePost.Id, streamErr
	}

	return created.ConversationID, responsePost.Id, nil
}

func (c *Conversations) expandRoutinePrompt(r routines.Routine) (string, error) {
	if len(r.SkillIDs) == 0 {
		return r.Prompt, nil
	}
	if c.skillTemplates == nil {
		return "", ErrRoutineSkillsMissing
	}
	viewerID := r.OwnerUserID
	if viewerID == "" {
		viewerID = r.DeliveryUserID
	}
	var b strings.Builder
	for _, id := range r.SkillIDs {
		name, template, err := c.skillTemplates.GetTemplate(id, viewerID)
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrRoutineSkillsMissing, err)
		}
		b.WriteString("Skill: ")
		b.WriteString(name)
		b.WriteString("\n")
		b.WriteString(template)
		b.WriteString("\n\n")
	}
	b.WriteString(r.Prompt)
	return b.String(), nil
}

func dmAutoRunKeepTool(checker mcp.ToolPolicyChecker, tool llm.Tool) bool {
	if mcp.IsMCPMetaTool(tool.Name) || isAutoExecuteBuiltIn(tool) {
		return true
	}
	if tool.ServerOrigin == "" {
		return false
	}
	policy, enabled := checker.GetToolPolicy(tool.ServerOrigin, llm.BareMCPToolName(tool.Name))
	return mcp.IsToolPolicyAutoRunInDM(policy) && enabled
}
