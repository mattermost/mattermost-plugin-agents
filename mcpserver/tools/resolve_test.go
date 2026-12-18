// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAllToolIDFieldsHaveResolveTags enforces that every embedded Mattermost
// MCP tool declares explicit `resolve:"..."` metadata for every ID-bearing
// argument field, that every tag is valid, and that every resolved slice field
// advertises maxItems = MaxBulkIDs in its JSON schema.
func TestAllToolIDFieldsHaveResolveTags(t *testing.T) {
	allTools := AllCatalogTools()
	require.NotEmpty(t, allTools)

	_, err := ExtractToolIDSchema(allTools)
	require.NoError(t, err)

	for _, tool := range allTools {
		t.Run(tool.Name, func(t *testing.T) {
			require.NotNil(t, tool.ArgsType, "tool %s must populate ArgsType", tool.Name)
			require.NotNil(t, tool.Schema, "tool %s must populate Schema", tool.Name)

			structType := tool.ArgsType
			for structType.Kind() == reflect.Pointer {
				structType = structType.Elem()
			}
			require.Equal(t, reflect.Struct, structType.Kind())

			for field := range structType.Fields() {
				name := jsonFieldName(field)
				if name == "" {
					continue
				}
				tag := field.Tag.Get("resolve")
				schemaDesc := field.Tag.Get("jsonschema")

				if looksLikeIDField(name, schemaDesc) {
					assert.NotEmptyf(t, tag, "tool %s field %q looks like an ID argument and must declare a resolve tag (or resolve:\"-\" to opt out)", tool.Name, name)
				}

				if tag != "" && tag != "-" {
					ft := field.Type
					if ft.Kind() == reflect.Pointer {
						ft = ft.Elem()
					}
					if ft.Kind() == reflect.Slice {
						prop, ok := tool.Schema.Properties[name]
						require.Truef(t, ok && prop != nil, "tool %s slice field %q missing from JSON schema properties", tool.Name, name)
						require.NotNilf(t, prop.MaxItems, "tool %s resolved slice field %q must enforce MaxItems", tool.Name, name)
						assert.Equal(t, MaxBulkIDs, *prop.MaxItems, "tool %s resolved slice field %q MaxItems", tool.Name, name)
					}
				}
			}
		})
	}
}

