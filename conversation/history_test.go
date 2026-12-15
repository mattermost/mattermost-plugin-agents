// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversation

import (
	"context"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin/plugintest"
	"github.com/mattermost/mattermost/server/public/pluginapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeHistoryStore struct {
	summaries []store.ConversationSummary
}

func (f *fakeHistoryStore) GetConversationIncludingArchived(string) (*store.Conversation, error) {
	return nil, store.ErrConversationNotFound
}
func (f *fakeHistoryStore) GetTurnsForConversation(string) ([]store.Turn, error) { return nil, nil }
func (f *fakeHistoryStore) RenameConversation(string, string) (bool, error)      { return false, nil }
func (f *fakeHistoryStore) ArchiveConversation(string, int64) error              { return nil }
func (f *fakeHistoryStore) GetConversationSummariesForUser(_ string, limit, offset int) ([]store.ConversationSummary, error) {
	if offset >= len(f.summaries) {
		return []store.ConversationSummary{}, nil
	}
	end := min(offset+limit, len(f.summaries))
	return f.summaries[offset:end], nil
}

func TestHistoryListForUserPaginatesPastRevokedChannels(t *testing.T) {
	userID := model.NewId()
	revokedChan := model.NewId()
	allowedChan := model.NewId()

	mockAPI := &plugintest.API{}
	mockAPI.On("HasPermissionToChannel", userID, revokedChan, model.PermissionReadChannelContent).Return(false)
	mockAPI.On("GetChannel", revokedChan).Return(&model.Channel{Id: revokedChan, Type: model.ChannelTypePrivate}, nil)
	mockAPI.On("HasPermissionToChannel", userID, allowedChan, model.PermissionReadChannelContent).Return(true)
	pluginAPI := pluginapi.NewClient(mockAPI, nil)

	all := make([]store.ConversationSummary, 0, 57)
	for range 55 {
		all = append(all, store.ConversationSummary{ID: model.NewId(), Title: "Revoked", ChannelID: &revokedChan, BotID: model.NewId()})
	}
	readable1 := store.ConversationSummary{ID: model.NewId(), Title: "Readable Channel", ChannelID: &allowedChan, BotID: model.NewId()}
	readable2 := store.ConversationSummary{ID: model.NewId(), Title: "Threadless Personal", ChannelID: nil, BotID: model.NewId()}
	all = append(all, readable1, readable2)

	h := NewHistory(&fakeHistoryStore{summaries: all}, pluginAPI, nil, nil, nil)

	page1, err := h.ListForUser(context.Background(), userID, 1, 0)
	require.NoError(t, err)
	require.Len(t, page1, 1)
	assert.Equal(t, readable1.ID, page1[0].ID)

	page2, err := h.ListForUser(context.Background(), userID, 1, 1)
	require.NoError(t, err)
	require.Len(t, page2, 1)
	assert.Equal(t, readable2.ID, page2[0].ID)
}
