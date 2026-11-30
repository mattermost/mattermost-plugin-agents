// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

const (
	northModelsPageLimit    = 100
	northModelsMaxPages     = 20
	modelsFetchTimeout      = 30 * time.Second
	northModelsMaxBodyBytes = 4 << 20
)

var modelsHTTPClient = &http.Client{
	Timeout:   modelsFetchTimeout,
	Transport: realtimeTransport,
	// Credentials belong only to the configured origin.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func positiveIntPtr(v *int) *int {
	if v == nil || *v <= 0 {
		return nil
	}
	n := *v
	return &n
}

func firstPositiveIntPtr(vals ...*int) *int {
	for _, v := range vals {
		if p := positiveIntPtr(v); p != nil {
			return p
		}
	}
	return nil
}

// FetchModelsConfig holds configuration for fetching models.
type FetchModelsConfig struct {
	Provider schemas.ModelProvider
	APIKey   string
	APIURL   string
	OrgID    string

	// Region applies to providers that require a region to list models
	// (Vertex AI, Bedrock).
	Region string

	// Vertex AI credentials. Empty AuthCredentials signals ADC / attached IAM.
	VertexProjectID       string
	VertexProjectNumber   string
	VertexAuthCredentials string
}

// FetchModels retrieves the list of available models from a provider using Bifrost.
func FetchModels(ctx context.Context, cfg FetchModelsConfig) ([]llm.ModelInfo, error) {
	account := &providerAccount{
		Provider:              cfg.Provider,
		APIKey:                cfg.APIKey,
		APIURL:                cfg.APIURL,
		OrgID:                 cfg.OrgID,
		Region:                cfg.Region,
		VertexProjectID:       cfg.VertexProjectID,
		VertexProjectNumber:   cfg.VertexProjectNumber,
		VertexAuthCredentials: cfg.VertexAuthCredentials,
	}

	client, err := newBifrostClient(account, cfg.APIKey)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize Bifrost client for model listing: %w", err)
	}
	defer client.Shutdown()

	bifrostCtx := schemas.NewBifrostContext(ctx, schemas.NoDeadline)
	trackAttemptErrors(bifrostCtx)

	req := &schemas.BifrostListModelsRequest{
		Provider: cfg.Provider,
	}

	resp, bifrostErr := client.ListAllModels(bifrostCtx, req)
	if bifrostErr != nil {
		return nil, providerError(bifrostCtx, nil, "bifrost list models error", bifrostErr, cfg.APIKey)
	}

	if resp == nil {
		return []llm.ModelInfo{}, nil
	}

	return convertBifrostModels(resp.Data), nil
}

func convertBifrostModels(in []schemas.Model) []llm.ModelInfo {
	out := make([]llm.ModelInfo, 0, len(in))
	for _, m := range in {
		modelID := m.ID
		if idx := strings.Index(modelID, "/"); idx >= 0 {
			modelID = modelID[idx+1:]
		}
		displayName := modelID
		if m.Name != nil && *m.Name != "" {
			displayName = *m.Name
		}
		// Cohere, Mistral, and Groq (via the OpenAI client) publish only
		// ContextLength; fall back to it for the input cap.
		contextLen := positiveIntPtr(m.ContextLength)
		inputLimit := firstPositiveIntPtr(m.MaxInputTokens, contextLen)
		out = append(out, llm.ModelInfo{
			ID:               modelID,
			DisplayName:      displayName,
			InputTokenLimit:  inputLimit,
			OutputTokenLimit: positiveIntPtr(m.MaxOutputTokens),
			ContextLength:    contextLen,
		})
	}
	return out
}

// SupportsModelLimitAutoDetect reports whether svc is a valid service whose
// model-listing endpoint can publish input or output token limits.
func SupportsModelLimitAutoDetect(svc llm.ServiceConfig) bool {
	if !llm.IsValidService(svc) {
		return false
	}
	switch svc.Type {
	case llm.ServiceTypeAnthropic,
		llm.ServiceTypeGemini,
		llm.ServiceTypeNorth,
		llm.ServiceTypeOpenAICompatible,
		llm.ServiceTypeCohere,
		llm.ServiceTypeMistral:
		return true
	default:
		return false
	}
}

