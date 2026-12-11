// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"github.com/mattermost/mattermost-plugin-agents/v2/agents"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

func (a *API) canManageAgent(cfg *llm.BotConfig, userID string) bool {
	return a.acl().CanManage(cfg, userID)
}

func (a *API) canManageOthersAgents(userID string) bool {
	return a.acl().CanManageOthers(userID)
}

func (a *API) canManageServiceAccounts(userID string) bool {
	return a.acl().CanManageServiceAccounts(userID)
}

func serviceAccountPolicyWriteNeedsAdmin(cfg *llm.BotConfig) bool {
	return agents.ServiceAccountPolicyWriteNeedsAdmin(cfg)
}

func isSystemAdmin(client *pluginapi.Client, userID string) bool {
	return client != nil && client.User.HasPermissionTo(userID, model.PermissionManageSystem)
}

func (a *API) canConfigureAgentServices(userID string) bool {
	return a.acl().CanConfigureServices(userID)
}

func serviceAccountChangeNeedsAdmin(stored, proposed llm.BotConfig) bool {
	return agents.ServiceAccountChangeNeedsAdmin(stored, proposed)
}
