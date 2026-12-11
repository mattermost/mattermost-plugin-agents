// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package skills

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/mattermost/mattermost-plugin-agents/v2/audit"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

var (
	ErrNotFound   = errors.New("skill not found or not accessible")
	ErrForbidden  = errors.New("forbidden")
	ErrValidation = errors.New("invalid skill")
)

// Repository provides persistence for skills and pins. *Store implements it.
type Repository interface {
	Create(skill Skill) (Skill, error)
	Get(id string) (Skill, error)
	Update(skill Skill) (Skill, error)
	Delete(id, userID string) error
	ListForUser(userID string, includeShared bool) ([]Skill, error)
	SetPinned(userID, skillID string, pinned bool) error
	GetPinnedIDs(userID string) ([]string, error)
}

// BotLookup resolves an agent bot by user ID or legacy username.
// *bots.MMBots implements it directly.
type BotLookup interface {
	GetBotByIDOrUsername(botUserID, username string) *bots.Bot
}

// CreateInput holds fields for creating a skill.
type CreateInput struct {
	Name        string
	Description string
	Template    string
	IsShared    bool
}

// Patch holds optional fields for a partial skill update. Nil fields preserve
// the existing value; a zero UpdatedAt defaults to the read revision so
// concurrent edits return ErrStaleUpdate instead of clobbering omitted fields.
type Patch struct {
	Name        *string
	Description *string
	Template    *string
	IsShared    *bool
	UpdatedAt   int64
}

// Catalog owns skill CRUD, pinning, visibility, license enforcement, and
// template rendering shared by REST routes and in-process MCP tools.
type Catalog struct {
	repo           Repository
	prompts        *llm.Prompts
	pluginAPI      *pluginapi.Client
	bots           BotLookup
	licenseChecker *enterprise.LicenseChecker
}

// NewCatalog creates a Catalog backed by repo.
func NewCatalog(repo Repository, prompts *llm.Prompts, pluginAPI *pluginapi.Client, botsLookup BotLookup, licenseChecker *enterprise.LicenseChecker) *Catalog {
	return &Catalog{
		repo:           repo,
		prompts:        prompts,
		pluginAPI:      pluginAPI,
		bots:           botsLookup,
		licenseChecker: licenseChecker,
	}
}

func (c *Catalog) allowsShared() bool {
	return c.licenseChecker != nil && c.licenseChecker.Allows(enterprise.CapSharedSkills)
}

func (c *Catalog) requireShared() error {
	if c.allowsShared() {
		return nil
	}
	level := enterprise.LevelUnlicensed
	if c.licenseChecker != nil {
		level = c.licenseChecker.Level()
	}
	return enterprise.NewLicenseError(enterprise.CapSharedSkills, level)
}

// List returns skills visible to userID together with their pinned skill IDs.
func (c *Catalog) List(_ context.Context, userID string) ([]Skill, []string, error) {
	if c.repo == nil {
		return nil, nil, errors.New("skills store not configured")
	}
	list, err := c.repo.ListForUser(userID, c.allowsShared())
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list skills: %w", err)
	}
	pins, err := c.repo.GetPinnedIDs(userID)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get pinned skills: %w", err)
	}
	return list, pins, nil
}

// ListVisible returns only the skills visible to userID.
func (c *Catalog) ListVisible(_ context.Context, userID string) ([]Skill, error) {
	if c.repo == nil {
		return nil, errors.New("skills store not configured")
	}
	list, err := c.repo.ListForUser(userID, c.allowsShared())
	if err != nil {
		return nil, fmt.Errorf("failed to list skills: %w", err)
	}
	return list, nil
}

// Pins returns the skill IDs pinned by userID.
func (c *Catalog) Pins(_ context.Context, userID string) ([]string, error) {
	if c.repo == nil {
		return nil, errors.New("skills store not configured")
	}
	ids, err := c.repo.GetPinnedIDs(userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get pinned skills: %w", err)
	}
	return ids, nil
}

