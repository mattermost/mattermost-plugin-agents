// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// MapServiceTypeToProvider maps our service type strings to Bifrost provider constants.
func MapServiceTypeToProvider(serviceType string) (schemas.ModelProvider, error) {
	switch serviceType {
	case llm.ServiceTypeOpenAI:
		return schemas.OpenAI, nil
	case llm.ServiceTypeOpenAICompatible:
		return schemas.OpenAI, nil // Uses OpenAI with custom base URL
	case llm.ServiceTypeNorth:
		return schemas.OpenAI, nil // Responses API-compatible with a custom base URL
	case llm.ServiceTypeAzure:
		return schemas.Azure, nil
	case llm.ServiceTypeAnthropic:
		return schemas.Anthropic, nil
	case llm.ServiceTypeBedrock:
		return schemas.Bedrock, nil
	case llm.ServiceTypeCohere:
		return schemas.Cohere, nil
	case llm.ServiceTypeMistral:
		return schemas.Mistral, nil
	case llm.ServiceTypeGemini:
		return schemas.Gemini, nil
	case llm.ServiceTypeVertex:
		return schemas.Vertex, nil
	default:
		return "", fmt.Errorf("unsupported service type: %s", serviceType)
	}
}

// TranscriptionServiceTypes are the service types that can transcribe
// recorded audio files (Meetings).
var TranscriptionServiceTypes = []string{llm.ServiceTypeOpenAI, llm.ServiceTypeOpenAICompatible, llm.ServiceTypeAzure}

// RealtimeSessionServiceTypes are the service types whose realtime calls
// (WebRTC SDP exchange, sideband and hangup) are supported for dictation.
var RealtimeSessionServiceTypes = []string{llm.ServiceTypeOpenAI, llm.ServiceTypeAzure}

// ProviderForServiceType maps serviceType to its Bifrost provider, returning
// an error when serviceType is not one of allowed.
func ProviderForServiceType(serviceType string, allowed []string) (schemas.ModelProvider, error) {
	if !slices.Contains(allowed, serviceType) {
		return "", fmt.Errorf("service type %q is not supported for this feature", serviceType)
	}
	return MapServiceTypeToProvider(serviceType)
}

// SupportsNativeTools reports whether the given service type can use provider
// native tools (currently, web search). This gates both request-time filtering
// and the effective-behavior checks used by built-in Mattermost tools so that
// built-in fallbacks do not get suppressed when native tools would be stripped.
// North maps to the OpenAI provider but does not expose native tools, so this
// is keyed off SupportedNativeToolsForServiceType rather than the Bifrost
// provider constant.
func SupportsNativeTools(serviceType string) bool {
	return len(SupportedNativeToolsForServiceType(serviceType)) > 0
}

// SupportsProviderFileDownload is independent of sandbox execution: OpenAI can
// run code_interpreter, but its container files use an endpoint Bifrost does
// not surface yet. Anthropic's GET /v1/files/{id}/content is supported.
func SupportsProviderFileDownload(serviceType string) bool {
	provider, err := MapServiceTypeToProvider(serviceType)
	if err != nil {
		return false
	}
	return supportsProviderFileDownloadProvider(provider)
}

func supportsProviderFileDownloadProvider(provider schemas.ModelProvider) bool {
	switch provider {
	case schemas.Anthropic:
		return true
	default:
		return false
	}
}

// SupportedNativeToolsForServiceType returns the native (provider-executed)
// tool ids the given service type supports through Bifrost — the single source
// of truth for request-time filtering, mirrored by the webapp's
// NativeToolsItem checklist.
//
// file_search is intentionally withheld from the OpenAI family: OpenAI
// requires vector_store_ids on the tool definition and the plugin has no
// vector-store configuration surface yet, so sending the bare tool would 400
// every completion.
//
// Bifrost strips unsupported native tools per Bifrost provider, not per
// plugin service type. Service types that share a Bifrost provider but
// lack its tools (North, registered as OpenAI) must therefore be rejected
// as fallbacks in NewServiceClient and ForAgent; per-hop stripping would otherwise
// treat them as OpenAI and forward web_search/code_interpreter.
func SupportedNativeToolsForServiceType(serviceType string) []string {
	switch serviceType {
	case llm.ServiceTypeAnthropic:
		return []string{llm.NativeToolWebSearch, llm.NativeToolWebFetch, llm.NativeToolCodeInterpreter}
	case llm.ServiceTypeOpenAI, llm.ServiceTypeOpenAICompatible, llm.ServiceTypeAzure:
		return []string{llm.NativeToolWebSearch, llm.NativeToolCodeInterpreter}
	case llm.ServiceTypeGemini, llm.ServiceTypeVertex:
		return []string{llm.NativeToolWebSearch}
	case llm.ServiceTypeNorth:
		// North does not expose provider-native tools (web_search, code_interpreter, ...).
		return nil
	default:
		return nil
	}
}

