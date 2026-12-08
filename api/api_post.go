// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/render"
	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/genui"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/meetings"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmtools"
	"github.com/mattermost/mattermost-plugin-agents/v2/react"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"github.com/mattermost/mattermost-plugin-agents/v2/threads"
	"github.com/mattermost/mattermost/server/public/model"
)

const (
	TitleThreadSummary     = "Thread Summary"
	TitleFindActionItems   = "Action Items"
	TitleFindOpenQuestions = "Open Questions"
)

func (a *API) postAuthorizationRequired(c *gin.Context) {
	_, channel := a.readablePost(c)
	if c.IsAborted() {
		return
	}

	userID := c.GetHeader("Mattermost-User-Id")
	bot := c.MustGet(ContextBotKey).(*bots.Bot)
	if err := a.bots.CheckUsageRestrictions(c.Request.Context(), userID, bot, channel); err != nil {
		c.AbortWithError(http.StatusForbidden, err)
		return
	}
}

// readablePost loads the :postid post and its channel into the request
// context, returning whichever it loaded, and aborts unless the requester can
// read that channel. Missing or soft-deleted posts answer 404.
func (a *API) readablePost(c *gin.Context) (*model.Post, *model.Channel) {
	post, err := a.pluginAPI.Post.GetPost(c.Param("postid"))
	if mmapi.IsNotFound(err) {
		c.AbortWithError(http.StatusNotFound, errors.New("post not found"))
		return nil, nil
	}
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, err)
		return nil, nil
	}
	if post.DeleteAt != 0 {
		c.AbortWithError(http.StatusNotFound, errors.New("post not found"))
		return post, nil
	}
	c.Set(ContextPostKey, post)

	channel, err := a.pluginAPI.Channel.Get(post.ChannelId)
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, err)
		return post, nil
	}
	c.Set(ContextChannelKey, channel)

	if !a.pluginAPI.User.HasPermissionToChannel(c.GetHeader("Mattermost-User-Id"), channel.Id, model.PermissionReadChannel) {
		c.AbortWithError(http.StatusForbidden, errors.New("user doesn't have permission to read the post's channel"))
	}
	return post, channel
}

// agentPostAuthorizationRequired authorizes a request on the run behind an
// agent post: the requester must be able to read the post's channel, and the
// post must be one an agent wrote. Whether the requester may still use that
// agent is checked by the service for each route that runs it again.
func (a *API) agentPostAuthorizationRequired(c *gin.Context) {
	post, channel := a.readablePost(c)
	rec := auditRec(c)
	if post != nil {
		audit.AddParam(rec, audit.KeyPostID, post.Id)
	}
	if channel != nil {
		audit.AddParam(rec, audit.KeyChannelID, channel.Id)
	}
	if c.IsAborted() {
		return
	}

	bot := a.bots.GetBotByID(post.UserId)
	if bot == nil {
		c.AbortWithError(http.StatusBadRequest, errors.New("not a bot post"))
		return
	}
	c.Set(ContextBotKey, bot)
	audit.AddParam(rec, audit.KeyAgentID, bot.GetMMBot().UserId)
}

// abortWithServiceError aborts with err: a missing license gets the license
// error response, anything else the status statusFor maps it to.
func abortWithServiceError(c *gin.Context, err error, statusFor func(error) int) {
	if _, ok := errors.AsType[*enterprise.LicenseError](err); ok {
		abortNotLicensed(c, err)
		return
	}
	c.AbortWithError(statusFor(err), err)
}

