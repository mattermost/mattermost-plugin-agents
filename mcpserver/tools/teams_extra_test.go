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

func TestTeamExtraToolsValidation(t *testing.T) {
	provider := newTestProvider(t, "https://mm.example.com")
	client := newTestClient("https://mm.example.com")
	mcpCtx := &MCPToolContext{Client: client, Ctx: t.Context(), UserID: model.NewId()}

	tests := []struct {
		name    string
		call    func() (string, error)
		wantErr string
	}{
		{"get_team_member bad", func() (string, error) { return provider.toolGetTeamMember(mcpCtx, GetTeamMemberArgs{TeamID: "bad"}) }, "must be a valid ID"},
		{"get_team_stats bad", func() (string, error) { return provider.toolGetTeamStats(mcpCtx, GetTeamStatsArgs{TeamID: "bad"}) }, "must be a valid ID"},
		{"get_users_in_team bad", func() (string, error) {
			return provider.toolGetUsersInTeam(mcpCtx, GetUsersInTeamArgs{TeamID: "bad"})
		}, "must be a valid ID"},
		{"get_users_not_in_team bad", func() (string, error) {
			return provider.toolGetUsersNotInTeam(mcpCtx, GetUsersNotInTeamArgs{TeamID: "bad"})
		}, "must be a valid ID"},
		{"get_new_users_in_team bad", func() (string, error) {
			return provider.toolGetNewUsersInTeam(mcpCtx, GetNewUsersInTeamArgs{TeamID: "bad"})
		}, "must be a valid ID"},
		{"get_dm_common_teams bad", func() (string, error) {
			return provider.toolGetDMCommonTeams(mcpCtx, GetDMCommonTeamsArgs{ChannelID: "bad"})
		}, "must be a valid ID"},
		{"search_teams empty", func() (string, error) { return provider.toolSearchTeams(mcpCtx, SearchTeamsArgs{Term: ""}) }, "term cannot be empty"},
		{"search_users_in_team bad team", func() (string, error) {
			return provider.toolSearchUsersInTeam(mcpCtx, SearchUsersInTeamArgs{Term: "x", TeamID: "bad"})
		}, "must be a valid ID"},
		{"add_team_members empty", func() (string, error) {
			return provider.toolAddTeamMembers(mcpCtx, AddTeamMembersArgs{TeamID: model.NewId()})
		}, "cannot be empty"},
		{"remove_team_member bad", func() (string, error) {
			return provider.toolRemoveTeamMember(mcpCtx, RemoveTeamMemberArgs{TeamID: model.NewId(), UserID: "bad"})
		}, "must be a valid ID"},
		{"update_team no fields", func() (string, error) {
			return provider.toolUpdateTeam(mcpCtx, UpdateTeamArgs{TeamID: model.NewId()})
		}, "provide at least one"},
		{"invite empty", func() (string, error) {
			return provider.toolInviteUsersToTeam(mcpCtx, InviteUsersToTeamArgs{TeamID: model.NewId()})
		}, "emails cannot be empty"},
		{"invite_and_channels no channels", func() (string, error) {
			return provider.toolInviteUsersToTeamAndChannels(mcpCtx, InviteUsersToTeamAndChannelsArgs{TeamID: model.NewId(), Emails: []string{"a@b.com"}})
		}, "channel_ids cannot be empty"},
		{"invite_guests bad team", func() (string, error) {
			return provider.toolInviteGuestsToTeam(mcpCtx, InviteGuestsToTeamArgs{TeamID: "bad", Emails: []string{"g@b.com"}, ChannelIDs: []string{model.NewId()}})
		}, "must be a valid ID"},
		{"invite_guests empty emails", func() (string, error) {
			return provider.toolInviteGuestsToTeam(mcpCtx, InviteGuestsToTeamArgs{TeamID: model.NewId(), ChannelIDs: []string{model.NewId()}})
		}, "emails cannot be empty"},
		{"invite_guests blank email", func() (string, error) {
			return provider.toolInviteGuestsToTeam(mcpCtx, InviteGuestsToTeamArgs{TeamID: model.NewId(), Emails: []string{"  "}, ChannelIDs: []string{model.NewId()}})
		}, "cannot contain empty addresses"},
		{"invite_guests empty channels", func() (string, error) {
			return provider.toolInviteGuestsToTeam(mcpCtx, InviteGuestsToTeamArgs{TeamID: model.NewId(), Emails: []string{"g@b.com"}})
		}, "channel_ids cannot be empty"},
		{"archive_team bad id", func() (string, error) {
			return provider.toolArchiveTeam(mcpCtx, ArchiveTeamArgs{TeamID: "bad"})
		}, "must be a valid ID"},
		{"regenerate_team_invite_id bad id", func() (string, error) {
			return provider.toolRegenerateTeamInviteID(mcpCtx, RegenerateTeamInviteIDArgs{TeamID: "bad"})
		}, "must be a valid ID"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.call()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestToolGetTeamStats(t *testing.T) {
	teamID := model.NewId()
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/api/v4/teams/%s/stats", teamID), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.TeamStats{TeamId: teamID, TotalMemberCount: 50, ActiveMemberCount: 42})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context()}

	out, err := provider.toolGetTeamStats(mcpCtx, GetTeamStatsArgs{TeamID: teamID})
	require.NoError(t, err)
	assert.Contains(t, out, "Total members: 50")
	assert.Contains(t, out, "Active members: 42")
}

func TestToolGetTeamMember(t *testing.T) {
	teamID := model.NewId()
	userID := model.NewId()
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/api/v4/teams/%s/members/%s", teamID, userID), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.TeamMember{TeamId: teamID, UserId: userID, SchemeAdmin: true, SchemeUser: true})
	})
	mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s", userID), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.User{Id: userID, Username: "grace"})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context(), UserID: userID}

	out, err := provider.toolGetTeamMember(mcpCtx, GetTeamMemberArgs{TeamID: teamID})
	require.NoError(t, err)
	assert.Contains(t, out, "Role: admin")
	assert.Contains(t, out, "grace")
}

func TestToolSearchTeams(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v4/teams/search", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]*model.Team{{Id: model.NewId(), Name: "eng", DisplayName: "Engineering"}})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context()}

	out, err := provider.toolSearchTeams(mcpCtx, SearchTeamsArgs{Term: "eng"})
	require.NoError(t, err)
	assert.Contains(t, out, "Engineering")
}

func TestToolGetDMCommonTeams(t *testing.T) {
	channelID := model.NewId()
	u1 := model.NewId()
	u2 := model.NewId()
	teamCommon := model.NewId()
	teamOnlyU1 := model.NewId()

	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/api/v4/channels/%s/members", channelID), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(model.ChannelMembers{{ChannelId: channelID, UserId: u1}, {ChannelId: channelID, UserId: u2}})
	})
	mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/teams", u1), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]*model.Team{{Id: teamCommon, DisplayName: "Common"}, {Id: teamOnlyU1, DisplayName: "OnlyU1"}})
	})
	mux.HandleFunc(fmt.Sprintf("/api/v4/users/%s/teams", u2), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]*model.Team{{Id: teamCommon, DisplayName: "Common"}})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context()}

	out, err := provider.toolGetDMCommonTeams(mcpCtx, GetDMCommonTeamsArgs{ChannelID: channelID})
	require.NoError(t, err)
	assert.Contains(t, out, "Common")
	assert.NotContains(t, out, "OnlyU1")
}

