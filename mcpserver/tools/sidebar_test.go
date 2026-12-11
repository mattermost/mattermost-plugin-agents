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

func TestSidebarToolsValidation(t *testing.T) {
	provider := newTestProvider(t, "https://mm.example.com")
	client := newTestClient("https://mm.example.com")
	mcpCtx := &MCPToolContext{Client: client, Ctx: t.Context(), UserID: model.NewId()}
	teamID := model.NewId()
	chID := model.NewId()
	empty := ""
	badSort := "random"

	tests := []struct {
		name    string
		call    func() (string, error)
		wantErr string
	}{
		{"create bad team", func() (string, error) {
			return provider.toolCreateSidebarCategory(mcpCtx, CreateSidebarCategoryArgs{TeamID: "bad", DisplayName: "Projects"})
		}, "must be a valid ID"},
		{"create empty display name", func() (string, error) {
			return provider.toolCreateSidebarCategory(mcpCtx, CreateSidebarCategoryArgs{TeamID: teamID, DisplayName: "  "})
		}, "display_name cannot be empty"},
		{"create bad channel id", func() (string, error) {
			return provider.toolCreateSidebarCategory(mcpCtx, CreateSidebarCategoryArgs{TeamID: teamID, DisplayName: "Projects", ChannelIDs: []string{"bad"}})
		}, "must be a valid ID"},
		{"create bad sorting", func() (string, error) {
			return provider.toolCreateSidebarCategory(mcpCtx, CreateSidebarCategoryArgs{TeamID: teamID, DisplayName: "Projects", Sorting: "random"})
		}, "invalid sorting"},
		{"update bad team", func() (string, error) {
			return provider.toolUpdateSidebarCategory(mcpCtx, UpdateSidebarCategoryArgs{TeamID: "bad", CategoryID: "cat1"})
		}, "must be a valid ID"},
		{"update empty category", func() (string, error) {
			return provider.toolUpdateSidebarCategory(mcpCtx, UpdateSidebarCategoryArgs{TeamID: teamID})
		}, "category_id cannot be empty"},
		{"update invalid category chars", func() (string, error) {
			return provider.toolUpdateSidebarCategory(mcpCtx, UpdateSidebarCategoryArgs{TeamID: teamID, CategoryID: "../other"})
		}, "invalid characters"},
		{"update conflicting channel args", func() (string, error) {
			ids := []string{chID}
			return provider.toolUpdateSidebarCategory(mcpCtx, UpdateSidebarCategoryArgs{
				TeamID:        teamID,
				CategoryID:    "cat1",
				ChannelIDs:    &ids,
				AddChannelIDs: []string{chID},
			})
		}, "cannot be combined"},
		{"update no fields", func() (string, error) {
			return provider.toolUpdateSidebarCategory(mcpCtx, UpdateSidebarCategoryArgs{TeamID: teamID, CategoryID: "cat1"})
		}, "provide at least one field"},
		{"update empty display name", func() (string, error) {
			return provider.toolUpdateSidebarCategory(mcpCtx, UpdateSidebarCategoryArgs{TeamID: teamID, CategoryID: "cat1", DisplayName: &empty})
		}, "display_name cannot be empty"},
		{"update bad sorting", func() (string, error) {
			return provider.toolUpdateSidebarCategory(mcpCtx, UpdateSidebarCategoryArgs{TeamID: teamID, CategoryID: "cat1", Sorting: &badSort})
		}, "invalid sorting"},
		{"delete bad team", func() (string, error) {
			return provider.toolDeleteSidebarCategory(mcpCtx, DeleteSidebarCategoryArgs{TeamID: "bad", CategoryID: "cat1"})
		}, "must be a valid ID"},
		{"delete empty category", func() (string, error) {
			return provider.toolDeleteSidebarCategory(mcpCtx, DeleteSidebarCategoryArgs{TeamID: teamID})
		}, "category_id cannot be empty"},
		{"reorder empty categories", func() (string, error) {
			return provider.toolReorderSidebarCategories(mcpCtx, ReorderSidebarCategoriesArgs{TeamID: teamID})
		}, "category_ids cannot be empty"},
		{"reorder bad category chars", func() (string, error) {
			return provider.toolReorderSidebarCategories(mcpCtx, ReorderSidebarCategoriesArgs{TeamID: teamID, CategoryIDs: []string{"ok_id", "bad/id"}})
		}, "invalid characters"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.call()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestToolCreateSidebarCategory(t *testing.T) {
	userID := model.NewId()
	teamID := model.NewId()
	ch1 := model.NewId()
	catID := model.NewId()

	var got model.SidebarCategoryWithChannels
	var method string
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/teams/%s/channels/categories", userID, teamID), func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		resp := got
		resp.Id = catID
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&resp)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context(), UserID: userID}

	out, err := provider.toolCreateSidebarCategory(mcpCtx, CreateSidebarCategoryArgs{
		TeamID:      teamID,
		DisplayName: "Projects",
		ChannelIDs:  []string{ch1},
		Sorting:     "alpha",
	})
	require.NoError(t, err)
	assert.Equal(t, http.MethodPost, method)
	assert.Equal(t, "Projects", got.DisplayName)
	assert.Equal(t, model.SidebarCategoryCustom, got.Type)
	assert.Equal(t, model.SidebarCategorySortAlphabetical, got.Sorting)
	assert.Equal(t, []string{ch1}, got.Channels)
	assert.Contains(t, out, catID)
	assert.Contains(t, out, "Projects")
}

func TestToolUpdateSidebarCategory(t *testing.T) {
	userID := model.NewId()
	teamID := model.NewId()
	catID := "custom_" + model.NewId()
	ch1 := model.NewId()
	ch2 := model.NewId()
	ch3 := model.NewId()

	newName := "Renamed"
	sortRecent := "recent"
	collapsed := true
	muted := true

	tests := []struct {
		name          string
		args          UpdateSidebarCategoryArgs
		wantName      string
		wantSorting   model.SidebarCategorySorting
		wantCollapsed bool
		wantMuted     bool
		wantChannels  []string
	}{
		{
			name: "preserves omitted fields and applies add/remove channels",
			args: UpdateSidebarCategoryArgs{
				TeamID:           teamID,
				CategoryID:       catID,
				Collapsed:        &collapsed,
				AddChannelIDs:    []string{ch3, ch1},
				RemoveChannelIDs: []string{ch2},
			},
			wantName:      "Initial",
			wantSorting:   model.SidebarCategorySortAlphabetical,
			wantCollapsed: true,
			wantMuted:     false,
			wantChannels:  []string{ch1, ch3},
		},
		{
			name: "full channel replacement and metadata update",
			args: UpdateSidebarCategoryArgs{
				TeamID:      teamID,
				CategoryID:  catID,
				DisplayName: &newName,
				Sorting:     &sortRecent,
				Muted:       &muted,
				ChannelIDs:  &[]string{ch3},
			},
			wantName:      "Renamed",
			wantSorting:   model.SidebarCategorySortRecent,
			wantCollapsed: false,
			wantMuted:     true,
			wantChannels:  []string{ch3},
		},
		{
			name: "explicit empty channel_ids clears channels",
			args: UpdateSidebarCategoryArgs{
				TeamID:     teamID,
				CategoryID: catID,
				ChannelIDs: &[]string{},
			},
			wantName:      "Initial",
			wantSorting:   model.SidebarCategorySortAlphabetical,
			wantCollapsed: false,
			wantMuted:     false,
			wantChannels:  []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotPut model.SidebarCategoryWithChannels
			getCalled := false
			putCalled := false

			mux := http.NewServeMux()
			mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/teams/%s/channels/categories/%s", userID, teamID, catID), func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method {
				case http.MethodGet:
					getCalled = true
					_ = json.NewEncoder(w).Encode(&model.SidebarCategoryWithChannels{
						Id:          catID,
						UserId:      userID,
						TeamId:      teamID,
						DisplayName: "Initial",
						Type:        model.SidebarCategoryCustom,
						Sorting:     model.SidebarCategorySortAlphabetical,
						Collapsed:   false,
						Muted:       false,
						Channels:    []string{ch1, ch2},
					})
				case http.MethodPut:
					putCalled = true
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&gotPut))
					_ = json.NewEncoder(w).Encode(&gotPut)
				}
			})
			ts := httptest.NewServer(mux)
			defer ts.Close()

			provider := newTestProvider(t, ts.URL)
			mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context(), UserID: userID}

			out, err := provider.toolUpdateSidebarCategory(mcpCtx, tt.args)
			require.NoError(t, err)
			assert.True(t, getCalled)
			assert.True(t, putCalled)
			assert.Equal(t, tt.wantName, gotPut.DisplayName)
			assert.Equal(t, tt.wantSorting, gotPut.Sorting)
			assert.Equal(t, tt.wantCollapsed, gotPut.Collapsed)
			assert.Equal(t, tt.wantMuted, gotPut.Muted)
			assert.Equal(t, tt.wantChannels, gotPut.Channels)
			assert.Contains(t, out, "Successfully updated sidebar category")
		})
	}
}

