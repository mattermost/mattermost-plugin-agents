// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost/server/public/model"
	plugintest "github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

type fixedPluginAPI struct {
	plugintest.API
	kvGet       func(string) ([]byte, *model.AppError)
	sessionByID map[string]*model.Session
	userByID    map[string]*model.User
	channelErrs map[string]*model.AppError
}

func (f *fixedPluginAPI) LogDebug(string, ...any) {}

func (f *fixedPluginAPI) LogInfo(string, ...any) {}

func (f *fixedPluginAPI) LogWarn(string, ...any) {}

func (f *fixedPluginAPI) LogError(string, ...any) {}

func (f *fixedPluginAPI) KVGet(key string) ([]byte, *model.AppError) {
	if f.kvGet != nil {
		return f.kvGet(key)
	}
	return nil, nil
}

func (f *fixedPluginAPI) KVSet(string, []byte) *model.AppError {
	return nil
}

func (f *fixedPluginAPI) KVSetWithOptions(string, []byte, model.PluginKVSetOptions) (bool, *model.AppError) {
	return true, nil
}

func (f *fixedPluginAPI) KVDelete(string) *model.AppError {
	return nil
}

func (f *fixedPluginAPI) GetSession(sessionID string) (*model.Session, *model.AppError) {
	if f.sessionByID == nil {
		return nil, nil
	}
	return f.sessionByID[sessionID], nil
}

func (f *fixedPluginAPI) GetChannel(channelID string) (*model.Channel, *model.AppError) {
	if appErr := f.channelErrs[channelID]; appErr != nil {
		return nil, appErr
	}
	return &model.Channel{Id: channelID, Type: model.ChannelTypeOpen}, nil
}

func (f *fixedPluginAPI) GetUser(userID string) (*model.User, *model.AppError) {
	if f.userByID == nil {
		return nil, nil
	}
	return f.userByID[userID], nil
}

type fakeEmbeddedMCPServer struct {
	ctx    context.Context
	server *mcp.Server
}

func (f *fakeEmbeddedMCPServer) CreateClientTransport(_ context.Context, _ string, _ string, _ string, _ *pluginapi.Client) (*mcp.InMemoryTransport, error) {
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	go func() {
		_ = f.server.Run(f.ctx, serverTransport)
	}()
	return clientTransport, nil
}

func newTestMCPServer(pageSize int, toolNames ...string) *mcp.Server {
	return newTestMCPServerWithCapabilities(pageSize, nil, toolNames...)
}

func newTestMCPServerWithCapabilities(pageSize int, capabilities *mcp.ServerCapabilities, toolNames ...string) *mcp.Server {
	var opts *mcp.ServerOptions
	if pageSize > 0 || capabilities != nil {
		opts = &mcp.ServerOptions{
			PageSize:     pageSize,
			Capabilities: capabilities,
		}
	}
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "test-mcp-server",
		Version: "1.0.0",
	}, opts)
	for _, toolName := range toolNames {
		addTestMCPTool(server, toolName)
	}
	return server
}

func newStaticToolListMCPServer(pageSize int, toolNames ...string) *mcp.Server {
	return newTestMCPServerWithCapabilities(pageSize, &mcp.ServerCapabilities{
		Tools: &mcp.ToolCapabilities{ListChanged: false},
	}, toolNames...)
}

func newEmptyToolsMCPServer() *mcp.Server {
	return mcp.NewServer(&mcp.Implementation{
		Name:    "test-empty-mcp-server",
		Version: "1.0.0",
	}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{
			Tools: &mcp.ToolCapabilities{ListChanged: true},
		},
	})
}

func addTestMCPTool(server *mcp.Server, toolName string) {
	server.AddTool(&mcp.Tool{
		Name:        toolName,
		Description: fmt.Sprintf("Test tool %s", toolName),
		InputSchema: map[string]any{"type": "object"},
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("%s ok", toolName)}},
		}, nil
	})
}

