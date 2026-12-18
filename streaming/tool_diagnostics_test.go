// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package streaming

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/bifrost"
	"github.com/mattermost/mattermost-plugin-agents/v2/i18n"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStreamToPostClientErrorRedactsToolRejectionDetails(t *testing.T) {
	const (
		channelID       = "channel-id"
		badToolName     = "atlassian__listJiraAlignItems"
		rawUpstreamText = "tools.1.custom.input_schema.properties: Property keys should match pattern '^[a-zA-Z0-9_.-]{1,64}$'"
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"type":"error","error":{"type":"invalid_request_error","message":%q}}`, rawUpstreamText)
	}))
	t.Cleanup(server.Close)

	var (
		logMu       sync.Mutex
		loggedTool  string
		loggedIndex int
	)
	sc, err := bifrost.NewServiceClient(llm.ServiceConfig{
		ID:           "svc-anthropic",
		Type:         llm.ServiceTypeAnthropic,
		APIKey:       "test-key",
		APIURL:       server.URL,
		DefaultModel: "claude-sonnet-4-5",
	}, nil, bifrost.WithErrorLogger(func(msg string, keyValuePairs ...any) {
		if msg != "Provider rejected tool definition" {
			return
		}
		logMu.Lock()
		defer logMu.Unlock()
		for i := 0; i+1 < len(keyValuePairs); i += 2 {
			switch keyValuePairs[i] {
			case "tool_name":
				loggedTool, _ = keyValuePairs[i+1].(string)
			case "tool_index":
				loggedIndex, _ = keyValuePairs[i+1].(int)
			}
		}
	}))
	require.NoError(t, err)
	t.Cleanup(sc.Shutdown)

	agentLLM, err := sc.ForAgent(llm.BotConfig{ID: "bot-1", ServiceID: "svc-anthropic"})
	require.NoError(t, err)

	store := llm.NewToolStore()
	store.AddTools([]llm.Tool{
		{Name: "alpha_tool", Description: "Alpha", Schema: map[string]any{"type": "object"}},
		{Name: badToolName, Description: "List Jira Align items", Schema: map[string]any{"type": "object"}},
	})

	streamResult, err := agentLLM.ChatCompletion(context.Background(), llm.CompletionRequest{
		Posts:   []llm.Post{{Role: llm.PostRoleUser, Message: "list items"}},
		Context: &llm.Context{Tools: store},
	})
	require.NoError(t, err)

	client := &fakeStreamingClient{
		channels: map[string]*model.Channel{channelID: {Id: channelID, Type: model.ChannelTypeOpen}},
	}
	service := NewMMPostStreamService(client, i18n.Init())
	post := &model.Post{Id: "post-id", ChannelId: channelID}

	service.StreamToPost(context.Background(), streamResult, post, "en", "requester-id")

	logMu.Lock()
	gotTool, gotIndex := loggedTool, loggedIndex
	logMu.Unlock()
	assert.Equal(t, badToolName, gotTool)
	assert.Equal(t, 1, gotIndex)

	require.NotEmpty(t, client.updatedPosts)
	finalMsg := client.updatedPosts[len(client.updatedPosts)-1].Message
	assert.Contains(t, finalMsg, "Sorry! An error occurred while accessing the LLM.")
	assert.NotContains(t, finalMsg, badToolName)
	assert.NotContains(t, finalMsg, rawUpstreamText)
	assert.NotContains(t, finalMsg, "Property keys should match pattern")

	for _, ev := range client.events {
		rendered := fmt.Sprint(ev.payload)
		assert.NotContains(t, rendered, badToolName)
		assert.NotContains(t, rendered, rawUpstreamText)
		assert.NotContains(t, rendered, "Property keys should match pattern")
	}
}
