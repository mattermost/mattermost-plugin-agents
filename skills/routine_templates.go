// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package skills

// RoutineTemplateLoader expands skill templates for scheduled Routine fires.
type RoutineTemplateLoader struct {
	Store *Store
}

// GetTemplate returns a skill's name and template by ID.
func (l *RoutineTemplateLoader) GetTemplate(id string) (name, template string, err error) {
	if l == nil || l.Store == nil {
		return "", "", ErrNotFound
	}
	sk, err := l.Store.Get(id)
	if err != nil {
		return "", "", err
	}
	return sk.Name, sk.Template, nil
}
