// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package skills

import (
	"errors"
	"fmt"

	sq "github.com/Masterminds/squirrel"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost/server/public/model"
)

const (
	MaxSkillNameLength    = 64
	MaxSkillTemplateRunes = llm.MaxPromptTemplateRunes
)

// Skill represents a user-created skill template.
type Skill struct {
	ID          string `json:"id" db:"id"`
	CreatorID   string `json:"creator_id" db:"creatorid"`
	Name        string `json:"name" db:"name"`
	Description string `json:"description" db:"description"`
	Template    string `json:"template" db:"template"`
	IsShared    bool   `json:"is_shared" db:"isshared"`
	CreatedAt   int64  `json:"created_at" db:"createdat"`
	UpdatedAt   int64  `json:"updated_at" db:"updatedat"`
	DeletedAt   int64  `json:"deleted_at" db:"deletedat"`
}

// Validate checks that required fields are present and within limits.
func (s *Skill) Validate() error {
	if s.Name == "" {
		return fmt.Errorf("name is required")
	}
	if len([]rune(s.Name)) > MaxSkillNameLength {
		return fmt.Errorf("name must be at most %d characters", MaxSkillNameLength)
	}
	if len([]rune(s.Description)) > llm.MaxSkillDescriptionRunes {
		return fmt.Errorf("description must be at most %d characters", llm.MaxSkillDescriptionRunes)
	}
	if s.Template == "" {
		return fmt.Errorf("template is required")
	}
	if _, err := llm.ParseSimpleTemplate(s.Template); err != nil {
		return err
	}
	return nil
}

// Store provides access to the skills database tables.
type Store struct {
	db *mmapi.DBClient
}

// NewStore creates a new skills store.
func NewStore(db *mmapi.DBClient) *Store {
	return &Store{db: db}
}

// Create inserts a new skill into the database.
func (s *Store) Create(sk Skill) (Skill, error) {
	sk.ID = model.NewId()
	now := model.GetMillis()
	sk.CreatedAt = now
	sk.UpdatedAt = now
	sk.DeletedAt = 0

	_, err := s.db.ExecBuilder(s.db.Builder().
		Insert("LLM_CustomPrompts").
		Columns("ID", "CreatorID", "Name", "Description", "Template", "IsShared", "CreatedAt", "UpdatedAt", "DeletedAt").
		Values(sk.ID, sk.CreatorID, sk.Name, sk.Description, sk.Template, sk.IsShared, sk.CreatedAt, sk.UpdatedAt, sk.DeletedAt))
	if err != nil {
		return Skill{}, fmt.Errorf("failed to create skill: %w", err)
	}

	return sk, nil
}

// Get retrieves a skill by ID, excluding soft-deleted skills.
func (s *Store) Get(id string) (Skill, error) {
	var rows []Skill
	if err := s.db.DoQuery(&rows, s.db.Builder().
		Select("ID", "CreatorID", "Name", "Description", "Template", "IsShared", "CreatedAt", "UpdatedAt", "DeletedAt").
		From("LLM_CustomPrompts").
		Where(sq.Eq{"ID": id}).
		Where(sq.Eq{"DeletedAt": 0}),
	); err != nil {
		return Skill{}, fmt.Errorf("failed to get skill: %w", err)
	}

	if len(rows) == 0 {
		return Skill{}, ErrNotFound
	}

	return rows[0], nil
}

// ErrStaleUpdate is returned when a conditional update finds the skill was
// changed after the caller read it.
var ErrStaleUpdate = errors.New("skill was changed by another update")

// Update modifies an existing skill and returns the committed row. Only the
// creator can update their skill. A non-zero sk.UpdatedAt makes the update
// conditional on the stored UpdatedAt still matching it.
func (s *Store) Update(sk Skill) (Skill, error) {
	expectedUpdatedAt := sk.UpdatedAt

	query := s.db.Builder().
		Update("LLM_CustomPrompts").
		Set("Name", sk.Name).
		Set("Description", sk.Description).
		Set("Template", sk.Template).
		Set("IsShared", sk.IsShared).
		// UpdatedAt doubles as the revision, so it must change on every write.
		Set("UpdatedAt", sq.Expr("GREATEST(?, UpdatedAt + 1)", model.GetMillis())).
		Where(sq.Eq{"ID": sk.ID}).
		Where(sq.Eq{"CreatorID": sk.CreatorID}).
		Where(sq.Eq{"DeletedAt": 0}).
		Suffix("RETURNING ID, CreatorID, Name, Description, Template, IsShared, CreatedAt, UpdatedAt, DeletedAt")
	if expectedUpdatedAt != 0 {
		query = query.Where(sq.Eq{"UpdatedAt": expectedUpdatedAt})
	}

	var updated []Skill
	if err := s.db.DoQuery(&updated, query); err != nil {
		return Skill{}, fmt.Errorf("failed to update skill: %w", err)
	}

	if len(updated) == 0 {
		if expectedUpdatedAt != 0 {
			return Skill{}, ErrStaleUpdate
		}
		return Skill{}, fmt.Errorf("skill not found or not owned by user")
	}

	return updated[0], nil
}

