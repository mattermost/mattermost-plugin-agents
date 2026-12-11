// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package files

import (
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mattermost/mattermost-plugin-agents/v2/mcpserver/auth"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost-plugin-agents/v2/scopedsession"
	"github.com/mattermost/mattermost-plugin-agents/v2/scopedsession/scopedtest"
	"github.com/mattermost/mattermost/server/public/model"
)

func TestGetContent(t *testing.T) {
	userID := model.NewId()
	sessionID := model.NewId()
	channelID := model.NewId()
	fileID := model.NewId()

	// longText is comfortably larger than MaxReadRunes so cap behavior is exercised.
	longText := strings.Repeat("a", MaxReadRunes+500)

	tests := []struct {
		name      string
		fileID    string
		offset    int
		limit     int
		setup     func(m *mocks.MockClient)
		expectErr error
		assert    func(t *testing.T, c Content)
	}{
		{
			name:      "invalid file id is rejected before any lookup",
			fileID:    "too-short",
			setup:     func(_ *mocks.MockClient) {},
			expectErr: nil, // non-nil generic error; checked below
		},
		{
			name:   "missing channel is forbidden without a permission check",
			fileID: fileID,
			setup: func(m *mocks.MockClient) {
				m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{Id: fileID, ChannelId: ""}, nil)
			},
			expectErr: ErrForbidden,
		},
		{
			name:   "no channel permission is forbidden",
			fileID: fileID,
			setup: func(m *mocks.MockClient) {
				m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{Id: fileID, ChannelId: channelID}, nil)
				m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannelContent).Return(false)
				m.EXPECT().GetChannel(channelID).Return(&model.Channel{Id: channelID, Type: model.ChannelTypePrivate}, nil)
			},
			expectErr: ErrForbidden,
		},
		{
			name:   "extracted content returned whole",
			fileID: fileID,
			setup: func(m *mocks.MockClient) {
				m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
					Id: fileID, ChannelId: channelID, Name: "report.pdf",
					MimeType: "application/pdf", Content: "  hello world  ",
				}, nil)
				m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			assert: func(t *testing.T, c Content) {
				assert.True(t, c.HasText)
				assert.Equal(t, "hello world", c.Text) // trimmed
				assert.Equal(t, 11, c.TotalRunes)
				assert.Equal(t, 11, c.Returned)
				assert.False(t, c.HasMore)
				assert.Equal(t, "report.pdf", c.Name)
			},
		},
		{
			name:   "ranged read reports more remaining",
			fileID: fileID,
			offset: 0,
			limit:  4,
			setup: func(m *mocks.MockClient) {
				m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
					Id: fileID, ChannelId: channelID, MimeType: "application/pdf", Content: "abcdefghij",
				}, nil)
				m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			assert: func(t *testing.T, c Content) {
				assert.Equal(t, "abcd", c.Text)
				assert.Equal(t, 0, c.Offset)
				assert.Equal(t, 4, c.Returned)
				assert.Equal(t, 10, c.TotalRunes)
				assert.True(t, c.HasMore)
			},
		},
		{
			name:   "offset past content tail returns empty with no more",
			fileID: fileID,
			offset: 8,
			limit:  100,
			setup: func(m *mocks.MockClient) {
				m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
					Id: fileID, ChannelId: channelID, MimeType: "application/pdf", Content: "abcdefghij",
				}, nil)
				m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			assert: func(t *testing.T, c Content) {
				assert.Equal(t, "ij", c.Text)
				assert.Equal(t, 8, c.Offset)
				assert.Equal(t, 2, c.Returned)
				assert.False(t, c.HasMore)
			},
		},
		{
			name:   "limit is capped at MaxReadRunes",
			fileID: fileID,
			offset: 0,
			limit:  1_000_000,
			setup: func(m *mocks.MockClient) {
				m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
					Id: fileID, ChannelId: channelID, MimeType: "application/pdf", Content: longText,
				}, nil)
				m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			assert: func(t *testing.T, c Content) {
				assert.Equal(t, MaxReadRunes, c.Returned)
				assert.True(t, c.HasMore)
				assert.Equal(t, len(longText), c.TotalRunes)
			},
		},
		{
			name:   "text file without extracted content reads raw bytes",
			fileID: fileID,
			setup: func(m *mocks.MockClient) {
				m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
					Id: fileID, ChannelId: channelID, MimeType: "text/plain", Content: "",
				}, nil)
				m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannelContent).Return(true)
				m.EXPECT().GetFile(fileID).Return(io.NopCloser(strings.NewReader("raw file bytes")), nil)
			},
			assert: func(t *testing.T, c Content) {
				assert.True(t, c.HasText)
				assert.Equal(t, "raw file bytes", c.Text)
			},
		},
		{
			name:   "binary without extracted content has no text",
			fileID: fileID,
			setup: func(m *mocks.MockClient) {
				m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
					Id: fileID, ChannelId: channelID, MimeType: "application/zip", Content: "",
				}, nil)
				m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			assert: func(t *testing.T, c Content) {
				assert.False(t, c.HasText)
				assert.Empty(t, c.Text)
			},
		},
		{
			name:   "rune offsets do not split multibyte characters",
			fileID: fileID,
			offset: 0,
			limit:  5,
			setup: func(m *mocks.MockClient) {
				m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
					Id: fileID, ChannelId: channelID, MimeType: "application/pdf", Content: "héllo wörld 日本語",
				}, nil)
				m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			assert: func(t *testing.T, c Content) {
				assert.Equal(t, "héllo", c.Text)
				assert.Equal(t, 15, c.TotalRunes)
				assert.True(t, c.HasMore)
			},
		},
		{
			name:   "non-zero offset is rune-indexed not byte-indexed",
			fileID: fileID,
			offset: 7,
			limit:  4,
			setup: func(m *mocks.MockClient) {
				m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
					Id: fileID, ChannelId: channelID, MimeType: "application/pdf", Content: "héllo wörld 日本語",
				}, nil)
				m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			assert: func(t *testing.T, c Content) {
				// Runes [7,11) of "héllo wörld 日本語" are "örld". A byte-based
				// slice would start inside the multibyte 'ö' and differ.
				assert.Equal(t, "örld", c.Text)
				assert.Equal(t, 7, c.Offset)
				assert.Equal(t, 4, c.Returned)
				assert.True(t, c.HasMore)
			},
		},
		{
			name:   "explicit limit landing exactly on the end reports no more",
			fileID: fileID,
			offset: 0,
			limit:  10,
			setup: func(m *mocks.MockClient) {
				m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
					Id: fileID, ChannelId: channelID, MimeType: "application/pdf", Content: "abcdefghij",
				}, nil)
				m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			assert: func(t *testing.T, c Content) {
				assert.Equal(t, "abcdefghij", c.Text)
				assert.Equal(t, 10, c.Returned)
				assert.False(t, c.HasMore, "an explicit limit that consumes the last rune must not report more")
			},
		},
		{
			name:   "negative offset is clamped to zero",
			fileID: fileID,
			offset: -5,
			limit:  4,
			setup: func(m *mocks.MockClient) {
				m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
					Id: fileID, ChannelId: channelID, MimeType: "application/pdf", Content: "abcdefghij",
				}, nil)
				m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannelContent).Return(true)
			},
			assert: func(t *testing.T, c Content) {
				assert.Equal(t, 0, c.Offset)
				assert.Equal(t, "abcd", c.Text)
				assert.Equal(t, 4, c.Returned)
			},
		},
		{
			name:   "whitespace-only extracted content falls back to raw bytes for text files",
			fileID: fileID,
			setup: func(m *mocks.MockClient) {
				m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
					Id: fileID, ChannelId: channelID, MimeType: "text/plain", Content: "   \n",
				}, nil)
				m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannelContent).Return(true)
				m.EXPECT().GetFile(fileID).Return(io.NopCloser(strings.NewReader("real bytes")), nil)
			},
			assert: func(t *testing.T, c Content) {
				assert.True(t, c.HasText)
				assert.Equal(t, "real bytes", c.Text)
			},
		},
		{
			name:   "whitespace-only extracted content on a binary has no text and no download",
			fileID: fileID,
			setup: func(m *mocks.MockClient) {
				m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
					Id: fileID, ChannelId: channelID, MimeType: "application/zip", Content: "   ",
				}, nil)
				m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannelContent).Return(true)
				// No GetFile expectation: a binary with whitespace-only extracted
				// content must not trigger a download.
			},
			assert: func(t *testing.T, c Content) {
				assert.False(t, c.HasText)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := mocks.NewMockClient(t)
			if model.IsValidId(tt.fileID) {
				m.EXPECT().HasPermissionToFileAction(
					sessionID,
					tt.fileID,
					model.AccessControlPolicyActionDownloadFileAttachment,
				).Return(true)
			}
			tt.setup(m)
			svc := New(m)

			ctx := auth.WithSessionID(t.Context(), sessionID)
			c, err := svc.GetContent(ctx, userID, tt.fileID, tt.offset, tt.limit)

			switch {
			case tt.name == "invalid file id is rejected before any lookup":
				require.Error(t, err)
			case tt.expectErr != nil:
				require.ErrorIs(t, err, tt.expectErr)
			default:
				require.NoError(t, err)
				tt.assert(t, c)
			}
		})
	}
}

