// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/agentconfig"
	"github.com/mattermost/mattermost-plugin-agents/v2/agentsetup"
	"github.com/mattermost/mattermost-plugin-agents/v2/bifrost"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/channelartifacts"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/i18n"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/llmcontext"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
)

// WebSocketEventProjectUpdated is broadcast to the project channel whenever
// the project changes. The plugin API prefixes it with custom_mattermost-ai_.
const WebSocketEventProjectUpdated = "project_updated"

const projectAgentMaxToolTurns = 60

// newChannelWindow is how recently a channel must have been created for its
// creator to turn it into a project.
const newChannelWindow = 10 * time.Minute

var (
	// ErrDisabled is returned while project channels are off or have no
	// default LLM service.
	ErrDisabled = errors.New("project channels are not enabled")
	// ErrForbidden is returned when the actor may not do this to the project.
	ErrForbidden = errors.New("you don't have permission to do this for this project")
	// ErrInvalidRequest is returned for a malformed request.
	ErrInvalidRequest = errors.New("invalid project request")
	// ErrNotActive is returned when the project is not in a state that allows
	// the change.
	ErrNotActive = errors.New("the project is not active")
	// ErrExtraMembership is returned when the project bot belongs to a channel
	// outside its project, which means its scope can no longer be trusted.
	ErrExtraMembership = errors.New("the project agent belongs to channels outside its project")
)

// Store is the persistence the projects service uses.
type Store interface {
	ClaimProject(p *store.Project) error
	DeleteProvisioningProject(channelID string) error
	GetProject(channelID string) (*store.Project, error)
	ListLiveProjects() ([]*store.Project, error)
	ListTeamProjects(teamID string) ([]*store.Project, error)
	SetProjectAgent(channelID, agentID, botUserID, setupRootPostID string) error
	SetProjectSetupRoot(channelID, rootPostID string) error
	TransitionProject(channelID, from, to string) error
	ClaimEndingResume(channelID string, updateAt int64) error
	EndProject(channelID, endedBy string, withoutWrapUp bool) error
	SetProjectBoard(channelID, boardChannelID string) error
	SetProjectRun(channelID, runID string) error
	SetProjectArtifact(channelID string, wrapUp bool, artifactID string) error
	SetProjectStatusNote(channelID, note string) error
	SetProjectLead(channelID, leadUserID string) error
	SetProjectSchedule(channelID, cron, timezone string, nextAt int64) error
	DueCheckins(now int64) ([]*store.Project, error)
	ClaimCheckin(channelID string, expectedNextAt, nextAt, now int64) (bool, error)
	SetProjectLastCheckinPost(channelID, postID string) error
	AddProjectThread(t *store.ProjectThread) error
	GetProjectThread(channelID, rootPostID string) (*store.ProjectThread, error)
	SetProjectThreadExternalID(channelID, rootPostID, externalID string) error
	ListProjectThreads(channelID string) ([]*store.ProjectThread, error)
	RecordProjectGrant(g store.ProjectGrant) error
	ListProjectGrants(channelID string) ([]store.ProjectGrant, error)
	RevokeProjectGrant(channelID, targetType, targetID string) error
	CreateAgent(cfg *llm.BotConfig, meta store.AgentVersionMeta) error
	DeleteAgent(id string) error
	ListAgents() ([]*llm.BotConfig, error)
}

// Platform is the Mattermost server API the projects service uses.
type Platform interface {
	GetUser(userID string) (*model.User, error)
	GetChannel(channelID string) (*model.Channel, error)
	GetTeam(teamID string) (*model.Team, error)
	CreateChannel(channel *model.Channel) (*model.Channel, error)
	// UpdateChannel saves channel without posting a change message.
	UpdateChannel(channel *model.Channel) error
	ArchiveChannel(channelID string) error
	AddTeamMember(teamID, userID string) error
	RemoveTeamMember(teamID, userID string) error
	AddChannelMember(channelID, userID string) error
	RemoveChannelMember(channelID, userID string) error
	// GetChannelMember returns nil, nil when userID is not a member.
	GetChannelMember(channelID, userID string) (*model.ChannelMember, error)
	ChannelMemberIDs(channelID string) ([]string, error)
	SetChannelAdmin(channelID, userID string, admin bool) error
	// BotChannels returns every channel, on every team, userID belongs to.
	BotChannels(userID string) ([]*model.Channel, error)
	CreateBot(bot *model.Bot) error
	DeactivateBot(botUserID string) error
	// UsernameTaken reports whether any account, active or not, has username.
	UsernameTaken(username string) (bool, error)
	// HideDirectChannel hides userID's direct message with otherUserID from
	// their sidebar, if that channel exists.
	HideDirectChannel(userID, otherUserID string) error
	CreatePost(post *model.Post) error
	PublishWebSocketEvent(event string, payload map[string]any, broadcast *model.WebsocketBroadcast)
	HasPermissionToTeam(userID, teamID string, permission *model.Permission) bool
	HasPermissionToChannel(userID, channelID string, permission *model.Permission) bool
	LogError(msg string, keyValuePairs ...any)
}

// Bots looks up and reloads running agents.
type Bots interface {
	GetBotByID(botUserID string) *bots.Bot
	EnsureBots() error
}

// Threads starts agent threads.
type Threads interface {
	StartAgentThread(ctx context.Context, req conversations.AgentThreadRequest) (*conversations.AgentThread, error)
}

// Config reads the project settings.
type Config interface {
	EnableProjectChannels() bool
	ProjectDefaultServiceID() string
	ProjectDefaultModel() string
	// ProjectAgentWebSearch reports whether new project agents may start
	// with provider web search.
	ProjectAgentWebSearch() bool
	GetServiceByID(id string) (llm.ServiceConfig, bool)
	// GetBots returns the agents defined in the plugin configuration.
	GetBots() []llm.BotConfig
}

// License reports the server license's capabilities.
type License interface {
	Allows(capability enterprise.Capability) bool
}

// AutoReply turns on ambient replies for an agent in a channel.
type AutoReply interface {
	EnableAmbient(ctx context.Context, channelID, botUserID, actorID, instructions string) error
}

// WrapUps runs a project agent's unattended, non-streaming turn and returns
// its text.
type WrapUps interface {
	WriteWrapUp(ctx context.Context, bot *bots.Bot, project *store.Project, instruction string) (string, error)
}

// Artifacts saves Markdown to a channel's artifact library.
type Artifacts interface {
	SaveMarkdown(ctx context.Context, actor channelartifacts.Actor, channelID, title string, body []byte) (string, error)
	// ChannelOf returns the channel of an artifact the actor may read.
	ChannelOf(ctx context.Context, actor channelartifacts.Actor, artifactID string) (string, error)
}

// ChecklistSummary is the linked checklist run, as the viewer sees it.
type ChecklistSummary struct {
	Available      bool   `json:"available"`
	RunID          string `json:"run_id"`
	Name           string `json:"name"`
	Status         string `json:"status"`
	CompletedTasks int    `json:"completed_tasks"`
	TotalTasks     int    `json:"total_tasks"`
	URL            string `json:"url"`
}

// Playbooks reads and finishes checklist runs.
type Playbooks interface {
	FinishRun(ctx context.Context, runID, actorUserID string) error
	RunSummary(ctx context.Context, runID, viewerUserID string) (*ChecklistSummary, error)
}

