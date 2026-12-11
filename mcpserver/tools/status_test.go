// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStatusToolsValidation(t *testing.T) {
	provider := newTestProvider(t, "https://mm.example.com")
	client := newTestClient("https://mm.example.com")
	mcpCtx := &MCPToolContext{Client: client, Ctx: t.Context(), UserID: model.NewId()}

	tests := []struct {
		name    string
		call    func() (string, error)
		wantErr string
	}{
		{"get_user_status bad", func() (string, error) {
			return provider.toolGetUserStatus(mcpCtx, GetUserStatusArgs{UserID: "bad"})
		}, "must be a valid ID"},
		{"get_users_statuses empty", func() (string, error) {
			return provider.toolGetUsersStatuses(mcpCtx, GetUsersStatusesArgs{})
		}, "cannot be empty"},
		{"get_user_custom_status bad", func() (string, error) {
			return provider.toolGetUserCustomStatus(mcpCtx, GetUserCustomStatusArgs{UserID: "bad"})
		}, "must be a valid ID"},
		{"set_status invalid", func() (string, error) {
			return provider.toolSetStatus(mcpCtx, SetStatusArgs{Status: "sleeping"})
		}, "invalid status"},
		{"set_custom_status empty", func() (string, error) {
			return provider.toolSetCustomStatus(mcpCtx, SetCustomStatusArgs{})
		}, "provide at least one of emoji or text"},
		{"set_custom_status bad duration", func() (string, error) {
			return provider.toolSetCustomStatus(mcpCtx, SetCustomStatusArgs{Emoji: "rocket", Duration: "forever"})
		}, "invalid duration"},
		{"set_custom_status bad expires_at", func() (string, error) {
			return provider.toolSetCustomStatus(mcpCtx, SetCustomStatusArgs{Text: "busy", ExpiresAt: "not-a-time"})
		}, "invalid expires_at"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.call()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestToolGetUserStatus(t *testing.T) {
	userID := model.NewId()
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/status", userID), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.Status{UserId: userID, Status: model.StatusOnline})
	})
	mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s", userID), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.User{Id: userID, Username: "erin"})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context()}

	out, err := provider.toolGetUserStatus(mcpCtx, GetUserStatusArgs{UserID: userID})
	require.NoError(t, err)
	assert.Contains(t, out, "Status: online")
	assert.Contains(t, out, "erin")
}

func TestToolSetStatus(t *testing.T) {
	userID := model.NewId()
	mux := http.NewServeMux()
	var got model.Status
	mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/status", userID), func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&got)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context(), UserID: userID}

	out, err := provider.toolSetStatus(mcpCtx, SetStatusArgs{Status: model.StatusAway})
	require.NoError(t, err)
	assert.Equal(t, model.StatusAway, got.Status)
	assert.Contains(t, out, "away")
}

func TestToolSetDnd(t *testing.T) {
	userID := model.NewId()
	when := time.Now().Add(time.Hour).UTC()
	mux := http.NewServeMux()
	var got model.Status
	mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/status", userID), func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&got)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context(), UserID: userID}

	out, err := provider.toolSetDnd(mcpCtx, SetDndArgs{EndTime: when.Format(time.RFC3339)})
	require.NoError(t, err)
	assert.Equal(t, model.StatusDnd, got.Status)
	assert.Equal(t, when.Unix(), got.DNDEndTime, "dnd_end_time should be in seconds")
	assert.Contains(t, out, "Do Not Disturb")
}

func TestToolGetUserCustomStatus(t *testing.T) {
	userID := model.NewId()
	cs := &model.CustomStatus{Emoji: "rocket", Text: "shipping"}
	csJSON, _ := json.Marshal(cs)

	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s", userID), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.User{Id: userID, Username: "frank", Props: model.StringMap{"customStatus": string(csJSON)}})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context()}

	out, err := provider.toolGetUserCustomStatus(mcpCtx, GetUserCustomStatusArgs{UserID: userID})
	require.NoError(t, err)
	assert.Contains(t, out, ":rocket:")
	assert.Contains(t, out, "shipping")
}

