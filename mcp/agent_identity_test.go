// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/external/pluginmcp"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	gosdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestAgentIdentityFromLLMContext(t *testing.T) {
	userID, botID, convID, postID := model.NewId(), model.NewId(), model.NewId(), model.NewId()

	tests := []struct {
		name string
		ctx  *llm.Context
		want agentIdentity
	}{
		{name: "nil context"},
		{name: "no requesting user", ctx: &llm.Context{BotUserID: botID, ConversationID: convID}},
		{
			name: "no bot",
			ctx:  &llm.Context{RequestingUser: &model.User{Id: userID}, ConversationID: convID, ResponsePostID: postID},
		},
		{
			name: "malformed bot",
			ctx:  &llm.Context{RequestingUser: &model.User{Id: userID}, BotUserID: "bot-name", ConversationID: convID},
		},
		{
			name: "malformed requester",
			ctx:  &llm.Context{RequestingUser: &model.User{Id: "alice"}, BotUserID: botID},
		},
		{
			name: "full run",
			ctx:  &llm.Context{RequestingUser: &model.User{Id: userID}, BotUserID: botID, ConversationID: convID, ResponsePostID: postID},
			want: agentIdentity{userID: userID, botUserID: botID, conversationID: convID, postID: postID},
		},
		{
			name: "bridge run has no conversation or post",
			ctx:  &llm.Context{RequestingUser: &model.User{Id: userID}, BotUserID: botID},
			want: agentIdentity{userID: userID, botUserID: botID},
		},
		{
			name: "malformed conversation and post are dropped",
			ctx:  &llm.Context{RequestingUser: &model.User{Id: userID}, BotUserID: botID, ConversationID: "conv", ResponsePostID: strings.Repeat("x", 27)},
			want: agentIdentity{userID: userID, botUserID: botID},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, agentIdentityFromLLMContext(tt.ctx))
		})
	}
}

// headerCapture is the base transport under PluginServerHTTPClient; it records
// the headers each request reaches PluginHTTP with.
type headerCapture struct {
	mu      sync.Mutex
	headers []http.Header
}

func (c *headerCapture) RoundTrip(req *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.headers = append(c.headers, req.Header.Clone())
	c.mu.Unlock()
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
}