func TestToolDeleteSidebarCategory(t *testing.T) {
	userID := model.NewId()
	teamID := model.NewId()
	catID := model.NewId()

	var method string
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/teams/%s/channels/categories/%s", userID, teamID, catID), func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		w.WriteHeader(http.StatusOK)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context(), UserID: userID}

	out, err := provider.toolDeleteSidebarCategory(mcpCtx, DeleteSidebarCategoryArgs{TeamID: teamID, CategoryID: catID})
	require.NoError(t, err)
	assert.Equal(t, http.MethodDelete, method)
	assert.Contains(t, out, "Successfully deleted sidebar category")
}

func TestToolReorderSidebarCategories(t *testing.T) {
	userID := model.NewId()
	teamID := model.NewId()
	order := []string{"favorites_" + userID + "_" + teamID, model.NewId(), "channels_" + userID + "_" + teamID}

	var gotOrder []string
	var method string
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/teams/%s/channels/categories/order", userID, teamID), func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&gotOrder))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(gotOrder)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context(), UserID: userID}

	out, err := provider.toolReorderSidebarCategories(mcpCtx, ReorderSidebarCategoriesArgs{TeamID: teamID, CategoryIDs: order})
	require.NoError(t, err)
	assert.Equal(t, http.MethodPut, method)
	assert.Equal(t, order, gotOrder)
	assert.Contains(t, out, "Successfully reordered 3 sidebar category(s)")
}