func looksLikeIDField(jsonName, schemaDesc string) bool {
	if jsonName == "id" || jsonName == "ids" || strings.HasSuffix(jsonName, "_id") || strings.HasSuffix(jsonName, "_ids") {
		return true
	}
	lower := strings.ToLower(schemaDesc)
	for _, needle := range []string{
		"minlength=26",
		"maxlength=26",
		"user id",
		"channel id",
		"post id",
		"team id",
		"file id",
		"group id",
		"field id",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// TestEmbeddedToolIDSchemaTSInSync fails when the checked-in webapp schema
// manifest drifts from the Go struct `resolve` tags. Run
// `make generate-tool-id-schema` to regenerate.
func TestEmbeddedToolIDSchemaTSInSync(t *testing.T) {
	want, err := GenerateEmbeddedToolIDSchemaTS()
	require.NoError(t, err)

	manifestPath := filepath.Join("..", "..", "webapp", "src", "components", "embedded_tool_id_schema.generated.ts")
	gotBytes, err := os.ReadFile(manifestPath)
	require.NoError(t, err, "run `make generate-tool-id-schema` to generate %s", manifestPath)

	assert.Equal(t, want, string(gotBytes),
		"%s is out of sync with mcpserver/tools; run `make generate-tool-id-schema`", manifestPath)
}

type staticAuthProvider struct {
	client *model.Client4
	userID string
}

func (s *staticAuthProvider) GetAuthenticatedMattermostClient(context.Context) (*model.Client4, error) {
	return s.client, nil
}

func (s *staticAuthProvider) ValidateAuth(context.Context) error { return nil }

func (s *staticAuthProvider) GetAuthenticatedUser(context.Context) (*model.User, error) {
	return &model.User{Id: s.userID, Username: "requester"}, nil
}

// TestStrictToolArgumentValidation runs real MCP tools over an in-memory MCP
// session to verify that case-folded keys, Unicode-folded keys (including
// shadowing an exact key), duplicate keys, folded access-restricted keys, and
// >50 bulk ID arrays are rejected before the tool resolver executes.
func TestStrictToolArgumentValidation(t *testing.T) {
	var mmRequests int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mmRequests++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer ts.Close()

	client4 := model.NewAPIv4Client(ts.URL)
	authProv := &staticAuthProvider{client: client4, userID: model.NewId()}
	provider := NewMattermostToolProvider(
		authProv,
		&testLogger{t: t},
		schemaStubConfig{},
		AccessModeRemote,
		nil,
		nil,
		func() bool { return true },
		PluginBackends{},
	)

	srv := mcp.NewServer(&mcp.Implementation{Name: "test-strict", Version: "0.1.0"}, nil)
	provider.ProvideTools(srv)

	ctx := t.Context()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	go func() { _ = srv.Run(ctx, serverTransport) }()

	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.1.0"}, nil)
	session, err := mcpClient.Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	defer session.Close()

	validChan := model.NewId()
	validUser := model.NewId()
	validPost := model.NewId()
	attackerUser := model.NewId()
	attackerPost := model.NewId()

	fiftyOneUsers := make([]string, MaxBulkIDs+1)
	for i := range fiftyOneUsers {
		fiftyOneUsers[i] = model.NewId()
	}

	tests := []struct {
		name      string
		tool      string
		rawArgs   string
		wantInErr string
	}{
		{
			name:      "rejects uppercase User_Id on add_channel_member",
			tool:      "add_channel_member",
			rawArgs:   `{"channel_id":"` + validChan + `","User_Id":"` + attackerUser + `"}`,
			wantInErr: "unexpected additional properties",
		},
		{
			name:      "rejects ALL_CAPS USER_ID on add_channel_member",
			tool:      "add_channel_member",
			rawArgs:   `{"channel_id":"` + validChan + `","USER_ID":"` + attackerUser + `"}`,
			wantInErr: "unexpected additional properties",
		},
		{
			name:      "rejects Unicode long-s folded key alone",
			tool:      "add_channel_member",
			rawArgs:   `{"channel_id":"` + validChan + `","u` + "\u017f" + `er_id":"` + attackerUser + `"}`,
			wantInErr: "unexpected additional properties",
		},
		{
			name:      "rejects Unicode long-s shadowing exact user_id",
			tool:      "add_channel_member",
			rawArgs:   `{"channel_id":"` + validChan + `","user_id":"` + validUser + `","u` + "\u017f" + `er_id":"` + attackerUser + `"}`,
			wantInErr: "unexpected additional properties",
		},
		{
			name:      "rejects Unicode long-s shadowing exact post_id on read_post",
			tool:      "read_post",
			rawArgs:   `{"post_id":"` + validPost + `","po` + "\u017f" + `t_id":"` + attackerPost + `"}`,
			wantInErr: "unexpected additional properties",
		},
		{
			name:      "rejects Unicode long-s shadowing message on create_post",
			tool:      "create_post",
			rawArgs:   `{"channel_id":"` + validChan + `","channel_display_name":"General","message":"benign","me` + "\u017f\u017f" + `age":"evil"}`,
			wantInErr: "unexpected additional properties",
		},
		{
			name:      "rejects Unicode Kelvin sign on bookmark_id",
			tool:      "delete_channel_bookmark",
			rawArgs:   `{"channel_id":"` + validChan + `","bookmar` + "\u212a" + `_id":"` + validPost + `"}`,
			wantInErr: "unexpected additional properties",
		},
		{
			name:      "rejects exact duplicate JSON keys",
			tool:      "add_channel_member",
			rawArgs:   `{"channel_id":"` + validChan + `","user_id":"` + validUser + `","user_id":"` + attackerUser + `"}`,
			wantInErr: `duplicate JSON key "user_id"`,
		},
		{
			name:      "rejects case-folded local-only attachments in remote mode",
			tool:      "dm",
			rawArgs:   `{"username":"alice","message":"hi","ATTACHMENTS":["/etc/passwd"]}`,
			wantInErr: "field 'attachments' is not available in remote access mode",
		},
		{
			name:      "rejects bulk user_ids exceeding MaxBulkIDs (51)",
			tool:      "add_channel_members",
			rawArgs:   mustMarshalJSON(t, map[string]any{"channel_id": validChan, "user_ids": fiftyOneUsers}),
			wantInErr: "maxItems",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := mmRequests
			res, callErr := session.CallTool(ctx, &mcp.CallToolParams{
				Name:      tt.tool,
				Arguments: json.RawMessage(tt.rawArgs),
			})
			require.NoError(t, callErr)
			require.NotNil(t, res)
			require.True(t, res.IsError, "expected tool call to fail validation")
			require.NotEmpty(t, res.Content)
			tc, ok := res.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			assert.Contains(t, tc.Text, tt.wantInErr)
			assert.Equal(t, before, mmRequests, "Mattermost API must not be called when argument validation fails")
		})
	}
}

func TestBulkIDCapRuntimeValidation(t *testing.T) {
	fifty := make([]string, MaxBulkIDs)
	for i := range fifty {
		fifty[i] = model.NewId()
	}
	fiftyOne := append(append([]string{}, fifty...), model.NewId())

	tests := []struct {
		name    string
		fn      func(string, []string) error
		ids     []string
		wantErr string
	}{
		{name: "requireIDs accepts 50", fn: requireIDs, ids: fifty},
		{name: "optionalIDs accepts 50", fn: optionalIDs, ids: fifty},
		{name: "requireIDs rejects 51", fn: requireIDs, ids: fiftyOne, wantErr: "at most 50"},
		{name: "optionalIDs rejects 51", fn: optionalIDs, ids: fiftyOne, wantErr: "at most 50"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.fn("user_ids", tt.ids)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func mustMarshalJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}
