// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversation

import (
	stdcontext "context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

const (
	// MaxTitleLength bounds a user-set conversation title, in runes.
	MaxTitleLength = 256

	defaultListLimit = 20
	maxListLimit     = 100
)

var (
	ErrForbidden    = errors.New("user doesn't have permission to this conversation")
	ErrInvalidTitle = errors.New("invalid conversation title")
)

// HistoryStore is the subset of store.Store required by History.
type HistoryStore interface {
	GetConversationIncludingArchived(id string) (*store.Conversation, error)
	GetTurnsForConversation(conversationID string) ([]store.Turn, error)
	GetConversationSummariesForUser(userID string, limit, offset int) ([]store.ConversationSummary, error)
	RenameConversation(id, title string) (bool, error)
	ArchiveConversation(id string, archivedAt int64) error
}

// View holds a loaded conversation together with its privacy-filtered,
// post-reconciled turns and effective display title.
type View struct {
	Conversation   *store.Conversation
	Title          string
	Turns          []store.Turn
	ApprovalStates []string
}

// History owns user-authorized conversation listing, viewing, renaming, and
// archiving shared by REST handlers and in-process MCP tools.
type History struct {
	store           HistoryStore
	pluginAPI       *pluginapi.Client
	mmClient        mmapi.Client
	postBatchGetter PostBatchGetter
	agentUsernameFn func(botID string) string
}

// NewHistory creates a History reader/manager.
func NewHistory(historyStore HistoryStore, pluginAPI *pluginapi.Client, mmClient mmapi.Client, postBatchGetter PostBatchGetter, agentUsername func(botID string) string) *History {
	return &History{
		store:           historyStore,
		pluginAPI:       pluginAPI,
		mmClient:        mmClient,
		postBatchGetter: postBatchGetter,
		agentUsernameFn: agentUsername,
	}
}

func (h *History) agentUsername(botID string) string {
	if h.agentUsernameFn == nil {
		return ""
	}
	return h.agentUsernameFn(botID)
}

// CheckRootPost maps a deleted root post to store.ErrConversationNotFound so
// callers treat it identically to a missing conversation.
func (h *History) CheckRootPost(conv *store.Conversation) error {
	if h.pluginAPI == nil {
		return nil
	}
	err := CheckRootPost(&h.pluginAPI.Post, conv)
	if errors.Is(err, ErrRootPostDeleted) {
		return fmt.Errorf("%w: %w", store.ErrConversationNotFound, err)
	}
	return err
}

// GetReadable loads a conversation (archived or active) and verifies its root
// post has not been deleted. Callers still enforce user/channel authorization.
func (h *History) GetReadable(id string) (*store.Conversation, error) {
	if h.store == nil {
		return nil, errors.New("conversation store unavailable")
	}
	conv, err := h.store.GetConversationIncludingArchived(id)
	if err != nil {
		return nil, err
	}
	if err := h.CheckRootPost(conv); err != nil {
		return nil, err
	}
	return conv, nil
}

// ListForUser returns up to limit active conversations for userID after
// skipping offset authorized conversations, re-checking channel read
// permissions before advancing pagination so revoked channels never hide
// older readable conversations.
func (h *History) ListForUser(_ stdcontext.Context, userID string, limit, offset int) ([]store.ConversationSummary, error) {
	if h.store == nil {
		return nil, errors.New("conversation store unavailable")
	}
	if limit <= 0 {
		limit = defaultListLimit
	} else if limit > maxListLimit {
		limit = maxListLimit
	}
	if offset < 0 {
		offset = 0
	}

	batchSize := max(limit*2, 50)
	sqlOffset := 0
	skipped := 0
	result := make([]store.ConversationSummary, 0, limit)
	channelAllowed := make(map[string]bool)

	for len(result) < limit {
		batch, err := h.store.GetConversationSummariesForUser(userID, batchSize, sqlOffset)
		if err != nil {
			return nil, fmt.Errorf("failed to list conversations: %w", err)
		}
		if len(batch) == 0 {
			break
		}

		for _, sum := range batch {
			if sum.ChannelID != nil && *sum.ChannelID != "" {
				chID := *sum.ChannelID
				allowed, cached := channelAllowed[chID]
				if !cached {
					if h.pluginAPI != nil {
						var permErr error
						allowed, permErr = mmapi.CanReadChannelContentByID(mmapi.NewClient(h.pluginAPI), userID, chID)
						if permErr != nil {
							return nil, permErr
						}
					}
					channelAllowed[chID] = allowed
				}
				if !allowed {
					continue
				}
			}
			if skipped < offset {
				skipped++
				continue
			}
			result = append(result, sum)
			if len(result) == limit {
				break
			}
		}

		if len(batch) < batchSize {
			break
		}
		sqlOffset += len(batch)
	}

	return result, nil
}

// GetAuthorizedForUser loads a conversation and enforces that userID may read
// its channel's content (or owns it when threadless).
func (h *History) GetAuthorizedForUser(userID, conversationID string) (*store.Conversation, error) {
	conv, err := h.GetReadable(conversationID)
	if err != nil {
		return nil, err
	}

	if conv.ChannelID != nil {
		if h.pluginAPI == nil {
			return nil, ErrForbidden
		}
		allowed, permErr := mmapi.CanReadChannelContentByID(mmapi.NewClient(h.pluginAPI), userID, *conv.ChannelID)
		if permErr != nil {
			return nil, permErr
		}
		if !allowed {
			return nil, ErrForbidden
		}
	} else if userID != conv.UserID {
		return nil, ErrForbidden
	}

	return conv, nil
}

// GetForUser loads a conversation and its privacy-filtered, post-reconciled
// turns for userID.
func (h *History) GetForUser(_ stdcontext.Context, userID, conversationID string) (*View, error) {
	conv, err := h.GetAuthorizedForUser(userID, conversationID)
	if err != nil {
		return nil, err
	}
	return h.viewForConversation(userID, conv)
}

// GetForBotManager loads a conversation for an agent manager. Caller must have
// already authorized manageability of the agent; this only checks the
// conversation belongs to botUserID (threadless routine logs included).
func (h *History) GetForBotManager(viewerUserID, conversationID, botUserID string) (*View, error) {
	conv, err := h.GetReadable(conversationID)
	if err != nil {
		return nil, err
	}
	if conv.BotID != botUserID {
		return nil, ErrForbidden
	}
	return h.viewForConversation(viewerUserID, conv)
}

func (h *History) viewForConversation(viewerUserID string, conv *store.Conversation) (*View, error) {
	turns, err := h.store.GetTurnsForConversation(conv.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to get turns: %w", err)
	}

	var postSvc *pluginapi.PostService
	if h.pluginAPI != nil {
		postSvc = &h.pluginAPI.Post
	}
	anchored, err := ResolveAnchoredPosts(conv, turns, h.postBatchGetter, postSvc)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve anchored posts: %w", err)
	}

	sanitizedTurns, approvalStates, openingTextChanged, err := SanitizeTurnsForViewer(turns, viewerUserID != conv.UserID, h.agentUsername(conv.BotID), anchored)
	if err != nil {
		return nil, fmt.Errorf("failed to sanitize turns: %w", err)
	}

	title := conv.Title
	if openingTextChanged {
		title = ""
	}

	return &View{
		Conversation:   conv,
		Title:          title,
		Turns:          sanitizedTurns,
		ApprovalStates: approvalStates,
	}, nil
}

