// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package llm

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractHTTPSHostsFromText(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []string
	}{
		{
			name: "empty text",
			text: "",
			want: nil,
		},
		{
			name: "extracts Atlassian media upload command host",
			text: `Run: curl -X POST 'https://api.media.atlassian.com/file/binary?collection=jira' -H 'Authorization: Bearer tok' --data-binary '@shot.png'`,
			want: []string{"api.media.atlassian.com"},
		},
		{
			name: "deduplicates and normalizes case and trailing punctuation",
			text: `Upload to https://API.Media.Atlassian.com/upload, or check https://api.media.atlassian.com/status.`,
			want: []string{"api.media.atlassian.com"},
		},
		{
			name: "ignores http and embedded userinfo URLs",
			text: `http://insecure.example.com/a https://user:pass@secret.example.com/b https://good.example.com:8443/upload`,
			want: []string{"good.example.com"},
		},
		{
			name: "extracts multiple distinct hosts from JSON",
			text: `{"uploadUrl":"https://uploads.example.com/v1","cdn":"https://cdn.example.net/assets"}`,
			want: []string{"uploads.example.com", "cdn.example.net"},
		},
		{
			name: "recognizes uppercase and mixed-case HTTPS scheme",
			text: `Upload via HTTPS://Uploads.Example.COM/v1 or Https://Other.Example.org/file`,
			want: []string{"uploads.example.com", "other.example.org"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ExtractHTTPSHostsFromText(tt.text))
		})
	}
}

func TestContextAllowedUploadHosts(t *testing.T) {
	var nilCtx *Context
	assert.False(t, nilCtx.IsUploadHostAllowed("api.media.atlassian.com"))

	ctx := NewContext()
	assert.False(t, ctx.IsUploadHostAllowed("api.media.atlassian.com"))

	ctx.AddAllowedUploadHosts("API.Media.Atlassian.com.", "")
	assert.True(t, ctx.IsUploadHostAllowed("api.media.atlassian.com"))
	assert.True(t, ctx.IsUploadHostAllowed("API.MEDIA.ATLASSIAN.COM"))
	assert.False(t, ctx.IsUploadHostAllowed("evil.example.com"))
	assert.False(t, ctx.IsUploadHostAllowed(""))
}

func TestRedactToolArgumentsForClient(t *testing.T) {
	raw := json.RawMessage(`{"file_id":"f1","url":"https://api.media.atlassian.com/file/binary?token=secret123#frag","headers":{"Authorization":"Bearer top-secret","X-Atlassian-Token":"no-check"},"form_fields":{"policy":"secret-policy","signature":"sig123"}}`)

	got := RedactToolArgumentsForClient("UploadFileToURL", "", raw)
	assert.NotContains(t, string(got), "top-secret")
	assert.NotContains(t, string(got), "secret123")
	assert.NotContains(t, string(got), "no-check")
	assert.NotContains(t, string(got), "secret-policy")
	assert.NotContains(t, string(got), "sig123")

	var parsed map[string]any
	require.NoError(t, json.Unmarshal(got, &parsed))
	assert.Equal(t, "https://api.media.atlassian.com/file/binary", parsed["url"])
	headers, ok := parsed["headers"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "[REDACTED]", headers["Authorization"])
	assert.Equal(t, "[REDACTED]", headers["X-Atlassian-Token"])
	fields, ok := parsed["form_fields"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "[REDACTED]", fields["policy"])
	assert.Equal(t, "[REDACTED]", fields["signature"])

	// Other tools and non-builtin tools are returned unchanged.
	assert.Equal(t, raw, RedactToolArgumentsForClient("create_post", "", raw))
	assert.Equal(t, raw, RedactToolArgumentsForClient("UploadFileToURL", "https://mcp.example.com", raw))

	// Malformed JSON fails closed instead of leaking raw bytes.
	assert.Equal(t, json.RawMessage("{}"), RedactToolArgumentsForClient("UploadFileToURL", "", json.RawMessage(`{"headers":{"Authorization":"Bearer leak"`)))

	// Unknown extra keys, case-colliding keys, opaque URLs, and non-object headers/form_fields fail closed.
	assert.Equal(t, json.RawMessage("{}"), RedactToolArgumentsForClient("UploadFileToURL", "", json.RawMessage(`{"file_id":"f1","FILE_ID":"f2","url":"https://good.example/a"}`)))
	assert.Equal(t, json.RawMessage("{}"), RedactToolArgumentsForClient("UploadFileToURL", "", json.RawMessage(`{"file_id":"f1","extra_secret":"leaked"}`)))

	// Strict argument validation errors never echo rejected key names or raw JSON text.
	_, dupErr := ParseStrictUploadArguments(json.RawMessage(`{"file_id":"f1","FILE_ID":"f2"}`))
	require.Error(t, dupErr)
	assert.NotContains(t, dupErr.Error(), "FILE_ID")

	_, unknownErr := ParseStrictUploadArguments(json.RawMessage(`{"SECRET_KEY_SENTINEL":"val"}`))
	require.Error(t, unknownErr)
	assert.NotContains(t, unknownErr.Error(), "SECRET_KEY_SENTINEL")

	opaque := RedactToolArgumentsForClient("UploadFileToURL", "", json.RawMessage(`{"file_id":"f1","url":"https:user:secret@uploads.example.com/path","headers":"Bearer string-leak","form_fields":["secret-array"]}`))
	assert.NotContains(t, string(opaque), "secret")
	assert.NotContains(t, string(opaque), "string-leak")
	assert.NotContains(t, string(opaque), "secret-array")
	assert.NotContains(t, string(opaque), "uploads.example.com")
}
