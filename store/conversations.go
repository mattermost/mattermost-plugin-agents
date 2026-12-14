// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package store

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	sq "github.com/Masterminds/squirrel"
	"github.com/lib/pq"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/model"
)

// PluginConversationContext binds a conversation to an external plugin's
// resource, optional system-prompt appendix, and preloaded MCP tools.
type PluginConversationContext struct {
	PluginID             string               `json:"plugin_id"`
	ResourceType         string               `json:"resource_type,omitempty"`
	ResourceID           string               `json:"resource_id,omitempty"`
	SystemPromptAppendix string               `json:"system_prompt_appendix,omitempty"`
	PreloadedMCPTools    []llm.EnabledMCPTool `json:"preloaded_mcp_tools,omitempty"`
}

// Value serializes PluginConversationContext to JSON for JSONB storage.
func (p *PluginConversationContext) Value() (driver.Value, error) {
	if p == nil {
		return nil, nil
	}
	return json.Marshal(p)
}

// Scan deserializes a JSONB column into PluginConversationContext.
func (p *PluginConversationContext) Scan(src any) error {
	if src == nil {
		return nil
	}
	var data []byte
	switch v := src.(type) {
	case []byte:
		data = v
	case string:
		data = []byte(v)
	default:
		return fmt.Errorf("unsupported PluginConversationContext scan type %T", src)
	}
	if len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, p)
}

var (
	// ErrConversationNotFound is returned when a conversation lookup finds no matching row.
	ErrConversationNotFound = errors.New("conversation not found")

	// ErrConversationConflict is returned when creating a conversation violates
	// the unique index on (RootPostID, BotID).
	ErrConversationConflict = errors.New("conversation already exists for this thread and bot")
)

// Conversation represents a first-class conversation entity stored in LLM_Conversations.
type Conversation struct {
	ID            string                     `json:"id"                       db:"id"`
	UserID        string                     `json:"user_id"                  db:"userid"`
	BotID         string                     `json:"bot_id"                   db:"botid"`
	ChannelID     *string                    `json:"channel_id"               db:"channelid"`
	RootPostID    *string                    `json:"root_post_id"             db:"rootpostid"`
	Title         string                     `json:"title"                    db:"title"`
	SystemPrompt  string                     `json:"system_prompt"            db:"systemprompt"`
	Operation     string                     `json:"operation"                db:"operation"`
	PluginContext *PluginConversationContext `json:"plugin_context,omitempty" db:"plugincontext"`
	CreatedAt     int64                      `json:"created_at"               db:"createdat"`
	UpdatedAt     int64                      `json:"updated_at"               db:"updatedat"`
	DeleteAt      int64                      `json:"delete_at"                db:"deleteat"`
}

func isUniqueViolation(err error) bool {
	if pqErr, ok := errors.AsType[*pq.Error](err); ok {
		return pqErr.Code == "23505"
	}
	return false
}

var conversationColumns = []string{
	"ID", "UserID", "BotID", "ChannelID", "RootPostID",
	"Title", "SystemPrompt", "Operation", "PluginContext",
	"CreatedAt", "UpdatedAt", "DeleteAt",
}

// CreateConversation inserts a new conversation row.
// The caller must set ID, UserID, BotID, CreatedAt, and UpdatedAt before calling.
func (s *Store) CreateConversation(conv *Conversation) error {
	err := s.execBuilder(s.builder.Insert("LLM_Conversations").
		Columns(conversationColumns...).
		Values(conv.ID, conv.UserID, conv.BotID, conv.ChannelID, conv.RootPostID,
			conv.Title, conv.SystemPrompt, conv.Operation, conv.PluginContext,
			conv.CreatedAt, conv.UpdatedAt, conv.DeleteAt),
		"create conversation")
	if isUniqueViolation(err) {
		return ErrConversationConflict
	}
	return err
}

// getConversation returns the single conversation row the query selects,
// or ErrConversationNotFound when it selects none. where narrows
// SELECT conversationColumns FROM LLM_Conversations.
func (s *Store) getConversation(desc string, where func(sq.SelectBuilder) sq.SelectBuilder) (*Conversation, error) {
	var conv Conversation
	if err := s.getBuilder(&conv, where(s.builder.
		Select(conversationColumns...).
		From("LLM_Conversations")), desc); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrConversationNotFound
		}
		return nil, err
	}
	return &conv, nil
}

