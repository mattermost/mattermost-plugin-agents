// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package tools

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUserToolsValidation(t *testing.T) {
	provider := newTestProvider(t, "https://mm.example.com")
	client := newTestClient("https://mm.example.com")
	mcpCtx := &MCPToolContext{Client: client, Ctx: t.Context(), UserID: model.NewId()}

	tests := []struct {
		name    string
		call    func() (string, error)
		wantErr string
	}{
		{"get_user bad", func() (string, error) { return provider.toolGetUser(mcpCtx, GetUserArgs{UserID: "bad"}) }, "must be a valid ID"},
		{"get_user_by_username empty", func() (string, error) {
			return provider.toolGetUserByUsername(mcpCtx, GetUserByUsernameArgs{Username: ""})
		}, "username cannot be empty"},
		{"get_user_by_email empty", func() (string, error) {
			return provider.toolGetUserByEmail(mcpCtx, GetUserByEmailArgs{Email: ""})
		}, "email cannot be empty"},
		{"get_users_by_ids empty", func() (string, error) {
			return provider.toolGetUsersByIDs(mcpCtx, GetUsersByIDsArgs{})
		}, "cannot be empty"},
		{"get_users_by_usernames empty", func() (string, error) {
			return provider.toolGetUsersByUsernames(mcpCtx, GetUsersByUsernamesArgs{})
		}, "cannot be empty"},
		{"get_user_cpa_values bad", func() (string, error) {
			return provider.toolGetUserCPAValues(mcpCtx, GetUserCPAValuesArgs{UserID: "bad"})
		}, "must be a valid ID"},
		{"update_user no fields", func() (string, error) {
			return provider.toolUpdateUser(mcpCtx, UpdateUserArgs{UserID: model.NewId()})
		}, "provide at least one"},
		{"update_user_cpa_values bad user", func() (string, error) {
			return provider.toolUpdateUserCPAValues(mcpCtx, UpdateUserCPAValuesArgs{UserID: "bad", Values: map[string]any{"dept": "eng"}})
		}, "must be a valid ID"},
		{"update_user_cpa_values empty values", func() (string, error) {
			return provider.toolUpdateUserCPAValues(mcpCtx, UpdateUserCPAValuesArgs{})
		}, "values cannot be empty"},
		{"get_user_preferences name without category", func() (string, error) {
			return provider.toolGetUserPreferences(mcpCtx, GetUserPreferencesArgs{Name: "foo"})
		}, "category is required"},
		{"update_user_preferences empty", func() (string, error) {
			return provider.toolUpdateUserPreferences(mcpCtx, UpdateUserPreferencesArgs{})
		}, "preferences cannot be empty"},
		{"update_user_preferences missing category", func() (string, error) {
			return provider.toolUpdateUserPreferences(mcpCtx, UpdateUserPreferencesArgs{Preferences: []UserPreferenceInput{{Name: "n", Value: "v"}}})
		}, "category cannot be empty"},
		{"update_user_preferences missing name", func() (string, error) {
			return provider.toolUpdateUserPreferences(mcpCtx, UpdateUserPreferencesArgs{Preferences: []UserPreferenceInput{{Category: "c", Value: "v"}}})
		}, "name cannot be empty"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.call()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestToolGetUser(t *testing.T) {
	userID := model.NewId()
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s", userID), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.User{Id: userID, Username: "dave", Email: "dave@example.com", Position: "Engineer"})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context()}

	out, err := provider.toolGetUser(mcpCtx, GetUserArgs{UserID: userID})
	require.NoError(t, err)
	assert.Contains(t, out, "dave")
	assert.Contains(t, out, "Engineer")
}

func TestToolGetUserStats(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v4/users/stats", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.UsersStats{TotalUsersCount: 4242})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context()}

	out, err := provider.toolGetUserStats(mcpCtx, GetUserStatsArgs{})
	require.NoError(t, err)
	assert.Contains(t, out, "4242")
}

func TestToolUpdateUser(t *testing.T) {
	userID := model.NewId()
	mux := http.NewServeMux()
	var gotPatch model.UserPatch
	mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/patch", userID), func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotPatch)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.User{Id: userID, Username: "dave"})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context()}

	pos := "Staff Engineer"
	out, err := provider.toolUpdateUser(mcpCtx, UpdateUserArgs{UserID: userID, Position: &pos})
	require.NoError(t, err)
	require.NotNil(t, gotPatch.Position)
	assert.Equal(t, "Staff Engineer", *gotPatch.Position)
	assert.Contains(t, out, "Successfully updated user")
}

func TestToolUpdateUserCPAValues(t *testing.T) {
	deptID := model.NewId()
	locID := model.NewId()
	otherUserID := model.NewId()

	tests := []struct {
		name           string
		args           UpdateUserCPAValuesArgs
		wantPath       string
		wantPayload    map[string]any
		wantFieldsCall bool
		wantErr        string
	}{
		{
			name:           "self update resolving field name case-insensitively",
			args:           UpdateUserCPAValuesArgs{Values: map[string]any{"department": "Engineering"}},
			wantPath:       "/api/v4/custom_profile_attributes/values",
			wantPayload:    map[string]any{deptID: "Engineering"},
			wantFieldsCall: true,
		},
		{
			name:           "other user update by field ID skips field lookup",
			args:           UpdateUserCPAValuesArgs{UserID: otherUserID, Values: map[string]any{locID: "Madrid"}},
			wantPath:       fmt.Sprintf("/api/v4/users/%s/custom_profile_attributes", otherUserID),
			wantPayload:    map[string]any{locID: "Madrid"},
			wantFieldsCall: false,
		},
		{
			name:           "unknown field name lists available fields",
			args:           UpdateUserCPAValuesArgs{Values: map[string]any{"nonexistent": "x"}},
			wantFieldsCall: true,
			wantErr:        fmt.Sprintf("Department (%s)", deptID),
		},
		{
			name:           "duplicate field via ID and name is rejected",
			args:           UpdateUserCPAValuesArgs{Values: map[string]any{deptID: "A", "Department": "B"}},
			wantFieldsCall: true,
			wantErr:        "duplicate custom profile attribute field",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fieldsCalled := false
			var gotPath string
			var gotPayload map[string]any

			mux := http.NewServeMux()
			mux.HandleFunc("/api/v4/custom_profile_attributes/fields", func(w http.ResponseWriter, _ *http.Request) {
				fieldsCalled = true
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode([]*model.PropertyField{
					{ID: deptID, Name: "Department", Type: model.PropertyFieldTypeText},
					{ID: locID, Name: "Location", Type: model.PropertyFieldTypeText},
				})
			})
			patchHandler := func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPatch, r.Method)
				gotPath = r.URL.Path
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&gotPayload))
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(gotPayload)
			}
			mux.HandleFunc("/api/v4/custom_profile_attributes/values", patchHandler)
			mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/custom_profile_attributes", otherUserID), patchHandler)

			ts := httptest.NewServer(mux)
			defer ts.Close()

			provider := newTestProvider(t, ts.URL)
			mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context(), UserID: model.NewId()}

			out, err := provider.toolUpdateUserCPAValues(mcpCtx, tt.args)
			assert.Equal(t, tt.wantFieldsCall, fieldsCalled)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.Empty(t, gotPath)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantPath, gotPath)
			assert.Equal(t, tt.wantPayload, gotPayload)
			assert.Contains(t, out, "Successfully updated")
		})
	}
}

