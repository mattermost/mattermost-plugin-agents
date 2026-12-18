// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/agents"
	"github.com/mattermost/mattermost-plugin-agents/v2/autoreply"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/skills"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

// Domain holds the domain services that REST handlers and the in-process MCP
// tools share. OnActivate builds it once with NewDomain and hands the same
// instances to both adapters.
type Domain struct {
	Agents    *agents.Manager
	Skills    *skills.Catalog
	AutoReply *autoreply.Channels
	History   *conversation.History
}

// DomainDeps are the collaborators of the domain services. A nil interface
// field leaves that collaborator unset.
type DomainDeps struct {
	PluginAPI      *pluginapi.Client
	MMClient       mmapi.Client
	LicenseChecker *enterprise.LicenseChecker
	AccessChecker  *accesscontrol.Checker
	SettingsAccess func() config.SettingsAccess
	Bots           *bots.MMBots

	AgentStore              agents.Store
	ConfigStore             agents.ConfigStore
	ConfigUpdater           agents.ConfigUpdater
	ClusterNotifier         agents.ClusterNotifier
	ClusterAgentNotifier    agents.ClusterAgentNotifier
	ScopedSessionsSupported func() bool

	SkillsRepo             skills.Repository
	AutoReplyStore         autoreply.ChannelStore
	EnableAmbientAutoReply func() bool
	HistoryStore           conversation.HistoryStore
	PostBatchGetter        conversation.PostBatchGetter
}

// NewDomain builds the domain services from d.
func NewDomain(d DomainDeps) Domain {
	var botLookup skills.BotLookup
	if d.Bots != nil {
		botLookup = d.Bots
	}
	agentUsername := func(botID string) string {
		if d.Bots == nil {
			return ""
		}
		if bot := d.Bots.GetBotByID(botID); bot != nil && bot.GetMMBot() != nil {
			return bot.GetMMBot().Username
		}
		return ""
	}
	return Domain{
		Agents: &agents.Manager{
			ACL: agents.ACL{
				PluginAPI:      d.PluginAPI,
				SettingsAccess: d.SettingsAccess,
				AccessChecker:  d.AccessChecker,
			},
			Store:                   d.AgentStore,
			ConfigStore:             d.ConfigStore,
			ConfigUpdater:           d.ConfigUpdater,
			Bots:                    d.Bots,
			MMClient:                d.MMClient,
			LicenseChecker:          d.LicenseChecker,
			ClusterNotifier:         d.ClusterNotifier,
			ClusterAgentNotifier:    d.ClusterAgentNotifier,
			ScopedSessionsSupported: d.ScopedSessionsSupported,
		},
		Skills:    skills.NewCatalog(d.SkillsRepo, d.PluginAPI, botLookup, d.LicenseChecker),
		AutoReply: autoreply.NewChannels(d.AutoReplyStore, d.PluginAPI, d.MMClient, d.LicenseChecker, d.EnableAmbientAutoReply),
		History:   conversation.NewHistory(d.HistoryStore, d.PluginAPI, d.MMClient, d.PostBatchGetter, agentUsername),
	}
}

// acl returns the agent access rules of the injected domain services.
func (a *API) acl() agents.ACL {
	return a.domain().Agents.ACL
}