// GetConversation retrieves an active (non-archived) conversation by ID.
// Returns ErrConversationNotFound if the conversation does not exist or is archived.
func (s *Store) GetConversation(id string) (*Conversation, error) {
	return s.getConversation("get conversation", func(b sq.SelectBuilder) sq.SelectBuilder {
		return b.Where(sq.Eq{"ID": id, "DeleteAt": 0})
	})
}

// GetConversationByThreadBotUser looks up the active conversation for
// (RootPostID, BotID, UserID). Returns ErrConversationNotFound when the tuple
// has no active conversation.
func (s *Store) GetConversationByThreadBotUser(rootPostID, botID, userID string) (*Conversation, error) {
	return s.getConversation("get conversation by thread/bot/user", func(b sq.SelectBuilder) sq.SelectBuilder {
		return b.Where(sq.Eq{"RootPostID": rootPostID, "BotID": botID, "UserID": userID, "DeleteAt": 0})
	})
}

// SetConversationTitleIfUnset sets a generated title on an active
// conversation that has none, so it never overwrites a title its owner set.
// It reports whether the title was set.
func (s *Store) SetConversationTitleIfUnset(id, title string) (bool, error) {
	return s.execBuilderRows(s.builder.
		Update("LLM_Conversations").
		Set("Title", title).
		Where(sq.Eq{"ID": id}).
		Where(sq.Eq{"Title": ""}).
		Where(sq.Eq{"DeleteAt": 0}),
		"set conversation title if unset")
}

// GetConversationIncludingArchived retrieves a conversation by ID whether or
// not it is archived (DeleteAt > 0). Returns ErrConversationNotFound when no
// row exists.
func (s *Store) GetConversationIncludingArchived(id string) (*Conversation, error) {
	return s.getConversation("get conversation including archived", func(b sq.SelectBuilder) sq.SelectBuilder {
		return b.Where(sq.Eq{"ID": id})
	})
}

// RenameConversation sets the title of an active conversation, reporting
// whether one was changed, so a rename that races an archive never edits it.
// A title is not activity, so UpdatedAt (which orders the conversation list)
// is left alone.
func (s *Store) RenameConversation(id, title string) (bool, error) {
	return s.execBuilderRows(s.builder.
		Update("LLM_Conversations").
		Set("Title", title).
		Where(sq.Eq{"ID": id}).
		Where(sq.Eq{"DeleteAt": 0}),
		"rename conversation")
}

// ArchiveConversation marks an active conversation archived by setting
// DeleteAt, as Mattermost does for an archived channel. Turns are kept and the
// conversation is restored by a later turn on it (RestoreConversation). The
// write is conditional on the row being active, so archiving an archived or
// missing conversation, or racing another archive, is a no-op. UpdatedAt is
// the conversation's last activity, so archiving leaves it alone.
func (s *Store) ArchiveConversation(id string, archivedAt int64) error {
	return s.execBuilder(s.builder.
		Update("LLM_Conversations").
		Set("DeleteAt", archivedAt).
		Where(sq.Eq{"ID": id, "DeleteAt": 0}),
		"archive conversation")
}

// GetLatestConversationByThreadBotUser looks up the conversation for
// (RootPostID, BotID, UserID) whether or not it is archived: the active one
// when it exists, otherwise the most recently archived one. It never writes;
// callers that continue the conversation restore it with RestoreConversation.
// Returns ErrConversationNotFound when the tuple has no conversation at all.
// idx_llm_conversations_thread_bot_user_all (migration 000017) serves it.
func (s *Store) GetLatestConversationByThreadBotUser(rootPostID, botID, userID string) (*Conversation, error) {
	return s.getConversation("get latest conversation by thread/bot/user", func(b sq.SelectBuilder) sq.SelectBuilder {
		return b.Where(sq.Eq{"RootPostID": rootPostID, "BotID": botID, "UserID": userID}).
			OrderBy("(DeleteAt = 0) DESC", "DeleteAt DESC").
			Limit(1)
	})
}

