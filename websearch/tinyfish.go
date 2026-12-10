// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package websearch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/mattermost/mattermost-plugin-agents/v2/telemetry"
	"go.opentelemetry.io/otel/trace"
)

const defaultTinyFishSearchEndpoint = "https://api.search.tinyfish.ai"

// TinyFishProvider implements the Provider interface for the TinyFish Search
// API (GET /?query=..., key in the X-API-Key header).
type TinyFishProvider struct {
	apiKey     string
	apiURL     string
	httpClient *http.Client
	logger     Logger
}

// NewTinyFishProvider creates a new TinyFishProvider instance. apiURL is
// optional and defaults to the public TinyFish Search endpoint.
func NewTinyFishProvider(apiKey, apiURL string, httpClient *http.Client, logger Logger) *TinyFishProvider {
	apiURL = strings.TrimRight(strings.TrimSpace(apiURL), "/")
	if apiURL == "" {
		apiURL = defaultTinyFishSearchEndpoint
	}
	return &TinyFishProvider{
		apiKey:     apiKey,
		apiURL:     apiURL,
		httpClient: httpClient,
		logger:     logger,
	}
}

// tinyfishFailSpan records an error on the span with a stage label. Only the
// failure stage and HTTP status code are attached, never the query or key.
func tinyfishFailSpan(span trace.Span, stage string, statusCode int) {
	span.SetAttributes(telemetry.WebSearchFailStage.String(stage))
	if statusCode > 0 {
		span.SetAttributes(telemetry.WebSearchStatusCode.Int(statusCode))
	}
	failSpanFixed(span, "tinyfish web search failed: "+stage)
}

// Search performs a TinyFish search and returns the results.
func (p *TinyFishProvider) Search(ctx context.Context, query string, limit int) (*SearchResponse, error) {
	if limit <= 0 {
		limit = 5
	}
	if limit > 10 {
		limit = 10
	}

	ctx, span := telemetry.Tracer().Start(ctx, "tinyfish web search",
		trace.WithAttributes(
			telemetry.WebSearchProvider.String("tinyfish"),
			telemetry.WebSearchResultLimit.Int(limit),
		),
	)
	defer span.End()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.apiURL+"/", nil)
	if err != nil {
		err = fmt.Errorf("failed to create web search request: %w", err)
		tinyfishFailSpan(span, "create_request", 0)
		return nil, err
	}

	values := url.Values{}
	values.Set("query", query)
	req.URL.RawQuery = values.Encode()
	req.Header.Set("X-API-Key", p.apiKey)
	req.Header.Set("Accept", "application/json")

	client := p.httpClient
	if client == nil {
		if p.logger != nil {
			p.logger.Error("web search http client is not configured")
		}
		err = fmt.Errorf("web search http client is not configured")
		tinyfishFailSpan(span, "nil_http_client", 0)
		return nil, err
	}

	resp, err := client.Do(req)
	if err != nil {
		if p.logger != nil {
			p.logger.Error("tinyfish web search request failed", "error", redactTransportError(err))
		}
		err = fmt.Errorf("tinyfish web search request failed: %w", redactTransportError(err))
		tinyfishFailSpan(span, "http_request", 0)
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		err = fmt.Errorf("tinyfish web search request failed: status %s (check the TinyFish API key)", resp.Status)
		tinyfishFailSpan(span, "http_status", resp.StatusCode)
		return nil, err
	case resp.StatusCode == http.StatusTooManyRequests:
		err = fmt.Errorf("tinyfish web search request failed: status %s (rate limited, try again shortly)", resp.Status)
		tinyfishFailSpan(span, "http_status", resp.StatusCode)
		return nil, err
	case resp.StatusCode != http.StatusOK:
		err = fmt.Errorf("tinyfish web search request failed: status %s", resp.Status)
		tinyfishFailSpan(span, "http_status", resp.StatusCode)
		return nil, err
	}

	var payload tinyfishSearchResponse
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		err = fmt.Errorf("failed to decode tinyfish web search response: %w", err)
		tinyfishFailSpan(span, "decode_response", resp.StatusCode)
		return nil, err
	}

	results := make([]SearchResult, 0, min(len(payload.Results), limit))
	for _, item := range payload.Results {
		if len(results) >= limit {
			break
		}
		resultURL := strings.TrimSpace(item.URL)
		if resultURL == "" {
			continue
		}
		results = append(results, SearchResult{
			Title:   strings.TrimSpace(item.Title),
			URL:     resultURL,
			Snippet: strings.TrimSpace(item.Snippet),
		})
	}

	return &SearchResponse{
		Answer:  "", // TinyFish returns ranked results, not a pre-formatted answer
		Results: results,
	}, nil
}

type tinyfishSearchResponse struct {
	Results []struct {
		Title   string `json:"title"`
		URL     string `json:"url"`
		Snippet string `json:"snippet"`
	} `json:"results"`
}
