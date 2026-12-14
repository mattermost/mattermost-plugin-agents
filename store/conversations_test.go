// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package store

import (
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func makeConversation(overrides ...func(*Conversation)) *Conversation {
	conv := &Conversation{
		ID:        model.NewId(),
		UserID:    model.NewId(),
		BotID:     model.NewId(),
		Title:     "",
		Operation: "conversation",
		CreatedAt: model.GetMillis(),
		UpdatedAt: model.GetMillis(),
		DeleteAt:  0,
	}
	for _, fn := range overrides {
		fn(conv)
	}
	return conv
}

func TestCreateConversation(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(t *testing.T, s *Store)
		validate func(t *testing.T, s *Store)
	}{
		{
			name:  "creates conversation with all fields",
			setup: func(t *testing.T, s *Store) {},
			validate: func(t *testing.T, s *Store) {
				conv := makeConversation(func(c *Conversation) {
					c.ChannelID = new("channel1")
					c.RootPostID = new("post1")
					c.Title = "Test Title"
					c.SystemPrompt = "You are a helpful assistant"
					c.Operation = "conversation"
				})

				err := s.CreateConversation(conv)
				require.NoError(t, err)

				got, err := s.GetConversation(conv.ID)
				require.NoError(t, err)
				assert.Equal(t, conv.ID, got.ID)
				assert.Equal(t, conv.UserID, got.UserID)
				assert.Equal(t, conv.BotID, got.BotID)
				assert.Equal(t, conv.ChannelID, got.ChannelID)
				assert.Equal(t, conv.RootPostID, got.RootPostID)
				assert.Equal(t, conv.Title, got.Title)
				assert.Equal(t, conv.SystemPrompt, got.SystemPrompt)
				assert.Equal(t, conv.Operation, got.Operation)
				assert.Equal(t, conv.CreatedAt, got.CreatedAt)
				assert.Equal(t, conv.UpdatedAt, got.UpdatedAt)
				assert.Equal(t, conv.DeleteAt, got.DeleteAt)
			},
		},
		{
			name:  "creates conversation with nil optional fields",
			setup: func(t *testing.T, s *Store) {},
			validate: func(t *testing.T, s *Store) {
				conv := makeConversation()

				err := s.CreateConversation(conv)
				require.NoError(t, err)

				got, err := s.GetConversation(conv.ID)
				require.NoError(t, err)
				assert.Nil(t, got.ChannelID)
				assert.Nil(t, got.RootPostID)
			},
		},
		{
			name: "duplicate RootPostID+BotID+UserID returns conflict error",
			setup: func(t *testing.T, s *Store) {
				conv := makeConversation(func(c *Conversation) {
					c.UserID = "userDup"
					c.RootPostID = new("post1")
					c.BotID = "bot1"
				})
				err := s.CreateConversation(conv)
				require.NoError(t, err)
			},
			validate: func(t *testing.T, s *Store) {
				conv := makeConversation(func(c *Conversation) {
					c.UserID = "userDup"
					c.RootPostID = new("post1")
					c.BotID = "bot1"
				})
				err := s.CreateConversation(conv)
				assert.ErrorIs(t, err, ErrConversationConflict)
			},
		},
		{
			name: "allows same RootPostID+BotID with different UserID",
			setup: func(t *testing.T, s *Store) {
				conv := makeConversation(func(c *Conversation) {
					c.UserID = "userA"
					c.RootPostID = new("post1")
					c.BotID = "bot1"
				})
				err := s.CreateConversation(conv)
				require.NoError(t, err)
			},
			validate: func(t *testing.T, s *Store) {
				conv := makeConversation(func(c *Conversation) {
					c.UserID = "userB"
					c.RootPostID = new("post1")
					c.BotID = "bot1"
				})
				err := s.CreateConversation(conv)
				require.NoError(t, err)

				got, err := s.GetConversation(conv.ID)
				require.NoError(t, err)
				assert.Equal(t, conv.ID, got.ID)
			},
		},
		{
			name: "allows same RootPostID with different BotID",
			setup: func(t *testing.T, s *Store) {
				conv := makeConversation(func(c *Conversation) {
					c.RootPostID = new("post1")
					c.BotID = "bot1"
				})
				err := s.CreateConversation(conv)
				require.NoError(t, err)
			},
			validate: func(t *testing.T, s *Store) {
				conv := makeConversation(func(c *Conversation) {
					c.RootPostID = new("post1")
					c.BotID = "bot2"
				})
				err := s.CreateConversation(conv)
				require.NoError(t, err)

				got, err := s.GetConversation(conv.ID)
				require.NoError(t, err)
				assert.Equal(t, conv.ID, got.ID)
			},
		},
		{
			name: "allows multiple nil RootPostID rows",
			setup: func(t *testing.T, s *Store) {
				conv := makeConversation(func(c *Conversation) {
					c.BotID = "bot1"
				})
				err := s.CreateConversation(conv)
				require.NoError(t, err)
			},
			validate: func(t *testing.T, s *Store) {
				conv := makeConversation(func(c *Conversation) {
					c.BotID = "bot1"
				})
				err := s.CreateConversation(conv)
				assert.NoError(t, err)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := setupTestStore(t)

			err := s.RunMigrations()
			require.NoError(t, err)

			tt.setup(t, s)
			tt.validate(t, s)
		})
	}
}