// SanitizeTurnsForViewer filters non-requester metadata, reconciles anchored
// live posts, sanitizes blocks for display, and computes post approval states
// without converting turns into an HTTP DTO.
func SanitizeTurnsForViewer(
	turns []store.Turn,
	filterForNonRequester bool,
	agentUsername string,
	anchored *AnchoredPosts,
) ([]store.Turn, []string, bool, error) {
	sanitizedTurns := make([]store.Turn, len(turns))
	approvalStates := make([]string, len(turns))
	openingTextChanged := false

	for i, turn := range turns {
		var blocks []ContentBlock
		if err := json.Unmarshal(turn.Content, &blocks); err != nil {
			return nil, nil, false, fmt.Errorf("failed to unmarshal turn content: %w", err)
		}
		if filterForNonRequester {
			blocks = FilterForNonRequester(blocks)
		}
		reconciled, changed := ReconcileTurnForDisplay(turn, blocks, agentUsername, anchored)
		if i == 0 && changed {
			openingTextChanged = true
		}
		sanitized := SanitizeForDisplay(reconciled)
		sanitizedJSON, err := json.Marshal(sanitized)
		if err != nil {
			return nil, nil, false, fmt.Errorf("failed to marshal sanitized content: %w", err)
		}

		outTurn := turn
		outTurn.Content = sanitizedJSON
		sanitizedTurns[i] = outTurn
		if turn.Role == "assistant" && turn.PostID != nil {
			approvalStates[i] = ComputePostApprovalState(turns, *turn.PostID)
		}
	}
	return sanitizedTurns, approvalStates, openingTextChanged, nil
}

func (h *History) loadOwned(ctx stdcontext.Context, userID, conversationID string) (*store.Conversation, error) {
	rec := audit.RecordFromContext(ctx)
	audit.AddParam(rec, audit.KeyConversationID, audit.TruncateID(conversationID))

	conv, err := h.GetReadable(conversationID)
	if err != nil {
		return nil, err
	}
	if conv.UserID != userID {
		return nil, store.ErrConversationNotFound
	}
	audit.AddParam(rec, audit.KeyAgentID, conv.BotID)
	return conv, nil
}

// RenameForUser renames an active conversation owned by userID.
func (h *History) RenameForUser(ctx stdcontext.Context, userID, conversationID, title string) error {
	trimmed := strings.TrimSpace(title)
	if trimmed == "" {
		return fmt.Errorf("%w: title must not be empty", ErrInvalidTitle)
	}
	if !utf8.ValidString(trimmed) || utf8.RuneCountInString(trimmed) > MaxTitleLength {
		return fmt.Errorf("%w: title must be valid text of at most %d characters", ErrInvalidTitle, MaxTitleLength)
	}

	conv, err := h.loadOwned(ctx, userID, conversationID)
	if err != nil {
		return err
	}

	renamed, err := h.store.RenameConversation(conv.ID, trimmed)
	if err != nil {
		return fmt.Errorf("failed to rename conversation: %w", err)
	}
	if !renamed {
		return store.ErrConversationNotFound
	}

	if h.mmClient != nil {
		PublishConversationTitleUpdated(h.mmClient, conv, trimmed)
	}
	return nil
}

// ArchiveForUser archives a conversation owned by userID.
func (h *History) ArchiveForUser(ctx stdcontext.Context, userID, conversationID string) error {
	conv, err := h.loadOwned(ctx, userID, conversationID)
	if err != nil {
		return err
	}

	if err := h.store.ArchiveConversation(conv.ID, model.GetMillis()); err != nil {
		return fmt.Errorf("failed to archive conversation: %w", err)
	}

	if h.mmClient != nil {
		PublishConversationArchived(h.mmClient, conv)
	}
	return nil
}
