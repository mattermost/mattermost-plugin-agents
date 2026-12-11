// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package websearch

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func tinyfishPayload(n int) string {
	items := []string{
		`{"position":1,"site_name":"go.dev","title":" The Go Programming Language ","url":" https://go.dev/ ","snippet":" Build simple, secure, scalable systems with Go. "}`,
		`{"position":2,"site_name":"go.dev","title":"A Tour of Go","url":"https://go.dev/tour/","snippet":"Interactive Go tutorial","date":"2026-01-01"}`,
		`{"position":3,"site_name":"wikipedia.org","title":"Go (programming language)","url":"https://en.wikipedia.org/wiki/Go_(programming_language)","snippet":"Go is a statically typed language."}`,
	}
	return fmt.Sprintf(`{"query":"golang programming","results":[%s],"total_results":%d,"page":0}`, strings.Join(items[:n], ","), n)
}

func TestTinyFishProvider(t *testing.T) {
	tests := []struct {
		name            string
		handler         http.HandlerFunc
		apiURLSuffix    string
		nilClient       bool
		limit           int
		wantErr         bool
		wantErrContains string
		wantLen         int
		checkFirst      *SearchResult
	}{
		{
			name: "successful search returns trimmed results",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tinyfishPayload(3)))
			},
			limit:   5,
			wantLen: 3,
			checkFirst: &SearchResult{
				Title:   "The Go Programming Language",
				URL:     "https://go.dev/",
				Snippet: "Build simple, secure, scalable systems with Go.",
			},
		},
		{
			name: "truncates results to the requested limit",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tinyfishPayload(3)))
			},
			limit:   2,
			wantLen: 2,
		},
		{
			name: "zero limit falls back to five",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tinyfishPayload(3)))
			},
			limit:   0,
			wantLen: 3,
		},
		{
			name: "results without a URL are dropped",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"results":[{"title":"no url","url":" ","snippet":"x"},{"title":"ok","url":"https://ok.example","snippet":"y"}]}`))
			},
			limit:   5,
			wantLen: 1,
			checkFirst: &SearchResult{
				Title:   "ok",
				URL:     "https://ok.example",
				Snippet: "y",
			},
		},
		{
			name: "trailing slash in API URL is tolerated",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tinyfishPayload(1)))
			},
			apiURLSuffix: "/",
			limit:        5,
			wantLen:      1,
		},
		{
			name: "401 points at the API key",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":"INVALID_API_KEY","message":"bad key"}}`))
			},
			limit:           5,
			wantErr:         true,
			wantErrContains: "API key",
		},
		{
			name: "429 is reported as rate limiting",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusTooManyRequests)
			},
			limit:           5,
			wantErr:         true,
			wantErrContains: "rate limited",
		},
		{
			name: "non-200 status returns error",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			},
			limit:   5,
			wantErr: true,
		},
		{
			name: "malformed body returns error",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`not json`))
			},
			limit:   5,
			wantErr: true,
		},
		{
			name: "empty results are returned as empty slice",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"query":"golang programming","results":[],"total_results":0,"page":0}`))
			},
			limit:   5,
			wantLen: 0,
		},
		{
			name:      "nil http client returns error",
			nilClient: true,
			limit:     5,
			wantErr:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			apiURL := "http://example.invalid"
			client := http.DefaultClient
			if tc.nilClient {
				client = nil
			} else {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, http.MethodGet, r.Method)
					assert.Equal(t, "/", r.URL.Path)
					assert.Equal(t, "golang programming", r.URL.Query().Get("query"))
					assert.Equal(t, "test-key", r.Header.Get("X-API-Key"))
					assert.Empty(t, r.URL.Query().Get("api_key"), "the key must not travel in the URL")
					w.Header().Set("Content-Type", "application/json")
					tc.handler(w, r)
				}))
				defer server.Close()
				apiURL = server.URL + tc.apiURLSuffix
			}

			provider := NewTinyFishProvider("test-key", apiURL, client, &mockLogger{})
			resp, err := provider.Search(context.Background(), "golang programming", tc.limit)

			if tc.wantErr {
				require.Error(t, err)
				assert.NotContains(t, err.Error(), "test-key")
				if tc.wantErrContains != "" {
					require.Contains(t, err.Error(), tc.wantErrContains)
				}
				return
			}

			require.NoError(t, err)
			require.Len(t, resp.Results, tc.wantLen)
			require.Empty(t, resp.Answer)
			if tc.checkFirst != nil {
				require.Equal(t, *tc.checkFirst, resp.Results[0])
			}
		})
	}
}

func TestNewTinyFishProviderDefaultsToPublicEndpoint(t *testing.T) {
	assert.Equal(t, defaultTinyFishSearchEndpoint, NewTinyFishProvider("k", "", http.DefaultClient, nil).apiURL)
}