func TestGetConversation(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(t *testing.T, s *Store)
		validate func(t *testing.T, s *Store)
	}{
		{
			name: "returns conversation by ID",
			setup: func(t *testing.T, s *Store) {
				// Created via validate to capture the ID
			},
			validate: func(t *testing.T, s *Store) {
				conv := makeConversation(func(c *Conversation) {
					c.Title = "Test Conversation"
				})
				err := s.CreateConversation(conv)
				require.NoError(t, err)

				got, err := s.GetConversation(conv.ID)
				require.NoError(t, err)
				assert.Equal(t, conv.ID, got.ID)
				assert.Equal(t, conv.Title, got.Title)
			},
		},
		{
			name:  "returns ErrConversationNotFound for nonexistent ID",
			setup: func(t *testing.T, s *Store) {},
			validate: func(t *testing.T, s *Store) {
				got, err := s.GetConversation("nonexistent")
				assert.Nil(t, got)
				assert.ErrorIs(t, err, ErrConversationNotFound)
			},
		},
		{
			name:  "does not return an archived conversation",
			setup: func(t *testing.T, s *Store) {},
			validate: func(t *testing.T, s *Store) {
				conv := makeConversation()
				err := s.CreateConversation(conv)
				require.NoError(t, err)

				err = s.ArchiveConversation(conv.ID, model.GetMillis())
				require.NoError(t, err)

				got, err := s.GetConversation(conv.ID)
				assert.Nil(t, got)
				assert.ErrorIs(t, err, ErrConversationNotFound)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := setupTestStore(t)

			err := s.RunMigrations()
			require.NoError(t, err)

			tt.setup(t, s)
			tt.validate(t, s)
		})
	}
}

func TestGetConversationByThreadBotUser(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(t *testing.T, s *Store)
		validate func(t *testing.T, s *Store)
	}{
		{
			name:  "returns conversation by RootPostID, BotID, and UserID",
			setup: func(t *testing.T, s *Store) {},
			validate: func(t *testing.T, s *Store) {
				userID := model.NewId()
				conv := makeConversation(func(c *Conversation) {
					c.UserID = userID
					c.RootPostID = new("post1")
					c.BotID = "bot1"
					c.Title = "Thread Conversation"
				})
				err := s.CreateConversation(conv)
				require.NoError(t, err)

				got, err := s.GetConversationByThreadBotUser("post1", "bot1", userID)
				require.NoError(t, err)
				require.NotNil(t, got)
				assert.Equal(t, conv.ID, got.ID)
				assert.Equal(t, conv.Title, got.Title)
			},
		},
		{
			name:  "returns ErrConversationNotFound for nonexistent tuple",
			setup: func(t *testing.T, s *Store) {},
			validate: func(t *testing.T, s *Store) {
				got, err := s.GetConversationByThreadBotUser("nonexistent", "nonexistent", "nonexistent")
				assert.ErrorIs(t, err, ErrConversationNotFound)
				assert.Nil(t, got)
			},
		},
		{
			name:  "does not return conversation owned by a different user",
			setup: func(t *testing.T, s *Store) {},
			validate: func(t *testing.T, s *Store) {
				ownerID := model.NewId()
				otherID := model.NewId()
				conv := makeConversation(func(c *Conversation) {
					c.UserID = ownerID
					c.RootPostID = new("post1")
					c.BotID = "bot1"
				})
				err := s.CreateConversation(conv)
				require.NoError(t, err)

				got, err := s.GetConversationByThreadBotUser("post1", "bot1", otherID)
				assert.ErrorIs(t, err, ErrConversationNotFound)
				assert.Nil(t, got)
			},
		},
		{
			name:  "does not return an archived conversation",
			setup: func(t *testing.T, s *Store) {},
			validate: func(t *testing.T, s *Store) {
				userID := model.NewId()
				conv := makeConversation(func(c *Conversation) {
					c.UserID = userID
					c.RootPostID = new("post1")
					c.BotID = "bot1"
				})
				err := s.CreateConversation(conv)
				require.NoError(t, err)

				err = s.ArchiveConversation(conv.ID, model.GetMillis())
				require.NoError(t, err)

				got, err := s.GetConversationByThreadBotUser("post1", "bot1", userID)
				assert.ErrorIs(t, err, ErrConversationNotFound)
				assert.Nil(t, got)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := setupTestStore(t)

			err := s.RunMigrations()
			require.NoError(t, err)

			tt.setup(t, s)
			tt.validate(t, s)
		})
	}
}