// Deps are the Service's collaborators. Playbooks, WrapUps, and Artifacts may
// be nil; the rest are required.
type Deps struct {
	Store     Store
	Platform  Platform
	Bots      Bots
	Threads   Threads
	Config    Config
	AutoReply AutoReply
	WrapUps   WrapUps
	Artifacts Artifacts
	Playbooks Playbooks
	// License gates what new project agents start with; nil allows nothing.
	License License
	// SetupSystemPrompt renders the setup conversation's system prompt.
	SetupSystemPrompt func(llmCtx *llm.Context) (string, error)
	// SiteURL returns the server's site URL, which bookmarks link through.
	// Nil or empty leaves bookmarks out.
	SiteURL func() string
	// I18n localizes the posts the service makes; nil posts English.
	I18n *i18n.Bundle
}

// Service runs project channels.
type Service struct {
	deps Deps

	tickerMu     sync.Mutex
	tickerCancel context.CancelFunc
	tickerDone   chan struct{}

	creates *OnceStates
}

var (
	_ llmcontext.ProjectRuntime    = (*Service)(nil)
	_ conversations.ProjectGate    = (*Service)(nil)
	_ conversations.OperationTools = (*Service)(nil)
	_ agentsetup.Extension         = (*Service)(nil)
)

// New returns a Service.
func New(deps Deps) *Service {
	if deps.Store == nil || deps.Platform == nil || deps.Bots == nil || deps.Threads == nil ||
		deps.Config == nil || deps.AutoReply == nil {
		panic("projects: New requires Store, Platform, Bots, Threads, Config, and AutoReply")
	}
	return &Service{deps: deps, creates: NewOnceStates()}
}

func (s *Service) enabled() bool {
	return s.deps.Config.EnableProjectChannels()
}

