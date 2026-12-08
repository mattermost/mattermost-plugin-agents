// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

func TestUnattendedProjectTurnsCannotLoadToolsTheyDropped(t *testing.T) {
	tests := []struct {
		name     string
		narrow   func(*llm.Context)
		wantKept string
		wantGone string
	}{
		{name: "always-ask tools", narrow: dropAlwaysAskTools, wantKept: "plugin__read", wantGone: "plugin__start_run"},
		{name: "everything but read-only tools", narrow: keepReadOnlyTools, wantKept: "plugin__read", wantGone: "plugin__write"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := llm.NewToolStore()
			store.SetUnloadedMCPTools([]llm.Tool{
				{Name: "plugin__read", ReadOnly: true},
				{Name: "plugin__write"},
				{Name: "plugin__start_run", AlwaysAsk: true, ReadOnly: true},
			})
			store.AddTools([]llm.Tool{{Name: "plugin__already_loaded_write"}})
			llmCtx := &llm.Context{Tools: store}

			tt.narrow(llmCtx)

			assert.True(t, store.IsUnloadedMCPTool(tt.wantKept))
			assert.False(t, store.IsUnloadedMCPTool(tt.wantGone), "search_tools and load_tool can't reach it")
			store.LoadMCPTools([]string{tt.wantGone})
			_, loaded := store.LookupTool(tt.wantGone, "")
			assert.False(t, loaded)
		})
	}
}
