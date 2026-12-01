// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package llm

import (
	"testing"

	"github.com/stretchr/testify/assert"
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