func (a *API) handleReact(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	post := c.MustGet(ContextPostKey).(*model.Post)
	channel := c.MustGet(ContextChannelKey).(*model.Channel)
	bot := c.MustGet(ContextBotKey).(*bots.Bot)

	if err := a.enforceEmptyBody(c); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	requestingUser, err := a.pluginAPI.User.Get(userID)
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, err)
		return
	}

	context := a.contextBuilder.BuildLLMContextUserRequest(
		bot,
		requestingUser,
		channel,
	)

	emojiName, err := react.New(
		bot.LLM(),
		a.prompts,
	).Resolve(c.Request.Context(), post.Message, context)
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, err)
		return
	}

	// Add reaction to the post as the requesting user
	if err := a.pluginAPI.Post.AddReaction(&model.Reaction{
		EmojiName: emojiName,
		UserId:    userID,
		PostId:    post.Id,
	}); err != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to add reaction: %w", err))
	}

	c.Status(http.StatusOK)
}

func (a *API) handleThreadAnalysis(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	post := c.MustGet(ContextPostKey).(*model.Post)
	channel := c.MustGet(ContextChannelKey).(*model.Channel)
	bot := c.MustGet(ContextBotKey).(*bots.Bot)

	if !a.requireCapability(c, enterprise.CapThreadSummarization) {
		return
	}

	var data struct {
		AnalysisType string `json:"analysis_type" binding:"required"`
	}
	if bindErr := c.ShouldBindJSON(&data); bindErr != nil {
		c.AbortWithError(http.StatusBadRequest, bindErr)
		return
	}

	switch data.AnalysisType {
	case "summarize_thread":
		// Valid analysis type for thread summarization
	case "action_items":
		// Valid analysis type for finding action items
	case "open_questions":
		// Valid analysis type for finding open questions
	default:
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid analysis type: %s", data.AnalysisType))
		return
	}

	// Get the user to build context
	user, err := a.pluginAPI.User.Get(userID)
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("unable to get user: %w", err))
		return
	}

	// Thread analysis disables tools, so skip MCP/tool initialization entirely.
	llmContext := a.contextBuilder.BuildLLMContextUserRequest(
		bot,
		user,
		channel,
		a.contextBuilder.WithLLMContextNoTools(),
	)

	// Create thread analyzer with conversation service
	botUserID := bot.GetMMBot().UserId
	analyzer := threads.New(bot.LLM(), a.prompts, a.mmClient, a.convService)
	var analyzeResult *threads.AnalyzeResult
	var title string
	switch data.AnalysisType {
	case "summarize_thread":
		title = TitleThreadSummary
		analyzeResult, err = analyzer.Summarize(c.Request.Context(), post.Id, llmContext, botUserID, userID)
	case "action_items":
		title = TitleFindActionItems
		analyzeResult, err = analyzer.FindActionItems(c.Request.Context(), post.Id, llmContext, botUserID, userID)
	case "open_questions":
		title = TitleFindOpenQuestions
		analyzeResult, err = analyzer.FindOpenQuestions(c.Request.Context(), post.Id, llmContext, botUserID, userID)
	}
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("failed to analyze thread: %w", err))
		return
	}

	// Create analysis post with conversation ID
	analysisPost := makeAnalysisPost(post.Id, data.AnalysisType, analyzeResult.ConversationID)
	if err := a.streamingService.StreamToNewDM(telemetry.DetachContext(c.Request.Context()), botUserID, analyzeResult.Stream, user.Id, analysisPost, post.Id); err != nil {
		c.AbortWithError(http.StatusInternalServerError, err)
		return
	}

	// Update conversation's RootPostID to the analysis DM post (now that it's been created)
	if a.convService != nil {
		if updateErr := a.convService.UpdateConversationRootPostID(analyzeResult.ConversationID, analysisPost.Id); updateErr != nil {
			// Log the error but don't fail the request -- the analysis was already streamed
			a.mmClient.LogError("Failed to update conversation root post ID", "error", updateErr.Error())
		}
		// Set title directly (no LLM call needed for fixed analysis titles)
		if titleErr := a.convService.UpdateConversationTitle(analyzeResult.ConversationID, title); titleErr != nil {
			a.mmClient.LogError("Failed to set conversation title", "error", titleErr.Error())
		}
	}

	c.JSON(http.StatusOK, map[string]string{
		"postid":    analysisPost.Id,
		"channelid": analysisPost.ChannelId,
	})
}

