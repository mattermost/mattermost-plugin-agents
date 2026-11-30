// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bots

import (
	"slices"

	"github.com/mattermost/mattermost-plugin-agents/v2/bifrost"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/model"
)

// Bot represents an AI bot instance with its configuration and dependencies.
//
// Source of truth for bot fields:
//   - cfg: The bot's configuration (name, display name, permissions, etc.)
//   - service: The RESOLVED service configuration (use GetService() to access).
//     DO NOT use cfg.Service or cfg.ServiceID directly - those are internal references.
//   - mmBot: The Mattermost bot user
//   - llm: The initialized language model instance
//   - providerServices: resolved from the concrete client before wrapping (see llm.ProviderServices)
//
// Bot instances should be created via EnsureBots() which properly resolves
// service references and initializes all fields.
type Bot struct {
	cfg              llm.BotConfig
	service          llm.ServiceConfig
	mmBot            *model.Bot
	llm              llm.LanguageModel
	providerServices *llm.ProviderServices
}

func (b *Bot) GetConfig() llm.BotConfig {
	return b.cfg
}

func (b *Bot) GetMMBot() *model.Bot {
	return b.mmBot
}

// BotUserID returns the Mattermost user ID of the bot's user account, or "" when no bot user exists.
func (b *Bot) BotUserID() string {
	if b.mmBot == nil {
		return ""
	}
	return b.mmBot.UserId
}

func (b *Bot) LLM() llm.LanguageModel {
	return b.llm
}

func (b *Bot) GetService() llm.ServiceConfig {
	return b.service
}

// ProviderServices is nil-safe; callers must tolerate nil (bots built outside EnsureBots).
func (b *Bot) ProviderServices() *llm.ProviderServices {
	return b.providerServices
}

// WithConfig copies the bot with a new config. Use this instead of NewBot so
// resolved LLM and provider services are not silently dropped.
func (b *Bot) WithConfig(cfg llm.BotConfig) *Bot {
	if b == nil {
		return nil
	}
	derived := *b
	derived.cfg = cfg
	return &derived
}

// serviceDeliversNativeTool is true only if the service's provider can
// actually deliver the native tool. Callers use this to suppress Mattermost
// fallbacks; trusting persisted config alone would leave them with neither.
func serviceDeliversNativeTool(service llm.ServiceConfig, name string) bool {
	// SupportedNativeToolsForServiceType is the single source of truth for
	// which providers deliver native tools; it is empty for the rest.
	if !slices.Contains(bifrost.SupportedNativeToolsForServiceType(service.Type), name) {
		return false
	}
	switch service.Type {
	case llm.ServiceTypeOpenAICompatible, llm.ServiceTypeAzure:
		// Native tools only reach these providers over the Responses API.
		return llm.ServiceUsesResponsesAPI(service)
	}
	return true
}

// DefaultEnabledNativeTools is the native tool set for a new agent whose
// creator did not choose one: provider web search when the service delivers it
// and the license allows it, otherwise none.
func DefaultEnabledNativeTools(service llm.ServiceConfig, licenseAllowsProviderWebSearch bool) []string {
	if !licenseAllowsProviderWebSearch || !serviceDeliversNativeTool(service, llm.NativeToolWebSearch) {
		return nil
	}
	return []string{llm.NativeToolWebSearch}
}

// hasNativeToolEnabled is true only if the tool is enabled and the resolved
// provider can actually deliver it.
func (b *Bot) hasNativeToolEnabled(name string) bool {
	return serviceDeliversNativeTool(b.service, name) && slices.Contains(b.cfg.EnabledNativeTools, name)
}

// HasNativeWebSearchEnabled is used to suppress Mattermost's built-in web search fallback.
func (b *Bot) HasNativeWebSearchEnabled() bool {
	return b.hasNativeToolEnabled(llm.NativeToolWebSearch)
}

// HasNativeCodeExecutionEnabled is independent of file retrieval. OpenAI can
// run the sandbox but cannot serve its files; use CanAttachSandboxFiles and
// ShouldPromiseSandboxFiles for attach and prompt gating.
func (b *Bot) HasNativeCodeExecutionEnabled() bool {
	return b.hasNativeToolEnabled(llm.NativeToolCodeInterpreter)
}

// CanAttachSandboxFiles gates the attach path: the sandbox is enabled and some
// service in the fallback chain can serve its files. The attach path takes
// whatever files the hop that served the turn produced.
func (b *Bot) CanAttachSandboxFiles() bool {
	if b == nil {
		return false
	}
	return b.HasNativeCodeExecutionEnabled() && b.ProviderServices().CanDownloadFiles()
}

// ShouldPromiseSandboxFiles gates the prompt text telling the model that
// sandbox output files are attached automatically. The prompt may only promise
// what the primary can deliver: the primary serves most turns, so a fallback
// that can serve files must not make every turn promise files that never
// arrive.
func (b *Bot) ShouldPromiseSandboxFiles() bool {
	return b.CanAttachSandboxFiles() && bifrost.SupportsProviderFileDownload(b.service.Type)
}

func (b *Bot) SetLLMForTest(llm llm.LanguageModel) {
	b.llm = llm
}

func (b *Bot) SetServiceForTest(service llm.ServiceConfig) {
	b.service = service
}

func (b *Bot) SetProviderServicesForTest(services *llm.ProviderServices) {
	b.providerServices = services
}

// NewBot has no provider services. Use EnsureBots for a wired bot, or WithConfig to derive one.
func NewBot(cfg llm.BotConfig, service llm.ServiceConfig, mmBot *model.Bot, llmInstance llm.LanguageModel) *Bot {
	return &Bot{
		cfg:     cfg,
		service: service,
		mmBot:   mmBot,
		llm:     llmInstance,
	}
}
