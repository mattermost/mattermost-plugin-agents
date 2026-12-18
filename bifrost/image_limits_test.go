// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/stretchr/testify/assert"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

func TestMaxImageDimension(t *testing.T) {
	tests := []struct {
		name       string
		provider   schemas.ModelProvider
		imageCount int
		want       int
	}{
		{
			name:       "Anthropic single image uses 8000",
			provider:   schemas.Anthropic,
			imageCount: 1,
			want:       anthropicMaxImageDimension,
		},
		{
			name:       "Anthropic at 20 images still uses 8000",
			provider:   schemas.Anthropic,
			imageCount: anthropicManyImageThreshold,
			want:       anthropicMaxImageDimension,
		},
		{
			name:       "Anthropic many-image requests drop to 2000",
			provider:   schemas.Anthropic,
			imageCount: anthropicManyImageThreshold + 1,
			want:       anthropicManyImageDimension,
		},
		{
			name:       "Bedrock follows Anthropic limits",
			provider:   schemas.Bedrock,
			imageCount: 1,
			want:       anthropicMaxImageDimension,
		},
		{
			name:       "Bedrock many-image requests drop to 2000",
			provider:   schemas.Bedrock,
			imageCount: anthropicManyImageThreshold + 1,
			want:       anthropicManyImageDimension,
		},
		{
			name:       "OpenAI uses the documented 65535 side cap",
			provider:   schemas.OpenAI,
			imageCount: 1,
			want:       openaiMaxImageDimension,
		},
		{
			name:       "Azure follows OpenAI",
			provider:   schemas.Azure,
			imageCount: 100,
			want:       openaiMaxImageDimension,
		},
		{
			name:       "Gemini has no pixel reject",
			provider:   schemas.Gemini,
			imageCount: 1,
			want:       0,
		},
		{
			name:       "Vertex has no pixel reject",
			provider:   schemas.Vertex,
			imageCount: 1,
			want:       0,
		},
		{
			name:       "Cohere has no pixel reject",
			provider:   schemas.Cohere,
			imageCount: 1,
			want:       0,
		},
		{
			name:       "Mistral has no pixel reject",
			provider:   schemas.Mistral,
			imageCount: 1,
			want:       0,
		},
		{
			name:       "unknown provider does not omit on dimensions",
			provider:   "",
			imageCount: 1,
			want:       0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, maxImageDimension(tt.provider, tt.imageCount))
		})
	}
}

func TestCountRequestImages(t *testing.T) {
	tests := []struct {
		name  string
		posts []llm.Post
		want  int
	}{
		{
			name:  "empty",
			posts: nil,
			want:  0,
		},
		{
			name: "counts supported images across posts",
			posts: []llm.Post{
				{Files: []llm.File{{MimeType: "image/png"}, {MimeType: "image/jpeg"}}},
				{Files: []llm.File{{MimeType: "text/plain"}, {MimeType: "image/webp"}}},
			},
			want: 3,
		},
		{
			name: "ignores unsupported mime types",
			posts: []llm.Post{
				{Files: []llm.File{{MimeType: "application/pdf"}}},
			},
			want: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, countRequestImages(tt.posts))
		})
	}
}

