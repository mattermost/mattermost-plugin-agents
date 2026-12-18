// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"go.opentelemetry.io/otel/trace"

	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/agents"
	"github.com/mattermost/mattermost-plugin-agents/v2/api"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/autoreply"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/tools"
	"github.com/mattermost/mattermost-plugin-agents/v2/scopedsession"
	"github.com/mattermost/mattermost-plugin-agents/v2/skills"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

var errScopedBackendDenied = errors.New("not found, or not accessible in this agent's scope")

// newMCPBackends adapts the domain services, the same instances the REST
// handlers use, to the in-process MCP tools.
func newMCPBackends(pluginAPI *pluginapi.Client, domain api.Domain) tools.PluginBackends {
	aud := mcpAuditor{pluginAPI: pluginAPI}
	return tools.PluginBackends{
		Agents:        &mcpAgentBackend{aud: aud, mgr: domain.Agents},
		AutoReply:     &mcpAutoReplyBackend{aud: aud, channels: domain.AutoReply},
		Conversations: &mcpConversationBackend{aud: aud, history: domain.History},
		Skills:        &mcpSkillBackend{aud: aud, catalog: domain.Skills},
	}
}

type mcpAuditor struct {
	pluginAPI *pluginapi.Client
}

func checkUnscoped(ctx context.Context) error {
	scope, err := scopedsession.ScopeFromContext(ctx)
	if scope != nil || err != nil {
		return errScopedBackendDenied
	}
	return nil
}

func (a mcpAuditor) run(ctx context.Context, event, userID string, fn func(context.Context) error) (retErr error) {
	if err := checkUnscoped(ctx); err != nil {
		return err
	}

	var pluginCtx *plugin.Context
	if incoming := auth.PluginContextFromContext(ctx); incoming != nil {
		cp := *incoming
		if cp.SessionId == "" {
			cp.SessionId = auth.SessionIDFromContext(ctx)
		}
		pluginCtx = &cp
	} else {
		pluginCtx = &plugin.Context{SessionId: auth.SessionIDFromContext(ctx)}
	}
	rec := plugin.MakeAuditRecordWithContext(event, model.AuditStatusFail, pluginCtx, userID, "mcp:"+event)
	if sc := trace.SpanFromContext(ctx).SpanContext(); sc.HasTraceID() {
		rec.AddMeta(audit.MetaTraceID, sc.TraceID().String())
	}

	recorded := false
	defer func() {
		if r := recover(); r != nil {
			if a.pluginAPI != nil && !recorded {
				rec.AddErrorCode(http.StatusInternalServerError)
				a.pluginAPI.Audit.Record(rec)
			}
			panic(r)
		}
	}()

	err := fn(audit.WithRecord(ctx, rec))
	if a.pluginAPI != nil {
		if err == nil {
			rec.Success()
		} else {
			rec.AddErrorCode(auditHTTPStatus(err))
		}
		a.pluginAPI.Audit.Record(rec)
		recorded = true
	}
	return a.sanitizeError(event, err)
}

func (a mcpAuditor) sanitizeError(action string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, errScopedBackendDenied) {
		return err
	}
	if status := auditHTTPStatus(err); status >= http.StatusBadRequest && status < http.StatusInternalServerError {
		// Strip AppError.DetailedError so internal server diagnostics never reach callers.
		if appErr, ok := errors.AsType[*model.AppError](err); ok {
			if appErr.Message != "" {
				return errors.New(appErr.Message)
			}
			return fmt.Errorf("%s failed", action)
		}
		return err
	}
	if a.pluginAPI != nil {
		a.pluginAPI.Log.Error("MCP plugin backend error", "action", action, "error", err.Error())
	}
	return fmt.Errorf("%s failed due to an internal error", action)
}