func TestToolInviteGuestsToTeam(t *testing.T) {
	teamID := model.NewId()
	ch1 := model.NewId()

	var got model.GuestsInvite
	var method string
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/api/v4/teams/%s/invite-guests/email", teamID), func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		w.WriteHeader(http.StatusOK)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context()}

	out, err := provider.toolInviteGuestsToTeam(mcpCtx, InviteGuestsToTeamArgs{
		TeamID:     teamID,
		Emails:     []string{"guest@example.com"},
		ChannelIDs: []string{ch1},
		Message:    "Welcome!",
	})
	require.NoError(t, err)
	assert.Equal(t, http.MethodPost, method)
	assert.Equal(t, []string{"guest@example.com"}, got.Emails)
	assert.Equal(t, []string{ch1}, got.Channels)
	assert.Equal(t, "Welcome!", got.Message)
	assert.Contains(t, out, "Successfully sent guest invitations")
}

func TestToolArchiveTeam(t *testing.T) {
	teamID := model.NewId()

	var method string
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/api/v4/teams/%s", teamID), func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		w.WriteHeader(http.StatusOK)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context()}

	out, err := provider.toolArchiveTeam(mcpCtx, ArchiveTeamArgs{TeamID: teamID})
	require.NoError(t, err)
	assert.Equal(t, http.MethodDelete, method)
	assert.Contains(t, out, "Successfully archived team")
}

func TestToolRegenerateTeamInviteID(t *testing.T) {
	teamID := model.NewId()

	var method string
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/api/v4/teams/%s/regenerate_invite_id", teamID), func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(&model.Team{Id: teamID, DisplayName: "Engineering", InviteId: "freshinvite999"})
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	provider := newTestProvider(t, ts.URL)
	mcpCtx := &MCPToolContext{Client: newTestClient(ts.URL), Ctx: t.Context()}

	out, err := provider.toolRegenerateTeamInviteID(mcpCtx, RegenerateTeamInviteIDArgs{TeamID: teamID})
	require.NoError(t, err)
	assert.Equal(t, http.MethodPost, method)
	assert.Contains(t, out, "Engineering")
	assert.Contains(t, out, teamID)
	assert.NotContains(t, out, "freshinvite999")
}

func TestCreateTeamPromotedToProductionAndTeamIconLocalOnly(t *testing.T) {
	tests := []struct {
		name         string
		accessMode   AccessMode
		wantTeamIcon bool
	}{
		{name: "local mode exposes team_icon", accessMode: AccessModeLocal, wantTeamIcon: true},
		{name: "remote mode hides team_icon", accessMode: AccessModeRemote, wantTeamIcon: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := &MattermostToolProvider{
				logger:     &testLogger{t: t},
				accessMode: tt.accessMode,
				devMode:    false,
			}
			var found *MCPTool
			for _, tool := range provider.mcpTools() {
				if tool.Name == "create_team" {
					tCopy := tool
					found = &tCopy
					break
				}
			}
			require.NotNil(t, found, "create_team must be registered when devMode is false")
			assert.False(t, found.ReadOnly)
			assert.NotContains(t, found.Description, "dev mode")
			require.NotNil(t, found.Schema)
			if tt.wantTeamIcon {
				assert.Contains(t, found.Schema.Properties, "team_icon")
			} else {
				assert.NotContains(t, found.Schema.Properties, "team_icon")
			}
		})
	}
}