func TestGetConversationSummariesForUser(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(t *testing.T, s *Store)
		validate func(t *testing.T, s *Store)
	}{
		{
			name:  "returns empty slice for user with no conversations",
			setup: func(t *testing.T, s *Store) {},
			validate: func(t *testing.T, s *Store) {
				summaries, err := s.GetConversationSummariesForUser("nonexistent_user", 60, 0)
				require.NoError(t, err)
				assert.NotNil(t, summaries)
				assert.Empty(t, summaries)
			},
		},
		{
			name: "returns conversations ordered by UpdatedAt DESC",
			setup: func(t *testing.T, s *Store) {
			},
			validate: func(t *testing.T, s *Store) {
				userID := model.NewId()

				conv1 := makeConversation(func(c *Conversation) {
					c.UserID = userID
					c.Title = "Older"
					c.UpdatedAt = 1000
				})
				err := s.CreateConversation(conv1)
				require.NoError(t, err)

				conv2 := makeConversation(func(c *Conversation) {
					c.UserID = userID
					c.Title = "Newer"
					c.UpdatedAt = 2000
				})
				err = s.CreateConversation(conv2)
				require.NoError(t, err)

				summaries, err := s.GetConversationSummariesForUser(userID, 60, 0)
				require.NoError(t, err)
				require.Len(t, summaries, 2)
				assert.Equal(t, "Newer", summaries[0].Title)
				assert.Equal(t, "Older", summaries[1].Title)
			},
		},
		{
			name:  "excludes archived conversations",
			setup: func(t *testing.T, s *Store) {},
			validate: func(t *testing.T, s *Store) {
				userID := model.NewId()

				conv1 := makeConversation(func(c *Conversation) {
					c.UserID = userID
					c.Title = "Active"
				})
				err := s.CreateConversation(conv1)
				require.NoError(t, err)

				conv2 := makeConversation(func(c *Conversation) {
					c.UserID = userID
					c.Title = "Archived"
				})
				err = s.CreateConversation(conv2)
				require.NoError(t, err)

				err = s.ArchiveConversation(conv2.ID, model.GetMillis())
				require.NoError(t, err)

				summaries, err := s.GetConversationSummariesForUser(userID, 60, 0)
				require.NoError(t, err)
				require.Len(t, summaries, 1)
				assert.Equal(t, "Active", summaries[0].Title)
			},
		},
		{
			name:  "excludes conversations whose root post was deleted or removed",
			setup: func(t *testing.T, s *Store) {},
			validate: func(t *testing.T, s *Store) {
				userID := model.NewId()
				rooted := func(title, rootPostID string) {
					conv := makeConversation(func(c *Conversation) {
						c.UserID = userID
						c.Title = title
						c.RootPostID = new(rootPostID)
					})
					require.NoError(t, s.CreateConversation(conv))
				}

				livePostID, deletedPostID := model.NewId(), model.NewId()
				insertPost(t, s, livePostID, 0)
				insertPost(t, s, deletedPostID, model.GetMillis())
				rooted("Live root", livePostID)
				rooted("Deleted root", deletedPostID)
				rooted("Removed root", model.NewId())
				require.NoError(t, s.CreateConversation(makeConversation(func(c *Conversation) {
					c.UserID = userID
					c.Title = "Threadless"
				})))

				summaries, err := s.GetConversationSummariesForUser(userID, 60, 0)
				require.NoError(t, err)
				titles := make([]string, 0, len(summaries))
				for _, summary := range summaries {
					titles = append(titles, summary.Title)
				}
				assert.ElementsMatch(t, []string{"Live root", "Threadless"}, titles)
			},
		},
		{
			name:  "respects limit and offset",
			setup: func(t *testing.T, s *Store) {},
			validate: func(t *testing.T, s *Store) {
				userID := model.NewId()

				for i := range 5 {
					conv := makeConversation(func(c *Conversation) {
						c.UserID = userID
						c.UpdatedAt = int64(1000 + i)
					})
					err := s.CreateConversation(conv)
					require.NoError(t, err)
				}

				// Limit to 2
				summaries, err := s.GetConversationSummariesForUser(userID, 2, 0)
				require.NoError(t, err)
				assert.Len(t, summaries, 2)

				// Offset 2, limit 2
				summaries, err = s.GetConversationSummariesForUser(userID, 2, 2)
				require.NoError(t, err)
				assert.Len(t, summaries, 2)

				// Offset past all results
				summaries, err = s.GetConversationSummariesForUser(userID, 10, 10)
				require.NoError(t, err)
				assert.Empty(t, summaries)
			},
		},
		{
			name:  "returns correct turn count per conversation",
			setup: func(t *testing.T, s *Store) {},
			validate: func(t *testing.T, s *Store) {
				userID := model.NewId()

				conv1 := makeConversation(func(c *Conversation) {
					c.UserID = userID
					c.Title = "With Turns"
					c.UpdatedAt = 2000
				})
				err := s.CreateConversation(conv1)
				require.NoError(t, err)

				for i := 1; i <= 3; i++ {
					turn := makeTurn(conv1.ID, i)
					err = s.CreateTurn(turn)
					require.NoError(t, err)
				}

				conv2 := makeConversation(func(c *Conversation) {
					c.UserID = userID
					c.Title = "No Turns"
					c.UpdatedAt = 1000
				})
				err = s.CreateConversation(conv2)
				require.NoError(t, err)

				summaries, err := s.GetConversationSummariesForUser(userID, 60, 0)
				require.NoError(t, err)
				require.Len(t, summaries, 2)

				assert.Equal(t, "With Turns", summaries[0].Title)
				assert.Equal(t, 3, summaries[0].TurnCount)

				assert.Equal(t, "No Turns", summaries[1].Title)
				assert.Equal(t, 0, summaries[1].TurnCount)
			},
		},
		{
			name:  "only returns conversations for the specified user",
			setup: func(t *testing.T, s *Store) {},
			validate: func(t *testing.T, s *Store) {
				userA := model.NewId()
				userB := model.NewId()

				convA := makeConversation(func(c *Conversation) {
					c.UserID = userA
					c.Title = "User A Conv"
				})
				err := s.CreateConversation(convA)
				require.NoError(t, err)

				convB := makeConversation(func(c *Conversation) {
					c.UserID = userB
					c.Title = "User B Conv"
				})
				err = s.CreateConversation(convB)
				require.NoError(t, err)

				summaries, err := s.GetConversationSummariesForUser(userA, 60, 0)
				require.NoError(t, err)
				require.Len(t, summaries, 1)
				assert.Equal(t, "User A Conv", summaries[0].Title)
			},
		},
		{
			name:  "includes RootPostID and BotID in summary",
			setup: func(t *testing.T, s *Store) {},
			validate: func(t *testing.T, s *Store) {
				userID := model.NewId()
				botID := model.NewId()
				rootPostID := model.NewId()
				insertPost(t, s, rootPostID, 0)

				conv := makeConversation(func(c *Conversation) {
					c.UserID = userID
					c.BotID = botID
					c.RootPostID = new(rootPostID)
					c.Title = "Thread Conv"
				})
				err := s.CreateConversation(conv)
				require.NoError(t, err)

				summaries, err := s.GetConversationSummariesForUser(userID, 60, 0)
				require.NoError(t, err)
				require.Len(t, summaries, 1)
				assert.Equal(t, botID, summaries[0].BotID)
				require.NotNil(t, summaries[0].RootPostID)
				assert.Equal(t, rootPostID, *summaries[0].RootPostID)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := setupTestStore(t)

			err := s.RunMigrations()
			require.NoError(t, err)

			tt.setup(t, s)
			tt.validate(t, s)
		})
	}
}