func auditHTTPStatus(err error) int {
	if _, ok := errors.AsType[*enterprise.LicenseError](err); ok {
		return http.StatusForbidden
	}
	var appErr *model.AppError
	switch {
	case errors.Is(err, agents.ErrValidation),
		errors.Is(err, skills.ErrValidation),
		errors.Is(err, autoreply.ErrValidation),
		errors.Is(err, autoreply.ErrUnsupportedChannel),
		errors.Is(err, conversation.ErrInvalidTitle),
		errors.Is(err, accesscontrol.ErrABACUnavailable):
		return http.StatusBadRequest
	case errors.Is(err, agents.ErrForbidden),
		errors.Is(err, skills.ErrForbidden),
		errors.Is(err, autoreply.ErrForbidden),
		errors.Is(err, conversation.ErrForbidden),
		errors.Is(err, accesscontrol.ErrAccessDenied),
		errors.Is(err, errScopedBackendDenied):
		return http.StatusForbidden
	case errors.Is(err, agents.ErrNotFound),
		errors.Is(err, agents.ErrVersionNotFound),
		errors.Is(err, skills.ErrNotFound),
		errors.Is(err, autoreply.ErrChannelNotFound),
		errors.Is(err, store.ErrConversationNotFound),
		errors.Is(err, accesscontrol.ErrPolicyNotFound):
		return http.StatusNotFound
	case errors.Is(err, agents.ErrConflict),
		errors.Is(err, agents.ErrUsernameTaken),
		errors.Is(err, agents.ErrUsernameHeldByDeactivatedBot),
		errors.Is(err, skills.ErrStaleUpdate),
		errors.Is(err, autoreply.ErrAmbientDisabled):
		return http.StatusConflict
	case errors.As(err, &appErr) && appErr.StatusCode >= http.StatusBadRequest && appErr.StatusCode < http.StatusInternalServerError:
		return appErr.StatusCode
	default:
		return http.StatusInternalServerError
	}
}

type mcpAgentBackend struct {
	aud mcpAuditor
	mgr *agents.Manager
}

func (b *mcpAgentBackend) ListAgents(ctx context.Context, userID string) ([]agents.ListItem, error) {
	if err := checkUnscoped(ctx); err != nil {
		return nil, err
	}
	res, err := b.mgr.List(ctx, userID)
	if err != nil {
		return nil, b.aud.sanitizeError("list_agents", err)
	}
	return res.Items, nil
}

func (b *mcpAgentBackend) GetAgent(ctx context.Context, userID, agentID string) (*llm.BotConfig, error) {
	if err := checkUnscoped(ctx); err != nil {
		return nil, err
	}
	cfg, err := b.mgr.Get(ctx, userID, agentID)
	if err != nil {
		return nil, b.aud.sanitizeError("get_agent", err)
	}
	return cfg, nil
}

func (b *mcpAgentBackend) CreateAgent(ctx context.Context, userID string, input agents.CreateInput) (*llm.BotConfig, error) {
	var created *llm.BotConfig
	err := b.aud.run(ctx, audit.EventCreateAgent, userID, func(ctx context.Context) error {
		var createErr error
		created, createErr = b.mgr.Create(ctx, userID, input)
		return createErr
	})
	return created, err
}

func (b *mcpAgentBackend) PatchAgent(ctx context.Context, userID, agentID string, patch agents.Patch) (*llm.BotConfig, error) {
	var updated *llm.BotConfig
	err := b.aud.run(ctx, audit.EventUpdateAgent, userID, func(ctx context.Context) error {
		var patchErr error
		updated, patchErr = b.mgr.Patch(ctx, userID, agentID, patch)
		return patchErr
	})
	return updated, err
}

func (b *mcpAgentBackend) DeleteAgent(ctx context.Context, userID, agentID string) error {
	var partialDeactivationErr error
	err := b.aud.run(ctx, audit.EventDeleteAgent, userID, func(ctx context.Context) error {
		botUserID, deactivateErr, err := b.mgr.Delete(ctx, userID, agentID)
		if err != nil {
			return err
		}
		if deactivateErr != nil {
			audit.AddParam(audit.RecordFromContext(ctx), "bot_deactivation_failed", true)
			if b.aud.pluginAPI != nil {
				b.aud.pluginAPI.Log.Error("Failed to deactivate bot after agent delete", "agent_id", agentID, "bot_user_id", botUserID, "error", deactivateErr.Error())
			}
			partialDeactivationErr = fmt.Errorf("agent %s was deleted, but deactivating bot account %s failed", agentID, botUserID)
			return deactivateErr
		}
		return nil
	})
	if partialDeactivationErr != nil {
		return partialDeactivationErr
	}
	return err
}