func TestPluginServerHTTPClientIdentityHeaders(t *testing.T) {
	userID, otherUserID, botID, convID, postID := model.NewId(), model.NewId(), model.NewId(), model.NewId(), model.NewId()
	spoofed := model.NewId()
	run := agentIdentity{userID: userID, botUserID: botID, conversationID: convID, postID: postID}

	tests := []struct {
		name     string
		userID   string
		source   string
		identity *agentIdentity
		want     map[string]string
	}{
		{
			name:     "agent call forwards the run identity",
			userID:   userID,
			source:   pluginmcp.CallSourceAgent,
			identity: &run,
			want: map[string]string{
				pluginmcp.UserIDHeader:         userID,
				pluginmcp.CallSourceHeader:     pluginmcp.CallSourceAgent,
				pluginmcp.AgentBotIDHeader:     botID,
				pluginmcp.ConversationIDHeader: convID,
				pluginmcp.PostIDHeader:         postID,
			},
		},
		{
			name:     "agent call without conversation or post sends the bot only",
			userID:   userID,
			source:   pluginmcp.CallSourceAgent,
			identity: &agentIdentity{userID: userID, botUserID: botID},
			want: map[string]string{
				pluginmcp.UserIDHeader:     userID,
				pluginmcp.CallSourceHeader: pluginmcp.CallSourceAgent,
				pluginmcp.AgentBotIDHeader: botID,
			},
		},
		{
			name:   "agent connection without a run sends no identity",
			userID: userID,
			source: pluginmcp.CallSourceAgent,
			want: map[string]string{
				pluginmcp.UserIDHeader:     userID,
				pluginmcp.CallSourceHeader: pluginmcp.CallSourceAgent,
			},
		},
		{
			name:     "identity derived for another user is not sent",
			userID:   otherUserID,
			source:   pluginmcp.CallSourceAgent,
			identity: &run,
			want: map[string]string{
				pluginmcp.UserIDHeader:     otherUserID,
				pluginmcp.CallSourceHeader: pluginmcp.CallSourceAgent,
			},
		},
		{
			name:     "external call never sends agent identity",
			userID:   userID,
			source:   pluginmcp.CallSourceExternal,
			identity: &run,
			want: map[string]string{
				pluginmcp.UserIDHeader:     userID,
				pluginmcp.CallSourceHeader: pluginmcp.CallSourceExternal,
			},
		},
		{
			name:     "probe sends neither user nor identity",
			source:   "",
			identity: &run,
			want:     map[string]string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			capture := &headerCapture{}
			client := PluginServerHTTPClient(capture, tt.userID, tt.source)

			ctx := context.Background()
			if tt.identity != nil {
				ctx = withAgentIdentity(ctx, *tt.identity)
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://plugin/mcp", strings.NewReader("{}"))
			require.NoError(t, err)
			// Copies already on the request are never forwarded.
			for _, header := range pluginCallHeaders {
				req.Header.Set(header, spoofed)
			}
			resp, err := client.Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()

			require.Len(t, capture.headers, 1)
			got := map[string]string{}
			for _, header := range pluginCallHeaders {
				if v := capture.headers[0].Get(header); v != "" {
					got[header] = v
				}
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

// identityRecord is what a pluginmcp tool handler sees through the getters.
type identityRecord struct {
	userID, source, botID, conversationID, postID string
}

// newIdentitySourcePlugin returns a pluginmcp server with one tool that
// records the identity getters, and an mmapi client that plays the Mattermost
// server between Agents and that plugin.
func newIdentitySourcePlugin(t *testing.T, pluginID string) (*fakePluginHTTPClient, func() []identityRecord) {
	t.Helper()
	var mu sync.Mutex
	var records []identityRecord

	source := pluginmcp.NewServer(nil, pluginmcp.Config{PluginID: pluginID, Name: "Identity", Path: "/mcp"})
	type in struct{}
	type out struct{}
	pluginmcp.AddTool(source, &gosdkmcp.Tool{Name: "whoami", Description: "records identity"},
		func(ctx context.Context, _ *gosdkmcp.CallToolRequest, _ in) (*gosdkmcp.CallToolResult, out, error) {
			mu.Lock()
			defer mu.Unlock()
			records = append(records, identityRecord{
				userID:         pluginmcp.GetUserID(ctx),
				source:         pluginmcp.GetCallSource(ctx),
				botID:          pluginmcp.GetAgentBotID(ctx),
				conversationID: pluginmcp.GetConversationID(ctx),
				postID:         pluginmcp.GetPostID(ctx),
			})
			return &gosdkmcp.CallToolResult{Content: []gosdkmcp.Content{&gosdkmcp.TextContent{Text: "ok"}}}, out{}, nil
		})

	router := &fakePluginHTTPClient{pluginHTTP: func(req *http.Request) *http.Response {
		routed := req.Clone(req.Context())
		routed.URL.Path = strings.TrimPrefix(req.URL.Path, "/"+pluginID)
		routed.Header.Set("Mattermost-Plugin-ID", "mattermost-ai")
		rec := httptest.NewRecorder()
		source.ServeHTTP(rec, routed)
		return rec.Result()
	}}
	return router, func() []identityRecord {
		mu.Lock()
		defer mu.Unlock()
		return append([]identityRecord(nil), records...)
	}
}

// TestPluginToolCallForwardsAgentIdentity runs a plugin tool through the
// ClientManager catalog, as every agent turn does, and checks what the source
// plugin's handler sees.
func TestPluginToolCallForwardsAgentIdentity(t *testing.T) {
	const pluginID = "com.example.identity"
	userID, otherUserID, botID, convID, postID := model.NewId(), model.NewId(), model.NewId(), model.NewId(), model.NewId()

	previous := otel.GetTracerProvider()
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(previous)
	})

	tests := []struct {
		name       string
		catalog    CatalogRequest
		llmContext *llm.Context
		want       identityRecord
	}{
		{
			name:    "conversation turn",
			catalog: UserCatalogRequest(userID),
			llmContext: &llm.Context{
				RequestingUser: &model.User{Id: userID},
				BotUserID:      botID,
				ConversationID: convID,
				ResponsePostID: postID,
			},
			want: identityRecord{userID: userID, source: pluginmcp.CallSourceAgent, botID: botID, conversationID: convID, postID: postID},
		},
		{
			name:    "service account agent connects plugins as the requester",
			catalog: ServiceAccountCatalogRequest(botID, userID),
			llmContext: &llm.Context{
				RequestingUser: &model.User{Id: userID},
				BotUserID:      botID,
				ConversationID: convID,
				ResponsePostID: postID,
			},
			want: identityRecord{userID: userID, source: pluginmcp.CallSourceAgent, botID: botID, conversationID: convID, postID: postID},
		},
		{
			name:       "bridge completion names only the bot",
			catalog:    UserCatalogRequest(userID),
			llmContext: &llm.Context{RequestingUser: &model.User{Id: userID}, BotUserID: botID},
			want:       identityRecord{userID: userID, source: pluginmcp.CallSourceAgent, botID: botID},
		},
		{
			name:    "context for another user sends no identity",
			catalog: UserCatalogRequest(userID),
			llmContext: &llm.Context{
				RequestingUser: &model.User{Id: otherUserID},
				BotUserID:      botID,
				ConversationID: convID,
			},
			want: identityRecord{userID: userID, source: pluginmcp.CallSourceAgent},
		},
		{
			name:       "no run context sends no identity",
			catalog:    UserCatalogRequest(userID),
			llmContext: nil,
			want:       identityRecord{userID: userID, source: pluginmcp.CallSourceAgent},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router, records := newIdentitySourcePlugin(t, pluginID)

			pluginTestAPI := &plugintest.API{}
			setupClientManagerTestAPI(t, pluginTestAPI)
			client := pluginapi.NewClient(pluginTestAPI, nil)
			m := NewClientManager(Config{IdleTimeoutMinutes: 30}, client.Log, client, nil, nil, nil, router, RemoteMCPAlwaysAllowed, nil)
			t.Cleanup(m.Close)
			m.RegisterPluginServer(PluginServerConfig{PluginID: pluginID, Name: "Identity", Path: "/mcp", Enabled: true})

			tools, mcpErrors := m.GetTools(context.Background(), tt.catalog)
			require.Nil(t, mcpErrors)
			require.Len(t, tools, 1)

			result, err := tools[0].Resolver(context.Background(), tt.llmContext, func(args any) error {
				*(args.(*map[string]any)) = map[string]any{}
				return nil
			})
			require.NoError(t, err)
			assert.Contains(t, result, "ok")

			got := records()
			require.Len(t, got, 1)
			assert.Equal(t, tt.want, got[0])

			// The call span records which identity fields were sent, never the IDs.
			var callSpan *tracetest.SpanStub
			spans := exporter.GetSpans()
			for i := range spans {
				if spans[i].Name == "mcp call tool" {
					callSpan = &spans[i]
				}
			}
			require.NotNil(t, callSpan)
			attrs := map[attribute.Key]attribute.Value{}
			for _, kv := range callSpan.Attributes {
				attrs[kv.Key] = kv.Value
				for _, id := range []string{botID, convID, postID} {
					assert.NotContains(t, kv.Value.String(), id, "span attribute %s must not carry identity IDs", kv.Key)
				}
			}
			for _, key := range []attribute.Key{telemetry.MCPIdentityBot, telemetry.MCPIdentityConversation, telemetry.MCPIdentityPost} {
				assert.Contains(t, attrs, key)
			}
			assert.Equal(t, tt.want.botID != "", attrs[telemetry.MCPIdentityBot].AsBool())
			assert.Equal(t, tt.want.conversationID != "", attrs[telemetry.MCPIdentityConversation].AsBool())
			assert.Equal(t, tt.want.postID != "", attrs[telemetry.MCPIdentityPost].AsBool())
			exporter.Reset()
		})
	}
}
