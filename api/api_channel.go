// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/render"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/channels"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/prompts"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost/server/public/model"
)

const (
	TitleSummarizeUnreads = "Summarize Unreads"
	TitleSummarizeChannel = "Summarize Channel"
)

// channelReadAuthorizationRequired resolves the :channelid parameter, stores
// the channel in the request context, and requires that the user can read the
// channel's content (mmapi.CanReadChannelContent). It
// has no bot dependency, so routes using only this middleware keep working
// when no agents are configured or when the default agent is restricted.
func (a *API) channelReadAuthorizationRequired(c *gin.Context) {
	channelID := c.Param("channelid")
	userID := c.GetHeader("Mattermost-User-Id")

	channel, err := a.pluginAPI.Channel.Get(channelID)
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, err)
		return
	}
	c.Set(ContextChannelKey, channel)

	if !mmapi.CanReadChannelContent(mmapi.NewClient(a.pluginAPI), userID, channel) {
		c.AbortWithError(http.StatusForbidden, errors.New("user doesn't have permission to read channel"))
		return
	}
}

func (a *API) channelAuthorizationRequired(c *gin.Context) {
	a.channelReadAuthorizationRequired(c)
	if c.IsAborted() {
		return
	}

	userID := c.GetHeader("Mattermost-User-Id")
	channel := c.MustGet(ContextChannelKey).(*model.Channel)
	bot := c.MustGet(ContextBotKey).(*bots.Bot)
	if err := a.bots.CheckUsageRestrictions(c.Request.Context(), userID, bot, channel); err != nil {
		c.AbortWithError(http.StatusForbidden, err)
		return
	}
}

func (a *API) handleChannelAnalysis(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	channel := c.MustGet(ContextChannelKey).(*model.Channel)
	bot := c.MustGet(ContextBotKey).(*bots.Bot)
	toolBot := channels.ToolBot(bot)

	var data struct {
		AnalysisType string `json:"analysis_type" binding:"required"`
		Since        string `json:"since"`
		Until        string `json:"until"`
		Days         int    `json:"days"`
		Prompt       string `json:"prompt"`
		TeamID       string `json:"team_id"`
	}
	if bindErr := c.ShouldBindJSON(&data); bindErr != nil {
		c.AbortWithError(http.StatusBadRequest, bindErr)
		return
	}

	const maxAnalysisDays = 14
	if data.Days < 0 || data.Days > maxAnalysisDays {
		c.AbortWithError(http.StatusBadRequest, fmt.Errorf("days must be between 0 and %d", maxAnalysisDays))
		return
	}

	// Get the user to build context
	user, err := a.pluginAPI.User.Get(userID)
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("unable to get user: %w", err))
		return
	}

	opts := []llm.ContextOption{
		a.contextBuilder.WithLLMContextPreloadedMCPTools(channels.RequiredMCPTools),
		a.contextBuilder.WithLLMContextTools(c.Request.Context(), toolBot),
	}

	// If the channel is a DM/GM and we have a team ID from the client, use it for
	// context, but only when the requesting user is a member of that team.
	if (channel.Type == model.ChannelTypeDirect || channel.Type == model.ChannelTypeGroup) && data.TeamID != "" {
		isMember, memberErr := bots.TeamMemberActive(a.pluginAPI, data.TeamID, userID)
		if memberErr != nil {
			a.pluginAPI.Log.Warn("Unable to confirm team membership for channel analysis context",
				"userID", userID,
				"teamID", data.TeamID,
				"error", memberErr.Error())
		}
		if isMember {
			team, teamErr := a.pluginAPI.Team.Get(data.TeamID)
			if teamErr == nil && team != nil {
				opts = append(opts, func(c *llm.Context) {
					c.Team = team
				})
			}
		}
	}

	// Build LLM context with default tools enabled
	llmContext := a.contextBuilder.BuildLLMContextUserRequest(
		bot,
		user,
		channel,
		opts...,
	)

	// Validate that required tools are available for channel analysis.
	availableTools, missingTools := channelAnalysisToolAvailability(llmContext.Tools)
	if len(missingTools) > 0 {
		a.pluginAPI.Log.Error("Channel analysis failed: required embedded MCP tools not available",
			"userID", userID,
			"channelID", channel.Id,
			"dynamicToolLoading", llmContext.ToolCatalog.MCPDynamicToolLoading,
			"missingTools", missingTools,
			"availableTools", availableTools)
		c.AbortWithError(http.StatusInternalServerError, fmt.Errorf("channel analysis requires embedded MCP tool(s) %v which are not available (dynamic loading: %t, found %d tools: %v) - ensure embedded MCP server is enabled, authorized, and working", missingTools, llmContext.ToolCatalog.MCPDynamicToolLoading, len(availableTools), availableTools))
		return
	}

	// Create channels analyzer with conversation service
	analyzer := channels.New(conversations.LicensedModel(bot.LLM(), a.licenseChecker), bot.GetConfig().EffectiveMaxToolTurns(), a.prompts, a.mmClient, a.convService)

	// Prepare analysis data for the prompt
	analysisData := map[string]any{
		"AnalysisType": data.AnalysisType,
		"Since":        data.Since,
		"Until":        data.Until,
		"Days":         data.Days,
		"Prompt":       data.Prompt,
	}

	analysisPost, err := a.conversationsService.StartOperation(c.Request.Context(), conversations.Operation{
		Bot:          bot,
		User:         user,
		Post:         makeChannelAnalysisPost(channel.Id, data.AnalysisType),
		RootedAtPost: true,
		Title:        TitleSummarizeChannel,
		Start: func(ctx context.Context) (*conversations.StartedOperation, error) {
			result, analyzeErr := analyzer.AnalyzeChannel(ctx, llmContext, channel.Id, userID, bot.GetMMBot().UserId, analysisData)
			if analyzeErr != nil {
				return nil, fmt.Errorf("failed to analyze channel: %w", analyzeErr)
			}
			return &conversations.StartedOperation{ConversationID: result.ConversationID, Stream: result.Stream, Done: result.Done}, nil
		},
	})
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, err)
		return
	}

	c.JSON(http.StatusOK, map[string]string{
		"postid":    analysisPost.Id,
		"channelid": analysisPost.ChannelId,
	})
}

