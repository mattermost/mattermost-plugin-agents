// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/dictation"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm/llmtest"
)

// useAzure points the dictation service at a fake Azure OpenAI resource
// whose endpoint is the fake's URL plus suffix.
func (e *dictationEnv) useAzure(t *testing.T, suffix string) {
	t.Helper()
	fake := llmtest.NewFakeAzureRealtime()
	t.Cleanup(fake.Close)
	e.fake = fake
	e.config.services[1].Type = llm.ServiceTypeAzure
	e.config.services[1].APIURL = fake.URL() + suffix
}

func TestCreateDictationSessionAzure(t *testing.T) {
	tests := []struct {
		name       string
		suffix     string
		setup      func(e *dictationEnv)
		wantStatus int
		wantCalls  int
	}{
		{name: "resource endpoint", wantStatus: http.StatusCreated, wantCalls: 1},
		{name: "endpoint with a trailing slash", suffix: "/", wantStatus: http.StatusCreated, wantCalls: 1},
		{name: "endpoint ending in /openai", suffix: "/openai/", wantStatus: http.StatusCreated, wantCalls: 1},
		{
			name:       "token mint refused",
			setup:      func(e *dictationEnv) { e.fake.TokenStatus = http.StatusUnauthorized },
			wantStatus: http.StatusBadGateway,
		},
		{
			name:       "deployment not named after its model",
			setup:      func(e *dictationEnv) { e.config.dictation.Model = "dictation-prod" },
			wantStatus: http.StatusServiceUnavailable,
		},
		{
			name:       "no endpoint",
			setup:      func(e *dictationEnv) { e.config.services[1].APIURL = "" },
			wantStatus: http.StatusServiceUnavailable,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupDictationEnv(t, enterprise.LevelEnterprise)
			defer e.Cleanup(t)
			e.useAzure(t, tt.suffix)
			if tt.setup != nil {
				tt.setup(e)
			}

			recorder := e.postSession(offerBody(testOffer))
			require.Equal(t, tt.wantStatus, recorder.Code, recorder.Body.String())
			assert.Equal(t, tt.wantCalls, e.fake.CallCount())
			assert.NotContains(t, recorder.Body.String(), dictationAPIKey)
			assert.NotContains(t, recorder.Body.String(), "ek_test", "the call token never leaves the server")
			if tt.wantStatus != http.StatusCreated {
				return
			}

			var body map[string]any
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
			assert.Equal(t, llmtest.FakeAnswerSDP, body["sdp"])
			assert.Equal(t, llm.ServiceTypeAzure, body["provider"])

			// The token was minted with the key for the same session, and only
			// the token created the call.
			require.Len(t, e.fake.TokenSessions(), 1)
			assert.JSONEq(t, string(e.fake.Sessions()[0]), string(e.fake.TokenSessions()[0]))
			assert.Equal(t, []string{"Bearer ek_test_1"}, e.fake.AuthHeaders())
			callID := e.fake.LastCallID()
			require.True(t, e.fake.WaitAttached(callID, 5*time.Second), "the sideband attaches with the key")

			// The session is enforced and ended the same way as on OpenAI.
			require.NoError(t, e.fake.SendEvent(callID, llmtest.SessionUpdated("gpt-4o-transcribe", []string{"en"}, nil, nil)))
			end := e.waitEnd(t)
			assert.Equal(t, dictation.EndReasonPolicy, end.reason)
			e.requireHungUp(t, callID)
			for _, key := range e.fake.APIKeys() {
				assert.Equal(t, dictationAPIKey, key)
			}
		})
	}
}

func TestEndDictationSessionAzure(t *testing.T) {
	e := setupDictationEnv(t, enterprise.LevelEnterprise)
	defer e.Cleanup(t)
	e.useAzure(t, "")
	sessionID, callID := e.startSession(t)

	req := httptest.NewRequest(http.MethodDelete, "/dictation/session/"+sessionID, nil)
	req.Header.Set("Mattermost-User-Id", testUserID)
	recorder := httptest.NewRecorder()
	e.api.ServeHTTP(&plugin.Context{}, recorder, req)

	assert.Equal(t, http.StatusNoContent, recorder.Code)
	assert.Contains(t, e.fake.Hangups(), callID)
}

func TestDictationSessionEndReasonPrecedesSlowHangup(t *testing.T) {
	e := setupDictationEnv(t, enterprise.LevelEnterprise)
	defer e.Cleanup(t)
	e.fake.HangupDelay = 3 * time.Second
	sessionID, callID := e.startSession(t)

	require.NoError(t, e.fake.SendEvent(callID, map[string]any{"type": "conversation.item.input_audio_transcription.failed", "item_id": "item_1"}))

	select {
	case end := <-e.ended:
		assert.Equal(t, sessionEnd{testUserID, sessionID, dictation.EndReasonTranscriptionFailed}, end)
		assert.Empty(t, e.fake.HangupAttempts(), "the user is told before the hangup finishes")
	case <-time.After(time.Second):
		require.FailNow(t, "the end reason waited for the hangup")
	}
	require.Eventually(t, func() bool { return len(e.fake.Hangups()) == 1 }, 10*time.Second, 50*time.Millisecond)
}

func TestDictationSessionEndsWhenTranscriptionFails(t *testing.T) {
	const errorSentinel = "deployment SENTINEL-ERROR-TEXT does not exist"
	failed := map[string]any{
		"type":    "conversation.item.input_audio_transcription.failed",
		"item_id": "item_2",
		"error":   map[string]any{"type": "invalid_request_error", "message": errorSentinel},
	}
	completed := map[string]any{
		"type":       "conversation.item.input_audio_transcription.completed",
		"item_id":    "item_1",
		"transcript": "hello",
	}
	tests := []struct {
		name       string
		azure      bool
		events     []any
		wantReason string
	}{
		{name: "openai: first segment fails", events: []any{failed}, wantReason: dictation.EndReasonTranscriptionFailed},
		{name: "azure: first segment fails", azure: true, events: []any{failed}, wantReason: dictation.EndReasonTranscriptionFailed},
		{name: "a failure after a transcribed segment keeps the session", events: []any{completed, failed}, wantReason: dictation.EndReasonDurationLimit},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setupDictationEnv(t, enterprise.LevelEnterprise, dictation.WithMaxSessionDuration(500*time.Millisecond))
			defer e.Cleanup(t)
			if tt.azure {
				e.useAzure(t, "")
			}
			sessionID, callID := e.startSession(t)

			for _, event := range tt.events {
				require.NoError(t, e.fake.SendEvent(callID, event))
			}

			assert.Equal(t, sessionEnd{testUserID, sessionID, tt.wantReason}, e.waitEnd(t))
			e.requireHungUp(t, callID)
			logged := false
			for _, call := range e.mockAPI.Calls {
				args := fmt.Sprint(call.Arguments...)
				assert.NotContains(t, args, errorSentinel, "logged by %s", call.Method)
				if call.Method == "LogWarn" && strings.Contains(args, "conversation.item.input_audio_transcription.failed") {
					logged = true
				}
			}
			assert.Equal(t, tt.wantReason == dictation.EndReasonTranscriptionFailed, logged, "the failure is logged by event type")
		})
	}
}