// RestoreConversation un-archives the conversation with the given ID and
// returns it. It only matches the archive generation the caller observed
// (archivedAt), so concurrent restores write at most once and a stale caller
// cannot undo a newer archive. Returns ErrConversationNotFound when no
// conversation with the ID is archived at archivedAt (missing, already active:
// a concurrent restore won, or archived again since),
// and ErrConversationConflict when another active conversation already owns
// its (RootPostID, BotID, UserID) tuple. UpdatedAt is left alone: the turn the
// restore precedes advances it (see CreateTurn), and a restore with no turn is
// not activity.
func (s *Store) RestoreConversation(id string, archivedAt int64) (*Conversation, error) {
	var conv Conversation
	err := s.getBuilder(&conv, s.builder.
		Update("LLM_Conversations").
		Set("DeleteAt", 0).
		Where(sq.Eq{"ID": id, "DeleteAt": archivedAt}).
		Suffix("RETURNING "+strings.Join(conversationColumns, ", ")),
		"restore conversation")
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrConversationNotFound
	case isUniqueViolation(err):
		return nil, ErrConversationConflict
	}
	if err != nil {
		return nil, err
	}
	return &conv, nil
}

// UpdateConversationRootPostID sets the RootPostID and updates the UpdatedAt timestamp.
// This is used when the post ID is only known after creation (e.g., thread analysis DM posts).
func (s *Store) UpdateConversationRootPostID(id string, rootPostID string) error {
	return s.execBuilder(s.builder.
		Update("LLM_Conversations").
		Set("RootPostID", rootPostID).
		Set("UpdatedAt", model.GetMillis()).
		Where(sq.Eq{"ID": id}),
		"update conversation root post ID")
}

// GetConversationByRootPostAndUser looks up the active conversation rooted at
// rootPostID for userID. Returns ErrConversationNotFound if none exists.
func (s *Store) GetConversationByRootPostAndUser(rootPostID, userID string) (*Conversation, error) {
	return s.getConversation("get conversation by root post and user", func(b sq.SelectBuilder) sq.SelectBuilder {
		return b.Where(sq.Eq{"RootPostID": rootPostID, "UserID": userID, "DeleteAt": 0}).
			OrderBy("UpdatedAt DESC").
			Limit(1)
	})
}

// UpdateConversationPluginContext replaces PluginContext on an active
// conversation. Returns ErrConversationNotFound when no active row matches.
func (s *Store) UpdateConversationPluginContext(id string, pluginContext *PluginConversationContext) error {
	updated, err := s.execBuilderRows(s.builder.
		Update("LLM_Conversations").
		Set("PluginContext", pluginContext).
		Set("UpdatedAt", model.GetMillis()).
		Where(sq.Eq{"ID": id, "DeleteAt": 0}),
		"update conversation plugin context")
	if err != nil {
		return err
	}
	if !updated {
		return ErrConversationNotFound
	}
	return nil
}

// UpdateConversationSystemPrompt sets SystemPrompt on a conversation.
func (s *Store) UpdateConversationSystemPrompt(id, systemPrompt string) error {
	return s.execBuilder(s.builder.
		Update("LLM_Conversations").
		Set("SystemPrompt", systemPrompt).
		Where(sq.Eq{"ID": id}),
		"update conversation system prompt")
}

// ConversationSummary is a lightweight view of a conversation with its turn count,
// used for listing conversations. UpdatedAt is its last turn's activity.
type ConversationSummary struct {
	ID         string  `json:"id"           db:"id"`
	UserID     string  `json:"user_id"      db:"userid"`
	BotID      string  `json:"bot_id"       db:"botid"`
	ChannelID  *string `json:"channel_id"   db:"channelid"`
	RootPostID *string `json:"root_post_id" db:"rootpostid"`
	Title      string  `json:"title"        db:"title"`
	TurnCount  int     `json:"turn_count"   db:"turncount"`
	UpdatedAt  int64   `json:"updated_at"   db:"updatedat"`
}

