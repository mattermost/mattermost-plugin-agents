// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"github.com/maximhq/bifrost/core/schemas"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// serviceCapabilities are the fixed traits of one service type: its Bifrost
// provider, native tools, model-limit reporting and message rules. Decisions
// that also depend on a service's settings, such as which API a chain uses,
// are made where those settings are read.
type serviceCapabilities struct {
	// provider is the Bifrost provider the service type is served by.
	// OpenAI, OpenAI Compatible and North all share schemas.OpenAI.
	provider schemas.ModelProvider
	// nativeTools are the provider-executed tools the service type delivers
	// through Bifrost. North registers as OpenAI but exposes none, which is
	// why this is keyed by service type rather than Bifrost provider.
	nativeTools []string
	// modelLimits marks service types whose model-listing endpoint can report
	// input or output token limits.
	modelLimits bool
	// midConversationSystem marks service types that accept system messages
	// after the first turn; the rest get them inlined (see messageRules).
	midConversationSystem bool
}

// serviceTypeCapabilities lists every service type Bifrost serves.
//
// file_search is intentionally withheld from the OpenAI family: OpenAI
// requires vector_store_ids on the tool definition and the plugin has no
// vector-store configuration surface yet, so sending the bare tool would 400
// every completion.
var serviceTypeCapabilities = map[string]serviceCapabilities{
	llm.ServiceTypeOpenAI: {
		provider:              schemas.OpenAI,
		nativeTools:           []string{llm.NativeToolWebSearch, llm.NativeToolCodeInterpreter},
		midConversationSystem: true,
	},
	llm.ServiceTypeOpenAICompatible: {
		provider:    schemas.OpenAI,
		nativeTools: []string{llm.NativeToolWebSearch, llm.NativeToolCodeInterpreter},
		modelLimits: true,
	},
	llm.ServiceTypeNorth: {
		// Responses API-compatible with a custom base URL, without native tools.
		provider:    schemas.OpenAI,
		modelLimits: true,
	},
	llm.ServiceTypeAzure: {
		provider:              schemas.Azure,
		nativeTools:           []string{llm.NativeToolWebSearch, llm.NativeToolCodeInterpreter},
		midConversationSystem: true,
	},
	llm.ServiceTypeAnthropic: {
		provider:              schemas.Anthropic,
		nativeTools:           []string{llm.NativeToolWebSearch, llm.NativeToolWebFetch, llm.NativeToolCodeInterpreter},
		modelLimits:           true,
		midConversationSystem: true,
	},
	llm.ServiceTypeBedrock: {provider: schemas.Bedrock, midConversationSystem: true},
	llm.ServiceTypeCohere:  {provider: schemas.Cohere, modelLimits: true},
	llm.ServiceTypeMistral: {provider: schemas.Mistral, modelLimits: true},
	llm.ServiceTypeGemini: {
		provider:              schemas.Gemini,
		nativeTools:           []string{llm.NativeToolWebSearch},
		modelLimits:           true,
		midConversationSystem: true,
	},
	llm.ServiceTypeVertex: {
		provider:              schemas.Vertex,
		nativeTools:           []string{llm.NativeToolWebSearch},
		midConversationSystem: true,
	},
}
