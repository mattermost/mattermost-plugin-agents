// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"github.com/mattermost/mattermost/server/public/model"
)

// OperationTools supplies the tools a conversation operation adds to every
// one of its turns: the first one, replies, regenerations, and tool
// decisions. They are added after the agent's own catalog, so they are
// present even when the agent's tools are turned off, and the turn's policy
// (approval, unattended filtering) still applies to them.
type OperationTools interface {
	OperationTools(ctx context.Context, bot *bots.Bot, llmCtx *llm.Context) []llm.Tool
}

// OperationCatalogFilter is an optional addition to OperationTools. It narrows
// the agent's own catalog on every turn of the operation, before the
// operation's tools are added, so it never removes them and no entry point
// that builds a turn can skip it.
type OperationCatalogFilter interface {
	KeepOperationTool(ctx context.Context, bot *bots.Bot, llmCtx *llm.Context, tool llm.Tool) bool
}

// RegisterOperation makes conversations recorded with operation get tools
// on every turn and regenerate like ordinary conversations. tools may be nil.
// Register operations before the plugin starts serving requests.
func (c *Conversations) RegisterOperation(operation string, tools OperationTools) {
	if operation == "" {
		panic("conversations: RegisterOperation requires an operation")
	}
	c.operationsMu.Lock()
	defer c.operationsMu.Unlock()
	if c.operations == nil {
		c.operations = make(map[string]OperationTools)
	}
	c.operations[operation] = tools
}

func (c *Conversations) registeredOperation(operation string) (OperationTools, bool) {
	c.operationsMu.RLock()
	defer c.operationsMu.RUnlock()
	tools, ok := c.operations[operation]
	return tools, ok
}

// AgentThreadRequest starts a new thread with an agent on behalf of User.
type AgentThreadRequest struct {
	Bot *bots.Bot
	// User is who the turn runs for: access to the agent, the channel, and
	// tools is checked as them, exactly as for a message they posted.
	User *model.User
	// Channel is where the thread starts. Nil means User's DM with the agent.
	Channel *model.Channel
	// Operation is recorded on the conversation; see RegisterOperation.
	Operation string
	// Message is the thread's root post.
	Message string
	// PostAsUser posts Message as User, who is then present to answer
	// approvals and questions, like a message they sent. It is only allowed in
	// User's DM with the agent. Otherwise the agent posts Message and the
	// first turn runs unattended.
	PostAsUser bool
	// RequesterPresent runs the first turn as if User had posted it: they
	// just started the thread from an authenticated request in Channel and
	// are looking at it. It is only allowed in a channel other than a DM and
	// without PostAsUser.
	RequesterPresent bool
	// Instruction is the first user turn the agent answers when the agent
	// posts the root. It is never posted. Ignored with PostAsUser, where the
	// root post is the first user turn.
	Instruction string
	// RootProps are added to the root post.
	RootProps map[string]any
	// SystemPrompt renders the conversation's system prompt from the first
	// turn's context. Nil uses the direct message system prompt.
	SystemPrompt func(llmCtx *llm.Context) (string, error)
}

// AgentThreadRequesterPresentProp marks the root post of a thread started
// with RequesterPresent, so the requester's tool decisions, answers, and
// regenerations on its runs keep the attended tools of its first turn.
const AgentThreadRequesterPresentProp = "agent_thread_requester_present"

// AgentThread is a started agent thread. Its first turn keeps running in the
// background after StartAgentThread returns.
type AgentThread struct {
	RootPost  *model.Post
	BotUserID string
}

// ErrAgentThreadPostAsUserOutsideDM is returned when PostAsUser is requested
// for a channel other than the user's DM with the agent.
var ErrAgentThreadPostAsUserOutsideDM = errors.New("an agent thread can only be posted as the user in their direct message with the agent")

// ErrAgentThreadRequesterPresentInDM is returned when RequesterPresent is
// requested together with PostAsUser or in a direct message.
var ErrAgentThreadRequesterPresentInDM = errors.New("an agent thread's requester can only be marked present for an agent-posted thread outside direct messages")

