// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/routines"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"github.com/mattermost/mattermost/server/public/model"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	// PreflightCodeSkillsMissing is a hard blocker: pinned skills must resolve at fire.
	PreflightCodeSkillsMissing = "skills_missing"
	// PreflightCodeToolsNeedAsk means instructions need Ask Every Time tools.
	PreflightCodeToolsNeedAsk = "tools_need_ask"
	// PreflightCodeToolsMissing means instructions need tools not in the auto-run catalog.
	PreflightCodeToolsMissing = "tools_missing"
	// PreflightCodeAmbiguous is a soft warning (ambiguous instructions).
	PreflightCodeAmbiguous = "ambiguous"
	// PreflightCodeCheckFailed means the model/catalog check could not run.
	PreflightCodeCheckFailed = "check_failed"
)

// PreflightIssue is one save-time readiness finding.
type PreflightIssue struct {
	Code     string `json:"code"`
	Message  string `json:"message"`
	Blocking bool   `json:"blocking"`
}

// PreflightResult is the save-time check for silent Routine fires.
type PreflightResult struct {
	Ready        bool             `json:"ready"`
	Issues       []PreflightIssue `json:"issues"`
	AutoRunTools []string         `json:"auto_run_tools"`
}

// PreflightInput is the draft Routine fields needed to validate fire-time tools.
type PreflightInput struct {
	Prompt         string
	SkillIDs       []string
	AgentID        string
	DeliveryUserID string
	ActingUserID   string
	OwnerUserID    string
}

type preflightModelOut struct {
	Ready    bool     `json:"ready" jsonschema_description:"True only when blockers is empty."`
	Blockers []string `json:"blockers" jsonschema_description:"Hard problems: Ask Every Time or missing tools the instructions clearly need. Empty when ready."`
	Warnings []string `json:"warnings" jsonschema_description:"Soft problems: ambiguous instructions that may need a human. Never include Ask Every Time or missing-tool cases here."`
}

const routinePreflightSystem = `You validate Routine instructions that will run unattended with no human to approve tools.

At fire time the agent may call only the auto-run tools listed by the user. Ask Every Time tools are filtered out; if the turn needs one, the fire fails.

Return JSON with:
- ready: true only when blockers is empty
- blockers: short strings for Ask Every Time or missing tools the instructions clearly need
- warnings: short strings for ambiguity that is not a clear tool-policy problem (for example, unnamed or ambiguous DM/post recipients like "the admin" or "the agent admin" instead of an explicit @username)

Do not invent tools. Prefer ready=true with empty arrays when the instructions can complete with auto-run tools alone (or need no tools).`

// PreflightRoutine checks whether draft Routine instructions can complete
// silently under DM auto-run tool policy (same catalog rules as fire).
func (c *Conversations) PreflightRoutine(ctx context.Context, in PreflightInput) (PreflightResult, error) {
	ctx, span := telemetry.Tracer().Start(ctx, "routine.preflight",
		trace.WithAttributes(
			telemetry.AgentID.String(in.AgentID),
			attribute.String(string(telemetry.LLMOperation), llm.OperationRoutinePreflight),
		),
	)
	defer span.End()

	out := PreflightResult{Issues: []PreflightIssue{}, AutoRunTools: []string{}}

	if c.configProvider != nil && !c.configProvider.EnableRoutines() {
		err := routines.ErrDisabled
		span.RecordError(err)
		span.SetStatus(codes.Error, "disabled")
		return out, err
	}
	if licErr := c.licenseChecker.Check(enterprise.CapRoutines); licErr != nil {
		span.RecordError(licErr)
		span.SetStatus(codes.Error, "license")
		return out, licErr
	}

	r := routines.Routine{
		Prompt:         in.Prompt,
		SkillIDs:       in.SkillIDs,
		AgentID:        in.AgentID,
		DeliveryUserID: in.DeliveryUserID,
		ActingUserID:   in.ActingUserID,
		OwnerUserID:    in.OwnerUserID,
		DeliveryMode:   routines.DeliveryModeDM,
	}
	if r.DeliveryUserID == "" {
		r.DeliveryUserID = in.OwnerUserID
	}

	prompt, err := c.expandRoutinePrompt(r)
	if err != nil {
		span.RecordError(err)
		out.Issues = append(out.Issues, PreflightIssue{
			Code:     PreflightCodeSkillsMissing,
			Message:  "One or more pinned skills could not be loaded. Fix skills before saving.",
			Blocking: true,
		})
		out.Ready = false
		return out, nil
	}

	bot := c.bots.GetBotByAgentID(r.AgentID)
	if bot == nil {
		err = ErrRoutineAgentUnavailable
		span.RecordError(err)
		span.SetStatus(codes.Error, "agent")
		return out, err
	}

	deliveryUser, err := c.mmClient.GetUser(r.DeliveryUserID)
	if err != nil || deliveryUser == nil || deliveryUser.DeleteAt != 0 {
		err = fmt.Errorf("%w: delivery user unavailable", routines.ErrForbidden)
		span.RecordError(err)
		return out, err
	}

	policyUser := deliveryUser
	if r.ActingUserID != "" && r.ActingUserID != r.DeliveryUserID {
		actingUser, actingErr := c.mmClient.GetUser(r.ActingUserID)
		if actingErr != nil || actingUser == nil || actingUser.DeleteAt != 0 {
			err = fmt.Errorf("%w: acting user unavailable", routines.ErrForbidden)
			span.RecordError(err)
			return out, err
		}
		policyUser = actingUser
	}

	autoTools, askTools, catalogErr := c.routinePreflightToolLists(ctx, bot, policyUser, deliveryUser)
	if catalogErr != nil {
		span.RecordError(catalogErr)
		out.Issues = append(out.Issues, PreflightIssue{
			Code:     PreflightCodeCheckFailed,
			Message:  "Could not load the agent's auto-run tool catalog. Save may still work; verify tool policies before enabling.",
			Blocking: false,
		})
		out.Ready = true
		return out, nil
	}

	for _, tool := range autoTools {
		out.AutoRunTools = append(out.AutoRunTools, tool.Name)
	}

	modelOut, modelErr := c.runRoutinePreflightModel(ctx, bot, prompt, autoTools, askTools)
	if modelErr != nil {
		span.RecordError(modelErr)
		out.Issues = append(out.Issues, PreflightIssue{
			Code:     PreflightCodeCheckFailed,
			Message:  "Could not validate instructions against auto-run tools. Save may still work; review tool policies before enabling.",
			Blocking: false,
		})
		out.Ready = true
		return out, nil
	}

	for _, msg := range modelOut.Blockers {
		msg = strings.TrimSpace(msg)
		if msg == "" {
			continue
		}
		code := PreflightCodeToolsMissing
		lower := strings.ToLower(msg)
		if strings.Contains(lower, "ask every time") || strings.Contains(lower, "ask-every-time") || strings.Contains(lower, "approval") {
			code = PreflightCodeToolsNeedAsk
		}
		out.Issues = append(out.Issues, PreflightIssue{Code: code, Message: msg, Blocking: true})
	}
	for _, msg := range modelOut.Warnings {
		msg = strings.TrimSpace(msg)
		if msg == "" {
			continue
		}
		out.Issues = append(out.Issues, PreflightIssue{Code: PreflightCodeAmbiguous, Message: msg, Blocking: false})
	}

	out.Ready = true
	for _, issue := range out.Issues {
		if issue.Blocking {
			out.Ready = false
			break
		}
	}
	return out, nil
}

