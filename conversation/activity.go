// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversation

import (
	"cmp"
	"errors"
	"slices"
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/format"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
)

// ConversationIDProp and RespondingToProp are the Mattermost post prop keys
// linking a bot post to its conversation and initiating post. Re-exported by
// streaming so both packages share one definition without an import cycle.
const (
	ConversationIDProp = "conversation_id"
	RespondingToProp   = "responding_to"
)

type activityEntry struct {
	item     format.ThreadActivityItem
	sortTime int64
}

// awaitingDecisionToolUseIDs returns the set of pending tool_use IDs belonging
// to live non-streaming assistant posts whose approval stage is still
// ApprovalStageCall.
func awaitingDecisionToolUseIDs(snap *approvalSnapshot, anchored *AnchoredPosts) map[string]bool {
	anchorIdxByPost := make(map[string]int)
	for i, t := range snap.turns {
		if t.Role == "assistant" && t.PostID != nil && *t.PostID != "" {
			anchorIdxByPost[*t.PostID] = i
		}
	}

	var awaiting map[string]bool
	for postID, anchorIdx := range anchorIdxByPost {
		if isStreamingTurn(snap.turns[anchorIdx]) {
			continue
		}
		if anchored != nil {
			if a, known := anchored.Get(postID); known && !a.Live {
				continue
			}
		}
		info := snap.inspectAnchor(postID, anchorIdx)
		if info.stage != ApprovalStageCall {
			continue
		}
		for _, id := range info.pendingToolIDs {
			if awaiting == nil {
				awaiting = make(map[string]bool)
			}
			awaiting[id] = true
		}
	}
	return awaiting
}

// collectOwnActivity inspects a conversation's turns (before streaming turns
// are dropped) and returns an activity entry for each in-progress reply not in
// excludePostIDs.
func collectOwnActivity(
	conv *store.Conversation,
	snap *approvalSnapshot,
	anchored *AnchoredPosts,
	threadPostsByID map[string]*model.Post,
	excludePostIDs map[string]bool,
	agentUsername string,
	resolveUsername func(string) string,
) []activityEntry {
	turns := snap.turns
	type anchorRef struct {
		postID string
		idx    int
	}
	anchorIdxByPost := make(map[string]int)
	var unanchoredStreaming []int
	for i, t := range turns {
		if t.Role != "assistant" {
			continue
		}
		if t.PostID != nil && *t.PostID != "" {
			anchorIdxByPost[*t.PostID] = i
		} else if isStreamingTurn(t) {
			unanchoredStreaming = append(unanchoredStreaming, i)
		}
	}

	anchors := make([]anchorRef, 0, len(anchorIdxByPost)+len(unanchoredStreaming))
	for postID, idx := range anchorIdxByPost {
		anchors = append(anchors, anchorRef{postID: postID, idx: idx})
	}
	for _, idx := range unanchoredStreaming {
		anchors = append(anchors, anchorRef{idx: idx})
	}
	slices.SortFunc(anchors, func(a, b anchorRef) int {
		return cmp.Compare(a.idx, b.idx)
	})

	var entries []activityEntry
	for _, ref := range anchors {
		if ref.postID != "" && excludePostIDs[ref.postID] {
			continue
		}
		if ref.postID != "" && anchored != nil {
			if a, known := anchored.Get(ref.postID); known && !a.Live {
				continue
			}
		}

		anchor := turns[ref.idx]
		var kind format.ThreadActivityKind
		var toolNames []string
		switch {
		case isStreamingTurn(anchor):
			kind = format.ThreadActivityStreaming
		case ref.postID != "":
			info := snap.inspectAnchor(ref.postID, ref.idx)
			switch info.stage {
			case ApprovalStageCall:
				kind = format.ThreadActivityAwaitingApproval
				toolNames = info.pendingTools
			case ApprovalStageResult:
				kind = format.ThreadActivityAwaitingShare
				toolNames = info.undecidedTools
			default:
				continue
			}
		default:
			continue
		}

		userTurn := initiatingUserTurnForPost(turns, ref.postID, ref.idx)
		excerpt := ownInitiatingExcerpt(userTurn, anchored, threadPostsByID, agentUsername)

		requester := ""
		if conv != nil && resolveUsername != nil {
			requester = resolveUsername(conv.UserID)
		}

		sortTime := anchor.CreatedAt
		if ref.postID != "" {
			if p := threadPostsByID[ref.postID]; p != nil && p.CreateAt > 0 {
				sortTime = p.CreateAt
			}
		}

		entries = append(entries, activityEntry{
			item: format.ThreadActivityItem{
				Kind:              kind,
				RequesterUsername: requester,
				MessageExcerpt:    excerpt,
				ToolNames:         toolNames,
			},
			sortTime: sortTime,
		})
	}
	return entries
}

