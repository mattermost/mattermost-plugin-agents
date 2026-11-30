// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package projects

import (
	"errors"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
)

// Created-from values in API responses.
const (
	ResponseCreatedFromModal = "channel_modal"
	ResponseCreatedFromDM    = "dm"
	ResponseCreatedFromAPI   = "api"
)

// Response is a project as the webapp sees it.
type Response struct {
	store.Project
	AgentDisplayName string `json:"agent_display_name"`
	AgentUsername    string `json:"agent_username"`
	// SetupCompleted reports whether the agent finished its setup thread.
	SetupCompleted bool `json:"setup_completed"`
	// CanManageAgent reports whether the viewer may configure the agent. It
	// is set on responses to one viewer and left out of broadcasts.
	CanManageAgent *bool `json:"can_manage_agent,omitempty"`
}

// ProjectResponse returns project with its agent's display fields, as the
// running agent has them.
func (s *Service) ProjectResponse(project *store.Project) Response {
	r := Response{Project: *project}
	switch project.CreatedFrom {
	case store.ProjectCreatedFromModal:
		r.CreatedFrom = ResponseCreatedFromModal
	case store.ProjectCreatedFromDM:
		r.CreatedFrom = ResponseCreatedFromDM
	default:
		r.CreatedFrom = ResponseCreatedFromAPI
	}
	if bot := s.deps.Bots.GetBotByID(project.AgentBotUserID); bot != nil {
		r.setAgent(bot.GetConfig())
	}
	return r
}

func (r *Response) setAgent(agent llm.BotConfig) {
	r.AgentDisplayName = agent.DisplayName
	r.AgentUsername = agent.Name
	r.SetupCompleted = agent.SetupCompletedAt != 0
}

// AgentChanged sends the project agent's channel the project with agent as
// saved, so it shows the agent's new name or finished setup at once, even
// before the running agent is reloaded.
func (s *Service) AgentChanged(agent *llm.BotConfig) {
	if !s.enabled() || agent == nil || !agent.IsProjectAgent() {
		return
	}
	project, err := s.deps.Store.GetProject(agent.ProjectChannelID)
	if err != nil {
		if !errors.Is(err, store.ErrProjectNotFound) {
			s.deps.Platform.LogError("Failed to read the project of a changed agent", "agent_id", agent.ID, "error", err)
		}
		return
	}
	if project.AgentID != agent.ID {
		return
	}
	r := s.ProjectResponse(project)
	r.setAgent(*agent)
	s.publishResponse(r)
}

// Available reports whether project channels can be used: the setting is
// on and a default LLM service is chosen.
func (s *Service) Available() bool {
	return s.enabled() && s.deps.Config.ProjectDefaultServiceID() != ""
}

// LiveProject returns the running project bot leads, failing closed exactly
// like a project turn does.
func (s *Service) LiveProject(bot *bots.Bot) (*store.Project, error) {
	return s.liveProjectFor(bot)
}