func connectInMemoryTestSession(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	go func() {
		_ = server.Run(ctx, serverTransport)
	}()

	client := NewSDKClient(&mcp.Implementation{
		Name:    "test-client",
		Version: "1.0.0",
	}, nil)

	session, err := client.Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func startStreamableMCPServer(t *testing.T, server *mcp.Server) *httptest.Server {
	t.Helper()

	httpServer := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return server
	}, nil))
	t.Cleanup(httpServer.Close)
	return httpServer
}

// connectToolListRewritingSession connects a production-configured client to a
// real streamable MCP server fronted by a proxy that replaces the JSON-RPC
// result of every tools/list response with rawResult. Rewriting the wire bytes
// is the only way to reach these shapes: the go-sdk server refuses to emit a
// nil result, and jsonrpc2 rejects one before it reaches the transport.
func connectToolListRewritingSession(t *testing.T, rawResult string) *mcp.ClientSession {
	t.Helper()

	server := newTestMCPServer(0, "tool_1")
	upstream := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true},
	)

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqBody, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		r.Body = io.NopCloser(bytes.NewReader(reqBody))

		var jsonReq struct {
			Method string          `json:"method"`
			ID     json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(reqBody, &jsonReq)

		rec := httptest.NewRecorder()
		upstream.ServeHTTP(rec, r)
		maps.Copy(w.Header(), rec.Header())

		if jsonReq.Method != listToolsMethod {
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}

		w.Header().Del("Content-Length")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, jsonReq.ID, rawResult)
	}))
	t.Cleanup(proxy.Close)

	client := NewSDKClient(&mcp.Implementation{
		Name:    "test-client",
		Version: "1.0.0",
	}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   proxy.URL,
		HTTPClient: proxy.Client(),
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func newTestToolsCache() *ToolsCache {
	return NewToolsCache(newMockKVService(), &mockLogService{})
}

func newTestLogService() pluginapi.LogService {
	return newTestPluginAPIWithSession("").Log
}

func newTestOAuthManager() *OAuthManager {
	pluginAPI := newTestPluginAPIWithSession("")
	return NewOAuthManager(mmapi.NewClient(pluginAPI), "https://mattermost.example.com/plugins/mattermost-ai/oauth/callback", http.DefaultClient, nil)
}

func newTestPluginAPIWithSession(sessionID string) *pluginapi.Client {
	fakeAPI := &fixedPluginAPI{
		sessionByID: map[string]*model.Session{
			sessionID: {
				Id:     sessionID,
				UserId: "test-user",
				Token:  "test-token",
			},
		},
	}
	return pluginapi.NewClient(fakeAPI, nil)
}

func newTestPluginAPIForEmbeddedManager(userID, sessionID string) *pluginapi.Client {
	return newTestPluginAPIForEmbeddedUser(&model.User{Id: userID, Roles: "system_user"}, sessionID)
}

func newTestPluginAPIForEmbeddedUser(user *model.User, sessionID string) *pluginapi.Client {
	fakeAPI := &fixedPluginAPI{
		kvGet: func(key string) ([]byte, *model.AppError) {
			if key == buildEmbeddedSessionKey(user.Id) {
				return []byte(sessionID), nil
			}
			return nil, nil
		},
		sessionByID: map[string]*model.Session{
			sessionID: {
				Id:        sessionID,
				UserId:    user.Id,
				Token:     "test-token",
				ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
			},
		},
		userByID: map[string]*model.User{
			user.Id: user,
		},
	}
	return pluginapi.NewClient(fakeAPI, nil)
}

func requireToolNames(t *testing.T, tools []llm.Tool, expectedNames ...string) {
	t.Helper()

	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	require.ElementsMatch(t, expectedNames, names)
}

// TestCacheHitBehavior verifies that when tools are in cache,
// they can be retrieved and reused correctly
func TestCacheHitBehavior(t *testing.T) {
	kvAPI := newMockKVService()
	log := &mockLogService{}
	cache := NewToolsCache(kvAPI, log)

	serverID := "test_server"
	serverName := "Test MCP Server"
	serverURL := "http://localhost:8080"

	// Simulate tools that would be fetched from an MCP server
	tools := map[string]*mcp.Tool{
		"calculator": {
			Name:        "calculator",
			Description: "Performs calculations",
		},
		"weather": {
			Name:        "weather",
			Description: "Gets weather information",
		},
	}

	// Store tools in cache
	err := cache.SetTools(serverID, serverName, serverURL, tools, time.Now())
	require.NoError(t, err)

	// Retrieve from cache
	cachedTools := cache.GetTools(serverID)
	require.NotNil(t, cachedTools)
	require.Len(t, cachedTools, len(tools))

	// Verify tool details are preserved
	require.Equal(t, "calculator", cachedTools["calculator"].Name)
	require.Equal(t, "Performs calculations", cachedTools["calculator"].Description)
	require.Equal(t, "weather", cachedTools["weather"].Name)
	require.Equal(t, "Gets weather information", cachedTools["weather"].Description)
}

// TestCacheMissBehavior verifies that when tools are not in cache,
// nil is returned (indicating a cache miss)
func TestCacheMissBehavior(t *testing.T) {
	kvAPI := newMockKVService()
	log := &mockLogService{}
	cache := NewToolsCache(kvAPI, log)

	// Try to get tools for a server that doesn't exist in cache
	cachedTools := cache.GetTools("nonexistent_server")
	require.Nil(t, cachedTools, "Cache miss should return nil")
}

// TestCacheUpdateOnNewTools verifies that cache is updated when new tools are fetched
func TestCacheUpdateOnNewTools(t *testing.T) {
	kvAPI := newMockKVService()
	log := &mockLogService{}
	cache := NewToolsCache(kvAPI, log)

	serverID := "test_server"

	// Initially no tools in cache
	cachedTools := cache.GetTools(serverID)
	require.Nil(t, cachedTools)

	// Simulate fetching tools from server and updating cache
	newTools := map[string]*mcp.Tool{
		"file_read": {
			Name:        "file_read",
			Description: "Reads a file",
		},
		"file_write": {
			Name:        "file_write",
			Description: "Writes to a file",
		},
	}

	err := cache.SetTools(serverID, "File Server", "http://fileserver.com", newTools, time.Now())
	require.NoError(t, err)

	// Now tools should be in cache
	cachedTools = cache.GetTools(serverID)
	require.NotNil(t, cachedTools)
	require.Len(t, cachedTools, 2)
	require.Contains(t, cachedTools, "file_read")
	require.Contains(t, cachedTools, "file_write")
}

func TestListAllToolsCollectsPaginatedTools(t *testing.T) {
	server := newTestMCPServer(2, "tool_1", "tool_2", "tool_3", "tool_4", "tool_5")
	session := connectInMemoryTestSession(t, server)

	tools, err := listAllTools(context.Background(), session)
	require.NoError(t, err)
	require.Len(t, tools, 5)
	for _, toolName := range []string{"tool_1", "tool_2", "tool_3", "tool_4", "tool_5"} {
		require.Contains(t, tools, toolName)
	}
}

// TestListAllToolsSurvivesNilToolEntries verifies that a server returning a JSON
// null tool entry in tools/list cannot crash the process. go-sdk v1.7.0 panics on
// such entries inside ListTools (https://github.com/modelcontextprotocol/go-sdk/issues/1119);
// listAllTools must convert that into a returned error, not a panic.
func TestListAllToolsSurvivesNilToolEntries(t *testing.T) {
	server := newTestMCPServer(0, "tool_1")
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, req)
			if err != nil || method != listToolsMethod {
				return result, err
			}
			listResult, ok := result.(*mcp.ListToolsResult)
			require.True(t, ok)
			listResult.Tools = append(listResult.Tools, nil)
			return listResult, nil
		}
	})
	session := connectInMemoryTestSession(t, server)

	// Must not panic; returning an error is acceptable. If a future SDK version
	// skips nil entries instead of panicking, the valid tool must survive.
	tools, err := listAllTools(context.Background(), session)
	if err == nil {
		require.Contains(t, tools, "tool_1")
	}
}