func channelAnalysisToolAvailability(store *llm.ToolStore) ([]string, []string) {
	var available []string
	if store != nil {
		for _, tool := range store.GetTools() {
			available = append(available, tool.Name)
		}
	}

	var missing []string
	for _, required := range channels.RequiredMCPTools {
		// Required channel-analysis MCP tools are preloaded into the visible
		// store by WithLLMContextPreloadedMCPTools.
		if _, ok := store.LookupTool(required.ToolName, required.ServerOrigin); !ok {
			missing = append(missing, required.ToolName)
		}
	}

	return available, missing
}

func (a *API) handleInterval(c *gin.Context) {
	userID := c.GetHeader("Mattermost-User-Id")
	channel := c.MustGet(ContextChannelKey).(*model.Channel)
	bot := c.MustGet(ContextBotKey).(*bots.Bot)

	// Parse request data
	data := struct {
		StartTime int64 `json:"start_time"`
		// EndTime must be 0: a summary runs up to the present.
		EndTime      int64  `json:"end_time"`
		PresetPrompt string `json:"preset_prompt"`
		Prompt       string `json:"prompt"`
	}{}
	err := json.NewDecoder(c.Request.Body).Decode(&data)
	if err != nil {
		c.AbortWithError(http.StatusBadRequest, err)
		return
	}
	defer c.Request.Body.Close()

	if data.EndTime != 0 {
		c.AbortWithError(http.StatusBadRequest, errors.New("end_time is not supported: an interval summary runs up to the present"))
		return
	}

	// Get user
	user, err := a.pluginAPI.User.Get(userID)
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, err)
		return
	}

	// Interval summaries disable tools, so skip MCP/tool initialization entirely.
	llmContext := a.contextBuilder.BuildLLMContextUserRequest(
		bot,
		user,
		channel,
		a.contextBuilder.WithLLMContextNoTools(),
	)

	// Map preset prompt to prompt type and title
	promptPreset := ""
	promptTitle := ""
	switch data.PresetPrompt {
	case "summarize_unreads":
		promptPreset = prompts.PromptSummarizeChannelSinceSystem
		promptTitle = TitleSummarizeUnreads
	case "summarize_range":
		promptPreset = prompts.PromptSummarizeChannelRangeSystem
		promptTitle = TitleSummarizeChannel
	case "action_items":
		promptPreset = prompts.PromptFindActionItemsSystem
		promptTitle = TitleFindActionItems
	case "open_questions":
		promptPreset = prompts.PromptFindOpenQuestionsSystem
		promptTitle = TitleFindOpenQuestions
	default:
		c.AbortWithError(http.StatusBadRequest, errors.New("invalid preset prompt"))
		return
	}

	// An interval summary is not regenerated: the unread window it read has
	// moved on.
	post := &model.Post{}
	post.AddProp(streaming.NoRegen, "true")
	post.AddProp(conversations.AnalyzedChannelIDProp, channel.Id)
	analyzer := channels.New(conversations.LicensedModel(bot.LLM(), a.licenseChecker), bot.GetConfig().EffectiveMaxToolTurns(), a.prompts, a.mmClient, a.convService)
	// The conversation is rooted at the summary post so the RHS history list
	// can navigate to it.
	post, err = a.conversationsService.StartOperation(c.Request.Context(), conversations.Operation{
		Bot:          bot,
		User:         user,
		Post:         post,
		RootedAtPost: true,
		Title:        promptTitle,
		Start: func(ctx context.Context) (*conversations.StartedOperation, error) {
			result, intervalErr := analyzer.Interval(ctx, llmContext, channel.Id, userID, bot.GetMMBot().UserId, data.StartTime, promptPreset)
			if intervalErr != nil {
				return nil, intervalErr
			}
			return &conversations.StartedOperation{ConversationID: result.ConversationID, Stream: result.Stream}, nil
		},
	})
	if err != nil {
		c.AbortWithError(http.StatusInternalServerError, err)
		return
	}

	// Return result
	responseData := map[string]string{
		"postid":    post.Id,
		"channelid": post.ChannelId,
	}

	c.Render(http.StatusOK, render.JSON{Data: responseData})
}
