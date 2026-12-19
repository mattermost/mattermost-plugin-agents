// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package skills

import "fmt"

// RoutineTemplateLoader expands skill templates for scheduled Routine fires.
type RoutineTemplateLoader struct {
	Store *Store
}

// GetTemplate returns a skill's name and template by ID when visible to viewerUserID
// (shared skills, or skills created by that user).
func (l *RoutineTemplateLoader) GetTemplate(id, viewerUserID string) (name, template string, err error) {
	if l == nil || l.Store == nil {
		return "", "", ErrNotFound
	}
	sk, err := l.Store.Get(id)
	if err != nil {
		return "", "", err
	}
	if !sk.IsShared && sk.CreatorID != viewerUserID {
		return "", "", fmt.Errorf("%w: skill not visible", ErrNotFound)
	}
	return sk.Name, sk.Template, nil
}

// VisibleTo reports whether skillID is usable by viewerUserID (shared or owned).
func (l *RoutineTemplateLoader) VisibleTo(skillID, viewerUserID string) error {
	_, _, err := l.GetTemplate(skillID, viewerUserID)
	return err
}