func (b *mcpAgentBackend) ListProviders(ctx context.Context, userID string) ([]agents.ProviderInfo, error) {
	if err := checkUnscoped(ctx); err != nil {
		return nil, err
	}
	providers, err := b.mgr.ListProviders(ctx, userID)
	if err != nil {
		return nil, b.aud.sanitizeError("list_ai_services", err)
	}
	return providers, nil
}

func (b *mcpAgentBackend) ListProviderModels(ctx context.Context, userID, serviceID string) ([]llm.ModelInfo, error) {
	if err := checkUnscoped(ctx); err != nil {
		return nil, err
	}
	models, err := b.mgr.ListProviderModels(ctx, userID, serviceID)
	if err != nil {
		return nil, b.aud.sanitizeError("list_service_models", err)
	}
	return models, nil
}

func (b *mcpAgentBackend) ListVersions(ctx context.Context, userID, agentID string, before, limit int) (store.AgentVersionPage, error) {
	if err := checkUnscoped(ctx); err != nil {
		return store.AgentVersionPage{}, err
	}
	page, err := b.mgr.ListVersions(ctx, userID, agentID, before, limit)
	if err != nil {
		return store.AgentVersionPage{}, b.aud.sanitizeError("list_agent_versions", err)
	}
	return page, nil
}

func (b *mcpAgentBackend) GetVersion(ctx context.Context, userID, agentID string, version int) (*store.AgentVersionDetail, error) {
	if err := checkUnscoped(ctx); err != nil {
		return nil, err
	}
	detail, err := b.mgr.GetVersion(ctx, userID, agentID, version)
	if err != nil {
		return nil, b.aud.sanitizeError("get_agent_version", err)
	}
	return detail, nil
}

func (b *mcpAgentBackend) RestoreVersion(ctx context.Context, userID, agentID string, version int) (*llm.BotConfig, error) {
	var restored *llm.BotConfig
	err := b.aud.run(ctx, audit.EventRestoreAgentVersion, userID, func(ctx context.Context) error {
		var restoreErr error
		restored, restoreErr = b.mgr.RestoreVersion(ctx, userID, agentID, version)
		return restoreErr
	})
	return restored, err
}

func (b *mcpAgentBackend) DeleteVersions(ctx context.Context, userID, agentID string, versions []int, all bool) (int64, error) {
	var deleted int64
	err := b.aud.run(ctx, audit.EventDeleteAgentVersions, userID, func(ctx context.Context) error {
		var delErr error
		deleted, delErr = b.mgr.DeleteVersions(ctx, userID, agentID, versions, all)
		return delErr
	})
	return deleted, err
}

type mcpAutoReplyBackend struct {
	aud      mcpAuditor
	channels *autoreply.Channels
}

func (b *mcpAutoReplyBackend) GetForUser(ctx context.Context, userID, channelID string) (*autoreply.Setting, error) {
	if err := checkUnscoped(ctx); err != nil {
		return nil, err
	}
	setting, err := b.channels.GetForUser(ctx, userID, channelID)
	if err != nil {
		return nil, b.aud.sanitizeError("get_channel_autoreply", err)
	}
	return setting, nil
}

func (b *mcpAutoReplyBackend) SetForUser(ctx context.Context, userID, channelID string, mode autoreply.Mode, botID, instructions string) (*autoreply.Setting, error) {
	var saved *autoreply.Setting
	err := b.aud.run(ctx, audit.EventUpdateChannelAutoReply, userID, func(ctx context.Context) error {
		var setErr error
		saved, setErr = b.channels.SetForUser(ctx, userID, channelID, mode, botID, instructions)
		return setErr
	})
	return saved, err
}

type mcpConversationBackend struct {
	aud     mcpAuditor
	history *conversation.History
}

