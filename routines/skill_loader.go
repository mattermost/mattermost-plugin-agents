// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package routines

// SkillStore is the subset of skills.Store needed to expand Routine skill_ids.
type SkillStore interface {
	Get(id string) (name, template string, err error)
}
