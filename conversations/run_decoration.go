// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmtools"
	"github.com/mattermost/mattermost/server/public/model"
)

// runDecoration is what decorateRunStream adds to a run's stream before it
// ends.
type runDecoration struct {
	// bot may be nil; then only tool-created files attach.
	bot  *bots.Bot
	post *model.Post
	// llmContext is the run's live context: the web search results it holds
	// are cited, and the files it and the provider's sandbox created attach.
	llmContext *llm.Context
	// extraFileIDs are files created earlier in the run, to attach too.
	extraFileIDs []string
	// convID, when set, also cites the web search results saved in the turns
	// of the post's run, so a follow-up, a wake or a regenerate cites
	// searches that ran on another context.
	convID string
	// unshared cites saved results the requester has not shared too: in a DM
	// every tool result is the requester's.
	unshared bool
}

// decorateRunStream is the one decoration stage of a run's stream: before
// its end it emits the citations of the web search results the last round's
// answer cites, then the files the run created. It stops forwarding once ctx
// ends, so a stopped run's consumer never leaves it blocked.
func (c *Conversations) decorateRunStream(ctx context.Context, stream *llm.TextStreamResult, d runDecoration) *llm.TextStreamResult {
	if stream == nil {
		return nil
	}
	output := make(chan llm.TextStreamEvent)
	go func() {
		defer close(output)
		send := func(event llm.TextStreamEvent) bool {
			select {
			case output <- event:
				return true
			case <-ctx.Done():
				return false
			}
		}
		// answer is the current round's text. The streaming layer resets its
		// text when a tool round resolves, so citations are cleaned from the
		// last round's text only.
		var answer strings.Builder
		for {
			var event llm.TextStreamEvent
			select {
			case <-ctx.Done():
				return
			case next, ok := <-stream.Stream:
				if !ok {
					return
				}
				event = next
			}
			switch event.Type {
			case llm.EventTypeText:
				if text, ok := event.Value.(string); ok {
					answer.WriteString(text)
				}
			case llm.EventTypeToolCallBatch:
				if batch, ok := event.Value.(llm.ToolCallBatch); ok && batch.Phase == llm.ToolCallPhaseResolved {
					answer.Reset()
				}
			case llm.EventTypeEnd:
				if citations, ok := c.citeWebSearch(answer.String(), d); ok && !send(citations) {
					return
				}
				c.attachSandboxOutputFiles(ctx, d.bot, d.llmContext)
				if ids := c.collectAttachableFileIDs(d.post, d.extraFileIDs, d.llmContext); len(ids) > 0 &&
					!send(llm.TextStreamEvent{Type: llm.EventTypeFiles, Value: ids}) {
					return
				}
			}
			if !send(event) {
				return
			}
		}
	}()
	return &llm.TextStreamResult{Stream: output}
}

// citeWebSearch returns the citations event for answer when it cites web
// search results the run knows: those saved in the turns of the post's run,
// then those its live context holds. Each request numbers its searches from
// [1], so a live result replaces a saved one with the same index: it is this
// request's, which the answer was just shown, even when saving it failed.
// Citations are best-effort: when the saved turns cannot be read, the answer
// still streams with the live results' citations only.
func (c *Conversations) citeWebSearch(answer string, d runDecoration) (llm.TextStreamEvent, bool) {
	if !mmtools.CitesWebSearch(answer) {
		return llm.TextStreamEvent{}, false
	}
	var results []mmtools.WebSearchResult
	if d.convID != "" && c.convService != nil {
		turns, err := c.convService.GetTurns(d.convID)
		if err != nil {
			c.mmClient.LogError("Failed to get turns for web search citations", "error", err, "conversation_id", d.convID)
		} else {
			results = webSearchResultsFromTurns(turns, d.post.Id, d.unshared)
		}
	}
	results = append(results, mmtools.FlattenWebSearchResults(mmtools.ConsumeWebSearchContexts(d.llmContext))...)
	return mmtools.WebSearchAnnotations(answer, results)
}
