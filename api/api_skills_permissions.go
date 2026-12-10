// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/skills"
)

// requireSkillOwnership fetches the skill by ID and verifies that the
// requesting user is its creator. Returns the skill on success, or aborts
// the request with the appropriate status code on failure.
func (a *API) requireSkillOwnership(c *gin.Context, skillID, userID string) (skills.Skill, bool) {
	skill, err := a.skillsStore.Get(skillID)
	if err != nil {
		c.AbortWithError(http.StatusNotFound, fmt.Errorf("skill not found: %w", err))
		return skills.Skill{}, false
	}

	if skill.CreatorID != userID {
		c.AbortWithError(http.StatusNotFound, errors.New("skill not found or not accessible"))
		return skills.Skill{}, false
	}

	return skill, true
}