func TestImageLimitsFor(t *testing.T) {
	tests := []struct {
		name        string
		base        schemas.ModelProvider
		messagesAPI schemas.ModelProvider
		want        imageLimits
		wantPerImg  int
	}{
		{
			name:        "Anthropic direct",
			base:        schemas.Anthropic,
			messagesAPI: schemas.Anthropic,
			want: imageLimits{
				maxDimension:        anthropicMaxImageDimension,
				manyImageDimension:  anthropicManyImageDimension,
				manyImageThreshold:  anthropicManyImageThreshold,
				maxImageBase64Bytes: anthropicMaxImageBase64Bytes,
				maxRequestImages:    anthropicMaxRequestImages,
				maxRequestBytes:     anthropicMaxRequestImageBytes,
			},
			wantPerImg: anthropicMaxImageBase64Bytes,
		},
		{
			name:        "Bedrock",
			base:        schemas.Bedrock,
			messagesAPI: schemas.Bedrock,
			want: imageLimits{
				maxDimension:        anthropicMaxImageDimension,
				manyImageDimension:  anthropicManyImageDimension,
				manyImageThreshold:  anthropicManyImageThreshold,
				maxImageBase64Bytes: bedrockMaxImageBase64Bytes,
				maxRequestImages:    bedrockMaxRequestImages,
				maxRequestBytes:     bedrockMaxRequestImageBytes,
			},
			wantPerImg: bedrockMaxImageBase64Bytes,
		},
		{
			name:        "BedrockMantle matches Bedrock",
			base:        schemas.BedrockMantle,
			messagesAPI: schemas.BedrockMantle,
			want: imageLimits{
				maxDimension:        anthropicMaxImageDimension,
				manyImageDimension:  anthropicManyImageDimension,
				manyImageThreshold:  anthropicManyImageThreshold,
				maxImageBase64Bytes: bedrockMaxImageBase64Bytes,
				maxRequestImages:    bedrockMaxRequestImages,
				maxRequestBytes:     bedrockMaxRequestImageBytes,
			},
			wantPerImg: bedrockMaxImageBase64Bytes,
		},
		{
			name:        "OpenAI",
			base:        schemas.OpenAI,
			messagesAPI: schemas.OpenAI,
			want: imageLimits{
				maxDimension:     openaiMaxImageDimension,
				maxRequestImages: openaiMaxRequestImages,
				maxRequestBytes:  openaiMaxRequestImageBytes,
			},
			wantPerImg: openaiMaxRequestImageBytes,
		},
		{
			name:        "Azure OpenAI",
			base:        schemas.Azure,
			messagesAPI: schemas.Azure,
			want: imageLimits{
				maxDimension:        openaiMaxImageDimension,
				maxImageBase64Bytes: azureMaxImageBase64Bytes,
				maxRequestImages:    azureMaxRequestImages,
			},
			wantPerImg: azureMaxImageBase64Bytes,
		},
		{
			name:        "Claude on Azure",
			base:        schemas.Azure,
			messagesAPI: schemas.Anthropic,
			want: imageLimits{
				maxDimension:        anthropicMaxImageDimension,
				manyImageDimension:  anthropicManyImageDimension,
				manyImageThreshold:  anthropicManyImageThreshold,
				maxImageBase64Bytes: anthropicMaxImageBase64Bytes,
				maxRequestImages:    anthropicMaxRequestImages,
				maxRequestBytes:     anthropicPartnerMaxRequestImageBytes,
			},
			wantPerImg: anthropicMaxImageBase64Bytes,
		},
		{
			name:        "Gemini Developer API",
			base:        schemas.Gemini,
			messagesAPI: schemas.Gemini,
			want: imageLimits{
				maxRequestImages: geminiMaxRequestImages,
				maxRequestBytes:  geminiMaxRequestImageBytes,
			},
			wantPerImg: geminiMaxRequestImageBytes,
		},
		{
			name:        "Vertex AI Gemini",
			base:        schemas.Vertex,
			messagesAPI: schemas.Vertex,
			want: imageLimits{
				maxImageBase64Bytes: vertexMaxImageBase64Bytes,
				maxRequestImages:    vertexMaxRequestImages,
				maxRequestBytes:     vertexMaxRequestImageBytes,
			},
			wantPerImg: vertexMaxImageBase64Bytes,
		},
		{
			name:        "Claude on Vertex",
			base:        schemas.Vertex,
			messagesAPI: schemas.Anthropic,
			want: imageLimits{
				maxDimension:        anthropicMaxImageDimension,
				manyImageDimension:  anthropicManyImageDimension,
				manyImageThreshold:  anthropicManyImageThreshold,
				maxImageBase64Bytes: anthropicMaxImageBase64Bytes,
				maxRequestImages:    anthropicMaxRequestImages,
				maxRequestBytes:     anthropicPartnerMaxRequestImageBytes,
			},
			wantPerImg: anthropicMaxImageBase64Bytes,
		},
		{
			name:        "Cohere",
			base:        schemas.Cohere,
			messagesAPI: schemas.Cohere,
			want: imageLimits{
				maxRequestImages: cohereMaxRequestImages,
				maxRequestBytes:  cohereMaxRequestImageBytes,
			},
			wantPerImg: cohereMaxRequestImageBytes,
		},
		{
			name:        "Mistral",
			base:        schemas.Mistral,
			messagesAPI: schemas.Mistral,
			want: imageLimits{
				maxImageBase64Bytes: mistralMaxImageBase64Bytes,
			},
			wantPerImg: mistralMaxImageBase64Bytes,
		},
		{
			name:        "unknown provider has no limits",
			base:        "",
			messagesAPI: "",
			want:        imageLimits{},
			wantPerImg:  0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := imageLimitsFor(tt.base, tt.messagesAPI)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantPerImg, got.effectiveMaxImageBase64Bytes())
		})
	}
}