func TestToolGetUserPreferences(t *testing.T) {
	userID := model.NewId()

	tests := []struct {
		name         string
		args         GetUserPreferencesArgs
		wantPath     string
		wantContains []string
	}{
		{
			name:         "all preferences",
			args:         GetUserPreferencesArgs{},
			wantPath:     fmt.Sprintf("/api/v4/users/%s/preferences", userID),
			wantContains: []string{"[display_settings] use_military_time = true", "[theme] t1 = {}"},
		},
		{
			name:         "by category",
			args:         GetUserPreferencesArgs{Category: "display_settings"},
			wantPath:     fmt.Sprintf("/api/v4/users/%s/preferences/display_settings", userID),
			wantContains: []string{"[display_settings] use_military_time = true"},
		},
		{
			name:         "by category and name",
			args:         GetUserPreferencesArgs{Category: "display_settings", Name: "use_military_time"},
			wantPath:     fmt.Sprintf("/api/v4/users/%s/preferences/display_settings/name/use_military_time", userID),
			wantContains: []string{"[display_settings] use_military_time = true"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotPath string
			mux := http.NewServeMux()
			mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/preferences", userID), func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(model.Preferences{
					{UserId: userID, Category: "display_settings", Name: "use_military_time", Value: "true"},
					{UserId: userID, Category: "theme", Name: "t1", Value: "{}"},
				})
			})
			mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/preferences/display_settings", userID), func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(model.Preferences{
					{UserId: userID, Category: "display_settings", Name: "use_military_time", Value: "true"},
				})
			})
			mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/preferences/display_settings/name/use_military_time", userID), func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(&model.Preference{UserId: userID, Category: "display_settings", Name: "use_military_time", Value: "true"})
			})
			ts := httptest.NewServer(mux)
			defer ts.Close()

			provider := newTestProvider(t, ts.URL)
			mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context(), UserID: userID}

			out, err := provider.toolGetUserPreferences(mcpCtx, tt.args)
			require.NoError(t, err)
			assert.Equal(t, tt.wantPath, gotPath)
			for _, want := range tt.wantContains {
				assert.Contains(t, out, want)
			}
		})
	}
}

func TestToolUpdateUserPreferences(t *testing.T) {
	userID := model.NewId()
	var gotPrefs model.Preferences
	var method string

	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/preferences", userID), func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&gotPrefs))
		w.WriteHeader(http.StatusOK)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context(), UserID: userID}

	out, err := provider.toolUpdateUserPreferences(mcpCtx, UpdateUserPreferencesArgs{
		Preferences: []UserPreferenceInput{
			{Category: "display_settings", Name: "use_military_time", Value: "true"},
			{Category: "notifications", Name: "email_interval", Value: "30"},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, http.MethodPut, method)
	require.Len(t, gotPrefs, 2)
	assert.Equal(t, userID, gotPrefs[0].UserId)
	assert.Equal(t, "display_settings", gotPrefs[0].Category)
	assert.Contains(t, out, "Successfully updated 2 preference(s)")
}
