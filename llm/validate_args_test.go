// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package llm

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type sampleStrictArgs struct {
	UserID    string   `json:"user_id"`
	ChannelID string   `json:"channel_id"`
	UserIDs   []string `json:"user_ids,omitempty"`
	Nested    *struct {
		PostID string `json:"post_id"`
	} `json:"nested,omitempty"`
}

func TestValidateJSONArguments(t *testing.T) {
	schema, err := jsonschema.For[sampleStrictArgs](nil)
	require.NoError(t, err)
	maxItems := 2
	schema.Properties["user_ids"].MaxItems = &maxItems

	resolved, err := CompileArgumentSchema(schema)
	require.NoError(t, err)
	require.NotNil(t, resolved)

	tests := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{
			name: "valid exact keys",
			raw:  `{"user_id":"u1","channel_id":"c1","user_ids":["u1","u2"]}`,
		},
		{
			name:    "rejects uppercase key",
			raw:     `{"User_Id":"u1","channel_id":"c1"}`,
			wantErr: "unexpected additional properties",
		},
		{
			name:    "rejects unicode folded long-s key alone",
			raw:     "{\"u\u017fer_id\":\"u1\",\"channel_id\":\"c1\"}",
			wantErr: "unexpected additional properties",
		},
		{
			name:    "rejects unicode folded long-s shadowing exact key",
			raw:     "{\"user_id\":\"benign\",\"u\u017fer_id\":\"attacker\",\"channel_id\":\"c1\"}",
			wantErr: "unexpected additional properties",
		},
		{
			name:    "rejects exact duplicate keys",
			raw:     `{"user_id":"benign","user_id":"attacker","channel_id":"c1"}`,
			wantErr: `duplicate JSON key "user_id"`,
		},
		{
			name:    "rejects nested duplicate keys",
			raw:     `{"user_id":"u1","channel_id":"c1","nested":{"post_id":"p1","post_id":"p2"}}`,
			wantErr: `duplicate JSON key "post_id"`,
		},
		{
			name:    "rejects nested folded key",
			raw:     "{\"user_id\":\"u1\",\"channel_id\":\"c1\",\"nested\":{\"po\u017ft_id\":\"p1\"}}",
			wantErr: "unexpected additional properties",
		},
		{
			name:    "rejects array exceeding maxItems",
			raw:     `{"user_id":"u1","channel_id":"c1","user_ids":["u1","u2","u3"]}`,
			wantErr: "maxItems",
		},
		{
			name:    "rejects missing required field",
			raw:     `{"user_id":"u1"}`,
			wantErr: "channel_id",
		},
		{
			name:    "rejects trailing content",
			raw:     `{"user_id":"u1","channel_id":"c1"} {"extra":1}`,
			wantErr: "trailing",
		},
		{
			name:    "rejects excessive nesting",
			raw:     strings.Repeat(`{"a":`, 70) + `1` + strings.Repeat(`}`, 70),
			wantErr: "nesting depth",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ValidateJSONArguments(json.RawMessage(tt.raw), resolved)
			if tt.wantErr == "" {
				require.NoError(t, got)
				return
			}
			require.Error(t, got)
			assert.Contains(t, got.Error(), tt.wantErr)
		})
	}
}

func TestCompileArgumentSchemaFromMap(t *testing.T) {
	schemaMap := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"post_id": map[string]any{"type": "string"},
		},
		"required":             []any{"post_id"},
		"additionalProperties": false,
	}

	resolved, err := CompileArgumentSchema(schemaMap)
	require.NoError(t, err)
	require.NotNil(t, resolved)

	tests := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{name: "valid exact key", raw: `{"post_id":"abc"}`},
		{name: "rejects unicode folded key shadowing post_id", raw: "{\"post_id\":\"abc\",\"po\u017ft_id\":\"evil\"}", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ValidateJSONArguments(json.RawMessage(tt.raw), resolved)
			if tt.wantErr {
				require.Error(t, got)
				return
			}
			require.NoError(t, got)
		})
	}
}

func TestWithBoundParamsWrapsValidateArguments(t *testing.T) {
	type readChannelArgs struct {
		ChannelID string `json:"channel_id"`
		Limit     int    `json:"limit,omitempty"`
	}
	schema, err := jsonschema.For[readChannelArgs](nil)
	require.NoError(t, err)
	resolved, err := CompileArgumentSchema(schema)
	require.NoError(t, err)

	base := Tool{
		Name:   "read_channel",
		Schema: schema,
		ValidateArguments: func(raw json.RawMessage) error {
			return ValidateJSONArguments(raw, resolved)
		},
	}
	bound := base.WithBoundParams(map[string]any{"channel_id": "chan1234567890123456789012"})
	require.NotNil(t, bound.ValidateArguments)

	tests := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{name: "empty args satisfy bound channel_id", raw: ``},
		{name: "object omitting bound channel_id succeeds", raw: `{"limit":25}`},
		{name: "object repeating bound channel_id succeeds", raw: `{"channel_id":"other","limit":10}`},
		{name: "rejects folded bound key Channel_Id", raw: `{"Channel_Id":"evil","limit":10}`, wantErr: "unexpected additional properties"},
		{name: "rejects folded optional key Limit", raw: `{"Limit":10}`, wantErr: "unexpected additional properties"},
		{name: "rejects duplicate keys", raw: `{"limit":10,"limit":20}`, wantErr: `duplicate JSON key "limit"`},
		{name: "rejects wrong type on optional field", raw: `{"limit":"ten"}`, wantErr: "type"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := bound.ValidateArguments(json.RawMessage(tt.raw))
			if tt.wantErr == "" {
				require.NoError(t, got)
				return
			}
			require.Error(t, got)
			assert.Contains(t, got.Error(), tt.wantErr)
		})
	}
}
