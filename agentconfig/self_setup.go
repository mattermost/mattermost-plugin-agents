// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package agentconfig

import (
	"context"
	"slices"

	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// SelfSetupFields are the BotConfig JSON keys an unconfirmed self_setup write
// may change. They are a subset of what any agent manager may change while
// service account auth is on (ClearManagerEditableFields), so an agent
// configuring itself never reaches access lists, service account grants, its
// service, or its model. Tool fields may only be narrowed.
var SelfSetupFields = []string{
	"customInstructions",
	"disableTools",
	"displayName",
	"enabledMCPTools",
	"enabledNativeTools",
}

// SelfSetupConfirmedFields are the BotConfig JSON keys a self_setup write may
// change, and widen, once the acting user approved the exact change
// (UpdateRequest.SelfSetupConfirmed): the agent's capabilities, model and
// service. Its identity (ID, username, creator, admins), who may use it, and
// service account auth are never listed, and MCP grants of an agent using
// service accounts still need CanManageServiceAccounts. A key added to
// BotConfig later is not confirmable until it is listed here.
var SelfSetupConfirmedFields = []string{
	"autoEnableNewMCPTools",
	"customInstructions",
	"disableTools",
	"displayName",
	"enableVision",
	"enabledMCPTools",
	"enabledNativeTools",
	"maxToolTurns",
	"mcpDynamicToolLoading",
	"model",
	"reasoningEffort",
	"reasoningEnabled",
	"serviceID",
	"thinkingBudget",
}

// SelfSetupChecker is optionally implemented by an Authorizer to refuse
// self_setup writes to agents it handles, on top of the Service's own field
// policy, for example to keep invariants of agents that lead a channel. It
// cannot allow anything the Service refuses.
type SelfSetupChecker interface {
	CheckSelfSetupChange(ctx context.Context, actorID string, stored, proposed *llm.BotConfig, confirmed bool) error
}

// checkSelfSetupChange enforces the self_setup field policy. It is enforced by
// the Service, not the Authorizer, so no authorizer can widen it.
func checkSelfSetupChange(stored, proposed *llm.BotConfig, confirmed bool) error {
	allowed := SelfSetupFields
	if confirmed {
		allowed = SelfSetupConfirmedFields
	}
	for _, key := range audit.ChangedJSONKeys(stored, proposed) {
		if !slices.Contains(allowed, key) {
			return ErrSelfSetupFieldNotAllowed
		}
	}
	if confirmed {
		return nil
	}
	if stored.DisableTools && !proposed.DisableTools {
		return ErrSelfSetupFieldNotAllowed
	}
	if !isSubset(proposed.EnabledNativeTools, stored.EnabledNativeTools) {
		return ErrSelfSetupFieldNotAllowed
	}
	if !slices.Equal(stored.EnabledMCPTools, proposed.EnabledMCPTools) {
		// With AutoEnableNewMCPTools the list is ignored, so editing it could
		// only ever mean switching to an explicit grant.
		if stored.AutoEnableNewMCPTools || !isSubset(proposed.EnabledMCPTools, stored.EnabledMCPTools) {
			return ErrSelfSetupFieldNotAllowed
		}
	}
	return nil
}

func isSubset[T comparable](sub, set []T) bool {
	for _, v := range sub {
		if !slices.Contains(set, v) {
			return false
		}
	}
	return true
}