func (b *mcpConversationBackend) ListForUser(ctx context.Context, userID string, limit, offset int) ([]store.ConversationSummary, error) {
	if err := checkUnscoped(ctx); err != nil {
		return nil, err
	}
	items, err := b.history.ListForUser(ctx, userID, limit, offset)
	if err != nil {
		return nil, b.aud.sanitizeError("list_ai_conversations", err)
	}
	return items, nil
}

func (b *mcpConversationBackend) GetForUser(ctx context.Context, userID, conversationID string) (*conversation.View, error) {
	if err := checkUnscoped(ctx); err != nil {
		return nil, err
	}
	view, err := b.history.GetForUser(ctx, userID, conversationID)
	if err != nil {
		return nil, b.aud.sanitizeError("get_ai_conversation", err)
	}
	return view, nil
}

func (b *mcpConversationBackend) RenameForUser(ctx context.Context, userID, conversationID, title string) error {
	return b.aud.run(ctx, audit.EventRenameConversation, userID, func(ctx context.Context) error {
		return b.history.RenameForUser(ctx, userID, conversationID, title)
	})
}

func (b *mcpConversationBackend) ArchiveForUser(ctx context.Context, userID, conversationID string) error {
	return b.aud.run(ctx, audit.EventArchiveConversation, userID, func(ctx context.Context) error {
		return b.history.ArchiveForUser(ctx, userID, conversationID)
	})
}

type mcpSkillBackend struct {
	aud     mcpAuditor
	catalog *skills.Catalog
}

func (b *mcpSkillBackend) List(ctx context.Context, userID string) ([]skills.Skill, []string, error) {
	if err := checkUnscoped(ctx); err != nil {
		return nil, nil, err
	}
	list, pins, err := b.catalog.List(ctx, userID)
	if err != nil {
		return nil, nil, b.aud.sanitizeError("list_skills", err)
	}
	return list, pins, nil
}

func (b *mcpSkillBackend) Get(ctx context.Context, userID, skillID string) (skills.Skill, bool, error) {
	if err := checkUnscoped(ctx); err != nil {
		return skills.Skill{}, false, err
	}
	sk, pinned, err := b.catalog.Get(ctx, userID, skillID)
	if err != nil {
		return skills.Skill{}, false, b.aud.sanitizeError("get_skill", err)
	}
	return sk, pinned, nil
}

func (b *mcpSkillBackend) Create(ctx context.Context, userID string, input skills.CreateInput) (skills.Skill, error) {
	var created skills.Skill
	err := b.aud.run(ctx, audit.EventCreateSkill, userID, func(ctx context.Context) error {
		var createErr error
		created, createErr = b.catalog.Create(ctx, userID, input)
		return createErr
	})
	return created, err
}

func (b *mcpSkillBackend) Patch(ctx context.Context, userID, skillID string, patch skills.Patch) (skills.Skill, error) {
	var updated skills.Skill
	err := b.aud.run(ctx, audit.EventUpdateSkill, userID, func(ctx context.Context) error {
		var patchErr error
		updated, patchErr = b.catalog.Patch(ctx, userID, skillID, patch)
		return patchErr
	})
	return updated, err
}

func (b *mcpSkillBackend) Delete(ctx context.Context, userID, skillID string) error {
	return b.aud.run(ctx, audit.EventDeleteSkill, userID, func(ctx context.Context) error {
		return b.catalog.Delete(ctx, userID, skillID)
	})
}

func (b *mcpSkillBackend) SetPin(ctx context.Context, userID, skillID string, pinned bool) error {
	if err := checkUnscoped(ctx); err != nil {
		return err
	}
	return b.aud.sanitizeError("set_skill_pin", b.catalog.SetPin(ctx, userID, skillID, pinned))
}

func (b *mcpSkillBackend) Render(ctx context.Context, userID, skillID, channelID, botID, botUsername string) (string, error) {
	if err := checkUnscoped(ctx); err != nil {
		return "", err
	}
	rendered, err := b.catalog.Render(ctx, userID, skillID, channelID, botID, botUsername)
	if err != nil {
		return "", b.aud.sanitizeError("render_skill", err)
	}
	return rendered, nil
}