// TestListAllToolsHandlesMalformedToolListResults pins down what a hostile
// third-party server can do to tool discovery over the wire. Every shape here
// must either yield tools or an error; none may panic the plugin.
func TestListAllToolsHandlesMalformedToolListResults(t *testing.T) {
	testCases := []struct {
		name          string
		rawResult     string
		expectedErr   bool
		expectedTools []string
	}{
		{
			// The go-sdk decodes into a preallocated ListToolsResult, so a null
			// result yields a zero value rather than a nil pointer, and nothing
			// downstream dereferences through nil.
			name:      "null result",
			rawResult: `null`,
		},
		{
			name:      "null tools array",
			rawResult: `{"tools":null}`,
		},
		{
			name:      "null tool entry",
			rawResult: `{"tools":[null]}`,
		},
		{
			name:          "null tool entry alongside a real tool",
			rawResult:     `{"tools":[null,{"name":"tool_1","description":"d","inputSchema":{"type":"object"}}]}`,
			expectedTools: []string{"tool_1"},
		},
		{
			name:        "result of the wrong JSON type",
			rawResult:   `"not-an-object"`,
			expectedErr: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			session := connectToolListRewritingSession(t, tc.rawResult)

			var tools map[string]*mcp.Tool
			var err error
			require.NotPanics(t, func() {
				tools, err = listAllTools(context.Background(), session)
			})

			if tc.expectedErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Len(t, tools, len(tc.expectedTools))
			for _, toolName := range tc.expectedTools {
				require.Contains(t, tools, toolName)
			}
		})
	}
}

