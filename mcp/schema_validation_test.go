// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFindInvalidToolSchemaPropertyKey(t *testing.T) {
	key64 := strings.Repeat("a", 64)
	key65 := strings.Repeat("a", 65)

	tests := []struct {
		name        string
		schema      any
		wantKey     string
		wantInvalid bool
	}{
		{
			name:        "nil schema is valid",
			schema:      nil,
			wantInvalid: false,
		},
		{
			name:        "empty object schema is valid",
			schema:      map[string]any{"type": "object"},
			wantInvalid: false,
		},
		{
			name: "valid characters and max length 64",
			schema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"aZ09_.-": map[string]any{"type": "string"},
					key64:     map[string]any{"type": "string"},
				},
			},
			wantInvalid: false,
		},
		{
			name: "valid nested object, items, composition, and $defs with non-property def name",
			schema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"filter": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"field_name": map[string]any{"type": "string"},
						},
					},
					"rows": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"item-id": map[string]any{"type": "integer"},
							},
						},
					},
					"choice": map[string]any{
						"anyOf": []any{
							map[string]any{
								"type":       "object",
								"properties": map[string]any{"branch.a": map[string]any{"type": "string"}},
							},
						},
					},
					"extra": map[string]any{
						"type": "object",
						"additionalProperties": map[string]any{
							"type":       "object",
							"properties": map[string]any{"value": map[string]any{"type": "string"}},
						},
					},
					"regex_map": map[string]any{
						"type": "object",
						"patternProperties": map[string]any{
							"^x-custom-[0-9]+$": map[string]any{
								"type":       "object",
								"properties": map[string]any{"ok": map[string]any{"type": "boolean"}},
							},
						},
					},
				},
				"$defs": map[string]any{
					"OData$FilterDef": map[string]any{
						"type":       "object",
						"properties": map[string]any{"valid_key": map[string]any{"type": "string"}},
					},
				},
				"definitions": map[string]any{
					"Legacy/Def": map[string]any{
						"type":       "object",
						"properties": map[string]any{"valid_key_2": map[string]any{"type": "string"}},
					},
				},
			},
			wantInvalid: false,
		},
		{
			name: "OData $filter top-level property rejected deterministically",
			schema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"$top":     map[string]any{"type": "integer"},
					"$filter":  map[string]any{"type": "string"},
					"$orderby": map[string]any{"type": "string"},
				},
			},
			wantKey:     "$filter",
			wantInvalid: true,
		},
		{
			name: "property key exceeding 64 characters rejected",
			schema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					key65: map[string]any{"type": "string"},
				},
			},
			wantKey:     key65,
			wantInvalid: true,
		},
		{
			name: "empty property key rejected",
			schema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"": map[string]any{"type": "string"},
				},
			},
			wantKey:     "",
			wantInvalid: true,
		},
		{
			name: "property key with @ or space rejected",
			schema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"@microsoft.graph.conflictBehavior": map[string]any{"type": "string"},
				},
			},
			wantKey:     "@microsoft.graph.conflictBehavior",
			wantInvalid: true,
		},
		{
			name: "invalid nested object property key rejected",
			schema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"options": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"$skip": map[string]any{"type": "integer"},
						},
					},
				},
			},
			wantKey:     "$skip",
			wantInvalid: true,
		},
		{
			name: "invalid key nested under array items rejected",
			schema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"rows": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"bad key": map[string]any{"type": "string"},
							},
						},
					},
				},
			},
			wantKey:     "bad key",
			wantInvalid: true,
		},
		{
			name: "invalid key nested under tuple items rejected",
			schema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"tuple": map[string]any{
						"type": "array",
						"items": []any{
							map[string]any{"type": "string"},
							map[string]any{
								"type":       "object",
								"properties": map[string]any{"ns:key": map[string]any{"type": "string"}},
							},
						},
					},
				},
			},
			wantKey:     "ns:key",
			wantInvalid: true,
		},
		{
			name: "invalid key nested under oneOf rejected",
			schema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"variant": map[string]any{
						"oneOf": []any{
							map[string]any{
								"type":       "object",
								"properties": map[string]any{"$select": map[string]any{"type": "string"}},
							},
						},
					},
				},
			},
			wantKey:     "$select",
			wantInvalid: true,
		},
		{
			name: "invalid property key inside $defs subschema rejected",
			schema: map[string]any{
				"type": "object",
				"$defs": map[string]any{
					"Filter": map[string]any{
						"type":       "object",
						"properties": map[string]any{"$filter": map[string]any{"type": "string"}},
					},
				},
			},
			wantKey:     "$filter",
			wantInvalid: true,
		},
		{
			name:        "json.RawMessage with invalid property rejected",
			schema:      json.RawMessage(`{"type":"object","properties":{"$top":{"type":"integer"}}}`),
			wantKey:     "$top",
			wantInvalid: true,
		},
		{
			name: "typed jsonschema.Schema with invalid property rejected",
			schema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"bad[0]": {Type: "string"},
				},
			},
			wantKey:     "bad[0]",
			wantInvalid: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotKey, gotInvalid := findInvalidToolSchemaPropertyKey(tt.schema)
			assert.Equal(t, tt.wantInvalid, gotInvalid)
			if tt.wantInvalid {
				assert.Equal(t, tt.wantKey, gotKey)
			}
		})
	}
}

