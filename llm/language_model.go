// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

// Package llm provides a unified abstraction layer for Large Language Model interactions
// within the Mattermost AI plugin.
//
// This package defines the core interfaces and data structures for working with various
// LLM providers (OpenAI, Anthropic, etc.) in a consistent manner. It handles:
//
//   - LanguageModel interface abstraction for different LLM providers
//   - Conversation management with structured posts, roles, and context
//   - Prompt template system with embedded templates and variable substitution
//   - Streaming text responses for real-time chat interactions
//   - Tool/function calling capabilities with JSON schema validation
//   - Request/response structures with token counting and truncation
//   - Context management including user info, channels, and bot configurations
//
// The package is designed to be provider-agnostic, allowing the plugin to work
// with multiple LLM services through a common interface while preserving
// provider-specific capabilities like vision, JSON output, and tool calling.
package llm

import (
	"context"

	"github.com/google/jsonschema-go/jsonschema"
)

type LanguageModel interface {
	ChatCompletion(ctx context.Context, conversation CompletionRequest, opts ...LanguageModelOption) (*TextStreamResult, error)
	ChatCompletionNoStream(ctx context.Context, conversation CompletionRequest, opts ...LanguageModelOption) (string, error)

	// CountTokens returns the exact input-token count. Implementations that
	// can't reach a provider counting endpoint return ErrUnsupportedTokenCount
	// so callers can fall back to EstimateTokens.
	CountTokens(ctx context.Context, request CompletionRequest, opts ...LanguageModelOption) (int, error)

	InputTokenLimit() int
	OutputTokenLimit() int
}

// requestInputTokenLimiter is a LanguageModel whose input token limit may come
// from its provider. InputTokenLimit never waits for the provider;
// RequestInputTokenLimit may, under the request's ctx. Wrappers forward it.
type requestInputTokenLimiter interface {
	RequestInputTokenLimit(ctx context.Context) int
}

// RequestInputTokenLimit returns lm's input token limit for a request made
// under ctx. A model that reads its limit from the provider may wait for the
// provider's first answer, giving up when ctx ends; any other model returns
// InputTokenLimit.
func RequestInputTokenLimit(ctx context.Context, lm LanguageModel) int {
	if limiter, ok := lm.(requestInputTokenLimiter); ok {
		return limiter.RequestInputTokenLimit(ctx)
	}
	return lm.InputTokenLimit()
}

type LanguageModelConfig struct {
	Model                  string
	MaxGeneratedTokens     int
	EnableVision           bool
	JSONOutputFormat       *jsonschema.Schema
	ToolsDisabled          bool
	NativeWebSearchAllowed bool // Allows native web search even when ToolsDisabled is true
	SkipNativeWebSearch    bool // Omits the provider-native web search tool from the request
	ReasoningDisabled      bool
	// ServiceTier requests an OpenAI processing tier such as "flex". Hops on
	// other providers ignore it.
	ServiceTier string
}

type LanguageModelOption func(*LanguageModelConfig)

func WithServiceTier(tier string) LanguageModelOption {
	return func(cfg *LanguageModelConfig) {
		cfg.ServiceTier = tier
	}
}

func WithMaxGeneratedTokens(maxGeneratedTokens int) LanguageModelOption {
	return func(cfg *LanguageModelConfig) {
		cfg.MaxGeneratedTokens = maxGeneratedTokens
	}
}

func WithJSONOutput[T any]() LanguageModelOption {
	return func(cfg *LanguageModelConfig) {
		cfg.JSONOutputFormat = NewJSONSchemaFromStruct[T]()
	}
}

func WithToolsDisabled() LanguageModelOption {
	return func(cfg *LanguageModelConfig) {
		cfg.ToolsDisabled = true
	}
}

func WithNativeWebSearchAllowed() LanguageModelOption {
	return func(cfg *LanguageModelConfig) {
		cfg.NativeWebSearchAllowed = true
	}
}

func WithSkipNativeWebSearch() LanguageModelOption {
	return func(cfg *LanguageModelConfig) {
		cfg.SkipNativeWebSearch = true
	}
}

func WithReasoningDisabled() LanguageModelOption {
	return func(cfg *LanguageModelConfig) {
		cfg.ReasoningDisabled = true
	}
}

type LanguageModelWrapper func(LanguageModel) LanguageModel

// ProviderFileReference identifies a provider-side file. ProviderRoute is
// opaque: preserve it exactly and never expose it to users.
type ProviderFileReference struct {
	ID            string
	ProviderRoute string
}

// ProviderFile is a provider-side file's content and metadata.
type ProviderFile struct {
	// Name is model-influenced for sandbox output; sanitize before use.
	Name        string
	ContentType string
	Content     []byte
}

// ProviderFileDownloader serves provider-side files. Reach it through
// ProviderServices.FileDownloader, never by asserting on LanguageModel.
// A positive maxBytes rejects a file whose provider-reported metadata size
// exceeds it before any content is fetched; 0 disables the gate.
type ProviderFileDownloader interface {
	DownloadProviderFile(ctx context.Context, ref ProviderFileReference, maxBytes int64) (ProviderFile, error)
}
