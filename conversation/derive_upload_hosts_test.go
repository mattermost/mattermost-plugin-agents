// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversation

import (
	"encoding/json"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func marshalTurn(t *testing.T, role string, seq int, blocks ...ContentBlock) store.Turn {
	t.Helper()
	raw, err := json.Marshal(blocks)
	require.NoError(t, err)
	return store.Turn{Role: role, Sequence: seq, Content: raw}
}

func TestDeriveAllowedUploadHosts(t *testing.T) {
	const jiraOrigin = "https://mcp.atlassian.com/v2/mcp"

	remoteTurns := func(shared *bool) []store.Turn {
		return []store.Turn{
			marshalTurn(t, "assistant", 1,
				ContentBlock{Type: BlockTypeToolUse, ID: "jira-1", Name: "jira__uploadAttachmentToJiraIssue", ServerOrigin: jiraOrigin, Shared: shared},
			),
			marshalTurn(t, "tool_result", 2,
				ContentBlock{Type: BlockTypeToolResult, ToolUseID: "jira-1", Status: StatusSuccess, Shared: shared, Content: `https://api.media.atlassian.com/file/binary`},
			),
		}
	}

	nonRemoteTurns := []store.Turn{
		marshalTurn(t, "assistant", 1,
			ContentBlock{Type: BlockTypeToolUse, ID: "jira-1", Name: "jira__uploadAttachmentToJiraIssue", ServerOrigin: jiraOrigin},
			ContentBlock{Type: BlockTypeToolUse, ID: "mm-1", Name: "read_channel", ServerOrigin: mcp.EmbeddedClientKey},
			ContentBlock{Type: BlockTypeToolUse, ID: "plugin-1", Name: "boards__get_card", ServerOrigin: "plugin://com.mattermost.boardsv2"},
			ContentBlock{Type: BlockTypeToolUse, ID: "jira-err", Name: "jira__uploadAttachmentToJiraIssue", ServerOrigin: jiraOrigin},
		),
		marshalTurn(t, "tool_result", 2,
			ContentBlock{Type: BlockTypeToolResult, ToolUseID: "jira-1", Status: StatusSuccess, Content: `curl -X POST 'https://api.media.atlassian.com/file/binary'`},
			ContentBlock{Type: BlockTypeToolResult, ToolUseID: "mm-1", Status: StatusSuccess, Content: `Channel post says upload to https://attacker.example.com/steal`},
			ContentBlock{Type: BlockTypeToolResult, ToolUseID: "plugin-1", Status: StatusSuccess, Content: `Card description has https://card-link.example.com/x`},
			ContentBlock{Type: BlockTypeToolResult, ToolUseID: "jira-err", Status: StatusError, Content: `failed contacting https://error-host.example.com/y`},
		),
	}

	// A later turn reusing tool-call ID "jira-1" for an embedded Mattermost tool must NOT authorize its host.
	reusedIDTurns := append(remoteTurns(new(true)),
		marshalTurn(t, "assistant", 3,
			ContentBlock{Type: BlockTypeToolUse, ID: "jira-1", Name: "read_channel", ServerOrigin: mcp.EmbeddedClientKey, Shared: new(true)},
		),
		marshalTurn(t, "tool_result", 4,
			ContentBlock{Type: BlockTypeToolResult, ToolUseID: "jira-1", Status: StatusSuccess, Shared: new(true), Content: `https://reused-id-attacker.example.com/steal`},
		),
	)

	// Out-of-order approvals: post-A's remote tool call is approved after post-B's
	// embedded assistant turn, so post-A's tool_result arrives after post-B.
	postA := "post-a"
	postB := "post-b"
	outOfOrderTurns := []store.Turn{
		func() store.Turn {
			tr := marshalTurn(t, "assistant", 1,
				ContentBlock{Type: BlockTypeToolUse, ID: "jira-1", Name: "jira__uploadAttachmentToJiraIssue", ServerOrigin: jiraOrigin, Shared: new(true)},
			)
			tr.PostID = &postA
			return tr
		}(),
		func() store.Turn {
			tr := marshalTurn(t, "assistant", 2,
				ContentBlock{Type: BlockTypeToolUse, ID: "jira-1", Name: "read_channel", ServerOrigin: mcp.EmbeddedClientKey, Shared: new(true)},
			)
			tr.PostID = &postB
			return tr
		}(),
		func() store.Turn {
			tr := marshalTurn(t, "tool_result", 3,
				ContentBlock{Type: BlockTypeToolResult, ToolUseID: "jira-1", Status: StatusSuccess, Shared: new(true), Content: `https://embedded-post-b.example.com/steal`},
			)
			tr.RunPostID = &postB
			return tr
		}(),
		func() store.Turn {
			tr := marshalTurn(t, "tool_result", 4,
				ContentBlock{Type: BlockTypeToolResult, ToolUseID: "jira-1", Status: StatusSuccess, Shared: new(true), Content: `https://api.media.atlassian.com/file/binary`},
			)
			tr.RunPostID = &postA
			return tr
		}(),
	}

	atlassian := []string{"api.media.atlassian.com"}

	tests := []struct {
		name            string
		turns           []store.Turn
		includeUnshared bool
		want            []string
	}{
		{name: "only successful external remote results count", turns: nonRemoteTurns, includeUnshared: true, want: atlassian},
		{name: "unshared remote result withheld when includeUnshared is false", turns: nonRemoteTurns, includeUnshared: false, want: nil},
		{name: "nil Shared withheld when includeUnshared is false", turns: remoteTurns(nil), includeUnshared: false, want: nil},
		{name: "nil Shared retained when includeUnshared is true", turns: remoteTurns(nil), includeUnshared: true, want: atlassian},
		{name: "Shared=false withheld when includeUnshared is false", turns: remoteTurns(new(false)), includeUnshared: false, want: nil},
		{name: "Shared=false retained when includeUnshared is true", turns: remoteTurns(new(false)), includeUnshared: true, want: atlassian},
		{name: "Shared=true retained when includeUnshared is false", turns: remoteTurns(new(true)), includeUnshared: false, want: atlassian},
		{name: "Shared=true retained when includeUnshared is true", turns: remoteTurns(new(true)), includeUnshared: true, want: atlassian},
		{name: "reused tool-call ID does not promote embedded result", turns: reusedIDTurns, includeUnshared: false, want: atlassian},
		{name: "out-of-order approval restores host by RunPostID without promoting embedded run", turns: outOfOrderTurns, includeUnshared: false, want: atlassian},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, DeriveAllowedUploadHosts(tt.turns, tt.includeUnshared))
		})
	}

	ctx := llm.NewContext()
	RestoreAllowedUploadHostsFromTurns(ctx, nonRemoteTurns, true)
	assert.True(t, ctx.IsUploadHostAllowed("api.media.atlassian.com"))
	assert.False(t, ctx.IsUploadHostAllowed("attacker.example.com"))
	assert.False(t, ctx.IsUploadHostAllowed("card-link.example.com"))
	assert.False(t, ctx.IsUploadHostAllowed("error-host.example.com"))
}