// ModelListingIdentity captures every ServiceConfig field that determines
// which upstream provider, endpoint, and model catalog FetchModelsForService
// queries. Backfills and model-override lookups bind fetched metadata to this
// identity so a concurrent edit changing a service's endpoint, type, or
// credentials cannot apply limits from the previous upstream.
type ModelListingIdentity struct {
	ID                    string
	Type                  string
	APIURL                string
	APIKey                string
	OrgID                 string
	Region                string
	VertexProjectID       string
	VertexProjectNumber   string
	VertexAuthCredentials string
}

// ServiceModelListingIdentity extracts the model-listing identity of svc.
func ServiceModelListingIdentity(svc llm.ServiceConfig) ModelListingIdentity {
	return ModelListingIdentity{
		ID:                    svc.ID,
		Type:                  svc.Type,
		APIURL:                svc.APIURL,
		APIKey:                svc.APIKey,
		OrgID:                 svc.OrgID,
		Region:                svc.Region,
		VertexProjectID:       svc.VertexProjectID,
		VertexProjectNumber:   svc.VertexProjectNumber,
		VertexAuthCredentials: svc.VertexAuthCredentials,
	}
}

// FindModelTokenLimits returns the reported input and output token limits for
// model from a fetched model list. Matching prefers exact ID, then matches
// after stripping a leading provider/ prefix, then case-insensitive equality.
func FindModelTokenLimits(models []llm.ModelInfo, model string) (ModelTokenLimits, bool) {
	model = strings.TrimSpace(model)
	if model == "" {
		return ModelTokenLimits{}, false
	}

	stripped := model
	if idx := strings.Index(stripped, "/"); idx >= 0 {
		stripped = stripped[idx+1:]
	}

	extract := func(m llm.ModelInfo) (ModelTokenLimits, bool) {
		var limits ModelTokenLimits
		if m.InputTokenLimit != nil && *m.InputTokenLimit > 0 {
			limits.InputTokenLimit = *m.InputTokenLimit
		} else if m.ContextLength != nil && *m.ContextLength > 0 {
			limits.InputTokenLimit = *m.ContextLength
		}
		if m.OutputTokenLimit != nil && *m.OutputTokenLimit > 0 {
			limits.OutputTokenLimit = *m.OutputTokenLimit
		}
		return limits, limits.InputTokenLimit > 0 || limits.OutputTokenLimit > 0
	}

	for _, m := range models {
		if m.ID == model {
			return extract(m)
		}
	}
	if stripped != model {
		for _, m := range models {
			if m.ID == stripped {
				return extract(m)
			}
		}
	}
	for _, m := range models {
		if strings.EqualFold(m.ID, model) || (stripped != model && strings.EqualFold(m.ID, stripped)) {
			return extract(m)
		}
	}
	return ModelTokenLimits{}, false
}

// FetchModelsForService fetches models for a given service configuration. This
// handles provider-specific credentials (for example, Vertex AI's project ID,
// region, and service-account JSON) that cannot be expressed as a single API
// key. The admin handler builds a ServiceConfig from raw type/key/url fields
// and calls this, so North and OpenAI-compatible listing share the same entry point.
func FetchModelsForService(ctx context.Context, svc llm.ServiceConfig) ([]llm.ModelInfo, error) {
	if svc.Type == llm.ServiceTypeNorth {
		return fetchNorthModels(ctx, svc.APIURL, svc.APIKey)
	}
	if svc.Type == llm.ServiceTypeOpenAICompatible && strings.TrimSpace(svc.APIURL) != "" {
		return fetchOpenAICompatibleModels(ctx, svc.APIURL, svc.APIKey, svc.OrgID)
	}

	provider, err := MapServiceTypeToProvider(svc.Type)
	if err != nil {
		return nil, fmt.Errorf("model fetching not supported for service type: %s", svc.Type)
	}

	return FetchModels(ctx, FetchModelsConfig{
		Provider:              provider,
		APIKey:                svc.APIKey,
		APIURL:                normalizeOpenAIBaseURL(provider, svc.APIURL),
		OrgID:                 svc.OrgID,
		Region:                svc.Region,
		VertexProjectID:       svc.VertexProjectID,
		VertexProjectNumber:   svc.VertexProjectNumber,
		VertexAuthCredentials: svc.VertexAuthCredentials,
	})
}