func TestGetContentDeniedByFilePolicy(t *testing.T) {
	userID := model.NewId()
	fileID := model.NewId()

	tests := []struct {
		name      string
		sessionID string
	}{
		{name: "policy denied", sessionID: model.NewId()},
		{name: "missing session", sessionID: ""},
		{name: "invalid session", sessionID: "invalid-session"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := mocks.NewMockClient(t)
			m.On(
				"HasPermissionToFileAction",
				tt.sessionID,
				fileID,
				model.AccessControlPolicyActionDownloadFileAttachment,
			).Return(false).Once()

			adminReadCalled := false
			m.EXPECT().GetFileInfo(fileID).
				Run(func(string) { adminReadCalled = true }).
				Return(&model.FileInfo{Id: fileID, ChannelId: model.NewId(), MimeType: "text/plain"}, nil).
				Maybe()
			m.EXPECT().GetFile(fileID).
				Run(func(string) { adminReadCalled = true }).
				Return(io.NopCloser(strings.NewReader("sensitive contents")), nil).
				Maybe()

			ctx := auth.WithSessionID(t.Context(), tt.sessionID)
			_, err := New(m).GetContent(ctx, userID, fileID, 0, DefaultReadRunes)

			assert.ErrorIs(t, err, ErrForbidden)
			assert.False(t, adminReadCalled, "admin GetFile must not run after the file-action policy denies access")
		})
	}
}

