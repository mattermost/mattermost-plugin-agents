// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bots

import (
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/stretchr/testify/assert"
)

func TestDefaultEnabledNativeTools(t *testing.T) {
	webSearch := []string{llm.NativeToolWebSearch}

	tests := []struct {
		name     string
		service  llm.ServiceConfig
		licensed bool
		want     []string
	}{
		{name: "openai licensed", service: llm.ServiceConfig{Type: llm.ServiceTypeOpenAI}, licensed: true, want: webSearch},
		{name: "anthropic licensed", service: llm.ServiceConfig{Type: llm.ServiceTypeAnthropic}, licensed: true, want: webSearch},
		{name: "gemini licensed", service: llm.ServiceConfig{Type: llm.ServiceTypeGemini}, licensed: true, want: webSearch},
		{name: "vertex licensed", service: llm.ServiceConfig{Type: llm.ServiceTypeVertex}, licensed: true, want: webSearch},
		{name: "azure with responses api", service: llm.ServiceConfig{Type: llm.ServiceTypeAzure, UseResponsesAPI: true}, licensed: true, want: webSearch},
		{name: "openai compatible with responses api", service: llm.ServiceConfig{Type: llm.ServiceTypeOpenAICompatible, UseResponsesAPI: true}, licensed: true, want: webSearch},
		{name: "azure without responses api", service: llm.ServiceConfig{Type: llm.ServiceTypeAzure}, licensed: true},
		{name: "openai compatible without responses api", service: llm.ServiceConfig{Type: llm.ServiceTypeOpenAICompatible}, licensed: true},
		{name: "north has no native tools", service: llm.ServiceConfig{Type: llm.ServiceTypeNorth}, licensed: true},
		{name: "bedrock has no native tools", service: llm.ServiceConfig{Type: llm.ServiceTypeBedrock}, licensed: true},
		{name: "unknown service type", service: llm.ServiceConfig{}, licensed: true},
		{name: "openai unlicensed", service: llm.ServiceConfig{Type: llm.ServiceTypeOpenAI}},
		{name: "anthropic unlicensed", service: llm.ServiceConfig{Type: llm.ServiceTypeAnthropic}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, DefaultEnabledNativeTools(tc.service, tc.licensed))
		})
	}
}
