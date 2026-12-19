// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// TestReactAppliesTheProviderWebSearchLicense pins that React for me, which
// works at every license level, never lets the provider run its native web
// search below the license level for it: a provider may ignore a request to
// use no tools.
func TestReactAppliesTheProviderWebSearchLicense(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	gin.DefaultWriter = io.Discard

	tests := []struct {
		name     string
		license  *model.License
		wantSkip bool
	}{
		{name: "unlicensed", wantSkip: true},
		{name: "Professional", license: &model.License{SkuShortName: model.LicenseShortSkuProfessional}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := SetupTestEnvironment(t)
			defer e.Cleanup(t)
			e.OverrideLicense(tt.license)
			fakeLLM := NewFakeLLM("thumbsup")
			e.setBots(bots.NewBot(
				llm.BotConfig{ID: testBotUserID, Name: "matty", DisplayName: "Matty", EnabledNativeTools: []string{"web_search"}},
				llm.ServiceConfig{DefaultModel: "test-model", Type: llm.ServiceTypeOpenAI},
				&model.Bot{UserId: testBotUserID, Username: "matty", DisplayName: "Matty"},
				fakeLLM,
			))
			e.mockAPI.On("GetPost", "postid").Return(&model.Post{Id: "postid", ChannelId: testChannelID, UserId: testOtherUserID, Message: "we shipped it"}, nil)
			e.mockAPI.On("GetChannel", testChannelID).Return(&model.Channel{Id: testChannelID, Type: model.ChannelTypeOpen, TeamId: "teamid"}, nil)
			e.mockAPI.On("GetTeam", "teamid").Return(&model.Team{Id: "teamid", Name: "team"}, nil).Maybe()
			e.mockAPI.On("HasPermissionToChannel", testUserID, testChannelID, model.PermissionReadChannelContent).Return(true)
			e.mockAPI.On("GetUser", testUserID).Return(&model.User{Id: testUserID, Username: "requester", Locale: "en"}, nil)
			e.mockAPI.On("AddReaction", mock.Anything).Return(&model.Reaction{}, nil)

			request := httptest.NewRequest(http.MethodPost, "/post/postid/react", nil)
			request.Header.Add("Mattermost-User-ID", testUserID)
			recorder := httptest.NewRecorder()
			e.api.ServeHTTP(&plugin.Context{}, recorder, request)

			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			require.Len(t, fakeLLM.AllRequests, 1)
			assert.Equal(t, tt.wantSkip, fakeLLM.LastConfig.SkipNativeWebSearch)
		})
	}
}
