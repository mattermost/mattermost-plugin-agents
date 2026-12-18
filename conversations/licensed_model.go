// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"slices"

	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// licensedModel applies the server license's limits on provider features to
// every call of the wrapped model.
type licensedModel struct {
	llm.LanguageModel
	opts []llm.LanguageModelOption
}

func (m licensedModel) ChatCompletion(ctx context.Context, request llm.CompletionRequest, opts ...llm.LanguageModelOption) (*llm.TextStreamResult, error) {
	return m.LanguageModel.ChatCompletion(ctx, request, slices.Concat(m.opts, opts)...)
}

func (m licensedModel) ChatCompletionNoStream(ctx context.Context, request llm.CompletionRequest, opts ...llm.LanguageModelOption) (string, error) {
	return m.LanguageModel.ChatCompletionNoStream(ctx, request, slices.Concat(m.opts, opts)...)
}

// RequestInputTokenLimit forwards to the wrapped model.
func (m licensedModel) RequestInputTokenLimit(ctx context.Context) int {
	return llm.RequestInputTokenLimit(ctx, m.LanguageModel)
}

// LicensedModel wraps lm for model calls made outside a turn's tool loop
// (analyses, reactions, titles): below the license level for provider-native
// web search, none of its calls can use that tool, even on a provider that
// ignores a request to use no tools. A nil checker fails closed.
func LicensedModel(lm llm.LanguageModel, checker *enterprise.LicenseChecker) llm.LanguageModel {
	if checker.Allows(enterprise.CapProviderWebSearch) {
		return lm
	}
	return licensedModel{LanguageModel: lm, opts: []llm.LanguageModelOption{llm.WithSkipNativeWebSearch()}}
}