// filterNativeToolsForServiceType keeps only the native tool ids the service
// type supports, so a stale or hand-edited bot config can't send a tool the
// provider path would reject or silently drop.
func filterNativeToolsForServiceType(serviceType string, tools []string) []string {
	if len(tools) == 0 {
		return tools
	}

	supported := SupportedNativeToolsForServiceType(serviceType)
	filtered := make([]string, 0, len(tools))
	for _, tool := range tools {
		if slices.Contains(supported, tool) {
			filtered = append(filtered, tool)
		}
	}
	return filtered
}

// ServiceClient is the Bifrost client for one service and its fallback chain,
// together with the configuration it was built from. It owns the worker pool:
// direct service calls use LLM, and agents on the service use ForAgent, which
// shares the client.
type ServiceClient struct {
	model            *LLM
	serviceConfig    llm.ServiceConfig
	fallbackServices []llm.ServiceConfig
}

// ServiceClientOption configures optional settings on a ServiceClient.
type ServiceClientOption func(*Config)

// WithErrorLogger configures a structured server-side logger for provider
// diagnostics (such as resolving a provider-rejected tool index back to its
// tool name).
func WithErrorLogger(log func(msg string, keyValuePairs ...any)) ServiceClientOption {
	return func(cfg *Config) {
		cfg.ErrorLogger = log
	}
}

// apiMode is how a client's requests reach a service and its fallback chain.
type apiMode int

const (
	// apiChat sends Chat Completions requests. An agent with provider-native
	// tools moves to apiResponses, since native tools need the Responses API.
	apiChat apiMode = iota
	// apiChatOnly sends Chat Completions requests whatever the agent: a
	// service in the chain must never receive a Responses API request.
	apiChatOnly
	// apiResponses sends Responses API requests.
	apiResponses
)

// withNativeTools returns the mode for an agent that sends the provider-native
// tools tools. They need the Responses API, so a chain otherwise on Chat
// Completions moves to it.
func (m apiMode) withNativeTools(tools []string) apiMode {
	if m == apiChat && len(tools) > 0 {
		return apiResponses
	}
	return m
}

// chainAPIMode is the one decision of how a service and its fallback chain
// are reached, before any agent settings. blockedBy is the fallback service
// that keeps the chain on Chat Completions for every agent, if one does.
//
// Services that already use Responses (OpenAI, North, and OpenAI-compatible or
// Azure with UseResponsesAPI on) always use it. When a primary that Bifrost
// translates from Responses onto its own native API (Anthropic, Gemini,
// Vertex, Bedrock, Cohere) has a Responses-API fallback (such as direct
// OpenAI), using Responses lets that fallback hit /v1/responses instead of
// /v1/chat/completions (which enforces the legacy 128-tool cap and rejects
// Responses-only models).
//
// A chain that includes a service needing Chat Completions (see
// needsChatCompletions) stays on chat, so an operator's chat choice holds and
// a hop Bifrost would downgrade keeps its parallel tool calls. An OpenAI
// fallback in such a chain gets Chat Completions too, so a model there that
// only takes the Responses API fails. A chain that uses the Responses API
// anyway, because its primary does or an agent enables provider-native tools,
// still loses parallel tool calls on its downgraded hops (see
// AgentRouting.DowngradedFallbacks).
//
// An Azure fallback set to chat must never receive a Responses request: Azure
// cannot take a chat-only custom-provider slot, and Bifrost sends a Responses
// request for an unknown deployment to /responses. Behind a primary that does
// not use the Responses API, it keeps the chain on chat even for an agent with
// native tools, which are then not sent.
func chainAPIMode(primary llm.ServiceConfig, fallbacks []llm.ServiceConfig) (mode apiMode, blockedBy string) {
	switch {
	case llm.ServiceUsesResponsesAPI(primary):
		return apiResponses, ""
	case needsChatCompletions(primary):
		return apiChatOnly, ""
	}
	wantsResponses, hasChatHop := false, false
	for _, fb := range fallbacks {
		switch {
		case fb.Type == llm.ServiceTypeAzure && !llm.ServiceUsesResponsesAPI(fb):
			return apiChatOnly, fb.ID
		case needsChatCompletions(fb):
			hasChatHop = true
		case llm.ServiceUsesResponsesAPI(fb):
			wantsResponses = true
		}
	}
	if wantsResponses && !hasChatHop {
		return apiResponses, ""
	}
	return apiChat, ""
}

