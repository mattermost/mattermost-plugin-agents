// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversation

import (
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
)

// Approval-stage string values mirror the webapp ToolApprovalStage. A post-anchor
// assistant turn carries one of these so the UI can render the correct controls
// without re-deriving state on the client.
const (
	// ApprovalStageCall means one or more tool_use blocks on this post are
	// still pending an Accept/Reject decision.
	ApprovalStageCall = "call"
	// ApprovalStageResult means every tool was executed and at least one
	// tool_result still needs a Share/Keep-private decision.
	ApprovalStageResult = "result"
	// ApprovalStageDone means no user decision remains: every executed tool's
	// result has decided_at set (or the post had no tool_use blocks at all).
	ApprovalStageDone = "done"
)

type postApprovalInfo struct {
	stage          string
	anchorIdx      int
	pendingToolIDs []string
	pendingTools   []string
	undecidedTools []string
}

// approvalSnapshot decodes a conversation's turns once and indexes tool_result
// decisions so inspecting multiple posts during request building is O(N) total.
type approvalSnapshot struct {
	turns           []store.Turn
	blocksByTurn    [][]ContentBlock
	resultSeen      map[string]bool
	resultUndecided map[string]bool
}

func newApprovalSnapshot(turns []store.Turn) *approvalSnapshot {
	snap := &approvalSnapshot{
		turns:           turns,
		blocksByTurn:    make([][]ContentBlock, len(turns)),
		resultSeen:      make(map[string]bool),
		resultUndecided: make(map[string]bool),
	}
	for i, t := range turns {
		blocks, err := UnmarshalBlocks(t.Content)
		if err != nil {
			continue
		}
		snap.blocksByTurn[i] = blocks
		for _, b := range blocks {
			if b.Type != BlockTypeToolResult || b.ToolUseID == "" {
				continue
			}
			snap.resultSeen[b.ToolUseID] = true
			if b.DecidedAt == nil {
				snap.resultUndecided[b.ToolUseID] = true
			}
		}
	}
	return snap
}

// ComputePostApprovalState inspects the conversation turns and returns the
// approval stage for the assistant post identified by postID.
//
// A turn belongs to a post's "response" when it sits between the post's anchor
// turn (the assistant turn with matching post_id) and either the preceding
// user turn or another post's anchor. We walk backwards from the anchor to
// collect tool-round turns (no post_id) that belong to this response, then
// match their tool_use blocks against tool_result blocks anywhere in the
// conversation.
func ComputePostApprovalState(turns []store.Turn, postID string) string {
	return newApprovalSnapshot(turns).inspectPost(postID).stage
}

func (s *approvalSnapshot) inspectPost(postID string) postApprovalInfo {
	anchorIdx := -1
	for i, t := range s.turns {
		if t.Role == "assistant" && t.PostID != nil && *t.PostID == postID {
			anchorIdx = i
		}
	}
	if anchorIdx == -1 {
		return postApprovalInfo{stage: ApprovalStageDone, anchorIdx: -1}
	}
	return s.inspectAnchor(postID, anchorIdx)
}

func (s *approvalSnapshot) inspectAnchor(postID string, anchorIdx int) postApprovalInfo {
	startIdx := anchorIdx
	for i := anchorIdx - 1; i >= 0; i-- {
		t := s.turns[i]
		if t.Role == "user" {
			break
		}
		if t.PostID != nil && *t.PostID != postID {
			break
		}
		startIdx = i
	}

	pendingToolUse := false
	var pendingToolIDs []string
	var pendingTools []string
	seenPendingTools := make(map[string]bool)
	executedToolNames := make(map[string]string)
	var executedOrder []string

	for i := startIdx; i <= anchorIdx; i++ {
		t := s.turns[i]
		// An anchor that never completed (interrupted mid-stream) holds a
		// heartbeat snapshot, not a settled batch; its tool calls can't be
		// decided, matching the tool approval handler.
		undecidable := i == anchorIdx && t.Status != "" && t.Status != store.TurnStatusComplete
		for _, b := range s.blocksByTurn[i] {
			if b.Type != BlockTypeToolUse || b.ID == "" {
				continue
			}
			switch b.Status {
			case StatusPending, StatusAccepted:
				if !undecidable {
					pendingToolUse = true
					if b.Status == StatusPending {
						pendingToolIDs = append(pendingToolIDs, b.ID)
					}
					if b.Name != "" && !seenPendingTools[b.Name] {
						seenPendingTools[b.Name] = true
						pendingTools = append(pendingTools, b.Name)
					}
				}
			case StatusSuccess, StatusError, StatusAutoApproved:
				if _, seen := executedToolNames[b.ID]; !seen {
					executedOrder = append(executedOrder, b.ID)
				}
				executedToolNames[b.ID] = b.Name
			}
		}
	}

	if pendingToolUse {
		return postApprovalInfo{
			stage:          ApprovalStageCall,
			anchorIdx:      anchorIdx,
			pendingToolIDs: pendingToolIDs,
			pendingTools:   pendingTools,
		}
	}
	if len(executedToolNames) == 0 {
		return postApprovalInfo{stage: ApprovalStageDone, anchorIdx: anchorIdx}
	}

	sawMatchingResult := false
	var undecidedTools []string
	seenUndecidedTools := make(map[string]bool)
	for _, id := range executedOrder {
		if !s.resultSeen[id] {
			continue
		}
		sawMatchingResult = true
		if !s.resultUndecided[id] {
			continue
		}
		name := executedToolNames[id]
		if name != "" && !seenUndecidedTools[name] {
			seenUndecidedTools[name] = true
			undecidedTools = append(undecidedTools, name)
		}
	}

	if !sawMatchingResult || len(undecidedTools) == 0 {
		// Check whether any executed tool had an undecided nameless result.
		if sawMatchingResult {
			for _, id := range executedOrder {
				if s.resultUndecided[id] {
					return postApprovalInfo{
						stage:          ApprovalStageResult,
						anchorIdx:      anchorIdx,
						undecidedTools: undecidedTools,
					}
				}
			}
		}
		return postApprovalInfo{stage: ApprovalStageDone, anchorIdx: anchorIdx}
	}
	return postApprovalInfo{
		stage:          ApprovalStageResult,
		anchorIdx:      anchorIdx,
		undecidedTools: undecidedTools,
	}
}
