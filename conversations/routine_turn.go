// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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

// StartRoutineTurn runs an unattended agent turn for a Routine without posting
// to the delivery DM. Tools reuse MCP auto-run policy (DM: auto_run_in_dm +
// everywhere/exempt); ask fails closed via catalog filter + non-interactive
// policy. Callers notify the delivery user on skip/failure separately.
// meta.LastSuccessfulRunAt / NextRunAt are injected into the system prompt so
// the model does not invent schedule times.
func (c *Conversations) StartRoutineTurn(ctx context.Context, r routines.Routine, meta routines.TurnMeta) (conversationID, postID string, err error) {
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

	// Synthetic DM channel for tool-policy context (auto_run_in_dm) only.
	// Do not call GetDirectChannel here — that would open a sidebar DM on every
	// successful fire. NotifyRoutineOutcome creates the real DM when needed.
	botUserID := bot.GetMMBot().UserId
	channel := &model.Channel{
		Type: model.ChannelTypeDirect,
		Name: model.GetDMNameFromIds(deliveryUser.Id, botUserID),
	}

	trigger := &model.Post{
		Id:      model.NewId(),
		UserId:  deliveryUser.Id,
		Message: prompt,
	}
	trigger.AddProp(FromPluginProp, "true")
	trigger.AddProp("agents_routine_id", r.ID)

	policy, err := c.resolveTurnPolicy(ctx, turnRequest{bot: bot, user: policyUser, channel: channel, trigger: trigger})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "policy")
		return "", "", err
	}
	policy.interactive = false
	policy.dmAutoRunOnly = true

	llmContext, err := policy.buildContext(ctx, "Failed to load user tool preferences for routine")
	if err != nil {
		span.RecordError(err)
		return "", "", err
	}

	resultHolder := &routineResultHolder{}
	if llmContext.Tools == nil {
		llmContext.Tools = llm.NewToolStore()
	}
	llmContext.Tools.WrapTools(guardRoutineDMTool(policyUser))
	llmContext.Tools.AddTools([]llm.Tool{newReportRoutineResultTool(resultHolder)})

	systemPrompt := ""
	if c.prompts != nil {
		sp, fmtErr := c.prompts.Format(prompts.PromptDirectMessageQuestionSystem, llmContext)
		if fmtErr != nil {
			span.RecordError(fmtErr)
			return "", "", fmt.Errorf("failed to format routine system prompt: %w", fmtErr)
		}
		systemPrompt = sp
	}
	systemPrompt = strings.TrimSpace(systemPrompt + "\n\n" + routineTurnInstructions + "\n\n" + formatRoutineScheduleContext(r, meta))

	created, err := c.convService.CreateConversation(conversation.CreateConversationParams{
		UserID:       deliveryUser.Id,
		SessionID:    auth.SessionIDFromContext(ctx),
		BotID:        botUserID,
		Operation:    llm.OperationRoutine,
		SystemPrompt: systemPrompt,
		UserMessage:  prompt,
	})
	if err != nil {
		span.RecordError(err)
		return "", "", fmt.Errorf("failed to create routine conversation: %w", err)
	}

	dmStream, err := c.processDMRequest(ctx, created.ConversationID, policy, llmContext, nil)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "request")
		return created.ConversationID, "", err
	}
	defer dmStream.release()

	if drainErr := drainRoutineStream(ctx, dmStream.Stream); drainErr != nil {
		span.RecordError(drainErr)
		span.SetStatus(codes.Error, "stream")
		c.awaitToolRunner(dmStream.runnerDone, "")
		return created.ConversationID, "", drainErr
	}
	c.awaitToolRunner(dmStream.runnerDone, "")

	if outcomeErr := resultHolder.outcome(); outcomeErr != nil {
		span.RecordError(outcomeErr)
		span.SetStatus(codes.Error, "result")
		return created.ConversationID, "", outcomeErr
	}

	return created.ConversationID, "", nil
}

const routineTurnInstructions = "Scheduled Routine run. No human is present to approve tools. " +
	"Use only tools that auto-run in DMs. Do not address a user; complete the task silently. " +
	"Never guess ambiguous recipients (for example 'the admin' or 'the agent admin') or omit the recipient username when sending a DM. " +
	"Before ending, you MUST call report_routine_result exactly once: status success if you " +
	"fully completed the goal, or status failed with a short reason if you could not " +
	"(including when a needed tool is missing, disabled, would require human approval, or a required notification/recipient could not be unambiguously resolved or delivered). " +
	"Do not invent tool results."