func TestNewClientDiscoversPaginatedRemoteTools(t *testing.T) {
	server := newTestMCPServer(2, "tool_1", "tool_2", "tool_3", "tool_4", "tool_5")
	httpServer := startStreamableMCPServer(t, server)
	cache := newTestToolsCache()

	client, err := NewClient(context.Background(), "user-id", ServerConfig{
		Name:    "paged",
		BaseURL: httpServer.URL,
		Enabled: true,
	}, newTestLogService(), newTestOAuthManager(), httpServer.Client(), cache, false)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	require.Len(t, client.Tools(), 5)
	cachedTools := cache.GetTools("paged")
	require.Len(t, cachedTools, 5)
	for _, toolName := range []string{"tool_1", "tool_2", "tool_3", "tool_4", "tool_5"} {
		require.Contains(t, client.Tools(), toolName)
		require.Contains(t, cachedTools, toolName)
	}
}

func TestNewClientDoesNotOpenStandaloneSSE(t *testing.T) {
	var getCalls atomic.Int32
	server := newTestMCPServer(0, "tool_1")
	streamableHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return server
	}, nil)
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			getCalls.Add(1)
		}
		streamableHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(httpServer.Close)

	client, err := NewClient(context.Background(), "user-id", ServerConfig{
		Name:    "remote",
		BaseURL: httpServer.URL,
		Enabled: true,
	}, newTestLogService(), newTestOAuthManager(), httpServer.Client(), newTestToolsCache(), false)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	require.Contains(t, client.Tools(), "tool_1")
	require.Zero(t, getCalls.Load())
}

func TestRemoteReconnectRefreshesToolCatalog(t *testing.T) {
	server := newTestMCPServer(0, "tool_1")
	httpServer := startStreamableMCPServer(t, server)
	cache := newTestToolsCache()

	client, err := NewClient(context.Background(), "user-id", ServerConfig{
		Name:    "remote",
		BaseURL: httpServer.URL,
		Enabled: true,
	}, newTestLogService(), newTestOAuthManager(), httpServer.Client(), cache, false)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	require.Len(t, client.Tools(), 1)

	addTestMCPTool(server, "new_tool")
	require.NoError(t, client.session.Close())

	result, err := client.CallTool(context.Background(), "tool_1", map[string]any{})
	require.NoError(t, err)
	require.Contains(t, result, "tool_1 ok")
	require.Contains(t, client.Tools(), "new_tool")
	require.Len(t, client.Tools(), 2)
	require.Len(t, cache.GetTools("remote"), 2)
}