// TestGetContentDeniedOnContentRead proves GetContent fail-closes when the
// session is allowed to read metadata but denied on the subsequent content
// fetch. Swallowing that GetFile denial as empty text would report HasText:
// false instead of ErrForbidden.
func TestGetContentDeniedOnContentRead(t *testing.T) {
	userID := model.NewId()
	fileID := model.NewId()
	sessionID := model.NewId()
	channelID := model.NewId()

	m := mocks.NewMockClient(t)
	m.On(
		"HasPermissionToFileAction",
		sessionID,
		fileID,
		model.AccessControlPolicyActionDownloadFileAttachment,
	).Return(true).Once()
	m.On(
		"HasPermissionToFileAction",
		sessionID,
		fileID,
		model.AccessControlPolicyActionDownloadFileAttachment,
	).Return(false).Once()
	m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{
		Id: fileID, ChannelId: channelID, MimeType: "text/plain", Name: "notes.txt",
	}, nil)
	m.EXPECT().HasPermissionToChannel(userID, channelID, model.PermissionReadChannelContent).Return(true)

	adminContentRead := false
	m.EXPECT().GetFile(fileID).
		Run(func(string) { adminContentRead = true }).
		Return(io.NopCloser(strings.NewReader("sensitive contents")), nil).
		Maybe()

	ctx := auth.WithSessionID(t.Context(), sessionID)
	_, err := New(m).GetContent(ctx, userID, fileID, 0, DefaultReadRunes)

	require.ErrorIs(t, err, ErrForbidden)
	require.False(t, adminContentRead, "admin GetFile must not run after the content-read policy check denies access")
}

