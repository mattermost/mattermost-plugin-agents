// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package bifrost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// A caller that cancels its context and stops reading a stream must not leave
// the stream's goroutines blocked on a send. The completion span ends when
// they finish, so an exported span shows that nothing is left behind.
func TestAbandonedStreamEndsItsGoroutines(t *testing.T) {
	tests := []struct {
		name         string
		useResponses bool
		path         string
		write        func(http.ResponseWriter)
	}{
		{name: "chat completions", path: "/v1/chat/completions", write: chatToolCallSSE},
		{name: "responses", useResponses: true, path: "/v1/responses", write: responsesToolCallSSE},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			previous := otel.GetTracerProvider()
			exporter := tracetest.NewInMemoryExporter()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
			otel.SetTracerProvider(tp)
			t.Cleanup(func() {
				_ = tp.Shutdown(context.Background())
				otel.SetTracerProvider(previous)
			})

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.path {
					http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
					return
				}
				tc.write(w)
			}))
			defer server.Close()

			service := llm.ServiceConfig{
				ID:              "svc",
				Type:            llm.ServiceTypeOpenAICompatible,
				APIKey:          "key",
				APIURL:          server.URL,
				DefaultModel:    "model",
				UseResponsesAPI: tc.useResponses,
			}
			lm, err := NewFromServiceConfig(service, llm.BotConfig{ID: "bot", ServiceID: service.ID}, nil)
			require.NoError(t, err)
			defer lm.Shutdown()

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stream, err := lm.ChatCompletion(ctx, llm.CompletionRequest{
				Posts: []llm.Post{{Role: llm.PostRoleUser, Message: "hi"}},
			})
			require.NoError(t, err)

			// Read one event, then walk away without draining the rest.
			<-stream.Stream
			cancel()

			require.Eventually(t, func() bool {
				return slices.ContainsFunc(exporter.GetSpans(), func(s tracetest.SpanStub) bool {
					return s.Name == "llm chat completion"
				})
			}, 5*time.Second, 10*time.Millisecond, "the abandoned stream's goroutines never finished")
		})
	}
}