// NotifyRoutineOutcome DMs the delivery user when a fire is skipped or failed.
// Successful fires stay silent. No-ops when the agent bot cannot be resolved.
func (c *Conversations) NotifyRoutineOutcome(_ context.Context, r routines.Routine, status, skipReason string) {
	if status != routines.StatusFailed && status != routines.StatusSkipped {
		return
	}
	if r.DeliveryUserID == "" {
		return
	}
	bot := c.bots.GetBotByAgentID(r.AgentID)
	if bot == nil {
		return
	}

	title := strings.TrimSpace(r.Title)
	if title == "" {
		title = "Routine"
	}
	var msg string
	switch status {
	case routines.StatusSkipped:
		msg = fmt.Sprintf("Routine **%s** was skipped.", title)
	default:
		msg = fmt.Sprintf("Routine **%s** failed.", title)
	}
	if reason := strings.TrimSpace(skipReason); reason != "" {
		msg += " Reason: `" + reason + "`."
	}

	post := &model.Post{Message: msg}
	post.AddProp(FromPluginProp, "true")
	post.AddProp("agents_routine_id", r.ID)
	if err := c.mmClient.DM(r.DeliveryUserID, bot.GetMMBot().UserId, post); err != nil && c.mmClient != nil {
		c.mmClient.LogWarn("routines: failed to notify delivery user", "error", err.Error(), "routine_id", r.ID)
	}
}

// drainRoutineStream consumes the turn stream until it ends or ctx is canceled
// (Routine cancel). AwaitingDecision (Ask Every Time / unapproved tools) fails
// closed — routines cannot hang on approval.
func drainRoutineStream(ctx context.Context, stream *llm.TextStreamResult) error {
	if stream == nil {
		return nil
	}
	for {
		var event llm.TextStreamEvent
		var open bool
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case event, open = <-stream.Stream:
		}
		if !open {
			return nil
		}
		switch event.Type {
		case llm.EventTypeError:
			if err, ok := event.Value.(error); ok {
				return err
			}
			return fmt.Errorf("routine stream error: %v", event.Value)
		case llm.EventTypeToolCallBatch:
			batch, ok := event.Value.(llm.ToolCallBatch)
			if ok && batch.Phase == llm.ToolCallPhaseAwaitingDecision {
				return ErrRoutineToolsNeedApproval
			}
		case llm.EventTypeEnd:
			return nil
		}
	}
}

// formatRoutineScheduleContext states last success and next run in the Routine
// timezone. Times are authoritative; the model must not guess them.
func formatRoutineScheduleContext(r routines.Routine, meta routines.TurnMeta) string {
	loc := time.UTC
	tz := strings.TrimSpace(r.Timezone)
	if tz != "" {
		if loaded, err := time.LoadLocation(tz); err == nil {
			loc = loaded
		}
	}
	formatMS := func(ms int64) string {
		if ms <= 0 {
			return "never"
		}
		return time.UnixMilli(ms).In(loc).Format(time.RFC3339)
	}
	next := "none"
	if meta.NextRunAt > 0 {
		next = formatMS(meta.NextRunAt)
	}
	var b strings.Builder
	b.WriteString("Schedule facts for this Routine fire (authoritative — do not guess or invent times):\n")
	b.WriteString("- Last successful run: ")
	b.WriteString(formatMS(meta.LastSuccessfulRunAt))
	b.WriteString("\n- Next scheduled run after this fire: ")
	b.WriteString(next)
	if tz != "" {
		b.WriteString("\n- Routine timezone: ")
		b.WriteString(tz)
	}
	return b.String()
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

// guardRoutineDMTool wraps the Mattermost dm tool during Routine runs so it
// fails closed when username is omitted or targets the acting user (self-DM).
func guardRoutineDMTool(actingUser *model.User) func(llm.Tool) llm.Tool {
	return func(tool llm.Tool) llm.Tool {
		if llm.BareMCPToolName(tool.Name) != "dm" || tool.Resolver == nil {
			return tool
		}
		orig := tool.Resolver
		tool.Resolver = func(ctx context.Context, llmCtx *llm.Context, argsGetter llm.ToolArgumentGetter) (string, error) {
			var args struct {
				Username string `json:"username"`
			}
			if err := argsGetter(&args); err != nil {
				return "", fmt.Errorf("failed to parse dm arguments: %w", err)
			}
			recipient := strings.TrimPrefix(strings.TrimSpace(args.Username), "@")
			if recipient == "" {
				return "", errors.New("username is required when sending a DM during a Routine run; specify an explicit Mattermost username or user ID")
			}
			if actingUser != nil && (strings.EqualFold(recipient, actingUser.Username) || recipient == actingUser.Id) {
				return "", fmt.Errorf("cannot send a routine DM to the acting user (@%s); specify a different recipient username or report the routine as failed", actingUser.Username)
			}
			return orig(ctx, llmCtx, argsGetter)
		}
		return tool
	}
}