func (a *API) handleTranscribeFile(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	post := c.MustGet(ContextPostKey).(*model.Post)
	channel := c.MustGet(ContextChannelKey).(*model.Channel)
	fileID := c.Param("fileid")
	bot := c.MustGet(ContextBotKey).(*bots.Bot)

	if err := a.enforceEmptyBody(c); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	result, err := a.meetingsService.HandleTranscribeFile(userID, bot, post, channel, fileID, auth.SessionIDFromContext(c.Request.Context()))
	if err != nil {
		if _, ok := errors.AsType[*enterprise.LicenseError](err); ok {
			abortNotLicensed(c, err)
			return
		}
		if errors.Is(err, mmapi.ErrFileActionForbidden) {
			c.AbortWithError(http.StatusForbidden, err)
			return
		}
		c.AbortWithError(http.StatusInternalServerError, err)
		return
	}

	c.Render(http.StatusOK, render.JSON{Data: result})
}

func (a *API) handleSummarizeTranscription(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	post := c.MustGet(ContextPostKey).(*model.Post)
	channel := c.MustGet(ContextChannelKey).(*model.Channel)
	bot := c.MustGet(ContextBotKey).(*bots.Bot)

	if err := a.enforceEmptyBody(c); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	result, err := a.meetingsService.HandleSummarizeTranscription(userID, bot, post, channel, auth.SessionIDFromContext(c.Request.Context()))
	if err != nil {
		if _, ok := errors.AsType[*enterprise.LicenseError](err); ok {
			abortNotLicensed(c, err)
			return
		}
		if errors.Is(err, meetings.ErrNotMeetingBotPost) {
			c.AbortWithError(http.StatusBadRequest, err)
			return
		}
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("unable to summarize transcription: %w", err))
		return
	}

	c.Render(http.StatusOK, render.JSON{Data: result})
}

func (a *API) handleStop(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	post := c.MustGet(ContextPostKey).(*model.Post)

	if err := a.enforceEmptyBody(c); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	// Check ownership via conversation entity
	if !a.isConversationOwner(post, userID) {
		c.AbortWithError(http.StatusForbidden, errors.New("only the original poster can stop the stream"))
		return
	}

	a.streamingService.StopStreaming(post.Id)

	// In HA without sticky sessions the /stop request can land on a node
	// that does not hold the cancel function for this post; broadcast a
	// reliable cluster event so peer nodes cancel locally too. The local
	// stop above remains a no-op on those nodes, and the broadcast is a
	// no-op on the node that already canceled — both calls are idempotent.
	if a.streamStopNotifier != nil {
		if err := a.streamStopNotifier.PublishStreamStop(post.Id); err != nil {
			a.pluginAPI.Log.Error("Failed to publish stream stop cluster event", "post_id", post.Id, "error", err.Error())
		}
	}

	c.Status(http.StatusOK)
}

func (a *API) handleRegenerate(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	post := c.MustGet(ContextPostKey).(*model.Post)
	channel := c.MustGet(ContextChannelKey).(*model.Channel)

	if err := a.enforceEmptyBody(c); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	if err := a.conversationsService.HandleRegenerate(c.Request.Context(), userID, post, channel); err != nil {
		abortWithServiceError(c, err, regenerateHTTPStatus)
		return
	}

	c.Status(http.StatusOK)
}

// regenerateHTTPStatus maps errors from HandleRegenerate to HTTP statuses.
func regenerateHTTPStatus(err error) int {
	switch {
	case errors.Is(err, conversations.ErrNotRegenerable):
		return http.StatusBadRequest
	case errors.Is(err, conversation.ErrRootPostDeleted),
		errors.Is(err, conversation.ErrInitiatingPostDeleted):
		return http.StatusNotFound
	case errors.Is(err, streaming.ErrAlreadyStreamingToPost),
		errors.Is(err, conversation.ErrConversationArchived):
		return http.StatusConflict
	case errors.Is(err, conversations.ErrNotRequester),
		errors.Is(err, mmapi.ErrFileActionForbidden),
		errors.Is(err, bots.ErrUsageRestriction),
		errors.Is(err, conversations.ErrAnalysisSourceUnavailable):
		return http.StatusForbidden
	default:
		return http.StatusInternalServerError
	}
}