type warnRecord struct {
	msg string
	kv  map[string]any
}

type recordingWarnPluginAPI struct {
	fixedPluginAPI
	mu    sync.Mutex
	kv    map[string][]byte
	warns []warnRecord
}

func (a *recordingWarnPluginAPI) KVGet(key string) ([]byte, *model.AppError) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.kv[key], nil
}

func (a *recordingWarnPluginAPI) KVSetWithOptions(key string, value []byte, _ model.PluginKVSetOptions) (bool, *model.AppError) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.kv == nil {
		a.kv = make(map[string][]byte)
	}
	a.kv[key] = append([]byte(nil), value...)
	return true, nil
}

func (a *recordingWarnPluginAPI) KVDelete(key string) *model.AppError {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.kv, key)
	return nil
}

func (a *recordingWarnPluginAPI) LogWarn(msg string, keyValuePairs ...any) {
	kv := make(map[string]any, len(keyValuePairs)/2)
	for i := 0; i+1 < len(keyValuePairs); i += 2 {
		if key, ok := keyValuePairs[i].(string); ok {
			kv[key] = keyValuePairs[i+1]
		}
	}
	a.mu.Lock()
	a.warns = append(a.warns, warnRecord{msg: msg, kv: kv})
	a.mu.Unlock()
}

func (a *recordingWarnPluginAPI) warnRecords() []warnRecord {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]warnRecord(nil), a.warns...)
}