// Get returns a visible skill by ID and whether userID has pinned it.
func (c *Catalog) Get(_ context.Context, userID, skillID string) (Skill, bool, error) {
	if c.repo == nil {
		return Skill{}, false, errors.New("skills store not configured")
	}
	sk, err := c.repo.Get(skillID)
	if err != nil {
		return Skill{}, false, fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	if sk.CreatorID != userID {
		if !sk.IsShared {
			return Skill{}, false, ErrNotFound
		}
		if licErr := c.requireShared(); licErr != nil {
			return Skill{}, false, licErr
		}
	}
	pins, err := c.repo.GetPinnedIDs(userID)
	if err != nil {
		return Skill{}, false, fmt.Errorf("failed to get pinned skills: %w", err)
	}
	return sk, slices.Contains(pins, sk.ID), nil
}

// Create validates and creates a skill owned by userID.
func (c *Catalog) Create(ctx context.Context, userID string, input CreateInput) (Skill, error) {
	sk := Skill{
		CreatorID:   userID,
		Name:        input.Name,
		Description: input.Description,
		Template:    input.Template,
		IsShared:    input.IsShared,
	}
	if err := sk.Validate(); err != nil {
		return Skill{}, fmt.Errorf("%w: %w", ErrValidation, err)
	}
	if sk.IsShared {
		if licErr := c.requireShared(); licErr != nil {
			return Skill{}, licErr
		}
	}
	if c.repo == nil {
		return Skill{}, errors.New("skills store not configured")
	}

	created, err := c.repo.Create(sk)
	if err != nil {
		return Skill{}, fmt.Errorf("failed to create skill: %w", err)
	}

	// Audit only object ID and sharing flag — never name or template content.
	rec := audit.RecordFromContext(ctx)
	audit.AddParam(rec, "skill_id", created.ID)
	audit.AddParam(rec, "is_shared", created.IsShared)
	return created, nil
}

// RequireOwnership returns the stored skill if owned by userID, or ErrNotFound.
func (c *Catalog) RequireOwnership(skillID, userID string) (Skill, error) {
	if c.repo == nil {
		return Skill{}, errors.New("skills store not configured")
	}
	sk, err := c.repo.Get(skillID)
	if err != nil {
		return Skill{}, fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	if sk.CreatorID != userID {
		return Skill{}, ErrNotFound
	}
	return sk, nil
}

// Update replaces a skill owned by userID and returns the committed row.
func (c *Catalog) Update(ctx context.Context, userID, skillID string, sk Skill) (Skill, error) {
	rec := audit.RecordFromContext(ctx)
	audit.AddParam(rec, "skill_id", audit.TruncateID(skillID))

	existing, err := c.RequireOwnership(skillID, userID)
	if err != nil {
		return Skill{}, err
	}

	audit.AddParam(rec, "is_shared", sk.IsShared)

	sk.ID = skillID
	sk.CreatorID = userID
	if valErr := sk.Validate(); valErr != nil {
		return Skill{}, fmt.Errorf("%w: %w", ErrValidation, valErr)
	}
	if !existing.IsShared && sk.IsShared {
		if licErr := c.requireShared(); licErr != nil {
			return Skill{}, licErr
		}
	}

	updated, err := c.repo.Update(sk)
	if err != nil {
		return Skill{}, err
	}
	return updated, nil
}

// Patch applies a partial update to a skill owned by userID. When UpdatedAt is
// omitted, the revision read before patching is used so concurrent edits fail
// with ErrStaleUpdate rather than silently overwriting omitted fields.
func (c *Catalog) Patch(ctx context.Context, userID, skillID string, patch Patch) (Skill, error) {
	rec := audit.RecordFromContext(ctx)
	audit.AddParam(rec, "skill_id", audit.TruncateID(skillID))

	existing, err := c.RequireOwnership(skillID, userID)
	if err != nil {
		return Skill{}, err
	}

	proposed := existing
	if patch.Name != nil {
		proposed.Name = *patch.Name
	}
	if patch.Description != nil {
		proposed.Description = *patch.Description
	}
	if patch.Template != nil {
		proposed.Template = *patch.Template
	}
	if patch.IsShared != nil {
		proposed.IsShared = *patch.IsShared
	}
	if patch.UpdatedAt != 0 {
		proposed.UpdatedAt = patch.UpdatedAt
	} else {
		proposed.UpdatedAt = existing.UpdatedAt
	}

	return c.Update(ctx, userID, skillID, proposed)
}

// Delete soft-deletes a skill owned by userID.
func (c *Catalog) Delete(ctx context.Context, userID, skillID string) error {
	rec := audit.RecordFromContext(ctx)
	audit.AddParam(rec, "skill_id", audit.TruncateID(skillID))

	if _, err := c.RequireOwnership(skillID, userID); err != nil {
		return err
	}
	if err := c.repo.Delete(skillID, userID); err != nil {
		return fmt.Errorf("failed to delete skill: %w", err)
	}
	return nil
}

// SetPin pins or unpins a visible skill for userID.
func (c *Catalog) SetPin(_ context.Context, userID, skillID string, pinned bool) error {
	if skillID == "" {
		return fmt.Errorf("%w: skill_id is required", ErrValidation)
	}
	if c.repo == nil {
		return errors.New("skills store not configured")
	}
	if pinned {
		sk, err := c.repo.Get(skillID)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrNotFound, err)
		}
		if sk.CreatorID != userID {
			if !sk.IsShared {
				return ErrNotFound
			}
			if licErr := c.requireShared(); licErr != nil {
				return licErr
			}
		}
	}
	if err := c.repo.SetPinned(userID, skillID, pinned); err != nil {
		return fmt.Errorf("failed to set skill pin: %w", err)
	}
	return nil
}