// Delete soft-deletes a skill. Only the creator can delete their skill.
func (s *Store) Delete(id string, userID string) error {
	now := model.GetMillis()

	result, err := s.db.ExecBuilder(s.db.Builder().
		Update("LLM_CustomPrompts").
		Set("DeletedAt", now).
		Where(sq.Eq{"ID": id}).
		Where(sq.Eq{"CreatorID": userID}).
		Where(sq.Eq{"DeletedAt": 0}))
	if err != nil {
		return fmt.Errorf("failed to delete skill: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}

	if rowsAffected == 0 {
		return fmt.Errorf("skill not found or not owned by user")
	}

	return nil
}

// ListForUser returns skills visible to a user. When includeShared is true,
// the caller's own skills and shared skills from others are returned.
// When includeShared is false, only the caller's own skills are returned.
func (s *Store) ListForUser(userID string, includeShared bool) ([]Skill, error) {
	var rows []Skill
	query := s.db.Builder().
		Select("ID", "CreatorID", "Name", "Description", "Template", "IsShared", "CreatedAt", "UpdatedAt", "DeletedAt").
		From("LLM_CustomPrompts").
		Where(sq.Eq{"DeletedAt": 0})
	if includeShared {
		query = query.Where(sq.Or{
			sq.Eq{"CreatorID": userID},
			sq.Eq{"IsShared": true},
		})
	} else {
		query = query.Where(sq.Eq{"CreatorID": userID})
	}
	if err := s.db.DoQuery(&rows, query.OrderBy("Name")); err != nil {
		return nil, fmt.Errorf("failed to list skills: %w", err)
	}

	if rows == nil {
		rows = []Skill{}
	}

	return rows, nil
}

// SetPinned pins or unpins a skill for a user.
func (s *Store) SetPinned(userID, skillID string, pinned bool) error {
	if pinned {
		// Verify the skill exists, is not deleted, and is visible to the user.
		var visible []Skill
		if err := s.db.DoQuery(&visible, s.db.Builder().
			Select("ID").
			From("LLM_CustomPrompts").
			Where(sq.Eq{"ID": skillID}).
			Where(sq.Eq{"DeletedAt": 0}).
			Where(sq.Or{
				sq.Eq{"CreatorID": userID},
				sq.Eq{"IsShared": true},
			}),
		); err != nil {
			return fmt.Errorf("failed to verify skill visibility: %w", err)
		}
		if len(visible) == 0 {
			return fmt.Errorf("skill not found or not accessible")
		}

		_, err := s.db.ExecBuilder(s.db.Builder().
			Insert("LLM_CustomPromptPins").
			Columns("UserID", "PromptID").
			Values(userID, skillID).
			Suffix("ON CONFLICT (UserID, PromptID) DO NOTHING"))
		if err != nil {
			return fmt.Errorf("failed to pin skill: %w", err)
		}
	} else {
		_, err := s.db.ExecBuilder(s.db.Builder().
			Delete("LLM_CustomPromptPins").
			Where(sq.Eq{"UserID": userID}).
			Where(sq.Eq{"PromptID": skillID}))
		if err != nil {
			return fmt.Errorf("failed to unpin skill: %w", err)
		}
	}

	return nil
}

// GetPinnedIDs returns the IDs of all skills pinned by userID. When
// includeShared is false, only pins for skills created by userID are returned.
func (s *Store) GetPinnedIDs(userID string, includeShared bool) ([]string, error) {
	type pinRow struct {
		SkillID string `db:"promptid"`
	}

	query := s.db.Builder().
		Select("pin.PromptID").
		From("LLM_CustomPromptPins AS pin").
		Join("LLM_CustomPrompts AS p ON p.ID = pin.PromptID").
		Where(sq.Eq{"pin.UserID": userID}).
		Where(sq.Eq{"p.DeletedAt": 0})
	if includeShared {
		query = query.Where(sq.Or{
			sq.Eq{"p.CreatorID": userID},
			sq.Eq{"p.IsShared": true},
		})
	} else {
		query = query.Where(sq.Eq{"p.CreatorID": userID})
	}

	var rows []pinRow
	if err := s.db.DoQuery(&rows, query); err != nil {
		return nil, fmt.Errorf("failed to get pinned skill IDs: %w", err)
	}

	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.SkillID
	}

	return ids, nil
}
