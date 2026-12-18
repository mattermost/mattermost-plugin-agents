// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package meetings

import (
	"errors"
	"testing"

	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise/enterprisetest"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost-plugin-agents/v2/subtitles"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/stretchr/testify/require"
)

func TestMeetingsServiceLicenseGate(t *testing.T) {
	methods := []struct {
		name string
		call func(s *Service) error
	}{
		{
			name: "HandleSummarizeTranscription",
			call: func(s *Service) error {
				_, err := s.HandleSummarizeTranscription("user", nil, nil, nil, "")
				return err
			},
		},
		{
			name: "HandlePostbackSummary",
			call: func(s *Service) error {
				_, err := s.HandlePostbackSummary("user", &model.Post{})
				return err
			},
		},
		{
			name: "prepareSummary",
			call: func(s *Service) error {
				_, err := s.prepareSummary(t.Context(), nil, &subtitles.Subtitles{}, nil, SummaryParams{UserID: "user", RootPostID: "root"})
				return err
			},
		},
		{
			name: "BuildRegenerateRequest",
			call: func(s *Service) error {
				_, err := s.BuildRegenerateRequest(t.Context(), nil, nil, &store.Conversation{}, &model.Post{Id: "post"})
				return err
			},
		},
	}

	for _, method := range methods {
		t.Run(method.name, func(t *testing.T) {
			for _, level := range enterprisetest.AllLevels {
				t.Run(level.String(), func(t *testing.T) {
					s := &Service{licenseChecker: enterprisetest.CheckerAt(level)}
					if level >= enterprise.LevelEnterprise {
						require.NoError(t, s.checkMeetingsLicense())
						return
					}
					err := method.call(s)
					var licErr *enterprise.LicenseError
					require.Error(t, err)
					require.True(t, errors.As(err, &licErr))
					require.Equal(t, enterprise.CapMeetings, licErr.Capability)
					require.Equal(t, enterprise.LevelEnterprise, licErr.RequiredLevel)
				})
			}

			t.Run("nil checker fails closed", func(t *testing.T) {
				s := &Service{}
				err := method.call(s)
				var licErr *enterprise.LicenseError
				require.Error(t, err)
				require.True(t, errors.As(err, &licErr))
			})

			t.Run("nil service fails closed", func(t *testing.T) {
				var s *Service
				err := method.call(s)
				var licErr *enterprise.LicenseError
				require.Error(t, err)
				require.True(t, errors.As(err, &licErr))
			})
		})
	}
}
