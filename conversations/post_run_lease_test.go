// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRunStopsBeforeItsReservationCanExpire pins that a run which cannot renew
// its post reservation stops itself within half the reservation's TTL, so it
// is never still running once the key may have expired and another node may
// have taken the post.
func TestRunStopsBeforeItsReservationCanExpire(t *testing.T) {
	const ttl = 600 * time.Millisecond
	defer conversations.SetPostRunReservationTiming(ttl, ttl/4)()

	env := setupInvariantEnv(t, policyBotConfig(), dmMakeTextStream("answer"))
	reservedAt := make(chan time.Time, 1)
	env.mmClient.onKVReserve = func(key string) {
		if strings.HasPrefix(key, "post_run_reservation_") {
			select {
			case reservedAt <- time.Now():
			default:
			}
		}
	}
	env.mmClient.kvMu.Lock()
	env.mmClient.kvRenewErr = errors.New("KV store unavailable")
	env.mmClient.kvMu.Unlock()
	calls := make(chan context.Context, 1)
	release := make(chan struct{})
	defer close(release)
	env.fakeLLM.blockCalls = calls
	env.fakeLLM.releaseBlocked = release

	go env.conversations.MessageHasBeenPosted(nil, dmMessage(env, "what is the weather"))

	var callCtx context.Context
	select {
	case callCtx = <-calls:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the turn sent no model request")
	}
	start := <-reservedAt

	select {
	case <-callCtx.Done():
	case <-time.After(5 * time.Second):
		require.FailNow(t, "a run that cannot renew its reservation must stop")
	}
	assert.Less(t, time.Since(start), ttl, "the run must stop before its reservation can expire")
}