func TestClientManagerSkipsToolsWithInvalidSchemaProperties(t *testing.T) {
	noopHandler := func(_ context.Context, _ *gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		return &gomcp.CallToolResult{Content: []gomcp.Content{&gomcp.TextContent{Text: "ok"}}}, nil
	}

	server := gomcp.NewServer(&gomcp.Implementation{Name: "atlassian", Version: "1.0"}, nil)
	server.AddTool(&gomcp.Tool{
		Name:        "listJiraAlignItems",
		Description: "List Jira Align items using OData query parameters",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"$filter":  map[string]any{"type": "string"},
				"$orderby": map[string]any{"type": "string"},
				"$select":  map[string]any{"type": "string"},
				"$skip":    map[string]any{"type": "integer"},
				"$top":     map[string]any{"type": "integer"},
			},
		},
	}, noopHandler)
	server.AddTool(&gomcp.Tool{
		Name:        "valid_nested_tool",
		Description: "Query items with valid nested filter and array schema",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"project_key": map[string]any{"type": "string"},
					},
				},
				"tags": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"label-name": map[string]any{"type": "string"},
						},
					},
				},
			},
		},
	}, noopHandler)
	server.AddTool(&gomcp.Tool{
		Name:        "bad_nested_object_tool",
		Description: "Tool with an invalid nested property key",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"options": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"$skip": map[string]any{"type": "integer"},
					},
				},
			},
		},
	}, noopHandler)
	server.AddTool(&gomcp.Tool{
		Name:        "bad_nested_items_tool",
		Description: "Tool with an invalid property key inside array items",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"rows": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"bad key": map[string]any{"type": "string"},
						},
					},
				},
			},
		},
	}, noopHandler)
	server.AddTool(&gomcp.Tool{
		Name:        "get_issue",
		Description: "Fetch a single Jira issue by key",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"issue_key": map[string]any{"type": "string"},
			},
		},
	}, noopHandler)

	httpServer, _ := startRecordingStreamableMCPServer(t, server)

	cfg := Config{
		Enabled: true,
		Servers: []ServerConfig{{
			Name:                  "Atlassian",
			Enabled:               true,
			BaseURL:               httpServer.URL,
			ServiceAccountHeaders: testServiceAccountHeaders(),
		}},
	}

	tests := []struct {
		name string
		req  CatalogRequest
	}{
		{
			name: "user catalog live discovery",
			req:  UserCatalogRequest("user-1"),
		},
		{
			name: "user catalog served from shared tools cache",
			req:  UserCatalogRequest("user-2"),
		},
		{
			name: "service account catalog",
			req:  ServiceAccountCatalogRequest("bot-1", "user-1"),
		},
	}

	api := &recordingWarnPluginAPI{kv: map[string][]byte{}}
	manager := NewClientManager(cfg, pluginapi.NewClient(api, nil).Log, pluginapi.NewClient(api, nil), nil, nil, &http.Client{}, nil, RemoteMCPAlwaysAllowed)
	t.Cleanup(manager.Close)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tools, mcpErrors := manager.GetTools(context.Background(), tt.req)
			require.Nil(t, mcpErrors)

			requireToolNames(t, tools, "atlassian__get_issue", "atlassian__valid_nested_tool")

			// Verify dynamic tool loading (search_tools) also excludes all invalid tools.
			registry := NewToolRegistry(tools)
			metaTools := NewMetaTools(registry)
			var searchTools llm.Tool
			for _, mt := range metaTools {
				if mt.Name == SearchToolsName {
					searchTools = mt
					break
				}
			}
			require.NotNil(t, searchTools.Resolver)

			for _, query := range []string{"listJiraAlignItems", "bad_nested_object_tool", "bad_nested_items_tool"} {
				raw, err := searchTools.Resolver(context.Background(), &llm.Context{}, func(args any) error {
					*(args.(*SearchToolsArgs)) = SearchToolsArgs{Query: query}
					return nil
				})
				require.NoError(t, err)
				var res SearchToolsResult
				require.NoError(t, json.Unmarshal([]byte(raw), &res))
				for _, item := range res.Tools {
					assert.NotContains(t, item.Name, query, "invalid tool %q must not appear in search_tools results", query)
				}
			}

			raw, err := searchTools.Resolver(context.Background(), &llm.Context{}, func(args any) error {
				*(args.(*SearchToolsArgs)) = SearchToolsArgs{Query: "valid_nested_tool"}
				return nil
			})
			require.NoError(t, err)
			var res SearchToolsResult
			require.NoError(t, json.Unmarshal([]byte(raw), &res))
			require.NotEmpty(t, res.Tools)
			assert.Equal(t, "atlassian__valid_nested_tool", res.Tools[0].Name)
		})
	}

	// The admin tool review lists what agents get, so an invalid tool is not
	// offered for review either.
	discovered, err := DiscoverRemoteServerTools(context.Background(), "admin-1", cfg.Servers[0], pluginapi.NewClient(api, nil).Log, nil, &http.Client{}, nil)
	require.NoError(t, err)
	discoveredNames := make([]string, 0, len(discovered))
	for _, info := range discovered {
		discoveredNames = append(discoveredNames, info.Name)
	}
	assert.Equal(t, []string{"get_issue", "valid_nested_tool"}, discoveredNames)

	// Verify Warn logs recorded userID, serverID, tool name, and offending key,
	// and that repeated catalog builds for the same user do not duplicate Warn logs.
	warnsBeforeRepeat := len(api.warnRecords())
	toolsRepeat, mcpErrorsRepeat := manager.GetTools(context.Background(), UserCatalogRequest("user-1"))
	require.Nil(t, mcpErrorsRepeat)
	requireToolNames(t, toolsRepeat, "atlassian__get_issue", "atlassian__valid_nested_tool")
	assert.Len(t, api.warnRecords(), warnsBeforeRepeat, "repeated catalog builds for the same connected client must not re-warn")

	warns := api.warnRecords()
	skippedByTool := make(map[string]warnRecord)
	for _, w := range warns {
		if w.msg == "Skipping MCP tool with invalid input schema property key" {
			if toolName, ok := w.kv["tool"].(string); ok {
				skippedByTool[toolName] = w
			}
		}
	}
	require.Len(t, skippedByTool, 3)
	assert.Equal(t, "$filter", skippedByTool["listJiraAlignItems"].kv["invalidKey"])
	assert.Equal(t, "Atlassian", skippedByTool["listJiraAlignItems"].kv["serverID"])
	assert.NotEmpty(t, skippedByTool["listJiraAlignItems"].kv["userID"])
	assert.Equal(t, "$skip", skippedByTool["bad_nested_object_tool"].kv["invalidKey"])
	assert.Equal(t, "bad key", skippedByTool["bad_nested_items_tool"].kv["invalidKey"])
}