type openAICompatibleModel struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	DisplayName         string `json:"display_name"`
	MaxInputTokens      *int   `json:"max_input_tokens"`
	MaxModelLen         *int   `json:"max_model_len"`
	ContextLength       *int   `json:"context_length"`
	ContextWindow       *int   `json:"context_window"`
	MaxContextLength    *int   `json:"max_context_length"`
	MaxOutputTokens     *int   `json:"max_output_tokens"`
	MaxCompletionTokens *int   `json:"max_completion_tokens"`
	MaxTokens           *int   `json:"max_tokens"`
	TopProvider         *struct {
		ContextLength       *int `json:"context_length"`
		MaxCompletionTokens *int `json:"max_completion_tokens"`
	} `json:"top_provider"`
}

// fetchOpenAICompatibleModels fetches GET {normalizedBase}/v1/models directly so
// provider-specific token-limit metadata from local and third-party OpenAI-compatible
// servers (such as vLLM's max_model_len, OpenRouter/LM Studio's context_length,
// Groq's context_window, and max_output_tokens/max_completion_tokens/max_tokens)
// is preserved instead of dropped by Bifrost's OpenAI model struct.
func fetchOpenAICompatibleModels(ctx context.Context, apiURL, apiKey, orgID string) ([]llm.ModelInfo, error) {
	normalized := normalizeOpenAIBaseURL(schemas.OpenAI, strings.TrimSpace(apiURL))
	if normalized == "" {
		return nil, fmt.Errorf("api URL is required")
	}

	baseURL, err := ParseRealtimeBaseURL(normalized)
	if err != nil {
		return nil, fmt.Errorf("invalid OpenAI-compatible API URL: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, modelsFetchTimeout)
	defer cancel()

	if err = checkProxyTargetURL(ctx, baseURL); err != nil {
		return nil, llm.SanitizeProviderError(fmt.Errorf("OpenAI-compatible models request blocked: %w", err), apiKey)
	}

	endpointURL := *baseURL
	endpointURL.Path = strings.TrimRight(endpointURL.Path, "/") + "/v1/models"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpointURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("OpenAI-compatible models request: %w", err)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	if orgID != "" {
		req.Header.Set("OpenAI-Organization", orgID)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := modelsHTTPClient.Do(req)
	if err != nil {
		return nil, llm.SanitizeProviderError(fmt.Errorf("OpenAI-compatible models request failed: %w", err), apiKey)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, northModelsMaxBodyBytes+1))
	resp.Body.Close()
	if readErr != nil {
		return nil, llm.SanitizeProviderError(fmt.Errorf("reading OpenAI-compatible models response: %w", readErr), apiKey)
	}
	if len(body) > northModelsMaxBodyBytes {
		return nil, fmt.Errorf("OpenAI-compatible models response exceeded %d bytes", northModelsMaxBodyBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, llm.SanitizeProviderError(fmt.Errorf("OpenAI-compatible models request failed with status %d", resp.StatusCode), apiKey)
	}

	var rawModels []openAICompatibleModel
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &rawModels); err != nil {
			return nil, llm.SanitizeProviderError(fmt.Errorf("decoding OpenAI-compatible models response: %w", err), apiKey)
		}
	} else {
		var envelope struct {
			Data []openAICompatibleModel `json:"data"`
		}
		if err := json.Unmarshal(trimmed, &envelope); err != nil {
			return nil, llm.SanitizeProviderError(fmt.Errorf("decoding OpenAI-compatible models response: %w", err), apiKey)
		}
		rawModels = envelope.Data
	}

	models := make([]llm.ModelInfo, 0, len(rawModels))
	for _, m := range rawModels {
		if m.ID == "" {
			continue
		}
		displayName := m.DisplayName
		if displayName == "" {
			displayName = m.Name
		}
		if displayName == "" {
			displayName = m.ID
		}

		var topContext, topOutput *int
		if m.TopProvider != nil {
			topContext = m.TopProvider.ContextLength
			topOutput = m.TopProvider.MaxCompletionTokens
		}
		contextLen := firstPositiveIntPtr(m.ContextLength, m.ContextWindow, m.MaxModelLen, m.MaxContextLength, topContext)
		inputLimit := firstPositiveIntPtr(m.MaxInputTokens, contextLen)
		outputLimit := firstPositiveIntPtr(m.MaxOutputTokens, m.MaxCompletionTokens, m.MaxTokens, topOutput)

		models = append(models, llm.ModelInfo{
			ID:               m.ID,
			DisplayName:      displayName,
			InputTokenLimit:  inputLimit,
			OutputTokenLimit: outputLimit,
			ContextLength:    contextLen,
		})
	}

	return models, nil
}

type northModelsResponse struct {
	Data      []northModel `json:"data"`
	NextToken string       `json:"next_token"`
}

type northModel struct {
	Name          string `json:"name"`
	DisplayName   string `json:"display_name"`
	ContextLength *int   `json:"context_length"`
	MaxTokens     *int   `json:"max_tokens"`
}

// fetchNorthModels lists models from GET {normalizedBase}/v2/models. It does
// not use Bifrost: that path hits /v1/models, which returns unusable labels.
func fetchNorthModels(ctx context.Context, apiURL, apiKey string) ([]llm.ModelInfo, error) {
	base := normalizeNorthBaseURL(apiURL)
	if base == "" {
		return nil, fmt.Errorf("api URL is required")
	}

	baseURL, err := ParseRealtimeBaseURL(base)
	if err != nil {
		return nil, fmt.Errorf("invalid north models URL: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, modelsFetchTimeout)
	defer cancel()

	if err = checkProxyTargetURL(ctx, baseURL); err != nil {
		return nil, llm.SanitizeProviderError(fmt.Errorf("north models request blocked: %w", err), apiKey)
	}

	var models []llm.ModelInfo
	nextToken := ""
	for range northModelsMaxPages {
		u := *baseURL
		u.Path = strings.TrimRight(u.Path, "/") + "/v2/models"
		q := u.Query()
		q.Set("limit", fmt.Sprintf("%d", northModelsPageLimit))
		if nextToken != "" {
			q.Set("next_token", nextToken)
		}
		u.RawQuery = q.Encode()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, fmt.Errorf("north models request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Accept", "application/json")

		resp, err := modelsHTTPClient.Do(req)
		if err != nil {
			return nil, llm.SanitizeProviderError(fmt.Errorf("north models request failed: %w", err), apiKey)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, northModelsMaxBodyBytes+1))
		resp.Body.Close()
		if readErr != nil {
			return nil, llm.SanitizeProviderError(fmt.Errorf("reading north models response: %w", readErr), apiKey)
		}
		if len(body) > northModelsMaxBodyBytes {
			return nil, fmt.Errorf("north models response exceeded %d bytes", northModelsMaxBodyBytes)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, llm.SanitizeProviderError(fmt.Errorf("north models request failed with status %d", resp.StatusCode), apiKey)
		}

		var parsed northModelsResponse
		if err := json.Unmarshal(body, &parsed); err != nil {
			return nil, llm.SanitizeProviderError(fmt.Errorf("decoding north models response: %w", err), apiKey)
		}

		for _, m := range parsed.Data {
			if m.Name == "" {
				continue
			}
			displayName := m.DisplayName
			if displayName == "" {
				displayName = m.Name
			}
			contextLen := positiveIntPtr(m.ContextLength)
			models = append(models, llm.ModelInfo{
				ID:               m.Name,
				DisplayName:      displayName,
				InputTokenLimit:  contextLen,
				OutputTokenLimit: positiveIntPtr(m.MaxTokens),
				ContextLength:    contextLen,
			})
		}

		if parsed.NextToken == "" {
			break
		}
		nextToken = parsed.NextToken
	}

	if models == nil {
		models = []llm.ModelInfo{}
	}
	return models, nil
}