// needsChatCompletions reports whether svc must be sent Chat Completions
// requests rather than Responses API ones:
//   - An OpenAI-compatible or Azure service the operator set to chat. Azure
//     cannot take a chat-only custom-provider slot, and Bifrost sends a
//     Responses request for an unknown Azure deployment to /responses.
//   - Mistral, which Bifrost serves by downgrading a Responses request to
//     chat. The downgrade in Bifrost core v1.20.0 (schemas/mux.go) keeps only
//     the first tool call of each streamed chunk, and Mistral streams parallel
//     tool calls in one chunk. A chat-only OpenAI-compatible fallback is
//     downgraded the same way.
//
// Keep this until Bifrost keeps every tool call of a chunk in that downgrade.
func needsChatCompletions(svc llm.ServiceConfig) bool {
	switch svc.Type {
	case llm.ServiceTypeMistral:
		return true
	case llm.ServiceTypeOpenAICompatible, llm.ServiceTypeAzure:
		return !llm.ServiceUsesResponsesAPI(svc)
	default:
		return false
	}
}

// AgentRouting is how an agent's requests reach its service and fallback
// chain. RoutingForAgent decides it for the request path and the bot registry
// alike.
type AgentRouting struct {
	// NativeTools are the agent's provider-native tools that reach the
	// provider: those its service type supports, unless the chain stays on
	// Chat Completions, where they cannot be sent.
	NativeTools []string
	// NativeToolsBlockedBy is the fallback service that keeps the chain on
	// Chat Completions and so drops native tools the agent enables; empty
	// when none does.
	NativeToolsBlockedBy string
	// DowngradedFallbacks are the Mistral and chat-only OpenAI-compatible
	// fallback services of a chain that uses the Responses API for the agent.
	// Bifrost serves them by downgrading the request to chat, and its
	// downgrade in core v1.20.0 (schemas/mux.go) keeps only the first tool
	// call of each streamed chunk.
	DowngradedFallbacks []string
}

// RoutingForAgent decides how the requests of an agent that enables
// enabledNativeTools reach primary and its fallback chain.
func RoutingForAgent(primary llm.ServiceConfig, fallbacks []llm.ServiceConfig, enabledNativeTools []string) AgentRouting {
	mode, blockedBy := chainAPIMode(primary, fallbacks)
	var routing AgentRouting
	tools := filterNativeToolsForServiceType(primary.Type, enabledNativeTools)
	if mode == apiChatOnly && len(tools) > 0 {
		// Native tools need the Responses API, which this chain never uses.
		routing.NativeToolsBlockedBy = blockedBy
		tools = nil
	}
	routing.NativeTools = tools
	if mode.withNativeTools(tools) == apiResponses {
		for _, fb := range fallbacks {
			if fb.Type == llm.ServiceTypeMistral || (fb.Type == llm.ServiceTypeOpenAICompatible && !llm.ServiceUsesResponsesAPI(fb)) {
				routing.DowngradedFallbacks = append(routing.DowngradedFallbacks, fb.ID)
			}
		}
	}
	return routing
}