func TestGetConversationSummariesForUserLastActivity(t *testing.T) {
	type convSpec struct {
		key       string
		user      string // "self" or "other"
		id        string // optional fixed ID, for tie-break cases
		updatedAt int64
		turns     []int64 // CreatedAt of each turn
		archived  bool
	}
	type wantRow struct {
		key       string
		updatedAt int64
	}

	// Fixed IDs ordered lexically so the tie-break expectation is explicit.
	lowID := "aaaaaaaaaaaaaaaaaaaaaaaaaa"
	highID := "zzzzzzzzzzzzzzzzzzzzzzzzzz"

	tests := []struct {
		name   string
		convs  []convSpec
		limit  int
		offset int
		want   []wantRow
	}{
		{
			name: "a newer turn moves an older conversation first and reports the turn time",
			convs: []convSpec{
				{key: "A", user: "self", updatedAt: 1000, turns: []int64{1000, 5000}},
				{key: "B", user: "self", updatedAt: 3000},
			},
			limit: 60,
			want:  []wantRow{{"A", 5000}, {"B", 3000}},
		},
		{
			name: "a conversation without turns reports its own UpdatedAt",
			convs: []convSpec{
				{key: "A", user: "self", updatedAt: 4000},
				{key: "B", user: "self", updatedAt: 1000, turns: []int64{2000}},
			},
			limit: 60,
			want:  []wantRow{{"A", 4000}, {"B", 2000}},
		},
		{
			name: "a turn older than UpdatedAt does not lower it",
			convs: []convSpec{
				{key: "A", user: "self", updatedAt: 3000, turns: []int64{100, 200}},
				{key: "B", user: "self", updatedAt: 2000, turns: []int64{2500}},
			},
			limit: 60,
			want:  []wantRow{{"A", 3000}, {"B", 2500}},
		},
		{
			name: "ties on last activity are ordered by ID",
			convs: []convSpec{
				{key: "high", user: "self", id: highID, updatedAt: 1000, turns: []int64{3000}},
				{key: "low", user: "self", id: lowID, updatedAt: 3000},
			},
			limit: 60,
			want:  []wantRow{{"low", 3000}, {"high", 3000}},
		},
		{
			name: "another user's conversations never appear even with newer turns",
			convs: []convSpec{
				{key: "continued", user: "self", updatedAt: 1000, turns: []int64{7000}},
				{key: "untouched", user: "self", updatedAt: 2000},
				{key: "theirs", user: "other", updatedAt: 1000, turns: []int64{9000}},
			},
			limit: 60,
			want:  []wantRow{{"continued", 7000}, {"untouched", 2000}},
		},
		{
			name: "archived conversations are excluded even with newer turns",
			convs: []convSpec{
				{key: "continued", user: "self", updatedAt: 1000, turns: []int64{7000}},
				{key: "untouched", user: "self", updatedAt: 2000},
				{key: "archived", user: "self", updatedAt: 1000, turns: []int64{9000}, archived: true},
			},
			limit: 60,
			want:  []wantRow{{"continued", 7000}, {"untouched", 2000}},
		},
		{
			name: "limit and offset apply after ordering by last activity",
			convs: []convSpec{
				{key: "A", user: "self", updatedAt: 5000},
				{key: "B", user: "self", updatedAt: 4000},
				{key: "C", user: "self", updatedAt: 1000, turns: []int64{6000}},
				{key: "D", user: "self", updatedAt: 3000},
			},
			limit:  2,
			offset: 1,
			want:   []wantRow{{"A", 5000}, {"B", 4000}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := setupTestStore(t)
			require.NoError(t, s.RunMigrations())

			users := map[string]string{"self": model.NewId(), "other": model.NewId()}
			keyByID := map[string]string{}
			for _, spec := range tt.convs {
				conv := makeConversation(func(c *Conversation) {
					if spec.id != "" {
						c.ID = spec.id
					}
					c.UserID = users[spec.user]
					c.Title = spec.key
					c.CreatedAt = spec.updatedAt
					c.UpdatedAt = spec.updatedAt
				})
				require.NoError(t, s.CreateConversation(conv))
				keyByID[conv.ID] = spec.key
				for i, createdAt := range spec.turns {
					require.NoError(t, s.CreateTurn(makeTurn(conv.ID, i+1, func(turn *Turn) {
						turn.CreatedAt = createdAt
					})))
				}
				if spec.archived {
					require.NoError(t, s.ArchiveConversation(conv.ID, spec.updatedAt))
				}
			}

			summaries, err := s.GetConversationSummariesForUser(users["self"], tt.limit, tt.offset)
			require.NoError(t, err)

			got := make([]wantRow, len(summaries))
			for i, summary := range summaries {
				got[i] = wantRow{keyByID[summary.ID], summary.UpdatedAt}
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

// createMattermostPostTables creates the columns of the Mattermost Posts and
// Channels tables that the bot DM listing joins.
func createMattermostPostTables(t *testing.T, s *Store) {
	t.Helper()
	for _, ddl := range []string{
		`CREATE TABLE Channels (Id TEXT PRIMARY KEY, Type TEXT NOT NULL, Name TEXT NOT NULL)`,
	} {
		_, err := s.db.Exec(ddl)
		require.NoError(t, err)
	}
}

func TestGetBotDMConversationSummariesForUser(t *testing.T) {
	type convSpec struct {
		key  string
		user string // "self" or "other"
		bot  string // "" for the main bot, "other" for the second one
		// rootDeleted marks the root post as deleted in Mattermost.
		rootDeleted bool
		root        string // "" for no root post, else a key of the channels map
		channelID   bool   // whether the conversation records the root's channel
		updatedAt   int64
	}

	tests := []struct {
		name  string
		convs []convSpec
		limit int
		want  []string

		// wantBots is "bot" and/or "other"; the bots with a chat in the user's DM.
		wantBots []string
	}{
		{
			name: "chats in the DM with the conversation's bot are listed",
			convs: []convSpec{
				{key: "older", user: "self", root: "botDM", channelID: true, updatedAt: 1000},
				{key: "newer", user: "self", root: "botDM", channelID: true, updatedAt: 2000},
			},
			limit:    60,
			want:     []string{"newer", "older"},
			wantBots: []string{"bot"},
		},
		{
			name: "analysis delivered into the bot DM without a channel ID is listed",
			convs: []convSpec{
				{key: "summary", user: "self", root: "botDM", updatedAt: 1000},
			},
			limit:    60,
			want:     []string{"summary"},
			wantBots: []string{"bot"},
		},
		{
			name: "channel threads are excluded with or without a channel ID",
			convs: []convSpec{
				{key: "mention", user: "self", root: "channel", channelID: true, updatedAt: 3000},
				{key: "meeting", user: "self", root: "channel", updatedAt: 2000},
				{key: "chat", user: "self", root: "botDM", channelID: true, updatedAt: 1000},
			},
			limit:    60,
			want:     []string{"chat"},
			wantBots: []string{"bot"},
		},
		{
			name: "a bot mentioned in a DM between people is excluded",
			convs: []convSpec{
				{key: "peopleDM", user: "self", root: "peopleDM", channelID: true, updatedAt: 1000},
			},
			limit:    60,
			want:     []string{},
			wantBots: []string{},
		},
		{
			name: "a thread in another bot's DM is excluded",
			convs: []convSpec{
				{key: "otherBot", user: "self", root: "otherBotDM", channelID: true, updatedAt: 1000},
			},
			limit:    60,
			want:     []string{},
			wantBots: []string{},
		},
		{
			name: "conversations without a root post are excluded",
			convs: []convSpec{
				{key: "unrooted", user: "self", updatedAt: 1000},
			},
			limit:    60,
			want:     []string{},
			wantBots: []string{},
		},
		{
			name: "another user's chat with the bot is excluded",
			convs: []convSpec{
				{key: "theirs", user: "other", root: "otherUserBotDM", channelID: true, updatedAt: 1000},
			},
			limit:    60,
			want:     []string{},
			wantBots: []string{},
		},
		{
			name: "several chats with one bot",
			convs: []convSpec{
				{key: "a", user: "self", root: "botDM", channelID: true, updatedAt: 1000},
				{key: "b", user: "self", root: "botDM", channelID: true, updatedAt: 2000},
				{key: "c", user: "self", root: "botDM", channelID: true, updatedAt: 3000},
			},
			limit:    1,
			want:     []string{"c"},
			wantBots: []string{"bot"},
		},
		{
			name: "bots with chats outside the summary page are still reported",
			convs: []convSpec{
				{key: "olderOther", user: "self", bot: "other", root: "otherBotDM", channelID: true, updatedAt: 1000},
				{key: "newer", user: "self", root: "botDM", channelID: true, updatedAt: 2000},
			},
			limit:    1,
			want:     []string{"newer"},
			wantBots: []string{"bot", "other"},
		},
		{
			name: "the limit applies after channel threads are filtered out",
			convs: []convSpec{
				{key: "mention1", user: "self", root: "channel", channelID: true, updatedAt: 3000},
				{key: "mention2", user: "self", root: "channel", channelID: true, updatedAt: 2000},
				{key: "chat", user: "self", root: "botDM", channelID: true, updatedAt: 1000},
			},
			limit:    1,
			want:     []string{"chat"},
			wantBots: []string{"bot"},
		},
		{
			name: "chats whose root post was deleted are not listed and do not count as chatted",
			convs: []convSpec{
				{key: "gone", user: "self", root: "botDM", channelID: true, updatedAt: 2000, rootDeleted: true},
				{key: "otherGone", user: "self", bot: "other", root: "otherBotDM", channelID: true, updatedAt: 1500, rootDeleted: true},
				{key: "kept", user: "self", root: "botDM", channelID: true, updatedAt: 1000},
			},
			limit:    60,
			want:     []string{"kept"},
			wantBots: []string{"bot"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := setupTestStore(t)
			require.NoError(t, s.RunMigrations())
			createMattermostPostTables(t, s)

			users := map[string]string{"self": model.NewId(), "other": model.NewId()}
			botID := model.NewId()
			otherBotID := model.NewId()
			channels := map[string]struct {
				id     string
				chType model.ChannelType
				name   string
			}{
				"botDM":          {model.NewId(), model.ChannelTypeDirect, model.GetDMNameFromIds(users["self"], botID)},
				"otherBotDM":     {model.NewId(), model.ChannelTypeDirect, model.GetDMNameFromIds(users["self"], otherBotID)},
				"otherUserBotDM": {model.NewId(), model.ChannelTypeDirect, model.GetDMNameFromIds(users["other"], botID)},
				"peopleDM":       {model.NewId(), model.ChannelTypeDirect, model.GetDMNameFromIds(users["self"], model.NewId())},
				"channel":        {model.NewId(), model.ChannelTypeOpen, "town-square"},
			}
			for _, ch := range channels {
				_, err := s.db.Exec("INSERT INTO Channels (Id, Type, Name) VALUES ($1, $2, $3)", ch.id, ch.chType, ch.name)
				require.NoError(t, err)
			}

			keyByID := map[string]string{}
			for _, spec := range tt.convs {
				conv := makeConversation(func(c *Conversation) {
					c.UserID = users[spec.user]
					c.BotID = botID
					if spec.bot == "other" {
						c.BotID = otherBotID
					}
					c.UpdatedAt = spec.updatedAt
				})
				if spec.root != "" {
					rootPostID := model.NewId()
					channelID := channels[spec.root].id
					deleteAt := int64(0)
					if spec.rootDeleted {
						deleteAt = 5000
					}
					_, err := s.db.Exec("INSERT INTO Posts (Id, ChannelId, DeleteAt) VALUES ($1, $2, $3)", rootPostID, channelID, deleteAt)
					require.NoError(t, err)
					conv.RootPostID = &rootPostID
					if spec.channelID {
						conv.ChannelID = &channelID
					}
				}
				require.NoError(t, s.CreateConversation(conv))
				keyByID[conv.ID] = spec.key
			}

			summaries, err := s.GetBotDMConversationSummariesForUser(users["self"], tt.limit, 0)
			require.NoError(t, err)
			require.NotNil(t, summaries)

			got := make([]string, len(summaries))
			for i, summary := range summaries {
				got[i] = keyByID[summary.ID]
			}
			assert.Equal(t, tt.want, got)

			wantBotIDs := []string{}
			for _, label := range tt.wantBots {
				if label == "other" {
					wantBotIDs = append(wantBotIDs, otherBotID)
				} else {
					wantBotIDs = append(wantBotIDs, botID)
				}
			}
			botIDs, err := s.GetBotDMBotIDsForUser(users["self"])
			require.NoError(t, err)
			assert.ElementsMatch(t, wantBotIDs, botIDs, "each bot is reported once, whatever the summary limit")
		})
	}
}

func TestArchiveRenameRestoreConversation(t *testing.T) {
	inThread := func(rootPostID, botID, userID string) func(*Conversation) {
		return func(c *Conversation) {
			c.RootPostID = new(rootPostID)
			c.BotID = botID
			c.UserID = userID
		}
	}

	tests := []struct {
		name     string
		validate func(t *testing.T, s *Store)
	}{
		{
			name: "archive is conditional and keeps the row and turns",
			validate: func(t *testing.T, s *Store) {
				conv := makeConversation()
				require.NoError(t, s.CreateConversation(conv))
				require.NoError(t, s.CreateTurn(makeTurn(conv.ID, 1)))
				before, err := s.GetConversation(conv.ID)
				require.NoError(t, err)

				require.NoError(t, s.ArchiveConversation(conv.ID, 1000))
				require.NoError(t, s.ArchiveConversation(conv.ID, 2000), "archiving an archived conversation succeeds")

				got, err := s.GetConversationIncludingArchived(conv.ID)
				require.NoError(t, err)
				assert.Equal(t, int64(1000), got.DeleteAt, "the first archive time is kept")
				assert.Equal(t, before.UpdatedAt, got.UpdatedAt, "archiving is not activity")

				_, err = s.GetConversation(conv.ID)
				assert.ErrorIs(t, err, ErrConversationNotFound)

				turns, err := s.GetTurnsForConversation(conv.ID)
				require.NoError(t, err)
				assert.Len(t, turns, 1)
			},
		},
		{
			name: "archive of a missing conversation changes nothing",
			validate: func(t *testing.T, s *Store) {
				missingID := model.NewId()
				require.NoError(t, s.ArchiveConversation(missingID, 1000))

				_, err := s.GetConversationIncludingArchived(missingID)
				assert.ErrorIs(t, err, ErrConversationNotFound)
			},
		},
		{
			name: "rename applies only to active conversations",
			validate: func(t *testing.T, s *Store) {
				conv := makeConversation()
				require.NoError(t, s.CreateConversation(conv))

				renamed, err := s.RenameConversation(conv.ID, "Renamed")
				require.NoError(t, err)
				assert.True(t, renamed)
				active, err := s.GetConversation(conv.ID)
				require.NoError(t, err)
				assert.Equal(t, conv.UpdatedAt, active.UpdatedAt, "a title is not activity")

				err = s.ArchiveConversation(conv.ID, 1000)
				require.NoError(t, err)

				renamed, err = s.RenameConversation(conv.ID, "After archive")
				require.NoError(t, err)
				assert.False(t, renamed)

				got, err := s.GetConversationIncludingArchived(conv.ID)
				require.NoError(t, err)
				assert.Equal(t, "Renamed", got.Title)
				assert.Equal(t, int64(1000), got.DeleteAt, "a rename must never un-archive")
			},
		},
		{
			name: "restore brings back the archived conversation once",
			validate: func(t *testing.T, s *Store) {
				rootPostID, botID, userID := model.NewId(), model.NewId(), model.NewId()
				conv := makeConversation(inThread(rootPostID, botID, userID), func(c *Conversation) { c.Title = "Kept" })
				require.NoError(t, s.CreateConversation(conv))
				err := s.ArchiveConversation(conv.ID, 1000)
				require.NoError(t, err)

				restored, err := s.RestoreConversation(conv.ID, 1000)
				require.NoError(t, err)
				assert.Equal(t, conv.ID, restored.ID)
				assert.Equal(t, "Kept", restored.Title)
				assert.Zero(t, restored.DeleteAt)
				assert.Equal(t, conv.UpdatedAt, restored.UpdatedAt, "restoring is not activity; the next turn is")

				active, err := s.GetConversationByThreadBotUser(rootPostID, botID, userID)
				require.NoError(t, err)
				assert.Equal(t, conv.ID, active.ID)

				_, err = s.RestoreConversation(conv.ID, 1000)
				assert.ErrorIs(t, err, ErrConversationNotFound, "nothing is left to restore")
				_, err = s.RestoreConversation(model.NewId(), 1000)
				assert.ErrorIs(t, err, ErrConversationNotFound)
			},
		},
		{
			name: "restore ignores a stale archive generation",
			validate: func(t *testing.T, s *Store) {
				conv := makeConversation(inThread(model.NewId(), model.NewId(), model.NewId()))
				require.NoError(t, s.CreateConversation(conv))
				require.NoError(t, s.ArchiveConversation(conv.ID, 1000))
				_, err := s.RestoreConversation(conv.ID, 1000)
				require.NoError(t, err)
				require.NoError(t, s.ArchiveConversation(conv.ID, 2000))

				_, err = s.RestoreConversation(conv.ID, 1000)
				assert.ErrorIs(t, err, ErrConversationNotFound)

				got, err := s.GetConversationIncludingArchived(conv.ID)
				require.NoError(t, err)
				assert.Equal(t, int64(2000), got.DeleteAt, "the newer archive stays")
			},
		},
		{
			name: "restore conflicts when the thread already has an active conversation",
			validate: func(t *testing.T, s *Store) {
				rootPostID, botID, userID := model.NewId(), model.NewId(), model.NewId()
				archivedConv := makeConversation(inThread(rootPostID, botID, userID))
				require.NoError(t, s.CreateConversation(archivedConv))
				err := s.ArchiveConversation(archivedConv.ID, 1000)
				require.NoError(t, err)
				activeConv := makeConversation(inThread(rootPostID, botID, userID))
				require.NoError(t, s.CreateConversation(activeConv))

				_, err = s.RestoreConversation(archivedConv.ID, 1000)
				assert.ErrorIs(t, err, ErrConversationConflict)

				got, err := s.GetConversationIncludingArchived(archivedConv.ID)
				require.NoError(t, err)
				assert.Equal(t, int64(1000), got.DeleteAt, "a failed restore leaves the archived row untouched")
			},
		},
		{
			name: "latest thread lookup prefers the active row, then the newest archive, and never writes",
			validate: func(t *testing.T, s *Store) {
				rootPostID, botID, userID := model.NewId(), model.NewId(), model.NewId()
				older := makeConversation(inThread(rootPostID, botID, userID))
				require.NoError(t, s.CreateConversation(older))
				err := s.ArchiveConversation(older.ID, 1000)
				require.NoError(t, err)
				newer := makeConversation(inThread(rootPostID, botID, userID))
				require.NoError(t, s.CreateConversation(newer))
				err = s.ArchiveConversation(newer.ID, 2000)
				require.NoError(t, err)

				got, err := s.GetLatestConversationByThreadBotUser(rootPostID, botID, userID)
				require.NoError(t, err)
				assert.Equal(t, newer.ID, got.ID)
				assert.Equal(t, int64(2000), got.DeleteAt, "the lookup must not restore")

				_, err = s.GetLatestConversationByThreadBotUser(rootPostID, botID, model.NewId())
				assert.ErrorIs(t, err, ErrConversationNotFound, "another user's thread conversation is not found")
				_, err = s.GetLatestConversationByThreadBotUser(rootPostID, model.NewId(), userID)
				assert.ErrorIs(t, err, ErrConversationNotFound)

				active := makeConversation(inThread(rootPostID, botID, userID))
				require.NoError(t, s.CreateConversation(active))
				got, err = s.GetLatestConversationByThreadBotUser(rootPostID, botID, userID)
				require.NoError(t, err)
				assert.Equal(t, active.ID, got.ID)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := setupTestStore(t)
			require.NoError(t, s.RunMigrations())
			tt.validate(t, s)
		})
	}
}

func TestSetConversationTitleIfUnset(t *testing.T) {
	tests := []struct {
		name        string
		title       string
		archived    bool
		missing     bool
		wantUpdated bool
		wantTitle   string
	}{
		{name: "sets the title of an untitled conversation", wantUpdated: true, wantTitle: "Generated"},
		{name: "keeps a title already set", title: "Set by owner", wantUpdated: false, wantTitle: "Set by owner"},
		{name: "does not title an archived conversation", archived: true, wantUpdated: false, wantTitle: ""},
		{name: "reports false for a missing conversation", missing: true, wantUpdated: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := setupTestStore(t)
			require.NoError(t, s.RunMigrations())

			conv := makeConversation(func(c *Conversation) {
				c.Title = tt.title
				c.UpdatedAt = 1000
			})
			id := model.NewId()
			if !tt.missing {
				require.NoError(t, s.CreateConversation(conv))
				id = conv.ID
				if tt.archived {
					require.NoError(t, s.ArchiveConversation(conv.ID, 1000))
				}
			}

			updated, err := s.SetConversationTitleIfUnset(id, "Generated")
			require.NoError(t, err)
			assert.Equal(t, tt.wantUpdated, updated)

			if tt.missing {
				return
			}
			var title string
			var updatedAt int64
			require.NoError(t, s.db.QueryRow("SELECT Title, UpdatedAt FROM LLM_Conversations WHERE ID = $1", id).Scan(&title, &updatedAt))
			assert.Equal(t, tt.wantTitle, title)
			assert.Equal(t, int64(1000), updatedAt, "a title is not activity")
		})
	}
}

// TestConversationActivityOrdering exercises the writes that do and do not
// count as activity for the conversation list order.
func TestConversationActivityOrdering(t *testing.T) {
	tests := []struct {
		name string
		// act runs against conversations "old" (UpdatedAt 1000) and "new"
		// (UpdatedAt 2000), both owned by the same user.
		act       func(t *testing.T, s *Store, ids map[string]string)
		wantOrder []string
		wantOld   int64
	}{
		{
			name:      "no activity keeps creation order",
			act:       func(t *testing.T, s *Store, ids map[string]string) {},
			wantOrder: []string{"new", "old"},
			wantOld:   1000,
		},
		{
			name: "a new turn moves a conversation to the top",
			act: func(t *testing.T, s *Store, ids map[string]string) {
				require.NoError(t, s.CreateTurn(makeTurn(ids["old"], 1, func(turn *Turn) { turn.CreatedAt = 5000 })))
			},
			wantOrder: []string{"old", "new"},
			wantOld:   5000,
		},
		{
			name: "an auto-sequenced turn moves a conversation to the top",
			act: func(t *testing.T, s *Store, ids map[string]string) {
				require.NoError(t, s.CreateTurnAutoSequence(makeTurn(ids["old"], 0, func(turn *Turn) { turn.CreatedAt = 5000 })))
			},
			wantOrder: []string{"old", "new"},
			wantOld:   5000,
		},
		{
			name: "a turn older than the last activity does not move it back",
			act: func(t *testing.T, s *Store, ids map[string]string) {
				require.NoError(t, s.CreateTurn(makeTurn(ids["old"], 1, func(turn *Turn) { turn.CreatedAt = 500 })))
			},
			wantOrder: []string{"new", "old"},
			wantOld:   1000,
		},
		{
			name: "a rename does not reorder",
			act: func(t *testing.T, s *Store, ids map[string]string) {
				renamed, err := s.RenameConversation(ids["old"], "Renamed")
				require.NoError(t, err)
				require.True(t, renamed)
			},
			wantOrder: []string{"new", "old"},
			wantOld:   1000,
		},
		{
			name: "archiving and restoring does not reorder",
			act: func(t *testing.T, s *Store, ids map[string]string) {
				require.NoError(t, s.ArchiveConversation(ids["old"], 9000))
				_, err := s.RestoreConversation(ids["old"], 9000)
				require.NoError(t, err)
			},
			wantOrder: []string{"new", "old"},
			wantOld:   1000,
		},
		{
			name: "a generated title does not reorder",
			act: func(t *testing.T, s *Store, ids map[string]string) {
				updated, err := s.SetConversationTitleIfUnset(ids["old"], "Generated")
				require.NoError(t, err)
				require.True(t, updated)
			},
			wantOrder: []string{"new", "old"},
			wantOld:   1000,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := setupTestStore(t)
			require.NoError(t, s.RunMigrations())

			userID := model.NewId()
			ids := map[string]string{}
			keyByID := map[string]string{}
			for key, updatedAt := range map[string]int64{"old": 1000, "new": 2000} {
				conv := makeConversation(func(c *Conversation) {
					c.UserID = userID
					c.CreatedAt = updatedAt
					c.UpdatedAt = updatedAt
				})
				require.NoError(t, s.CreateConversation(conv))
				ids[key] = conv.ID
				keyByID[conv.ID] = key
			}

			tt.act(t, s, ids)

			summaries, err := s.GetConversationSummariesForUser(userID, 60, 0)
			require.NoError(t, err)
			got := make([]string, len(summaries))
			for i, summary := range summaries {
				got[i] = keyByID[summary.ID]
				if summary.ID == ids["old"] {
					assert.Equal(t, tt.wantOld, summary.UpdatedAt)
				}
			}
			assert.Equal(t, tt.wantOrder, got)
		})
	}
}

func TestConversationPluginContext(t *testing.T) {
	s := setupTestStore(t)
	require.NoError(t, s.RunMigrations())

	rootPostID := model.NewId()
	userID := model.NewId()
	initialCtx := &PluginConversationContext{
		PluginID:             "com.mattermost.weave",
		ResourceType:         "automation_draft",
		ResourceID:           "drf_123",
		SystemPromptAppendix: "You are editing draft drf_123.",
		PreloadedMCPTools: []llm.EnabledMCPTool{
			{ServerOrigin: "plugin://com.mattermost.weave", ToolName: "weave_get_draft"},
		},
	}

	conv := makeConversation(func(c *Conversation) {
		c.UserID = userID
		c.RootPostID = &rootPostID
		c.Title = "Weave: Untitled draft"
		c.PluginContext = initialCtx
	})
	require.NoError(t, s.CreateConversation(conv))

	got, err := s.GetConversation(conv.ID)
	require.NoError(t, err)
	assert.Equal(t, "Weave: Untitled draft", got.Title)
	assert.Equal(t, initialCtx, got.PluginContext)

	byRoot, err := s.GetConversationByRootPostAndUser(rootPostID, userID)
	require.NoError(t, err)
	assert.Equal(t, conv.ID, byRoot.ID)
	assert.Equal(t, initialCtx, byRoot.PluginContext)

	_, err = s.GetConversationByRootPostAndUser(rootPostID, model.NewId())
	assert.ErrorIs(t, err, ErrConversationNotFound)

	updatedCtx := &PluginConversationContext{
		PluginID:             "com.mattermost.weave",
		ResourceType:         "automation_draft",
		ResourceID:           "drf_456",
		SystemPromptAppendix: "Updated appendix.",
	}
	require.NoError(t, s.UpdateConversationPluginContext(conv.ID, updatedCtx))

	got, err = s.GetConversation(conv.ID)
	require.NoError(t, err)
	assert.Equal(t, updatedCtx, got.PluginContext)

	require.NoError(t, s.UpdateConversationSystemPrompt(conv.ID, "custom system prompt"))
	got, err = s.GetConversation(conv.ID)
	require.NoError(t, err)
	assert.Equal(t, "custom system prompt", got.SystemPrompt)

	// Nil PluginContext round-trips as nil.
	nilConv := makeConversation()
	require.NoError(t, s.CreateConversation(nilConv))
	gotNil, err := s.GetConversation(nilConv.ID)
	require.NoError(t, err)
	assert.Nil(t, gotNil.PluginContext)

	// Archiving prevents UpdateConversationPluginContext and GetConversationByRootPostAndUser.
	require.NoError(t, s.ArchiveConversation(conv.ID, model.GetMillis()))
	assert.ErrorIs(t, s.UpdateConversationPluginContext(conv.ID, updatedCtx), ErrConversationNotFound)
	_, err = s.GetConversationByRootPostAndUser(rootPostID, userID)
	assert.ErrorIs(t, err, ErrConversationNotFound)
}
