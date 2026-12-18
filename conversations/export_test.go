// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations

import (
	"context"
	"time"

	"github.com/mattermost/mattermost/server/public/model"

	"github.com/mattermost/mattermost-plugin-agents/v2/bots"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
)

// CreateOrGetDMConversation runs createOrGetDMConversation without a
// session, so attachments fail closed.
func (c *Conversations) CreateOrGetDMConversation(botID string, postingUser *model.User, channel *model.Channel, post *model.Post, llmCtx *llm.Context) (*DMConversationResult, error) {
	return c.createOrGetDMConversation("", botID, postingUser, channel, post, llmCtx)
}

// ProcessDMRequest runs processDMRequest for convID as a DM turn of bot
// whose requester is present.
func (c *Conversations) ProcessDMRequest(ctx context.Context, convID string, bot *bots.Bot, llmCtx *llm.Context) (*DMStreamResult, error) {
	return c.processDMRequest(ctx, convID, testDMTurnPolicy(c, bot), llmCtx, nil)
}

// AmbientChannelBurst is the number of posts an ambient channel may classify
// before its rate limit applies.
const AmbientChannelBurst = ambientChannelBurst

// ResumeWakesInline makes a check-now resume run on the caller's goroutine,
// as the scheduled wake would on its own, storing the resume's error in errp.
func (c *Conversations) ResumeWakesInline(errp *error) {
	c.resumeWake = func(job WakeJob) {
		*errp = c.ResumeConversation(context.Background(), job)
	}
}

// SetPostRunReservationTiming overrides the post run reservation's TTL and
// renew interval until the returned func restores them.
func SetPostRunReservationTiming(ttl, renewEvery time.Duration) (restore func()) {
	prevTTL, prevRenew := postRunReservationTTL, postRunReservationRenewInterval
	postRunReservationTTL, postRunReservationRenewInterval = ttl, renewEvery
	return func() {
		postRunReservationTTL, postRunReservationRenewInterval = prevTTL, prevRenew
	}
}