// NewServiceClient builds the Bifrost client for a service and its fallback
// chain.
func NewServiceClient(serviceConfig llm.ServiceConfig, fallbackServices []llm.ServiceConfig, opts ...ServiceClientOption) (_ *ServiceClient, err error) {
	provider, err := MapServiceTypeToProvider(serviceConfig.Type)
	if err != nil {
		return nil, err
	}

	settings := providerSettingsFromService(provider, serviceConfig)
	if settings.StreamingTimeout <= 0 {
		settings.StreamingTimeout = DefaultStreamingTimeout
	}

	cfg := Config{
		ProviderSettings: settings,
		InputTokenLimit:  serviceConfig.InputTokenLimit,
		OutputTokenLimit: serviceConfig.OutputTokenLimit,
		limits:           newModelLimitResolver(serviceConfig),
	}
	defer func() {
		if err != nil {
			cfg.shutdownModelLimits()
		}
	}()
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	for _, fbSvc := range fallbackServices {
		if fbSvc.Type == llm.ServiceTypeNorth && !llm.ServiceUsesResponsesAPI(serviceConfig) {
			return nil, fmt.Errorf("fallback service %q (Cohere North) requires a primary service that uses the Responses API; %q (%s) does not", fbSvc.ID, serviceConfig.ID, serviceConfig.Type)
		}
		fbEntry, fbErr := serviceConfigToFallbackEntry(fbSvc)
		if fbErr != nil {
			// Fail bot setup rather than silently dropping the fallback: an
			// admin must not believe a fallback is in place when it isn't.
			return nil, fmt.Errorf("fallback service %q cannot be used: %w", fbSvc.ID, fbErr)
		}
		if fbSvc.OutputTokenLimit <= 0 {
			// A fallback hop uses only its output limit, so it detects one
			// only when none is configured.
			fbEntry.limits = newModelLimitResolver(fbSvc)
		}
		cfg.Fallbacks = append(cfg.Fallbacks, fbEntry)
	}

	model, err := New(cfg)
	if err != nil {
		return nil, err
	}
	model.apiMode, _ = chainAPIMode(serviceConfig, fallbackServices)
	return &ServiceClient{
		model:            model,
		serviceConfig:    serviceConfig,
		fallbackServices: slices.Clone(fallbackServices),
	}, nil
}

// WarmModelLimits starts fetching, in the background, the model token limits
// of the service and each fallback that can report them and does not
// configure them, so requests rarely wait for them. An agent that overrides
// the service's model fetches them on its first request instead.
func (c *ServiceClient) WarmModelLimits() {
	for _, entry := range c.model.account.entries {
		entry.limits.warm()
	}
}

// LLM returns the service's LLM, with no agent settings.
func (c *ServiceClient) LLM() *LLM {
	return c.model
}

// Shutdown releases the worker pool shared by LLM and every ForAgent result.
func (c *ServiceClient) Shutdown() {
	c.model.Shutdown()
}

// ModelTokenLimits holds resolved input and output token limits for a model.
// Zero means the provider did not report that limit.
type ModelTokenLimits struct {
	InputTokenLimit  int
	OutputTokenLimit int
}

// ForAgent returns an LLM that sends requests with the agent's model, native
// tools, and reasoning settings over the service's client. Every agent setting
// is per request, so no worker pool is started. Shut down c, never the result.
func (c *ServiceClient) ForAgent(botConfig llm.BotConfig) (*LLM, error) {
	nativeTools := RoutingForAgent(c.serviceConfig, c.fallbackServices, botConfig.EnabledNativeTools).NativeTools
	if len(nativeTools) > 0 {
		for _, fbSvc := range c.fallbackServices {
			if fbSvc.Type == llm.ServiceTypeNorth {
				return nil, fmt.Errorf("fallback service %q (Cohere North) does not support provider-native tools; disable native tools on the agent or remove the fallback", fbSvc.ID)
			}
		}
	}

	agent := *c.model
	if botConfig.Model != "" {
		agent.defaultModel = botConfig.Model
		agent.isModelOverride = botConfig.Model != c.serviceConfig.DefaultModel
	}
	agent.setNativeTools(nativeTools)
	agent.reasoningEnabled = botConfig.ReasoningEnabled
	agent.reasoningEffort = botConfig.ReasoningEffort
	agent.thinkingBudget = botConfig.ThinkingBudget
	return &agent, nil
}

// setNativeTools enables provider-native tools on an agent's model. They need
// the Responses API, so a chain otherwise on Chat Completions moves to it.
func (b *LLM) setNativeTools(tools []string) {
	b.enabledNativeTools = tools
	b.apiMode = b.apiMode.withNativeTools(tools)
}

// providerSettingsFromService maps a ServiceConfig's provider connection fields
// onto ProviderSettings. It does not fill in per-provider URL defaults; bifrost
// has its own and they drift.
func providerSettingsFromService(provider schemas.ModelProvider, svc llm.ServiceConfig) ProviderSettings {
	return ProviderSettings{
		Provider:              provider,
		ServiceType:           svc.Type,
		APIKey:                svc.APIKey,
		APIURL:                normalizeServiceBaseURL(provider, svc),
		OrgID:                 svc.OrgID,
		Region:                svc.Region,
		AWSAccessKeyID:        svc.AWSAccessKeyID,
		AWSSecretAccessKey:    svc.AWSSecretAccessKey,
		VertexProjectID:       svc.VertexProjectID,
		VertexProjectNumber:   svc.VertexProjectNumber,
		VertexAuthCredentials: svc.VertexAuthCredentials,
		DefaultModel:          svc.DefaultModel,
		StreamingTimeout:      time.Duration(svc.StreamingTimeoutSeconds) * time.Second,
		DisableStore:          svc.Type == llm.ServiceTypeNorth,
	}
}