func TestToolSetCustomStatus(t *testing.T) {
	expires := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)

	tests := []struct {
		name           string
		args           SetCustomStatusArgs
		userTimezone   model.StringMap
		userErrStatus  int
		wantEmoji      string
		wantText       string
		wantDuration   string
		wantExpires    time.Time
		wantFutureTime bool
		wantLocation   string
		wantErr        string
	}{
		{
			name:           "emoji and text with preset duration uses user preferred timezone",
			args:           SetCustomStatusArgs{Emoji: ":palm_tree:", Text: "OOO", Duration: "today"},
			userTimezone:   model.StringMap{"useAutomaticTimezone": "false", "manualTimezone": "Asia/Tokyo"},
			wantEmoji:      "palm_tree",
			wantText:       "OOO",
			wantDuration:   "today",
			wantFutureTime: true,
			wantLocation:   "Asia/Tokyo",
		},
		{
			name:          "today preset propagates GetUser error",
			args:          SetCustomStatusArgs{Text: "OOO", Duration: "today"},
			userErrStatus: http.StatusInternalServerError,
			wantErr:       "error fetching user timezone",
		},
		{
			name:         "expires_at without duration defaults duration to date_and_time",
			args:         SetCustomStatusArgs{Text: "In a meeting", ExpiresAt: expires.Format(time.RFC3339)},
			wantText:     "In a meeting",
			wantDuration: "date_and_time",
			wantExpires:  expires,
		},
		{
			name:    "date_and_time without expires_at fails validation",
			args:    SetCustomStatusArgs{Text: "Busy", Duration: "date_and_time"},
			wantErr: "expires_at is required",
		},
		{
			name:    "conflicting preset duration and expires_at fails validation",
			args:    SetCustomStatusArgs{Text: "Busy", Duration: "today", ExpiresAt: expires.Format(time.RFC3339)},
			wantErr: "cannot specify both expires_at and preset duration",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userID := model.NewId()
			var got model.CustomStatus
			var method string
			mux := http.NewServeMux()
			mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s", userID), func(w http.ResponseWriter, _ *http.Request) {
				if tt.userErrStatus != 0 {
					w.WriteHeader(tt.userErrStatus)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(&model.User{Id: userID, Timezone: tt.userTimezone})
			})
			mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/status/custom", userID), func(w http.ResponseWriter, r *http.Request) {
				method = r.Method
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&got))
				w.WriteHeader(http.StatusOK)
			})
			ts := httptest.NewServer(mux)
			defer ts.Close()

			provider := newTestProvider(t, ts.URL)
			mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context(), UserID: userID}

			out, err := provider.toolSetCustomStatus(mcpCtx, tt.args)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, http.MethodPut, method)
			assert.Equal(t, tt.wantEmoji, got.Emoji)
			assert.Equal(t, tt.wantText, got.Text)
			assert.Equal(t, tt.wantDuration, got.Duration)
			if tt.wantFutureTime {
				assert.True(t, got.ExpiresAt.After(time.Now().Add(-time.Second)), "preset duration must send a future expires_at, got %v", got.ExpiresAt)
				if tt.wantLocation != "" {
					loc, loadErr := time.LoadLocation(tt.wantLocation)
					require.NoError(t, loadErr)
					inLoc := got.ExpiresAt.In(loc)
					assert.Equal(t, 23, inLoc.Hour())
					assert.Equal(t, 59, inLoc.Minute())
					assert.Equal(t, 59, inLoc.Second())
				}
			} else {
				assert.True(t, tt.wantExpires.Equal(got.ExpiresAt), "expires_at mismatch: got %v want %v", got.ExpiresAt, tt.wantExpires)
			}
			assert.Contains(t, out, "Successfully set custom status")
		})
	}
}

func TestToolClearCustomStatus(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		wantErr    string
	}{
		{name: "clears custom status", statusCode: http.StatusOK},
		{name: "propagates API error", statusCode: http.StatusInternalServerError, wantErr: "error clearing custom status"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userID := model.NewId()
			var method string
			mux := http.NewServeMux()
			mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/status/custom", userID), func(w http.ResponseWriter, r *http.Request) {
				method = r.Method
				w.WriteHeader(tt.statusCode)
			})
			ts := httptest.NewServer(mux)
			defer ts.Close()

			provider := newTestProvider(t, ts.URL)
			mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context(), UserID: userID}

			out, err := provider.toolClearCustomStatus(mcpCtx, ClearCustomStatusArgs{})
			assert.Equal(t, http.MethodDelete, method)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, out, "Successfully cleared your custom status")
		})
	}
}

func TestCustomStatusPresetExpiryUsesTimezone(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	require.NoError(t, err)

	// 2026-12-10 22:00 UTC is 2026-12-11 07:00 JST (Friday).
	fridayTokyo := time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC).In(tokyo)
	// 2026-12-13 10:00 JST is Sunday.
	sundayTokyo := time.Date(2026, 12, 13, 10, 0, 0, 0, tokyo)

	tests := []struct {
		name     string
		now      time.Time
		duration string
		want     time.Time
	}{
		{name: "thirty_minutes", now: fridayTokyo, duration: "thirty_minutes", want: fridayTokyo.Add(30 * time.Minute)},
		{name: "one_hour", now: fridayTokyo, duration: "one_hour", want: fridayTokyo.Add(time.Hour)},
		{name: "four_hours", now: fridayTokyo, duration: "four_hours", want: fridayTokyo.Add(4 * time.Hour)},
		{name: "today in JST", now: fridayTokyo, duration: "today", want: time.Date(2026, 12, 11, 23, 59, 59, 0, tokyo)},
		{name: "this_week on Friday in JST", now: fridayTokyo, duration: "this_week", want: time.Date(2026, 12, 13, 23, 59, 59, 0, tokyo)},
		{name: "this_week on Sunday ends same day", now: sundayTokyo, duration: "this_week", want: time.Date(2026, 12, 13, 23, 59, 59, 0, tokyo)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, deriveErr := customStatusPresetExpiry(tt.now, tt.duration)
			require.NoError(t, deriveErr)
			assert.Equal(t, tt.want, got)
		})
	}
}