func (c *Conversations) routinePreflightToolLists(
	ctx context.Context,
	bot *bots.Bot,
	policyUser, deliveryUser *model.User,
) (autoRun, ask []llm.Tool, err error) {
	botUserID := bot.GetMMBot().UserId
	channel := &model.Channel{
		Type: model.ChannelTypeDirect,
		Name: model.GetDMNameFromIds(deliveryUser.Id, botUserID),
	}
	trigger := &model.Post{
		Id:      model.NewId(),
		UserId:  deliveryUser.Id,
		Message: "preflight",
	}
	trigger.AddProp(FromPluginProp, "true")

	policy, err := c.resolveTurnPolicy(ctx, turnRequest{bot: bot, user: policyUser, channel: channel, trigger: trigger})
	if err != nil {
		return nil, nil, err
	}

	// Full catalog (no dmAutoRunOnly) so we can classify ask vs auto-run.
	fullCtx, err := policy.buildContext(ctx, "Failed to load tools for routine preflight")
	if err != nil {
		return nil, nil, err
	}
	defer fullCtx.ReleaseScopedSession()

	var all []llm.Tool
	if fullCtx.Tools != nil {
		all = fullCtx.Tools.GetTools()
	}

	for _, tool := range all {
		if dmAutoRunKeepTool(c.toolPolicyChecker, tool) {
			autoRun = append(autoRun, tool)
			continue
		}
		if tool.ServerOrigin == "" {
			continue
		}
		policyName, enabled := c.toolPolicyChecker.GetToolPolicy(tool.ServerOrigin, llm.BareMCPToolName(tool.Name))
		if enabled && policyName == mcp.ToolPolicyAsk {
			ask = append(ask, tool)
		}
	}
	return autoRun, ask, nil
}

func (c *Conversations) runRoutinePreflightModel(
	ctx context.Context,
	bot *bots.Bot,
	prompt string,
	autoTools, askTools []llm.Tool,
) (preflightModelOut, error) {
	var out preflightModelOut
	var autoLines, askLines strings.Builder
	for _, tool := range autoTools {
		fmt.Fprintf(&autoLines, "- %s: %s\n", tool.Name, strings.TrimSpace(tool.Description))
	}
	if autoLines.Len() == 0 {
		autoLines.WriteString("(none)\n")
	}
	for _, tool := range askTools {
		fmt.Fprintf(&askLines, "- %s: %s\n", tool.Name, strings.TrimSpace(tool.Description))
	}
	if askLines.Len() == 0 {
		askLines.WriteString("(none)\n")
	}

	userMsg := "Auto-run tools available at fire time:\n" + autoLines.String() +
		"\nAsk Every Time tools (will NOT run; fire fails if needed):\n" + askLines.String() +
		"\nRoutine instructions:\n" + prompt

	req := llm.CompletionRequest{
		Posts: []llm.Post{
			{Role: llm.PostRoleSystem, Message: routinePreflightSystem},
			{Role: llm.PostRoleUser, Message: userMsg},
		},
		Context:          llm.NewContext(),
		Operation:        llm.OperationRoutinePreflight,
		OperationSubType: llm.SubTypeNoStream,
	}

	raw, err := bot.LLM().ChatCompletionNoStream(ctx, req,
		llm.WithMaxGeneratedTokens(800),
		llm.WithReasoningDisabled(),
		llm.WithToolsDisabled(),
		llm.WithJSONOutput[preflightModelOut](),
	)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return out, fmt.Errorf("unmarshal preflight model output: %w", err)
	}
	return out, nil
}