// ResolveRenderBot resolves an optional bot ID or legacy username for Render.
func (c *Catalog) ResolveRenderBot(botID, botUsername string) (*bots.Bot, error) {
	if botID != "" && !model.IsValidId(botID) {
		return nil, fmt.Errorf("%w: invalid bot_id: must be a bot user ID", ErrValidation)
	}
	if c.bots == nil {
		return nil, nil
	}
	return c.bots.GetBotByIDOrUsername(botID, botUsername), nil
}

// Render expands a visible skill's template using whitelisted context variables.
func (c *Catalog) Render(_ context.Context, userID, skillID, channelID, botID, botUsername string) (string, error) {
	if c.repo == nil || c.prompts == nil {
		return "", errors.New("skills rendering is not configured")
	}
	bot, err := c.ResolveRenderBot(botID, botUsername)
	if err != nil {
		return "", err
	}

	sk, err := c.repo.Get(skillID)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	if sk.CreatorID != userID {
		if !sk.IsShared {
			return "", ErrNotFound
		}
		if licErr := c.requireShared(); licErr != nil {
			return "", licErr
		}
	}

	llmCtx := llm.NewContext()
	if c.pluginAPI != nil {
		user, userErr := c.pluginAPI.User.Get(userID)
		if userErr != nil {
			return "", fmt.Errorf("failed to get user: %w", userErr)
		}
		llmCtx.RequestingUser = user

		if channelID != "" {
			if !c.pluginAPI.User.HasPermissionToChannel(userID, channelID, model.PermissionReadChannel) {
				return "", fmt.Errorf("%w: user doesn't have permission to read channel", ErrForbidden)
			}
			channel, channelErr := c.pluginAPI.Channel.Get(channelID)
			if channelErr != nil {
				return "", fmt.Errorf("%w: failed to get channel: %w", ErrValidation, channelErr)
			}
			llmCtx.Channel = channel
			if channel.TeamId != "" {
				if team, teamErr := c.pluginAPI.Team.Get(channel.TeamId); teamErr == nil {
					llmCtx.Team = team
				}
			}
		}
	}

	if bot != nil && bot.GetMMBot() != nil {
		llmCtx.BotName = bot.GetMMBot().DisplayName
		llmCtx.BotUsername = bot.GetMMBot().Username
	}

	rendered, renderErr := c.prompts.FormatString(sk.Template, llmCtx.SkillVars())
	if renderErr != nil {
		return "", fmt.Errorf("failed to render skill: %w", renderErr)
	}
	return rendered, nil
}
