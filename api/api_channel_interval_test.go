// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/channels"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	mmapimocks "github.com/mattermost/mattermost-plugin-agents/v2/mmapi/mocks"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// intervalChannel is a channel's posts as the Mattermost server serves them
// to an interval summary.
type intervalChannel []*model.Post

// recentPosts is count posts by testOtherUserID created in the last hour,
// oldest first, whose messages are msg0000, msg0001, and so on.
func recentPosts(count int) intervalChannel {
	start := time.Now().Add(-time.Hour).UnixMilli()
	posts := make(intervalChannel, count)
	for i := range posts {
		posts[i] = &model.Post{
			Id:        model.NewId(),
			ChannelId: testChannelID,
			UserId:    testOtherUserID,
			Message:   fmt.Sprintf("msg%04d", i),
			CreateAt:  start + int64(i),
			UpdateAt:  start + int64(i),
		}
	}
	return posts
}

// serve answers the server's post listing like its SQL store: it pages the
// channel's undeleted posts newest first.
func (posts intervalChannel) serve(mmClient *mmapimocks.MockClient) {
	mmClient.On("GetPostsForChannel", testChannelID, mock.AnythingOfType("int"), mock.AnythingOfType("int")).Return(func(_ string, page, perPage int) (*model.PostList, error) {
		newest := slices.DeleteFunc(slices.Clone(posts), func(post *model.Post) bool { return post.DeleteAt != 0 })
		slices.Reverse(newest)
		result := model.NewPostList()
		for _, post := range newest[min(page*perPage, len(newest)):min((page+1)*perPage, len(newest))] {
			result.AddPost(post)
			result.AddOrder(post.Id)
		}
		return result, nil
	}).Maybe()
}

// TestHandleIntervalBoundsWhatItReads pins that an interval summary sends
// the posts created since its start, at most channels.IntervalMaxAge back,
// and of those at most the channels.IntervalMaxPosts most recent, and that
// the unused range form is refused.
func TestHandleIntervalBoundsWhatItReads(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	tooOld := time.Now().Add(-channels.IntervalMaxAge - time.Hour).UnixMilli()
	withOldPost := func(edited bool) intervalChannel {
		old := &model.Post{Id: model.NewId(), ChannelId: testChannelID, UserId: testOtherUserID, Message: "old-post", CreateAt: tooOld, UpdateAt: tooOld}
		if edited {
			old.UpdateAt = time.Now().UnixMilli()
		}
		return append(intervalChannel{old}, recentPosts(2)...)
	}
	tests := []struct {
		name        string
		startTime   int64
		endTime     int64
		posts       intervalChannel
		wantStatus  int
		wantSent    []string
		wantNotSent []string
	}{
		{
			name:        "a start older than the maximum age reads from the maximum age",
			startTime:   1,
			posts:       withOldPost(false),
			wantStatus:  http.StatusOK,
			wantSent:    []string{"msg0000", "msg0001"},
			wantNotSent: []string{"old-post"},
		},
		{
			name:        "a post created before the start and edited since is not sent",
			startTime:   1,
			posts:       withOldPost(true),
			wantStatus:  http.StatusOK,
			wantSent:    []string{"msg0000", "msg0001"},
			wantNotSent: []string{"old-post"},
		},
		{
			name:        "more posts than the cap sends only the most recent",
			startTime:   time.Now().Add(-2 * time.Hour).UnixMilli(),
			posts:       recentPosts(channels.IntervalMaxPosts + 5),
			wantStatus:  http.StatusOK,
			wantSent:    []string{"msg0005", fmt.Sprintf("msg%04d", channels.IntervalMaxPosts+4)},
			wantNotSent: []string{"msg0000", "msg0004"},
		},
		{
			name:        "more posts than one read returns sends the most recent",
			startTime:   time.Now().Add(-2 * time.Hour).UnixMilli(),
			posts:       recentPosts(1200),
			wantStatus:  http.StatusOK,
			wantSent:    []string{"msg0700", "msg1199"},
			wantNotSent: []string{"msg0000", "msg0699"},
		},
		{
			name:       "an end time is refused",
			startTime:  time.Now().Add(-time.Hour).UnixMilli(),
			endTime:    time.Now().UnixMilli(),
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mmClient := mmapimocks.NewMockClient(t)
			e, _, _ := setupNoToolsAPI(t, &noToolsTestMCPProvider{}, mmClient)
			defer e.Cleanup(t)
			fakeLLM := NewFakeLLM("summary response")
			e.setBots(bots.NewBot(
				llm.BotConfig{ID: testBotUserID, Name: "matty", DisplayName: "Matty"},
				llm.ServiceConfig{DefaultModel: "test-model", Type: llm.ServiceTypeOpenAI},
				&model.Bot{UserId: testBotUserID, Username: "matty", DisplayName: "Matty"},
				fakeLLM,
			))

			e.mockAPI.On("GetChannel", testChannelID).Return(&model.Channel{Id: testChannelID, Type: model.ChannelTypeOpen, TeamId: "teamid"}, nil)
			e.mockAPI.On("GetTeam", "teamid").Return(&model.Team{Id: "teamid", Name: "team"}, nil).Maybe()
			e.mockAPI.On("HasPermissionToChannel", testUserID, testChannelID, model.PermissionReadChannelContent).Return(true)
			e.mockAPI.On("GetUser", testUserID).Return(&model.User{Id: testUserID, Username: "requester", Locale: "en"}, nil).Maybe()
			mmClient.On("GetUser", testOtherUserID).Return(&model.User{Id: testOtherUserID, Username: "author"}, nil).Maybe()
			tt.posts.serve(mmClient)

			body := fmt.Sprintf(`{"start_time":%d,"end_time":%d,"preset_prompt":"summarize_range"}`, tt.startTime, tt.endTime)
			request := httptest.NewRequest(http.MethodPost, "/channel/"+testChannelID+"/interval", strings.NewReader(body))
			request.Header.Add("Mattermost-User-ID", testUserID)
			recorder := httptest.NewRecorder()
			e.api.ServeHTTP(&plugin.Context{}, recorder, request)

			require.Equal(t, tt.wantStatus, recorder.Code, recorder.Body.String())
			if tt.wantStatus != http.StatusOK {
				assert.Empty(t, fakeLLM.AllRequests, "a refused summary must not call the model")
				return
			}
			require.Len(t, fakeLLM.AllRequests, 1)
			var sent strings.Builder
			for _, post := range fakeLLM.AllRequests[0].Posts {
				sent.WriteString(post.Message)
			}
			for _, message := range tt.wantSent {
				assert.Contains(t, sent.String(), message)
			}
			for _, message := range tt.wantNotSent {
				assert.NotContains(t, sent.String(), message)
			}
		})
	}
}