// GetConversationSummariesForUser returns a user's active conversations whose
// root post, if any, still exists and is not deleted (see
// conversation.CheckRootPost), most recent activity first (ID breaks ties),
// with their turn counts. Posts is Mattermost's own table; the plugin store
// shares its database. The ordering uses the (UserID, UpdatedAt DESC) WHERE
// DeleteAt = 0 index.
func (s *Store) GetConversationSummariesForUser(userID string, limit, offset int) ([]ConversationSummary, error) {
	return s.getConversationSummaries(s.conversationSummariesQuery(userID), limit, offset, "get conversation summaries")
}

// GetBotDMConversationSummariesForUser is GetConversationSummariesForUser
// limited to conversations rooted in the user's DM with the conversation's
// bot. The root post decides, not ChannelID: analysis results are delivered
// into that DM with a NULL ChannelID, while channel threads (mentions, meeting
// summaries) carry other people's posts.
func (s *Store) GetBotDMConversationSummariesForUser(userID string, limit, offset int) ([]ConversationSummary, error) {
	query := restrictToBotDMs(s.conversationSummariesQuery(userID))
	return s.getConversationSummaries(query, limit, offset, "get bot DM conversation summaries")
}

// GetBotDMBotIDsForUser returns the IDs of the bots the user has a listed
// conversation with in their DM (see visibleConversationsOf), however many
// conversations that takes.
func (s *Store) GetBotDMBotIDsForUser(userID string) ([]string, error) {
	query := restrictToBotDMs(visibleConversationsOf(userID, s.builder.
		Select("DISTINCT c.BotID").
		From("LLM_Conversations c")))

	botIDs := []string{}
	if err := s.selectBuilder(&botIDs, query.OrderBy("c.BotID"), "get bot DM bot IDs"); err != nil {
		return nil, err
	}
	return botIDs, nil
}

func restrictToBotDMs(query sq.SelectBuilder) sq.SelectBuilder {
	return query.
		Join("Posts p ON p.Id = c.RootPostID").
		Join("Channels ch ON ch.Id = p.ChannelId").
		Where(sq.Eq{"ch.Type": model.ChannelTypeDirect}).
		Where("ch.Name IN (c.UserID || '__' || c.BotID, c.BotID || '__' || c.UserID)")
}

func (s *Store) conversationSummariesQuery(userID string) sq.SelectBuilder {
	query := s.builder.
		Select(
			"c.ID",
			"c.UserID",
			"c.BotID",
			"c.ChannelID",
			"c.RootPostID",
			"c.Title",
			"(SELECT COUNT(*) FROM LLM_Turns t WHERE t.ConversationID = c.ID) AS TurnCount",
			"c.UpdatedAt",
		).
		From("LLM_Conversations c")
	return visibleConversationsOf(userID, query)
}

// visibleConversationsOf limits a query over LLM_Conversations c to the user's
// conversations that users may see listed: not archived, and whose root post,
// if any, still exists and is not deleted (see conversation.CheckRootPost).
// Every listing of conversations goes through it so they agree.
func visibleConversationsOf(userID string, query sq.SelectBuilder) sq.SelectBuilder {
	return query.
		Where(sq.Eq{"c.UserID": userID}).
		Where(sq.Eq{"c.DeleteAt": 0}).
		Where(sq.Or{
			sq.Eq{"c.RootPostID": nil},
			sq.Eq{"c.RootPostID": ""},
			sq.Expr("EXISTS (SELECT 1 FROM Posts p WHERE p.Id = c.RootPostID AND p.DeleteAt = 0)"),
		})
}

func (s *Store) getConversationSummaries(query sq.SelectBuilder, limit, offset int, op string) ([]ConversationSummary, error) {
	if limit < 0 {
		limit = 0
	}
	if offset < 0 {
		offset = 0
	}
	var summaries []ConversationSummary
	if err := s.selectBuilder(&summaries, query.
		OrderBy("c.UpdatedAt DESC", "c.ID ASC").
		Limit(uint64(limit)).   // #nosec G115 -- guarded above
		Offset(uint64(offset)), // #nosec G115 -- guarded above
		op); err != nil {
		return nil, err
	}
	if summaries == nil {
		summaries = []ConversationSummary{}
	}
	return summaries, nil
}
