// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"slices"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmtools"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
)

const maxResponseAttachments = llm.MaxPostAttachments

func (c *Conversations) attachSandboxOutputFiles(ctx context.Context, bot *bots.Bot, llmCtx *llm.Context) {
	if llmCtx == nil || !bot.CanAttachSandboxFiles() {
		return
	}
	downloader := bot.ProviderServices().FileDownloader
	mmtools.AttachSandboxOutputFiles(ctx, c.mmClient, downloader, llmCtx)
}

func (c *Conversations) collectAttachableFileIDs(post *model.Post, extraFileIDs []string, llmContext *llm.Context) []string {
	seen := make(map[string]bool, len(post.FileIds))
	for _, id := range post.FileIds {
		seen[id] = true
	}
	var candidates []string
	appendID := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		candidates = append(candidates, id)
	}
	if llmContext != nil {
		for _, f := range mmtools.ConsumeCreatedFiles(llmContext) {
			appendID(f.ID)
		}
	}
	for _, id := range extraFileIDs {
		appendID(id)
	}
	if room := max(maxResponseAttachments-len(post.FileIds), 0); len(candidates) > room {
		if c.mmClient != nil {
			c.mmClient.LogWarn("Truncating created files beyond the response attachment cap",
				"post_id", post.Id, "dropped", len(candidates)-room, "cap", maxResponseAttachments)
		}
		candidates = candidates[:room]
	}
	return candidates
}

// collectCreatedFileIDsFromTurns returns file IDs from successful CreateFile
// tool results persisted in the turns of the agent run that produced postID.
// Used on cross-request resumes where the in-memory registry is gone.
func (c *Conversations) collectCreatedFileIDsFromTurns(convID, postID string) []string {
	if c.convService == nil {
		return nil
	}
	turns, err := c.convService.GetTurns(convID)
	if err != nil {
		if c.mmClient != nil {
			c.mmClient.LogError("Failed to get turns for created-file recovery", "error", err, "conversation_id", convID)
		}
		return nil
	}
	return createdFileIDsFromTurnWindow(turns, postID)
}

// runTurnWindow returns the turns of the agent run that produced postID: the
// turns after the user turn that started it, up to the next user turn, plus
// any later turn its run wrote (RunPostID), such as a follow-up written after
// a later question arrived. Turns another run wrote are left out, so a later
// reply's tool results never count as this run's. Unlike
// conversation.Service.GetInitiatingUserTurn it stops at synthetic wake
// turns, so a wake post's window does not reach into the run it resumed. When
// no assistant turn matches postID it returns the turns after the last user
// turn, which at worst over-collects within the newest run.
func runTurnWindow(turns []store.Turn, postID string) []store.Turn {
	anchor := slices.IndexFunc(turns, func(turn store.Turn) bool {
		return turn.Role == "assistant" && turn.PostID != nil && *turn.PostID == postID
	})
	if anchor < 0 {
		for i, turn := range slices.Backward(turns) {
			if turn.Role == "user" {
				return turns[i+1:]
			}
		}
		return turns
	}

	start := 0
	for i := anchor - 1; i >= 0; i-- {
		if turns[i].Role == "user" {
			start = i + 1
			break
		}
	}
	var window []store.Turn
	beforeNextQuestion := true
	for _, turn := range turns[start:] {
		if turn.Role == "user" {
			beforeNextQuestion = false
			continue
		}
		if turn.RunPostID != nil {
			if *turn.RunPostID == postID {
				window = append(window, turn)
			}
			continue
		}
		// A turn with no recorded run belongs to the run whose question it
		// follows, unless it anchors another post.
		if beforeNextQuestion && (turn.PostID == nil || *turn.PostID == postID) {
			window = append(window, turn)
		}
	}
	return window
}

// createdFileIDsFromTurnWindow scans the turns of the agent run that produced
// postID (see runTurnWindow) for built-in CreateFile tool_use blocks and
// their successful results, returning the parsed file IDs in order of
// appearance.
func createdFileIDsFromTurnWindow(turns []store.Turn, postID string) []string {
	createFileUses := make(map[string]bool)
	seen := make(map[string]bool)
	var ids []string
	for _, turn := range runTurnWindow(turns, postID) {
		if turn.Role != "assistant" && turn.Role != "tool_result" {
			continue
		}
		blocks, err := conversation.UnmarshalBlocks(turn.Content)
		if err != nil {
			continue
		}
		for _, b := range blocks {
			switch b.Type {
			case conversation.BlockTypeToolUse:
				// Empty ServerOrigin excludes MCP tools that share the name.
				if turn.Role == "assistant" && b.Name == mmtools.CreateFileToolName && b.ServerOrigin == "" && b.ID != "" {
					createFileUses[b.ID] = true
				}
			case conversation.BlockTypeToolResult:
				if !createFileUses[b.ToolUseID] {
					continue
				}
				if b.Status != conversation.StatusSuccess && b.Status != conversation.StatusAutoApproved {
					continue
				}
				if result, ok := mmtools.ParseCreateFileResult(b.Content); ok && !seen[result.FileID] {
					seen[result.FileID] = true
					ids = append(ids, result.FileID)
				}
			}
		}
	}
	return ids
}

// webSearchResultsFromTurns returns the sources listed by the built-in
// WebSearch tool results saved in the turns of the agent run that produced
// postID (see runTurnWindow), in order. Unless unshared is set, only results
// the requester shared count: the model was not shown the others.
func webSearchResultsFromTurns(turns []store.Turn, postID string, unshared bool) []mmtools.WebSearchResult {
	searches := make(map[string]bool)
	var results []mmtools.WebSearchResult
	for _, turn := range runTurnWindow(turns, postID) {
		if turn.Role != "assistant" && turn.Role != "tool_result" {
			continue
		}
		blocks, err := conversation.UnmarshalBlocks(turn.Content)
		if err != nil {
			continue
		}
		for _, b := range blocks {
			switch b.Type {
			case conversation.BlockTypeToolUse:
				// Empty ServerOrigin excludes MCP tools that share the name.
				if turn.Role == "assistant" && b.Name == mmtools.WebSearchToolName && b.ServerOrigin == "" && b.ID != "" {
					searches[b.ID] = true
				}
			case conversation.BlockTypeToolResult:
				if !searches[b.ToolUseID] || (!unshared && (b.Shared == nil || !*b.Shared)) {
					continue
				}
				results = append(results, mmtools.ParseWebSearchSources(b.Content)...)
			}
		}
	}
	return results
}