func TestNewClientUsesCacheWithoutPaginationCall(t *testing.T) {
	var listCalls atomic.Int32
	server := newStaticToolListMCPServer(2, "server_tool")
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == listToolsMethod {
				listCalls.Add(1)
			}
			return next(ctx, method, req)
		}
	})
	httpServer := startStreamableMCPServer(t, server)
	cache := newTestToolsCache()
	cfg := ServerConfig{
		Name:    "paged",
		BaseURL: httpServer.URL,
		Enabled: true,
		Headers: map[string]string{"Authorization": "Bearer shared-admin-token"},
	}
	first, err := NewClient(t.Context(), "first-user", cfg, newTestLogService(), newTestOAuthManager(), httpServer.Client(), cache, false)
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.Close() })
	require.Equal(t, int32(1), listCalls.Load())

	client, err := NewClient(t.Context(), "second-user", cfg, newTestLogService(), newTestOAuthManager(), httpServer.Client(), cache, false)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	require.Equal(t, int32(1), listCalls.Load())
	require.Equal(t, first.Tools(), client.Tools())
}

func TestNewClientKeepsOAuthToolsPrivate(t *testing.T) {
	for _, tc := range []struct {
		name         string
		trustID      string
		clientID     string
		forceRefresh bool
	}{
		{name: "first dynamic sign-in"},
		{name: "dynamic sign-in after trust reset", trustID: "new-trust"},
		{name: "dynamic sign-in with forced refresh", forceRefresh: true},
		{name: "static client", clientID: "static-client"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newTestMCPServerWithCapabilities(0, &mcp.ServerCapabilities{
				Tools: &mcp.ToolCapabilities{ListChanged: true},
			}, "private_tool")
			public := newStaticToolListMCPServer(0, "old_tool")
			httpServer := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
				if r.Header.Get("Authorization") == "Bearer personal-token" {
					return server
				}
				return public
			}, nil))
			t.Cleanup(httpServer.Close)
			cfg := ServerConfig{Name: "Docs", BaseURL: httpServer.URL, Enabled: true}
			manager, kv := newStatefulKVManager(t, nil, httpServer.Client())
			cache := newTestToolsCache()
			_, err := DiscoverRemoteServerTools(t.Context(), "bob", cfg, newTestLogService(), manager, httpServer.Client(), cache)
			require.NoError(t, err)
			stale := cache.GetTools(cfg.Name)
			require.Contains(t, stale, "old_tool")

			cfg.ClientID = tc.clientID
			cfg.OAuthTrustID = tc.trustID
			grant := boundTestEnvelope(httpServer.URL, &oauth2.Token{AccessToken: "personal-token"})
			grant.OAuthTrustID = tc.trustID
			kv.putEnvelope(t, "alice", cfg.Name, grant)

			client, err := NewClient(t.Context(), "alice", cfg, newTestLogService(), manager, httpServer.Client(), cache, tc.forceRefresh)
			require.NoError(t, err)
			t.Cleanup(func() { _ = client.Close() })
			require.Contains(t, client.Tools(), "private_tool")
			require.NotContains(t, client.Tools(), "old_tool")
			require.Equal(t, stale, cache.GetTools(cfg.Name))

			addTestMCPTool(server, "new_private_tool")
			require.NoError(t, client.session.Close())
			_, err = client.CallTool(t.Context(), "private_tool", nil)
			require.NoError(t, err)
			require.Contains(t, client.Tools(), "new_private_tool")
			require.Equal(t, stale, cache.GetTools(cfg.Name))
		})
	}
}

func TestAnonymousDiscoveryIgnoresLegacyOAuthCatalog(t *testing.T) {
	httpServer := startStreamableMCPServer(t, newStaticToolListMCPServer(0, "public_tool"))
	cfg := ServerConfig{Name: "Docs", BaseURL: httpServer.URL, Enabled: true}
	kv := newMockKVService()
	cache := NewToolsCache(kv, &mockLogService{})
	_, err := kv.Set("mcp_tools_cache_v1_"+cfg.Name, CachedTools{
		ServerName: cfg.Name,
		ServerURL:  cfg.BaseURL,
		Timestamp:  time.Now(),
		Tools:      map[string]*mcp.Tool{"private_tool": {Name: "private_tool"}},
	})
	require.NoError(t, err)

	tools, err := DiscoverRemoteServerTools(t.Context(), "bob", cfg, newTestLogService(), newTestOAuthManager(), httpServer.Client(), cache)
	require.NoError(t, err)
	require.Len(t, tools, 1)
	require.Equal(t, "public_tool", tools[0].Name)
}