// initiatingUserTurnForPost returns the most recent non-synthetic user turn
// preceding the earliest turn belonging to postID (via PostID or RunPostID),
// falling back to anchorIdx for unanchored turns. When a continuation stream
// demotes a post's original anchor (copying PostID to RunPostID) and appends a
// new anchor after a later user message, this keeps the reply linked to its
// original initiating message.
func initiatingUserTurnForPost(turns []store.Turn, postID string, anchorIdx int) *store.Turn {
	originIdx := anchorIdx
	if postID != "" {
		for i, t := range turns {
			if (t.PostID != nil && *t.PostID == postID) || (t.RunPostID != nil && *t.RunPostID == postID) {
				originIdx = i
				break
			}
		}
	}
	return initiatingUserTurnForIndex(turns, originIdx)
}

// initiatingUserTurnForIndex returns the most recent non-synthetic user turn
// preceding anchorIdx in turns, matching GetInitiatingUserTurn.
func initiatingUserTurnForIndex(turns []store.Turn, anchorIdx int) *store.Turn {
	if anchorIdx < 0 || anchorIdx >= len(turns) {
		return nil
	}
	for i := anchorIdx - 1; i >= 0; i-- {
		if turns[i].Role == "user" && !isSyntheticUserTurn(turns[i]) {
			return &turns[i]
		}
	}
	return nil
}

func ownInitiatingExcerpt(userTurn *store.Turn, anchored *AnchoredPosts, threadPostsByID map[string]*model.Post, agentUsername string) string {
	if userTurn == nil {
		return ""
	}
	if userTurn.PostID != nil && *userTurn.PostID != "" {
		if anchored != nil {
			if a, known := anchored.Get(*userTurn.PostID); known {
				if !a.Live {
					return ""
				}
				if p := threadPostsByID[*userTurn.PostID]; p != nil && p.DeleteAt == 0 {
					return WithoutLeadingMention(format.PostBody(p), agentUsername)
				}
				return WithoutLeadingMention(a.Message, agentUsername)
			}
		}
		if p := threadPostsByID[*userTurn.PostID]; p != nil {
			if p.DeleteAt != 0 {
				return ""
			}
			return WithoutLeadingMention(format.PostBody(p), agentUsername)
		}
	}
	blocks, err := UnmarshalBlocks(userTurn.Content)
	if err != nil {
		return ""
	}
	return WithoutLeadingMention(TextContent(blocks), agentUsername)
}

type loadedOtherConv struct {
	conv     *store.Conversation
	convErr  error
	turns    []store.Turn
	snap     *approvalSnapshot
	turnsErr error
}

// otherConvLoader caches per-build lookups of other conversations in the same
// channel thread and resolves requester usernames at most once per user.
type otherConvLoader struct {
	conv            *store.Conversation
	store           Store
	mmClient        mmapi.Client
	context         *llm.Context
	threadData      *mmapi.ThreadData
	threadPostsByID map[string]*model.Post
	agentUsername   string
	convs           map[string]*loadedOtherConv
	usernames       map[string]string
}

func newOtherConvLoader(
	conv *store.Conversation,
	s Store,
	mmClient mmapi.Client,
	context *llm.Context,
	threadData *mmapi.ThreadData,
	threadPostsByID map[string]*model.Post,
	agentUsername string,
) *otherConvLoader {
	return &otherConvLoader{
		conv:            conv,
		store:           s,
		mmClient:        mmClient,
		context:         context,
		threadData:      threadData,
		threadPostsByID: threadPostsByID,
		agentUsername:   agentUsername,
		convs:           make(map[string]*loadedOtherConv),
		usernames:       make(map[string]string),
	}
}

func (l *otherConvLoader) resolveUsername(userID string) string {
	if userID == "" {
		return ""
	}
	if cached, ok := l.usernames[userID]; ok {
		return cached
	}
	if l.context != nil && l.context.RequestingUser != nil && l.context.RequestingUser.Id == userID && l.context.RequestingUser.Username != "" {
		l.usernames[userID] = l.context.RequestingUser.Username
		return l.context.RequestingUser.Username
	}
	if l.threadData != nil {
		if user := l.threadData.UsersByID[userID]; user != nil && user.Username != "" {
			l.usernames[userID] = user.Username
			return user.Username
		}
	}
	username := ""
	if l.mmClient != nil {
		if user, err := l.mmClient.GetUser(userID); err == nil && user != nil {
			username = user.Username
		}
	}
	l.usernames[userID] = username
	return username
}

