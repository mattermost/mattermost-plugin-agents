// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package conversations_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattermost/mattermost-plugin-agents/v2/conversations"
	"github.com/mattermost/mattermost-plugin-agents/v2/llm"
	"github.com/mattermost/mattermost-plugin-agents/v2/mcp"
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

// TestRegenerateRightAfterStopWaitsForTheStoppedRun pins that a regenerate
// clicked right after Stop waits for the stopped run to release the post,
// while its tool runner exits, instead of failing as if the post were still
// streaming.
func TestRegenerateRightAfterStopWaitsForTheStoppedRun(t *testing.T) {
	env := setupInvariantEnv(t, policyBotConfig(),
		dmMakeToolCallStream([]llm.ToolCall{policyWeatherCall}),
		dmMakeTextStream("It's sunny"),
		dmMakeTextStream("It's sunny"),
		dmMakeTextStream("It's sunny"),
	)
	env.checker.setPolicy(policyToolOrigin, policyToolName, mcp.ToolPolicyAutoRunInDM)
	// The first run's stream ends once its tool started, as a Stop ends it.
	started := make(chan struct{})
	env.streaming.stopAtExecuting = true
	env.streaming.stopAfter = started
	finishTool := make(chan struct{})
	var calls atomic.Int32
	env.mcpMgr.tools[0].Resolver = func(context.Context, *llm.Context, llm.ToolArgumentGetter) (string, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-finishTool
		}
		return "72F and sunny", nil
	}
	botPost := env.seedRun(t, env.dm, nil, humanPost("what is the weather"), earlierAnswer(), nil)

	stopped := make(chan error, 1)
	go func() {
		stopped <- env.conversations.HandleRegenerate(context.Background(), autoReplyUserID, botPost, env.dm)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(finishTool)
		require.FailNow(t, "the first run never ran its tool")
	}

	// The regenerate finds the post still held while the stopped run's tool
	// runs, then the tool finishes.
	refused := make(chan struct{}, 1)
	env.mmClient.onKVReserveRefused = func(string) {
		select {
		case refused <- struct{}{}:
		default:
		}
	}
	regenerated := make(chan error, 1)
	go func() {
		regenerated <- env.conversations.HandleRegenerate(t.Context(), autoReplyUserID, botPost, env.dm)
	}()
	select {
	case <-refused:
	case <-time.After(5 * time.Second):
		assert.Fail(t, "the regenerate never found the post held")
	}
	close(finishTool)

	require.NoError(t, <-stopped)
	select {
	case err := <-regenerated:
		require.NoError(t, err, "the regenerate must wait for the stopped run, not fail")
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the regenerate never finished")
	}
}