// serviceConfigToFallbackEntry converts a ServiceConfig into a FallbackEntry
// for registration with the Bifrost client.
func serviceConfigToFallbackEntry(svc llm.ServiceConfig) (FallbackEntry, error) {
	provider, err := MapServiceTypeToProvider(svc.Type)
	if err != nil {
		return FallbackEntry{}, err
	}

	// Unlike the primary path, fallbacks pin explicit base URLs for Cohere and
	// Mistral when none is configured.
	if svc.APIURL == "" {
		switch svc.Type {
		case llm.ServiceTypeCohere:
			svc.APIURL = "https://api.cohere.ai/compatibility/v1"
		case llm.ServiceTypeMistral:
			svc.APIURL = "https://api.mistral.ai/v1"
		}
	}

	return FallbackEntry{
		ProviderSettings: providerSettingsFromService(provider, svc),
		ID:               svc.ID,
		OutputTokenLimit: svc.OutputTokenLimit,
		// Credential-based providers like Bedrock authenticate without an API
		// key, so an empty key does not make them keyless.
		IsKeyLess: svc.APIKey == "" && provider != schemas.Bedrock,
		// An OpenAI-base fallback that does not itself use the Responses API
		// (e.g. a local Ollama/vLLM server) must be registered chat-only so
		// Bifrost downgrades Responses-API requests instead of failing on
		// /v1/responses. Other base providers handle the Responses API natively.
		ChatOnly: provider == schemas.OpenAI && !llm.ServiceUsesResponsesAPI(svc),
	}, nil
}

// normalizeServiceBaseURL applies the per-service-type base-URL rewrite so
// Bifrost's /v1/... paths land on the right host prefix.
func normalizeServiceBaseURL(provider schemas.ModelProvider, svc llm.ServiceConfig) string {
	if svc.Type == llm.ServiceTypeNorth {
		return normalizeNorthBaseURL(svc.APIURL)
	}
	return normalizeOpenAIBaseURL(provider, svc.APIURL)
}

// normalizeNorthBaseURL turns an admin-entered instance URL into the
// OpenAI-compatible base Bifrost expects (scheme://host/api). Admins may
// enter the instance root, a trailing /api, or /api/v1; the result is always
// the /api prefix so Bifrost's /v1/responses (and /v2/models listing) land
// on the right paths.
func normalizeNorthBaseURL(apiURL string) string {
	if apiURL == "" {
		return ""
	}
	apiURL = strings.TrimRight(apiURL, "/")
	apiURL = strings.TrimSuffix(apiURL, "/v1")
	apiURL = strings.TrimRight(apiURL, "/")
	if !strings.HasSuffix(apiURL, "/api") {
		apiURL += "/api"
	}
	return apiURL
}

// normalizeOpenAIBaseURL strips a trailing /v1 suffix from API URLs for OpenAI-type providers.
// Bifrost constructs full request paths starting with /v1/ (e.g., /v1/chat/completions,
// /v1/responses), so the base URL must not include a /v1 suffix. This maintains backward
// compatibility with URLs like "https://api.openai.com/v1" which were handled correctly
// by the previous OpenAI Go SDK.
func normalizeOpenAIBaseURL(provider schemas.ModelProvider, apiURL string) string {
	if provider == schemas.OpenAI && apiURL != "" {
		apiURL = strings.TrimRight(apiURL, "/")
		apiURL = strings.TrimSuffix(apiURL, "/v1")
	}
	return apiURL
}

// IsSupported returns true if the service type is supported by Bifrost.
func IsSupported(serviceType string) bool {
	switch serviceType {
	case llm.ServiceTypeOpenAI,
		llm.ServiceTypeOpenAICompatible,
		llm.ServiceTypeAzure,
		llm.ServiceTypeAnthropic,
		llm.ServiceTypeBedrock,
		llm.ServiceTypeCohere,
		llm.ServiceTypeMistral,
		llm.ServiceTypeGemini,
		llm.ServiceTypeVertex,
		llm.ServiceTypeNorth:
		return true
	default:
		return false
	}
}
