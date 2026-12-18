// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// TestBedrockDialsConfiguredEndpoint checks which host a Bedrock completion
// connects to, by routing it through a forward proxy that records each CONNECT
// target and refuses the tunnel.
func TestBedrockDialsConfiguredEndpoint(t *testing.T) {
	tests := []struct {
		name     string
		apiURL   string
		region   string
		wantHost string
	}{
		{
			name:     "custom endpoint URL in an ISO partition",
			apiURL:   "https://bedrock-runtime.us-iso-east-1.c2s.ic.gov",
			region:   "us-iso-east-1",
			wantHost: "bedrock-runtime.us-iso-east-1.c2s.ic.gov:443",
		},
		{
			name:     "custom VPC endpoint URL with a trailing path",
			apiURL:   "https://vpce-0abc123-x1y2z3.bedrock-runtime.us-east-1.vpce.amazonaws.com/",
			region:   "us-east-1",
			wantHost: "vpce-0abc123-x1y2z3.bedrock-runtime.us-east-1.vpce.amazonaws.com:443",
		},
		{
			name:     "no custom endpoint uses the public regional host",
			region:   "us-gov-west-1",
			wantHost: "bedrock-runtime.us-gov-west-1.amazonaws.com:443",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			var connectHosts []string
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodConnect {
					mu.Lock()
					connectHosts = append(connectHosts, r.Host)
					mu.Unlock()
				}
				w.WriteHeader(http.StatusForbidden)
			}))
			defer proxy.Close()

			t.Setenv("HTTPS_PROXY", proxy.URL)
			t.Setenv("https_proxy", proxy.URL)
			t.Setenv("NO_PROXY", "")
			t.Setenv("no_proxy", "")

			service := llm.ServiceConfig{
				ID:                 "svc",
				Type:               llm.ServiceTypeBedrock,
				APIURL:             tt.apiURL,
				Region:             tt.region,
				AWSAccessKeyID:     "AKIAEXAMPLE",
				AWSSecretAccessKey: "secret",
				DefaultModel:       "anthropic.claude-sonnet-4-6",
			}
			bot := llm.BotConfig{ID: "bot-1", ServiceID: service.ID, DisableTools: true}

			llmInstance, err := NewFromServiceConfig(service, bot, nil)
			require.NoError(t, err)
			defer llmInstance.Shutdown()

			_, err = llmInstance.ChatCompletionNoStream(
				context.Background(),
				llm.CompletionRequest{Posts: []llm.Post{{Role: llm.PostRoleUser, Message: "hi"}}},
				llm.WithToolsDisabled(),
			)
			require.Error(t, err)

			mu.Lock()
			defer mu.Unlock()
			require.NotEmpty(t, connectHosts)
			for _, host := range connectHosts {
				require.Equal(t, tt.wantHost, host)
			}
		})
	}
}