func (l *otherConvLoader) load(otherConvID string) *loadedOtherConv {
	if loaded, ok := l.convs[otherConvID]; ok {
		return loaded
	}

	loaded := &loadedOtherConv{}
	l.convs[otherConvID] = loaded

	if l.store == nil {
		loaded.convErr = errors.New("conversation store not configured")
		return loaded
	}

	// Deliberate exception to failing closed on store errors: a failed lookup
	// for another user's conversation must not block this user's reply. Instead
	// we degrade that specific post to "status could not be determined" in the
	// activity note and drop the requester name from its inline attribution.
	otherConv, err := l.store.GetConversationIncludingArchived(otherConvID)
	if err != nil {
		loaded.convErr = err
		if l.mmClient != nil {
			l.mmClient.LogWarn("Failed to load sibling conversation for thread activity", "conversation_id", otherConvID, "error", err)
		}
		return loaded
	}

	if !siblingConversationMatchesScope(l.conv, otherConv) {
		loaded.convErr = errors.New("sibling conversation scope mismatch")
		return loaded
	}
	loaded.conv = otherConv

	turns, err := l.store.GetTurnsForConversation(otherConvID)
	if err != nil {
		loaded.turnsErr = err
		if l.mmClient != nil {
			l.mmClient.LogWarn("Failed to load sibling conversation turns for thread activity", "conversation_id", otherConvID, "error", err)
		}
		return loaded
	}
	loaded.turns = turns
	loaded.snap = newApprovalSnapshot(turns)
	return loaded
}

func siblingConversationMatchesScope(current, sibling *store.Conversation) bool {
	if current == nil || sibling == nil {
		return false
	}
	if sibling.BotID != current.BotID {
		return false
	}
	if current.ChannelID != nil && sibling.ChannelID != nil && *current.ChannelID != *sibling.ChannelID {
		return false
	}
	if current.RootPostID != nil && sibling.RootPostID != nil && *current.RootPostID != *sibling.RootPostID {
		return false
	}
	return true
}

func (l *otherConvLoader) requesterUsernameForConv(otherConvID string) string {
	loaded := l.load(otherConvID)
	if loaded == nil || loaded.conv == nil || loaded.convErr != nil {
		return ""
	}
	return l.resolveUsername(loaded.conv.UserID)
}

func (l *otherConvLoader) activityForPost(threadPost *model.Post, skipUnvetted bool, vettedCutoff int64) (activityEntry, bool) {
	otherConvID, _ := threadPost.GetProp(ConversationIDProp).(string)
	if otherConvID == "" {
		return activityEntry{}, false
	}

	loaded := l.load(otherConvID)
	if loaded.convErr != nil || loaded.turnsErr != nil {
		requester := ""
		if loaded.conv != nil && loaded.convErr == nil {
			requester = l.resolveUsername(loaded.conv.UserID)
		}
		return activityEntry{
			item: format.ThreadActivityItem{
				Kind:              format.ThreadActivityStatusUnknown,
				RequesterUsername: requester,
				MessageExcerpt:    l.respondingToExcerpt(threadPost, skipUnvetted, vettedCutoff),
				SeparateConv:      true,
			},
			sortTime: threadPost.CreateAt,
		}, true
	}

	anchorIdx := -1
	for i, t := range loaded.turns {
		if t.Role == "assistant" && t.PostID != nil && *t.PostID == threadPost.Id {
			anchorIdx = i
		}
	}
	if anchorIdx == -1 {
		return activityEntry{}, false
	}

	var kind format.ThreadActivityKind
	var toolNames []string
	if isStreamingTurn(loaded.turns[anchorIdx]) {
		kind = format.ThreadActivityStreaming
	} else {
		info := loaded.snap.inspectAnchor(threadPost.Id, anchorIdx)
		switch info.stage {
		case ApprovalStageCall:
			kind = format.ThreadActivityAwaitingApproval
			toolNames = info.pendingTools
		case ApprovalStageResult:
			kind = format.ThreadActivityAwaitingShare
			toolNames = info.undecidedTools
		default:
			return activityEntry{}, false
		}
	}

	userTurn := initiatingUserTurnForPost(loaded.turns, threadPost.Id, anchorIdx)
	excerpt := l.otherInitiatingExcerpt(userTurn, skipUnvetted, vettedCutoff)
	return activityEntry{
		item: format.ThreadActivityItem{
			Kind:              kind,
			RequesterUsername: l.resolveUsername(loaded.conv.UserID),
			MessageExcerpt:    excerpt,
			ToolNames:         toolNames,
			SeparateConv:      true,
		},
		sortTime: threadPost.CreateAt,
	}, true
}