func TestNewClientDoesNotCachePartialPaginationOnError(t *testing.T) {
	server := newTestMCPServer(2, "tool_1", "tool_2", "tool_3")
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == listToolsMethod {
				if params, ok := req.GetParams().(*mcp.ListToolsParams); ok && params.Cursor != "" {
					return nil, fmt.Errorf("page 2 failed")
				}
			}
			return next(ctx, method, req)
		}
	})
	httpServer := startStreamableMCPServer(t, server)
	cache := newTestToolsCache()

	client, err := NewClient(context.Background(), "user-id", ServerConfig{
		Name:    "paged",
		BaseURL: httpServer.URL,
		Enabled: true,
	}, newTestLogService(), newTestOAuthManager(), httpServer.Client(), cache, false)
	require.Error(t, err)
	require.Nil(t, client)
	require.Nil(t, cache.GetTools("paged"))
}

func TestRemoteConnectionHeaders(t *testing.T) {
	adminHeaders := map[string]string{"X-Admin": "admin-value"}
	saHeaders := map[string]string{"Authorization": "Bearer service-account-pat"}

	testCases := []struct {
		name            string
		userID          string
		serverConfig    ServerConfig
		serviceAccount  bool
		expectedHeaders map[string]string
	}{
		{
			name:            "user mode ignores service account headers",
			userID:          "user-1",
			serverConfig:    ServerConfig{Name: "srv", Headers: adminHeaders, ServiceAccountHeaders: saHeaders},
			expectedHeaders: map[string]string{MMUserIDHeader: "user-1", "X-Admin": "admin-value"},
		},
		{
			name:   "service account headers layer on top of the bot ID and admin headers",
			userID: "bot-1",
			serverConfig: ServerConfig{
				Name:                  "srv",
				Headers:               map[string]string{"X-Admin": "admin-value", "Authorization": "Bearer admin"},
				ServiceAccountHeaders: saHeaders,
			},
			serviceAccount: true,
			expectedHeaders: map[string]string{
				MMUserIDHeader:  "bot-1",
				"X-Admin":       "admin-value",
				"Authorization": "Bearer service-account-pat",
			},
		},
		{
			// A blank header name or value must never reach the wire: net/http rejects the whole request.
			name:   "service account mode keeps valid headers alongside blank ones",
			userID: "bot-1",
			serverConfig: ServerConfig{
				Name:    "srv",
				Headers: adminHeaders,
				ServiceAccountHeaders: map[string]string{
					"":              "",
					"X-Token":       "",
					"Authorization": "Bearer service-account-pat",
				},
			},
			serviceAccount: true,
			expectedHeaders: map[string]string{
				MMUserIDHeader:  "bot-1",
				"X-Admin":       "admin-value",
				"Authorization": "Bearer service-account-pat",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expectedHeaders, remoteConnectionHeaders(tc.userID, tc.serverConfig, tc.serviceAccount))
		})
	}
}

func TestNewClientErrorsOnEmptyRemoteToolCatalog(t *testing.T) {
	server := newEmptyToolsMCPServer()
	httpServer := startStreamableMCPServer(t, server)
	cache := newTestToolsCache()

	client, err := NewClient(context.Background(), "user-id", ServerConfig{
		Name:    "empty",
		BaseURL: httpServer.URL,
		Enabled: true,
	}, newTestLogService(), newTestOAuthManager(), httpServer.Client(), cache, false)
	require.Error(t, err)
	require.Nil(t, client)
	require.Contains(t, err.Error(), "no tools found")
	require.Nil(t, cache.GetTools("empty"))
}
