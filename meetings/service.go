// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package meetings

import (
	"context"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/i18n"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/llmcontext"
	"github.com/mattermost/mattermost-plugin-agents/v2/metrics"
	"github.com/mattermost/mattermost-plugin-agents/v2/mmapi"
	"github.com/mattermost/mattermost-plugin-agents/v2/streaming"
	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/pluginapi"
)

const CallsRecordingPostType = "custom_calls_recording"

// MeetingBotUsernames is the set of bot usernames whose posts can be summarized as meeting transcriptions.
var MeetingBotUsernames = []string{"calls", "zoom", "google-meet"}

// Service handles meeting summarization and transcription functionality
type Service struct {
	pluginAPI        *pluginapi.Client
	mmClient         mmapi.Client
	streamingService streaming.Service
	prompts          *llm.Prompts
	bots             *bots.MMBots
	i18n             *i18n.Bundle
	metricsService   metrics.Metrics
	contextBuilder   *llmcontext.Builder
	convService      *conversation.Service
	licenseChecker   *enterprise.LicenseChecker
	operations       OperationStarter

	ffmpegPath string
}

// OperationStarter starts an analysis on a run of its answer post (see
// conversations.Conversations.StartOperation).
type OperationStarter interface {
	StartOperation(ctx context.Context, op conversations.Operation) (*model.Post, error)
}

// NewService creates a new meetings service
func NewService(
	pluginAPI *pluginapi.Client,
	mmClient mmapi.Client,
	streamingService streaming.Service,
	prompts *llm.Prompts,
	bots *bots.MMBots,
	i18n *i18n.Bundle,
	metricsService metrics.Metrics,
	contextBuilder *llmcontext.Builder,
	convService *conversation.Service,
	licenseChecker *enterprise.LicenseChecker,
	operations OperationStarter,
) *Service {
	service := &Service{
		pluginAPI:        pluginAPI,
		mmClient:         mmClient,
		streamingService: streamingService,
		prompts:          prompts,
		bots:             bots,
		i18n:             i18n,
		metricsService:   metricsService,
		contextBuilder:   contextBuilder,
		convService:      convService,
		licenseChecker:   licenseChecker,
		operations:       operations,
	}

	service.ffmpegPath = resolveFFMPEGPath()
	if service.ffmpegPath == "" {
		service.pluginAPI.Log.Info("ffmpeg not installed, transcriptions will be disabled.")
	}

	return service
}

// checkMeetingsLicense returns a *enterprise.LicenseError when meeting
// transcription and summaries are not available at the current level.
func (s *Service) checkMeetingsLicense() error {
	var checker *enterprise.LicenseChecker
	if s != nil {
		checker = s.licenseChecker
	}
	return checker.Check(enterprise.CapMeetings)
}