// TestGetContentUnderScopedSession proves a scoped session reads exactly its
// scope: channel membership is never consulted, so the bot's DMs and other
// channels it was added to stay unreachable while listed and open-team
// public channels are readable without membership.
func TestGetContentUnderScopedSession(t *testing.T) {
	botID := model.NewId()
	fileID := model.NewId()
	openTeam := &model.Team{Id: model.NewId(), AllowOpenInvite: true}
	closedTeam := &model.Team{Id: model.NewId()}
	policyTeam := &model.Team{Id: model.NewId(), PolicyEnforced: true}
	deletedTeam := &model.Team{Id: model.NewId(), DeleteAt: 1}
	trigger := &model.Channel{Id: model.NewId(), TeamId: closedTeam.Id, Type: model.ChannelTypePrivate}
	listedOnPolicyTeam := &model.Channel{Id: model.NewId(), TeamId: policyTeam.Id, Type: model.ChannelTypePrivate}
	listedOnDeletedTeam := &model.Channel{Id: model.NewId(), TeamId: deletedTeam.Id, Type: model.ChannelTypePrivate}
	openPublic := &model.Channel{Id: model.NewId(), TeamId: openTeam.Id, Type: model.ChannelTypeOpen}
	closedPublic := &model.Channel{Id: model.NewId(), TeamId: closedTeam.Id, Type: model.ChannelTypeOpen}
	memberPrivate := &model.Channel{Id: model.NewId(), TeamId: openTeam.Id, Type: model.ChannelTypePrivate}
	botDM := &model.Channel{Id: model.NewId(), Type: model.ChannelTypeDirect}

	scope := &model.SessionScope{
		Permissions: model.ScopeReadPermissions,
		Resources:   model.SessionScopeResources{ChannelIDs: []string{trigger.Id, listedOnPolicyTeam.Id, listedOnDeletedTeam.Id}, OpenTeamPublicChannels: true, PublicChannelTeamIDs: []string{closedTeam.Id}},
	}

	tests := []struct {
		name       string
		channel    *model.Channel
		team       *model.Team
		compliance bool
		noJoin     bool
		allowed    bool
	}{
		{name: "triggering private channel the bot is not in", channel: trigger, team: closedTeam, allowed: true},
		{name: "listed channel on a policy-enforced team", channel: listedOnPolicyTeam, team: policyTeam},
		{name: "listed channel on a deleted team", channel: listedOnDeletedTeam, team: deletedTeam},
		{name: "public channel on an open team", channel: openPublic, team: openTeam, allowed: true},
		{name: "public channel on the triggering team, which is invite-only", channel: closedPublic, team: closedTeam, allowed: true},
		{name: "public channel on the triggering team with compliance mode on", channel: closedPublic, team: closedTeam, compliance: true},
		{name: "public channel on the triggering team when system_user cannot join public teams", channel: closedPublic, team: closedTeam, noJoin: true, allowed: true},
		{name: "private channel the bot was added to", channel: memberPrivate, team: openTeam},
		{name: "the bot's DM with a user", channel: botDM},
		{name: "open-team public channel with compliance mode on", channel: openPublic, team: openTeam, compliance: true},
		{name: "open-team public channel when system_user cannot join public teams", channel: openPublic, team: openTeam, noJoin: true},
		{name: "listed channel when system_user cannot join public teams", channel: trigger, team: closedTeam, noJoin: true, allowed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sessionID := model.NewId()
			ctx := scopedsession.WithBinding(auth.WithSessionID(t.Context(), sessionID), scopedsession.NewBinding(scope))

			m := mocks.NewMockClient(t)
			m.EXPECT().HasPermissionToFileAction(sessionID, fileID, model.AccessControlPolicyActionDownloadFileAttachment).Return(true).Maybe()
			m.EXPECT().GetFileInfo(fileID).Return(&model.FileInfo{Id: fileID, ChannelId: tt.channel.Id, Name: "notes.pdf", Content: "evidence"}, nil)
			m.EXPECT().GetChannel(tt.channel.Id).Return(tt.channel, nil)
			if tt.team != nil {
				m.EXPECT().GetTeam(tt.team.Id).Return(tt.team, nil)
			}
			m.EXPECT().GetConfig().Return(scopedtest.RPCConfig(t, &model.Config{ComplianceSettings: model.ComplianceSettings{Enable: new(tt.compliance)}}))
			if !tt.compliance {
				m.EXPECT().RolesGrantPermission([]string{model.SystemUserRoleId}, model.PermissionJoinPublicTeams.Id).Return(!tt.noJoin)
			}

			svc := New(m)
			content, err := svc.GetContent(ctx, botID, fileID, 0, DefaultReadRunes)
			if !tt.allowed {
				require.ErrorIs(t, err, ErrForbidden)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "evidence", content.Text)
		})
	}

	t.Run("a read after the run ended is denied before any read", func(t *testing.T) {
		binding := scopedsession.NewBinding(scope)
		binding.End()

		svc := New(mocks.NewMockClient(t))
		_, err := svc.GetContent(scopedsession.WithBinding(t.Context(), binding), botID, fileID, 0, DefaultReadRunes)
		require.ErrorIs(t, err, scopedsession.ErrRunEnded)
	})
}
