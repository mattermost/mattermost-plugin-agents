// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package main

import (
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/config"
	"github.com/stretchr/testify/assert"
)

func TestGenerativeUISwitchListenerInvalidatesBots(t *testing.T) {
	tests := []struct {
		name      string
		initial   bool
		updates   []config.Config
		published int
	}{
		{name: "turned on", updates: []config.Config{{EnableGenerativeUI: true}}, published: 1},
		{name: "turned off", initial: true, updates: []config.Config{{EnableGenerativeUI: false}}, published: 1},
		{name: "other setting changed", updates: []config.Config{{EnableHTMLArtifacts: true}}},
		{name: "toggled twice", updates: []config.Config{{EnableGenerativeUI: true}, {EnableGenerativeUI: false}}, published: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Container{}
			cfg.Update(&config.Config{EnableGenerativeUI: tt.initial})
			published := 0
			registerGenerativeUISwitchListener(cfg, func() { published++ })

			for _, update := range tt.updates {
				cfg.Update(&update)
			}

			assert.Equal(t, tt.published, published)
		})
	}
}
