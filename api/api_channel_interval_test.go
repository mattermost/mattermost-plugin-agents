// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

// intervalPostList is count channel posts by testOtherUserID, oldest first,
// whose messages are msg000, msg001, and so on.
func intervalPostList(count int) *model.PostList {
	list := model.NewPostList()
	for i := range count {
		post := &model.Post{
			Id:        model.NewId(),
			ChannelId: testChannelID,
			UserId:    testOtherUserID,
			Message:   fmt.Sprintf("msg%03d", i),
			CreateAt:  int64(1000 + i),
		}
		list.AddPost(post)
		list.AddOrder(post.Id)
	}
	return list
}

// TestHandleIntervalBoundsWhatItReads pins that an interval summary reads at
// most channels.IntervalMaxAge back and sends at most the
// channels.IntervalMaxPosts most recent posts to the model, and that the
// unused range form is refused.
func TestHandleIntervalBoundsWhatItReads(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	tests := []struct {
		name         string
		startTime    int64
		endTime      int64
		posts        int
		wantStatus   int
		wantSent     []string
		wantNotSent  []string
		wantMinSince int64
	}{
		{
			name:         "a start older than the maximum age reads from the maximum age",
			startTime:    1,
			posts:        2,
			wantStatus:   http.StatusOK,
			wantSent:     []string{"msg000", "msg001"},
			wantMinSince: time.Now().Add(-channels.IntervalMaxAge).UnixMilli(),
		},
		{
			name:        "more posts than the cap sends only the most recent",
			startTime:   time.Now().Add(-time.Hour).UnixMilli(),
			posts:       channels.IntervalMaxPosts + 5,
			wantStatus:  http.StatusOK,
			wantSent:    []string{"msg005", fmt.Sprintf("msg%03d", channels.IntervalMaxPosts+4)},
			wantNotSent: []string{"msg000", "msg004"},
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
			var since int64
			mmClient.On("GetPostsSince", testChannelID, mock.AnythingOfType("int64")).Run(func(args mock.Arguments) {
				since = args.Get(1).(int64)
			}).Return(intervalPostList(tt.posts), nil).Maybe()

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
			assert.GreaterOrEqual(t, since, max(tt.startTime, tt.wantMinSince))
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
