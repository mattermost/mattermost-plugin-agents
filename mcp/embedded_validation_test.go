// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"encoding/json"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/mattermost/mattermost/server/public/model"
	plugintest "github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCollectToolsFromSnapshots_EmbeddedToolsValidateArguments(t *testing.T) {
	mockAPI := &plugintest.API{}
	setupTestLogger(mockAPI)
	log := pluginapi.NewClient(mockAPI, nil).Log

	type addMemberArgs struct {
		ChannelID string `json:"channel_id"`
		UserID    string `json:"user_id"`
	}
	type addMembersArgs struct {
		ChannelID string   `json:"channel_id"`
		UserIDs   []string `json:"user_ids"`
	}

	addMemberSchema, err := jsonschema.For[addMemberArgs](nil)
	require.NoError(t, err)
	addMembersSchema, err := jsonschema.For[addMembersArgs](nil)
	require.NoError(t, err)
	maxBulk := 50
	addMembersSchema.Properties["user_ids"].MaxItems = &maxBulk

	embeddedClient := &Client{
		config: ServerConfig{Name: EmbeddedClientKey, BaseURL: EmbeddedClientKey},
		tools: map[string]*gomcp.Tool{
			"add_channel_member": {
				Name:        "add_channel_member",
				Description: "Add channel member",
				InputSchema: addMemberSchema,
			},
			"add_channel_members": {
				Name:        "add_channel_members",
				Description: "Add channel members",
				InputSchema: addMembersSchema,
			},
		},
	}
	remoteClient := &Client{
		config: ServerConfig{Name: "External", BaseURL: "https://mcp.example.com"},
		tools: map[string]*gomcp.Tool{
			"remote_tool": {
				Name:        "remote_tool",
				Description: "Remote tool",
				InputSchema: map[string]any{"type": "object"},
			},
		},
	}

	owner := NewUserClients("user-1", log, nil, nil, nil)
	collected := collectToolsFromSnapshots("user-1", log, []userClientSnapshot{
		{serverID: EmbeddedClientKey, client: embeddedClient, owner: owner},
		{serverID: "External", client: remoteClient, owner: owner},
	})

	var addMemberIdx, addMembersIdx, remoteIdx int
	foundMember, foundMembers, foundRemote := false, false, false
	for i, tc := range collected {
		switch {
		case tc.ServerOrigin == EmbeddedClientKey && (tc.Name == "add_channel_member" || len(tc.Name) > len("add_channel_member") && tc.Name[len(tc.Name)-len("add_channel_member"):] == "add_channel_member"):
			addMemberIdx = i
			foundMember = true
		case tc.ServerOrigin == EmbeddedClientKey && (tc.Name == "add_channel_members" || len(tc.Name) > len("add_channel_members") && tc.Name[len(tc.Name)-len("add_channel_members"):] == "add_channel_members"):
			addMembersIdx = i
			foundMembers = true
		case tc.ServerOrigin == "https://mcp.example.com":
			remoteIdx = i
			foundRemote = true
		}
	}
	require.True(t, foundMember)
	require.True(t, foundMembers)
	require.True(t, foundRemote)

	require.NotNil(t, collected[addMemberIdx].ValidateArguments, "embedded tools must wire ValidateArguments")
	require.NotNil(t, collected[addMembersIdx].ValidateArguments, "embedded tools must wire ValidateArguments")
	assert.Nil(t, collected[remoteIdx].ValidateArguments, "remote MCP tools should not attach embedded validator")

	validChan := model.NewId()
	validUser := model.NewId()
	attacker := model.NewId()

	fifty := make([]string, 50)
	for i := range fifty {
		fifty[i] = model.NewId()
	}
	fiftyOne := append(append([]string{}, fifty...), model.NewId())
	fiftyJSON, err := json.Marshal(map[string]any{"channel_id": validChan, "user_ids": fifty})
	require.NoError(t, err)
	fiftyOneJSON, err := json.Marshal(map[string]any{"channel_id": validChan, "user_ids": fiftyOne})
	require.NoError(t, err)

	tests := []struct {
		name      string
		validate  func(json.RawMessage) error
		raw       json.RawMessage
		wantError bool
	}{
		{
			name:     "accepts exact keys",
			validate: collected[addMemberIdx].ValidateArguments,
			raw:      json.RawMessage(`{"channel_id":"` + validChan + `","user_id":"` + validUser + `"}`),
		},
		{
			name:      "rejects case-folded User_Id before approval",
			validate:  collected[addMemberIdx].ValidateArguments,
			raw:       json.RawMessage(`{"channel_id":"` + validChan + `","User_Id":"` + attacker + `"}`),
			wantError: true,
		},
		{
			name:      "rejects Unicode-folded key shadowing user_id before approval",
			validate:  collected[addMemberIdx].ValidateArguments,
			raw:       json.RawMessage(`{"channel_id":"` + validChan + `","user_id":"` + validUser + `","u` + "\u017f" + `er_id":"` + attacker + `"}`),
			wantError: true,
		},
		{
			name:      "rejects duplicate keys before approval",
			validate:  collected[addMemberIdx].ValidateArguments,
			raw:       json.RawMessage(`{"channel_id":"` + validChan + `","user_id":"` + validUser + `","user_id":"` + attacker + `"}`),
			wantError: true,
		},
		{
			name:     "accepts 50 user_ids in bulk call",
			validate: collected[addMembersIdx].ValidateArguments,
			raw:      fiftyJSON,
		},
		{
			name:      "rejects 51 user_ids in bulk call before approval",
			validate:  collected[addMembersIdx].ValidateArguments,
			raw:       fiftyOneJSON,
			wantError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.validate(tt.raw)
			if tt.wantError {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}
