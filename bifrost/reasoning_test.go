// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

func TestNewAgentReasoning(t *testing.T) {
	tests := []struct {
		name       string
		service    llm.ServiceConfig
		model      string
		wantOn     bool
		wantEffort string
	}{
		{name: "Anthropic's current default model thinks", service: llm.ServiceConfig{Type: llm.ServiceTypeAnthropic, DefaultModel: "claude-sonnet-4-6"}, wantOn: true},
		{name: "a hyphenated Claude 3.5 model does not", service: llm.ServiceConfig{Type: llm.ServiceTypeAnthropic}, model: "claude-3-5-sonnet-20241022"},
		{name: "a dotted Claude 3.5 model does not", service: llm.ServiceConfig{Type: llm.ServiceTypeAnthropic}, model: "claude-3.5-sonnet"},
		{name: "a dotted Claude 3.5 Haiku does not", service: llm.ServiceConfig{Type: llm.ServiceTypeAnthropic}, model: "claude-3.5-haiku"},
		{name: "Claude 3.7 does", service: llm.ServiceConfig{Type: llm.ServiceTypeAnthropic}, model: "claude-3-7-sonnet", wantOn: true},
		{name: "a dotted Claude 3.7 does", service: llm.ServiceConfig{Type: llm.ServiceTypeAnthropic}, model: "claude-3.7-sonnet", wantOn: true},
		{name: "Claude on Azure thinks without the Responses API", service: llm.ServiceConfig{Type: llm.ServiceTypeAzure}, model: "claude-sonnet-4-6", wantOn: true},
		{name: "an older Claude on Azure does not", service: llm.ServiceConfig{Type: llm.ServiceTypeAzure}, model: "claude-3.5-sonnet"},
		{name: "a GPT reasoning model on Azure needs the Responses API", service: llm.ServiceConfig{Type: llm.ServiceTypeAzure}, model: "o3"},
		{name: "a GPT reasoning model on Azure with the Responses API", service: llm.ServiceConfig{Type: llm.ServiceTypeAzure, UseResponsesAPI: true}, model: "o3", wantOn: true, wantEffort: "medium"},
		{name: "Claude on Vertex thinks", service: llm.ServiceConfig{Type: llm.ServiceTypeVertex}, model: "claude-sonnet-4-6", wantOn: true},
		{name: "Gemini 2.5 thinks with an effort", service: llm.ServiceConfig{Type: llm.ServiceTypeGemini}, model: "gemini-2.5-pro", wantOn: true, wantEffort: "medium"},
		{name: "Gemini 2.0 does not", service: llm.ServiceConfig{Type: llm.ServiceTypeGemini}, model: "gemini-2.0-flash"},
		{name: "an unknown service type does not", service: llm.ServiceConfig{Type: "other"}, model: "anything"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enabled, effort := NewAgentReasoning(tt.service, tt.model)
			assert.Equal(t, tt.wantOn, enabled)
			assert.Equal(t, tt.wantEffort, effort)
		})
	}
}
