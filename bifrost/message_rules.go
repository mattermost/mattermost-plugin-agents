// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"github.com/maximhq/bifrost/core/schemas"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// messageRules are the message rules of one hop: one Bifrost registration
// name serving one model. Each hop's request is built against its own rules.
type messageRules struct {
	// imageDimensionLimit is the per-side pixel limit above which the hop
	// rejects an image, or zero when it rejects none on dimensions.
	imageDimensionLimit int
	// strictMessages is set when the hop rejects replayed reasoning without a
	// provider signature and requires alternating roles (Anthropic, Bedrock,
	// and Claude on Vertex or Azure).
	strictMessages bool
	// promptCaching requests automatic prompt caching (top-level
	// cache_control); Anthropic caches nothing unless asked, so every turn
	// would re-bill the whole prompt. It is set for Anthropic hops and for
	// Bedrock models with cache points, which Bifrost turns the marker into;
	// other providers reject the marker.
	promptCaching bool
	// midConversationSystem is set when Bifrost handles mid-conversation
	// system messages for this hop (natively or via its own provider-specific
	// inlining). When false, normalizePosts inlines them as <system-reminder>
	// user text so endpoints such as OpenAI-compatible servers, North, Mistral,
	// and Cohere never receive a native mid-conversation system role.
	midConversationSystem bool
}

// messageRulesFor returns the rules for model on the provider registered as
// name, for a request carrying imageCount images.
func (b *LLM) messageRulesFor(name schemas.ModelProvider, model string, imageCount int) messageRules {
	base := b.baseProvider(name)
	messagesAPI := messagesAPIProvider(base, model)
	rules := messageRules{
		imageDimensionLimit:   maxImageDimension(messagesAPI, imageCount),
		promptCaching:         base == schemas.Anthropic || (base == schemas.Bedrock && schemas.BedrockModelSupportsCachePoints(model)),
		midConversationSystem: supportsMidConversationSystem(base, b.serviceTypeFor(name)),
	}
	switch messagesAPI {
	case schemas.Anthropic, schemas.Bedrock, schemas.BedrockMantle:
		rules.strictMessages = true
	}
	return rules
}

func (b *LLM) serviceTypeFor(name schemas.ModelProvider) string {
	if entry := b.registration(name); entry != nil {
		return entry.ServiceType
	}
	return ""
}

func supportsMidConversationSystem(base schemas.ModelProvider, serviceType string) bool {
	if serviceType != "" {
		switch serviceType {
		case llm.ServiceTypeAnthropic,
			llm.ServiceTypeBedrock,
			llm.ServiceTypeGemini,
			llm.ServiceTypeVertex,
			llm.ServiceTypeOpenAI,
			llm.ServiceTypeAzure:
			return true
		default:
			return false
		}
	}
	// OpenAI is shared by openaicompatible and north, so an empty service type
	// on OpenAI fails safe to inlining alongside Mistral and Cohere.
	switch base {
	case schemas.Anthropic, schemas.Bedrock, schemas.BedrockMantle,
		schemas.Gemini, schemas.Vertex, schemas.Azure:
		return true
	default:
		return false
	}
}

// messagesAPIProvider returns the provider whose message rules model follows
// on base: Bifrost sends Claude models on Vertex and Azure to Anthropic's
// Messages API.
func messagesAPIProvider(base schemas.ModelProvider, model string) schemas.ModelProvider {
	if (base == schemas.Vertex || base == schemas.Azure) && schemas.IsAnthropicModel(model) {
		return schemas.Anthropic
	}
	return base
}