func (l *otherConvLoader) otherInitiatingExcerpt(userTurn *store.Turn, skipUnvetted bool, vettedCutoff int64) string {
	if userTurn == nil {
		return ""
	}
	if userTurn.PostID != nil && *userTurn.PostID != "" {
		// Post-linked sibling turns must come from the live thread; a post
		// absent from threadData was deleted, so never replay its stored text.
		p := l.threadPostsByID[*userTurn.PostID]
		if p == nil || p.DeleteAt != 0 {
			return ""
		}
		if skipUnvetted && (vettedCutoff == 0 || p.CreateAt > vettedCutoff || p.UpdateAt > vettedCutoff) {
			return ""
		}
		return WithoutLeadingMention(format.PostBody(p), l.agentUsername)
	}
	if skipUnvetted && (vettedCutoff == 0 || userTurn.CreatedAt > vettedCutoff) {
		return ""
	}
	blocks, err := UnmarshalBlocks(userTurn.Content)
	if err != nil {
		return ""
	}
	return WithoutLeadingMention(TextContent(blocks), l.agentUsername)
}

func (l *otherConvLoader) respondingToExcerpt(threadPost *model.Post, skipUnvetted bool, vettedCutoff int64) string {
	respondingToID, _ := threadPost.GetProp(RespondingToProp).(string)
	if respondingToID == "" {
		return ""
	}
	p := l.threadPostsByID[respondingToID]
	if p == nil || p.DeleteAt != 0 {
		return ""
	}
	if skipUnvetted && (vettedCutoff == 0 || p.CreateAt > vettedCutoff || p.UpdateAt > vettedCutoff) {
		return ""
	}
	return WithoutLeadingMention(format.PostBody(p), l.agentUsername)
}

func formatActivityEntries(entries []activityEntry) string {
	if len(entries) == 0 {
		return ""
	}
	slices.SortStableFunc(entries, func(a, b activityEntry) int {
		return cmp.Compare(a.sortTime, b.sortTime)
	})
	items := make([]format.ThreadActivityItem, len(entries))
	for i, e := range entries {
		items[i] = e.item
	}
	return format.ThreadActivity(items)
}

// insertActivityNote places a system-role thread-activity note immediately
// after the last non-blank user-role post so Anthropic's mid-conversation
// system placement rule holds and tool rounds appended later keep the prefix
// cache stable.
func insertActivityNote(posts []llm.Post, note string) []llm.Post {
	if note == "" {
		return posts
	}
	activityPost := llm.Post{
		Role:    llm.PostRoleSystem,
		Message: note,
	}
	lastUserIdx := -1
	for i, p := range slices.Backward(posts) {
		if p.Role == llm.PostRoleUser && (strings.TrimSpace(p.Message) != "" || len(p.Files) > 0) {
			lastUserIdx = i
			break
		}
	}
	if lastUserIdx < 0 {
		return append(posts, activityPost)
	}
	return slices.Insert(posts, lastUserIdx+1, activityPost)
}

func makeUsernameResolver(context *llm.Context, mmClient mmapi.Client) func(string) string {
	cache := make(map[string]string)
	return func(userID string) string {
		if userID == "" {
			return ""
		}
		if name, ok := cache[userID]; ok {
			return name
		}
		if context != nil && context.RequestingUser != nil && context.RequestingUser.Id == userID && context.RequestingUser.Username != "" {
			cache[userID] = context.RequestingUser.Username
			return context.RequestingUser.Username
		}
		name := ""
		if mmClient != nil {
			if user, err := mmClient.GetUser(userID); err == nil && user != nil {
				name = user.Username
			}
		}
		cache[userID] = name
		return name
	}
}

func excludeActivityPostIDs(opts BuildOptions) map[string]bool {
	if opts.ResponsePostID == "" && opts.ExcludeAfterPostID == "" {
		return nil
	}
	m := make(map[string]bool, 2)
	if opts.ResponsePostID != "" {
		m[opts.ResponsePostID] = true
	}
	if opts.ExcludeAfterPostID != "" {
		m[opts.ExcludeAfterPostID] = true
	}
	return m
}