// StartAgentThread posts the root of a new thread and answers it with the
// agent in the background, under the same turn policy as a message the user
// posted there. Later replies in the thread continue the conversation like
// any other. ctx must outlive the request and carry the user's session ID.
func (c *Conversations) StartAgentThread(ctx context.Context, req AgentThreadRequest) (thread *AgentThread, err error) {
	ctx, span := telemetry.Tracer().Start(ctx, "start agent thread",
		trace.WithAttributes(telemetry.LLMOperation.String(req.Operation)),
	)
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "failed to start agent thread")
		}
		span.End()
	}()

	if req.Bot == nil || req.User == nil {
		return nil, errors.New("agent thread is missing its agent or user")
	}
	if req.Operation == "" || req.Message == "" {
		return nil, errors.New("agent thread is missing its operation or message")
	}
	if c.convService == nil {
		return nil, errors.New("conversation service not configured")
	}
	botUserID := req.Bot.GetMMBot().UserId
	span.SetAttributes(telemetry.AgentID.String(botUserID), telemetry.UserID.String(req.User.Id))

	channel := req.Channel
	if channel == nil {
		// Getting the DM creates it, so a user who may not use the agent is
		// refused first.
		if restrictionErr := c.bots.CheckUsageRestrictionsForUser(ctx, req.Bot, req.User.Id); restrictionErr != nil {
			return nil, restrictionErr
		}
		dm, dmErr := c.mmClient.GetDirectChannel(req.User.Id, botUserID)
		if dmErr != nil {
			return nil, fmt.Errorf("failed to get DM channel: %w", dmErr)
		}
		channel = dm
	}
	if req.PostAsUser && !isDMBetween(channel, botUserID, req.User.Id) {
		return nil, ErrAgentThreadPostAsUserOutsideDM
	}
	if req.RequesterPresent && (req.PostAsUser || channel.IsGroupOrDirect()) {
		return nil, ErrAgentThreadRequesterPresentInDM
	}

	root := &model.Post{ChannelId: channel.Id, Message: req.Message}
	for key, value := range req.RootProps {
		root.AddProp(key, value)
	}
	if req.RequesterPresent {
		root.AddProp(AgentThreadRequesterPresentProp, true)
	} else {
		root.DelProp(AgentThreadRequesterPresentProp)
	}
	turnReq := turnRequest{bot: req.Bot, user: req.User, channel: channel, operation: req.Operation, requesterPresent: req.RequesterPresent}
	if req.PostAsUser {
		root.UserId = req.User.Id
		turnReq.trigger = root
	} else {
		root.UserId = botUserID
	}
	policy, err := c.resolveTurnPolicy(ctx, turnReq)
	if err != nil {
		return nil, err
	}

	if req.PostAsUser {
		err = c.mmClient.DM(req.User.Id, botUserID, root)
	} else {
		err = c.mmClient.CreatePost(root)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create agent thread root post: %w", err)
	}
	span.SetAttributes(telemetry.ThreadRootPostID.String(root.Id))

	go func() {
		if runErr := c.runAgentThread(ctx, policy, root, req); runErr != nil {
			c.mmClient.LogError("Failed to answer agent thread", "error", runErr, "post_id", root.Id, "operation", req.Operation)
		}
	}()

	return &AgentThread{RootPost: root, BotUserID: botUserID}, nil
}

// isDMBetween reports whether channel is exactly the DM between the two users.
func isDMBetween(channel *model.Channel, userID1, userID2 string) bool {
	return channel != nil && channel.Type == model.ChannelTypeDirect &&
		channel.Name == model.GetDMNameFromIds(userID1, userID2)
}

func (c *Conversations) runAgentThread(ctx context.Context, policy *turnPolicy, root *model.Post, req AgentThreadRequest) (err error) {
	bot, user, channel := policy.bot, policy.user, policy.channel
	responsePost := &model.Post{ChannelId: channel.Id, RootId: root.Id}
	if placeholderErr := c.createResponsePlaceholder(bot.GetMMBot().UserId, responsePost, root.Id); placeholderErr != nil {
		return fmt.Errorf("unable to create response placeholder: %w", placeholderErr)
	}
	progress := newResponseProgressReporter(ctx, c.mmClient, responsePost)
	defer progress.Flush()
	progress.Advance(responseProgressCheckingMCP)
	defer func() {
		if err != nil {
			c.failResponsePlaceholder(responsePost, c.responseLocale(user, channel))
		}
	}()

	llmContext, err := policy.buildContext(ctx, "Failed to load user tool preferences for agent thread")
	if err != nil {
		return err
	}
	progress.Advance(responseProgressLoadingConversation)

	var systemPrompt string
	if req.SystemPrompt != nil {
		systemPrompt, err = req.SystemPrompt(llmContext)
	} else {
		systemPrompt, err = c.prompts.Format(prompts.PromptDirectMessageQuestionSystem, llmContext)
	}
	if err != nil {
		return fmt.Errorf("failed to format agent thread system prompt: %w", err)
	}

	userMessage := req.Instruction
	var userPostID *string
	if req.PostAsUser {
		userMessage = root.Message
		userPostID = &root.Id
	}
	channelID := channel.Id
	rootID := root.Id
	created, err := c.convService.CreateConversation(conversation.CreateConversationParams{
		UserID:       user.Id,
		SessionID:    auth.SessionIDFromContext(ctx),
		BotID:        bot.GetMMBot().UserId,
		ChannelID:    &channelID,
		RootPostID:   &rootID,
		Operation:    req.Operation,
		SystemPrompt: systemPrompt,
		UserMessage:  userMessage,
		UserPostID:   userPostID,
	})
	if err != nil {
		return fmt.Errorf("failed to create agent thread conversation: %w", err)
	}

	return c.streamDMConversation(ctx, policy, root, responsePost, progress, llmContext, &DMConversationResult{
		ConversationID: created.ConversationID,
		IsNew:          true,
		UserTurnID:     created.UserTurnID,
	})
}