// CreateRequest creates a project channel, or turns a channel its creator
// just created into one.
type CreateRequest struct {
	TeamID      string `json:"team_id"`
	ChannelID   string `json:"channel_id,omitempty"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Purpose     string `json:"purpose,omitempty"`
	Header      string `json:"header,omitempty"`
	Private     bool   `json:"private,omitempty"`
	CreatedFrom string `json:"-"`
}

// CreateProject creates the project channel, its agent, and starts the setup
// thread. A failure undoes it, archiving a channel it created.
func (s *Service) CreateProject(ctx context.Context, actorID string, req CreateRequest) (project *store.Project, err error) {
	if !s.enabled() || s.deps.Config.ProjectDefaultServiceID() == "" {
		return nil, ErrDisabled
	}
	actor, err := s.deps.Platform.GetUser(actorID)
	if err != nil {
		return nil, fmt.Errorf("failed to get user: %w", err)
	}
	if actor.IsGuest() || actor.IsBot {
		return nil, ErrForbidden
	}
	channel, err := s.projectChannel(actor, req)
	if err != nil {
		return nil, err
	}
	if req.ChannelID == "" {
		// A channel this call created doesn't outlive a failed create; one
		// the actor created and attached is theirs to keep.
		defer func() {
			if err == nil {
				return
			}
			if archiveErr := s.deps.Platform.ArchiveChannel(channel.Id); archiveErr != nil {
				s.deps.Platform.LogError("Failed to archive the channel of a failed project create", "channel_id", channel.Id, "error", archiveErr)
			}
		}()
	}
	createdFrom := req.CreatedFrom
	if createdFrom == "" {
		createdFrom = store.ProjectCreatedFromModal
	}

	now := model.GetMillis()
	project = &store.Project{
		ChannelID:   channel.Id,
		TeamID:      channel.TeamId,
		LeadUserID:  actor.Id,
		ReplyMode:   store.ProjectReplyAmbient,
		CreatedBy:   actor.Id,
		CreatedFrom: createdFrom,
		CreateAt:    now,
	}
	if err = s.deps.Store.ClaimProject(project); err != nil {
		return nil, err
	}

	claimed := project
	var agent *llm.BotConfig
	defer func() {
		if err == nil {
			return
		}
		s.deps.Platform.LogError("Failed to create project; undoing it", "channel_id", claimed.ChannelID, "error", err)
		s.undoCreate(claimed, agent)
	}()

	agent, err = s.createAgent(actor, channel)
	if err != nil {
		return nil, err
	}
	if err = s.grantProjectAccess(project.ChannelID, channel.TeamId, agent.BotUserID); err != nil {
		return nil, err
	}
	if err = s.deps.Store.SetProjectAgent(channel.Id, agent.ID, agent.BotUserID, ""); err != nil {
		return nil, err
	}
	if err = s.deps.Store.TransitionProject(channel.Id, store.ProjectStateSetup, store.ProjectStateActive); err != nil {
		return nil, err
	}
	if err = s.deps.AutoReply.EnableAmbient(ctx, channel.Id, agent.BotUserID, actor.Id, conversations.ProjectAmbientInstructions); err != nil {
		return nil, fmt.Errorf("failed to turn on replies in the project channel: %w", err)
	}

	bot := s.deps.Bots.GetBotByID(agent.BotUserID)
	if bot == nil || bot.GetConfig().ID != agent.ID {
		return nil, errors.New("the project agent is not running")
	}
	s.setDefaultHeader(actor, channel.Id, agent.Name)
	purpose := strings.TrimSpace(channel.Purpose)
	// Only someone who just created the project from the dialog is looking at
	// the setup thread; a project started from a DM is not.
	present := req.CreatedFrom == store.ProjectCreatedFromModal
	thread, err := s.deps.Threads.StartAgentThread(ctx, conversations.AgentThreadRequest{
		Bot:              bot,
		User:             actor,
		Channel:          channel,
		Operation:        llm.OperationAgentSetup,
		Message:          s.setupRootMessage(actor, channel.DisplayName, agent.Name, purpose),
		Instruction:      setupKickoffInstruction(purpose, present),
		RequesterPresent: present,
		RootProps: map[string]any{
			conversations.ProjectThreadOperationProp: llm.OperationAgentSetup,
			agentsetup.RootPostAgentIDProp:           agent.ID,
		},
		SystemPrompt: s.setupSystemPrompt,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to start the setup thread: %w", err)
	}
	if rootErr := s.deps.Store.SetProjectSetupRoot(channel.Id, thread.RootPost.Id); rootErr != nil {
		s.deps.Platform.LogError("Failed to record project setup thread", "channel_id", channel.Id, "error", rootErr)
	}

	created, err := s.deps.Store.GetProject(channel.Id)
	if err != nil {
		return nil, err
	}
	s.publish(created)
	return created, nil
}

// setupSystemPrompt renders the setup prompt. The project block is appended
// to every project turn by the conversation service, so it is not added here.
func (s *Service) setupSystemPrompt(llmCtx *llm.Context) (string, error) {
	if s.deps.SetupSystemPrompt == nil {
		return "", errors.New("the project setup prompt is not available")
	}
	return s.deps.SetupSystemPrompt(llmCtx)
}

// translate localizes a server string for actor.
func (s *Service) translate(actor *model.User, id, fallback string, params ...any) string {
	if s.deps.I18n == nil {
		return fmt.Sprintf(fallback, params...)
	}
	return i18n.LocalizerFunc(s.deps.I18n, actor.Locale)(id, fallback, params...)
}

// setupRootMessage is the post that opens the setup thread, naming the agent's
// handle and quoting the project's purpose.
func (s *Service) setupRootMessage(actor *model.User, title, agentUsername, purpose string) string {
	message := s.translate(actor, "agents.project_setup_root_message", "Setting up **%s**. Mention @%s to talk to the project agent.", strings.TrimSpace(title), agentUsername)
	if purpose == "" {
		return message
	}
	return message + "\n\n> " + strings.ReplaceAll(purpose, "\n", "\n> ")
}

// setDefaultHeader gives a project channel without a header one that names
// the agent's handle. A header someone set is never replaced, and a failure
// doesn't fail the project.
func (s *Service) setDefaultHeader(actor *model.User, channelID, agentUsername string) {
	channel, err := s.deps.Platform.GetChannel(channelID)
	if err != nil {
		s.deps.Platform.LogError("Failed to read the project channel for its header", "channel_id", channelID, "error", err)
		return
	}
	if strings.TrimSpace(channel.Header) != "" {
		return
	}
	channel.Header = s.translate(actor, "agents.project_channel_default_header", "Project agent: @%s. Mention it to ask about the project or report progress.", agentUsername)
	if err := s.deps.Platform.UpdateChannel(channel); err != nil {
		s.deps.Platform.LogError("Failed to set the project channel header", "channel_id", channelID, "error", err)
	}
}

// projectChannel creates the project channel, or returns the channel the
// actor just created when the request names one.
func (s *Service) projectChannel(actor *model.User, req CreateRequest) (*model.Channel, error) {
	if req.ChannelID != "" {
		channel, err := s.deps.Platform.GetChannel(req.ChannelID)
		if err != nil {
			return nil, fmt.Errorf("failed to get channel: %w", err)
		}
		if channel.DeleteAt != 0 || (channel.Type != model.ChannelTypeOpen && channel.Type != model.ChannelTypePrivate) {
			return nil, ErrInvalidRequest
		}
		if channel.CreatorId != actor.Id || model.GetMillis()-channel.CreateAt > newChannelWindow.Milliseconds() {
			return nil, ErrForbidden
		}
		if req.TeamID != "" && req.TeamID != channel.TeamId {
			return nil, ErrInvalidRequest
		}
		return channel, nil
	}

	displayName := strings.TrimSpace(req.DisplayName)
	if req.TeamID == "" || displayName == "" {
		return nil, ErrInvalidRequest
	}
	channelType := model.ChannelTypeOpen
	permission := model.PermissionCreatePublicChannel
	if req.Private {
		channelType = model.ChannelTypePrivate
		permission = model.PermissionCreatePrivateChannel
	}
	if !s.deps.Platform.HasPermissionToTeam(actor.Id, req.TeamID, permission) {
		return nil, ErrForbidden
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = channelNameFrom(displayName)
	}
	if name == "" || !model.IsValidChannelIdentifier(name) {
		name = model.NewId()
	}
	channel, err := s.deps.Platform.CreateChannel(&model.Channel{
		TeamId:      req.TeamID,
		Type:        channelType,
		Name:        name,
		DisplayName: displayName,
		Purpose:     req.Purpose,
		Header:      req.Header,
		CreatorId:   actor.Id,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create the project channel: %w", err)
	}
	return channel, nil
}

func channelNameFrom(displayName string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(displayName) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '_':
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

func (s *Service) createAgent(actor *model.User, channel *model.Channel) (*llm.BotConfig, error) {
	mmBot, err := s.createAgentBot(channel)
	if err != nil {
		return nil, err
	}
	serviceID, modelName := s.deps.Config.ProjectDefaultServiceID(), s.deps.Config.ProjectDefaultModel()
	agent := &llm.BotConfig{
		BotUserID:             mmBot.UserId,
		CreatorID:             actor.Id,
		Name:                  mmBot.Username,
		DisplayName:           mmBot.DisplayName,
		ServiceID:             serviceID,
		Model:                 modelName,
		ProjectChannelID:      channel.Id,
		ChannelAccessLevel:    llm.ChannelAccessLevelAll,
		UserAccessLevel:       llm.UserAccessLevelAll,
		EnableVision:          true,
		MCPDynamicToolLoading: true,
		UseServiceAccountAuth: true,
		ScopedChannelMode:     true,
		MaxToolTurns:          projectAgentMaxToolTurns,
		EnabledMCPTools:       ProjectEmbeddedTools(),
		EnabledNativeTools:    s.newAgentNativeTools(),
	}
	if service, ok := s.deps.Config.GetServiceByID(serviceID); ok {
		agent.ReasoningEnabled, agent.ReasoningEffort = bifrost.NewAgentReasoning(service, modelName)
	}
	if err := s.deps.Store.CreateAgent(agent, store.AgentVersionMeta{ActorID: actor.Id, Source: store.AgentVersionSourceCreate}); err != nil {
		if deactivateErr := s.deps.Platform.DeactivateBot(mmBot.UserId); deactivateErr != nil {
			s.deps.Platform.LogError("Failed to deactivate unused project bot", "bot_user_id", mmBot.UserId, "error", deactivateErr)
		}
		return nil, fmt.Errorf("failed to save the project agent: %w", err)
	}
	if err := s.deps.Bots.EnsureBots(); err != nil {
		return agent, fmt.Errorf("failed to start the project agent: %w", err)
	}
	return agent, nil
}

// newAgentNativeTools turns on provider web search for a new project agent
// when the admin allows it, the license includes it, and the project service
// supports it. Existing agents keep what they have.
func (s *Service) newAgentNativeTools() []string {
	if !s.deps.Config.ProjectAgentWebSearch() || s.deps.License == nil || !s.deps.License.Allows(enterprise.CapProviderWebSearch) {
		return nil
	}
	service, ok := s.deps.Config.GetServiceByID(s.deps.Config.ProjectDefaultServiceID())
	if !ok || !slices.Contains(bifrost.AvailableNativeTools(service), llm.NativeToolWebSearch) {
		return nil
	}
	return []string{llm.NativeToolWebSearch}
}

// createAgentBot creates the project agent's bot account under the first
// free username derived from the channel. A name another create claims
// between the check and the create moves on to the next one.
func (s *Service) createAgentBot(channel *model.Channel) (*model.Bot, error) {
	agentNames, err := s.agentNames()
	if err != nil {
		return nil, err
	}
	for _, username := range agentUsernameCandidates(channel) {
		if !validAgentUsername(username) || agentNames[username] {
			continue
		}
		taken, err := s.deps.Platform.UsernameTaken(username)
		if err != nil {
			return nil, fmt.Errorf("failed to check the project agent's username: %w", err)
		}
		if taken {
			continue
		}
		bot := &model.Bot{
			Username:    username,
			DisplayName: agentDisplayName(channel),
			Description: "Project agent for " + strings.TrimSpace(channel.DisplayName),
		}
		createErr := s.deps.Platform.CreateBot(bot)
		if createErr == nil {
			return bot, nil
		}
		if taken, err := s.deps.Platform.UsernameTaken(username); err != nil || !taken {
			return nil, fmt.Errorf("failed to create the project agent's bot: %w", createErr)
		}
	}
	return nil, errors.New("no username is free for the project agent")
}

// agentNames returns the names every agent already uses: two agents with one
// name can't both run.
func (s *Service) agentNames() (map[string]bool, error) {
	agents, err := s.deps.Store.ListAgents()
	if err != nil {
		return nil, fmt.Errorf("failed to list agents: %w", err)
	}
	names := make(map[string]bool, len(agents))
	for _, agent := range agents {
		names[agent.Name] = true
	}
	for _, bot := range s.deps.Config.GetBots() {
		names[bot.Name] = true
	}
	return names, nil
}

// grantProjectAccess adds the bot to the team and the project channel as a
// channel admin, and removes it from every other channel joining the team
// added it to.
func (s *Service) grantProjectAccess(channelID, teamID, botUserID string) error {
	now := model.GetMillis()
	if err := s.deps.Platform.AddTeamMember(teamID, botUserID); err != nil {
		return fmt.Errorf("failed to add the project agent to the team: %w", err)
	}
	if err := s.deps.Store.RecordProjectGrant(store.ProjectGrant{ProjectChannelID: channelID, TargetType: store.ProjectGrantTeam, TargetID: teamID, Role: store.ProjectRoleMember, GrantedAt: now}); err != nil {
		return err
	}
	if err := s.grantChannelAdmin(channelID, channelID, botUserID); err != nil {
		return err
	}
	memberships, err := s.botChannelIDs(botUserID, teamID)
	if err != nil {
		return fmt.Errorf("failed to check the project agent's channels: %w", err)
	}
	for _, id := range memberships {
		if id == channelID {
			continue
		}
		if err := s.deps.Platform.RemoveChannelMember(id, botUserID); err != nil {
			return fmt.Errorf("failed to remove the project agent from a channel outside the project: %w", err)
		}
	}
	return nil
}

// botChannelIDs lists the channels the bot belongs to, leaving out the
// project team's default channel: Mattermost keeps every team member in it,
// and the scoped session still limits reads to the project's channels.
func (s *Service) botChannelIDs(botUserID, teamID string) ([]string, error) {
	channels, err := s.deps.Platform.BotChannels(botUserID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(channels))
	for _, channel := range channels {
		if channel.TeamId != teamID || channel.Name != model.DefaultChannelName {
			ids = append(ids, channel.Id)
		}
	}
	return ids, nil
}

func (s *Service) grantChannelAdmin(projectChannelID, channelID, botUserID string) error {
	if err := s.deps.Platform.AddChannelMember(channelID, botUserID); err != nil {
		return fmt.Errorf("failed to add the project agent to the channel: %w", err)
	}
	if err := s.deps.Platform.SetChannelAdmin(channelID, botUserID, true); err != nil {
		return fmt.Errorf("failed to make the project agent a channel admin: %w", err)
	}
	return s.deps.Store.RecordProjectGrant(store.ProjectGrant{
		ProjectChannelID: projectChannelID, TargetType: store.ProjectGrantChannel, TargetID: channelID,
		Role: store.ProjectRoleChannelAdmin, GrantedAt: model.GetMillis(),
	})
}

func (s *Service) undoCreate(project *store.Project, agent *llm.BotConfig) {
	if project == nil {
		return
	}
	if agent != nil {
		undo := *project
		undo.AgentBotUserID = agent.BotUserID
		if err := s.revokeGrants(&undo); err != nil {
			s.deps.Platform.LogError("Failed to revoke the grants of a failed project create", "channel_id", project.ChannelID, "error", err)
		}
		if err := s.deps.Store.DeleteAgent(agent.ID); err != nil {
			s.deps.Platform.LogError("Failed to delete project agent after failed create", "agent_id", agent.ID, "error", err)
		}
		if err := s.deps.Platform.DeactivateBot(agent.BotUserID); err != nil {
			s.deps.Platform.LogError("Failed to deactivate project bot after failed create", "bot_user_id", agent.BotUserID, "error", err)
		}
		if err := s.deps.Platform.HideDirectChannel(project.CreatedBy, agent.BotUserID); err != nil {
			s.deps.Platform.LogError("Failed to hide the direct message with the project bot after failed create", "bot_user_id", agent.BotUserID, "error", err)
		}
		if err := s.deps.Bots.EnsureBots(); err != nil {
			s.deps.Platform.LogError("Failed to reload agents after failed project create", "error", err)
		}
	}
	current, err := s.deps.Store.GetProject(project.ChannelID)
	if err != nil {
		s.deps.Platform.LogError("Failed to read project after failed create", "channel_id", project.ChannelID, "error", err)
		return
	}
	if current.State == store.ProjectStateProvisioning {
		if err := s.deps.Store.DeleteProvisioningProject(project.ChannelID); err != nil {
			s.deps.Platform.LogError("Failed to delete project after failed create", "channel_id", project.ChannelID, "error", err)
		}
		return
	}
	if err := s.deps.Store.EndProject(project.ChannelID, project.CreatedBy, true); err != nil {
		s.deps.Platform.LogError("Failed to end project after failed create", "channel_id", project.ChannelID, "error", err)
	}
}

// GetProject returns the project of channelID for a viewer who can read the
// channel.
func (s *Service) GetProject(_ context.Context, viewerID, channelID string) (*store.Project, error) {
	if !s.deps.Platform.HasPermissionToChannel(viewerID, channelID, model.PermissionReadChannelContent) {
		return nil, ErrForbidden
	}
	return s.deps.Store.GetProject(channelID)
}

// ListProjects returns the team's projects whose channels viewerID can read.
// It never returns nil.
func (s *Service) ListProjects(_ context.Context, viewerID, teamID string) ([]*store.Project, error) {
	projects, err := s.deps.Store.ListTeamProjects(teamID)
	if err != nil {
		return nil, err
	}
	visible := make([]*store.Project, 0, len(projects))
	for _, p := range projects {
		if p.State == store.ProjectStateProvisioning {
			continue
		}
		if s.deps.Platform.HasPermissionToChannel(viewerID, p.ChannelID, model.PermissionReadChannelContent) {
			visible = append(visible, p)
		}
	}
	return visible, nil
}

// canLead reports whether actorID may manage the project: its lead, or
// someone who manages the channel's roles.
func (s *Service) canLead(actorID string, project *store.Project) bool {
	user, err := s.deps.Platform.GetUser(actorID)
	if err != nil || user.IsGuest() || user.IsBot {
		return false
	}
	if actorID == project.LeadUserID {
		return s.isMember(project.ChannelID, actorID)
	}
	return s.deps.Platform.HasPermissionToChannel(actorID, project.ChannelID, model.PermissionManageChannelRoles)
}

// canAdminChannel reports whether actorID is an active person who can manage
// the project channel's roles: its channel admins, and team and system admins.
func (s *Service) canAdminChannel(actorID string, project *store.Project) bool {
	user, err := s.deps.Platform.GetUser(actorID)
	if err != nil || user.IsGuest() || user.IsBot || user.DeleteAt != 0 {
		return false
	}
	return s.deps.Platform.HasPermissionToChannel(actorID, project.ChannelID, model.PermissionManageChannelRoles)
}

func (s *Service) isMember(channelID, userID string) bool {
	member, err := s.memberOf(channelID, userID)
	return err == nil && member
}

// memberOf reports whether userID belongs to the channel, keeping a failed
// lookup apart from a "no".
func (s *Service) memberOf(channelID, userID string) (bool, error) {
	member, err := s.deps.Platform.GetChannelMember(channelID, userID)
	if err != nil {
		return false, err
	}
	return member != nil, nil
}

// EndProject ends an active project: wrap-up, checklist, archive, agent.
func (s *Service) EndProject(ctx context.Context, actorID, channelID string, skipWrapUp bool) (*store.Project, error) {
	project, err := s.GetProject(ctx, actorID, channelID)
	if err != nil {
		return nil, err
	}
	if !s.canLead(actorID, project) {
		return nil, ErrForbidden
	}
	return s.end(ctx, project, actorID, skipWrapUp, true)
}

// OnChannelArchived ends the project of an archived project channel without
// a wrap-up.
func (s *Service) OnChannelArchived(ctx context.Context, channelID, actorID string) error {
	project, err := s.deps.Store.GetProject(channelID)
	if errors.Is(err, store.ErrProjectNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if project.State != store.ProjectStateActive {
		return nil
	}
	_, err = s.end(ctx, project, actorID, true, false)
	if errors.Is(err, ErrNotActive) {
		return nil
	}
	return err
}

// endingResumeAfter is how long a project may stay ending before another end
// takes over its cleanup.
const endingResumeAfter = 10 * time.Minute

func (s *Service) end(ctx context.Context, project *store.Project, actorID string, skipWrapUp, archiveProjectChannel bool) (*store.Project, error) {
	var withoutWrapUp bool
	if project.State == store.ProjectStateEnding {
		// An end that stopped partway resumes once it has had time to finish
		// on its own; its wrap-up is not written again.
		if time.Since(time.UnixMilli(project.UpdateAt)) < endingResumeAfter {
			return nil, ErrNotActive
		}
		if err := s.deps.Store.ClaimEndingResume(project.ChannelID, project.UpdateAt); err != nil {
			if errors.Is(err, store.ErrProjectStateChanged) {
				return nil, ErrNotActive
			}
			return nil, err
		}
		withoutWrapUp = project.WrapUpArtifactID == ""
	} else {
		if err := s.deps.Store.TransitionProject(project.ChannelID, store.ProjectStateActive, store.ProjectStateEnding); err != nil {
			if errors.Is(err, store.ErrProjectStateChanged) {
				return nil, ErrNotActive
			}
			return nil, err
		}
		project.State = store.ProjectStateEnding
		s.publish(project)
		withoutWrapUp = skipWrapUp || !s.writeWrapUp(ctx, project)
	}

	// Links can no longer change while the project is ending, so the board
	// and checklist read here are the ones to clean up.
	project, err := s.deps.Store.GetProject(project.ChannelID)
	if err != nil {
		return nil, err
	}

	if project.PlaybookRunID != "" && s.deps.Playbooks != nil {
		if finishErr := s.deps.Playbooks.FinishRun(ctx, project.PlaybookRunID, actorID); finishErr != nil {
			s.deps.Platform.LogError("Failed to finish project checklist", "channel_id", project.ChannelID, "error", finishErr)
		}
	}

	// A cleanup step that fails leaves the project ending, so a later end
	// resumes it.
	if cleanErr := s.cleanUp(project, archiveProjectChannel); cleanErr != nil {
		return nil, fmt.Errorf("the project is still ending: %w", cleanErr)
	}

	if endErr := s.deps.Store.EndProject(project.ChannelID, actorID, withoutWrapUp); endErr != nil {
		if errors.Is(endErr, store.ErrProjectStateChanged) {
			return nil, ErrNotActive
		}
		return nil, endErr
	}

	s.retireAgent(project)

	ended, err := s.deps.Store.GetProject(project.ChannelID)
	if err != nil {
		return nil, err
	}
	s.publish(ended)
	return ended, nil
}

// writeWrapUp posts the wrap-up and saves it as an artifact. It reports
// whether the wrap-up was posted.
func (s *Service) writeWrapUp(ctx context.Context, project *store.Project) bool {
	if s.deps.WrapUps == nil {
		return false
	}
	bot := s.deps.Bots.GetBotByID(project.AgentBotUserID)
	if bot == nil || bot.GetConfig().ID != project.AgentID {
		return false
	}
	summary, err := s.deps.WrapUps.WriteWrapUp(ctx, bot, project, wrapUpPrompt)
	if err != nil || strings.TrimSpace(summary) == "" {
		if err != nil {
			s.deps.Platform.LogError("Failed to write project wrap-up", "channel_id", project.ChannelID, "error", err)
		}
		return false
	}
	if err := s.deps.Platform.CreatePost(&model.Post{ChannelId: project.ChannelID, UserId: project.AgentBotUserID, Message: summary}); err != nil {
		s.deps.Platform.LogError("Failed to post project wrap-up", "channel_id", project.ChannelID, "error", err)
		return false
	}
	if s.deps.Artifacts != nil {
		id, err := s.deps.Artifacts.SaveMarkdown(ctx, s.ArtifactActor(project), project.ChannelID, "Project wrap-up", []byte(summary))
		if err != nil {
			s.deps.Platform.LogError("Failed to save project wrap-up artifact", "channel_id", project.ChannelID, "error", err)
		} else if err := s.deps.Store.SetProjectArtifact(project.ChannelID, true, id); err != nil {
			s.deps.Platform.LogError("Failed to record project wrap-up artifact", "channel_id", project.ChannelID, "error", err)
		}
	}
	return true
}

// cleanUp revokes the agent's grants and archives the board and, when asked,
// the project channel. Every step can run again after a failure.
func (s *Service) cleanUp(project *store.Project, archiveProjectChannel bool) error {
	failures := []error{s.revokeGrants(project)}
	if project.BoardChannelID != "" {
		failures = append(failures, s.archiveChannel(project.ChannelID, project.BoardChannelID, "project board"))
	}
	if archiveProjectChannel {
		failures = append(failures, s.archiveChannel(project.ChannelID, project.ChannelID, "project channel"))
	}
	return errors.Join(failures...)
}

func (s *Service) archiveChannel(projectChannelID, channelID, what string) error {
	if err := s.deps.Platform.ArchiveChannel(channelID); err != nil {
		s.deps.Platform.LogError("Failed to archive the "+what, "channel_id", projectChannelID, "error", err)
		return fmt.Errorf("failed to archive the %s: %w", what, err)
	}
	return nil
}

// revokeGrants removes what the platform still grants the agent. A grant the
// platform fails to remove stays recorded as outstanding.
func (s *Service) revokeGrants(project *store.Project) error {
	grants, err := s.deps.Store.ListProjectGrants(project.ChannelID)
	if err != nil {
		s.deps.Platform.LogError("Failed to list project grants", "channel_id", project.ChannelID, "error", err)
		return fmt.Errorf("failed to list the project's grants: %w", err)
	}
	var failures []error
	for _, g := range grants {
		var revokeErr error
		switch g.TargetType {
		case store.ProjectGrantChannel:
			revokeErr = s.deps.Platform.SetChannelAdmin(g.TargetID, project.AgentBotUserID, false)
		case store.ProjectGrantTeam:
			revokeErr = s.deps.Platform.RemoveTeamMember(g.TargetID, project.AgentBotUserID)
		}
		if revokeErr != nil {
			s.deps.Platform.LogError("Failed to revoke project grant", "channel_id", project.ChannelID, "target_type", g.TargetType, "error", revokeErr)
			failures = append(failures, fmt.Errorf("failed to revoke a %s grant: %w", g.TargetType, revokeErr))
			continue
		}
		if err := s.deps.Store.RevokeProjectGrant(project.ChannelID, g.TargetType, g.TargetID); err != nil {
			s.deps.Platform.LogError("Failed to record revoked project grant", "channel_id", project.ChannelID, "error", err)
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (s *Service) retireAgent(project *store.Project) {
	if project.AgentID == "" {
		return
	}
	if err := s.deps.Store.DeleteAgent(project.AgentID); err != nil {
		s.deps.Platform.LogError("Failed to delete project agent", "agent_id", project.AgentID, "error", err)
	}
	if err := s.deps.Platform.DeactivateBot(project.AgentBotUserID); err != nil {
		s.deps.Platform.LogError("Failed to deactivate project bot", "bot_user_id", project.AgentBotUserID, "error", err)
	}
	if err := s.deps.Bots.EnsureBots(); err != nil {
		s.deps.Platform.LogError("Failed to reload agents after ending project", "error", err)
	}
}

// TransferLead makes another non-guest member of the channel the lead.
func (s *Service) TransferLead(ctx context.Context, actorID, channelID, leadUserID string) (*store.Project, error) {
	project, err := s.GetProject(ctx, actorID, channelID)
	if err != nil {
		return nil, err
	}
	if !project.Live() {
		return nil, ErrNotActive
	}
	if !s.canLead(actorID, project) {
		return nil, ErrForbidden
	}
	lead, err := s.deps.Platform.GetUser(leadUserID)
	if err != nil {
		return nil, ErrInvalidRequest
	}
	if lead.IsGuest() || lead.IsBot || lead.DeleteAt != 0 || !s.isMember(channelID, leadUserID) {
		return nil, ErrInvalidRequest
	}
	if err := s.deps.Store.SetProjectLead(channelID, leadUserID); err != nil {
		return nil, err
	}
	if project.CheckinCron != "" && project.NextCheckinAt == 0 {
		if err := s.resumeCheckins(project); err != nil {
			s.deps.Platform.LogError("Failed to resume project check-ins", "channel_id", channelID, "error", err)
		}
	}
	return s.reloadAndPublish(channelID)
}

// resumeCheckins schedules the next check-in of a project whose check-ins
// were paused, for example because its lead left.
func (s *Service) resumeCheckins(project *store.Project) error {
	schedule, err := ParseSchedule(project.CheckinCron, project.CheckinTimezone)
	if err != nil {
		return err
	}
	next, ok := schedule.Next(time.Now())
	if !ok {
		return errors.New("the schedule never runs")
	}
	return s.deps.Store.SetProjectSchedule(project.ChannelID, project.CheckinCron, project.CheckinTimezone, next.UnixMilli())
}

// UpdateSchedule changes the check-in schedule. An empty cron turns
// check-ins off.
func (s *Service) UpdateSchedule(ctx context.Context, actorID, channelID, cron, timezone string) (*store.Project, error) {
	project, err := s.GetProject(ctx, actorID, channelID)
	if err != nil {
		return nil, err
	}
	if !project.Live() {
		return nil, ErrNotActive
	}
	if !s.canLead(actorID, project) {
		return nil, ErrForbidden
	}
	cron = strings.TrimSpace(cron)
	var nextAt int64
	if cron != "" {
		schedule, err := ParseSchedule(cron, timezone)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
		}
		next, ok := schedule.Next(time.Now())
		if !ok {
			return nil, fmt.Errorf("%w: the schedule never runs", ErrInvalidRequest)
		}
		nextAt = next.UnixMilli()
	} else {
		timezone = ""
	}
	if err := s.deps.Store.SetProjectSchedule(channelID, cron, timezone, nextAt); err != nil {
		return nil, err
	}
	return s.reloadAndPublish(channelID)
}

// GetChecklistSummary returns the linked checklist run as the viewer sees it.
func (s *Service) GetChecklistSummary(ctx context.Context, viewerID, channelID string) (*ChecklistSummary, error) {
	project, err := s.GetProject(ctx, viewerID, channelID)
	if err != nil {
		return nil, err
	}
	if project.PlaybookRunID == "" || s.deps.Playbooks == nil {
		return &ChecklistSummary{RunID: project.PlaybookRunID}, nil
	}
	summary, err := s.deps.Playbooks.RunSummary(ctx, project.PlaybookRunID, viewerID)
	if err != nil {
		return nil, err
	}
	summary.RunID = project.PlaybookRunID
	return summary, nil
}

func (s *Service) reloadAndPublish(channelID string) (*store.Project, error) {
	project, err := s.deps.Store.GetProject(channelID)
	if err != nil {
		return nil, err
	}
	s.publish(project)
	return project, nil
}

func (s *Service) broadcast(channelID string) {
	project, err := s.deps.Store.GetProject(channelID)
	if err != nil {
		s.deps.Platform.LogError("Failed to read project for broadcast", "channel_id", channelID, "error", err)
		return
	}
	s.publish(project)
}

func (s *Service) publish(project *store.Project) {
	if project == nil {
		return
	}
	s.publishResponse(s.ProjectResponse(project))
}

func (s *Service) publishResponse(response Response) {
	project := response.Project
	// Plugin RPC gob-encodes the payload, so it carries only plain values.
	raw, err := json.Marshal(response)
	if err != nil {
		s.deps.Platform.LogError("Failed to encode project update", "channel_id", project.ChannelID, "error", err)
		return
	}
	var flat map[string]any
	if err := json.Unmarshal(raw, &flat); err != nil {
		s.deps.Platform.LogError("Failed to encode project update", "channel_id", project.ChannelID, "error", err)
		return
	}
	payload := map[string]any{"project": flat}
	s.deps.Platform.PublishWebSocketEvent(WebSocketEventProjectUpdated, payload, &model.WebsocketBroadcast{ChannelId: project.ChannelID})
}

// liveProjectFor returns the live project bot leads, failing closed when the
// feature is off, the project is not running, or the bot belongs to any
// channel outside the project.
func (s *Service) liveProjectFor(bot *bots.Bot) (*store.Project, error) {
	if !s.enabled() || !bot.IsProjectAgent() {
		return nil, ErrDisabled
	}
	cfg := bot.GetConfig()
	project, err := s.deps.Store.GetProject(cfg.ProjectChannelID)
	if err != nil {
		return nil, err
	}
	if project.AgentID != cfg.ID || project.AgentBotUserID != bot.BotUserID() {
		return nil, ErrForbidden
	}
	if project.State != store.ProjectStateActive && project.State != store.ProjectStateEnding {
		return nil, ErrNotActive
	}
	memberships, err := s.botChannelIDs(bot.BotUserID(), project.TeamID)
	if err != nil {
		return nil, fmt.Errorf("failed to check the project agent's channels: %w", err)
	}
	allowed := []string{project.ChannelID}
	if project.BoardChannelID != "" {
		allowed = append(allowed, project.BoardChannelID)
	}
	for _, id := range memberships {
		if !slices.Contains(allowed, id) {
			return nil, ErrExtraMembership
		}
	}
	return project, nil
}

// CheckTurn implements conversations.ProjectGate.
func (s *Service) CheckTurn(_ context.Context, bot *bots.Bot, channel *model.Channel, user *model.User) error {
	project, err := s.liveProjectFor(bot)
	if err != nil {
		return err
	}
	if channel == nil || channel.Id != project.ChannelID || channel.DeleteAt != 0 {
		return ErrForbidden
	}
	if user == nil || user.IsBot && user.Id != bot.BotUserID() {
		return ErrForbidden
	}
	if user.Id != bot.BotUserID() && !s.isMember(project.ChannelID, user.Id) {
		return ErrForbidden
	}
	return nil
}

// AgentStore reads and updates stored agents.
type AgentStore interface {
	ListAgents() ([]*llm.BotConfig, error)
	// UpdateAgentIfUnchanged returns store.ErrAgentChanged when the agent was
	// saved since it was read.
	UpdateAgentIfUnchanged(cfg *llm.BotConfig, expectedUpdateAt int64, meta store.AgentVersionMeta) error
}

// BackfillAgentTools gives project agents created before their embedded
// Mattermost tools were seeded those tools, and returns how many it updated.
// An agent with any MCP tool, or with tools turned off, is left alone, and so
// is one edited since it was read. It
// runs at activation before agents are loaded, so every node loads the
// result.
func BackfillAgentTools(agents AgentStore) (int, error) {
	all, err := agents.ListAgents()
	if err != nil {
		return 0, err
	}
	updated := 0
	for _, agent := range all {
		if !agent.IsProjectAgent() || agent.DisableTools || agent.AutoEnableNewMCPTools || len(agent.EnabledMCPTools) > 0 {
			continue
		}
		next := *agent
		next.EnabledMCPTools = ProjectEmbeddedTools()
		err := agents.UpdateAgentIfUnchanged(&next, agent.UpdateAt, store.AgentVersionMeta{Source: store.AgentVersionSourceSystem})
		if errors.Is(err, store.ErrAgentChanged) {
			continue
		}
		if err != nil {
			return updated, fmt.Errorf("failed to give project agent %s its tools: %w", agent.ID, err)
		}
		updated++
	}
	return updated, nil
}

// AgentRetired reports whether agent no longer leads a live project.
func (s *Service) AgentRetired(agent *llm.BotConfig) (bool, error) {
	if agent == nil || !agent.IsProjectAgent() {
		return false, nil
	}
	project, err := s.deps.Store.GetProject(agent.ProjectChannelID)
	if errors.Is(err, store.ErrProjectNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	switch project.State {
	case store.ProjectStateEnded:
		return true, nil
	case store.ProjectStateProvisioning:
		// CreateProject records the agent on the project only after creating it.
		return false, nil
	default:
		return project.AgentID != agent.ID, nil
	}
}

// SystemPromptSuffix implements conversations.ProjectGate.
// Setup turns leave out the status note: channel members write it, and setup
// turns can change the agent's own instructions.
func (s *Service) SystemPromptSuffix(_ context.Context, bot *bots.Bot, operation string) string {
	if bot == nil || !bot.IsProjectAgent() {
		return ""
	}
	project, err := s.deps.Store.GetProject(bot.GetConfig().ProjectChannelID)
	if err != nil || !project.Live() {
		return ""
	}
	suffix := FormatStatusSuffix(project, operation != llm.OperationAgentSetup)
	if operation == llm.OperationProjectRun {
		suffix += "\n\n" + runThreadInstructions
	}
	return suffix
}

// Scope implements llmcontext.ProjectRuntime.
func (s *Service) Scope(_ context.Context, bot *bots.Bot, channel *model.Channel) (llmcontext.ProjectScope, error) {
	project, err := s.liveProjectFor(bot)
	if err != nil {
		return llmcontext.ProjectScope{}, err
	}
	if channel == nil || channel.Id != project.ChannelID {
		return llmcontext.ProjectScope{}, llmcontext.ErrProjectTurnUnavailable
	}
	scope := llmcontext.ProjectScope{
		WriteChannelIDs:        []string{project.ChannelID},
		BotPluginOrigins:       []string{BoardsOrigin, PlaybooksOrigin},
		RequesterPluginOrigins: []string{CursorOrigin},
		PreloadedMCPTools:      []llm.EnabledMCPTool{{ServerOrigin: mcp.EmbeddedClientKey, ToolName: createBookmarkToolName}},
	}
	if project.BoardChannelID != "" {
		scope.ExtraChannelIDs = []string{project.BoardChannelID}
		scope.WriteChannelIDs = append(scope.WriteChannelIDs, project.BoardChannelID)
	}
	return scope, nil
}

// BindPluginTools implements llmcontext.ProjectRuntime.
func (s *Service) BindPluginTools(_ context.Context, bot *bots.Bot, llmCtx *llm.Context, tools []llm.Tool) []llm.Tool {
	project, err := s.liveProjectFor(bot)
	if err != nil || llmCtx == nil || llmCtx.Channel == nil || llmCtx.Channel.Id != project.ChannelID {
		return nil
	}
	interactive := llmCtx.ToolCatalog.InteractiveUserPresent
	return NewBinder(project, interactive, s.binderCallbacks(bot)).Bind(tools)
}

func (s *Service) binderCallbacks(bot *bots.Bot) BinderCallbacks {
	return BinderCallbacks{
		Current: s.deps.Store.GetProject,
		BoardCreated: func(ctx context.Context, llmCtx *llm.Context, project *store.Project, boardChannelID string) error {
			linked, err := s.linkOnce(project.ChannelID, boardChannelID, s.deps.Store.SetProjectBoard, func(p *store.Project) string { return p.BoardChannelID })
			if err != nil {
				return err
			}
			if linked {
				s.addProjectBookmark(ctx, llmCtx, project, boardBookmarkDisplayName, paneQuery(projectPaneTabBoard))
			}
			if err := s.grantChannelAdmin(project.ChannelID, boardChannelID, bot.BotUserID()); err != nil {
				return err
			}
			if err := s.addBoardMembers(project.ChannelID, boardChannelID, bot.BotUserID()); err != nil {
				return err
			}
			s.broadcast(project.ChannelID)
			return nil
		},
		RunThread: s.deps.Store.GetProjectThread,
		CursorAgentCreated: func(_ context.Context, project *store.Project, rootPostID, agentID string) error {
			return s.deps.Store.SetProjectThreadExternalID(project.ChannelID, rootPostID, agentID)
		},
		CursorAgents: s.cursorAgentIDs,
		Creates:      s.creates,
		RunCreated: func(ctx context.Context, llmCtx *llm.Context, project *store.Project, runID string) error {
			linked, err := s.linkOnce(project.ChannelID, runID, s.deps.Store.SetProjectRun, func(p *store.Project) string { return p.PlaybookRunID })
			if err != nil {
				return err
			}
			if linked {
				s.addProjectBookmark(ctx, llmCtx, project, runBookmarkDisplayName, paneQuery(projectPaneTabChecklist))
			}
			s.broadcast(project.ChannelID)
			return nil
		},
	}
}

// cursorAgentIDs returns the Cursor agents the project's run threads
// started.
func (s *Service) cursorAgentIDs(channelID string) ([]string, error) {
	threads, err := s.deps.Store.ListProjectThreads(channelID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, thread := range threads {
		if thread.Kind == store.ProjectThreadKindCursor && thread.ExternalID != "" {
			ids = append(ids, thread.ExternalID)
		}
	}
	return ids, nil
}

// inRunThread reports whether llmCtx's turn is in one of the project's run
// threads. A failed lookup counts as one, so the caller offers less.
func (s *Service) inRunThread(channelID string, llmCtx *llm.Context) bool {
	rootID := turnThreadRoot(llmCtx)
	if rootID == "" {
		return false
	}
	_, err := s.deps.Store.GetProjectThread(channelID, rootID)
	return !errors.Is(err, store.ErrProjectThreadNotFound)
}

// addBoardMembers adds the members of the project channel to the board
// channel, which Boards requires to read the board. One member failing
// doesn't stop the rest.
func (s *Service) addBoardMembers(channelID, boardChannelID, botUserID string) error {
	members, err := s.deps.Platform.ChannelMemberIDs(channelID)
	if err != nil {
		return fmt.Errorf("failed to list the project channel's members: %w", err)
	}
	for _, userID := range members {
		if userID == botUserID {
			continue
		}
		if err := s.addBoardMember(channelID, boardChannelID, userID); err != nil {
			s.deps.Platform.LogError("Failed to add a project member to the board channel", "channel_id", channelID, "board_channel_id", boardChannelID, "user_id", userID, "error", err)
		}
	}
	return nil
}

// addBoardMember adds userID to the board channel, then takes them out again
// if they left the project channel meanwhile, so a leave that raced the add
// doesn't leave them with board access.
func (s *Service) addBoardMember(channelID, boardChannelID, userID string) error {
	if err := s.deps.Platform.AddChannelMember(boardChannelID, userID); err != nil {
		return err
	}
	member, err := s.memberOf(channelID, userID)
	if err != nil {
		return fmt.Errorf("failed to check whether the user is still in the project channel: %w", err)
	}
	if !member {
		return s.deps.Platform.RemoveChannelMember(boardChannelID, userID)
	}
	return nil
}

// OnChannelMemberJoined adds whoever joins a live project channel to its
// board channel.
func (s *Service) OnChannelMemberJoined(channelID, userID string) error {
	if !s.enabled() {
		return nil
	}
	project, err := s.boardProject(channelID, userID)
	if project == nil || err != nil {
		return err
	}
	return s.addBoardMember(channelID, project.BoardChannelID, userID)
}

// OnChannelMemberLeft removes whoever leaves a live project channel from its
// board channel, also while project channels are turned off.
func (s *Service) OnChannelMemberLeft(channelID, userID string) error {
	project, err := s.boardProject(channelID, userID)
	if project == nil || err != nil {
		return err
	}
	return s.deps.Platform.RemoveChannelMember(project.BoardChannelID, userID)
}

// boardProject returns the live project of channelID when it has a board
// and userID isn't its agent, or nil.
func (s *Service) boardProject(channelID, userID string) (*store.Project, error) {
	project, err := s.deps.Store.GetProject(channelID)
	if errors.Is(err, store.ErrProjectNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !project.Live() || project.BoardChannelID == "" || userID == project.AgentBotUserID {
		return nil, nil
	}
	return project, nil
}

// linkOnce records id with set, and accepts a link that already holds the
// same id, so a retry after a later step failed can finish that step. It
// reports whether this call recorded the link.
func (s *Service) linkOnce(channelID, id string, set func(channelID, id string) error, linked func(*store.Project) string) (bool, error) {
	err := set(channelID, id)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, store.ErrProjectLinkSet) {
		return false, err
	}
	project, getErr := s.deps.Store.GetProject(channelID)
	if getErr != nil {
		return false, getErr
	}
	if project.State == store.ProjectStateEnded || linked(project) != id {
		return false, err
	}
	return false, nil
}

// OperationTools implements conversations.OperationTools for the project
// operations.
func (s *Service) OperationTools(_ context.Context, bot *bots.Bot, llmCtx *llm.Context) []llm.Tool {
	if _, err := s.liveProjectFor(bot); err != nil {
		return nil
	}
	return s.ToolsForRequest(bot, llmCtx)
}

// Claims implements agentsetup.Extension for project agents.
func (s *Service) Claims(agent *llm.BotConfig) bool {
	return agent != nil && agent.IsProjectAgent()
}

// CanSetUpInChannel implements agentsetup.Extension: only someone who can
// manage the project channel's roles runs the agent's setup there.
func (s *Service) CanSetUpInChannel(_ context.Context, agent *llm.BotConfig, requesterID string) bool {
	if !s.Claims(agent) || !s.enabled() {
		return false
	}
	project, err := s.deps.Store.GetProject(agent.ProjectChannelID)
	if err != nil || !project.Live() || project.AgentID != agent.ID {
		return false
	}
	return s.canAdminChannel(requesterID, project)
}

// Instructions implements agentsetup.Extension. Project setup renders its own
// prompt, so nothing is added to the regular one.
func (s *Service) Instructions(*llm.BotConfig) string {
	return ""
}

// Tools implements agentsetup.Extension.
func (s *Service) Tools(ctx context.Context, agent *llm.BotConfig, llmCtx *llm.Context) []llm.Tool {
	if !s.Claims(agent) {
		return nil
	}
	bot := s.deps.Bots.GetBotByID(agent.BotUserID)
	if bot == nil || bot.GetConfig().ID != agent.ID {
		return nil
	}
	return s.OperationTools(ctx, bot, llmCtx)
}

// ArtifactAutoExecute reports whether a channel artifact tool runs unasked
// for bot: a project agent manages its own project's library while someone
// is present. Unattended turns, such as check-ins, write as the lead, so
// there the tools keep asking and are dropped, and posts the agent reads
// can't borrow the lead's bookmark permissions.
func (s *Service) ArtifactAutoExecute(bot *bots.Bot, llmCtx *llm.Context) bool {
	if llmCtx == nil || llmCtx.Channel == nil || !llmCtx.ToolCatalog.InteractiveUserPresent {
		return false
	}
	project, err := s.liveProjectFor(bot)
	return err == nil && llmCtx.Channel.Id == project.ChannelID
}

// ArtifactActor is who project writes to the artifact library are credited
// to when no session is present: the project bot.
func (s *Service) ArtifactActor(project *store.Project) channelartifacts.Actor {
	return channelartifacts.Actor{UserID: project.AgentBotUserID, BotUserID: project.AgentBotUserID}
}

// Authorizer wraps base so whoever manages a live project channel's roles may
// manage its agent's non-sensitive settings.
// Sensitive settings stay with base.
func (s *Service) Authorizer(base agentconfig.Authorizer) agentconfig.Authorizer {
	return projectAuthorizer{base: base, service: s}
}

type projectAuthorizer struct {
	base    agentconfig.Authorizer
	service *Service
}

func (a projectAuthorizer) CanManage(ctx context.Context, actorID string, agent *llm.BotConfig) bool {
	if agent == nil || !agent.IsProjectAgent() {
		return a.base != nil && a.base.CanManage(ctx, actorID, agent)
	}
	if !a.service.enabled() {
		return false
	}
	project, err := a.service.deps.Store.GetProject(agent.ProjectChannelID)
	if err != nil || !project.Live() || project.AgentID != agent.ID {
		return false
	}
	return a.service.canAdminChannel(actorID, project)
}

func (a projectAuthorizer) CanManageServiceAccounts(ctx context.Context, actorID string, agent *llm.BotConfig) bool {
	return a.base != nil && a.base.CanManageServiceAccounts(ctx, actorID, agent)
}

// ErrProjectAgentInvariant is returned for a write that would change what
// makes an agent its project's agent.
var ErrProjectAgentInvariant = errors.New("a project agent keeps its username, its project channel and scoped channel mode with a service account, and can't use every new MCP tool automatically")

// CheckAgentChange refuses any write that breaks a project agent's
// invariants, or makes another agent a project agent.
func (a projectAuthorizer) CheckAgentChange(ctx context.Context, actorID string, stored, proposed *llm.BotConfig) error {
	if checker, ok := a.base.(agentconfig.ChangeChecker); ok {
		if err := checker.CheckAgentChange(ctx, actorID, stored, proposed); err != nil {
			return err
		}
	}
	return checkProjectAgentInvariants(stored, proposed)
}

// CheckSelfSetupChange holds a project agent configuring itself to the same
// invariants.
func (a projectAuthorizer) CheckSelfSetupChange(ctx context.Context, actorID string, stored, proposed *llm.BotConfig, confirmed bool) error {
	if checker, ok := a.base.(agentconfig.SelfSetupChecker); ok {
		if err := checker.CheckSelfSetupChange(ctx, actorID, stored, proposed, confirmed); err != nil {
			return err
		}
	}
	return checkProjectAgentInvariants(stored, proposed)
}

func checkProjectAgentInvariants(stored, proposed *llm.BotConfig) error {
	if !stored.IsProjectAgent() {
		if proposed.IsProjectAgent() {
			return ErrProjectAgentInvariant
		}
		return nil
	}
	if proposed.ProjectChannelID != stored.ProjectChannelID ||
		proposed.ID != stored.ID ||
		proposed.BotUserID != stored.BotUserID ||
		proposed.Name != stored.Name ||
		proposed.CreatorID != stored.CreatorID ||
		!proposed.ScopedChannelMode ||
		!proposed.UseServiceAccountAuth ||
		proposed.AutoEnableNewMCPTools ||
		!sameChannelSet(proposed.ScopedExtraChannelIDs, stored.ScopedExtraChannelIDs) {
		return ErrProjectAgentInvariant
	}
	return nil
}

func sameChannelSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(slices.Compact(a), slices.Compact(b))
}