func (a *API) handleToolCall(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	post := c.MustGet(ContextPostKey).(*model.Post)
	channel := c.MustGet(ContextChannelKey).(*model.Channel)
	rec := auditRec(c)

	var data struct {
		AcceptedToolIDs []string `json:"accepted_tool_ids" binding:"required"`

		// ToolAnswers carries the user's answers for accepted
		// user-interaction tool calls, keyed by tool_use block ID.
		ToolAnswers map[string]mmtools.UserInteractionAnswer `json:"tool_answers"`
	}

	if err := c.ShouldBindJSON(&data); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	// Opaque block IDs only — never the tool answers carried alongside them.
	audit.AddParam(rec, "accepted_tool_ids", audit.TruncateIDs(data.AcceptedToolIDs))

	if err := a.conversationsService.HandleToolCall(c.Request.Context(), userID, post, channel, data.AcceptedToolIDs, data.ToolAnswers); err != nil {
		abortWithServiceError(c, err, toolApprovalHTTPStatus)
		return
	}

	c.Status(http.StatusOK)
}

// toolApprovalHTTPStatus maps errors from HandleToolCall/HandleToolResult to
// HTTP statuses. Stale-click and missing-conversation cases are client-side
// issues (400); requester-mismatch, lost agent or source access, disabled
// tool calling, and unlicensed remote MCP use are permission denials (403);
// everything else falls through to 500.
func toolApprovalHTTPStatus(err error) int {
	switch {
	case errors.Is(err, conversations.ErrStaleToolClick),
		errors.Is(err, conversations.ErrPostMissingConversationID),
		errors.Is(err, conversations.ErrInvalidToolAnswer):
		return http.StatusBadRequest
	case errors.Is(err, conversation.ErrRootPostDeleted):
		return http.StatusNotFound
	case errors.Is(err, streaming.ErrAlreadyStreamingToPost),
		errors.Is(err, conversation.ErrConversationArchived):
		return http.StatusConflict
	case errors.Is(err, conversations.ErrNotRequester),
		errors.Is(err, conversations.ErrRemoteMCPNotLicensed),
		errors.Is(err, conversations.ErrToolCallingDisabled),
		errors.Is(err, conversations.ErrAnalysisSourceUnavailable),
		errors.Is(err, bots.ErrUsageRestriction):
		return http.StatusForbidden
	case errors.Is(err, conversations.ErrToolRunInterrupted):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func (a *API) handleToolResult(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	post := c.MustGet(ContextPostKey).(*model.Post)
	channel := c.MustGet(ContextChannelKey).(*model.Channel)
	rec := auditRec(c)

	var data struct {
		AcceptedToolIDs []string `json:"accepted_tool_ids" binding:"required"`
	}

	if err := c.ShouldBindJSON(&data); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	audit.AddParam(rec, "accepted_tool_ids", audit.TruncateIDs(data.AcceptedToolIDs))

	if err := a.conversationsService.HandleToolResult(c.Request.Context(), userID, post, channel, data.AcceptedToolIDs); err != nil {
		abortWithServiceError(c, err, toolApprovalHTTPStatus)
		return
	}

	c.Status(http.StatusOK)
}

var idempotencyKeyPattern = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

// handleUIAction submits a form, or clicks a button, in the generative UI of
// an agent reply. The submission is posted in the thread as the requester and
// answered like a typed message.
func (a *API) handleUIAction(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	post := c.MustGet(ContextPostKey).(*model.Post)
	channel := c.MustGet(ContextChannelKey).(*model.Channel)
	rec := auditRec(c)

	var data struct {
		genui.Submission
		IdempotencyKey string `json:"idempotency_key"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, genui.MaxRequestBytes)
	if err := json.NewDecoder(c.Request.Body).Decode(&data); err != nil {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("invalid request body: %w", err))
		return
	}

	// Identifiers only: never the label or the submitted values.
	audit.AddParam(rec, "block", data.Block)
	audit.AddParam(rec, "form", audit.TruncateID(data.Form))

	if !idempotencyKeyPattern.MatchString(data.IdempotencyKey) {
		c.AbortWithError(http.StatusBadRequest, errors.New("idempotency_key must be 8 to 64 letters, digits, or dashes"))
		return
	}

	detachedCtx := auth.WithSessionID(
		telemetry.DetachContext(c.Request.Context()),
		auth.SessionIDFromContext(c.Request.Context()),
	)
	result, err := a.conversationsService.HandleUIAction(detachedCtx, userID, post, channel, conversations.UIActionRequest{
		Submission:     data.Submission,
		IdempotencyKey: data.IdempotencyKey,
	})
	if err != nil {
		abortWithServiceError(c, err, uiActionHTTPStatus)
		return
	}
	if result.PostID != "" {
		audit.AddParam(rec, "submission_post_id", result.PostID)
	}

	c.JSON(http.StatusOK, map[string]string{"post_id": result.PostID})
}

// uiActionHTTPStatus maps errors from HandleUIAction to HTTP statuses: a
// malformed submission is 400, a form that is no longer active is 409, and a
// requester mismatch, lost agent, source, or posting access, or disabled feature is 403.
func uiActionHTTPStatus(err error) int {
	switch {
	case errors.Is(err, genui.ErrInvalidSubmission),
		errors.Is(err, conversations.ErrPostMissingConversationID):
		return http.StatusBadRequest
	case errors.Is(err, conversation.ErrRootPostDeleted):
		return http.StatusNotFound
	case errors.Is(err, conversations.ErrStaleUIAction),
		errors.Is(err, conversations.ErrUIActionInProgress),
		errors.Is(err, conversation.ErrConversationArchived):
		return http.StatusConflict
	case errors.Is(err, conversations.ErrNotRequester),
		errors.Is(err, conversations.ErrGenerativeUIDisabled),
		errors.Is(err, conversations.ErrCannotPostInChannel),
		errors.Is(err, conversations.ErrAnalysisSourceUnavailable),
		errors.Is(err, mmapi.ErrFileActionForbidden),
		errors.Is(err, bots.ErrUsageRestriction):
		return http.StatusForbidden
	default:
		return http.StatusInternalServerError
	}
}

func (a *API) handleWaitCheckNow(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	post := c.MustGet(ContextPostKey).(*model.Post)

	if err := a.enforceEmptyBody(c); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	if err := a.conversationsService.HandleWaitCheckNow(userID, post); err != nil {
		c.AbortWithError(waitControlHTTPStatus(err), err)
		return
	}

	c.Status(http.StatusOK)
}

func (a *API) handleWaitCancel(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	post := c.MustGet(ContextPostKey).(*model.Post)

	if err := a.enforceEmptyBody(c); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	if err := a.conversationsService.HandleWaitCancel(userID, post); err != nil {
		c.AbortWithError(waitControlHTTPStatus(err), err)
		return
	}

	c.Status(http.StatusOK)
}

// waitControlHTTPStatus maps errors from the wait-control routes to HTTP
// statuses: a non-requester is forbidden (403); a wait that is no longer
// pending is a stale client view (409); everything else is a server fault.
func waitControlHTTPStatus(err error) int {
	switch {
	case errors.Is(err, conversations.ErrNotWaitOwner):
		return http.StatusForbidden
	case errors.Is(err, conversations.ErrNoPendingWait):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

// isConversationOwner checks whether the given user is the owner of the
// conversation associated with the post (via the conversation_id prop). An
// archived conversation keeps its posts and its owner; a conversation whose
// root post was deleted has no owner here, and a failed lookup denies.
// Posts without a conversation have no owner.
func (a *API) isConversationOwner(post *model.Post, userID string) bool {
	convID, ok := post.GetProp(streaming.ConversationIDProp).(string)
	if !ok || convID == "" {
		return false
	}

	// Try the full conversation service first, then fall back to the store interface.
	var conv *store.Conversation
	var err error
	switch {
	case a.convService != nil:
		conv, err = a.convService.GetConversationIncludingArchived(convID)
	case a.conversationStore != nil:
		conv, err = a.conversationStore.GetConversationIncludingArchived(convID)
	default:
		return false
	}
	if err != nil || a.checkRootPost(conv) != nil {
		return false
	}
	return conv.UserID == userID
}

func (a *API) handlePostbackSummary(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	post := c.MustGet(ContextPostKey).(*model.Post)

	// Meeting transcription summaries are available at Enterprise and above.
	if !a.requireCapability(c, enterprise.CapMeetings) {
		return
	}

	if err := a.enforceEmptyBody(c); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	result, err := a.meetingsService.HandlePostbackSummary(userID, post)
	if err != nil {
		if _, ok := errors.AsType[*enterprise.LicenseError](err); ok {
			abortNotLicensed(c, err)
			return
		}
		if errors.Is(err, meetings.ErrNoTranscriptionPostReference) {
			c.AbortWithError(http.StatusBadRequest, err)
		} else {
			c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("unable to post back summary: %w", err))
		}
		return
	}

	c.Render(http.StatusOK, render.JSON{Data: result})
}

// handleLoopInAgent runs the target reply through the channel mention path
// without persisting a synthetic @mention post.
func (a *API) handleLoopInAgent(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	post := c.MustGet(ContextPostKey).(*model.Post)
	channel := c.MustGet(ContextChannelKey).(*model.Channel)
	bot := c.MustGet(ContextBotKey).(*bots.Bot)

	if err := a.enforceEmptyBody(c); err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}

	detachedCtx := auth.WithSessionID(
		telemetry.DetachContext(c.Request.Context()),
		auth.SessionIDFromContext(c.Request.Context()),
	)
	if err := a.conversationsService.HandleLoopInAgent(detachedCtx, userID, bot, post, channel); err != nil {
		abortWithServiceError(c, err, loopInAgentHTTPStatus)
		return
	}

	c.Status(http.StatusOK)
}

func loopInAgentHTTPStatus(err error) int {
	switch {
	case errors.Is(err, conversations.ErrLoopInNotPostOwner),
		errors.Is(err, conversations.ErrLoopInWrongAgent):
		return http.StatusForbidden
	case errors.Is(err, conversations.ErrLoopInNotThreadReply),
		errors.Is(err, conversations.ErrLoopInUnsupportedChannel),
		errors.Is(err, conversations.ErrLoopInAlreadyMentioned),
		errors.Is(err, conversations.ErrLoopInNoAgentContext):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

// makeAnalysisPost creates a post for thread analysis results
func makeAnalysisPost(postIDToAnalyze string, analysisType string, conversationID string) *model.Post {
	post := &model.Post{}
	post.AddProp(conversations.ThreadIDProp, postIDToAnalyze)
	post.AddProp(conversations.AnalysisTypeProp, analysisType)
	if conversationID != "" {
		post.AddProp(streaming.ConversationIDProp, conversationID)
	}

	return post
}

// makeChannelAnalysisPost creates a post for channel analysis results.
func makeChannelAnalysisPost(channelID string, analysisType string, conversationID string) *model.Post {
	post := &model.Post{}
	post.AddProp(conversations.AnalyzedChannelIDProp, channelID)
	post.AddProp(conversations.AnalysisTypeProp, analysisType)
	if conversationID != "" {
		post.AddProp(streaming.ConversationIDProp, conversationID)
	}

	return post
}
